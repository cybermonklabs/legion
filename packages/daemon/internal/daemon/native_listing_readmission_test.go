package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/config"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghbranch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow/workflowtest"
)

// G is a done root at 1. A stop of OTHER-1 reached G at 2, a person moved G back to todo at 3, and
// the person commented at 5. The issue reconcile lists G at todo at 5 on the native route
// (reconcileTaskAdmission), its stream delivery of 3 given up. A newer stop of OTHER-1 reaches G at 6.
const (
	nativeReadmitKey, nativeReadmitSource                             = "LEGION-208", "OTHER-1"
	nativeReadmitEarlySeq, nativeReadmitMoveSeq, nativeReadmitLateSeq = 2, 3, 4
	nativeReadmitListedSeq, nativeReadmitAfterSeq                     = 5, 6
)

var nativeReadmitPerson = dispatch.Actor{Kind: "user", ID: "alice"}

func nativeReadmitStop(seq, bySeq int64) json.RawMessage {
	return issueEvent(nativeReadmitKey, seq, intake.StopReachedEventType, nativeReadmitPerson,
		map[string]any{"by": nativeReadmitSource, "by_seq": bySeq, "cause": "backlog"})
}

func nativeReadmitNote(seq int64) json.RawMessage {
	return issueEvent(nativeReadmitKey, seq, "message.created", nativeReadmitPerson, map[string]any{"body": "a note"})
}

// nativeReadmitLog is G's log after its done at 1: the person's move to todo at 3, or a comment
// there when moved is false, so the log proves no move back to todo up to the listing.
func nativeReadmitLog(moved bool) []json.RawMessage {
	third := nativeReadmitNote(nativeReadmitMoveSeq)
	if moved {
		third = nativeStatusMove(nativeReadmitKey, nativeReadmitMoveSeq, nativeReadmitPerson, "todo", nil)
	}
	return []json.RawMessage{nativeReadmitStop(nativeReadmitEarlySeq, 14), third, nativeReadmitNote(nativeReadmitListedSeq),
		nativeReadmitStop(nativeReadmitAfterSeq, 15)}
}

// nativeReadmitRig is the native route: taskSynchronize's engine and admission behind the listing,
// and the issue worker that applies an issue.stopped notification (applyStopReached).
type nativeReadmitRig struct {
	t      *testing.T
	w      *workflowRuntime
	client *eventLogDispatch
	queue  *taskIssueQueue
	passes int
}

func newNativeReadmitRig(t *testing.T, log []json.RawMessage, readErr error) *nativeReadmitRig {
	t.Helper()
	pool, records := isolatedOutboxPool(t), record.NewStore()
	putOutboxIssue(t, pool, records, record.Issue{Key: nativeReadmitKey, Tree: nativeReadmitKey, Project: "LEGION", Title: nativeReadmitKey,
		Phase: phase.Done, Generation: 1, Status: record.DoneStatus, DispatchStatus: record.DoneStatus, Rank: "A", HandedOver: true,
		LastDispatchSeq: 1, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.ConfirmNeverMerged(ctx, tx, nativeReadmitKey)
	})
	engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories,
		Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	admission := admit.New(records, engine, 2, "LEGION", quietLogger())
	handlers := admit.Handlers(records, "LEGION", engine, admission)
	client := &eventLogDispatch{logs: map[string][]json.RawMessage{nativeReadmitKey: log}, logErrs: map[string]error{nativeReadmitKey: readErr}}
	repos := newRepositories("LEGION", ghrepo.Renames{})
	repos.fill(ghrepo.MustParse("acme/widgets"))
	branches := newDefaultBranches(roleTokens{}, repos, "", defaultBranchTTL, time.Now)
	branches.read["acme/widgets"] = defaultBranchRead{repository: ghbranch.Repository{Name: ghrepo.MustParse("acme/widgets"), DefaultBranch: "main"}, at: time.Now()}
	w := &workflowRuntime{pool: pool, records: records, admission: admission, engine: engine, handlers: handlers, repositories: repos,
		defaultBranches: branches, dispatch: client, dispatchProject: "LEGION", projectID: "legion", bootID: "native-readmit",
		log: quietLogger(), now: time.Now}
	queue, err := newTaskIssueQueue(w, nil, func(context.Context, dispatch.WorkflowSnapshot) error { return nil })
	if err != nil {
		t.Fatal(err)
	}
	life, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	queue.life, queue.ready, queue.lifecycleHandlers = life, make(chan struct{}), handlers
	w.taskIssues, w.life = queue, life
	return &nativeReadmitRig{t: t, w: w, client: client, queue: queue}
}

// list is the issue reconcile's read of G at todo at 5, as reconcileIssues hands it to
// reconcileTaskAdmission, then the owed admission pass that applies the listing it retained.
func (r *nativeReadmitRig) list() {
	r.t.Helper()
	summary := dispatch.IssueSummary{Key: nativeReadmitKey, Title: nativeReadmitKey, Status: "todo", Rank: "A", HandedOver: true,
		ResolvedRepo: "acme/widgets", LastSeq: nativeReadmitListedSeq}
	if err := r.w.reconcileTaskAdmission(r.t.Context(), []dispatch.IssueSummary{summary}, false); err != nil {
		r.t.Fatalf("the native listing of %s at %d: %v", nativeReadmitKey, nativeReadmitListedSeq, err)
	}
	r.passes++
	if _, err := r.w.applyOwedAdmissionPass(r.t.Context(), fmt.Sprintf("native-readmit-%d", r.passes), intake.OwedPass{Since: time.Now()}); err != nil {
		r.t.Fatalf("the admission pass after the native listing of %s: %v", nativeReadmitKey, err)
	}
}

// notice is the issue worker's read and apply of the stop of OTHER-1 that reached G at seq.
func (r *nativeReadmitRig) notice(seq int64) {
	r.t.Helper()
	hint := intake.IssueHint{Issue: nativeReadmitKey, Kind: intake.StopReachedEventType, Event: 1000 + seq, Revision: seq}
	if err := r.queue.applyStopReached(r.t.Context(), hint, r.queue.work.dispatch.IssueEvent); err != nil {
		r.t.Fatalf("the stop of %s that reached %s at %d: %v", nativeReadmitSource, nativeReadmitKey, seq, err)
	}
}

func (r *nativeReadmitRig) issue() record.Issue {
	r.t.Helper()
	got := readIssue(r.t, r.w.pool, nativeReadmitKey)
	if got == nil {
		r.t.Fatalf("%s has no record", nativeReadmitKey)
	}
	return *got
}

// readOwed is the revision of G that the issue worker's retry reads owe (taskIssueQueue.deferRead).
func (r *nativeReadmitRig) readOwed() int64 {
	r.queue.mu.Lock()
	defer r.queue.mu.Unlock()
	return r.queue.retryReads[nativeReadmitKey]
}

// requireReadmitted holds G to the re-admission the listing at 5 owes: generation 2, opened at the
// person's move back to todo at 3, not at the listing's 5, with Dispatch's 5 recorded.
func (r *nativeReadmitRig) requireReadmitted(got record.Issue) {
	r.t.Helper()
	if got.Generation != 2 || got.ReadmittedGeneration != 2 || got.StoppedBy != "" || !record.InWorkflow(got) {
		r.t.Fatalf("%s after the native listing at %d = generation %d, re-admitted at generation %d, stopped by %q, in the workflow %t; "+
			"want it re-admitted at generation 2", nativeReadmitKey, nativeReadmitListedSeq, got.Generation, got.ReadmittedGeneration,
			got.StoppedBy, record.InWorkflow(got))
	}
	if got.ReadmittedSeq != nativeReadmitMoveSeq || got.LastDispatchSeq != nativeReadmitListedSeq {
		r.t.Errorf("%s after the native listing = re-admitted at sequence %d, Dispatch's sequence %d; want the move back to todo at %d and the listing's %d",
			nativeReadmitKey, got.ReadmittedSeq, got.LastDispatchSeq, nativeReadmitMoveSeq, nativeReadmitListedSeq)
	}
}

// TestANativeListingReadmissionOutdatesOnlyAStopBeforeTheReopeningMove is the native route's
// TestAListingReadmissionOutdatesOnlyAStopBeforeTheReopeningMove (workflow). The native listing
// re-admits G at its move back to todo at 3, which it reads from G's event log, not at the
// listing's 5. So the stop sent at 6, after the move, stops the new run, and the stop sent at 2,
// before it, applies nothing (settleStopReached against readmitted_seq).
func TestANativeListingReadmissionOutdatesOnlyAStopBeforeTheReopeningMove(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		seq      int64
		wantStop bool
	}{
		{name: "stop_after_the_reopening_move_stops_the_new_run", seq: nativeReadmitAfterSeq, wantStop: true},
		{name: "stop_before_the_reopening_move_applies_nothing", seq: nativeReadmitEarlySeq},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNativeReadmitRig(t, nativeReadmitLog(true), nil)
			r.list()
			readmitted := r.issue()
			r.requireReadmitted(readmitted)
			r.notice(tc.seq)
			got := r.issue()
			switch {
			case tc.wantStop && (got.StoppedBy != nativeReadmitSource || record.InWorkflow(got)):
				t.Errorf("the stop of %s at %d, after the move back to todo at %d, left %s stopped by %q, in the workflow %t; want its new run stopped by %s",
					nativeReadmitSource, tc.seq, nativeReadmitMoveSeq, nativeReadmitKey, got.StoppedBy, record.InWorkflow(got), nativeReadmitSource)
			case !tc.wantStop && (got.StoppedBy != "" || !record.InWorkflow(got) || got.Generation != readmitted.Generation):
				t.Errorf("the stop of %s at %d, before the move back to todo at %d, left %s at generation %d stopped by %q, in the workflow %t; "+
					"want its new run of generation %d unchanged", nativeReadmitSource, tc.seq, nativeReadmitMoveSeq, nativeReadmitKey,
					got.Generation, got.StoppedBy, record.InWorkflow(got), readmitted.Generation)
			}
		})
	}
}

// TestANativeListingThatProvesNoMoveBackToTodoWritesNothingAndListsTheIssueAgain: where G's log
// shows no move back to todo up to the listing, or cannot be read, the native listing re-admits
// nothing and writes nothing, so the person's todo still applies on its own event, and it owes G
// another read (taskIssueQueue.deferRead). That read, whose log shows the move at 3, re-admits G.
func TestANativeListingThatProvesNoMoveBackToTodoWritesNothingAndListsTheIssueAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		log     []json.RawMessage
		readErr error
	}{
		{name: "no_move_back_to_todo_in_the_log", log: nativeReadmitLog(false)},
		{name: "the_log_cannot_be_read", log: nativeReadmitLog(true), readErr: errors.New("Dispatch is restarting")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newNativeReadmitRig(t, tc.log, tc.readErr)
			before := r.issue()
			r.list()
			got := r.issue()
			if got.Generation != before.Generation || got.ReadmittedGeneration != before.ReadmittedGeneration || got.ReadmittedSeq != before.ReadmittedSeq ||
				got.Status != before.Status || got.DispatchStatus != before.DispatchStatus || got.LastDispatchSeq != before.LastDispatchSeq {
				t.Fatalf("%s after a native listing at %d that proves no move back to todo = generation %d re-admitted %d at %d, %s with Dispatch's %s at %d; "+
					"want it as it stood, generation %d re-admitted %d at %d, %s with Dispatch's %s at %d", nativeReadmitKey, nativeReadmitListedSeq,
					got.Generation, got.ReadmittedGeneration, got.ReadmittedSeq, got.Status, got.DispatchStatus, got.LastDispatchSeq,
					before.Generation, before.ReadmittedGeneration, before.ReadmittedSeq, before.Status, before.DispatchStatus, before.LastDispatchSeq)
			}
			if owed := r.readOwed(); owed != nativeReadmitListedSeq {
				t.Fatalf("the native listing that proved no move left a read of %s owed at %d, want one at the listing's %d",
					nativeReadmitKey, owed, nativeReadmitListedSeq)
			}
			r.client.logs[nativeReadmitKey], r.client.logErrs[nativeReadmitKey] = nativeReadmitLog(true), nil
			r.list()
			r.requireReadmitted(r.issue())
		})
	}
}
