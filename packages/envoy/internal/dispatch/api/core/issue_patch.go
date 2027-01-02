package core

import (
	"context"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type IssueWriteCall struct {
	Writer         IssueWriter                            `json:"-" dispatch:"private"`
	Key            string                                 `json:"-" dispatch:"private"`
	Fields         UpdateIssueInput                       `json:"-" dispatch:"private"`
	Gates          []IssueDesignGate                      `json:"-" dispatch:"private"`
	GatesOpen      *GatesOpen                             `json:"-" dispatch:"private"`
	CloseRead      *CloseCheckRead                        `json:"-" dispatch:"private"`
	Outliving      context.Context                        `json:"-" dispatch:"private"`
	AdviceRoute    string                                 `json:"-" dispatch:"private"`
	Comment        *IssueComment                          `json:"-" dispatch:"private"`
	Step           *IssueWriteCallStep                    `json:"-" dispatch:"private"`
	OutageEnd      *OutageEndWrite                        `json:"-" dispatch:"private"`
	Close          *IssueCloseRequest                     `json:"-" dispatch:"private"`
	WriteID        string                                 `json:"-" dispatch:"private"`
	RankVisibility []byte                                 `json:"-" dispatch:"private"`
	Admission      RecoveryHandle[IssueAdmissionRecovery] `json:"-" dispatch:"private"`
	FirstRead      *FirstIssueRead                        `json:"-" dispatch:"private"`
}

type IssueWriteCallStep struct {
	Named  string                                                                 `json:"-" dispatch:"private"`
	Fence  *IssueWriteFence                                                       `json:"-" dispatch:"private"`
	Claim  *RequestKeyClaim                                                       `json:"-" dispatch:"private"`
	Point  StatusChangePoint                                                      `json:"-" dispatch:"private"`
	Leaves func(ctx context.Context, q Queryer, before model.Issue) (bool, error) `json:"-" dispatch:"private"`
	Moved  func(before model.Issue) StatusChangeMove                              `json:"-" dispatch:"private"`
}

// CloseSampleAge is how old GitHub's answer about an exact branch may be when a close holds its last
// lock, and how long a close goes on after its first try that found no free connection of the pool.
const CloseSampleAge = 2 * time.Second

// CloseConnectionRetryDelay is the pause of a close between two tries that find no free connection.
const CloseConnectionRetryDelay = 100 * time.Millisecond

// ErrCloseBranchesOld reports that the close must ask GitHub again (OpenWhileBranchesAreFresh).
var ErrCloseBranchesOld = errors.New("the close waited until its read of an exact branch was too old")

// OpenWhileBranchesAreFresh opens the transaction of a close, which waits for its locks as long as any
// write does. GitHub's answer about its branches must be fresh once it holds the last one: an older
// answer gives the locks back, and the next try asks GitHub again before it stands at its place in the
// queue. So does a close that had a connection, waited, and then finds none free: ErrAcquireWait
// answers only a close that has had none. A write that a schema install repeats takes GitHub's answer
// from the first try, so its age counts from there.
func (s *Server) OpenWhileBranchesAreFresh(
	ctx context.Context, confirmed time.Time, open func(ctx context.Context, tx pgx.Tx) error,
) (pgx.Tx, error) {
	left := CloseSampleAge - s.Clock().Now().Sub(confirmed)
	if left <= 0 {
		return nil, ErrCloseBranchesOld
	}
	fresh, stop := s.Clock().WithTimeout(ctx, left)
	defer stop()
	connected := false
	tx, err := s.BeginInTurnAt(store.WithAcquireBound(ctx, fresh), pgx.ReadCommitted, func(ctx context.Context, tx pgx.Tx) error {
		connected = true
		if err := open(ctx, tx); err != nil {
			return err
		}
		if fresh.Err() != nil {
			return ErrCloseBranchesOld
		}
		return nil
	})
	old := fresh.Err() != nil && errors.Is(err, context.DeadlineExceeded)
	if errors.Is(err, store.ErrAcquireWait) {
		old = connected
	}
	if err != nil && ctx.Err() == nil && old {
		return nil, ErrCloseBranchesOld
	}
	return tx, err
}
