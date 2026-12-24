package daemon

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAMergedIssuesCloseReachesDispatchWhateverTheOrderItsOwnEchoesArriveIn(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	for _, tc := range []struct {
		name      string
		run       func(r *ownerMoveRig)
		verifying func(r *ownerMoveRig)
		recorded  string
	}{
		{name: "the echo of the daemon's testing arrives after its move to merging", recorded: "retro", run: func(r *ownerMoveRig) {
			echo := r.dispatch.append(daemon, "testing").seq
			r.movesToMerging()
			r.dispatch.append(daemon, "retro")
			r.catchUpThrough(echo)
		}},
		{name: "the echo of the daemon's retro arrives after its move to verifying", recorded: "retro", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.catchUp()
			r.movesToMerging()
			r.dispatch.append(daemon, "retro")
		}, verifying: func(r *ownerMoveRig) { r.catchUp() }},
		{name: "control: the echo of the daemon's testing arrives before its move to merging", recorded: "retro", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.catchUp()
			r.movesToMerging()
			r.dispatch.append(daemon, "retro")
		}},
		{name: "control: a person's testing after the daemon's retro is the record's status", recorded: "testing", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.movesToMerging()
			r.dispatch.append(daemon, "retro")
			r.dispatch.append(person, "testing")
			r.catchUp()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerMoveRig(t)
			tc.run(r)
			recorded := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild).Status
			r.mergesAndCloses(tc.verifying)
			if shown := r.dispatch.last().status; shown != record.DoneStatus {
				t.Fatalf("Dispatch ends with the merged child at %s after the daemon closed it, want done; its log is %+v", shown, r.dispatch.log)
			}
			closes := 0
			for _, status := range r.daemonWritesAfter(0) {
				if status == record.DoneStatus {
					closes++
				}
			}
			if closes != 1 {
				t.Fatalf("the daemon wrote done %d times on the merged child, want once; its log is %+v", closes, r.dispatch.log)
			}
			if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Phase != phase.Done || child.Status != record.DoneStatus {
				t.Fatalf("the child's record = phase %s, status %s, want done at phase done", child.Phase, child.Status)
			}
			if recorded != tc.recorded {
				t.Fatalf("the child's record held Dispatch status %s before its merge, want %s", recorded, tc.recorded)
			}
		})
	}
}

func (r *ownerMoveRig) movesToMerging() {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		child, err := r.records.Issue(ctx, tx, ownerMoveChild)
		if err != nil {
			return err
		}
		child.Status = "retro"
		if _, err := seedIssueAt(ctx, tx, r.records, *child, phase.Merging); err != nil {
			return err
		}
		return r.records.PutPullRequest(ctx, tx, record.PullRequest{State: record.PullRequestOpen, Issue: ownerMoveChild,
			Repo: "acme/widgets", Number: 42, Branch: claim.IssueBranch(ownerMoveChild), HeadSHA: "head"})
	}); err != nil {
		r.t.Fatalf("move the child to merging: %v", err)
	}
}

func (r *ownerMoveRig) mergesAndCloses(verifying func(r *ownerMoveRig)) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := intake.ApplyFact(ctx, r.pool, "github", "merged",
		intake.PullRequestMerged{Repo: "acme/widgets", Number: 42, MergeSHA: "merge"}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the merge: %v", err)
	}
	if child := storedIssueOf(r.t, ctx, r.pool, r.records, ownerMoveChild); child.Phase != phase.Verifying {
		r.t.Fatalf("the merged child stands in %s, want verifying", child.Phase)
	}
	if verifying != nil {
		verifying(r)
	}
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", "read", intake.CloseChecksRead{Issue: ownerMoveChild, Generation: 1, ReadAt: time.Now().Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild}}}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the read of the checks: %v", err)
	}
	if _, err := r.pool.Exec(ctx, "delete from outbox where issue = $1 and kind in ('close_read', 'close_wait_publish')", ownerMoveChild); err != nil {
		r.t.Fatalf("finish the close's other rows: %v", err)
	}
	if drained, _ := r.runner.drain(ctx, ownerMoveChild, []record.OutboxKind{record.OutboxKindDispatchStatus}); !drained {
		r.t.Fatalf("the child's status lane did not drain: %s", r.logs.String())
	}
	r.catchUp()
}
