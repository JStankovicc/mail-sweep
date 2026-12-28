package decide

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMatchKeywordAndSender(t *testing.T) {
	msg := Message{From: "Wordfence <alerts@example.com>", Subject: "Weekly Wordfence activity"}
	reason, ok := MatchRule(msg, Rules{SubjectKeywords: []string{"wordfence"}})
	if !ok || !strings.Contains(reason, "wordfence") {
		t.Fatalf("keyword: %v %q", ok, reason)
	}
	reason, ok = MatchRule(msg, Rules{Senders: []string{"Alerts@Example.com"}})
	if !ok || !strings.Contains(reason, "alerts@example.com") {
		t.Fatalf("sender: %v %q", ok, reason)
	}
	if _, ok := MatchRule(msg, Rules{}); ok {
		t.Fatal("empty rules must not match")
	}
}

func TestKeywordSkipsModels(t *testing.T) {
	opt := Options{
		Rules: Rules{SubjectKeywords: []string{"sale"}},
		Decide: func(context.Context, string, string, string, bool) (string, float64, error) {
			t.Fatal("model should not be called")
			return "", 0, nil
		},
	}
	out := Classify(context.Background(), Message{Subject: "Weekend sale"}, opt)
	if out.Action != ActionDrop {
		t.Fatalf("action = %s (%s)", out.Action, out.Reason)
	}
}

func TestSubjectDropDoesNotReadBody(t *testing.T) {
	opt := Options{
		SubjectModel: "subject",
		FullModel:    "full",
		Decide: func(_ context.Context, model, _, _ string, full bool) (string, float64, error) {
			if model != "subject" || full {
				t.Fatalf("unexpected call: model=%s full=%v", model, full)
			}
			return "drop", 0.90, nil
		},
		FetchBody: func(context.Context) (string, error) {
			t.Fatal("body should not be fetched")
			return "", nil
		},
	}
	out := Classify(context.Background(), Message{From: "a@example.com", Subject: "You won a prize"}, opt)
	if out.Action != ActionDrop {
		t.Fatalf("action = %s (%s)", out.Action, out.Reason)
	}
}

func TestBrokenSubjectResponseStays(t *testing.T) {
	opt := Options{
		SubjectModel: "subject",
		Decide: func(context.Context, string, string, string, bool) (string, float64, error) {
			return "unknown", 0.9, nil
		},
	}
	out := Classify(context.Background(), Message{Subject: "Zdravo"}, opt)
	if out.Action != ActionKeep {
		t.Fatalf("action = %s", out.Action)
	}
}

func TestModelErrorStays(t *testing.T) {
	opt := Options{
		SubjectModel: "subject",
		Decide: func(context.Context, string, string, string, bool) (string, float64, error) {
			return "", 0, context.DeadlineExceeded
		},
	}
	out := Classify(context.Background(), Message{Subject: "Zdravo"}, opt)
	if out.Action != ActionKeep {
		t.Fatalf("action = %s", out.Action)
	}
}

func TestCronFixtures(t *testing.T) {
	okBody := bodyOf(t, "cron-ok.eml")
	errBody := bodyOf(t, "cron-error.eml")
	if ReportHasProblem(okBody) {
		t.Fatalf("clean cron marked as a problem: %q", okBody)
	}
	if !ReportHasProblem(errBody) {
		t.Fatalf("cron with an error was not a problem: %q", errBody)
	}

	classify := func(body string) Outcome {
		return Classify(context.Background(), Message{
			From:    "Cron Daemon <root@mail.example.com>",
			Subject: "Cron <root@mail> /etc/cron.daily",
			Body:    body,
		}, Options{
			Criterion:    "spam",
			SubjectModel: "subject",
			FullModel:    "full",
			Decide: func(_ context.Context, model, _, _ string, _ bool) (string, float64, error) {
				t.Fatalf("cron report should be handled deterministically, not sent to model %s", model)
				return "", 0, nil
			},
		})
	}

	okOut := classify(okBody)
	if okOut.Action != ActionDrop {
		t.Fatalf("clean cron = %s (%s)", okOut.Action, okOut.Reason)
	}
	errOut := classify(errBody)
	if errOut.Action != ActionKeep {
		t.Fatalf("cron with an error = %s (%s)", errOut.Action, errOut.Reason)
	}
}

func TestDecideFuncConfidenceGuard(t *testing.T) {
	// Low-probability subject drop escalates to full body check.
	escalated := false
	out := Classify(context.Background(), Message{
		From:    "promo@example.com",
		Subject: "Maybe spam",
		Body:    "Special discount 50% off today",
	}, Options{
		SubjectModel: "laya:multilingual",
		FullModel:    "laya:multilingual",
		Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
			if !full {
				return "drop", 0.55, nil
			}
			escalated = true
			return "drop", 0.68, nil
		},
	})
	if !escalated || out.Action != ActionDrop {
		t.Fatalf("escalated=%v out=%s (%s), want escalated=true and drop", escalated, out.Action, out.Reason)
	}

	// Low-probability full drop stays keep.
	out = Classify(context.Background(), Message{
		From:    "promo@example.com",
		Subject: "Ambiguous",
		Body:    "Some body",
	}, Options{
		SubjectModel: "laya:multilingual",
		FullModel:    "laya:multilingual",
		Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
			if !full {
				return "read", 0.5, nil
			}
			return "drop", 0.55, nil
		},
	})
	if out.Action != ActionKeep || !strings.Contains(out.Reason, "low confidence") {
		t.Fatalf("low confidence full drop = %s (%s), want keep", out.Action, out.Reason)
	}

	// Full drop >= 0.60 probability drops.
	out = Classify(context.Background(), Message{
		From:    "promo@example.com",
		Subject: "Definitely spam",
		Body:    "Buy now!",
	}, Options{
		SubjectModel: "laya:multilingual",
		FullModel:    "laya:multilingual",
		Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
			if !full {
				return "read", 0.5, nil
			}
			return "drop", 0.68, nil
		},
	})
	if out.Action != ActionDrop {
		t.Fatalf("0.68 full drop = %s (%s), want drop", out.Action, out.Reason)
	}
}

func TestOldErrorReportCanBeDropped(t *testing.T) {
	errBody := bodyOf(t, "cron-error.eml")
	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	opt := Options{
		Criterion:    "remove old errors",
		SubjectModel: "subject",
		FullModel:    "full",
		Now:          func() time.Time { return now },
		Decide: func(_ context.Context, model, _, _ string, _ bool) (string, float64, error) {
			t.Fatalf("cron report should be handled deterministically, not sent to model %s", model)
			return "", 0, nil
		},
	}

	recentOut := Classify(context.Background(), Message{
		From:    "Cron Daemon <root@mail.example.com>",
		Subject: "Cron <root@mail> /etc/cron.daily",
		Date:    now.Add(-12 * time.Hour),
		Body:    errBody,
	}, opt)
	if recentOut.Action != ActionKeep {
		t.Fatalf("recent error cron = %s (%s), want keep", recentOut.Action, recentOut.Reason)
	}

	oldOpt := opt
	oldOpt.FetchBody = func(context.Context) (string, error) {
		t.Fatal("old report (>48h) should be dropped without fetching body")
		return "", nil
	}
	oldOut := Classify(context.Background(), Message{
		From:    "Cron Daemon <root@mail.example.com>",
		Subject: "Cron <root@mail> /etc/cron.daily",
		Date:    now.Add(-72 * time.Hour),
	}, oldOpt)
	if oldOut.Action != ActionDrop {
		t.Fatalf("old error cron = %s (%s), want drop", oldOut.Action, oldOut.Reason)
	}
}

func TestFullModelFailureStays(t *testing.T) {
	out := Classify(context.Background(), Message{
		From:    "sender@example.com",
		Subject: "Needs body inspection",
	}, Options{
		SubjectModel: "subject",
		FullModel:    "full",
		Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
			if !full {
				return "read", 0.5, nil
			}
			return "", 0, context.DeadlineExceeded
		},
		FetchBody: func(context.Context) (string, error) {
			return "Hello, please check this", nil
		},
	})
	if out.Action != ActionKeep || !strings.Contains(out.Reason, "full model did not respond") {
		t.Fatalf("action = %s (%s), want keep with full model did not respond", out.Action, out.Reason)
	}
}

func TestClipHeadTail(t *testing.T) {
	head := "START_MARKER "
	tail := " END_MARKER"
	long := head + strings.Repeat("šđčćž ", 1000) + tail
	got := clipHeadTail(long, MaxModelBody)
	if len(got) > MaxModelBody {
		t.Fatalf("len(got) = %d > MaxModelBody (%d)", len(got), MaxModelBody)
	}
	if !strings.HasPrefix(got, head) {
		t.Fatalf("missing head prefix: %q", got[:40])
	}
	if !strings.HasSuffix(got, tail) {
		t.Fatalf("missing tail suffix: %q", got[len(got)-40:])
	}
	if !strings.Contains(got, "[...]") {
		t.Fatal("missing truncation separator")
	}
}

func TestProtectedInvoicesOrdersAndActivations(t *testing.T) {
	failModel := func(_ context.Context, model, _, _ string, _ bool) (string, float64, error) {
		t.Fatalf("protected message should not call model %s", model)
		return "", 0, nil
	}

	protectedCases := []struct {
		name    string
		subject string
		reason  string
	}{
		{"en invoice", "Invoice #2026-10", "protected: invoice/billing"},
		{"sr racun", "Elektronski račun za decembar", "protected: invoice/billing"},
		{"sr izvod", "Izvod po računu za decembar", "protected: invoice/billing"},
		{"sr predracun faktura", "Predračun / Faktura 45/2026", "protected: invoice/billing"},
		{"invoice overrides backup report", "Invoice for Cloud Backup", "protected: invoice/billing"},
		{"en order", "Your order #9921 has been confirmed", "protected: order/purchase"},
		{"sr porudzbina", "Potvrda porudžbine #441", "protected: order/purchase"},
		{"sr narudzbina", "Narudžbina je poslata", "protected: order/purchase"},
		{"en activation code", "Your activation code is 849201", "protected: activation/license"},
		{"sr aktivacija", "Kod za aktivaciju naloga", "protected: activation/license"},
		{"en license key", "License key for JetBrains", "protected: activation/license"},
		{"en software license", "Your Software License", "protected: activation/license"},
		{"en license renewal", "License renewal", "protected: activation/license"},
		{"sr obnova licence", "Obnova licence", "protected: activation/license"},
		{"sr verifikacioni kod", "Verifikacioni kod: 123456", "protected: activation/license"},
		{"client config settings", "Client config settings", "protected: config/credentials"},
		{"sr podesavanja mejl klijenta", "Podešavanja mejl klijenta", "protected: config/credentials"},
	}

	for _, tc := range protectedCases {
		t.Run(tc.name, func(t *testing.T) {
			out := Classify(context.Background(), Message{
				From:    "noreply@example.com",
				Subject: tc.subject,
			}, Options{
				SubjectModel: "subject",
				FullModel:    "full",
				Decide:       failModel,
			})
			if out.Action != ActionKeep || out.Reason != tc.reason {
				t.Fatalf("got %s (%q), want keep (%q)", out.Action, out.Reason, tc.reason)
			}
		})
	}

	now := time.Date(2026, 12, 25, 12, 0, 0, 0, time.UTC)
	cpanelOut := Classify(context.Background(), Message{
		From:    "cpanel@mail.example.com",
		Subject: "Mail Client Configuration Settings for user@example.com",
		Date:    now.Add(-10 * 24 * time.Hour),
	}, Options{
		Now:          func() time.Time { return now },
		SubjectModel: "subject",
		FullModel:    "full",
		Decide:       failModel,
	})
	if cpanelOut.Action != ActionKeep || cpanelOut.Reason != "protected: config/credentials" {
		t.Fatalf("old cpanel config got %s (%q), want keep (protected: config/credentials)", cpanelOut.Action, cpanelOut.Reason)
	}

	for _, tc := range []struct {
		body   string
		reason string
	}{
		{"Your activation code is 998811", "protected: activation/license"},
		{"Order #4412 confirmed", "protected: order/purchase"},
		{"Client configuration settings", "protected: config/credentials"},
		{"Software license details", "protected: activation/license"},
	} {
		out := Classify(context.Background(), Message{
			From:    "noreply@service.example",
			Subject: "Welcome",
		}, Options{
			SubjectModel: "subject",
			FullModel:    "full",
			Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
				if !full {
					return "read", 0.5, nil
				}
				t.Fatalf("body-protected message should not call full model")
				return "", 0, nil
			},
			FetchBody: func(context.Context) (string, error) {
				return tc.body, nil
			},
		})
		if out.Action != ActionKeep || out.Reason != tc.reason {
			t.Fatalf("body=%q got %s (%q), want keep (%q)", tc.body, out.Action, out.Reason, tc.reason)
		}
	}

	nonProtected := []struct {
		subject string
		body    string
	}{
		{"Novi računar na akciji -30%", ""},
		{"Order now and save 50%", ""},
		{"Weekly promo", "Click here in order to unsubscribe from this newsletter."},
	}
	for _, tc := range nonProtected {
		called := false
		out := Classify(context.Background(), Message{
			From:    "promo@shop.example",
			Subject: tc.subject,
		}, Options{
			SubjectModel: "subject",
			FullModel:    "full",
			Decide: func(_ context.Context, _, _, _ string, full bool) (string, float64, error) {
				called = true
				if tc.body != "" && !full {
					return "read", 0.5, nil
				}
				return "drop", 0.90, nil
			},
			FetchBody: func(context.Context) (string, error) {
				return tc.body, nil
			},
		})
		if !called || out.Action != ActionDrop {
			t.Fatalf("subject=%q called=%v got %s (%q), want model drop", tc.subject, called, out.Action, out.Reason)
		}
	}

	out := Classify(context.Background(), Message{
		From:    "billing@example.com",
		Subject: "Invoice #2026-99",
	}, Options{
		Rules:  Rules{SubjectKeywords: []string{"invoice"}},
		Decide: failModel,
	})
	if out.Action != ActionDrop {
		t.Fatalf("explicit rule override got %s (%q), want drop", out.Action, out.Reason)
	}
}

func bodyOf(t *testing.T, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	parts := strings.SplitN(string(raw), "\n\n", 2)
	if len(parts) != 2 {
		t.Fatalf("%s has no body", name)
	}
	return strings.TrimSpace(parts[1])
}
