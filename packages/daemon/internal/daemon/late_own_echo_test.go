package daemon

import (
	"context"
	"fmt"
	"slices"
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
			if closes != 1 || len(r.dispatch.verifiedCloses) != 1 || slices.Contains(r.dispatch.statuses, record.DoneStatus) {
				t.Fatalf("the merged child had %d done events, verified close requests %+v and status patches %q; want one verified close and no done patch",
					closes, r.dispatch.verifiedCloses, r.dispatch.statuses)
			}
			if recorded != tc.recorded {
				t.Fatalf("the child's record held Dispatch status %s before its merge, want %s", recorded, tc.recorded)
			}
		})
	}
}

func TestANextChangesStatusReachesDispatchWhenTheEchoOfAnOlderDaemonsTestingArrivesAfterTheChangeStarts(t *testing.T) {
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
	echo := r.dispatch.append(daemon, "testing")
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
	if promoted := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); promoted.Phase != phase.Planning {
		t.Fatalf("after the late echo the child's change stands in %s with status %s, want planning", promoted.Phase, promoted.Status)
	}
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "in_progress" {
		t.Fatalf("Dispatch shows the child at %s after its change moved into planning, want in_progress; its log is %+v", shown, r.dispatch.log)
	}
	r.catchUp()
	r.movesToMerging(43)
	r.dispatch.append(daemon, "retro")
	r.catchUp()
	r.merges(43)
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != "retro" {
		t.Fatalf("Dispatch shows the child at %s after the pull request of its next change merged, want retro; its log is %+v", shown, r.dispatch.log)
	}
	r.readsChecks(record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: ownerMoveChild}})
	r.writesStatuses()
	if shown := r.dispatch.last().status; shown != record.DoneStatus {
		t.Fatalf("Dispatch shows the child at %s after the daemon closed its next change, want done; its log is %+v", shown, r.dispatch.log)
	}
}

func TestTheEchoOfAnUnsettledAcceptancesSetBack(t *testing.T) {
	t.Parallel()
	daemon := dispatch.Actor{Kind: "session", ID: dispatch.DaemonSession(ownerMoveChild)}
	r := newOwnerMoveRig(t)
	r.movesTo(phase.Testing, "testing")
	r.dispatch.append(daemon, "testing")
	r.catchUp()
	r.movesTo(phase.Accepting, "in_progress")
	read := r.dispatch.append(daemon, "retro")
	if err := intake.WriteOwnStatus(t.Context(), r.pool, r.records, intake.OwnWrite{
		Asker: record.OwnWriteAsker{Issue: ownerMoveChild, ReadingSeq: read.seq, Status: "testing", Operation: "retained-acceptance-set-back"},
		Send: func(_ record.OwnWriteAsker, _ bool) (bool, error) {
			_, err := r.dispatch.SetStatusAt(t.Context(), dispatch.Issue{Key: ownerMoveChild, Status: read.status, LastSeq: read.seq}, "testing")
			return false, err
		},
	}); err != nil {
		t.Fatalf("seed a predecessor set-back awaiting its echo: %v", err)
	}
	setBack := r.dispatch.last()
	if setBack.status != "testing" || setBack.actor != daemon || setBack.seq <= r.applied {
		t.Fatalf("the predecessor set-back left Dispatch at %+v, want its own testing event pending at sequence %d", setBack, r.applied)
	}
	r.catchUp()
	if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Phase != phase.Accepting || child.Status != "in_progress" ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != setBack.seq {
		t.Fatalf("after the set-back's echo the child's record = phase %s, status %s, Dispatch status %s at sequence %d, want accepting at in_progress with Dispatch's testing at %d",
			child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, setBack.seq)
	}
	if _, err := intake.ApplyFact(context.Background(), r.pool, "controller", "tick", intake.ControllerTick{}, r.engine, r.admission); err != nil {
		t.Fatalf("apply the controller's tick: %v", err)
	}
	settleOwedPasses(t, r.pool, r.engine, r.admission)
	r.writesStatuses()
	r.catchUp()
	if shown := r.dispatch.last(); shown.seq != setBack.seq || shown.status != setBack.status {
		t.Fatalf("after a tick Dispatch shows %+v, want the historical event to stand with no daemon write; its log is %+v", shown, r.dispatch.log)
	}
	if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Status != "in_progress" || child.DispatchStatus != "testing" {
		t.Fatalf("after a tick the child's record = status %s, Dispatch status %s, want in_progress locally and the historical testing on Dispatch", child.Status, child.DispatchStatus)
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
