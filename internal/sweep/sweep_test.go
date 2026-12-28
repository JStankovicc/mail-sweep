package sweep

import (
	"context"
	"strings"
	"testing"

	"github.com/JStankovicc/mail-sweep/internal/decide"
)

type memBox struct {
	msgs    []decide.Message
	trashed []uint32
}

func (m *memBox) List(context.Context) ([]decide.Message, error) {
	return m.msgs, nil
}

func (m *memBox) Body(_ context.Context, uid uint32) (string, error) {
	for _, msg := range m.msgs {
		if msg.UID == uid {
			return msg.Body, nil
		}
	}
	return "", nil
}

func (m *memBox) Trash(_ context.Context, uids []uint32) error {
	m.trashed = append(m.trashed, uids...)
	return nil
}

func TestPreviewDoesNotMoveAndApplyDoes(t *testing.T) {
	box := &memBox{msgs: []decide.Message{
		{UID: 1, From: "root@mail.example.com", Subject: "Cron <root@mail> daily", Body: "All jobs completed OK"},
		{UID: 2, From: "Ana <ana@client.example>", Subject: "February proposal", Body: "see attached"},
	}}
	dec := func(_ context.Context, _, state, _ string, full bool) (string, float64, error) {
		if full {
			return "drop", 0.90, nil
		}
		if strings.Contains(state, "February proposal") {
			return "keep", 0.95, nil
		}
		return "read", 0.50, nil
	}
	req := Request{
		Criterion:    "spam",
		SubjectModel: "subject",
		FullModel:    "full",
		Decide:       dec,
		Box:          box,
	}
	preview, err := Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(box.trashed) != 0 {
		t.Fatalf("preview moved %v", box.trashed)
	}
	if preview[0].Action != decide.ActionDrop || preview[1].Action != decide.ActionKeep {
		t.Fatalf("preview = %#v", preview)
	}
	req.Apply = true
	applied, err := Run(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if len(box.trashed) != 1 || box.trashed[0] != 1 {
		t.Fatalf("trash = %v", box.trashed)
	}
	if !applied[0].Moved || applied[1].Moved {
		t.Fatalf("moved = %#v", applied)
	}
}
