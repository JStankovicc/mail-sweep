package web

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"html/template"
	"log"
	"net"
	"net/http"
	"net/mail"
	"strconv"
	"strings"
	"sync"

	"github.com/JStankovicc/mail-sweep/internal/config"
	"github.com/JStankovicc/mail-sweep/internal/decide"
	"github.com/JStankovicc/mail-sweep/internal/imapclient"
	"github.com/JStankovicc/mail-sweep/internal/ollaya"
	"github.com/JStankovicc/mail-sweep/internal/sweep"
)

//go:embed assets/index.html
var assets embed.FS

type App struct {
	mu         sync.Mutex
	cfg        config.Config
	bootDetail string
	bootErr    string
	ready      bool
	running    bool
	phase      string
	runErr     string
	done       int
	total      int
	notice     string
	errMsg     string
	ran        bool
	mode       string
	results    []sweep.Result
	decideFn   decide.DecideFunc
	ollaya     *ollaya.Client
	dial       func(config.IMAP) (sweep.Mailbox, error)
	tmpl       *template.Template
}

func New(cfg config.Config) *App {
	tmpl := template.Must(template.ParseFS(assets, "assets/index.html"))
	return &App{
		cfg:        cfg,
		bootDetail: "Checking Ollaya.",
		dial:       dialIMAP,
		tmpl:       tmpl,
	}
}

func dialIMAP(account config.IMAP) (sweep.Mailbox, error) {
	if strings.TrimSpace(account.Host) == "" || strings.TrimSpace(account.Username) == "" || account.Password == "" {
		return nil, errors.New("enter the host, username, and password, then save")
	}
	if account.Port < 1 || account.Port > 65535 {
		return nil, errors.New("the port is invalid")
	}
	return imapclient.Connect(account.Host, account.Port, account.Username, account.Password, true)
}

func (a *App) FlashError(msg string) {
	a.mu.Lock()
	a.errMsg = msg
	a.mu.Unlock()
}

func (a *App) Boot(ctx context.Context) {
	a.mu.Lock()
	base := a.cfg.Models.BaseURL
	models := []string{a.cfg.Models.Subject, a.cfg.Models.Full}
	a.mu.Unlock()

	client := ollaya.New(base)
	a.mu.Lock()
	a.ollaya = client
	a.mu.Unlock()
	client.OnStatus = func(text string) {
		log.Print(text)
		a.mu.Lock()
		a.bootDetail = text
		a.mu.Unlock()
	}
	err := client.Ensure(ctx, ollaya.EnsureOptions{Models: models})
	a.mu.Lock()
	defer a.mu.Unlock()
	if err != nil {
		a.ready = false
		a.bootErr = err.Error()
		a.bootDetail = "Model is not ready."
		return
	}
	a.decideFn = client.Decide
	a.ready = true
	a.bootErr = ""
	a.bootDetail = "Ollaya ready."
}

// Shutdown stops and removes the Ollaya container.
func (a *App) Shutdown(ctx context.Context) error {
	a.mu.Lock()
	client := a.ollaya
	a.mu.Unlock()
	if client == nil {
		client = ollaya.New(a.cfg.Models.BaseURL)
	}
	return client.Shutdown(ctx)
}

func (a *App) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /", a.index)
	mux.HandleFunc("POST /account", a.saveAccount)
	mux.HandleFunc("POST /account/delete", a.deleteAccount)
	mux.HandleFunc("POST /criterion", a.saveCriterion)
	mux.HandleFunc("POST /rules/keyword", a.addKeyword)
	mux.HandleFunc("POST /rules/sender", a.addSender)
	mux.HandleFunc("POST /rules/keyword/delete", a.deleteKeyword)
	mux.HandleFunc("POST /rules/sender/delete", a.deleteSender)
	mux.HandleFunc("POST /preview", func(w http.ResponseWriter, r *http.Request) {
		a.run(w, r, false)
	})
	mux.HandleFunc("POST /apply", func(w http.ResponseWriter, r *http.Request) {
		a.run(w, r, true)
	})
	mux.HandleFunc("GET /api/status", a.status)
	return localOnly(mux)
}

func localOnly(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host := r.Host
		if h, _, err := net.SplitHostPort(r.Host); err == nil {
			host = h
		}
		if host != "localhost" && host != "127.0.0.1" && host != "::1" {
			http.Error(w, "this page is only available on this machine", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (a *App) index(w http.ResponseWriter, r *http.Request) {
	a.render(w, http.StatusOK)
}

func (a *App) saveAccount(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.fail(w, r, "the form could not be read")
		return
	}
	host := strings.TrimSpace(r.FormValue("host"))
	username := strings.TrimSpace(r.FormValue("username"))
	password := r.FormValue("password")
	port, err := strconv.Atoi(strings.TrimSpace(r.FormValue("port")))
	if err != nil || port < 1 || port > 65535 || host == "" || username == "" {
		a.fail(w, r, "Host, port, and username are required.")
		return
	}
	a.mu.Lock()
	a.cfg.IMAP.Host = host
	a.cfg.IMAP.Port = port
	a.cfg.IMAP.Username = username
	if password != "" {
		a.cfg.IMAP.Password = password
	}
	if a.cfg.IMAP.Password == "" {
		a.mu.Unlock()
		a.fail(w, r, "A password is required the first time you save.")
		return
	}
	cfg := a.cfg
	a.mu.Unlock()
	if err := config.Save(cfg); err != nil {
		a.fail(w, r, "Save failed: "+err.Error())
		return
	}
	a.ok(w, r, "Mail access was saved to disk.")
}

func (a *App) deleteAccount(w http.ResponseWriter, r *http.Request) {
	if err := config.Delete(); err != nil {
		a.fail(w, r, "Delete failed: "+err.Error())
		return
	}
	a.mu.Lock()
	a.cfg = config.Default()
	a.results = nil
	a.ran = false
	a.mu.Unlock()
	a.ok(w, r, "config.json was deleted.")
}

func (a *App) saveCriterion(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		a.fail(w, r, "the form could not be read")
		return
	}
	text := strings.TrimSpace(r.FormValue("criterion"))
	if text == "" {
		a.fail(w, r, "The criterion cannot be empty.")
		return
	}
	a.mu.Lock()
	a.cfg.Criterion = text
	cfg := a.cfg
	a.mu.Unlock()
	if err := config.Save(cfg); err != nil {
		a.fail(w, r, "Save failed: "+err.Error())
		return
	}
	a.ok(w, r, "The criterion was saved.")
}

func (a *App) addKeyword(w http.ResponseWriter, r *http.Request) {
	a.addRule(w, r, true)
}

func (a *App) addSender(w http.ResponseWriter, r *http.Request) {
	a.addRule(w, r, false)
}

func (a *App) addRule(w http.ResponseWriter, r *http.Request, keyword bool) {
	if err := r.ParseForm(); err != nil {
		a.fail(w, r, "the form could not be read")
		return
	}
	value := strings.TrimSpace(r.FormValue("value"))
	if value == "" {
		a.fail(w, r, "The value is empty.")
		return
	}
	if len(value) > 200 {
		a.fail(w, r, "The value is too long.")
		return
	}
	if !keyword {
		addr, err := mail.ParseAddress(value)
		if err != nil || !strings.Contains(addr.Address, "@") {
			a.fail(w, r, "Enter a full sender address.")
			return
		}
		value = addr.Address
	}
	a.mu.Lock()
	list := a.cfg.SubjectKeywords
	if !keyword {
		list = a.cfg.Senders
	}
	for _, have := range list {
		if strings.EqualFold(have, value) {
			a.mu.Unlock()
			a.fail(w, r, "That entry already exists.")
			return
		}
	}
	if len(list) >= 100 {
		a.mu.Unlock()
		a.fail(w, r, "The list is full.")
		return
	}
	if keyword {
		a.cfg.SubjectKeywords = append(a.cfg.SubjectKeywords, value)
	} else {
		a.cfg.Senders = append(a.cfg.Senders, value)
	}
	cfg := a.cfg
	a.mu.Unlock()
	if err := config.Save(cfg); err != nil {
		a.fail(w, r, "Save failed: "+err.Error())
		return
	}
	a.ok(w, r, "The rule was saved.")
}

func (a *App) deleteKeyword(w http.ResponseWriter, r *http.Request) {
	a.deleteRule(w, r, true)
}

func (a *App) deleteSender(w http.ResponseWriter, r *http.Request) {
	a.deleteRule(w, r, false)
}

func (a *App) deleteRule(w http.ResponseWriter, r *http.Request, keyword bool) {
	if err := r.ParseForm(); err != nil {
		a.fail(w, r, "the form could not be read")
		return
	}
	value := r.FormValue("value")
	a.mu.Lock()
	if keyword {
		a.cfg.SubjectKeywords = removeFold(a.cfg.SubjectKeywords, value)
	} else {
		a.cfg.Senders = removeFold(a.cfg.Senders, value)
	}
	cfg := a.cfg
	a.mu.Unlock()
	if err := config.Save(cfg); err != nil {
		a.fail(w, r, "Save failed: "+err.Error())
		return
	}
	a.redirect(w, r)
}

func (a *App) run(w http.ResponseWriter, r *http.Request, apply bool) {
	if apply && r.FormValue("confirm") != "yes" {
		a.fail(w, r, "Confirm the move to Trash.")
		return
	}
	a.mu.Lock()
	if !a.ready || a.decideFn == nil {
		a.mu.Unlock()
		a.fail(w, r, "The model is not ready yet.")
		return
	}
	if a.running {
		a.mu.Unlock()
		a.fail(w, r, "A run is already in progress.")
		return
	}
	cfg := a.cfg
	decFn := a.decideFn
	dial := a.dial
	a.running = true
	a.runErr = ""
	a.phase = "Connecting to IMAP (" + cfg.IMAP.Host + ")..."
	a.results = nil
	a.ran = true
	if apply {
		a.mode = "Apply"
	} else {
		a.mode = "Preview"
	}
	a.done = 0
	a.total = 0
	a.mu.Unlock()

	defer func() {
		a.mu.Lock()
		a.running = false
		a.mu.Unlock()
	}()

	box, err := dial(cfg.IMAP)
	if err != nil {
		msg := "IMAP connection failed: " + err.Error()
		log.Print(msg)
		a.mu.Lock()
		a.runErr = msg
		a.phase = "Failed."
		a.mu.Unlock()
		a.fail(w, r, msg)
		return
	}
	defer boxClose(box)

	results, err := sweep.Run(r.Context(), sweep.Request{
		Criterion:    cfg.Criterion,
		Rules:        decide.Rules{SubjectKeywords: cfg.SubjectKeywords, Senders: cfg.Senders},
		SubjectModel: cfg.Models.Subject,
		FullModel:    cfg.Models.Full,
		Decide:       decFn,
		Apply:        apply,
		Box:          box,
		Status: func(text string) {
			a.mu.Lock()
			a.phase = text
			a.mu.Unlock()
		},
		OnResult: func(res sweep.Result) {
			a.mu.Lock()
			a.results = append(a.results, res)
			a.mu.Unlock()
		},
		Progress: func(done, total int) {
			a.mu.Lock()
			a.done = done
			a.total = total
			a.mu.Unlock()
		},
	})
	a.mu.Lock()
	a.results = results
	a.ran = true
	if apply {
		a.mode = "Apply"
	} else {
		a.mode = "Preview"
	}
	if err != nil {
		msg := "The run did not finish: " + err.Error()
		log.Print(msg)
		a.runErr = msg
		a.phase = "Failed."
		a.mu.Unlock()
		a.fail(w, r, msg)
		return
	}
	a.phase = "Done."
	a.mu.Unlock()
	a.redirect(w, r)
}

func (a *App) status(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	dropCount, keepCount, movedCount, errCount := countResults(a.results)
	payload := map[string]any{
		"ready":     a.ready,
		"detail":    a.detailLocked(),
		"phase":     a.phase,
		"error":     a.bootErr,
		"run_error": a.runErr,
		"running":   a.running,
		"done":      a.done,
		"total":     a.total,
		"to_trash":  dropCount,
		"moved":     movedCount,
		"kept":      keepCount,
		"errors":    errCount,
	}
	a.mu.Unlock()
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	json.NewEncoder(w).Encode(payload)
}

func (a *App) detailLocked() string {
	if a.running {
		if a.total > 0 {
			return fmt.Sprintf("Run %d of %d — %s", a.done, a.total, a.phase)
		}
		if a.phase != "" {
			return a.phase
		}
		return "Starting run..."
	}
	if a.bootDetail == "" {
		return "Checking Ollaya."
	}
	return a.bootDetail
}

type row struct {
	From    string
	Subject string
	Reason  string
	Label   string
	Class   string
	Kind    string
}

type view struct {
	BootDetail  string
	BootErr     string
	Ready       bool
	Running     bool
	Phase       string
	RunErr      string
	Notice      string
	Err         string
	HasPassword bool
	Host        string
	Port        int
	Username    string
	Keywords    []string
	Senders     []string
	Criterion   string
	Ran         bool
	Mode        string
	Summary     string
	TotalCount  int
	DropCount   int
	MovedCount  int
	KeepCount   int
	ErrCount    int
	Results     []row
}

func (a *App) render(w http.ResponseWriter, code int) {
	a.mu.Lock()
	dropCount, keepCount, movedCount, errCount := countResults(a.results)
	v := view{
		BootDetail:  a.detailLocked(),
		BootErr:     a.bootErr,
		Ready:       a.ready && !a.running,
		Running:     a.running,
		Phase:       a.phase,
		RunErr:      a.runErr,
		Notice:      a.notice,
		Err:         a.errMsg,
		HasPassword: a.cfg.IMAP.Password != "",
		Host:        a.cfg.IMAP.Host,
		Port:        a.cfg.IMAP.Port,
		Username:    a.cfg.IMAP.Username,
		Keywords:    append([]string(nil), a.cfg.SubjectKeywords...),
		Senders:     append([]string(nil), a.cfg.Senders...),
		Criterion:   a.cfg.Criterion,
		Ran:         a.ran,
		Mode:        a.mode,
		Summary:     summarize(a.mode, a.results),
		TotalCount:  len(a.results),
		DropCount:   dropCount,
		MovedCount:  movedCount,
		KeepCount:   keepCount,
		ErrCount:    errCount,
	}
	for _, result := range a.results {
		label, class, kind := "keep", "keep", "keep"
		if isRowError(result.Reason) {
			label, class, kind = "error (kept)", "warn", "error"
		} else if result.Action == decide.ActionDrop {
			label, class, kind = "to Trash", "drop", "drop"
			if a.mode == "Apply" && result.Moved {
				label = "moved"
			}
		}
		subject := result.Subject
		if subject == "" {
			subject = "(no subject)"
		}
		from := result.From
		if from == "" {
			from = "(unknown)"
		}
		v.Results = append(v.Results, row{
			From:    from,
			Subject: subject,
			Reason:  result.Reason,
			Label:   label,
			Class:   class,
			Kind:    kind,
		})
	}
	a.notice = ""
	a.errMsg = ""
	a.mu.Unlock()

	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(code)
	if err := a.tmpl.Execute(w, v); err != nil {
		log.Printf("template: %v", err)
	}
}

func isRowError(reason string) bool {
	r := strings.ToLower(reason)
	return strings.Contains(r, "did not respond") ||
		strings.Contains(r, "could not be read") ||
		strings.Contains(r, "not readable")
}

func countResults(results []sweep.Result) (drop, keep, moved, errs int) {
	for _, result := range results {
		if isRowError(result.Reason) {
			errs++
		}
		if result.Action == decide.ActionDrop {
			drop++
			if result.Moved {
				moved++
			}
		} else {
			keep++
		}
	}
	return
}

func summarize(mode string, results []sweep.Result) string {
	if mode == "" {
		return ""
	}
	drop, keep, moved := 0, 0, 0
	for _, result := range results {
		if result.Action == decide.ActionDrop {
			drop++
			if result.Moved {
				moved++
			}
		} else {
			keep++
		}
	}
	if mode == "Apply" {
		return fmt.Sprintf("Apply: %d moved to Trash, %d kept in the inbox.", moved, keep)
	}
	return fmt.Sprintf("Preview: %d to Trash, %d kept. The mailbox was not changed.", drop, keep)
}

func (a *App) ok(w http.ResponseWriter, r *http.Request, msg string) {
	a.mu.Lock()
	a.notice = msg
	a.mu.Unlock()
	a.redirect(w, r)
}

func (a *App) fail(w http.ResponseWriter, r *http.Request, msg string) {
	a.mu.Lock()
	a.errMsg = msg
	a.mu.Unlock()
	a.redirect(w, r)
}

func (a *App) redirect(w http.ResponseWriter, r *http.Request) {
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func removeFold(list []string, value string) []string {
	out := make([]string, 0, len(list))
	for _, item := range list {
		if strings.EqualFold(item, value) {
			continue
		}
		out = append(out, item)
	}
	return out
}

func boxClose(box sweep.Mailbox) {
	type closer interface{ Close() error }
	if c, ok := box.(closer); ok {
		c.Close()
	}
}
