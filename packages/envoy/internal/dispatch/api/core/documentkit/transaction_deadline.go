package documentkit

import (
	"context"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

var (
	TransactionPastBoundRefusal = apicode.Refusal{Condition: apicode.TransactionPastBound, Code: apicode.TransactionTimeout}
	CommitPastBoundRefusal      = apicode.Refusal{Condition: apicode.CommitPastBound, Code: apicode.TransactionOutcomeUnknown}
)

type Committer interface {
	Commit(ctx context.Context) error
}

type CommitUnknownError struct {
	Err error `json:"-" dispatch:"private"`
}

func (e *CommitUnknownError) Error() string {
	return "the commit was sent and may have been applied: " + e.Err.Error()
}

func (e *CommitUnknownError) Unwrap() error { return e.Err }

func CommitMarkingUnknown(ctx context.Context, tx Committer) error {
	return MarkCommitUnknown(tx.Commit(ctx))
}

func MarkCommitUnknown(err error) error {
	if err == nil || store.CommitStoredNothing(err) {
		return err
	}
	return &CommitUnknownError{Err: err}
}
