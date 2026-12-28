package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

const DefaultCriterion = "Drop spam, cold outreach, marketing emails, promotional offers, discounts, newsletters, digests, social media alerts, low-value automated notifications, clean automated reports (cron, Wordfence, backup, certbot, logwatch), and automated error reports older than 48 hours. Keep all personal and business correspondence from real people, client or colleague messages, action requests, quotes, contracts, invoices, billing notices, receipts, payment confirmations, bank statements, orders, shipping or tracking updates, account activations, verification/OTP/2FA codes, password resets, software licenses, and client, server, or account configuration details and credentials. Also keep recent automated reports (under 48 hours old) if they contain an error, warning, or failure. When uncertain, keep the message."

type Config struct {
	IMAP            IMAP     `json:"imap"`
	Models          Models   `json:"models"`
	Criterion       string   `json:"criterion"`
	SubjectKeywords []string `json:"subject_keywords"`
	Senders         []string `json:"senders"`
}

type IMAP struct {
	Host     string `json:"host"`
	Port     int    `json:"port"`
	Username string `json:"username"`
	Password string `json:"password"`
}

type Models struct {
	Subject string `json:"subject"`
	Full    string `json:"full"`
	BaseURL string `json:"base_url"`
}

func Default() Config {
	return Config{
		IMAP: IMAP{
			Port: 993,
		},
		Models: Models{
			Subject: "laya:multilingual",
			Full:    "laya:multilingual",
			BaseURL: "http://127.0.0.1:11435",
		},
		Criterion:       DefaultCriterion,
		SubjectKeywords: []string{},
		Senders:         []string{},
	}
}

func Path() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "mail-sweep", "config.json"), nil
}

func legacyPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "inbox-cleanup", "config.json"), nil
}

func Load() (Config, error) {
	path, err := Path()
	if err != nil {
		return Config{}, err
	}
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		if oldPath, pathErr := legacyPath(); pathErr == nil {
			if oldRaw, oldErr := os.ReadFile(oldPath); oldErr == nil {
				raw, err = oldRaw, nil
			}
		}
	}
	if errors.Is(err, os.ErrNotExist) {
		return Default(), nil
	}
	if err != nil {
		return Config{}, err
	}
	cfg := Default()
	if err := json.Unmarshal(raw, &cfg); err != nil {
		return Config{}, fmt.Errorf("config.json: %w", err)
	}
	cfg = normalize(cfg)
	return cfg, nil
}

func Save(cfg Config) error {
	cfg = normalize(cfg)
	path, err := Path()
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		return err
	}
	raw, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}
	raw = append(raw, '\n')
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o600); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		os.Remove(tmp)
		return err
	}
	return os.Chmod(path, 0o600)
}

func Delete() error {
	path, err := Path()
	if err != nil {
		return err
	}
	err = os.Remove(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func normalize(cfg Config) Config {
	base := Default()
	if cfg.IMAP.Host == "" {
		cfg.IMAP.Host = base.IMAP.Host
	}
	if cfg.IMAP.Port == 0 {
		cfg.IMAP.Port = base.IMAP.Port
	}
	if cfg.IMAP.Username == "" {
		cfg.IMAP.Username = base.IMAP.Username
	}
	if cfg.Models.Subject == "" {
		cfg.Models.Subject = base.Models.Subject
	}
	if cfg.Models.Full == "" {
		cfg.Models.Full = base.Models.Full
	}
	if cfg.Models.BaseURL == "" {
		cfg.Models.BaseURL = base.Models.BaseURL
	}
	if cfg.Criterion == "" {
		cfg.Criterion = base.Criterion
	}
	if cfg.SubjectKeywords == nil {
		cfg.SubjectKeywords = []string{}
	}
	if cfg.Senders == nil {
		cfg.Senders = []string{}
	}
	return cfg
}
