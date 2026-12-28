package imapclient

import (
	"bytes"
	"io"
	"regexp"
	"strings"

	_ "github.com/emersion/go-message/charset"
	"github.com/emersion/go-message/mail"
)

const maxBodyRunes = 100 * 1024

func ExtractText(raw []byte) string {
	if len(raw) == 0 {
		return ""
	}
	reader, err := mail.CreateReader(bytes.NewReader(raw))
	if reader == nil {
		return clip(string(raw))
	}
	defer reader.Close()
	_ = err

	var plain, htmlText string
	for {
		part, nextErr := reader.NextPart()
		if part != nil {
			slurp, _ := io.ReadAll(io.LimitReader(part.Body, maxBodyRunes+4096))
			if header, ok := part.Header.(*mail.InlineHeader); ok {
				mediaType, _, _ := header.ContentType()
				switch {
				case mediaType == "" || strings.HasPrefix(mediaType, "text/plain"):
					if plain == "" {
						plain = string(slurp)
					}
				case strings.HasPrefix(mediaType, "text/html") && htmlText == "":
					htmlText = stripTags(string(slurp))
				}
			}
		}
		if nextErr != nil {
			break
		}
	}
	if strings.TrimSpace(plain) != "" {
		return clip(plain)
	}
	if strings.TrimSpace(htmlText) != "" {
		return clip(htmlText)
	}
	return clip(string(raw))
}

var tagPattern = regexp.MustCompile(`(?is)<(script|style)\b[^>]*>.*?</(script|style)>|<[^>]+>`)

func stripTags(value string) string {
	value = tagPattern.ReplaceAllString(value, " ")
	value = strings.NewReplacer("&nbsp;", " ", "&amp;", "&", "&lt;", "<", "&gt;", ">").Replace(value)
	return strings.Join(strings.Fields(value), " ")
}

func clip(value string) string {
	value = strings.TrimSpace(value)
	if len(value) <= maxBodyRunes {
		return value
	}
	return strings.TrimSpace(value[:maxBodyRunes]) + "\n[truncated]"
}
