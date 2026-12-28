package imapclient

import (
	"context"
	"crypto/tls"
	"fmt"
	"mime"
	"net"
	"strconv"
	"strings"
	"time"

	"github.com/JStankovicc/mail-sweep/internal/decide"
	"github.com/emersion/go-imap/v2"
	lib "github.com/emersion/go-imap/v2/imapclient"
	"github.com/emersion/go-message/charset"
)

const maxFetch = 120 * 1024

type Box struct {
	c     *lib.Client
	trash string
}

func Connect(host string, port int, username, password string, useTLS bool) (*Box, error) {
	addr := net.JoinHostPort(host, strconv.Itoa(port))
	rawConn, err := (&net.Dialer{Timeout: 15 * time.Second}).Dial("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("tcp dial %s: %w", addr, err)
	}
	tlsCfg := &tls.Config{
		ServerName:       host,
		CurvePreferences: []tls.CurveID{tls.X25519, tls.CurveP256, tls.CurveP384},
		NextProtos:       []string{},
	}
	options := &lib.Options{
		WordDecoder: &mime.WordDecoder{CharsetReader: charset.Reader},
		TLSConfig:   tlsCfg,
	}
	var client *lib.Client
	switch {
	case !useTLS:
		client = lib.New(rawConn, options)
	case port == 143:
		client, err = lib.NewStartTLS(rawConn, options)
		if err != nil {
			return nil, fmt.Errorf("starttls %s (%s): %w", addr, rawConn.RemoteAddr(), err)
		}
	default:
		tlsConn := tls.Client(rawConn, tlsCfg)
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		err = tlsConn.HandshakeContext(ctx)
		cancel()
		if err != nil {
			rawConn.Close()
			return nil, fmt.Errorf("tls handshake %s (%s): %w", addr, rawConn.RemoteAddr(), err)
		}
		client = lib.New(tlsConn, options)
	}
	if err := client.WaitGreeting(); err != nil {
		client.Close()
		return nil, fmt.Errorf("imap greeting %s: %w", addr, err)
	}
	if err := client.Login(username, password).Wait(); err != nil {
		client.Close()
		return nil, fmt.Errorf("imap login %s: %w", addr, err)
	}
	return &Box{c: client}, nil
}

func (b *Box) Close() error {
	if b == nil || b.c == nil {
		return nil
	}
	_ = b.c.Logout().Wait()
	return b.c.Close()
}

func (b *Box) List(context.Context) ([]decide.Message, error) {
	selected, err := b.c.Select("INBOX", nil).Wait()
	if err != nil {
		return nil, err
	}
	if selected.NumMessages == 0 {
		return nil, nil
	}
	var set imap.UIDSet
	set.AddRange(1, 0)
	msgs, err := b.c.Fetch(set, &imap.FetchOptions{
		Envelope: true,
		UID:      true,
	}).Collect()
	if err != nil {
		return nil, err
	}
	out := make([]decide.Message, 0, len(msgs))
	for _, msg := range msgs {
		if msg.UID == 0 {
			continue
		}
		out = append(out, decide.Message{
			UID:     uint32(msg.UID),
			From:    formatFrom(msg.Envelope),
			Subject: subjectOf(msg.Envelope),
			Date:    dateOf(msg.Envelope),
		})
	}
	return out, nil
}

func (b *Box) Body(_ context.Context, uid uint32) (string, error) {
	if _, err := b.c.Select("INBOX", nil).Wait(); err != nil {
		return "", err
	}
	section := &imap.FetchItemBodySection{
		Peek:    true,
		Partial: &imap.SectionPartial{Offset: 0, Size: maxFetch},
	}
	msgs, err := b.c.Fetch(imap.UIDSetNum(imap.UID(uid)), &imap.FetchOptions{
		UID:         true,
		BodySection: []*imap.FetchItemBodySection{section},
	}).Collect()
	if err != nil {
		return "", err
	}
	if len(msgs) == 0 {
		return "", fmt.Errorf("message %d was not found", uid)
	}
	raw := msgs[0].FindBodySection(section)
	if raw == nil && len(msgs[0].BodySection) > 0 {
		raw = msgs[0].BodySection[0].Bytes
	}
	return ExtractText(raw), nil
}

func (b *Box) Trash(_ context.Context, uids []uint32) error {
	if len(uids) == 0 {
		return nil
	}
	name, err := b.trashMailbox()
	if err != nil {
		return err
	}
	if _, err := b.c.Select("INBOX", nil).Wait(); err != nil {
		return err
	}
	for _, chunk := range chunks(uids, 100) {
		ids := make([]imap.UID, len(chunk))
		for i, uid := range chunk {
			ids[i] = imap.UID(uid)
		}
		if _, err := b.c.Move(imap.UIDSetNum(ids...), name).Wait(); err != nil {
			return err
		}
	}
	return nil
}

func (b *Box) trashMailbox() (string, error) {
	if b.trash != "" {
		return b.trash, nil
	}
	lists, err := b.c.List("", "*", &imap.ListOptions{ReturnSpecialUse: true}).Collect()
	if err != nil {
		lists, err = b.c.List("", "*", nil).Collect()
		if err != nil {
			return "", err
		}
	}
	for _, mailbox := range lists {
		for _, attr := range mailbox.Attrs {
			if attr == imap.MailboxAttrTrash {
				b.trash = mailbox.Mailbox
				return b.trash, nil
			}
		}
	}
	for _, mailbox := range lists {
		if isTrashName(mailbox.Mailbox) {
			b.trash = mailbox.Mailbox
			return b.trash, nil
		}
	}
	if err := b.c.Create("Trash", nil).Wait(); err != nil {
		return "", err
	}
	b.trash = "Trash"
	return b.trash, nil
}

func isTrashName(name string) bool {
	switch strings.ToLower(name) {
	case "trash", "inbox.trash", "deleted", "inbox.deleted", "deleted items", "inbox.deleted items", "korpa", "inbox.korpa":
		return true
	default:
		return false
	}
}

func formatFrom(env *imap.Envelope) string {
	if env == nil || len(env.From) == 0 {
		return ""
	}
	addr := env.From[0]
	email := addr.Addr()
	if addr.Name != "" && email != "" {
		return addr.Name + " <" + email + ">"
	}
	if email != "" {
		return email
	}
	return addr.Name
}

func subjectOf(env *imap.Envelope) string {
	if env == nil {
		return ""
	}
	return env.Subject
}

func dateOf(env *imap.Envelope) time.Time {
	if env == nil {
		return time.Time{}
	}
	return env.Date
}

func chunks(uids []uint32, size int) [][]uint32 {
	if size < 1 {
		size = 1
	}
	var out [][]uint32
	for len(uids) > 0 {
		n := size
		if n > len(uids) {
			n = len(uids)
		}
		out = append(out, uids[:n])
		uids = uids[n:]
	}
	return out
}
