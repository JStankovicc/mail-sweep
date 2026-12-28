package config

import (
	"os"
	"path/filepath"
	"testing"
)

func TestSaveLoadRoundTripAndMode(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	cfg := Default()
	cfg.IMAP.Host = "imap.example.com"
	cfg.IMAP.Username = "user@example.com"
	cfg.IMAP.Password = "secret"
	cfg.SubjectKeywords = []string{"Wordfence"}
	cfg.Senders = []string{"cron@mail.example.com"}
	if err := Save(cfg); err != nil {
		t.Fatal(err)
	}

	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("file mode = %o, want 0600", info.Mode().Perm())
	}
	dirInfo, err := os.Stat(filepath.Dir(path))
	if err != nil {
		t.Fatal(err)
	}
	if dirInfo.Mode().Perm() != 0o700 {
		t.Fatalf("directory mode = %o, want 0700", dirInfo.Mode().Perm())
	}

	loaded, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if loaded.IMAP.Password != "secret" {
		t.Fatalf("lozinka = %q", loaded.IMAP.Password)
	}
	if len(loaded.SubjectKeywords) != 1 || loaded.SubjectKeywords[0] != "Wordfence" {
		t.Fatalf("keywords = %#v", loaded.SubjectKeywords)
	}
	if loaded.Models.Subject != "laya:multilingual" || loaded.Models.Full != "laya:multilingual" {
		t.Fatalf("models = %#v", loaded.Models)
	}
}

func TestLoadMissingIsDefault(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IMAP.Host != "" || cfg.IMAP.Username != "" || cfg.IMAP.Port != 993 {
		t.Fatalf("default account = %#v", cfg.IMAP)
	}
	if cfg.Criterion == "" {
		t.Fatal("empty criterion")
	}
}

func TestLoadFallsBackToLegacyPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	oldDir := filepath.Join(dir, "inbox-cleanup")
	if err := os.MkdirAll(oldDir, 0o700); err != nil {
		t.Fatal(err)
	}
	data := []byte(`{"imap":{"host":"legacy.example.com","port":993,"username":"u@example.com","password":"pw"}}`)
	if err := os.WriteFile(filepath.Join(oldDir, "config.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := Load()
	if err != nil {
		t.Fatal(err)
	}
	if cfg.IMAP.Host != "legacy.example.com" || cfg.IMAP.Password != "pw" {
		t.Fatalf("legacy load = %#v", cfg.IMAP)
	}
}

func TestDeleteRemovesFile(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	if err := Save(Default()); err != nil {
		t.Fatal(err)
	}
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
	path, err := Path()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("file still exists: %v", err)
	}
	if err := Delete(); err != nil {
		t.Fatal(err)
	}
}
