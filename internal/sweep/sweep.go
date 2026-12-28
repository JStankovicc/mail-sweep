package sweep

import (
	"context"

	"github.com/JStankovicc/mail-sweep/internal/decide"
)

type Mailbox interface {
	List(ctx context.Context) ([]decide.Message, error)
	Body(ctx context.Context, uid uint32) (string, error)
	Trash(ctx context.Context, uids []uint32) error
}

type Result struct {
	UID     uint32
	From    string
	Subject string
	Action  decide.Action
	Reason  string
	Moved   bool
}

type Request struct {
	Criterion    string
	Rules        decide.Rules
	SubjectModel string
	FullModel    string
	Decide       decide.DecideFunc
	Apply        bool
	Box          Mailbox
	Progress     func(done, total int)
	Status       func(string)
	OnResult     func(Result)
}

func Run(ctx context.Context, req Request) ([]Result, error) {
	if req.Status != nil {
		req.Status("Listing INBOX messages...")
	}
	msgs, err := req.Box.List(ctx)
	if err != nil {
		return nil, err
	}
	results := make([]Result, 0, len(msgs))
	var trash []uint32
	for i, msg := range msgs {
		if req.Progress != nil {
			req.Progress(i, len(msgs))
		}
		if req.Status != nil {
			subj := msg.Subject
			if subj == "" {
				subj = "(no subject)"
			}
			req.Status("Classifying: " + subj)
		}
		current := msg
		out := decide.Classify(ctx, current, decide.Options{
			Criterion:    req.Criterion,
			Rules:        req.Rules,
			SubjectModel: req.SubjectModel,
			FullModel:    req.FullModel,
			Decide:       req.Decide,
			FetchBody: func(ctx context.Context) (string, error) {
				return req.Box.Body(ctx, current.UID)
			},
		})
		res := Result{
			UID:     current.UID,
			From:    current.From,
			Subject: current.Subject,
			Action:  out.Action,
			Reason:  out.Reason,
		}
		results = append(results, res)
		if req.OnResult != nil {
			req.OnResult(res)
		}
		if out.Action == decide.ActionDrop {
			trash = append(trash, current.UID)
		}
	}
	if req.Progress != nil {
		req.Progress(len(msgs), len(msgs))
	}
	if !req.Apply || len(trash) == 0 {
		if req.Status != nil {
			req.Status("Done.")
		}
		return results, nil
	}
	if req.Status != nil {
		req.Status("Moving selected messages to Trash...")
	}
	if err := req.Box.Trash(ctx, trash); err != nil {
		return results, err
	}
	moved := map[uint32]bool{}
	for _, uid := range trash {
		moved[uid] = true
	}
	for i := range results {
		if moved[results[i].UID] {
			results[i].Moved = true
		}
	}
	if req.Status != nil {
		req.Status("Done.")
	}
	return results, nil
}
