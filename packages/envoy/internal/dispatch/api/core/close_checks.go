package core

import (
	"context"
	"errors"

	"iter"

	"slices"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
)

var ErrStaleCloseChecks = errors.New("close check inputs changed")

type CloseCheckHead struct {
	Repo, PullRepo, Sha, Branch, LinkedRepo string `json:"-" dispatch:"private"`
	Base, Merge                             string `json:"-" dispatch:"private"`
	Number, Rank, Attribution               int    `json:"-" dispatch:"private"`
	Open, MergedTimeKnown                   bool   `json:"-" dispatch:"private"`
	MergedAt                                int64  `json:"-" dispatch:"private"`
}

type CloseCheckBasis struct {
	Merged bool             `json:"-" dispatch:"private"`
	Repo   string           `json:"-" dispatch:"private"`
	Heads  []CloseCheckHead `json:"-" dispatch:"private"`
}

func (a CloseCheckBasis) Equal(b CloseCheckBasis) bool {
	return a.Merged == b.Merged && a.Repo == b.Repo && slices.Equal(a.Heads, b.Heads)
}

type CloseCheckInputs struct {
	Basis                CloseCheckBasis `json:"-" dispatch:"private"`
	Artifact, Version    string          `json:"-" dispatch:"private"`
	Update               string          `json:"-" dispatch:"private"`
	Results, Retractions []string        `json:"-" dispatch:"private"`
	Supersessions        []string        `json:"-" dispatch:"private"`
	Attesters            string          `json:"-" dispatch:"private"`
	ApprovedVersion      int             `json:"-" dispatch:"private"`
	ApprovalRequired     bool            `json:"-" dispatch:"private"`
}

func (a CloseCheckInputs) Equal(b CloseCheckInputs) bool {
	return a.ApprovedVersion == b.ApprovedVersion && a.ApprovalRequired == b.ApprovalRequired && a.EqualBesideApproval(b)
}

func (a CloseCheckInputs) EqualBesideApproval(b CloseCheckInputs) bool {
	return a.Basis.Equal(b.Basis) && a.Artifact == b.Artifact && a.Version == b.Version && a.Update == b.Update &&
		a.Attesters == b.Attesters &&
		slices.Equal(a.Results, b.Results) && slices.Equal(a.Retractions, b.Retractions) &&
		slices.Equal(a.Supersessions, b.Supersessions)
}

type CloseAuthority func(ctx context.Context) error

// ConfirmingClose runs the server's CloseConfirming for key, and answers what its caller runs once the
// confirmation ended.
func (s *Server) ConfirmingClose(ctx context.Context, key string) (done func()) {
	if s.CloseConfirming != nil {
		if done := s.CloseConfirming(ctx, key); done != nil {
			return done
		}
	}
	return func() {}
}

func (change StatusChange) ClosingSteps(named string, steps []StatusChangeStep) iter.Seq2[string, *delivery.CloseBasisEdit] {
	return func(yield func(string, *delivery.CloseBasisEdit) bool) {
		for _, step := range steps {
			if !step.Closes() {
				continue
			}
			var edit *delivery.CloseBasisEdit
			if step.Key == named {
				edit = change.CloseEdit
			}
			if !yield(step.Key, edit) {
				return
			}
		}
	}
}
