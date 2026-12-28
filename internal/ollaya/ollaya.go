package ollaya

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const DefaultBaseURL = "http://127.0.0.1:11435"

type Client struct {
	BaseURL  string
	HTTP     *http.Client
	OnStatus func(string)

	mu          sync.Mutex
	composeFile string
	down        func(ctx context.Context, composeFile string) error
}

func New(baseURL string) *Client {
	baseURL = strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	return &Client{
		BaseURL: baseURL,
		HTTP: &http.Client{
			Timeout: 2 * time.Minute,
		},
	}
}

type EnsureOptions struct {
	Models      []string
	ComposeFile string
	Up          func(ctx context.Context, composeFile string) error
	Down        func(ctx context.Context, composeFile string) error
}

func (c *Client) Ensure(ctx context.Context, opt EnsureOptions) error {
	file := opt.ComposeFile
	if file == "" {
		if found, err := FindCompose(); err == nil {
			file = found
		}
	}
	c.mu.Lock()
	c.composeFile = file
	c.down = opt.Down
	c.mu.Unlock()

	if err := c.Ping(ctx); err != nil {
		if file == "" {
			findErr := errors.New("deploy/docker-compose.yml was not found")
			return fmt.Errorf("Ollaya is not responding and the compose file is missing: %w", findErr)
		}
		c.status("Starting the Ollaya container")
		up := opt.Up
		if up == nil {
			up = composeUp
		}
		if err := up(ctx, file); err != nil {
			return err
		}
		c.status("Waiting for Ollaya")
		if err := c.wait(ctx); err != nil {
			return err
		}
	}
	models := uniqueNonEmpty(opt.Models)
	c.status("Ollaya is up, checking models")
	for _, model := range models {
		if ok, err := c.hasModel(ctx, model); err == nil && ok {
			c.status("Model " + model + " already present")
		} else {
			c.status("Pulling " + model)
			if err := c.Pull(ctx, model); err != nil {
				return fmt.Errorf("pull %s: %w", model, err)
			}
		}
		c.status("Warming " + model)
		if err := c.Warm(ctx, model); err != nil {
			return fmt.Errorf("warm-up %s: %w", model, err)
		}
	}
	c.status("Ollaya ready. Model: " + strings.Join(models, ", "))
	return nil
}

// Shutdown stops and removes the Ollaya container defined in composeFile.
func (c *Client) Shutdown(ctx context.Context) error {
	c.mu.Lock()
	file := c.composeFile
	down := c.down
	c.mu.Unlock()

	if file == "" {
		found, err := FindCompose()
		if err != nil {
			return err
		}
		file = found
	}
	if down == nil {
		down = composeDown
	}
	return down(ctx, file)
}

func uniqueNonEmpty(models []string) []string {
	seen := make(map[string]bool, len(models))
	out := make([]string, 0, len(models))
	for _, m := range models {
		m = strings.TrimSpace(m)
		if m == "" || seen[m] {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
}

func (c *Client) hasModel(ctx context.Context, name string) (bool, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+"/api/tags", nil)
	if err != nil {
		return false, err
	}
	resp, err := c.http().Do(req)
	if err != nil {
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return false, fmt.Errorf("Ollaya status %d", resp.StatusCode)
	}
	var out struct {
		Models []struct {
			Name  string `json:"name"`
			Model string `json:"model"`
		} `json:"models"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		return false, err
	}
	want := strings.TrimSpace(name)
	for _, m := range out.Models {
		if strings.EqualFold(m.Name, want) || strings.EqualFold(m.Model, want) {
			return true, nil
		}
		if !strings.Contains(want, ":") && (strings.EqualFold(m.Name, want+":latest") || strings.EqualFold(m.Model, want+":latest")) {
			return true, nil
		}
	}
	return false, nil
}

func (c *Client) Ping(ctx context.Context) error {
	pingClient := &http.Client{Timeout: 3 * time.Second}
	if err := c.checkOK(ctx, pingClient, "/api/ready"); err == nil {
		return nil
	}
	return c.checkOK(ctx, pingClient, "/api/tags")
}

func (c *Client) checkOK(ctx context.Context, client *http.Client, path string) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.BaseURL+path, nil)
	if err != nil {
		return err
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	io.Copy(io.Discard, resp.Body)
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("Ollaya %s status %d", path, resp.StatusCode)
	}
	return nil
}

func (c *Client) wait(ctx context.Context) error {
	deadline := time.Now().Add(60 * time.Second)
	var last error
	attempt := 0
	for time.Now().Before(deadline) {
		if err := ctx.Err(); err != nil {
			return err
		}
		last = c.Ping(ctx)
		if last == nil {
			return nil
		}
		attempt++
		if attempt == 3 || attempt%5 == 0 {
			c.status(fmt.Sprintf("Waiting for Ollaya at %s (%s)", c.BaseURL, trim(last.Error())))
		}
		timer := time.NewTimer(time.Second)
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
	if last == nil {
		last = errors.New("no response")
	}
	return fmt.Errorf("Ollaya did not respond at %s: %w", c.BaseURL, last)
}

func (c *Client) Pull(ctx context.Context, model string) error {
	payload, err := json.Marshal(map[string]any{"model": model, "name": model, "stream": true})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/api/pull", bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.pullClient().Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 1024))
		return fmt.Errorf("status %d: %s", resp.StatusCode, trim(string(body)))
	}
	dec := json.NewDecoder(resp.Body)
	for {
		var line struct {
			Status string `json:"status"`
			Error  string `json:"error"`
		}
		if err := dec.Decode(&line); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if line.Error != "" {
			return errors.New(line.Error)
		}
		if line.Status != "" {
			c.status(model + ": " + line.Status)
		}
	}
}

func (c *Client) Warm(ctx context.Context, model string) error {
	_, _, err := c.Decide(ctx, model, "From: ping@example.com\nSubject: Test message", "Keep important emails, drop spam.", false)
	return err
}

// Decide calls Ollaya's System 1 endpoint (POST /v1/systemone) and returns the
// chosen action ("drop", "keep", or "read") along with its calibrated probability.
func (c *Client) Decide(ctx context.Context, model, state, criterion string, full bool) (string, float64, error) {
	current := state
	for attempt := 0; attempt < 3; attempt++ {
		choice, prob, truncated, err := c.decideOnce(ctx, model, current, criterion, full)
		if !truncated || attempt == 2 || len(current) <= 400 {
			return choice, prob, err
		}
		current = shrinkUTF8(current, len(current)*6/10, 400)
	}
	return "", 0, errors.New("state truncated")
}

func (c *Client) decideOnce(ctx context.Context, model, state, criterion string, full bool) (string, float64, bool, error) {
	criteria := map[string]string{
		"drop": "Spam, marketing, promotions, discounts, newsletters, social alerts, bulk notifications. | Spam, reklame, akcije, popusti, promocije, bilteni, masovne notifikacije.",
		"keep": "Personal or business email, client messages, invoices, orders, receipts, activations, verification codes, licenses, account/client settings, action requests. | Lični i poslovni mejlovi, klijenti, računi, fakture, porudžbine, aktivacije, kodovi, licence, podešavanja naloga.",
	}
	instructions := "Decide whether to drop or keep this email. | Odluči da li da obrišeš ili zadržiš mejl."
	if !full {
		criteria["read"] = "Uncertain from sender and subject alone; read body. | Nejasno iz naslova; pročitaj sadržaj."
		instructions = "Decide from sender and subject whether to drop, keep, or read the body. | Odluči na osnovu pošiljaoca i naslova."
	}
	if crit := strings.TrimSpace(criterion); crit != "" {
		instructions += " Criterion: " + crit
	}
	payload, err := json.Marshal(map[string]any{
		"model": model,
		"state": state,
		"questions": map[string]any{
			"action": map[string]any{
				"type":         "choice",
				"instructions": instructions,
				"criteria":     criteria,
			},
		},
	})
	if err != nil {
		return "", 0, false, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.BaseURL+"/v1/systemone", bytes.NewReader(payload))
	if err != nil {
		return "", 0, false, err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := c.http().Do(req)
	if err != nil {
		return "", 0, false, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return "", 0, false, err
	}
	if resp.StatusCode != http.StatusOK {
		msg := trim(string(body))
		if resp.StatusCode == http.StatusUnprocessableEntity && strings.Contains(msg, "STATE_TRUNCATED") {
			return "", 0, true, fmt.Errorf("status %d: %s", resp.StatusCode, msg)
		}
		return "", 0, false, fmt.Errorf("status %d: %s", resp.StatusCode, msg)
	}
	var out struct {
		Answers map[string]struct {
			Choice        string             `json:"choice"`
			Confidence    float64            `json:"confidence"`
			Probabilities map[string]float64 `json:"probabilities"`
		} `json:"answers"`
		Error string `json:"error"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", 0, false, err
	}
	if out.Error != "" {
		return "", 0, false, errors.New(out.Error)
	}
	ans, ok := out.Answers["action"]
	if !ok || strings.TrimSpace(ans.Choice) == "" {
		return "", 0, false, errors.New("empty decision response")
	}
	choice := strings.ToLower(strings.TrimSpace(ans.Choice))
	prob := ans.Probabilities[choice]
	if prob == 0 {
		prob = ans.Confidence
	}
	return choice, prob, false, nil
}

func shrinkUTF8(s string, target, minLen int) string {
	if target < minLen {
		target = minLen
	}
	if len(s) <= target {
		return s
	}
	cut := target
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut]
}

func (c *Client) http() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return http.DefaultClient
}

func (c *Client) pullClient() *http.Client {
	return &http.Client{}
}

func (c *Client) status(text string) {
	if c.OnStatus != nil {
		c.OnStatus(text)
	}
}

func FindCompose() (string, error) {
	if p := strings.TrimSpace(os.Getenv("MAILSWEEP_COMPOSE")); p != "" {
		info, err := os.Stat(p)
		if err != nil {
			return "", err
		}
		if info.IsDir() {
			return "", fmt.Errorf("%s is a directory", p)
		}
		return p, nil
	}
	var starts []string
	if cwd, err := os.Getwd(); err == nil {
		starts = append(starts, cwd)
	}
	if exe, err := os.Executable(); err == nil {
		starts = append(starts, filepath.Dir(exe))
	}
	for _, start := range starts {
		dir := start
		for i := 0; i < 6; i++ {
			cand := filepath.Join(dir, "deploy", "docker-compose.yml")
			info, err := os.Stat(cand)
			if err == nil && !info.IsDir() {
				return cand, nil
			}
			parent := filepath.Dir(dir)
			if parent == dir {
				break
			}
			dir = parent
		}
	}
	return "", errors.New("deploy/docker-compose.yml was not found")
}

func composeUp(ctx context.Context, file string) error {
	return runCompose(ctx, file, "up", "-d")
}

func composeDown(ctx context.Context, file string) error {
	return runCompose(ctx, file, "down")
}

func runCompose(ctx context.Context, file string, sub ...string) error {
	attempts := [][]string{
		append([]string{"docker", "compose", "-f", file}, sub...),
		append([]string{"docker-compose", "-f", file}, sub...),
	}
	var last error
	missing := 0
	for _, args := range attempts {
		cmd := exec.CommandContext(ctx, args[0], args[1:]...)
		out, err := cmd.CombinedOutput()
		if err == nil {
			return nil
		}
		if errors.Is(err, exec.ErrNotFound) {
			missing++
			last = fmt.Errorf("%s is not installed", args[0])
			continue
		}
		last = fmt.Errorf("%s: %s", strings.Join(args, " "), trim(string(out)+" "+err.Error()))
		if len(args) > 1 && args[1] == "compose" && bytes.Contains(out, []byte("unknown command")) {
			continue
		}
		return last
	}
	if missing == len(attempts) {
		return errors.New("Docker is not installed. Install Docker and start the program again.")
	}
	if last == nil {
		last = errors.New("Docker is not installed")
	}
	return last
}

func trim(s string) string {
	s = strings.TrimSpace(s)
	if len(s) <= 800 {
		return s
	}
	return s[len(s)-800:]
}
