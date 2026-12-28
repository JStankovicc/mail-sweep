package imapclient

import (
	"context"
	"net"
	"strings"
	"testing"

	"github.com/emersion/go-imap/v2"
	lib "github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-imap/v2/imapserver"
	"github.com/emersion/go-imap/v2/imapserver/imapmemserver"
)

func TestMoveToExistingTrash(t *testing.T) {
	addr := startServer(t, true)
	raw := dial(t, addr)
	appendMessage(t, raw, cronMessage)
	appendMessage(t, raw, humanMessage)
	raw.Close()

	box, err := Connect("127.0.0.1", portOf(t, addr), "user", "pass", false)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()

	msgs, err := box.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(msgs) != 2 {
		t.Fatalf("inbox = %d", len(msgs))
	}
	var cronUID uint32
	for _, msg := range msgs {
		if strings.Contains(msg.Subject, "Cron") {
			cronUID = msg.UID
			if !strings.Contains(msg.From, "root@mail.example.com") {
				t.Fatalf("from = %q", msg.From)
			}
		}
	}
	body, err := box.Body(context.Background(), cronUID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(body, "All jobs completed OK") {
		t.Fatalf("body = %q", body)
	}
	if err := box.Trash(context.Background(), []uint32{cronUID}); err != nil {
		t.Fatal(err)
	}

	left, err := box.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 1 || strings.Contains(left[0].Subject, "Cron") {
		t.Fatalf("after move = %#v", left)
	}
	if countMailbox(t, addr, "Trash") != 1 {
		t.Fatal("Trash has no message")
	}
}

func TestCreateTrashWhenMissing(t *testing.T) {
	addr := startServer(t, false)
	raw := dial(t, addr)
	appendMessage(t, raw, humanMessage)
	raw.Close()

	box, err := Connect("127.0.0.1", portOf(t, addr), "user", "pass", false)
	if err != nil {
		t.Fatal(err)
	}
	defer box.Close()
	msgs, err := box.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := box.Trash(context.Background(), []uint32{msgs[0].UID}); err != nil {
		t.Fatal(err)
	}
	left, err := box.List(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Fatalf("inbox = %d", len(left))
	}
	if countMailbox(t, addr, "Trash") != 1 {
		t.Fatal("the new Trash mailbox is empty")
	}
}

func TestExtractText(t *testing.T) {
	plain := []byte("From: a@b.c\r\nSubject: Zdravo\r\nContent-Type: text/plain; charset=utf-8\r\n\r\nSve je u redu.\r\n")
	if got := ExtractText(plain); got != "Sve je u redu." {
		t.Fatalf("plain = %q", got)
	}
	multi := []byte(strings.Join([]string{
		"From: a@b.c",
		"Subject: Mix",
		"MIME-Version: 1.0",
		`Content-Type: multipart/alternative; boundary="b"`,
		"",
		"--b",
		"Content-Type: text/plain; charset=utf-8",
		"",
		"cist tekst",
		"--b",
		"Content-Type: text/html; charset=utf-8",
		"",
		"<p>html <b>deo</b></p>",
		"--b--",
		"",
	}, "\r\n"))
	if got := ExtractText(multi); got != "cist tekst" {
		t.Fatalf("multipart = %q", got)
	}
	htmlOnly := []byte("From: a@b.c\r\nContent-Type: text/html; charset=utf-8\r\n\r\n<p>Samo html</p>\r\n")
	if got := ExtractText(htmlOnly); !strings.Contains(got, "Samo html") {
		t.Fatalf("html = %q", got)
	}
}

func TestConnectLabelsTLSHandshakeError(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_, _ = conn.Write([]byte("* OK not tls\r\n"))
		conn.Close()
	}()

	_, err = Connect("127.0.0.1", portOf(t, ln.Addr().String()), "user", "pass", true)
	if err == nil || !strings.Contains(err.Error(), "tls handshake") {
		t.Fatalf("expected labeled tls handshake error, got %v", err)
	}
}

const cronMessage = "From: Cron Daemon <root@mail.example.com>\r\n" +
	"Subject: Cron <root@mail> /etc/cron.daily\r\n" +
	"Date: Sun, 06 Dec 2026 08:00:00 +0100\r\n" +
	"Message-ID: <cron@mail>\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"\r\n" +
	"All jobs completed OK\r\n"

const humanMessage = "From: Ana Ivic <ana@klijent.rs>\r\n" +
	"Subject: February proposal\r\n" +
	"Date: Sun, 06 Dec 2026 09:00:00 +0100\r\n" +
	"Message-ID: <ponuda@klijent>\r\n" +
	"MIME-Version: 1.0\r\n" +
	"Content-Type: text/plain; charset=utf-8\r\n" +
	"\r\n" +
	"Saljem ponudu.\r\n"

func startServer(t *testing.T, withTrash bool) string {
	t.Helper()
	mem := imapmemserver.New()
	user := imapmemserver.NewUser("user", "pass")
	if err := user.Create("INBOX", nil); err != nil {
		t.Fatal(err)
	}
	if withTrash {
		if err := user.Create("Trash", &imap.CreateOptions{
			SpecialUse: []imap.MailboxAttr{imap.MailboxAttrTrash},
		}); err != nil {
			t.Fatal(err)
		}
	}
	mem.AddUser(user)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	server := imapserver.New(&imapserver.Options{
		NewSession: func(*imapserver.Conn) (imapserver.Session, *imapserver.GreetingData, error) {
			return mem.NewSession(), nil, nil
		},
		InsecureAuth: true,
		Caps: imap.CapSet{
			imap.CapIMAP4rev1: {},
			imap.CapIMAP4rev2: {},
			imap.CapMove:      {},
		},
	})
	go server.Serve(ln)
	t.Cleanup(func() { ln.Close() })
	return ln.Addr().String()
}

func dial(t *testing.T, addr string) *lib.Client {
	t.Helper()
	client, err := lib.DialInsecure(addr, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Login("user", "pass").Wait(); err != nil {
		t.Fatal(err)
	}
	return client
}

func appendMessage(t *testing.T, client *lib.Client, raw string) {
	t.Helper()
	cmd := client.Append("INBOX", int64(len(raw)), nil)
	if _, err := cmd.Write([]byte(raw)); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

func countMailbox(t *testing.T, addr, name string) uint32 {
	t.Helper()
	client := dial(t, addr)
	defer client.Close()
	data, err := client.Select(name, nil).Wait()
	if err != nil {
		t.Fatal(err)
	}
	return data.NumMessages
}

func portOf(t *testing.T, addr string) int {
	t.Helper()
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	for _, r := range port {
		n = n*10 + int(r-'0')
	}
	return n
}
