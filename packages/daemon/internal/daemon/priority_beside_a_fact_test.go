package daemon

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/admit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/lockwaittest"
)

const answeredRoot = "CAPTURE-7"

type pausedWriter struct{ reached, resume chan struct{} }

func newPausedWriter() pausedWriter {
	return pausedWriter{reached: make(chan struct{}), resume: make(chan struct{})}
}

func (p pausedWriter) pause(ctx context.Context) error {
	close(p.reached)
	select {
	case <-p.resume:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (p pausedWriter) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, p.pause(ctx)
}

type writeOnAnOlderCopy struct {
	pausedWriter
	w   *workflowRuntime
	key string
}

func (f writeOnAnOlderCopy) write(ctx context.Context, tx pgx.Tx) error {
	issue, err := f.w.records.Issue(ctx, tx, f.key)
	if err != nil {
		return err
	}
	if err := f.pause(ctx); err != nil {
		return err
	}
	if err := store.LockAdmission(ctx, tx); err != nil {
		return err
	}
	issue.TakenBack = true
	return f.w.engine.WriteIssue(ctx, tx, *issue)
}

func (f writeOnAnOlderCopy) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, f.write(ctx, tx)
}

func besideAPausedWriter(t *testing.T, pool *store.Pool, paused pausedWriter, first, second func() error) {
	t.Helper()
	started := func(run func() error) <-chan error {
		ended := make(chan error, 1)
		go func() { ended <- run() }()
		return ended
	}
	firstEnds := started(first)
	testwait.Receive(t, "the first writer to pause inside its transaction", paused.reached)
	secondEnds := started(second)
	testwait.Eventually(t, "the second writer to end or to wait for the first", func() bool {
		if len(secondEnds) > 0 || pool.FactGateWaiting() > 0 {
			return true
		}
		var waits bool
		err := pool.QueryRow(t.Context(), "select exists (select from pg_stat_activity where datname = current_database() and "+lockwaittest.Waiting+")").Scan(&waits)
		return err == nil && waits
	})
	close(paused.resume)
	if err := testwait.Receive(t, "the first writer to commit", firstEnds); err != nil {
		t.Fatalf("the first writer: %v", err)
	}
	if err := testwait.Receive(t, "the second writer to end", secondEnds); err != nil {
		t.Fatalf("the second writer: %v", err)
	}
}

type priorityEntry func(ctx context.Context, w *workflowRuntime, client *droppingDispatch, key string) error

func priorityEntries() map[string]priorityEntry {
	return map[string]priorityEntry{
		"its event": func(ctx context.Context, w *workflowRuntime, client *droppingDispatch, key string) error {
			seq := client.showPriority(key, 1)
			return w.recordEventPriorities(ctx, dispatch.WorkflowSnapshot{Issue: key, Revision: seq},
				intake.IssueHint{Issue: key, Revision: seq, Event: 1000 + seq, Kind: "issue.updated", Priority: true}, w.dispatch.IssueEvent)
		},
		"a listing": func(ctx context.Context, w *workflowRuntime, client *droppingDispatch, key string) error {
			client.showPriority(key, 1)
			listed, err := client.ListIssues(ctx, w.dispatchProject, nil)
			if err != nil {
				return err
			}
			return w.reconcileTaskAdmission(ctx, listed, false)
		},
	}
}

type decidedIssue struct {
	w      *workflowRuntime
	client *droppingDispatch
	key    string
	decide func(then ...intake.Handler) error
	stands func(record.Issue) bool
}

func answersARoot(t *testing.T, rig *issueReconcileRig) func(...intake.Handler) error {
	return func(then ...intake.Handler) error {
		_, err := intake.ApplyFact(t.Context(), rig.w.pool, "dispatch", "answer-"+answeredRoot, intake.DispatchAskClosed{Key: answeredRoot,
			Ask: "ask-" + answeredRoot, Kind: record.AskQuestion, State: "answered", Actor: aPerson, Mark: record.EventMark{Seq: 1}},
			append([]intake.Handler{rig.w.engine, rig.w.admission}, then...)...)
		return err
	}
}

func rootAPersonAnswers(t *testing.T) decidedIssue {
	rig := newIssueReconcileRig(t)
	waitingRoots(t, rig.w.pool, answeredRoot)
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: answeredRoot, ResolvedRepo: "acme/widgets", Title: answeredRoot,
		Status: "in_progress", Rank: "A", HandedOver: true, LastSeq: 1})
	return decidedIssue{w: rig.w, client: rig.client, key: answeredRoot, decide: answersARoot(t, rig),
		stands: func(issue record.Issue) bool { return issue.Answered() }}
}

func rootARolePasses(at, to phase.Phase, completed intake.HandoffComplete) func(*testing.T) decidedIssue {
	return func(t *testing.T) decidedIssue {
		rig := newNewsPathRig(t, 4, pathMember{key: pathRoot, at: at})
		client := &droppingDispatch{}
		client.listed = []dispatch.IssueSummary{{Key: pathRoot, ResolvedRepo: "acme/widgets", Title: pathRoot, Status: "in_progress", Rank: "A0",
			HandedOver: true, LastSeq: 1}}
		completed, generation := completed, readIssue(t, rig.pool, pathRoot).Generation
		completed.Issue, completed.Generation, completed.Commit = pathRoot, generation, pathHead(pathRoot)
		completed.Claim, completed.Summary, completed.HandoffVersion = mustClaimToken(t, pathRoot, completed.Role), "done", 1
		return decidedIssue{client: client, key: pathRoot,
			w: &workflowRuntime{pool: rig.pool, records: rig.records, engine: rig.engine, admission: rig.admission,
				handlers: []intake.Handler{rig.engine, rig.admission}, dispatch: client, dispatchProject: "LEGION", log: quietLogger()},
			decide: func(then ...intake.Handler) error {
				result, err := complete(t, t.Context(), rig.pool, "pass-of-"+string(completed.Role), completed,
					append([]intake.Handler{rig.engine, rig.admission}, then...)...)
				if err == nil && result.Refusal != nil {
					t.Errorf("the pass of the %s was refused: %+v", completed.Role, result.Refusal)
				}
				return err
			},
			stands: func(issue record.Issue) bool { return issue.Phase == to }}
	}
}

// TestAPriorityAndTheDecisionCommittedWhileItWaitsBothStand pauses a decision after it wrote the issue and before
// it commits, and records a priority of the same issue beside it.
func TestAPriorityAndTheDecisionCommittedWhileItWaitsBothStand(t *testing.T) {
	t.Parallel()
	for name, issueOf := range map[string]func(*testing.T) decidedIssue{
		"a person's answer": rootAPersonAnswers,
		"a tester's pass": rootARolePasses(phase.Testing, phase.Reviewing,
			intake.HandoffComplete{Role: claim.RoleTester, HandoffRecord: "test-1", Verdict: "pass"}),
		"a reviewer's approval": rootARolePasses(phase.Reviewing, phase.Accepting,
			intake.HandoffComplete{Role: claim.RoleReviewer, HandoffRecord: "review-1"}),
	} {
		for entry, prioritize := range priorityEntries() {
			t.Run(name+" beside the priority of "+entry, func(t *testing.T) {
				t.Parallel()
				issue, paused := issueOf(t), newPausedWriter()
				besideAPausedWriter(t, issue.w.pool, paused, func() error { return issue.decide(paused) },
					func() error { return prioritize(t.Context(), issue.w, issue.client, issue.key) })
				got := readIssue(t, issue.w.pool, issue.key)
				if !issue.stands(*got) || got.Priority != record.P1 {
					t.Errorf("%s stands in %s at %s, answered %t; want the decision kept and P1", issue.key, got.Phase, got.Priority, got.Answered())
				}
			})
		}
	}
}

// TestAPriorityStandsAfterAWriterThatReadTheIssueBeforeIt pauses a fact, and an admission pass, between its read
// of the issue and its write of the whole row, and records a priority of the same issue beside it.
func TestAPriorityStandsAfterAWriterThatReadTheIssueBeforeIt(t *testing.T) {
	t.Parallel()
	writers := map[string]func(context.Context, writeOnAnOlderCopy) error{
		"a fact": func(ctx context.Context, older writeOnAnOlderCopy) error {
			_, err := intake.ApplyFact(ctx, older.w.pool, "dispatch", "older-copy", intake.DispatchAskClosed{Key: older.key}, older)
			return err
		},
		"an admission pass": func(ctx context.Context, older writeOnAnOlderCopy) error {
			return store.TransactAdmission(ctx, older.w.pool, older.write)
		},
	}
	for name, write := range writers {
		for _, key := range []string{reconcileRunning, reconcileWaiting} {
			for entry, prioritize := range priorityEntries() {
				t.Run(name+" and the priority of "+key+" from "+entry, func(t *testing.T) {
					t.Parallel()
					rig, paused := newIssueReconcileRig(t), newPausedWriter()
					besideAPausedWriter(t, rig.w.pool, paused,
						func() error { return write(t.Context(), writeOnAnOlderCopy{pausedWriter: paused, w: rig.w, key: key}) },
						func() error { return prioritize(t.Context(), rig.w, rig.client, key) })
					got := readIssue(t, rig.w.pool, key)
					if !got.TakenBack || got.Priority != record.P1 {
						t.Errorf("%s is taken back %t at %s, want the other writer's change and P1", key, got.TakenBack, got.Priority)
					}
				})
			}
		}
	}
}

type hookAfterRead struct {
	record.Store
	key   string
	after func()
}

func (h *hookAfterRead) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := h.Store.Issue(ctx, tx, key)
	if after := h.after; after != nil && key == h.key {
		h.after = nil
		after()
	}
	return issue, err
}

type listingWithHistory struct{ *listingThenHook }

func (d listingWithHistory) EventsPage(_ context.Context, key string, after int64) (dispatch.EventPage, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return storedEventsPage(key, after, d.logs[key])
}

const listedTitle = "The title that the listing shows"

func queuedRootWithANewTitle(t *testing.T) (rig *issueReconcileRig, list func() error) {
	rig = newIssueReconcileRig(t)
	putOutboxIssue(t, rig.w.pool, rig.w.records, record.Issue{Key: answeredRoot, Tree: answeredRoot, Project: "CAPTURE", Title: answeredRoot,
		Phase: phase.AwaitingPerson, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "A", HandedOver: true, LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Awaiting: &record.Awaiting{Ask: "ask-" + answeredRoot}})
	rig.client.listed = append(rig.client.listed, dispatch.IssueSummary{Key: answeredRoot, ResolvedRepo: "acme/widgets", Title: answeredRoot,
		Status: "todo", Rank: "A", HandedOver: true, LastSeq: 1})
	rig.client.move(t, answeredRoot, "title", func(summary *dispatch.IssueSummary) { summary.Title = listedTitle })
	client := listingWithHistory{&listingThenHook{droppingDispatch: rig.client}}
	rig.w.dispatch, rig.w.taskIssues = client, &taskIssueQueue{work: rig.w, client: client}
	return rig, func() error {
		listed, err := client.ListIssues(t.Context(), "CAPTURE", nil)
		if err != nil {
			return err
		}
		rig.w.admission.UseTaskAdmission(client.WorkflowSnapshot, rig.w.wakeIssueReconcile)
		return rig.w.reconcileTaskAdmission(t.Context(), listed, false)
	}
}

func onceTheListingReadTheRoot(t *testing.T, rig *issueReconcileRig, list, write func() error) {
	t.Helper()
	records := &hookAfterRead{Store: rig.w.records, key: answeredRoot, after: func() {
		if err := write(); err != nil {
			t.Errorf("the write once the listing read %s: %v", answeredRoot, err)
		}
	}}
	rig.w.admission = admit.New(records, rig.w.engine, 1, "CAPTURE", quietLogger())
	if err := list(); err != nil {
		t.Fatalf("list %s: %v", answeredRoot, err)
	}
	if records.after != nil {
		t.Fatalf("the listing did not read %s, so this case decides nothing", answeredRoot)
	}
}

// TestAListingAndTheAnswerOfAQueuedRootBothStand shows a new title of a queued root in a listing while a person
// answers the root.
func TestAListingAndTheAnswerOfAQueuedRootBothStand(t *testing.T) {
	t.Parallel()
	for name, listBeside := range map[string]func(t *testing.T, rig *issueReconcileRig, list func() error){
		"the answer waits to commit": func(t *testing.T, rig *issueReconcileRig, list func() error) {
			answer, paused := answersARoot(t, rig), newPausedWriter()
			besideAPausedWriter(t, rig.w.pool, paused, func() error { return answer(paused) }, list)
		},
		"the answer commits once the listing read the root": func(t *testing.T, rig *issueReconcileRig, list func() error) {
			answer := answersARoot(t, rig)
			onceTheListingReadTheRoot(t, rig, list, func() error { return answer() })
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, list := queuedRootWithANewTitle(t)
			listBeside(t, rig, list)
			rig.w.reconcileOwed(t.Context())
			if got := readIssue(t, rig.w.pool, answeredRoot); !got.Answered() || got.Title != listedTitle {
				t.Errorf("%s is answered %t under the title %q, want the person's answer kept and the title %q", answeredRoot, got.Answered(), got.Title, listedTitle)
			}
		})
	}
}

// TestAListingLeavesTheSequenceOfARootThatAStopReachesMeanwhile stops a queued root once a listing has read it.
// A stopped issue keeps its sequence, so that its own notice of the stop is not taken for an older event.
func TestAListingLeavesTheSequenceOfARootThatAStopReachesMeanwhile(t *testing.T) {
	t.Parallel()
	rig, list := queuedRootWithANewTitle(t)
	onceTheListingReadTheRoot(t, rig, list, func() error {
		return store.Transact(t.Context(), rig.w.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := rig.w.records.MarkStopped(ctx, tx, []string{answeredRoot}, reconcileRunning)
			return err
		})
	})
	if got := readIssue(t, rig.w.pool, answeredRoot); got.StoppedBy != reconcileRunning || got.LastDispatchSeq != 1 {
		t.Errorf("%s is stopped by %q at sequence %d, want it stopped by %s at sequence 1", answeredRoot, got.StoppedBy, got.LastDispatchSeq, reconcileRunning)
	}
}
