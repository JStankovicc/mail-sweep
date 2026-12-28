package ollaya

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
)

func TestEnsurePullsAndWarmsWhenAPIIsUp(t *testing.T) {
	var mu sync.Mutex
	var pulled []string
	var warmed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.WriteHeader(http.StatusOK)
			w.Write([]byte(`{"models":[]}`))
		case "/api/pull":
			var body struct {
				Model string `json:"model"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			pulled = append(pulled, body.Model)
			mu.Unlock()
			fmtJSONLines(w, []string{`{"status":"pulling manifest"}`, `{"status":"success"}`})
		case "/v1/systemone":
			var body struct {
				Model string `json:"model"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			warmed = append(warmed, body.Model)
			mu.Unlock()
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"answers":{"action":{"choice":"keep","confidence":0.95}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	upCalled := false
	client := New(srv.URL)
	err := client.Ensure(context.Background(), EnsureOptions{
		Models: []string{"laya:multilingual", "laya:multilingual"},
		Up: func(context.Context, string) error {
			upCalled = true
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if upCalled {
		t.Fatal("the container should not start when the API is already up")
	}
	if strings.Join(pulled, ",") != "laya:multilingual" {
		t.Fatalf("pull = %#v", pulled)
	}
	if strings.Join(warmed, ",") != "laya:multilingual" {
		t.Fatalf("warm = %#v", warmed)
	}
}

func TestEnsureSkipsPullWhenModelAlreadyPresent(t *testing.T) {
	var pulled []string
	var warmed []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/tags":
			w.Write([]byte(`{"models":[{"name":"laya:multilingual"}]}`))
		case "/api/pull":
			var body struct {
				Model string `json:"model"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			pulled = append(pulled, body.Model)
			fmtJSONLines(w, []string{`{"status":"success"}`})
		case "/v1/systemone":
			var body struct {
				Model string `json:"model"`
			}
			json.NewDecoder(r.Body).Decode(&body)
			warmed = append(warmed, body.Model)
			w.Header().Set("Content-Type", "application/json")
			w.Write([]byte(`{"answers":{"action":{"choice":"keep","confidence":0.9}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	err := New(srv.URL).Ensure(context.Background(), EnsureOptions{
		Models: []string{"laya:multilingual"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(pulled) != 0 {
		t.Fatalf("expected no pulls, got %#v", pulled)
	}
	if strings.Join(warmed, ",") != "laya:multilingual" {
		t.Fatalf("warm = %#v", warmed)
	}
}

func TestEnsureStartsContainerAndShutdownCallsDown(t *testing.T) {
	var mu sync.Mutex
	up := false
	downCalled := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		ready := up
		mu.Unlock()
		if !ready {
			http.Error(w, "down", http.StatusServiceUnavailable)
			return
		}
		switch r.URL.Path {
		case "/api/tags":
			w.Write([]byte(`{"models":[{"name":"laya:multilingual"}]}`))
		case "/v1/systemone":
			w.Write([]byte(`{"answers":{"action":{"choice":"keep","confidence":0.9}}}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := New(srv.URL)
	err := client.Ensure(context.Background(), EnsureOptions{
		Models: []string{"laya:multilingual"},
		Up: func(context.Context, string) error {
			mu.Lock()
			up = true
			mu.Unlock()
			return nil
		},
		Down: func(context.Context, string) error {
			downCalled = true
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Shutdown(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !downCalled {
		t.Fatal("Shutdown must call Down to stop the container")
	}
}

func TestDecideReturnsChoiceAndProbabilityFallback(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			http.NotFound(w, r)
			return
		}
		// confidence is the margin (p1-p2=0.68), while probabilities["drop"] is 0.84.
		w.Write([]byte(`{"answers":{"action":{"choice":"drop","confidence":0.68,"probabilities":{"drop":0.84,"keep":0.16}}}}`))
	}))
	defer srv.Close()

	choice, conf, err := New(srv.URL).Decide(context.Background(), "laya:multilingual", "Subject: promo", "drop spam", true)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "drop" || conf != 0.84 {
		t.Fatalf("got choice=%q conf=%v, want drop and 0.84", choice, conf)
	}
}

func TestDecideRetriesOnStateTruncated(t *testing.T) {
	var seen []int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/systemone" {
			http.NotFound(w, r)
			return
		}
		var req struct {
			State string `json:"state"`
		}
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			t.Fatal(err)
		}
		seen = append(seen, len(req.State))
		if len(seen) == 1 {
			w.WriteHeader(http.StatusUnprocessableEntity)
			w.Write([]byte(`{"error":"state truncated","code":"STATE_TRUNCATED"}`))
			return
		}
		w.Write([]byte(`{"answers":{"action":{"choice":"drop","confidence":0.5,"probabilities":{"drop":0.75,"keep":0.25}}}}`))
	}))
	defer srv.Close()

	longState := strings.Repeat("č", 600) // 1200 UTF-8 bytes
	choice, prob, err := New(srv.URL).Decide(context.Background(), "laya:multilingual", longState, "drop spam", true)
	if err != nil {
		t.Fatal(err)
	}
	if choice != "drop" || prob != 0.75 {
		t.Fatalf("got choice=%q prob=%v", choice, prob)
	}
	if len(seen) != 2 || seen[1] >= seen[0] {
		t.Fatalf("expected retry with smaller state, got lengths %v", seen)
	}
}

func TestComposeUsesOllayaWithoutAutoRestart(t *testing.T) {
	path, err := FindCompose()
	if err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(raw)
	if !strings.Contains(content, "ghcr.io/ollaya-dev/ollaya") {
		t.Fatalf("compose is missing ollaya image:\n%s", content)
	}
	if strings.Contains(content, "unless-stopped") {
		t.Fatalf("compose must not auto-restart:\n%s", content)
	}
}

func TestFindComposeFromRepo(t *testing.T) {
	path, err := FindCompose()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(path, "deploy/docker-compose.yml") {
		t.Fatalf("compose = %s", path)
	}
}

func fmtJSONLines(w http.ResponseWriter, lines []string) {
	for _, line := range lines {
		io.WriteString(w, line)
		io.WriteString(w, "\n")
	}
}
