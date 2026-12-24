package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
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
			r.movesToMerging(42)
			r.dispatch.append(daemon, "retro")
			r.catchUpThrough(echo)
		}},
		{name: "the echo of the daemon's retro arrives after its move to verifying", recorded: "retro", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.catchUp()
			r.movesToMerging(42)
			r.dispatch.append(daemon, "retro")
		}, verifying: func(r *ownerMoveRig) { r.catchUp() }},
		{name: "control: the echo of the daemon's testing arrives before its move to merging", recorded: "retro", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.catchUp()
			r.movesToMerging(42)
			r.dispatch.append(daemon, "retro")
		}},
		{name: "control: a person's testing after the daemon's retro is the record's status", recorded: "testing", run: func(r *ownerMoveRig) {
			r.dispatch.append(daemon, "testing")
			r.movesToMerging(42)
			r.dispatch.append(daemon, "retro")
			r.dispatch.append(person, "testing")
			r.catchUp()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newOwnerMoveRig(t)
			r.movesToTesting()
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

func TestANextChangesStatusReachesDispatchWhenTheEchoOfTheDaemonsTestingArrivesAfterTheChangeStarts(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}
	r := newOwnerMoveRig(t)
	r.movesToTesting()
	r.dispatch.append(daemon, "testing")
	r.catchUp()
	r.movesToMerging(42)
	r.dispatch.append(daemon, "retro")
	r.catchUp()
	r.merges(42)
	r.writesStatuses()
	echo := r.dispatch.last()
	if echo.status != "testing" || echo.seq <= r.applied {
		t.Fatalf("Dispatch's last event after the merge is %+v with the record at sequence %d, want the daemon's testing, not yet applied", echo, r.applied)
	}
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild},
		Unmerged: []record.UnmergedHead{{Task: "default", Head: "head-unmerged"}}})
	started := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild)
	if started.NextChange == 0 || started.Status != "todo" {
		t.Fatalf("after the read naming an unmerged head the child stands in %s with status %s and change %d, want its next change started at todo; its wait is %s",
			started.Phase, started.Status, started.NextChange, started.CloseWait)
	}
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "todo" {
		t.Fatalf("Dispatch shows the child at %s after its next change started, want todo", shown)
	}
	r.catchUpThrough(echo.seq)
	r.startsFirstPhase()
	promoted := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild)
	want := workflow.PhaseStatus(promoted.Phase)
	if want == "" || want == "todo" {
		t.Fatalf("after the late echo the child's change stands in %s with status %s, want its first phase, which writes a status", promoted.Phase, promoted.Status)
	}
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != want {
		t.Fatalf("Dispatch shows the child at %s after its change moved into %s, want %s; its log is %+v", shown, promoted.Phase, want, r.dispatch.log)
	}
	r.catchUp()
	r.movesToMerging(43)
	r.dispatch.append(daemon, "retro")
	r.catchUp()
	r.merges(43)
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "testing" {
		t.Fatalf("Dispatch shows the child at %s after the pull request of its next change merged, want testing; its log is %+v", shown, r.dispatch.log)
	}
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild}})
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != record.DoneStatus {
		t.Fatalf("Dispatch shows the child at %s after the daemon closed its next change, want done; its log is %+v", shown, r.dispatch.log)
	}
}

func (r *ownerMoveRig) startsFirstPhase() {
	r.t.Helper()
	ctx := r.engine.OpenFact(context.Background())
	if err := store.TransactScoped(ctx, r.pool, "the change's first phase", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		child, err := r.records.Issue(ctx, tx, ownerMoveChild)
		if err != nil {
			return err
		}
		if err := r.engine.StartFirstPhase(ctx, tx, *child, nil); err != nil {
			return err
		}
		return r.engine.SettleFact(ctx, tx)
	}); err != nil {
		r.t.Fatalf("start the first phase of the child's change: %v", err)
	}
}

func (r *ownerMoveRig) movesToTesting() {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		child, err := r.records.Issue(ctx, tx, ownerMoveChild)
		if err != nil {
			return err
		}
		child.Status = "testing"
		_, err = seedIssueAt(ctx, tx, r.records, *child, phase.Testing)
		return err
	}); err != nil {
		r.t.Fatalf("move the child to testing: %v", err)
	}
}

func (r *ownerMoveRig) movesToMerging(pullRequest int) {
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
			Repo: "acme/widgets", Number: pullRequest, Branch: claim.IssueBranch(ownerMoveChild), HeadSHA: "head"})
	}); err != nil {
		r.t.Fatalf("move the child to merging: %v", err)
	}
}

func (r *ownerMoveRig) mergesAndCloses(verifying func(r *ownerMoveRig)) {
	r.t.Helper()
	r.merges(42)
	if verifying != nil {
		verifying(r)
	}
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild}})
	r.writesStatuses()
	r.catchUp()
}

func (r *ownerMoveRig) merges(pullRequest int) {
	r.t.Helper()
	ctx := context.Background()
	if _, err := intake.ApplyFact(ctx, r.pool, "github", fmt.Sprintf("merged-%d", pullRequest),
		intake.PullRequestMerged{Repo: "acme/widgets", Number: pullRequest, MergeSHA: fmt.Sprintf("merge-%d", pullRequest)}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the merge: %v", err)
	}
	if child := storedIssueOf(r.t, ctx, r.pool, r.records, ownerMoveChild); child.Phase != phase.Verifying {
		r.t.Fatalf("the merged child stands in %s, want verifying", child.Phase)
	}
}

func (r *ownerMoveRig) readsChecks(answer record.CheckReadAnswer) {
	r.t.Helper()
	ctx := context.Background()
	child := storedIssueOf(r.t, ctx, r.pool, r.records, ownerMoveChild)
	if _, err := intake.ApplyFact(ctx, r.pool, "outbox", fmt.Sprintf("read-%d-%d", child.Generation, child.NextChange),
		intake.CloseChecksRead{Issue: ownerMoveChild, Generation: child.Generation, ReadAt: time.Now().Add(time.Second),
			Answer: &answer}, r.engine, r.admission); err != nil {
		r.t.Fatalf("apply the read of the checks: %v", err)
	}
	if _, err := r.pool.Exec(ctx, "delete from outbox where issue = $1 and kind in ('close_read', 'close_wait_publish')", ownerMoveChild); err != nil {
		r.t.Fatalf("finish the close's other rows: %v", err)
	}
}
