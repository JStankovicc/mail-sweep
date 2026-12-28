package web

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"testing"

	"github.com/JStankovicc/mail-sweep/internal/config"
	"github.com/JStankovicc/mail-sweep/internal/decide"
	"github.com/JStankovicc/mail-sweep/internal/sweep"
)

func TestSettingsRoundTrip(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	app := New(config.Default())
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	body := get(t, srv.URL)
	if !strings.Contains(body, "Clean the inbox") || !strings.Contains(body, "Mail Sweep") || !strings.Contains(body, "disabled") {
		t.Fatalf("home page is not ready:\n%s", body)
	}

	form := url.Values{
		"host":     {"imap.example.com"},
		"port":     {"993"},
		"username": {"user@example.com"},
		"password": {"secret-password"},
	}
	post(t, srv.URL+"/account", form)
	page := get(t, srv.URL)
	if strings.Contains(page, "secret-password") {
		t.Fatal("password appeared in the HTML")
	}
	if !strings.Contains(page, "already saved") {
		t.Fatal("saved password was not indicated")
	}
	path, err := config.Path()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("mode = %o", info.Mode().Perm())
	}

	post(t, srv.URL+"/rules/keyword", url.Values{"value": {"Wordfence activity"}})
	if !strings.Contains(get(t, srv.URL), "Wordfence activity") {
		t.Fatal("keyword was not on the page")
	}
	rejected := post(t, srv.URL+"/rules/sender", url.Values{"value": {"not-an-address"}})
	if !strings.Contains(rejected, "full sender address") {
		t.Fatal("a bad sender was accepted")
	}
	post(t, srv.URL+"/rules/sender", url.Values{"value": {"cron@mail.example.com"}})
	post(t, srv.URL+"/criterion", url.Values{"criterion": {"samo spam"}})
	loaded, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.Criterion != "samo spam" || loaded.Senders[0] != "cron@mail.example.com" {
		t.Fatalf("config = %#v", loaded)
	}

	post(t, srv.URL+"/account/delete", nil)
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("config still exists: %v", err)
	}
}

func TestPreviewAndApply(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg := config.Default()
	cfg.IMAP.Host = "imap.example.com"
	cfg.IMAP.Username = "user@example.com"
	cfg.IMAP.Password = "secret"
	if err := config.Save(cfg); err != nil {
		t.Fatal(err)
	}
	app := New(cfg)
	box := &fakeBox{msgs: []decide.Message{
		{UID: 7, From: "root@mail.example.com", Subject: "Cron <root@mail> /etc/cron.daily", Body: "All jobs completed OK"},
		{UID: 8, From: "Ana <ana@client.example>", Subject: "February proposal", Body: "see attached"},
	}}
	app.ready = true
	app.dial = func(config.IMAP) (sweep.Mailbox, error) { return box, nil }
	app.decideFn = func(_ context.Context, _, state, _ string, full bool) (string, float64, error) {
		if strings.Contains(state, "February proposal") {
			return "keep", 0.95, nil
		}
		if !full {
			t.Fatal("cron was sent to the subject model")
		}
		return "drop", 0.90, nil
	}
	srv := httptest.NewServer(app.Handler())
	defer srv.Close()

	page := post(t, srv.URL+"/preview", nil)
	if !strings.Contains(page, "The mailbox was not changed") || !strings.Contains(page, "to Trash") || !strings.Contains(page, "keep") {
		t.Fatalf("preview:\n%s", page)
	}
	if len(box.trashed) != 0 {
		t.Fatal("preview changed the mailbox")
	}
	denied := post(t, srv.URL+"/apply", nil)
	if !strings.Contains(denied, "Confirm the move") {
		t.Fatalf("apply without confirmation:\n%s", denied)
	}
	applied := post(t, srv.URL+"/apply", url.Values{"confirm": {"yes"}})
	if !strings.Contains(applied, "moved") {
		t.Fatalf("apply:\n%s", applied)
	}
	if len(box.trashed) != 1 || box.trashed[0] != 7 {
		t.Fatalf("trash = %v", box.trashed)
	}
}

type fakeBox struct {
	msgs    []decide.Message
	trashed []uint32
}

func (f *fakeBox) List(context.Context) ([]decide.Message, error) { return f.msgs, nil }
func (f *fakeBox) Body(_ context.Context, uid uint32) (string, error) {
	for _, msg := range f.msgs {
		if msg.UID == uid {
			return msg.Body, nil
		}
	}
	return "", nil
}
func (f *fakeBox) Trash(_ context.Context, uids []uint32) error {
	f.trashed = append(f.trashed, uids...)
	return nil
}

func get(t *testing.T, rawURL string) string {
	t.Helper()
	res, err := http.Get(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("GET %s = %d\n%s", rawURL, res.StatusCode, body)
	}
	return string(body)
}

func post(t *testing.T, rawURL string, form url.Values) string {
	t.Helper()
	res, err := http.PostForm(rawURL, form)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		t.Fatal(err)
	}
	if res.StatusCode != http.StatusOK {
		t.Fatalf("POST %s = %d\n%s", rawURL, res.StatusCode, body)
	}
	return string(body)
}
