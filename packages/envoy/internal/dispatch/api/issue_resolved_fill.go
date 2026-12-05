package api

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// issueResolvedFillRetry is how long a process waits before retrying after a transient failure
// of store.FillIssueResolved, jittered so processes booting together do not retry in lockstep.
const issueResolvedFillRetry = 30 * time.Second

// RunIssueResolvedFill runs store.FillIssueResolved at boot in the background until the fill
// records itself done, its progress row is gone, or ctx ends. It takes no lease and reserves no
// connection of store.LeasePoolSize, for the reason RunPriorityMembersFill takes none: each batch
// is a short transaction on the shared pool that takes the advisory transaction lock the triggers
// take (`priority_members_lock()`, which migration 20261205103100's issue_resolved_recompute takes)
// and locks the singleton cursor row (`issue_resolved_fill for update`), holding no connection
// between batches, so two processes running at boot serialize batch by batch, share the remaining
// cursor range without repeating work, and both exit as soon as `done` reads true.
func RunIssueResolvedFill(ctx context.Context, database *store.Store) {
	runIssueResolvedFillOn(ctx, clock.Real(), database)
}

// runIssueResolvedFillOn is RunIssueResolvedFill with its retry wait on c, so a test can advance a
// fake clock without waiting wall time.
func runIssueResolvedFillOn(ctx context.Context, c clock.Clock, database *store.Store) {
	// gone answers whether err is the fill's progress row not being there to read, and writes the
	// line that says so when it is, as runPriorityMembersFillOn's does.
	gone := func(err error) bool {
		if !errors.Is(err, store.ErrIssueResolvedProgressGone) {
			return false
		}
		slog.Error("dispatch: the issue_resolved fill has no progress row to record its place in, so this process will not try to fill again",
			"error", err, "table", "issue_resolved_fill")
		return true
	}
	for {
		issues, err := database.FillIssueResolved(ctx)
		if err == nil {
			return
		}
		if ctx.Err() != nil {
			return
		}
		if gone(err) {
			return
		}
		slog.Error("dispatch: the issue_resolved fill failed", "error", err, "issues", issues)
		if c.Sleep(ctx, duty.Jittered(issueResolvedFillRetry)) != nil {
			return
		}
		done, err := database.IssueResolvedFillDone(ctx)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			if gone(err) {
				return
			}
			slog.Error("dispatch: reading whether the issue_resolved fill is finished failed", "error", err)
			continue
		}
		if done {
			return
		}
	}
}

// issueResolvedReread is how long a server keeps an answer that the fill of issue_resolved has not
// recorded itself done before it reads the fill's record again (issueResolvedFilled).
const issueResolvedReread = time.Second

// issueResolvedRead is what a server has read of the fill of issue_resolved
// (store.FillIssueResolved), as priorityMembersRead is of priority_members': whether the fill's
// record reads done, kept once read for the life of the process, since nothing sets a finished
// fill's record back; and the moment, on the server's clock in nanoseconds, before which it reads
// the record no more after it read it not done.
type issueResolvedRead struct {
	filled   atomic.Bool
	rereadAt atomic.Int64
}

// issueResolvedFilled answers whether a stored listing reads each row's repository, priority and
// component owner from issue_resolved (listingResolved): whether the fill of issue_resolved has
// recorded itself done (store.IssueResolvedFillDone) and the read is of the present. A read at a
// cut keeps the walk, since issue_resolved holds what each issue resolves now and no shadow gives
// it at a cut (asof). It reads the record as priorityMembersFilled reads priority_members': once
// for a true answer it keeps for the life of the process, and again at most once an
// issueResolvedReread after a false one, so a process started before the fill finished takes the
// stored values within a second of the finish. A read of the record that fails answers false,
// since the walk answers right on any store, and the next read after issueResolvedReread tries
// again.
func (s *server) issueResolvedFilled(ctx context.Context) bool {
	if _, atCut := asof.CutFrom(ctx); atCut {
		return false
	}
	if s.issueResolved.filled.Load() {
		return true
	}
	now := s.clock().Now().UnixNano()
	at := s.issueResolved.rereadAt.Load()
	if now < at || !s.issueResolved.rereadAt.CompareAndSwap(at, now+int64(issueResolvedReread)) {
		return false
	}
	done, err := s.deps.Store.IssueResolvedFillDone(ctx)
	if err != nil {
		if ctx.Err() == nil {
			slog.Warn("dispatch: read whether the issue_resolved fill is finished; the listing walks each row's chain until a read answers", "error", err)
		}
		return false
	}
	if done {
		s.issueResolved.filled.Store(true)
	}
	return done
}
