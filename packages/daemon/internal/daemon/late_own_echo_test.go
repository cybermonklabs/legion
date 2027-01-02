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
	"github.com/sjawhar/legion/daemon/internal/workflow"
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

func TestTheCloseSurvivesAnOutstandingTestingEchoFromThePredecessor(t *testing.T) {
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
	r.catchUpThrough(echo.seq)
	if child := storedIssueOf(t, t.Context(), r.pool, r.records, ownerMoveChild); child.Phase != phase.Verifying || child.Status != "in_progress" || child.LastDispatchSeq != echo.seq { // R47: only the architect uses testing/needs_review
		t.Fatalf("after the late testing echo the child stands in %s at %s and sequence %d, want verifying at testing and sequence %d",
			child.Phase, child.Status, child.LastDispatchSeq, echo.seq)
	}
	r.closesDelivered()
	if shown := r.dispatch.last().status; shown != record.DoneStatus {
		t.Fatalf("Dispatch shows the child at %s after the daemon closed it, want done; its log is %+v", shown, r.dispatch.log)
	}
	r.catchUp()
	if child := storedIssueOf(t, context.Background(), r.pool, r.records, ownerMoveChild); child.Status != record.DoneStatus || r.dispatch.closeRequests != 1 {
		t.Fatalf("child status = %s after %d verified-close requests, want done after one request", child.Status, r.dispatch.closeRequests)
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
	r.closesDelivered()
}

func (r *ownerMoveRig) closesDelivered() {
	r.t.Helper()
	r.writesStatuses()
	child := storedIssueOf(r.t, r.t.Context(), r.pool, r.records, ownerMoveChild)
	shown := r.dispatch.last()
	snapshot := deliveredSnapshot(ownerMoveChild, func(snapshot *dispatch.WorkflowSnapshot) {
		snapshot.Status, snapshot.Revision = shown.status, shown.seq
		merge := child.Merge
		snapshot.PullRequests = []dispatch.WorkflowPull{{Repository: merge.Repo, Number: merge.Number,
			Head: merge.Head, Merge: merge.SHA, State: "merged", Base: merge.Base, Protected: true}}
		snapshot.Checks = nil
	})
	w := workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, closeState: func(_ context.Context, issue string) (dispatch.CloseState, error) {
		if issue != ownerMoveChild {
			return dispatch.CloseState{}, fmt.Errorf("unexpected Close read of %s", issue)
		}
		return dispatch.CloseState{Issue: ownerMoveChild, State: "open", Revision: shown.seq}, nil
	}}
	if err := w.closeDelivered(r.t.Context(), snapshot); err != nil {
		r.t.Fatalf("request the child's verified close: %v", err)
	}
	r.writesStatuses()
	r.catchUp()
}

func (r *ownerMoveRig) merges(pullRequest int) {
	r.t.Helper()
	ctx := context.Background()
	takeObservedMerge(r.t, r.pool, r.records, r.engine, ownerMoveChild, "acme/widgets", pullRequest, fmt.Sprintf("merge-%d", pullRequest), time.Now())
	if child := storedIssueOf(r.t, ctx, r.pool, r.records, ownerMoveChild); child.Phase != phase.Verifying {
		r.t.Fatalf("the merged child stands in %s, want verifying", child.Phase)
	}
}

func takeObservedMerge(t *testing.T, pool *store.Pool, records record.Store, engine *workflow.Engine, issue, repo string, number int, merge string, mergedAt time.Time) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update pull_requests set state = 'merged', base = 'main', merge_sha = $3, merged_at = $4
		where repo = $1 and number = $2 and issue = $5`, repo, number, merge, mergedAt, issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the merge of %s#%d for %s: %s (%v)", repo, number, issue, tag, err)
	}
	if err := store.TransactScoped(engine.OpenFact(t.Context()), pool, "take the observed merge", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		stored, err := records.Issue(ctx, tx, issue)
		if err != nil || stored == nil {
			return fmt.Errorf("read %s to take its merge: %v", issue, err)
		}
		return engine.TakeMerge(ctx, tx, *stored, "default", repo, number, true)
	}); err != nil {
		t.Fatalf("take the observed merge of %s#%d for %s: %v", repo, number, issue, err)
	}
}
