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
)

func TestAMergedIssuesCloseReachesDispatchWhateverTheOrderItsOwnEchoesArriveIn(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}
	person := dispatch.Actor{Kind: "user", ID: "alice"}
	var retro int64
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
			retro = r.dispatch.append(daemon, "retro").seq
		}, verifying: func(r *ownerMoveRig) {
			r.writesStatuses()
			r.catchUpThrough(retro)
		}},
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
			r.movesTo(phase.Testing, "testing")
			tc.run(r)
			recorded := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild).Status
			r.mergesAndCloses(tc.verifying)
			if r.dispatch.closeRequests != 1 {
				t.Fatalf("Dispatch received %d verified-close requests, want one", r.dispatch.closeRequests)
			}
			if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Phase != phase.Done || child.Status != record.DoneStatus {
				t.Fatalf("the child's record = phase %s, status %s, want done at phase done", child.Phase, child.Status)
			}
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
			if recorded != tc.recorded {
				t.Fatalf("the child's record held Dispatch status %s before its merge, want %s", recorded, tc.recorded)
			}
		})
	}
}

func TestANextChangeSurvivesALateTestingEchoAndClosesThroughDispatch(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}
	r := newOwnerMoveRig(t)
	r.movesTo(phase.Testing, "testing")
	r.dispatch.append(daemon, "testing")
	r.catchUp()
	r.movesToMerging(42)
	r.dispatch.append(daemon, "retro")
	r.catchUp()
	r.merges(42)
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "retro" {
		t.Fatalf("Dispatch status after the merge = %s, want the previous status retro", shown)
	}
	echo := r.dispatch.append(daemon, "testing")
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild},
		Unmerged: []record.UnmergedHead{{Task: "default", Head: "head-unmerged"}}})
	started := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild)
	if started.NextChange == 0 || started.Status != "todo" {
		t.Fatalf("after the read naming an unmerged head the child stands in %s with status %s and change %d, want its next change started at todo; its wait is %s",
			started.Phase, started.Status, started.NextChange, started.CloseWait)
	}
	r.writesStatuses()
	if shown := r.dispatch.last(); shown.seq != echo.seq || shown.status != "testing" {
		t.Fatalf("Dispatch event after the next change started = %+v, want only the earlier testing echo", shown)
	}
	r.catchUpThrough(echo.seq)
	if afterEcho := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); afterEcho.NextChange != started.NextChange || afterEcho.Status != started.Status {
		t.Fatalf("late testing echo changed the selected change or status: change=%d status=%s", afterEcho.NextChange, afterEcho.Status)
	}
	r.startsFirstPhase()
	if promoted := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); promoted.Phase != phase.Planning {
		t.Fatalf("after the late echo the child's change stands in %s with status %s, want planning", promoted.Phase, promoted.Status)
	}
	r.writesStatuses()
	if shown := r.dispatch.last(); shown.seq != echo.seq || shown.status != "testing" {
		t.Fatalf("Dispatch event after the change moved into planning = %+v, want only the earlier testing echo", shown)
	}
	r.catchUp()
	r.movesToMerging(43)
	r.dispatch.append(daemon, "retro")
	r.catchUp()
	r.merges(43)
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "retro" {
		t.Fatalf("Dispatch status after the next change merged = %s, want the previous status retro", shown)
	}
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild}})
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != record.DoneStatus {
		t.Fatalf("Dispatch shows the child at %s after the daemon closed its next change, want done; its log is %+v", shown, r.dispatch.log)
	}
	r.catchUp()
	if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Status != record.DoneStatus || r.dispatch.closeRequests != 1 {
		t.Fatalf("child status = %s after %d verified-close requests, want done after one request", child.Status, r.dispatch.closeRequests)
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

func (r *ownerMoveRig) movesTo(at phase.Phase, status string) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.pool, func(ctx context.Context, tx pgx.Tx) error {
		child, err := r.records.Issue(ctx, tx, ownerMoveChild)
		if err != nil {
			return err
		}
		child.Status = status
		_, err = seedIssueAt(ctx, tx, r.records, *child, at)
		return err
	}); err != nil {
		r.t.Fatalf("move the child to %s: %v", at, err)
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
