package daemon

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/core/taskgraph"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/experiment"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/storetext"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

type taskHintRead struct {
	hint            intake.IssueHint
	discoverOutside bool
	refreshRank     bool
	complete        []func(error)
}

type pendingTaskIssue struct {
	count  int
	reload *taskHintRead
}

type taskIssueQueue struct {
	engine            *engine.Engine
	work              *workflowRuntime
	client            dispatch.TaskIssueClient
	apply             func(context.Context, dispatch.WorkflowSnapshot) error
	prepare           func(context.Context, string) error
	lifecycleHandlers []intake.Handler
	beforeSnapshot    func(context.Context, string)
	ready             <-chan struct{}
	life              context.Context
	retained          func(context.Context, string) ([]string, error)
	mu                sync.Mutex
	issues            map[string]*pendingTaskIssue
	outside           taskIssueLinks
	teamSources       taskIssueLinks
	room              chan struct{}
	roster            chan struct{}
	retryRoster       bool
	retryReads        map[string]int64
	soon              sync.Map
	// bootPass is the boot whose first roster pass still owes its durable mark, and pass counts the
	// reconciles that pass offers while it reads the roster.
	bootPass            int64
	pass                *rosterPass
	retryReplays        []listedReplay
	statusReplayRelists map[string]bool
	// statusReplayed is the listed revision through which the worker has passed each issue's listed
	// status history (applyListedStatusReplay).
	statusReplayed  map[string]int64
	retryAdmissions map[string]time.Time

	// The notice composition offers delivery only while this exact parent task owns the remedy.
	offerClosedChildCheckNotice func(context.Context, pgx.Tx, string, record.ClosedChildCheckNotice) error
}

func newTaskIssueQueue(w *workflowRuntime, client dispatch.TaskIssueClient, apply func(context.Context, dispatch.WorkflowSnapshot) error) (*taskIssueQueue, error) {
	workers, err := engine.New(engine.Config{Pool: w.pool.PG(), Project: w.dispatchProject, Log: w.log, Now: w.clockNow})
	if err != nil {
		return nil, err
	}
	return &taskIssueQueue{engine: workers, work: w, client: client, apply: apply, issues: make(map[string]*pendingTaskIssue),
		outside: make(taskIssueLinks), teamSources: make(taskIssueLinks), room: make(chan struct{}), roster: make(chan struct{}, 1)}, nil
}

func (q *taskIssueQueue) offer(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
	return q.offerIssue(ctx, hint, nil, complete)
}

func (q *taskIssueQueue) offerIssue(ctx context.Context, hint intake.IssueHint, replayGuard func() error, complete func(error)) bool {
	return q.offerWork(ctx, hint, replayGuard, nil, complete)
}

func (q *taskIssueQueue) offerWork(ctx context.Context, hint intake.IssueHint, replayGuard func() error, replay *listedReplay, complete func(error)) bool {
	if q.life != nil && replayGuard == nil {
		ctx = q.life
	}
	q.mu.Lock()
	pending := q.issues[hint.Issue]
	if pending == nil {
		pending = &pendingTaskIssue{}
	}
	local := claim.KeyOfProject(q.work.dispatchProject, hint.Issue)
	discoverOutside := local && hint.Kind == report.TaskDependencyChangedEvent
	refreshRank := local && (discoverOutside || hint.Kind == "plan.recorded" || hint.Kind == "pull_request.finalized" ||
		hint.Kind == "issue.pull_request_attribution_changed")
	coalesce := hint.Reload && replayGuard == nil
	if coalesce && pending.reload != nil {
		pending.reload.discoverOutside = pending.reload.discoverOutside || discoverOutside
		pending.reload.refreshRank = pending.reload.refreshRank || refreshRank
		if hint.Revision > pending.reload.hint.Revision {
			pending.reload.hint = hint
		}
		if complete != nil {
			pending.reload.complete = append(pending.reload.complete, complete)
		}
		q.mu.Unlock()
		return true
	}
	if pending.count >= 2 {
		q.mu.Unlock()
		return false
	}
	item := &taskHintRead{hint: hint, discoverOutside: discoverOutside, refreshRank: refreshRank}
	if complete != nil {
		item.complete = append(item.complete, complete)
	}
	task := engine.Task{
		Name: "reconcile task workflow", Keys: []engine.Key{engine.Issue(hint.Issue)}, Root: engine.NoTree(),
		Open: func(ctx context.Context) error {
			q.mu.Lock()
			if pending.reload == item {
				pending.reload = nil
			}
			current, discoverOutside, refreshRank := item.hint, item.discoverOutside, item.refreshRank
			q.mu.Unlock()
			ctx = pg.ForConcurrentWorker(ctx)
			if q.ready != nil {
				select {
				case <-ctx.Done():
					return ctx.Err()
				case <-q.ready:
				}
			}
			if replay != nil {
				return q.applyListedStatusReplay(ctx, replay)
			}
			q.mu.Lock()
			_, replaying := q.statusReplayRelists[current.Issue]
			q.mu.Unlock()
			if replaying {
				return fmt.Errorf("the issue worker is replaying the listed status history of %s", current.Issue)
			}
			if replayGuard != nil {
				if err := replayGuard(); err != nil {
					return err
				}
			}
			if refreshRank && q.work.admission != nil {
				if err := q.work.readRankOrder(ctx); err != nil {
					return err
				}
			}
			err := q.reconcile(ctx, current)
			if discoverOutside && ctx.Err() == nil {
				err = errors.Join(err, q.discoverOutsideGrants(ctx, current.Issue))
			}
			return err
		},
	}
	end := func() {}
	if q.life != nil && replayGuard != nil {
		if q.life.Err() != nil {
			q.mu.Unlock()
			return false
		}
		replay, cancel := context.WithCancel(ctx)
		stop := context.AfterFunc(q.life, cancel)
		end = func() {
			stop()
			cancel()
		}
		ctx = replay
	}
	accepted, err := q.engine.Offer(ctx, task, func(_ engine.Done, err error) {
		defer end()
		q.mu.Lock()
		if pending.reload == item {
			pending.reload = nil
		}
		pending.count--
		if pending.count == 0 {
			delete(q.issues, hint.Issue)
		}
		close(q.room)
		q.room = make(chan struct{})
		q.mu.Unlock()
		for _, complete := range item.complete {
			complete(err)
		}
	})
	if accepted {
		q.issues[hint.Issue] = pending
		pending.count++
		pending.reload = nil
		if coalesce {
			pending.reload = item
		}
	}
	q.mu.Unlock()
	if !accepted {
		end()
	}
	if err != nil && !errors.Is(err, context.Canceled) {
		q.work.log.Error("could not schedule an issue notification", "issue", hint.Issue, "error", err)
	}
	return accepted
}

type taskIssueEventRead = func(context.Context, string, int64) (json.RawMessage, bool, error)

type reconcileEventKey struct {
	issue string
	id    int64
}

// reconcileEvents caches successful Dispatch event reads for one reconcile.
type reconcileEvents struct {
	q      *taskIssueQueue
	stored map[reconcileEventKey]json.RawMessage
}

func (q *taskIssueQueue) reconcileEventReader() *reconcileEvents {
	return &reconcileEvents{q: q, stored: make(map[reconcileEventKey]json.RawMessage)}
}

func (e *reconcileEvents) read(ctx context.Context, issue string, id int64) (json.RawMessage, bool, error) {
	key := reconcileEventKey{issue: issue, id: id}
	if raw, ok := e.stored[key]; ok {
		return raw, true, nil
	}
	raw, found, err := e.q.work.dispatch.IssueEvent(ctx, issue, id)
	if err == nil && found {
		e.stored[key] = raw
	}
	return raw, found, err
}

type workflowBehindError struct {
	issue       string
	shown, need int64
}

func (e workflowBehindError) Error() string {
	return fmt.Sprintf("workflow of %s is at revision %d, need at least %d", e.issue, e.shown, e.need)
}

// reconcile reads hint's issue and applies what Dispatch shows. A workflow read behind a numbered
// notification for this project lets intake check the event once the notification is old.
func (q *taskIssueQueue) reconcile(ctx context.Context, hint intake.IssueHint) error {
	return q.reconcileWithStopLimit(ctx, hint, 0)
}

// reconcileWithStopLimit is reconcile with the walk for missed stops limited to stopThrough when it is
// not zero: the issue worker replays one listed status event at a time (applyListedStatusReplay).
func (q *taskIssueQueue) reconcileWithStopLimit(ctx context.Context, hint intake.IssueHint, stopThrough int64) error {
	err := q.reconcileWith(ctx, hint, q.reconcileEventReader(), stopThrough)
	if ctx.Err() == nil && errors.Is(err, runtime.ErrAwaitingPodRound) && onlyTaskStartWait(err) {
		q.deferRead(hint)
		return nil
	}
	if _, behind := err.(workflowBehindError); behind && ctx.Err() == nil &&
		hint.Event > 0 && hint.Revision > 0 && claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
		return &intake.DispatchEventUnconfirmedError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision, Err: err}
	}
	return err
}

func (q *taskIssueQueue) reconcileWith(ctx context.Context, hint intake.IssueHint, events *reconcileEvents, stopThrough int64) (err error) {
	defer func() {
		if err == nil {
			q.work.letWaitingRetrosGo(hint.Issue, func(string) bool { return true })
		}
	}()
	if q.prepare != nil && claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
		if err := q.prepare(ctx, hint.Issue); err != nil {
			return err
		}
	}
	snapshot, err := q.workflowSnapshot(ctx, hint.Issue)
	if err != nil {
		if dispatch.Missing(err) {
			return q.work.clearPausedTaskStarts(ctx, hint.Issue)
		}
		return err
	}
	if snapshot.Issue != hint.Issue {
		return fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, hint.Issue)
	}
	if snapshot.Revision < hint.Revision {
		return workflowBehindError{issue: hint.Issue, shown: snapshot.Revision, need: hint.Revision}
	}
	// Keep task notices before any close based on this snapshot queues a session end.
	if snapshot.Project == q.work.dispatchProject {
		if err := q.work.noticeTaskFinishes(ctx, snapshot); err != nil {
			return q.withUnstoredEvent(ctx, hint, events, err)
		}
	}
	q.work.letWithdrawnRetrosGo(snapshot)
	if !snapshot.PositionalPlan() {
		ctx = blockers.WithNativeAdmission(ctx, func(_ context.Context, key string) bool { return key == snapshot.Issue })
		snapshot.Admission.BlockedBy = nil
	}
	return q.releaseBeforeResume(ctx, snapshot, q.reconcileSnapshot(ctx, hint, snapshot, events, stopThrough))
}

// withUnstoredEvent answers a reconcile that stops with err before it applies the notification
// hint. Where Dispatch stores no event that hint names, the answer holds that too, as it does when
// a later step of the reconcile fails (reconcileSnapshot), so a stop here hides no missing event.
// The answer holds err in each case, so the intake gives the notification back and drops none.
func (q *taskIssueQueue) withUnstoredEvent(ctx context.Context, hint intake.IssueHint, events *reconcileEvents, err error) error {
	if hint.Event <= 0 || hint.Revision <= 0 || ctx.Err() != nil || q.work.dispatch == nil {
		return err
	}
	_, found, readErr := events.read(ctx, hint.Issue, hint.Event)
	switch {
	case readErr != nil:
		return errors.Join(err, readErr)
	case !found:
		return errors.Join(err, &intake.DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision})
	}
	return err
}

func (q *taskIssueQueue) workflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if q.beforeSnapshot != nil {
		q.beforeSnapshot(ctx, issue)
	}
	return q.client.WorkflowSnapshot(ctx, issue)
}

func (q *taskIssueQueue) reconcileSnapshot(ctx context.Context, hint intake.IssueHint, snapshot dispatch.WorkflowSnapshot, events *reconcileEvents, stopThrough int64) (result error) {
	orderedReplay := stopThrough != 0
	if !orderedReplay {
		stopThrough = snapshot.Revision
	} else if intake.TaskReadmissionFact(snapshot) != nil {
		snapshot = withoutWorkflowReadmission(snapshot)
	}
	var err error
	var foldErr error
	var skippedHeldTodo int64
	var exactHeldClose bool
	if snapshot.Project == q.work.dispatchProject && intake.TaskReadmissionFact(snapshot) != nil {
		var local *record.Issue
		if q.work.records != nil {
			local, err = q.readTaskIssue(ctx, "read the issue before using its readmission receipts", snapshot.Issue)
			if err != nil {
				return err
			}
		}
		if close := snapshotVerifiedRootClose(snapshot); close != nil && local != nil && local.Parent == nil &&
			claim.IsTreeRoot(local.Key, local.Tree) && snapshot.Open && snapshot.Status != "todo" &&
			intake.TaskReadmissionFact(snapshot).Todo == nil {
			last, resumed := snapshot.Lifecycle.Last, snapshot.Lifecycle.Resumed
			if last != nil && last.By != "" && local.StoppedBy == last.By && local.StopSeq == last.Seq &&
				last.Seq < close.Seq && resumed != nil && resumed.Seq < close.Seq {
				skippedHeldTodo = resumed.ID
				exactHeldClose = hint.Kind == "issue.closed" && hint.Event == close.ID && hint.Revision == close.Seq
			}
		}
		snapshot = workflowReadmissionForIssue(snapshot, local)
	}
	readmission := intake.TaskReadmissionFact(snapshot)
	verifiedClose := readmission != nil && readmission.Close != nil && readmission.Close.Seq == snapshot.Lifecycle.CloseSeq
	if snapshot.Project == q.work.dispatchProject && snapshot.Status == record.DoneStatus && q.work.records != nil && !verifiedClose {
		recorded, err := q.work.recordOf(ctx, snapshot.Issue)
		if err != nil {
			foldErr = err
		} else {
			foldErr = q.work.applyCommittedTaskFold(ctx, recorded, snapshot.Revision)
		}
	}
	var missingStopErr error
	withReconcileErrors := func(err error) error {
		if foldErr == nil && missingStopErr == nil {
			return err
		}
		return errors.Join(err, foldErr, missingStopErr)
	}
	var resumed bool
	readEvent := events.read
	if snapshot.Project == q.work.dispatchProject {
		lifecycle := snapshot.Lifecycle
		if lifecycle != nil && q.work.records != nil {
			local, err := q.readTaskIssue(ctx, "read the issue before using its workflow lifecycle", snapshot.Issue)
			if err != nil {
				return err
			}
			if local != nil && !snapshotRecoversTaskLifecycle(snapshot, *local) {
				lifecycle = nil
			}
		}
		if snapshot.Open && snapshot.Status == "todo" && snapshot.Parent != nil && snapshot.People != nil {
			if _, _, err := q.readTaskChildTodoSource(ctx, snapshot, readEvent); err != nil {
				return withReconcileErrors(err)
			}
		}
		before := snapshot.Revision
		if hint.Revision > 0 && hint.Revision <= snapshot.Revision && (hint.Event > 0 || lifecycle == nil) {
			before = hint.Revision - 1
			if hint.Lifecycle && hint.Event > 0 && snapshot.Open &&
				snapshot.Parent == nil && lifecycle != nil && lifecycle.HoldSeq == hint.Revision {
				if park := lifecycle.Holding; park != nil && park.Cause == "backlog" && park.By == hint.Issue &&
					park.ID == hint.Event && park.Seq == hint.Revision && park.Actor.Kind == "user" && park.Actor.ID != "" {
					before = hint.Revision
				}
			}
			if hint.Lifecycle && lifecycle != nil && lifecycle.Readmission != nil {
				if todo := snapshotPersonTodo(snapshot); todo != nil && todo.ID == hint.Event && todo.Seq == hint.Revision {
					before = hint.Revision
				}
			}
		}
		scan := missedStopScan{parentNotice: hint, readEvent: readEvent, orderedReplay: orderedReplay, skippedHeldTodo: skippedHeldTodo}
		defer func() {
			if result != nil {
				q.oweWaitingNotices(hint, scan.waiting)
			}
		}()
		reads, err := q.readsMissedStops(ctx, snapshot)
		if err != nil {
			return withReconcileErrors(err)
		}
		if reads || verifiedClose {
			if err := q.recoverMissedTaskStop(ctx, snapshot, before, 0, &scan, fromScanEnd); err != nil {
				return withReconcileErrors(err)
			}
		}
		if !snapshot.Open && snapshot.Status == record.DoneStatus && snapshot.Parent != nil && !snapshot.PositionalPlan() {
			if err := q.recoverVerifiedTaskChildClose(ctx, snapshot, readEvent); err != nil {
				return withReconcileErrors(err)
			}
		}
		if hint.Reload && !snapshot.Open && snapshot.Status == record.DoneStatus {
			if err := q.judgeHeldCloseAgain(ctx, snapshot, readEvent); err != nil {
				return withReconcileErrors(err)
			}
		}
		closesAsRoot := snapshot.Parent == nil
		if !closesAsRoot && (hint.Kind == "result.retracted" || hint.Kind == "issue.closed" || hint.Kind == "result.recorded") {
			if closesAsRoot, err = q.closesOnItsOwn(ctx, snapshot.Issue, snapshot.Parent.Issue, hint.Kind == "issue.closed"); err != nil {
				return withReconcileErrors(err)
			}
		}
		var waits bool
		switch {
		case hint.HoldsStart && hint.Kind == "issue.closed" && snapshot.Open:
			err = q.takeCloseThatHoldsStart(ctx, snapshot, hint, readEvent)
		case hint.Kind == intake.StopReachedEventType && snapshot.Status == record.DoneStatus:
			q.work.log.Info("issue worker: a stop notice reached an issue Dispatch shows done; it applies nothing",
				"issue", hint.Issue, "seq", hint.Revision, "event_id", intake.DispatchEventID(hint.Event), "shown", snapshot.Revision)
		case hint.Kind == intake.StopReachedEventType:
			waits, err = q.takeStopReached(ctx, hint, readEvent, snapshot.Labeled)
			if _, missing := err.(*intake.DispatchEventNotStoredError); missing {
				missingStopErr, err = err, nil
			}
		case hint.Kind == "artifact.approved" && snapshot.Open && snapshot.Plan != nil:
			err = q.noticeVerificationBranchEntries(ctx, snapshot, hint, readEvent)
		case closesAsRoot && (exactHeldClose || hint.Kind == "result.retracted" || snapshot.Status == record.DoneStatus &&
			(hint.Kind == "issue.closed" || hint.Kind == "result.recorded")):
			err = q.applyTaskCloseObservation(ctx, hint, snapshot, readEvent)
		case !closesAsRoot && (hint.Kind == "result.retracted" || !snapshot.Open &&
			snapshot.Status == record.DoneStatus && hint.Kind == "result.recorded"):
			err = q.applyTaskChildResult(ctx, snapshot, hint, readEvent)
		case hint.Lifecycle && !resumed && (skippedHeldTodo == 0 || hint.Event != skippedHeldTodo):
			forEvent := snapshot
			forEvent.Lifecycle = lifecycle
			resumed, err = q.applyLifecycle(ctx, forEvent, hint, readEvent)
		case !orderedReplay && !hint.Lifecycle && taskSnapshotStops(snapshot):
			// A read that shows a stop no delivered event applied takes it from the current facts (R53).
			err = q.recoverTaskStopFromRead(ctx, snapshot, &scan)
		case hint.Reload && snapshot.Open && snapshot.Status == "todo" && snapshot.Parent == nil && snapshot.Labeled:
			var history *intake.TaskRootHistoryRead
			history, resumed, err = q.recoverTaskRootReopen(ctx, snapshot, false)
			if errors.Is(err, errTaskRootAdmissionMoved) || errors.Is(err, intake.ErrTaskReopenNotAdmitted) {
				return withReconcileErrors(nil)
			}
			if history != nil {
				q.work.wakeIssueReconcile(snapshot.Issue)
			}
		}
		if err != nil {
			return withReconcileErrors(err)
		}
		if (hint.ParentChanged || hint.Kind == "issue.updated") && !snapshotSupersedesChildTodo(snapshot, hint) {
			if err := q.applyTaskTreeEvidence(ctx, snapshot, hint, readEvent); err != nil {
				return withReconcileErrors(err)
			}
		}
		if snapshot.Open && before < stopThrough {
			var applied int64
			if hint.Kind == intake.StopReachedEventType && !waits {
				applied = hint.Event
			}
			if err := q.recoverMissedTaskStop(ctx, snapshot, stopThrough, applied, &scan, fromScanEnd); err != nil {
				return withReconcileErrors(err)
			}
		}
		if hint.ParentChanged {
			parentChanged := scan.parentChanged
			if !parentChanged {
				change, _, err := intake.ReadTaskIssueLifecycle(ctx, readEvent, hint)
				if err != nil {
					return withReconcileErrors(err)
				}
				parentChanged = change.ParentChanged
			}
			if parentChanged {
				if err := q.wakeQueuedRootsAfterParentChange(ctx, hint.Issue); err != nil {
					return withReconcileErrors(err)
				}
			}
		}
	}
	retryReturns, err := q.work.replayTaskReturns(ctx, q.client, snapshot.Issue)
	if err != nil {
		return err
	}
	if retryReturns != nil {
		defer func() { result = errors.Join(result, retryReturns) }()
	}
	outside, err := q.rememberOutsideTeams(ctx, snapshot)
	if err != nil {
		return withReconcileErrors(err)
	}
	if snapshot.Project != q.work.dispatchProject {
		if outside {
			snapshot = outsideSourceSnapshot(q.work.dispatchProject, snapshot)
		}
		if !outside || snapshot.PlanTask == nil && len(snapshot.Tasks) == 0 {
			q.work.taskEnds.read(snapshot, nil)
			return withReconcileErrors(q.work.clearPausedTaskStarts(ctx, hint.Issue))
		}
	}
	if snapshot.Project == q.work.dispatchProject {
		if err := q.work.resumeProjectTaskReleases(ctx, q.client, snapshot); err != nil {
			return withReconcileErrors(err)
		}
	}
	if snapshot.Project == q.work.dispatchProject && !hint.Reload && !resumed {
		for _, source := range q.outsideOfTeam(snapshot.Issue) {
			q.wakeOutsideIssue(source)
		}
	}
	if err := q.applyTriageLabel(ctx, hint, readEvent); err != nil {
		return withReconcileErrors(err)
	}
	if err := q.applyReviewFact(ctx, hint, readEvent); err != nil {
		return withReconcileErrors(err)
	}
	if err := q.work.recordEventPriorities(ctx, snapshot, hint, readEvent); err != nil {
		return withReconcileErrors(err)
	}
	if err := q.applyRootParent(ctx, snapshot, hint, readEvent); err != nil {
		return withReconcileErrors(err)
	}
	return withReconcileErrors(q.apply(ctx, snapshot))
}

func (q *taskIssueQueue) wakeQueuedRootsAfterParentChange(ctx context.Context, ancestor string) error {
	roots, err := store.ReadOnly(ctx, q.work.pool, "read queued roots under "+ancestor,
		func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
			return q.work.records.QueuedRootsUnder(ctx, tx, ancestor)
		})
	if err != nil {
		return err
	}
	for _, root := range roots {
		q.wakeLifecycleIssue(ctx, root.Key)
	}
	return nil
}

func (q *taskIssueQueue) applyTaskTreeEvidence(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	if !snapshot.Open || len(q.lifecycleHandlers) == 0 || q.work.records == nil || !claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
		return nil
	}
	recorded, err := store.ReadOnly(ctx, q.work.pool, "read the issue whose Dispatch event may move it out of its tree", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, hint.Issue)
	})
	if err != nil || recorded == nil || !hint.ParentChanged && !mayLeaveItsTree(*recorded) {
		return err
	}
	if claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		// The record of a root keeps its place in the log, so that what came before the link is still read.
		// Before a link behind a log that cannot be used nothing can be, and that place would hold every later stop.
		if !hint.ParentChanged {
			return nil
		}
		if unusable, err := q.work.rootLogUnusable(ctx, *recorded, hint.Revision-1); err != nil || !unusable {
			return err
		}
	}
	change, fact, err := intake.ReadTaskIssueChange(ctx, readEvent, hint)
	if err != nil || change.RemovedLabel || !fact.HandedOver || !change.ParentChanged && !fact.AncestorsKnown {
		return err
	}
	if snapshot.Revision > fact.Seq {
		superseded, err := intake.TaskParentSuperseded(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, snapshot.Revision)
		if err != nil || superseded {
			return err
		}
	}
	if fact, err = q.work.withCurrentAncestors(ctx, *recorded, fact); err != nil {
		return err
	}
	if change.ParentChanged && !fact.StatusChanged {
		if !snapshot.PositionalPlan() {
			fact.Blockers = nil
		}
		if err := q.work.catchUpPendingOwnWrite(ctx, fact); err != nil {
			return err
		}
		if _, err := intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(hint.Event), fact, q.lifecycleHandlers...); err != nil {
			return err
		}
		if recorded, err = q.work.recordOf(ctx, hint.Issue); err != nil || recorded == nil || !mayLeaveItsTree(*recorded) {
			return err
		}
	}
	if left, err := q.eventShowsLeft(ctx, *recorded, fact); err != nil || !left {
		return err
	}
	_, err = intake.ApplyFact(ctx, q.work.pool, "tree-leave", intake.DispatchEventID(hint.Event), intake.TreeLeave{Issue: fact}, q.lifecycleHandlers...)
	return err
}

func mayLeaveItsTree(issue record.Issue) bool {
	return !claim.IsTreeRoot(issue.Key, issue.Tree) && issue.Phase != "" && issue.Phase != phase.Done && issue.StoppedBy == ""
}

func (q *taskIssueQueue) eventShowsLeft(ctx context.Context, member record.Issue, fact intake.DispatchIssue) (bool, error) {
	if !fact.AncestorsKnown || fact.Parent == "" && !fact.ParentKnown {
		return false, nil
	}
	if q.work.engine == nil {
		return true, nil
	}
	return q.work.leftTree(ctx, member, fact.Parent, fact.Ancestors)
}

func (w *workflowRuntime) leftTree(ctx context.Context, member record.Issue, parent string, ancestors []string) (bool, error) {
	return store.ReadOnly(ctx, w.pool, "read whether a Dispatch event puts "+member.Key+" outside its tree", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return w.engine.LeftTree(ctx, tx, member, parent, ancestors)
	})
}

func (w *workflowRuntime) withCurrentAncestors(ctx context.Context, member record.Issue, issue intake.DispatchIssue) (intake.DispatchIssue, error) {
	if w.engine == nil || !issue.HandedOver || !issue.AncestorsKnown || issue.Parent == "" && !issue.ParentKnown || !mayLeaveItsTree(member) {
		return issue, nil
	}
	if left, err := w.leftTree(ctx, member, issue.Parent, issue.Ancestors); err != nil || !left {
		return issue, err
	}
	shown, err := w.dispatch.IssueRow(ctx, member.Key)
	if dispatch.Missing(err) {
		return w.chainUnread(member, issue, member.Key), nil
	}
	if err != nil {
		return issue, fmt.Errorf("read %s from Dispatch before its event %d moves it out of its tree: %w", member.Key, issue.Seq, err)
	}
	if !shown.HandedOver || shown.Status == "" || record.OutOfWorkflow(shown.Status) {
		w.log.Info("workflow: Dispatch's current row shows a member without the legion label or out of the workflow, so its event does not move it out of its tree",
			"issue", member.Key, "tree", member.Tree, "seq", issue.Seq, "current_seq", shown.LastSeq, "labelled", shown.HandedOver, "current_status", shown.Status)
		issue.Ancestors, issue.AncestorsKnown = nil, false
		return issue, nil
	}
	parent := intake.ParentKey(shown.Parent)
	var chain []string
	for ancestor := parent; ancestor != "" && ancestor != member.Key && !slices.Contains(chain, ancestor); {
		chain = append(chain, ancestor)
		row, err := w.dispatch.IssueRow(ctx, ancestor)
		if dispatch.Missing(err) {
			return w.chainUnread(member, issue, ancestor), nil
		}
		if err != nil {
			return issue, fmt.Errorf("read %s from Dispatch, an ancestor of %s, before its event %d moves it out of its tree: %w", ancestor, member.Key, issue.Seq, err)
		}
		ancestor = intake.ParentKey(row.Parent)
	}
	still := parent == issue.Parent
	if still {
		if still, err = w.leftTree(ctx, member, parent, chain); err != nil {
			return issue, err
		}
	}
	if !still {
		w.log.Info("workflow: a Dispatch event's ancestors put a member outside its tree and Dispatch's current chain does not, so the event does not move it",
			"issue", member.Key, "tree", member.Tree, "seq", issue.Seq, "parent", issue.Parent, "ancestors", issue.Ancestors, "current_parent", parent, "current_chain", chain)
		issue.Ancestors, issue.AncestorsKnown = nil, false
	}
	return issue, nil
}

func (w *workflowRuntime) chainUnread(member record.Issue, issue intake.DispatchIssue, missing string) intake.DispatchIssue {
	w.log.Info("workflow: Dispatch no longer serves an issue on a member's current chain, so its event does not move it out of its tree",
		"issue", member.Key, "tree", member.Tree, "seq", issue.Seq, "parent", issue.Parent, "missing", missing)
	issue.Ancestors, issue.AncestorsKnown = nil, false
	return issue
}

const (
	todoBeforeHoldLine    = "task custody: a todo no later than the event that holds the issue in its own log leaves the hold"
	todoNotMoveLine       = "task custody: an event that is not the issue's own authorized move back to todo leaves the hold"
	todoStoppedAgainLine  = "task custody: a stop of the root after its todo in its own log holds it again, so the todo leaves the hold"
	todoVerifiedCloseLine = "task custody: the daemon's todo for a person leaves the hold of a root at its verified close, which only a person's own todo admits again"
)

// provenHold is the event that holds an issue, by the sequence of that event in the issue's own log.
type provenHold struct {
	by  string
	seq int64
}

// existingHoldOf reads, where key's record names no event that holds it (StopSeq 0), that event
// from key's own Dispatch event log: a hold from before stop_seq existed, or a walk mark whose own
// notice applied as a duplicate before the notice recorded its sequence. It is key's newest own stop
// event (a move into a parked status from a status outside them, an explicit backlog, or the removal of the Legion label)
// where key holds itself, else key's newest issue.stopped notice of the stop of the issue that holds
// it, or one that names no source where that issue is of another project. A move between two parked
// statuses is no stop event (Dispatch's stopCauseOf), so it never stands in for the park before it.
// Where key holds itself and the log read shows no such event, the record applied its own stop at or
// before its own cursor (LastDispatchSeq, read here before the todo is applied), unless the stop is an
// own move to a parked status that is not Parked (the daemon's own write) and that the record has not
// read yet. The hold's sequence is then the later of that cursor and key's newest own move into a
// parked status by any actor. A zero sequence says none of these shows one: the hold stays, and its
// notice records the sequence when it is applied.
func (q *taskIssueQueue) existingHoldOf(ctx context.Context, key string) (provenHold, error) {
	current, err := store.ReadOnly(ctx, q.work.pool, "read the hold of "+key, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, key)
	})
	if err != nil || current == nil || current.StoppedBy == "" || current.StopSeq > 0 {
		return provenHold{}, err
	}
	log, err := q.work.dispatch.EventsAfter(ctx, key, 0)
	if err != nil {
		return provenHold{}, fmt.Errorf("read the event log of %s for the event of the stop of %s that holds it: %w", key, current.StoppedBy, err)
	}
	hold := provenHold{by: current.StoppedBy}
	ownPark := int64(0)
	prior := ""
	for i, raw := range log {
		var head dispatch.Event
		if err := json.Unmarshal(raw, &head); err != nil {
			return provenHold{}, &dispatch.EventLogError{Event: i + 1, Err: fmt.Errorf("read event %d of %d of %s: %w", i+1, len(log), key, err)}
		}
		holds := false
		switch {
		case hold.by != key:
			if holds, err = holdingStopNotice(q.work.dispatchProject, *current, raw); err != nil {
				return provenHold{}, err
			}
		case head.Type == "issue.updated":
			stored := func(context.Context, string, int64) (json.RawMessage, bool, error) { return raw, true, nil }
			change, moved, err := intake.ReadTaskIssueLifecycle(ctx, stored,
				intake.IssueHint{Issue: key, Kind: head.Type, Event: head.ID, Revision: head.Seq, Lifecycle: true})
			if err != nil {
				return provenHold{}, err
			}
			into := !intake.TaskIssueParked(prior)
			holds = change.Parked && (into || moved.ExplicitStop) || change.RemovedLabel
			if into && moved.StatusChanged && (dispatch.Parked(moved.Status) || moved.Status == "triage") {
				ownPark = max(ownPark, head.Seq)
			}
		}
		if holds && head.Seq > hold.seq {
			hold.seq = head.Seq
		}
		if head.Type == "issue.created" || head.Type == "issue.updated" || head.Type == "issue.closed" {
			var issue struct {
				Payload struct {
					Status string `json:"status"`
				} `json:"payload"`
			}
			if json.Unmarshal(raw, &issue) == nil && issue.Payload.Status != "" {
				prior = issue.Payload.Status
			}
		}
	}
	if hold.by == key && hold.seq == 0 {
		hold.seq = max(current.LastDispatchSeq, ownPark)
	}
	return hold, nil
}

// ownStopAfterTodo folds the own log of a root that its own stop holds from its todo at todo on
// (INFRA-3570 R36): a later move to Backlog or another parked status, or a later removal of the Legion
// label, holds the root again, so that todo does not resume it. It answers the sequence of the first
// such stop after todo through through, or zero where none follows it or key is not such a root.
// Another event changes nothing: an in_progress move, a retitle or a reparent after the todo leaves
// the resume.
func (q *taskIssueQueue) ownStopAfterTodo(ctx context.Context, key string, todo, through int64) (int64, error) {
	if todo <= 0 || through <= todo {
		return 0, nil
	}
	current, err := q.readTaskIssue(ctx, "read the root before reading the stops after its todo", key)
	if err != nil || current == nil || current.StoppedBy != key || !claim.IsTreeRoot(current.Key, current.Tree) {
		return 0, err
	}
	later, _, err := intake.ReadTaskMissedStops(ctx, q.work.dispatch.EventsPage, key, todo, through, intake.IssueHint{})
	if err != nil {
		return 0, fmt.Errorf("read the event log of %s after its todo at %d for a stop that holds it again: %w", key, todo, err)
	}
	for _, event := range later {
		if life := event.Lifecycle; life != nil && (life.Change.Parked || life.Change.RemovedLabel) {
			return life.Hint.Revision, nil
		}
	}
	return 0, nil
}

// parkProof reads the move into a parked status that fact's park stands on, where fact may carry a
// park the record has not seen: it sets fact.ParkSeq, and where that move is not fact's own, gives
// change and fact that move's actor, role and sequence. It returns the sequence the stop holds at
// and the id of the park's own event, which the stop's walk reads Dispatch's subtree at; the id is
// zero where it read no park, and the walk then reads it at the event being applied.
func (q *taskIssueQueue) parkProof(ctx context.Context, current record.Issue, change *intake.TaskIssueLifecycle, fact *intake.DispatchIssue) (int64, int64, error) {
	runs := intake.TaskIssueParked(current.DispatchStatus) && !intake.TaskIssueParked(current.Status)
	if fact.Seq <= current.LastDispatchSeq+1 && !runs {
		return fact.Seq, 0, nil
	}
	events, err := q.work.dispatch.EventsAfter(ctx, current.Key, current.LastDispatchSeq)
	if err != nil {
		if !intake.TaskLogUnanswered(err) && ctx.Err() == nil {
			return fact.Seq, 0, nil
		}
		return 0, 0, fmt.Errorf("read the event log of %s after %d for the move into the parked status of its event at %d: %w",
			current.Key, current.LastDispatchSeq, fact.Seq, err)
	}
	park, stored, err := intake.NewestParkUpTo(events, current.DispatchStatus, fact.Seq)
	if err == nil && park == nil && runs {
		if events, err = q.work.dispatch.EventsAfter(ctx, current.Key, 0); err != nil {
			return 0, 0, fmt.Errorf("read the event log of %s for the park its record's copy of Dispatch's status shows: %w", current.Key, err)
		}
		park, stored, err = intake.NewestParkUpTo(events, "", fact.Seq)
	}
	if err != nil || park == nil {
		return fact.Seq, 0, err
	}
	fact.ParkSeq = park.Seq
	if park.Seq <= current.LastDispatchSeq && intake.TaskIssueParked(current.Status) {
		return fact.Seq, 0, nil
	}
	var head struct {
		ID   int64  `json:"id"`
		Type string `json:"type"`
	}
	if err := json.Unmarshal(stored, &head); err != nil {
		return 0, 0, fmt.Errorf("read the event of the park of %s at %d: %w", current.Key, park.Seq, err)
	}
	if park.Seq == fact.Seq {
		return fact.Seq, head.ID, nil
	}
	read := func(context.Context, string, int64) (json.RawMessage, bool, error) { return stored, true, nil }
	parked, moved, err := intake.ReadTaskIssueLifecycle(ctx, read,
		intake.IssueHint{Issue: current.Key, Kind: head.Type, Event: head.ID, Revision: park.Seq, Lifecycle: true})
	if err != nil {
		return 0, 0, err
	}
	change.Actor, change.ParentParked = parked.Actor, parked.ParentParked
	fact.PersonActor, fact.ActorSession, fact.StatusRole, fact.Requester = moved.PersonActor, moved.ActorSession, moved.StatusRole, moved.Requester
	fact.ControllerStatusMove, fact.ManagingParentPark = moved.ControllerStatusMove, moved.ManagingParentPark
	fact.StatusMoveSeq = park.Seq
	q.work.log.Info("issue worker: a park the record did not take is taken at its own event", "issue", current.Key,
		"seq", park.Seq, "actor", parked.Actor, "carried_by", fact.Seq, "recorded", current.LastDispatchSeq)
	return park.Seq, head.ID, nil
}

func (q *taskIssueQueue) applyStopReached(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	_, err := q.takeStopReached(ctx, hint, readEvent, true)
	return err
}

func (q *taskIssueQueue) takeStopReached(ctx context.Context, hint intake.IssueHint, readEvent taskIssueEventRead, labeled bool) (bool, error) {
	fact, found, err := intake.ReadTaskStopReached(ctx, readEvent, hint)
	if err != nil {
		return false, err
	}
	if !found {
		return false, &intake.DispatchEventNotStoredError{Issue: hint.Issue, Event: hint.Event, Revision: hint.Revision}
	}
	return q.takeStopNotice(ctx, hint.Event, fact, labeled)
}

var errStopNoticeWaits = errors.New("the stop notice waits for a move of its done recipient that the record has not taken")

func (q *taskIssueQueue) applyStopNotice(ctx context.Context, event int64, fact intake.StopReached) error {
	_, err := q.takeStopNotice(ctx, event, fact, true)
	return err
}

// takeStopNotice applies a stop notice, or reports that it waits for an older move of its recipient. A
// done root keeps the notice for the todo that a listing hands over in front of it, unless the root
// has no legion label: no todo alone starts such a root, and a kept notice would hold every listing.
func (q *taskIssueQueue) takeStopNotice(ctx context.Context, event int64, fact intake.StopReached, labeled bool) (bool, error) {
	id := intake.DispatchEventID(event)
	taken, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
	if err != nil || taken[id] {
		return false, err
	}
	recipient, err := q.readTaskIssue(ctx, "read the recipient of a stop notice", fact.Issue)
	if err != nil {
		return false, err
	}
	var moved int64
	if recipient != nil {
		checked := !labeled
		if !claim.IsTreeRoot(recipient.Key, recipient.Tree) {
			if moved, checked, err = q.readStopNoticeHistory(ctx, *recipient, fact.By, fact.Seq); err != nil {
				return false, err
			}
		}
		if checked {
			ctx = workflow.WithStopNoticeHistory(ctx, fact, recipient.LastDispatchSeq)
		}
	}
	var first []intake.Handler
	if moved > 0 {
		first = []intake.Handler{q.stopNoticeWaits(*recipient, fact.By, moved)}
	}
	result, err := q.applyStopNoticeFact(ctx, event, fact, first...)
	if errors.Is(err, errStopNoticeWaits) {
		q.work.log.Info("issue worker: a stop notice after a move of a done issue that its record has not taken waits for that move",
			"issue", fact.Issue, "event_id", id, "seq", fact.Seq, "by", fact.By, "move", moved, "recorded", recipient.LastDispatchSeq)
		return true, nil
	}
	if err != nil || recipient == nil || result.Duplicate {
		return false, err
	}
	return false, q.wakeUnheldBeneath(ctx, fact.Issue, fact.By)
}

func (q *taskIssueQueue) readStopNoticeHistory(ctx context.Context, recipient record.Issue, by string, seq int64) (move int64, checked bool, err error) {
	if !recipient.Behind(seq - 1) {
		return 0, true, nil
	}
	if _, raises := stopNoticeRaisesHold(recipient, by); raises {
		return 0, false, nil
	}
	if done, err := store.ReadOnly(ctx, q.work.pool, "read the status Dispatch shows of the recipient of a stop notice", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return q.stopShownDone(ctx, tx, recipient)
	}); err != nil || !done {
		return 0, false, err
	}
	moved, err := intake.ReadNewestStatusChangeThrough(ctx, q.work.dispatch.EventsPage, recipient.Key, recipient.LastDispatchSeq, seq-1)
	if err != nil {
		return 0, false, fmt.Errorf("read the event log of %s from %d through %d for a move before its stop notice at %d: %w", recipient.Key, recipient.LastDispatchSeq, seq-1, seq, err)
	}
	if moved == nil || moved.Status == record.DoneStatus {
		return 0, true, nil
	}
	return moved.Seq, false, nil
}

func (q *taskIssueQueue) stopNoticeWaits(recipient record.Issue, by string, moved int64) intake.Handler {
	return taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, _ intake.Fact) error {
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		current, err := q.work.records.Issue(ctx, tx, recipient.Key)
		// The workflow itself keeps the notice of a done tree root (workflow's stopReached). The check
		// runs here, under the admission lock, since the child can have become such a root.
		if err != nil || current == nil || !current.Behind(moved) || claim.IsTreeRoot(current.Key, current.Tree) {
			return err
		}
		if _, raises := stopNoticeRaisesHold(*current, by); raises {
			return nil
		}
		if done, err := q.stopShownDone(ctx, tx, *current); err != nil || !done {
			return err
		}
		return errStopNoticeWaits
	})
}

func stopNoticeRaisesHold(held record.Issue, by string) (string, bool) {
	if held.StoppedBy == by {
		return by, true
	}
	if held.StoppedBy == "" || held.StopSeq == 0 {
		return "", false
	}
	return held.StoppedBy, true
}

func (q *taskIssueQueue) stopShownDone(ctx context.Context, tx pgx.Tx, recipient record.Issue) (bool, error) {
	rows, err := q.work.records.DispatchIssuesOf(ctx, tx, []string{recipient.Key})
	if err != nil {
		return false, err
	}
	var mirrored *record.DispatchIssueRow
	if i := slices.IndexFunc(rows, func(row record.DispatchIssueRow) bool { return row.Key == recipient.Key }); i >= 0 {
		mirrored = &rows[i]
	}
	return record.StopShownStatus(recipient, mirrored) == record.DoneStatus, nil
}

func (q *taskIssueQueue) applyStopNoticeFact(ctx context.Context, event int64, fact intake.StopReached, first ...intake.Handler) (intake.Result, error) {
	// The notice's own sequence orders the hold against the issue's todos (HoldStopSeq), also where
	// the walk of the same stop took its fence first and the workflow applied nothing. Where another
	// stop already holds the issue at a known event (StopSeq > 0), the notice raises that event to its
	// own sequence, so a todo older than the notice, delivered late, leaves the hold. A hold whose
	// event is not known (StopSeq 0) stays unknown: its own notice may still come after the todo.
	holdSeq := taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, settled intake.Fact) error {
		stop, ok := settled.(intake.StopReached)
		if !ok || stop.Seq <= 0 {
			return nil
		}
		held, err := q.work.records.Issue(ctx, tx, stop.Issue)
		if err != nil || held == nil {
			return err
		}
		by := stop.By
		if held.StoppedBy != stop.By {
			if held.StoppedBy == "" {
				return nil
			}
			// Another issue's stop reached an issue a stop already holds: a session's name comes off
			// that hold, so the session alone cannot clear it (ResumeOwnStop), as the custody walk's
			// mark takes it off (MarkStoppedBy).
			if _, err := q.work.records.MarkStoppedBy(ctx, tx, []string{stop.Issue}, stop.By, record.StopActorDispatch); err != nil {
				return err
			}
			if held.StopSeq == 0 {
				return nil
			}
			by = held.StoppedBy
		}
		_, err = q.work.records.HoldStopSeq(ctx, tx, stop.Issue, by, stop.Seq)
		return err
	})
	first = append(slices.Clone(first), q.lifecycleHandlers...)
	return intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(event), fact, append(first, holdSeq)...)
}

func (q *taskIssueQueue) recordedBeneath(ctx context.Context, key string) ([]string, error) {
	return store.ReadOnly(ctx, q.work.pool, "read the issues recorded beneath "+key, func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `with recursive below as (
				select key from issues where project = $1 and (parent = $2 or tree = $2 and key <> $2)
				union
				select under.key from issues under join below on under.parent = below.key and under.project = $1
			)
			select key from below order by key`, q.work.dispatchProject, key)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
}

func (q *taskIssueQueue) configureIntake(spec *intake.ConsumerSpec) {
	spec.OutsideIssue = q.tracksOutsideIssue
	spec.HandoffIssue = q.offer
	spec.ReplayIssue = q.offerIssue
	spec.DispatchGap = func() {
		q.requestRoster()
		q.work.wakeIssueRelist()
	}
}

func (q *taskIssueQueue) wakeOutsideIssue(issue string) {
	hint := intake.IssueHint{Issue: issue, Reload: true}
	ctx := q.work.life
	if ctx != nil && ctx.Err() == nil && !q.offer(ctx, hint, q.retryAfter(ctx, hint)) {
		q.deferRead(hint)
	}
}

func (q *taskIssueQueue) rememberOutsideTeams(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	teams := make(map[string]struct{})
	grants := outsideTaskGrantsIn(q.work.dispatchProject, snapshot)
	for _, grant := range grants {
		teams[grant.Team] = struct{}{}
	}
	if q.work.bootStore != nil && (len(teams) != 0 || q.tracksOutsideIssue(snapshot.Issue)) {
		if err := q.work.bootStore.RememberOutsideTaskGrants(ctx, grants); err != nil {
			return false, err
		}
		pending, err := store.OutstandingOutsideTasks(ctx, q.work.pool, q.work.dispatchProject, snapshot.Issue)
		if err != nil {
			return false, err
		}
		for _, take := range pending {
			teams[take.Team] = struct{}{}
		}
	}
	q.mu.Lock()
	var released []string
	for team := range q.outside[snapshot.Issue] {
		if _, held := teams[team]; !held {
			released = append(released, team)
		}
	}
	replaceTaskIssueLinks(q.outside, q.teamSources, snapshot.Issue, teams)
	q.mu.Unlock()
	for _, team := range released {
		q.wakeOutsideIssue(team)
	}
	return len(teams) != 0, nil
}

func outsideTaskGrantOf(source string, attempt dispatch.WorkflowAttempt) store.OutsideTaskGrant {
	return store.OutsideTaskGrant{Issue: source, Task: attempt.TaskKey, Attempt: attempt.ID,
		Team: attempt.TeamIssue, TeamRun: attempt.TeamRun}
}

func outsideTaskGrantsIn(project string, snapshot dispatch.WorkflowSnapshot) []store.OutsideTaskGrant {
	var grants []store.OutsideTaskGrant
	for _, slot := range taskSlots(snapshot) {
		if attempt, found := taskAttemptOf(snapshot, slot.Attempt); found &&
			outsideAttemptMatches(project, snapshot.Issue, slot, attempt) {
			grants = append(grants, outsideTaskGrantOf(snapshot.Issue, attempt))
		}
	}
	return grants
}

func outsideSourceSnapshot(project string, source dispatch.WorkflowSnapshot) dispatch.WorkflowSnapshot {
	filtered := source
	filtered.PlanTask, filtered.Tasks, filtered.Attempts = nil, nil, nil
	needed := make(map[string]bool)
	neededReports := make(map[string]bool)
	var keepAttempt func(string)
	keepAttempt = func(id string) {
		if id == "" || needed[id] {
			return
		}
		needed[id] = true
		if attempt, found := taskAttemptOf(source, id); found {
			for _, receipt := range attempt.Findings {
				neededReports[receipt] = true
			}
			keepAttempt(attempt.Previous)
			for _, input := range attempt.Inputs {
				keepAttempt(input.Attempt)
			}
		}
	}
	for _, slot := range taskSlots(source) {
		attempt, found := taskAttemptOf(source, slot.Attempt)
		if !found || !outsideAttemptMatches(project, source.Issue, slot, attempt) {
			continue
		}
		keepAttempt(attempt.ID)
		if slot.Key == "@plan" {
			filtered.PlanTask = &slot
		} else {
			filtered.Tasks = append(filtered.Tasks, slot)
		}
	}
	filtered.FailureRounds = nil
	for _, round := range source.FailureRounds {
		if !slices.ContainsFunc(round.Failed, func(id string) bool { return needed[id] }) {
			continue
		}
		filtered.FailureRounds = append(filtered.FailureRounds, round)
		for _, id := range round.Members {
			keepAttempt(id)
		}
		for _, id := range round.Inputs {
			keepAttempt(id)
		}
	}
	for _, attempt := range source.Attempts {
		if attempt.Report != nil && neededReports[attempt.Report.ID] {
			keepAttempt(attempt.ID)
		}
	}
	filtered.CIFailures = slices.DeleteFunc(slices.Clone(source.CIFailures), func(failure dispatch.WorkflowCIFailure) bool {
		return !needed[failure.Source] && !needed[failure.Fix]
	})
	for _, attempt := range source.Attempts {
		if needed[attempt.ID] {
			filtered.Attempts = append(filtered.Attempts, attempt)
		}
	}
	return filtered
}

func taskSlots(snapshot dispatch.WorkflowSnapshot) []dispatch.WorkflowTaskSlot {
	slots := taskWorkSlots(snapshot)
	if snapshot.PlanTask == nil {
		return slots
	}
	return append(slices.Clone(slots), *snapshot.PlanTask)
}

func taskWorkSlots(snapshot dispatch.WorkflowSnapshot) []dispatch.WorkflowTaskSlot {
	slots := snapshot.Tasks
	cloned := false
	for i, slot := range snapshot.Tasks {
		if (!slot.Ready && !slot.LaunchReady) || !legacyProductionTask(slot.Key) {
			continue
		}
		attempt, _ := taskAttemptOf(snapshot, slot.Attempt)
		if len(attempt.Launches) != 0 {
			continue
		}
		if !cloned {
			slots, cloned = slices.Clone(slots), true
		}
		slots[i].Ready, slots[i].LaunchReady = false, false
	}
	return slots
}

func outsideAttemptMatches(project, source string, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) bool {
	return attempt.TeamProject == project && attempt.TeamIssue != source && claim.IsIssueKey(attempt.TeamIssue) &&
		claim.KeyOfProject(project, attempt.TeamIssue) && attempt.TeamRun != "" && attempt.TeamRun == slot.TeamRun &&
		slot.Key != "" && attempt.TaskKey == slot.Key &&
		(attempt.Current || slot.Cancelled || slot.ClosedAt != nil && slot.ReleaseID != "")
}

func holdsOwnPlan(team dispatch.WorkflowSnapshot, project, run string) bool {
	return team.Open && ownPlanStands(team, project, run)
}

func ownPlanStands(team dispatch.WorkflowSnapshot, project, run string) bool {
	plan := team.PlanTask
	if team.Project != project || plan == nil || plan.Key != "@plan" ||
		plan.Attempt == "" || plan.TeamRun != run || plan.ClosedAt != nil || plan.Cancelled {
		return false
	}
	for _, attempt := range team.Attempts {
		if attempt.ID == plan.Attempt && attempt.Current && attempt.TaskKey == plan.Key &&
			attempt.TeamProject == project && attempt.TeamRun == run &&
			(attempt.TeamIssue == "" || attempt.TeamIssue == team.Issue) {
			return true
		}
	}
	return false
}

type taskIssueLinks map[string]map[string]struct{}

func addTaskIssueLink(links taskIssueLinks, issue, related string) {
	if links[issue] == nil {
		links[issue] = make(map[string]struct{})
	}
	links[issue][related] = struct{}{}
}

func replaceTaskIssueLinks(forward, reverse taskIssueLinks, issue string, related map[string]struct{}) {
	old := forward[issue]
	for previous := range old {
		if _, kept := related[previous]; kept {
			continue
		}
		delete(reverse[previous], issue)
		if len(reverse[previous]) == 0 {
			delete(reverse, previous)
		}
	}
	for current := range related {
		if _, kept := old[current]; !kept {
			addTaskIssueLink(reverse, current, issue)
		}
	}
	if len(related) == 0 {
		delete(forward, issue)
	} else {
		forward[issue] = related
	}
}

func (q *taskIssueQueue) tracksOutsideIssue(issue string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.outside[issue]) != 0
}

func (q *taskIssueQueue) trackOutsideIssue(issue, team string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	addTaskIssueLink(q.outside, issue, team)
	addTaskIssueLink(q.teamSources, team, issue)
}

func (q *taskIssueQueue) outsideOfTeam(team string) []string {
	q.mu.Lock()
	defer q.mu.Unlock()
	sources := make([]string, 0, len(q.teamSources[team]))
	for source := range q.teamSources[team] {
		sources = append(sources, source)
	}
	return sources
}

func (q *taskIssueQueue) recoverVerifiedTaskChildClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot, readEvent taskIssueEventRead) error {
	if snapshot.People == nil || snapshot.People.Status.Changed == nil || snapshot.Parent.TaskKey == "" {
		return nil
	}
	local, err := store.ReadOnly(ctx, q.work.pool, "read the child before recovering its verified close", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || local == nil {
		return err
	}
	if local.Project != snapshot.Project || local.Parent == nil || *local.Parent != snapshot.Parent.Issue ||
		local.Outdates(record.EventSeq, snapshot.People.Status.Changed.Sequence) {
		return nil
	}
	read := intake.ReadVerifiedTaskChildClosure
	if local.VerifiedClosedRoot() {
		read = intake.ReadTaskChildClosure
	}
	closed, err := read(ctx, readEvent, snapshot)
	if err != nil || closed.Event == 0 {
		return err
	}
	return q.applyTaskCloseFact(ctx, snapshot, closed.Event, closed.Fact)
}

func (q *taskIssueQueue) applyTaskCloseObservation(ctx context.Context, hint intake.IssueHint, snapshot dispatch.WorkflowSnapshot, readEvent taskIssueEventRead) error {
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil || fact == nil {
		return err
	}
	switch f := fact.(type) {
	case intake.DispatchIssue:
		return q.applyTaskCloseFact(ctx, snapshot, hint.Event, f)
	case intake.DispatchResultChanged:
		if f.Retracted {
			return q.applyTaskCloseFact(ctx, snapshot, hint.Event, f)
		}
		if f.Verdict != "fail" {
			return nil
		}
		if err := q.catchUpTaskClosedPeriod(ctx, snapshot, hint.Revision-1, false); err != nil {
			return err
		}
		retracted, err := intake.ReadTaskResultRetraction(ctx, q.work.dispatch.EventsPage, f, snapshot.Revision)
		if err != nil {
			return err
		}
		if retracted.Event != 0 {
			return q.applyTaskCloseFactFrom(ctx, "dispatch-closed-check-recovery", retracted.Event, retracted.Fact)
		}
		return q.applyTaskCloseFact(ctx, snapshot, hint.Event, f)
	}
	return nil
}

func (q *taskIssueQueue) closesOnItsOwn(ctx context.Context, key, parent string, closing bool) (bool, error) {
	if q.work.records == nil {
		return false, nil
	}
	return store.ReadOnly(ctx, q.work.pool, "read whether "+key+" closes as a tree root or outside the tree of its Dispatch parent task", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		recorded, err := q.work.records.Issue(ctx, tx, key)
		if err != nil || recorded == nil {
			return false, err
		}
		if root := claim.IsTreeRoot(recorded.Key, recorded.Tree); root || !closing {
			return root, nil
		}
		bound, err := q.work.records.Issue(ctx, tx, parent)
		return bound != nil && bound.Tree != recorded.Tree, err
	})
}

func (q *taskIssueQueue) judgeHeldCloseAgain(ctx context.Context, snapshot dispatch.WorkflowSnapshot, readEvent taskIssueEventRead) error {
	if q.work.records == nil || len(q.lifecycleHandlers) == 0 || snapshot.People == nil || snapshot.People.Status.Value != record.DoneStatus ||
		snapshot.People.Status.Changed == nil {
		return nil
	}
	delivered := taskDeliveredCommits(snapshot)
	closed := snapshot.People.Status.Changed
	if len(delivered) == 0 || closed.EventID <= 0 || closed.Sequence <= 0 {
		return nil
	}
	recorded, err := q.work.recordOf(ctx, snapshot.Issue)
	if err != nil || recorded == nil || !workflow.HeldAgentClose(*recorded, closed.Sequence) {
		return err
	}
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, intake.IssueHint{Issue: snapshot.Issue, Kind: "issue.closed", Event: closed.EventID, Revision: closed.Sequence})
	if err != nil {
		return err
	}
	issue, ok := fact.(intake.DispatchIssue)
	if !ok || issue.Key != snapshot.Issue || issue.Seq != closed.Sequence {
		return nil
	}
	issue.DeliveredCommits = delivered
	if issue.TaskCloseWorkers, err = q.work.heldTaskCloseWorkers(ctx, snapshot, issue.VerifiedCloseAt != nil); err != nil {
		return err
	}
	q.work.log.Info("issue worker: Dispatch shows a delivery for an agent's done the record kept in verifying, so the done is judged again",
		"issue", issue.Key, "seq", issue.Seq, "revision", snapshot.Revision, "delivered", delivered)
	id := fmt.Sprintf("held-close:%s:%d:%d", issue.Key, issue.Seq, snapshot.Revision)
	_, err = intake.ApplyFact(intake.WithHeldCloseJudged(ctx, issue.Key, issue.Seq), q.work.pool, "dispatch", id, issue, q.lifecycleHandlers...)
	return err
}

func (q *taskIssueQueue) applyTaskChildResult(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	fact, err := intake.ReadTaskIssueFact(ctx, readEvent, hint)
	if err != nil {
		return err
	}
	result, ok := fact.(intake.DispatchResultChanged)
	if !ok || !result.RecordsOwnCheck() {
		return nil
	}
	if result.Retracted {
		return q.applyTaskCloseFact(ctx, snapshot, hint.Event, result)
	}
	if result.Verdict != "fail" {
		return nil
	}
	local, err := store.ReadOnly(ctx, q.work.pool, "read local child before verifying its close", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || local == nil {
		return err
	}
	close, err := intake.ReadTaskChildClose(ctx, readEvent, snapshot, *local, result)
	if err != nil || close == nil {
		return err
	}
	retracted, err := close.ReadRetraction(ctx, q.work.dispatch.EventsPage)
	if err != nil {
		return err
	}
	if retracted.Event != 0 {
		return q.applyTaskCloseFactFrom(ctx, "dispatch-closed-check-recovery", retracted.Event, retracted.Fact)
	}
	source := snapshot.People.Status.Changed
	proof := record.ClosedChildNoticeProof{
		Parent: snapshot.Parent.Issue, ParentTask: snapshot.Parent.TaskKey, Tree: local.Tree, Generation: local.Generation,
		CloseEvent: source.EventID, CloseSeq: source.Sequence, ResultEvent: hint.Event, ResultSeq: result.Seq, ResultID: result.ResultID,
	}
	write := taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
		return q.work.engine.KeepClosedChildCheckFailure(ctx, tx, result, close, func(defect record.Defect) error {
			if q.offerClosedChildCheckNotice == nil {
				return nil
			}
			notice := record.Notice{Kind: record.ClosedCheckFailedNotice, Role: claim.RoleArchitect, Reason: defect.Text}
			return q.offerClosedChildCheckNotice(ctx, tx, defect.Issue, record.ClosedChildCheckNotice{Notice: notice, Proof: proof})
		})
	})
	_, err = intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(hint.Event), result, write)
	return err
}

func (q *taskIssueQueue) catchUpTaskClosedPeriod(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64, byPerson bool) error {
	issue, err := store.ReadOnly(ctx, q.work.pool, "read issue before its closed period", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) {
		return err
	}
	closed := issue.Status == record.DoneStatus && issue.ClosedOnChecksAt != nil
	after := issue.LastDispatchSeq
	if issue.Status == record.DoneStatus && !closed {
		after = max(0, after-1)
	}
	facts, err := intake.ReadTaskClosedPeriod(ctx, q.work.dispatch.EventsPage, snapshot.Issue, after, through, closed)
	if err != nil && (!byPerson || !linkedRootPastLog(issue, err)) {
		return err
	}
	for _, observed := range facts {
		if err := q.applyTaskCloseFact(ctx, snapshot, observed.Event, observed.Fact); err != nil {
			return err
		}
	}
	return nil
}

func (q *taskIssueQueue) applyTaskCloseFact(ctx context.Context, snapshot dispatch.WorkflowSnapshot, id int64, fact intake.Fact) error {
	if closed, ok := fact.(intake.DispatchIssue); ok && snapshot.Issue == closed.Key {
		workers, err := q.work.heldTaskCloseWorkers(ctx, missedEventSnapshot(snapshot, closed), closed.VerifiedCloseAt != nil)
		if err != nil {
			return err
		}
		closed.TaskCloseWorkers = workers
		closed.DeliveredCommits = taskDeliveredCommits(snapshot)
		fact = closed
	}
	return q.applyTaskCloseFactFrom(ctx, "dispatch", id, fact)
}

func taskDeliveredCommits(snapshot dispatch.WorkflowSnapshot) []string {
	var commits []string
	for _, attempt := range snapshot.Attempts {
		if attempt.Delivered && attempt.Report != nil && attempt.Report.Commit != "" {
			commits = append(commits, attempt.Report.Commit)
		}
	}
	for _, pull := range snapshot.PullRequests {
		if pull.State == "merged" && pull.Protected && pull.Head != "" {
			commits = append(commits, pull.Head)
		}
	}
	slices.Sort(commits)
	return slices.Compact(commits)
}

func (w *workflowRuntime) heldTaskCloseWorkers(ctx context.Context, snapshot dispatch.WorkflowSnapshot, verified bool) ([]intake.TaskCloseWorker, error) {
	workers, err := w.heldTaskCloseRetros(ctx, snapshot)
	if err != nil {
		return nil, err
	}
	if verified {
		workers = append(workers, runningLegacyProduction(snapshot)...)
	}
	if len(workers) == 0 {
		return nil, nil
	}
	begun, err := w.bootStore.TreeCleanupBegun(ctx, w.projectID, snapshot.Issue)
	if begun || err != nil {
		return nil, err
	}
	return workers, nil
}

func (w *workflowRuntime) heldTaskCloseRetros(ctx context.Context, snapshot dispatch.WorkflowSnapshot) ([]intake.TaskCloseWorker, error) {
	var retros []intake.TaskCloseWorker
	for _, slot := range snapshot.Tasks {
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || uuid.Validate(attempt.ID) != nil || !ownRetro(snapshot, slot, attempt) || !attempt.Current || slot.ReleaseRequired {
			continue
		}
		team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
		if err != nil {
			return nil, err
		}
		if !launchReady(slot, attempt, team) {
			continue
		}
		retro := intake.TaskCloseWorker{
			TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID},
			TeamRun:    team,
		}
		if len(attempt.Launches) != 0 {
			launch := attempt.Launches[len(attempt.Launches)-1]
			switch {
			case launch.Number == 0:
				continue
			case launch.Retired || launch.EndedAt != nil:
				retro.Launch = launch.Number + 1
			default:
				retro.Launch, retro.Session = launch.Number, launch.Session
			}
		}
		if retro.Session == "" {
			if !retroStandsAfterClose(snapshot, slot, attempt, w.dispatchProject) {
				continue
			}
			taken, err := w.readTakenPodPlaces(ctx, snapshot)
			if err != nil {
				return nil, err
			}
			worker, err := claim.AgentToken(w.projectID, snapshot.Issue, taken.slotOf(taskAgentKey(snapshot, attempt)))
			if err != nil {
				return nil, err
			}
			retro.Claim = worker
		}
		retros = append(retros, retro)
	}
	return retros, nil
}

func runningLegacyProduction(snapshot dispatch.WorkflowSnapshot) []intake.TaskCloseWorker {
	var workers []intake.TaskCloseWorker
	for _, slot := range snapshot.Tasks {
		if !legacyProductionTask(slot.Key) || slot.Serves == nil || *slot.Serves == "" ||
			slot.Cancelled || slot.ClosedAt != nil || slot.ReleaseRequired ||
			uuid.Validate(slot.Attempt) != nil || uuid.Validate(slot.TeamRun) != nil {
			continue
		}
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || !attempt.Current || attempt.Report != nil || attempt.TaskKey != slot.Key ||
			attempt.TeamRun != slot.TeamRun || attempt.TeamProject != snapshot.Project ||
			attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue || len(attempt.Launches) == 0 {
			continue
		}
		launch := attempt.Launches[len(attempt.Launches)-1]
		if launch.Number == 0 || launch.Session == "" || launch.Retired || launch.EndedAt != nil {
			continue
		}
		workers = append(workers, intake.TaskCloseWorker{
			TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: launch.Number},
			TeamRun:    attempt.TeamRun,
			Session:    launch.Session,
		})
	}
	return workers
}

func legacyProductionTask(key string) bool {
	return strings.HasPrefix(key, "generated/production/")
}

func (q *taskIssueQueue) applyTaskCloseFactFrom(ctx context.Context, source string, id int64, fact intake.Fact) error {
	handlers := q.lifecycleHandlers
	if failed, ok := fact.(intake.DispatchResultChanged); ok {
		handlers = []intake.Handler{taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) error {
			return q.work.engine.KeepClosedCheckFailure(ctx, tx, failed)
		})}
	}
	if issue, ok := fact.(intake.DispatchIssue); ok {
		if err := q.work.catchUpPendingOwnWrite(ctx, issue); err != nil {
			return err
		}
	}
	_, err := intake.ApplyFact(ctx, q.work.pool, source, intake.DispatchEventID(id), fact, handlers...)
	return err
}

var errTaskRootAdmissionMoved = errors.New("the current issue is no longer a labeled root in the workflow")

var errTaskRootHistoryMoved = errors.New("the root's record moved after its history was read; the event is read again")

var errTaskStopOutdated = errors.New("the stop is older than the issue's current run")

func (q *taskIssueQueue) recoverTaskRootReopen(ctx context.Context, snapshot dispatch.WorkflowSnapshot, byPerson bool) (*intake.TaskRootHistoryRead, bool, error) {
	through := snapshot.Revision
	issue, err := store.ReadOnly(ctx, q.work.pool, "read the root before recovering its reopen", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || issue == nil {
		return nil, false, err
	}
	snapshot = workflowReadmissionForIssue(snapshot, issue)
	if intake.TaskReadmissionFact(snapshot) != nil {
		history, resumed, err := q.recoverSnapshotRootReopen(ctx, snapshot, *issue)
		if !errors.Is(err, errRootSnapshotNeedsHistory) {
			return history, resumed, err
		}
		snapshot = withoutWorkflowReadmission(snapshot)
	}
	closeRevision, closedAt := issue.LastDispatchSeq, issue.ClosedOnChecksAt
	var closed intake.TaskCloseObservation
	if !issue.VerifiedClosedRoot() {
		if !issue.TaskRootNeedsHistory(through) {
			return nil, false, nil
		}
		closed, err = intake.ReadUnobservedTaskClose(ctx, q.work.dispatch.EventsPage, issue.Key, issue.LastDispatchSeq, through)
		if err != nil && (!byPerson || !linkedRootPastLog(issue, err)) {
			return nil, false, err
		}
		if closed.Event == 0 {
			if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
				return nil, false, err
			}
			return &intake.TaskRootHistoryRead{After: issue.LastDispatchSeq, Through: through}, false, nil
		}
		fact := closed.Fact.(intake.DispatchIssue)
		closeRevision, closedAt = fact.Seq, fact.VerifiedCloseAt
	}
	recovered, unauthorized := intake.ReadTaskReopenRecovery(ctx, q.work.dispatch.EventsPage, issue.Key, closeRevision, through, *closedAt)
	if unauthorized != nil && !errors.Is(unauthorized, intake.ErrTaskReopenNotAdmitted) {
		return nil, false, unauthorized
	}
	if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
		return nil, false, err
	}
	if err := q.applyRecoveredTaskClosedPeriod(ctx, snapshot, closed, recovered); err != nil {
		return nil, false, err
	}
	if recovered.Ended.Event != 0 {
		q.work.wakeIssueReconcile(snapshot.Issue)
		return nil, false, nil
	}
	if unauthorized != nil {
		q.work.log.Warn("workflow: a root stays closed on its checks: only a person's todo, or the controller's straight from done, reopens it",
			"issue", issue.Key, "closed", closeRevision, "shown", through)
		return nil, false, unauthorized
	}
	resumed, err := q.applyTaskLifecycle(ctx, snapshot, recovered.Hint, recovered.Change, recovered.Issue, true)
	return nil, resumed, err
}

// takeCloseThatHoldsStart takes the close for which the start of a readmitted root's architect was
// refused. Dispatch shows the root open again by a move that runs no closed root, so no other read
// takes that close, and the root would keep its slot and never start.
func (q *taskIssueQueue) takeCloseThatHoldsStart(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) error {
	if snapshot.Parent == nil {
		if _, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, snapshot.Revision); err != nil {
			return err
		}
	}
	return q.applyTaskCloseObservation(ctx, hint, snapshot, readEvent)
}

func (q *taskIssueQueue) checkTaskRootAdmission(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || !snapshot.Labeled || record.OutOfWorkflow(snapshot.Status) {
		return errTaskRootAdmissionMoved
	}
	current, err := q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision)
	if err != nil {
		return err
	}
	if !current.HandedOver {
		return errTaskRootAdmissionMoved
	}
	return nil
}

func (q *taskIssueQueue) applyRecoveredTaskClosedPeriod(ctx context.Context, snapshot dispatch.WorkflowSnapshot, closed intake.TaskCloseObservation, recovered intake.TaskReopenRecovery) error {
	if recovered.Earlier != nil {
		if err := q.applyRecoveredTaskClosedPeriod(ctx, snapshot, closed, *recovered.Earlier); err != nil {
			return err
		}
		closed = recovered.Close
	}
	if closed.Event != 0 {
		if err := q.applyTaskCloseFact(ctx, snapshot, closed.Event, closed.Fact); err != nil {
			return err
		}
	}
	proof := intake.WithTaskClosedPeriod(ctx, recovered)
	for _, failed := range recovered.Failures {
		if err := q.applyTaskCloseFactFrom(proof, "dispatch-closed-check-recovery", failed.Event, failed.Fact); err != nil {
			return err
		}
	}
	for _, retraction := range recovered.Retractions {
		if err := q.applyTaskCloseFactFrom(proof, "dispatch-closed-check-recovery", retraction.Event, retraction.Fact); err != nil {
			return err
		}
	}
	if recovered.Ended.Event != 0 {
		return q.applyTaskCloseFact(ctx, snapshot, recovered.Ended.Event, recovered.Ended.Fact)
	}
	return nil
}

func (q *taskIssueQueue) takeCloseBeforeStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64) error {
	root, err := q.readTaskIssue(ctx, "read whether a stopped root was closed before the stop", snapshot.Issue)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) || root.Status == record.DoneStatus || !root.Behind(through) {
		return err
	}
	log, err := q.work.dispatch.EventsAfter(ctx, root.Key, root.LastDispatchSeq)
	if intake.TaskLogUnanswered(err) || ctx.Err() != nil {
		return err
	}
	var closed intake.TaskCloseObservation
	if err == nil {
		closed, err = intake.StandingTaskClose(log, through)
	}
	if err != nil {
		q.work.log.Warn("workflow: a root's stop is taken without a close before it, since the event log does not return that close",
			"issue", root.Key, "recorded", root.LastDispatchSeq, "through", through, "error", err)
		return nil
	}
	if closed.Event == 0 {
		return nil
	}
	return q.applyTaskCloseFact(ctx, snapshot, closed.Event, closed.Fact)
}

func (q *taskIssueQueue) catchUpRootOwnWrite(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue) error {
	pending, err := q.work.pendingOwnWrite(ctx, fact)
	if err != nil || pending == nil {
		return err
	}
	if snapshot.Parent == nil {
		if _, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, fact.Seq); err != nil {
			return err
		}
	}
	return q.work.catchUpPendingOwnWrite(ctx, fact)
}

func (q *taskIssueQueue) recoverVerifiedCloseBeforeTaskStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64) (*intake.TaskRootHistoryRead, error) {
	issue, err := store.ReadOnly(ctx, q.work.pool, "read a root before its stop", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || issue == nil || issue.VerifiedClosedRoot() || !issue.TaskRootNeedsHistory(through) {
		return nil, err
	}
	var unread error
	events := func(ctx context.Context, key string, after int64) (dispatch.EventPage, error) {
		page, err := q.work.dispatch.EventsPage(ctx, key, after)
		unread = err
		return page, err
	}
	closed, unsettled := intake.ReadUnobservedTaskClose(ctx, events, issue.Key, issue.LastDispatchSeq, through)
	var recovered intake.TaskReopenRecovery
	if unsettled == nil && closed.Event != 0 {
		fact := closed.Fact.(intake.DispatchIssue)
		recovered, unsettled = intake.ReadTaskReopenProgress(ctx, events, issue.Key, fact.Seq, through, *fact.VerifiedCloseAt)
	}
	if unread != nil {
		if intake.TaskLogUnanswered(unread) || ctx.Err() != nil {
			return nil, unread
		}
		if !snapshot.Open {
			return nil, fmt.Errorf("%w: %w", intake.ErrTaskLogUnusable, unread)
		}
	}
	if _, err := q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision); err != nil {
		return nil, err
	}
	if unsettled != nil {
		q.work.log.Warn("workflow: a root's stop is taken and the history before it is not, since that history does not settle",
			"issue", issue.Key, "recorded", issue.LastDispatchSeq, "stop", through, "error", unsettled)
	}
	if unsettled != nil || closed.Event == 0 {
		return &intake.TaskRootHistoryRead{After: issue.LastDispatchSeq, Through: through}, nil
	}
	return nil, q.applyRecoveredTaskClosedPeriod(ctx, snapshot, closed, recovered)
}

func taskLifecycleStops(snapshot dispatch.WorkflowSnapshot, change intake.TaskIssueLifecycle) bool {
	return change.Stops(snapshot.Status, snapshot.Labeled)
}

func (q *taskIssueQueue) takesStops(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	if snapshot.Open || snapshot.Labeled || q.work.records == nil {
		return snapshot.Open, nil
	}
	current, err := q.readTaskIssue(ctx, "read whether the closed issue without its label is a root that the removal stops", snapshot.Issue)
	if err != nil || current == nil || !claim.IsTreeRoot(current.Key, current.Tree) {
		return false, err
	}
	return snapshot.Parent != nil || !current.VerifiedClosedRoot(), nil
}

func (q *taskIssueQueue) readsMissedStops(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	takes, err := q.takesStops(ctx, snapshot)
	if err != nil || takes || snapshot.Parent == nil || q.work.records == nil {
		return takes, err
	}
	current, err := q.readTaskIssue(ctx, "read whether the closed issue is a child that a task binds", snapshot.Issue)
	return current != nil && !claim.IsTreeRoot(current.Key, current.Tree), err
}

func missedEventSnapshot(snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue) dispatch.WorkflowSnapshot {
	snapshot.Status, snapshot.Labeled, snapshot.Open = fact.Status, fact.HandedOver, snapshot.Open && fact.Status != record.DoneStatus
	return snapshot
}

func (q *taskIssueQueue) readTaskChildTodoSource(ctx context.Context, snapshot dispatch.WorkflowSnapshot, readEvent taskIssueEventRead) (*record.Issue, *intake.TaskStopEvent, error) {
	local, err := q.readTaskIssue(ctx, "read the child before checking its Todo source", snapshot.Issue)
	if err != nil || local == nil {
		return local, nil, err
	}
	todo, err := intake.ReadTaskChildTodoSource(ctx, readEvent, snapshot, *local)
	return local, todo, err
}

func (q *taskIssueQueue) recoverTaskChildTodo(ctx context.Context, snapshot dispatch.WorkflowSnapshot, readEvent taskIssueEventRead) (bool, error) {
	local, todo, err := q.readTaskChildTodoSource(ctx, snapshot, readEvent)
	if err != nil || local == nil {
		return false, err
	}
	snapshot = workflowReadmissionForIssue(snapshot, local)
	if intake.TaskReadmissionFact(snapshot) == nil && local.ClosedOnChecksAt == nil &&
		(todo == nil || !todo.Change.Resumed || todo.Change.ParentChanged ||
			todo.Issue.Parent != snapshot.Parent.Issue || local.StoppedBy != "" && !todo.Change.Reopened) {
		return false, nil
	}
	matched, _, err := q.readAndApplyTaskChildFold(ctx, snapshot, *local, true)
	return matched, err
}

func (q *taskIssueQueue) foldTaskChildTodo(ctx context.Context, snapshot dispatch.WorkflowSnapshot, checkHistory bool) (bool, bool, error) {
	if snapshot.Parent == nil {
		return false, false, nil
	}
	local, err := q.readTaskIssue(ctx, "read the bound child before folding its reopen", snapshot.Issue)
	if err != nil || local == nil || !checkHistory && local.ClosedOnChecksAt == nil {
		return false, false, err
	}
	return q.readAndApplyTaskChildFold(ctx, workflowReadmissionForIssue(snapshot, local), *local, false)
}

func (q *taskIssueQueue) readAndApplyTaskChildFold(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local record.Issue, listing bool) (matched, resumed bool, err error) {
	var fold *intake.TaskChildFold
	withReceipts := intake.TaskReadmissionFact(snapshot) != nil
	if withReceipts {
		fold, err = intake.ReadTaskChildSnapshotFold(ctx, q.work.dispatch.IssueEvent, snapshot, local)
	}
	fromHistory := !withReceipts || errors.Is(err, intake.ErrTaskChildSnapshotNeedsHistory)
	if fromHistory {
		fold, err = intake.ReadTaskChildFold(ctx, q.work.dispatch.EventsPage, snapshot, local)
	}
	if err != nil || fold == nil {
		return false, false, err
	}
	if !fold.Terminal && workflow.ClosedHere(local) {
		if notice := labelStopAfterTodo(fold.Stops); notice != nil {
			err := q.applyTodoBeforeLabelStop(ctx, fold.Reopen.Hint.Event, fold.Reopen.Issue, *notice, snapshot)
			return err == nil, false, err
		}
	}
	if listing && fromHistory {
		defer func() { matched = resumed }()
	}
	if foldedChildTodoSuperseded(fold) {
		return true, false, nil
	}
	if listing && !fold.Terminal && slices.ContainsFunc(fold.Stops, func(stop intake.TaskMissedEvent) bool {
		return stop.Notice != nil && stop.Notice.Fact.By == local.StoppedBy
	}) {
		// The holder's later notice belongs to the issue worker, which can
		// settle it against the original hold in event order.
		return true, false, nil
	}
	resumed, err = q.applyTaskChildFold(ctx, snapshot, local, fold)
	if err != nil {
		return false, false, err
	}
	if fold.Terminal {
		return true, false, nil
	}
	id := intake.DispatchEventID(fold.Reopen.Hint.Event)
	settled, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
	return settled[id], settled[id] && resumed, err
}

func foldedChildTodoSuperseded(fold *intake.TaskChildFold) bool {
	if fold.OwnershipChanged {
		return true
	}
	if fold.Terminal {
		return false
	}
	onlyParentParks := len(fold.Stops) > 0
	for _, stop := range fold.Stops {
		life := stop.Lifecycle
		if life != nil && life.Hint.Kind == "issue.closed" {
			return true
		}
		onlyParentParks = onlyParentParks && life != nil && life.Change.ParentParked && !life.Issue.ExplicitStop
	}
	return onlyParentParks
}

var errTaskChildFoldMoved = errors.New("the child changed before the folded reopen could commit")

func (q *taskIssueQueue) applyTaskChildFold(ctx context.Context, snapshot dispatch.WorkflowSnapshot, local record.Issue, fold *intake.TaskChildFold) (bool, error) {
	close := fold.Close.Fact.(intake.DispatchIssue)
	reopen := &fold.Reopen
	if fold.Terminal {
		if local.LastDispatchSeq >= close.Seq {
			return false, nil
		}
		return false, q.applyTaskCloseFact(ctx, snapshot, fold.Close.Event, close)
	}
	if len(fold.EarlierStops) != 0 && !workflow.ClosedHere(local) {
		for _, stop := range fold.EarlierStops {
			if notice := stop.Notice; notice != nil {
				if err := q.applyStopNotice(ctx, notice.Event, notice.Fact); err != nil {
					return false, err
				}
				continue
			}
			life := stop.Lifecycle
			if life.Hint.Kind == "issue.closed" {
				if err := q.applyTaskCloseFact(ctx, snapshot, life.Hint.Event, life.Issue); err != nil {
					return false, err
				}
				continue
			}
			atStop := missedEventSnapshot(snapshot, life.Issue)
			atStop.Revision = life.Issue.Seq
			if _, err := q.applyTaskLifecycleFact(ctx, atStop, life.Hint, life.Change, life.Issue, false, taskLifecycleApply{}); err != nil {
				return false, err
			}
		}
		current, err := q.readTaskIssue(ctx, "read the child after stopping its earlier run", local.Key)
		if err != nil || current == nil || !reopen.Matches(*current) {
			return false, err
		}
		local = *current
	}
	ordinary := func() (bool, error) {
		return q.applyTaskLifecycleFact(ctx, snapshot, reopen.Hint, reopen.Change, reopen.Issue, false, taskLifecycleApply{})
	}
	var seen map[string]record.StopSeen
	if local.StoppedBy != "" {
		heldAt := local.StopSeq
		if heldAt == 0 {
			hold, err := q.existingHoldOf(ctx, local.Key)
			if err != nil {
				return false, err
			}
			if hold.by == local.StoppedBy {
				heldAt = hold.seq
			}
		}
		if heldAt == 0 || heldAt >= reopen.Issue.Seq {
			return ordinary()
		}
		if slices.ContainsFunc(fold.Stops, func(stop intake.TaskMissedEvent) bool { return stop.Notice != nil }) {
			var err error
			seen, err = store.ReadOnly(ctx, q.work.pool, "read existing Stop receipts before folding a child reopen",
				func(ctx context.Context, tx pgx.Tx) (map[string]record.StopSeen, error) {
					return record.NewStore().StopsSeen(ctx, tx, local.Key)
				})
			if err != nil {
				return false, err
			}
		}
	}
	var noticeIDs []string
	prepared := make(map[int64]*taskLifecycleStop)
	for _, stop := range fold.Stops {
		if notice := stop.Notice; notice != nil {
			if notice.Fact.By == local.StoppedBy {
				return ordinary()
			}
			if receipt, ok := seen[notice.Fact.By]; ok && receipt.BySeq >= notice.Fact.BySeq {
				if err := q.applyStopNotice(ctx, notice.Event, notice.Fact); err != nil {
					return false, err
				}
				return ordinary()
			}
			noticeIDs = append(noticeIDs, intake.DispatchEventID(notice.Event))
			continue
		}
		life := stop.Lifecycle
		if err := q.work.catchUpPendingOwnWrite(ctx, life.Issue); err != nil {
			return false, err
		}
		read, err := q.prepareTaskLifecycleStop(ctx, life.Hint.Issue, life.Change, life.Issue, life.Hint.Event)
		if err != nil {
			return false, err
		}
		prepared[life.Hint.Event] = read
	}
	if len(noticeIDs) != 0 {
		applied, err := intake.Applied(ctx, q.work.pool, "dispatch", noticeIDs)
		if err != nil {
			return false, err
		}
		if len(applied) != 0 {
			return ordinary()
		}
	}
	var stopped []intake.StopReached
	var finish []func(context.Context) error
	after := func(ctx context.Context, tx pgx.Tx) error {
		stopped, finish = nil, nil
		current, err := q.work.records.Issue(ctx, tx, local.Key)
		if err != nil {
			return err
		}
		if current == nil || current.Generation != local.Generation+1 || current.ReadmittedSeq != reopen.Issue.Seq {
			return errTaskChildFoldMoved
		}
		for _, stop := range fold.Stops {
			if notice := stop.Notice; notice != nil {
				result, err := q.applyStopNoticeFact(ctx, notice.Event, notice.Fact)
				if err != nil {
					return err
				}
				if result.Unspent || result.Duplicate {
					return errTaskChildFoldMoved
				}
				stopped = append(stopped, notice.Fact)
				continue
			}
			life := stop.Lifecycle
			atStop := missedEventSnapshot(snapshot, life.Issue)
			atStop.Revision = life.Issue.Seq
			applied := false
			verify := func(context.Context, pgx.Tx) error {
				applied = true
				return nil
			}
			options := taskLifecycleApply{after: verify, stop: prepared[life.Hint.Event], finishLater: &finish}
			if _, err := q.applyTaskLifecycleFact(ctx, atStop, life.Hint, life.Change, life.Issue, false, options); err != nil {
				return err
			}
			if !applied {
				return errTaskChildFoldMoved
			}
		}
		if len(fold.Stops) > 0 {
			current, err = q.work.records.Issue(ctx, tx, local.Key)
			if err != nil {
				return err
			}
			if current == nil || current.StoppedBy == "" {
				return errTaskChildFoldMoved
			}
		}
		for _, event := range fold.CheckEvents {
			if _, err := record.NewStore().MarkProcessed(ctx, tx, "dispatch", intake.DispatchEventID(event)); err != nil {
				return err
			}
		}
		return nil
	}
	shown := snapshot
	shown.Status, shown.Open, shown.Labeled = reopen.Issue.Status, true, reopen.Issue.HandedOver
	shown.Revision = reopen.Issue.Seq
	taken, err := q.applyTaskLifecycleFact(intake.WithTaskChildReopen(ctx, reopen), shown, reopen.Hint, reopen.Change, reopen.Issue, false,
		taskLifecycleApply{after: after})
	if err != nil {
		return false, err
	}
	for _, run := range finish {
		if err := run(ctx); err != nil {
			return false, err
		}
	}
	for _, notice := range stopped {
		if err := q.wakeUnheldBeneath(ctx, notice.Issue, notice.By); err != nil {
			return false, err
		}
	}
	return taken, nil
}

func labelStopAfterTodo(later []intake.TaskMissedEvent) *intake.TaskStopNotice {
	for _, event := range later {
		if event.Notice != nil && event.Notice.Fact.Cause == record.StopLabelRemoved {
			return event.Notice
		}
	}
	return nil
}

// A descendant's committed label stop makes its earlier todo ineligible for admission.
// Mirror the todo so the notice can see the child as open, without starting another run.
func (q *taskIssueQueue) applyTodoBeforeLabelStop(ctx context.Context, event int64, todo intake.DispatchIssue, notice intake.TaskStopNotice, shown dispatch.WorkflowSnapshot) error {
	chain, chainErr := q.labelStopReplayChain(ctx, todo, notice.Fact, shown)
	err := store.TransactScoped(ctx, q.work.pool, "settle a todo overtaken by its label stop", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			mirror := blockers.NewMirror(q.work.records, q.work.dispatchProject)
			if _, err := intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(event), todo, mirror); err != nil {
				return err
			}
			replay, err := q.canReplayLabelStop(ctx, tx, todo, notice, chain, chainErr)
			if err != nil {
				return err
			}
			if replay {
				id := intake.DispatchEventID(notice.Event)
				if err := record.NewStore().ForgetProcessed(ctx, tx, "dispatch", id); err != nil {
					return err
				}
				pg.OnCommit(ctx, func() {
					q.work.log.Info("issue worker: a spent label stop is applied after its earlier todo",
						"issue", todo.Key, "event_id", id, "seq", notice.Fact.Seq, "by", notice.Fact.By)
				})
			}
			result, err := q.applyStopNoticeFact(ctx, notice.Event, notice.Fact)
			if err == nil && result.Unspent {
				return errStopNoticeWaits
			}
			return err
		})
	if err != nil {
		return err
	}
	return q.wakeUnheldBeneath(ctx, notice.Fact.Issue, notice.Fact.By)
}

func (q *taskIssueQueue) labelStopReplayChain(ctx context.Context, todo intake.DispatchIssue, stop intake.StopReached, shown dispatch.WorkflowSnapshot) (map[string]record.DispatchIssueRow, error) {
	if stop.By == "" || stop.By == todo.Key || stop.Cause != record.StopLabelRemoved ||
		shown.Issue != todo.Key || !shown.Open || shown.Revision < stop.Seq {
		return nil, nil
	}
	chain := make(map[string]record.DispatchIssueRow)
	for key := todo.Key; key != ""; {
		if key == stop.By {
			return chain, nil
		}
		if _, repeated := chain[key]; repeated {
			return nil, fmt.Errorf("Dispatch parent cycle of %s at %s before replaying its label stop", todo.Key, key)
		}
		var parent string
		var seq int64
		if key == todo.Key && shown.Parent != nil {
			parent, seq = shown.Parent.Issue, shown.Revision
		} else {
			row, err := q.work.dispatch.IssueRow(ctx, key)
			if err != nil {
				return nil, fmt.Errorf("read %s in the current parent chain of %s before replaying its label stop: %w", key, todo.Key, err)
			}
			if row.Key != key || key == todo.Key && row.LastSeq < stop.Seq {
				return nil, fmt.Errorf("Dispatch did not return a current row of %s before replaying the label stop of %s", key, todo.Key)
			}
			parent, seq = intake.ParentKey(row.Parent), row.LastSeq
		}
		if key == todo.Key && parent != todo.Parent {
			return nil, nil
		}
		chain[key] = record.DispatchIssueRow{Key: key, Parent: parent, Seq: seq}
		key = parent
	}
	return nil, nil
}

func (q *taskIssueQueue) canReplayLabelStop(ctx context.Context, tx pgx.Tx, todo intake.DispatchIssue,
	notice intake.TaskStopNotice, chain map[string]record.DispatchIssueRow, chainErr error,
) (bool, error) {
	stop := notice.Fact
	if len(chain) == 0 && chainErr == nil || stop.Issue != todo.Key || stop.BySeq <= 0 || stop.Seq <= todo.Seq {
		return false, nil
	}
	records := q.work.records
	applied, err := records.Processed(ctx, tx, "dispatch", intake.DispatchEventID(notice.Event))
	if err != nil || !applied {
		return false, err
	}
	current, err := records.Issue(ctx, tx, todo.Key)
	if err != nil || current == nil {
		return false, err
	}
	if !claim.IsTreeRoot(current.Key, current.Tree) || current.Phase != phase.Done || current.Status != record.DoneStatus ||
		current.StoppedBy != "" || current.StopSeq != 0 || !current.Behind(todo.Seq) || current.ReadmittedSeq > stop.Seq {
		return false, nil
	}
	seen, err := record.NewStore().StopsSeen(ctx, tx, stop.Issue)
	if err != nil || seen[stop.By].BySeq >= stop.BySeq {
		return false, err
	}
	appliedSeq, err := records.DispatchIssueApplied(ctx, tx, todo.Key)
	if err != nil || appliedSeq > stop.Seq {
		return false, err
	}
	if chainErr != nil {
		return false, chainErr
	}
	keys := slices.Sorted(maps.Keys(chain))
	rows, err := records.DispatchIssuesOf(ctx, tx, keys)
	if err != nil {
		return false, err
	}
	for _, row := range rows {
		if shown, ok := chain[row.Key]; ok && row.Seq >= shown.Seq && row.Parent != shown.Parent {
			return false, nil
		}
	}
	return true, nil
}

func (q *taskIssueQueue) childTodoSuperseded(ctx context.Context, snapshot dispatch.WorkflowSnapshot, todo intake.DispatchIssue,
	later []intake.TaskMissedEvent,
) (bool, error) {
	var heldBy string
	var verifiedClosed bool
	if slices.ContainsFunc(later, func(event intake.TaskMissedEvent) bool { return event.Notice != nil }) {
		local, err := q.readTaskIssue(ctx, "read the child before ordering its Todo and later Stop", todo.Key)
		if err != nil {
			return false, err
		}
		if local != nil {
			heldBy = local.StoppedBy
			verifiedClosed = workflow.ClosedHere(*local) && local.ClosedOnChecksAt != nil
		}
	}
	for _, event := range later {
		if notice := event.Notice; notice != nil {
			if notice.Fact.By == heldBy {
				return true, nil
			}
			if verifiedClosed {
				id := intake.DispatchEventID(notice.Event)
				taken, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
				if err != nil || taken[id] {
					return taken[id], err
				}
			}
			continue
		}
		life := event.Lifecycle
		if life != nil && !life.Change.ParentParked && taskLifecycleStops(missedEventSnapshot(snapshot, life.Issue), life.Change) {
			return true, nil
		}
	}
	return false, nil
}

type missedStopScan struct {
	through         int64
	took            bool
	seen            *record.Issue
	stopped         bool
	parentNotice    intake.IssueHint
	parentChanged   bool
	skippedHeldTodo int64
	waiting         []intake.TaskStopNotice
	readEvent       taskIssueEventRead
	orderedReplay   bool
}

func (q *taskIssueQueue) retryWaitingNotices(ctx context.Context, scan *missedStopScan) error {
	waiting := scan.waiting
	scan.waiting = nil
	for i, notice := range waiting {
		waits, err := q.takeStopNotice(ctx, notice.Event, notice.Fact, true)
		if err != nil {
			scan.waiting = append(scan.waiting, waiting[i:]...)
			return err
		}
		if waits {
			scan.waiting = append(scan.waiting, notice)
		}
	}
	return nil
}

func (q *taskIssueQueue) oweWaitingNotices(hint intake.IssueHint, waiting []intake.TaskStopNotice) {
	events := make([]intake.IssueHint, 0, len(waiting))
	for _, notice := range waiting {
		events = append(events, intake.IssueHint{Issue: hint.Issue, Kind: intake.StopReachedEventType, Event: notice.Event, Revision: notice.Fact.Seq})
	}
	q.deferReplay(events, hint)
}

// A root with a parent recovers what it missed from its log alone, and so does one that a stop from above holds: it had
// a parent when that stop came.
func linkedRootPastLog(root *record.Issue, err error) bool {
	linked := root.Parent != nil || root.StoppedBy != "" && root.StoppedBy != root.Key
	return errors.Is(err, intake.ErrTaskLogUnusable) && linked && claim.IsTreeRoot(root.Key, root.Tree)
}

// A stop ends the work of a root, and a person's todo ends each stop and reopens each close before it, so neither
// needs to know what came before.
func (q *taskIssueQueue) settlesWhatCameBefore(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead, root record.Issue, after int64) (bool, error) {
	if hint.Event == 0 || readEvent == nil || !hint.Lifecycle {
		return hint.Event != 0 && hint.Kind == intake.StopReachedEventType, nil
	}
	change, fact, err := intake.ReadTaskIssueLifecycle(ctx, readEvent, hint)
	if err != nil || taskLifecycleStops(snapshot, change) {
		return err == nil, err
	}
	return q.work.todoPassesGap(ctx, q.work.dispatch.EventsPage, root, after, change, fact)
}

func (q *taskIssueQueue) linkedRootLogUnusable(ctx context.Context, key string, through int64) (bool, error) {
	if q.work.records == nil {
		return false, nil
	}
	root, err := q.readTaskIssue(ctx, "read the root before taking a session's stop", key)
	if err != nil || root == nil || root.Parent == nil || !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, err
	}
	return q.work.rootLogUnusable(ctx, *root, through)
}

// missedBehindGap reads what an issue missed behind the last event that its log cannot return. It finds nothing where
// no such part of the log can be used.
func missedBehindGap(ctx context.Context, read eventPageRead, key string, after, through int64, parentNotice intake.IssueHint) ([]intake.TaskMissedEvent, bool, error) {
	from, found, err := lastGap(ctx, read, key, after, through)
	if err != nil || !found {
		return nil, false, err
	}
	missed, parentChanged, err := intake.ReadTaskMissedStops(ctx, read, key, from, through, parentNotice)
	if errors.Is(err, intake.ErrTaskLogUnusable) {
		return nil, false, nil
	}
	return missed, parentChanged, err
}

func lastGap(ctx context.Context, read eventPageRead, key string, after, through int64) (int64, bool, error) {
	from := after
	for after < through {
		start := after
		page, err := read(ctx, key, after)
		if err != nil {
			if intake.TaskLogUnanswered(err) || ctx.Err() != nil {
				return 0, false, err
			}
			return 0, false, nil
		}
		for _, raw := range page.Events {
			var event dispatch.Event
			if err := json.Unmarshal(raw, &event); err != nil || event.Seq > through {
				break
			}
			if event.Seq <= after {
				return 0, false, nil
			}
			if event.Seq != after+1 {
				from = event.Seq - 1
			}
			after = event.Seq
		}
		if after < through && (!page.More || after == start) {
			return 0, false, nil
		}
	}
	return from, true, nil
}

func personsTodo(change intake.TaskIssueLifecycle, fact intake.DispatchIssue) bool {
	return change.Resumed && fact.DispatchUser() != ""
}

func (w *workflowRuntime) todoForPerson(ctx context.Context, change intake.TaskIssueLifecycle, fact intake.DispatchIssue) (bool, error) {
	if !change.OwnTodo {
		return personsTodo(change, fact), nil
	}
	return store.ReadOnly(ctx, w.pool, "read who asked for the daemon's todo", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return w.personAskedTodo(ctx, tx, fact)
	})
}

func (w *workflowRuntime) personAskedTodo(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) (bool, error) {
	askers, err := w.records.OwnWriteAskersBelow(ctx, tx, fact.Key, fact.Seq)
	if err != nil || len(askers) == 0 {
		return false, err
	}
	newest := askers[len(askers)-1]
	return newest.Person != "" && newest.Status == "todo", nil
}

// The daemon's todo reopens no close with proof, so it passes a gap only where neither the record nor the log behind
// the gap shows such a close.
func (w *workflowRuntime) todoPassesGap(ctx context.Context, read eventPageRead, root record.Issue, after int64, change intake.TaskIssueLifecycle, fact intake.DispatchIssue) (bool, error) {
	forPerson, err := w.todoForPerson(ctx, change, fact)
	if err != nil || !forPerson || !change.OwnTodo {
		return forPerson, err
	}
	if root.Phase == phase.Verifying || root.VerifiedClosedRoot() {
		return false, nil
	}
	from, found, err := lastGap(ctx, read, root.Key, after, fact.Seq)
	if err != nil || !found {
		return err == nil, err
	}
	missed, _, err := intake.ReadTaskMissedStops(ctx, read, root.Key, from, fact.Seq, intake.IssueHint{})
	if err != nil {
		return false, err
	}
	for _, event := range missed {
		if life := event.Lifecycle; life != nil && (life.Change.Reopened || personsTodo(life.Change, life.Issue)) {
			from = life.Hint.Revision
		}
	}
	closed, err := intake.ReadUnobservedTaskClose(ctx, read, root.Key, from, fact.Seq)
	return err == nil && closed.Event == 0, err
}

// missedStopFrom says where recoverMissedTaskStop's read of the issue's log starts.
type missedStopFrom int

const (
	// fromScanEnd starts where the scan's last read ended, or at the record's cursor if that is later.
	fromScanEnd missedStopFrom = iota
	// fromScanEndIfUnchanged starts there only while the record equals the one the last read saw;
	// otherwise it starts at the record's cursor.
	fromScanEndIfUnchanged
	// fromCursor starts at the record's cursor, as a new scan does.
	fromCursor
)

func (q *taskIssueQueue) recoverMissedTaskStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through, applied int64, scan *missedStopScan, start missedStopFrom) error {
	if q.work.records == nil {
		return nil
	}
	if err := q.retryWaitingNotices(ctx, scan); err != nil {
		return err
	}
	local, err := q.readTaskIssue(ctx, "read the issue before recovering a stop it missed", snapshot.Issue)
	if err != nil || local == nil || !local.Behind(through) {
		return err
	}
	snapshot = workflowReadmissionForIssue(snapshot, local)
	if fact := intake.TaskReadmissionFact(snapshot); fact != nil {
		if snapshot.Parent != nil && snapshot.Open && through == snapshot.Revision &&
			!snapshotSupersedesChildTodo(snapshot, scan.parentNotice) {
			matched, _, err := q.readAndApplyTaskChildFold(ctx, snapshot, *local, false)
			if err != nil {
				return err
			}
			if matched {
				local, err = q.readTaskIssue(ctx, "read the child after recovering its close or Todo", snapshot.Issue)
				if err != nil || local == nil || !local.Behind(through) {
					return err
				}
			}
		}
		if snapshot.Parent == nil && snapshot.Open && through == snapshot.Revision && snapshot.Status == "todo" && snapshot.Labeled &&
			claim.IsTreeRoot(local.Key, local.Tree) && fact.Close != nil && fact.Todo != nil {
			_, resumed, err := q.recoverSnapshotRootReopen(ctx, snapshot, *local)
			switch {
			case errors.Is(err, errRootSnapshotNeedsHistory):
				snapshot.Lifecycle = nil
			case resumed || err != nil && !errors.Is(err, errTaskRootAdmissionMoved):
				return err
			}
		}
	}
	if !scan.orderedReplay && (intake.TaskReadmissionFact(snapshot) != nil || local.ClosedOnChecksAt == nil) && snapshotRecoversTaskLifecycle(snapshot, *local) {
		err := q.recoverSnapshotLifecycle(ctx, snapshot, through, applied, local, scan)
		if !errors.Is(err, errRootSnapshotNeedsHistory) {
			return err
		}
		snapshot = withoutWorkflowReadmission(snapshot)
	}
	from := local.LastDispatchSeq
	if start == fromScanEnd || start == fromScanEndIfUnchanged && reflect.DeepEqual(scan.seen, local) {
		from = max(from, scan.through)
	}
	missed, parentChanged, err := intake.ReadTaskMissedStops(ctx, q.work.dispatch.EventsPage, snapshot.Issue, from, through, scan.parentNotice)
	if hint := scan.parentNotice; from < hint.Revision && linkedRootPastLog(local, err) {
		settles, readErr := q.settlesWhatCameBefore(ctx, snapshot, hint, scan.readEvent, *local, from)
		if readErr != nil {
			return readErr
		}
		if settles {
			q.work.log.Warn("issue worker: an event is taken without what came before it, which the event log cannot return",
				"issue", snapshot.Issue, "seq", hint.Revision, "recorded", local.LastDispatchSeq, "error", err)
			missed, parentChanged, err = missedBehindGap(ctx, q.work.dispatch.EventsPage, snapshot.Issue, from, through, scan.parentNotice)
			missed = slices.DeleteFunc(missed, func(event intake.TaskMissedEvent) bool {
				life := event.Lifecycle
				return life != nil && (life.Change.Resumed || life.Change.OwnTodo || life.Change.SessionResume)
			})
		}
	}
	if err != nil {
		return err
	}
	scan.parentChanged = scan.parentChanged || parentChanged
	scan.through, scan.seen = through, local
	held, took := local.StoppedBy != "", scan.took
	root := claim.IsTreeRoot(local.Key, local.Tree)
	defer func() { scan.took = took }()
	settle := func() error {
		current, err := q.readTaskIssue(ctx, "read the issue after taking an event it missed", snapshot.Issue)
		if err != nil {
			return err
		}
		now := current != nil && current.StoppedBy != ""
		took, held = took || !held && now, now
		return nil
	}
	take := func(event intake.TaskMissedEvent) error {
		if notice := event.Notice; notice != nil {
			if notice.Event == applied {
				return nil
			}
			q.work.log.Info("issue worker: a stop notice the worker missed is applied at its own event", "issue", snapshot.Issue,
				"event_id", intake.DispatchEventID(notice.Event), "seq", notice.Fact.Seq, "by", notice.Fact.By, "bySeq", notice.Fact.BySeq,
				"recorded", local.LastDispatchSeq, "shown", snapshot.Revision)
			waits, err := q.takeStopNotice(ctx, notice.Event, notice.Fact, snapshot.Labeled)
			if err != nil {
				return err
			}
			if waits {
				scan.waiting = append(scan.waiting, *notice)
			}
			return settle()
		}
		life := *event.Lifecycle
		switch {
		case life.Change.Resumed || life.Change.OwnTodo || root && life.Change.SessionResume && snapshot.Parent != nil:
			if !took && !held || scan.skippedHeldTodo > 0 && life.Hint.Event == scan.skippedHeldTodo {
				return nil
			}
			q.work.log.Info("issue worker: taking a missed move to todo at its own event", "issue", snapshot.Issue,
				"event_id", intake.DispatchEventID(life.Hint.Event), "seq", life.Hint.Revision, "recorded", local.LastDispatchSeq, "shown", snapshot.Revision)
			resumed := snapshot
			if !root && life.Issue.Parent != "" && (dispatch.Parked(snapshot.Status) || snapshot.Status == "triage") {
				resumed = missedEventSnapshot(snapshot, life.Issue)
			}
			if _, err := q.applyLifecycleEventShown(ctx, resumed, snapshot, life.Hint, life.Change, life.Issue); err != nil {
				return err
			}
			if err := settle(); err != nil {
				return err
			}
			took = false
		case taskLifecycleStops(missedEventSnapshot(snapshot, life.Issue), life.Change):
			q.work.log.Info("issue worker: a stop the worker missed is taken at its own event", "issue", snapshot.Issue,
				"event_id", intake.DispatchEventID(life.Hint.Event), "seq", life.Hint.Revision, "recorded", local.LastDispatchSeq, "shown", snapshot.Revision)
			if _, err := q.applyLifecycleEventShown(ctx, missedEventSnapshot(snapshot, life.Issue), snapshot, life.Hint, life.Change, life.Issue); err != nil {
				return err
			}
			if err := q.retryWaitingNotices(ctx, scan); err != nil {
				return err
			}
			if err := settle(); err != nil {
				return err
			}
			scan.stopped = true
		}
		return nil
	}
	for i := 0; i < len(missed); i++ {
		event := missed[i]
		life := event.Lifecycle
		if root && !snapshot.Open && (life == nil || !life.Change.RemovedLabel) {
			continue
		}
		if life != nil && life.Change.Reopened && life.Issue.Parent != "" && snapshot.Parent != nil && !held && !took {
			if root && local.Phase == phase.Done && local.Status == record.DoneStatus &&
				life.Issue.UnderParentOfItsProject() && snapshot.Parent.Issue == life.Issue.Parent &&
				i+1 < len(missed) {
				if notice := missed[i+1].Notice; notice != nil && notice.Fact.Cause == record.StopLabelRemoved && notice.Fact.By != local.Key {
					if err := q.applyTodoBeforeLabelStop(ctx, life.Hint.Event, life.Issue, *notice, snapshot); err != nil {
						return err
					}
					if err := settle(); err != nil {
						return err
					}
					i++
					continue
				}
			}
			if root {
				if err := take(event); err != nil {
					return err
				}
				continue
			}
			if workflow.ClosedHere(*local) && i+1 < len(missed) && missed[i+1].Notice != nil {
				if err := take(missed[i+1]); err != nil {
					return err
				}
			}
			matched, _, err := q.foldTaskChildTodo(ctx, snapshot, true)
			if matched || err != nil {
				return err
			}
		}
		if err := take(event); err != nil {
			return err
		}
	}
	return nil
}

func (q *taskIssueQueue) readTaskIssue(ctx context.Context, what, key string) (*record.Issue, error) {
	return store.ReadOnly(ctx, q.work.pool, what, func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, key)
	})
}

func (q *taskIssueQueue) readTaskReopenedAncestors(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact *intake.DispatchIssue) error {
	w := q.work
	if w.admission == nil || !admit.NeedsReopenedAncestors(*fact, nil) {
		return nil
	}
	readRow, _, readReopen := w.taskAncestorReopenReader(nil, w.taskSnapshotOnce)
	chain := fact.Ancestors
	if !fact.AncestorsKnown || len(chain) == 0 || chain[0] != fact.Parent {
		var err error
		chain, err = dispatchChain(ctx, ancestry{}, fact.Key, fact.Parent, readRow)
		if err != nil {
			return err
		}
	} else {
		for i, key := range chain {
			if !claim.KeyOfProject(w.dispatchProject, key) || key == fact.Key || slices.Contains(chain[:i], key) {
				chain = chain[:i]
				break
			}
		}
	}
	if len(chain) == 0 {
		return nil
	}
	keys := append(slices.Clone(chain), fact.Key)
	rows, err := store.ReadOnly(ctx, w.pool, "read the records of the Dispatch ancestors of a child's todo",
		func(ctx context.Context, tx pgx.Tx) ([]record.Issue, error) {
			return w.records.IssuesOf(ctx, tx, w.dispatchProject, keys)
		})
	if err != nil {
		return err
	}
	records := recordsByKey(rows)
	if !admit.NeedsReopenedAncestors(*fact, records[fact.Key]) {
		return nil
	}
	if !fact.TaskBoundKnown && (needsReopenTaskBinding(*fact, records[fact.Key], records[fact.Parent]) ||
		records[fact.Key] == nil && snapshot.Parent != nil) {
		if err := reopenTaskBinding(fact, snapshot, w.dispatchProject); err != nil {
			return err
		}
	}
	fact.ReopenedAncestors, err = w.readReopenedAncestors(ctx, chain, records, readReopen)
	return err
}

func (q *taskIssueQueue) applyLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, readEvent taskIssueEventRead) (bool, error) {
	change, fact, err := intake.ReadTaskIssueLifecycle(ctx, readEvent, hint)
	if err != nil {
		return false, err
	}
	if snapshotLifecycleNamesEvent(snapshot.Lifecycle, hint.Event) {
		id := intake.DispatchEventID(hint.Event)
		applied, err := intake.Applied(ctx, q.work.pool, "dispatch", []string{id})
		if err != nil || applied[id] {
			return false, err
		}
	}
	return q.applyLifecycleEvent(ctx, snapshot, hint, change, fact)
}

func (q *taskIssueQueue) applyLifecycleEvent(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, change intake.TaskIssueLifecycle, fact intake.DispatchIssue) (bool, error) {
	return q.applyLifecycleEventShown(ctx, snapshot, snapshot, hint, change, fact)
}

func (q *taskIssueQueue) applyLifecycleEventShown(ctx context.Context, snapshot, shown dispatch.WorkflowSnapshot, hint intake.IssueHint, change intake.TaskIssueLifecycle, fact intake.DispatchIssue) (bool, error) {
	if fact.Status == "todo" && fact.UnderParentOfItsProject() && shown.Revision > fact.Seq &&
		shown.Parent != nil && shown.Parent.Issue != fact.Parent {
		_, err := intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(hint.Event), fact)
		return false, err
	}
	if (snapshot.Open || change.RemovedLabel) && snapshot.Parent == nil && taskLifecycleStops(snapshot, change) {
		if err := q.catchUpRootOwnWrite(ctx, shown, fact); err != nil {
			return false, err
		}
		history, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, shown, hint.Revision)
		if err != nil {
			return false, err
		}
		fact.TaskRootHistory = history
	}
	reopen := (change.Resumed || change.OwnTodo) && snapshot.Open && snapshot.Parent == nil && !dispatch.Parked(snapshot.Status) && snapshot.Status != "triage"
	if reopen && shown.Parent == nil && intake.TaskReadmissionFact(shown) != nil && shown.Lifecycle.CloseSeq > hint.Revision {
		return false, nil
	}
	if reopen && !change.Resumed {
		// The daemon's own todo that a person asked for (an own-write asker that names the person, as
		// for the person's approval of the root's primary spec) clears the stop in the custody write as
		// the person's own todo does, so it asks for the root's history first too: else the custody
		// write would clear the stop while admission refuses that todo, and the root would stand
		// unstopped at its old generation. The custody write still settles who asked for the todo.
		var err error
		if reopen, err = q.ownTodoReadsHistory(ctx, fact); err != nil {
			return false, err
		}
	}
	if change.Reopened && fact.UnderParentOfItsProject() && fact.Seq < shown.Revision &&
		(reopen || snapshot.Revision < shown.Revision) {
		// Take the notice before recovering history that may still show the child as done.
		later, _, err := intake.ReadTaskMissedStops(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, shown.Revision, intake.IssueHint{})
		if err != nil {
			return false, err
		}
		if notice := labelStopAfterTodo(later); notice != nil {
			return false, q.applyTodoBeforeLabelStop(ctx, hint.Event, fact, *notice, shown)
		}
	}
	if reopen {
		if err := q.catchUpRootOwnWrite(ctx, snapshot, fact); err != nil {
			return false, err
		}
		current := snapshot
		if intake.TaskReadmissionFact(shown) != nil {
			current = shown
		}
		forPerson, err := q.work.todoForPerson(ctx, change, fact)
		if err != nil {
			return false, err
		}
		history, resumed, err := q.recoverTaskRootReopen(ctx, current, forPerson)
		if errors.Is(err, errTaskRootAdmissionMoved) || errors.Is(err, intake.ErrTaskReopenNotAdmitted) {
			return false, nil
		}
		if resumed || err != nil {
			return resumed, err
		}
		if history != nil && history.Through != fact.Seq {
			if lifecycle := snapshot.Lifecycle; change.OwnTodo && lifecycle != nil &&
				lifecycle.Resumed != nil && lifecycle.Resumed.Seq > fact.Seq {
				current, err := q.readTaskIssue(ctx, "read the root before taking its earlier approval Todo", fact.Key)
				if err != nil || current != nil && current.ReadmittedSeq >= lifecycle.Resumed.Seq {
					return false, err
				}
			}
			superseded, err := intake.TaskRootTodoSuperseded(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, history.Through)
			if err != nil || superseded {
				return false, err
			}
			history.Through = fact.Seq
		}
		fact.TaskRootHistory = history
	}
	return q.applyTaskLifecycle(ctx, snapshot, hint, change, fact, false)
}

func (q *taskIssueQueue) applyTaskLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, change intake.TaskIssueLifecycle, fact intake.DispatchIssue, recovered bool) (bool, error) {
	if change.Resumed && snapshot.Parent != nil {
		if snapshotSupersedesChildTodo(snapshot, hint) {
			return false, nil
		}
		matched, resumed, err := q.foldTaskChildTodo(ctx, snapshot, change.Reopened)
		if matched || err != nil {
			return resumed, err
		}
		if readmission := intake.TaskReadmissionFact(snapshot); readmission != nil && readmission.Close != nil &&
			readmission.Close.Seq < fact.Seq && fact.Seq < readmission.ParentChangeSeq {
			return false, nil
		}
	}
	if change.Reopened && fact.Parent != "" && fact.Seq < snapshot.Revision &&
		(snapshot.Parent == nil || snapshot.Parent.Issue != fact.Parent) {
		local, err := q.readTaskIssue(ctx, "read the child before taking a Todo of its earlier parent", fact.Key)
		if err != nil || local != nil && !claim.IsTreeRoot(local.Key, local.Tree) && local.Parent != nil && *local.Parent == fact.Parent {
			return false, err
		}
	}
	return q.applyTaskLifecycleFact(ctx, snapshot, hint, change, fact, recovered, taskLifecycleApply{})
}

type taskLifecycleApply struct {
	after        func(context.Context, pgx.Tx) error
	stop         *taskLifecycleStop
	finishLater  *[]func(context.Context) error
	fromSnapshot bool
	hold         provenHold
}

type taskLifecycleStop struct {
	targets, walked, joined []string
	outsideSources          map[string][]string
}

func (q *taskIssueQueue) prepareTaskLifecycleStop(ctx context.Context, issue string, change intake.TaskIssueLifecycle,
	fact intake.DispatchIssue, move int64,
) (*taskLifecycleStop, error) {
	prepared := &taskLifecycleStop{}
	if fact.ExplicitStop {
		prepared.targets = []string{issue}
	} else {
		var err error
		prepared.targets, prepared.walked, prepared.joined, err = q.lifecycleIssues(ctx, issue, !change.ParentParked, move)
		if err != nil {
			return nil, err
		}
	}
	prepared.outsideSources = make(map[string][]string, len(prepared.targets))
	for _, target := range prepared.targets {
		sources, err := q.outsideSourcesForTeam(ctx, target)
		if err != nil {
			return nil, err
		}
		prepared.outsideSources[target] = sources
	}
	return prepared, nil
}

func (q *taskIssueQueue) applyTaskLifecycleFact(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint, change intake.TaskIssueLifecycle,
	fact intake.DispatchIssue, recovered bool, options taskLifecycleApply,
) (bool, error) {
	if !fact.TaskBoundKnown {
		fact.TaskBound = admit.TaskBoundParent(snapshot) != ""
	}
	parked := dispatch.Parked(snapshot.Status) || snapshot.Status == "triage"
	stop := taskLifecycleStops(snapshot, change)
	ownResume, err := q.sessionResumesOwnStop(ctx, snapshot, change)
	if err != nil {
		return false, err
	}
	resume := (change.Resumed || ownResume) && !parked
	// The daemon's own todo names no person in its event. It resumes a stop only as the write a
	// person asked for, which the apply transaction's own-write attribution settles.
	asked := false
	if snapshot.Open && !stop && !resume && change.OwnTodo && !parked {
		if asked, err = q.personMayHaveAskedTodo(ctx, fact); err != nil {
			return false, err
		}
	}
	sessionTodo := snapshot.Status == "todo" && fact.ChildSessionTodo(snapshot.Parent != nil)
	if sessionTodo && snapshot.Parent == nil && snapshot.Revision > fact.Seq {
		var superseded bool
		if superseded, err = intake.TaskAdmissionSuperseded(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, snapshot.Revision); err != nil {
			return false, err
		}
		sessionTodo = !superseded
	}
	if !snapshot.Open && !(stop && change.RemovedLabel) || !stop && !resume && !asked && !sessionTodo {
		return false, nil
	}
	if takes, err := q.takesStops(ctx, snapshot); err != nil || !takes {
		return false, err
	}
	if stop && change.RemovedLabel && !fact.StatusChanged {
		if err := q.takeCloseBeforeStop(ctx, snapshot, hint.Revision-1); err != nil {
			return false, err
		}
	}
	todoSuperseded := false
	if !options.fromSnapshot && !stop && (snapshot.Parent != nil || fact.Parent != "") && fact.Seq > 0 && fact.Seq < snapshot.Revision {
		current, err := q.readTaskIssue(ctx, "read whether a later stop overtakes a child's todo", hint.Issue)
		if err != nil {
			return false, err
		}
		child := current == nil || !claim.IsTreeRoot(current.Key, current.Tree)
		reopenedChild := change.Reopened && fact.UnderParentOfItsProject()
		if child || reopenedChild {
			later, _, err := intake.ReadTaskMissedStops(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, snapshot.Revision, intake.IssueHint{})
			if err != nil {
				return false, err
			}
			if reopenedChild {
				if notice := labelStopAfterTodo(later); notice != nil {
					return false, q.applyTodoBeforeLabelStop(ctx, hint.Event, fact, *notice, snapshot)
				}
			}
			if child {
				if todoSuperseded, err = q.childTodoSuperseded(ctx, snapshot, fact, later); err != nil {
					return false, err
				}
			}
		}
	}
	if options.stop == nil {
		if err := q.work.catchUpPendingOwnWrite(ctx, fact); err != nil {
			return false, err
		}
	}
	if todoSuperseded {
		// The listing may offer the todo and the later stop as separate events. Settle the todo's
		// delivery without applying its custody or workflow writes.
		_, err := intake.ApplyFact(ctx, q.work.pool, "dispatch", intake.DispatchEventID(hint.Event), fact)
		return false, err
	}
	if resume && !change.Reopened && !recovered && snapshot.Status == "todo" &&
		snapshot.Parent == nil && snapshot.Labeled && snapshot.Admission.Eligible {
		issue, err := store.ReadOnly(ctx, q.work.pool, "distinguish first admission from a retained resume",
			func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
				return q.work.records.Issue(ctx, tx, snapshot.Issue)
			})
		if err != nil || issue == nil {
			return false, err
		}
	}
	snapshotRootHistory := options.fromSnapshot && !recovered && fact.TaskRootHistory != nil && snapshot.Parent == nil
	if resume && (change.Reopened || recovered) && !snapshotRootHistory {
		if !recovered && snapshot.Parent == nil {
			if err := q.catchUpTaskClosedPeriod(ctx, snapshot, hint.Revision-1, personsTodo(change, fact)); err != nil {
				return false, err
			}
		}
		ctx = intake.WithTaskRootReopen(ctx, fact.Key, fact.Seq)
	}
	resumeStopped := resume && (snapshot.Parent != nil || fact.DispatchUser() != "") || asked
	event := intake.DispatchEventID(hint.Event)
	preparedStop := options.stop
	var resumedSources []string
	existing := options.hold
	var laterStop int64
	// stopAt and move are the sequence and the event of the stop's own move: the event applied here,
	// or an earlier park it carries, whose event the walk reads Dispatch's subtree at.
	stopAt, move := fact.Seq, hint.Event
	if stop && change.Parked {
		current, err := q.readTaskIssue(ctx, "read whether a parked issue was closed or parked here", hint.Issue)
		if err != nil {
			return false, err
		}
		if !options.fromSnapshot && preparedStop == nil && current != nil && !workflow.ClosedHere(*current) && !fact.ExplicitStop {
			var parkEvent int64
			if stopAt, parkEvent, err = q.parkProof(ctx, *current, &change, &fact); err != nil {
				return false, err
			}
			if parkEvent != 0 {
				move = parkEvent
			}
		}
		stop = current == nil || !workflow.ClosedHere(*current) && (fact.ExplicitStop || !workflow.ParkCarried(*current, fact))
	}
	if stop {
		if preparedStop == nil {
			if record.SessionStop(change.Actor) {
				hidden, err := q.linkedRootLogUnusable(ctx, hint.Issue, fact.Seq-1)
				if err != nil {
					return false, err
				}
				if hidden {
					// The log may hide a person's stop, which no session's todo may clear.
					change.Actor = record.StopActorDispatch
				}
			}
			preparedStop, err = q.prepareTaskLifecycleStop(ctx, hint.Issue, change, fact, move)
			if err != nil {
				return false, err
			}
		}
	} else if resumeStopped {
		resumedSources, err = q.requireStopRelease(ctx, snapshot, event)
		if err != nil {
			return false, err
		}
		if !options.fromSnapshot {
			if existing, err = q.existingHoldOf(ctx, hint.Issue); err != nil {
				return false, err
			}
			if laterStop, err = q.ownStopAfterTodo(ctx, hint.Issue, fact.Seq, snapshot.Revision); err != nil {
				return false, err
			}
		}
	}
	if recovered {
		if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
			return false, err
		}
	}
	if !snapshot.PositionalPlan() {
		fact.Blockers = nil
	}
	if err := q.readTaskReopenedAncestors(ctx, snapshot, &fact); err != nil {
		return false, err
	}
	records := q.work.records
	var changed []string
	var stoppedBeforeBind []store.SavedTaskLaunch
	var readmitGeneration uint64
	askedResumed := false
	var reopen admit.ReopenDecision
	write := taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, settled intake.Fact) (err error) {
		changed, stoppedBeforeBind, askedResumed = nil, nil, false
		readmitGeneration = 0
		if reopen.Deferred {
			return nil
		}
		// Recovery takes admission before changing the issue or its Dispatch copy.
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
		}
		if issue, ok := settled.(intake.DispatchIssue); ok && issue.TaskRootHistory != nil && q.work.engine != nil {
			current, err := records.Issue(ctx, tx, hint.Issue)
			if err != nil {
				return err
			}
			if current != nil && current.Behind(issue.Seq) && q.work.engine.TaskRootStatusWaitsForHistory(*current, issue) {
				return errTaskRootHistoryMoved
			}
		}
		if recovered {
			current, err := records.Issue(ctx, tx, hint.Issue)
			if err != nil {
				return err
			}
			if current == nil || !current.VerifiedClosedRoot() || current.LastDispatchSeq > snapshot.Revision {
				return errTaskRootAdmissionMoved
			}
		}
		if stop {
			var current *record.Issue
			if current, err = records.Issue(ctx, tx, hint.Issue); err != nil {
				return err
			}
			if current != nil && (current.ReadmittedSeq > stopAt || hint.Event == 0 && !current.Behind(fact.Seq)) {
				return errTaskStopOutdated
			}
			var marking []string
			if marking, _, err = stopNotTakenYet(ctx, tx, preparedStop.targets, hint.Issue, stopAt); err != nil {
				return err
			}
			changed, err = records.MarkStoppedBy(ctx, tx, marking, hint.Issue, change.Actor)
			if err == nil && stopAt > 0 {
				_, err = records.HoldStopSeq(ctx, tx, hint.Issue, hint.Issue, stopAt)
			}
			if err == nil && change.Parked && slices.Contains(changed, hint.Issue) {
				stoppedBeforeBind, err = store.EndUnstartedOutsideTaskLaunches(ctx, tx, hint.Issue)
			}
		} else if resumeStopped && ownResume && !change.Resumed {
			// A session's todo clears only the stop that session made on that child itself (R35, R36),
			// and only one older than the todo: a late todo leaves a newer stop in the same name.
			changed, err = records.ResumeOwnStop(ctx, tx, hint.Issue, change.Actor, hint.Revision)
		} else if resumeStopped {
			issue, _ := settled.(intake.DispatchIssue)
			// Own-write attribution has settled the fact: only the write a person asked for clears the stop.
			if asked && (!issue.PersonAskedOwnStatus() || issue.Status != "todo") {
				return nil
			}
			var current *record.Issue
			if current, err = records.Issue(ctx, tx, hint.Issue); err != nil || current == nil {
				return err
			}
			holdSeq, refusal := taskTodoStopRelease(*current, issue, asked, existing, laterStop)
			if holdSeq != 0 && current.StopSeq == 0 {
				if _, err = records.HoldStopSeq(ctx, tx, hint.Issue, existing.by, holdSeq); err != nil {
					return err
				}
			}
			if refusal != "" {
				held := current.StoppedBy
				pg.OnCommit(ctx, func() {
					q.work.log.Info(refusal, "issue", hint.Issue, "seq", issue.Seq, "todo", issue.Seq,
						"stopped_by", held, "stop_seq", holdSeq, "later_stop_seq", laterStop)
				})
				return nil
			}
			if snapshotRootHistory && current.Parent == nil && claim.IsTreeRoot(current.Key, current.Tree) {
				if q.work.engine.LeavesTaskRootStatus(*current, issue) {
					return fmt.Errorf("resume %s at Dispatch sequence %d: the root history must be read again", hint.Issue, issue.Seq)
				}
				if issue.HandedOver && (current.Readmittable() || admit.NativeOrdinaryRootAdmission(*current, issue)) {
					readmitGeneration = current.Generation + 1
				}
			}
			changed, err = records.ResumeStopped(ctx, tx, hint.Issue)
			askedResumed = asked && len(changed) != 0
		}
		return err
	})
	// Apply the issue fact in the same transaction as its stop marker so
	// the mirror and admission see the status even after a restart.
	var handlers []intake.Handler
	applyCtx := ctx
	if q.work.admission != nil && admit.NeedsReopenedAncestors(fact, nil) {
		applyCtx = admit.WithReopenDecision(applyCtx, &reopen)
		handlers = append(handlers, taskLifecycleFactWrite(func(ctx context.Context, tx pgx.Tx, settled intake.Fact) error {
			reopen = admit.ReopenDecision{}
			if err := store.LockAdmission(ctx, tx); err != nil {
				return err
			}
			if _, err := tx.Exec(ctx, "update issues set last_dispatch_seq = $2 where key = $1 and last_dispatch_seq < $2",
				hint.Issue, fact.Seq); err != nil {
				return err
			}
			issue, ok := settled.(intake.DispatchIssue)
			if !ok {
				return nil
			}
			var err error
			var stopActor string
			if ownResume && !change.Resumed {
				if _, stopActor, err = records.IssueStop(ctx, tx, issue.Key); err != nil {
					return err
				}
			}
			reopen, err = q.work.admission.PlanReopenedIssue(ctx, tx, issue, func(current record.Issue) bool {
				if !resumeStopped || stop {
					return false
				}
				if ownResume && !change.Resumed {
					return record.SessionStop(change.Actor) && current.StoppedBy == current.Key &&
						stopActor == change.Actor && current.StopSeq < hint.Revision
				}
				_, refusal := taskTodoStopRelease(current, issue, asked, existing, laterStop)
				return refusal == ""
			})
			return err
		}), write, taskLifecycleResultWrite(func(ctx context.Context, tx pgx.Tx, settled intake.Fact) (intake.Result, error) {
			if reopen.Deferred {
				return intake.Result{Unspent: true}, nil
			}
			if reopen.Join != nil {
				return intake.Result{}, q.work.admission.EnterReopenedIssue(ctx, tx, reopen, settled.(intake.DispatchIssue))
			}
			return intake.Result{}, nil
		}))
	} else {
		handlers = append(handlers, write)
	}
	handlers = append(handlers, q.lifecycleHandlers...)
	if stop {
		// The workflow's stop releases the legacy claims of the issues this custody write marked.
		applyCtx = workflow.WithTaskStopMarks(applyCtx, func(key string) bool { return slices.Contains(changed, key) })
		// Its walk reaches the trees beneath the stopped issue through what this walk of Dispatch's
		// children read, so an intermediate this daemon does not record hides none of them. It leaves
		// out each descendant that has already taken this stop from its own notice (stopNotTakenYet):
		// one that has run again since on its own move is new work, which this older stop must not end.
		// This read comes before the apply's transaction; a fence claimed in between keeps its issue
		// among the walk's seeds, as before this read.
		var seeds []string
		if seeds, err = store.ReadOnly(ctx, q.work.pool, "read which descendants took the stop of "+hint.Issue,
			func(ctx context.Context, tx pgx.Tx) ([]string, error) {
				notTaken, spared, err := stopNotTakenYet(ctx, tx, preparedStop.walked, hint.Issue, stopAt)
				return append(notTaken, spared...), err
			}); err != nil {
			return false, err
		}
		applyCtx = record.WithDispatchDescendants(applyCtx, hint.Issue, seeds)
		applyCtx = workflow.WithStopJoinedAfter(applyCtx, hint.Issue, preparedStop.joined)
	} else if resumeStopped {
		applyCtx = workflow.WithClearedStop(ctx, func(key string) bool { return slices.Contains(changed, key) })
	}
	if sessionTodo && snapshot.Parent == nil && q.work.admission != nil {
		applyCtx = q.work.admission.ReadTaskAdmission(applyCtx, []string{fact.Parent})
	}
	source := "dispatch"
	if hint.Event == 0 {
		// A stop taken from a read of current facts has no Dispatch event: it is applied once per
		// issue revision it read.
		source, event = taskStopReadSource, fmt.Sprintf("stop:%s:%d", hint.Issue, hint.Revision)
	}
	after := options.after
	if snapshotRootHistory {
		after = func(ctx context.Context, tx pgx.Tx) error {
			if readmitGeneration != 0 && len(changed) != 0 {
				current, err := records.Issue(ctx, tx, hint.Issue)
				if err != nil {
					return err
				}
				if current == nil || current.StoppedBy != "" || current.Generation != readmitGeneration || current.ReadmittedSeq != fact.Seq {
					return fmt.Errorf("resume %s at Dispatch sequence %d: the Todo did not readmit generation %d", hint.Issue, fact.Seq, readmitGeneration)
				}
			}
			if options.after != nil {
				return options.after(ctx, tx)
			}
			return nil
		}
	}
	if after != nil {
		settle := after
		after = func(ctx context.Context, tx pgx.Tx) error {
			// A folded Todo checks the child's new generation only when this transaction entered it.
			if reopen.Deferred {
				return nil
			}
			return settle(ctx, tx)
		}
	}
	_, err = intake.ApplyFactThen(applyCtx, q.work.pool, source, event, fact, after, handlers...)
	if err != nil {
		if errors.Is(err, errTaskStopOutdated) {
			q.work.log.Info("issue worker: a stop older than the issue's current run leaves that run", "issue", hint.Issue,
				"seq", fact.Seq, "event_id", event)
			return false, nil
		}
		return false, err
	}
	if reopen.Deferred {
		return false, nil
	}
	finish := func(ctx context.Context) error {
		if len(stoppedBeforeBind) != 0 {
			if err := q.work.releaseUnstartedOutsideTasks(ctx, q.client, hint.Issue, stoppedBeforeBind); err != nil {
				return err
			}
		}
		for _, key := range changed {
			sources := resumedSources
			if stop {
				for _, source := range preparedStop.outsideSources[key] {
					q.trackOutsideIssue(source, key)
				}
				sources = q.outsideOfTeam(key)
			}
			for _, source := range sources {
				q.wakeOutsideIssue(source)
			}
			if key != hint.Issue {
				q.wakeLifecycleIssue(ctx, key)
			}
		}
		if stop {
			return q.wakeProvenRunsBeneath(ctx, hint.Issue, hint.Issue, preparedStop.walked...)
		}
		return nil
	}
	if options.finishLater != nil {
		*options.finishLater = append(*options.finishLater, finish)
		return resume || askedResumed, nil
	}
	return resume || askedResumed, finish(ctx)
}

// personMayHaveAskedTodo reads whether the daemon's own todo can be the write a person asked for on
// an issue stopped here: the newest own-write asker below the event names a person for a todo. The
// apply transaction decides from the settled fact; this read keeps the daemon's other own todos off
// the resume path.
func (q *taskIssueQueue) personMayHaveAskedTodo(ctx context.Context, fact intake.DispatchIssue) (bool, error) {
	return store.ReadOnly(ctx, q.work.pool, "read whether a person asked for the daemon's todo", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := q.work.records.Issue(ctx, tx, fact.Key)
		if err != nil || issue == nil || issue.StoppedBy == "" {
			return false, err
		}
		return q.work.personAskedTodo(ctx, tx, fact)
	})
}

// ownTodoReadsHistory reports whether the daemon's own todo of an issue reads the history before it: that
// of a root which Legion holds no verified close of. The log can show one that the record lacks, whoever
// asked for the todo and whether or not the record shows a stop. Only a person's own todo after an
// authorized reopen admits a root after its verified close (intake.ReadTaskReopenRecovery), and the
// daemon's todo is no such todo, so that root's recovery waits for the person's todo. A todo older than
// the one that readmitted a running root starts nothing, so it reads nothing.
func (q *taskIssueQueue) ownTodoReadsHistory(ctx context.Context, todo intake.DispatchIssue) (bool, error) {
	return store.ReadOnly(ctx, q.work.pool, "read whether Legion holds a verified close of the root", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		issue, err := q.work.records.Issue(ctx, tx, todo.Key)
		if err != nil || issue == nil || !claim.IsTreeRoot(issue.Key, issue.Tree) || issue.VerifiedClosedRoot() {
			return false, err
		}
		return issue.StoppedBy != "" || issue.ReadmittedSeq <= todo.Seq, nil
	})
}

// sessionResumesOwnStop reports whether a session's todo on a child clears a stop: only the stop that
// session made on that child itself (R35). It clears no stop that reached the child from above it,
// and none a person, the controller or a read of Dispatch made (R36).
func (q *taskIssueQueue) sessionResumesOwnStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, change intake.TaskIssueLifecycle) (bool, error) {
	if !change.SessionResume || !snapshot.Open || snapshot.Parent == nil {
		return false, nil
	}
	return store.ReadOnly(ctx, q.work.pool, "read the stop a session's todo may clear", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		by, actor, err := q.work.records.IssueStop(ctx, tx, snapshot.Issue)
		return by == snapshot.Issue && actor == change.Actor, err
	})
}

// taskStopReadSource is the source of a stop the daemon took from a read of Dispatch's current facts.
const taskStopReadSource = "dispatch-stop-read"

// taskSnapshotStops reports whether the workflow Dispatch shows stops local work: an open issue at a
// parked status or triage, or without its legion label (R36).
func taskSnapshotStops(snapshot dispatch.WorkflowSnapshot) bool {
	return snapshot.Open && (dispatch.Parked(snapshot.Status) || snapshot.Status == "triage" || !snapshot.Labeled)
}

// recoverTaskStopFromRead takes the stop the current workflow shows for an issue whose notification
// was lost (R53): it reads the issue as Dispatch shows it now, at the workflow's revision, and stops
// the issue and its open descendants as the delivered event would have (recoverTaskStop).
func (q *taskIssueQueue) recoverTaskStopFromRead(ctx context.Context, snapshot dispatch.WorkflowSnapshot, scan *missedStopScan) error {
	local, err := q.recordedForStop(ctx, snapshot.Issue)
	if err != nil || local == nil || !local.Behind(snapshot.Revision) ||
		!dispatch.Parked(snapshot.Status) && snapshot.Status != "triage" && (!local.HandedOver || snapshot.Labeled) {
		return err
	}
	issue, err := q.work.dispatch.IssueRow(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	if issue.Key != snapshot.Issue || issue.LastSeq != snapshot.Revision || issue.Status != snapshot.Status || issue.HandedOver != snapshot.Labeled {
		return fmt.Errorf("Dispatch shows %s at revision %d with status %s, not as its workflow at revision %d with status %s; read it again",
			issue.Key, issue.LastSeq, issue.Status, snapshot.Revision, snapshot.Status)
	}
	_, err = q.recoverTaskStop(ctx, snapshot, intake.ObservedIssue(issue), scan)
	return err
}

// recordedForStop reads the issue a recovered stop would stop: one this project records at work, that
// no stop holds yet. It returns nil for any other.
func (q *taskIssueQueue) recordedForStop(ctx context.Context, key string) (*record.Issue, error) {
	local, err := store.ReadOnly(ctx, q.work.pool, "read the issue before taking its stop from a read", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, key)
	})
	if err != nil || local == nil || local.Project != q.work.dispatchProject || local.StoppedBy != "" || record.OutOfWorkflow(local.Status) {
		return nil, err
	}
	return local, nil
}

// recoverTaskStop stops an issue whose stop Dispatch's current facts show and no delivered event
// applied: a backlog, icebox or triage, or a removed legion label, on an issue the record still has
// at work (R36, R53). Each stored event the record missed is first taken at its own event
// (recoverMissedTaskStop). Where that took a park or a label removal, the read's fact then applies
// once, without a stop (applyReadAfterMissedStops). Otherwise it applies the issue fact read with
// the stop, as applyLifecycle applies the event's, and the stop keeps the actor the workflow names
// for the current status (stopActorOfRead).
func (q *taskIssueQueue) recoverTaskStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue, scan *missedStopScan) (stopped bool, result error) {
	if snapshot.Project != q.work.dispatchProject || fact.Key != snapshot.Issue || fact.Seq != snapshot.Revision || fact.Status != snapshot.Status {
		return false, nil
	}
	// This read goes on where the reconcile's earlier read of the log ended only while the record is
	// as that read found it and that read took no stop. A stop can apply and leave the record as it
	// was (a label removal at a closed status, a stop older than the issue's readmission); a read from
	// the record's cursor takes that stop again and so sets scan.stopped, as a new scan does.
	start := fromScanEndIfUnchanged
	if scan.stopped {
		start = fromCursor
	}
	defer func() {
		if result != nil {
			q.oweWaitingNotices(intake.IssueHint{Issue: snapshot.Issue, Revision: snapshot.Revision}, scan.waiting)
			scan.waiting = nil
		}
	}()
	scan.took, scan.stopped = false, false
	missed := q.recoverMissedTaskStop(ctx, snapshot, snapshot.Revision, 0, scan, start)
	if missed != nil {
		root, err := q.recordedForStop(ctx, snapshot.Issue)
		if err != nil || root == nil || !snapshot.Open || !linkedRootPastLog(root, missed) {
			return false, missed
		}
	}
	if scan.stopped && snapshot.Open {
		if err := q.applyReadAfterMissedStops(ctx, snapshot, fact); err != nil {
			return true, err
		}
		return true, q.retryWaitingNotices(ctx, scan)
	}
	local, err := q.recordedForStop(ctx, snapshot.Issue)
	if err != nil || local == nil || !local.Behind(fact.Seq) {
		return false, err
	}
	change := intake.TaskIssueLifecycle{Parked: dispatch.Parked(snapshot.Status) || snapshot.Status == "triage",
		RemovedLabel: local.HandedOver && !snapshot.Labeled && !fact.HandedOver}
	if !taskLifecycleStops(snapshot, change) {
		return false, nil
	}
	change.Actor = record.StopActorDispatch
	if change.Parked {
		change.Actor = stopActorOfRead(snapshot, *local)
	}
	hint := intake.IssueHint{Issue: snapshot.Issue, Revision: fact.Seq, Kind: "issue.updated", Lifecycle: true}
	// The read is Dispatch's issue at the workflow's revision, applied as that revision's fact: an
	// observed view of a recorded issue applies nothing (intake.settleObserved).
	fact.Observed, fact.Delivered = false, nil
	if snapshot.Parent == nil && snapshot.Open {
		if err := q.catchUpRootOwnWrite(ctx, snapshot, fact); err != nil {
			return false, err
		}
		history, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, fact.Seq)
		if err != nil {
			return false, err
		}
		fact.TaskRootHistory = history
	}
	if q.work.log != nil {
		q.work.log.Info("workflow: took a stop from Dispatch's current facts, which no delivered event applied",
			"issue", snapshot.Issue, "revision", fact.Seq, "status", snapshot.Status, "labeled", snapshot.Labeled, "actor", change.Actor)
	}
	if _, err := q.applyTaskLifecycle(ctx, snapshot, hint, change, fact, false); err != nil {
		return false, err
	}
	return true, q.retryWaitingNotices(ctx, scan)
}

func (q *taskIssueQueue) applyReadAfterMissedStops(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue) error {
	local, err := q.readTaskIssue(ctx, "read the issue after taking the stops a read found", snapshot.Issue)
	if err != nil || local == nil || !local.Behind(fact.Seq) || local.StoppedBy == "" && !record.OutOfWorkflow(local.Status) {
		return err
	}
	fact.Observed, fact.Delivered = false, nil
	if err := q.catchUpRootOwnWrite(ctx, snapshot, fact); err != nil {
		return err
	}
	if snapshot.Parent == nil {
		history, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, fact.Seq)
		if err != nil {
			return err
		}
		fact.TaskRootHistory = history
	}
	_, err = intake.ApplyFact(ctx, q.work.pool, taskStopReadSource, fmt.Sprintf("read:%s:%d", fact.Key, fact.Seq), fact, q.lifecycleHandlers...)
	return err
}

// stopActorOfRead names who made a stop taken from a read. The workflow names who set the current
// status, a current fact (R53), when it names a move this record has not seen; the stop keeps that
// actor, as the delivered event's stop would. Otherwise the read does not say who made the move, and
// the stop keeps record.StopActorDispatch, which no session can clear: a lost notification must not
// weaken a person's or the controller's stop (R35, R36).
func stopActorOfRead(snapshot dispatch.WorkflowSnapshot, local record.Issue) string {
	if snapshot.People == nil {
		return record.StopActorDispatch
	}
	status := snapshot.People.Status
	source := status.Changed
	if status.Value != snapshot.Status || status.IssueRevision != snapshot.Revision || source == nil ||
		source.Sequence <= local.LastDispatchSeq || source.Sequence > snapshot.Revision {
		return record.StopActorDispatch
	}
	controller := status.WriterRole != nil && *status.WriterRole == record.StopActorController
	return record.StopActorOf(source.Actor.Kind, source.Actor.ID, controller)
}

func taskTodoStopRelease(current record.Issue, issue intake.DispatchIssue, asked bool, existing provenHold, laterStop int64) (int64, string) {
	if asked && (!issue.PersonAskedOwnStatus() || issue.Status != "todo" || current.VerifiedClosedRoot() && !issue.TaskBound) {
		return 0, todoVerifiedCloseLine
	}
	if !workflow.TodoMoveClearsStop(current, issue) {
		return 0, todoNotMoveLine
	}
	if current.StopSeq == 0 && existing.seq > 0 && existing.seq < issue.Seq && current.StoppedBy == existing.by {
		current.StopSeq = existing.seq
	}
	if !current.TodoClearsHold(issue.Seq) {
		return current.StopSeq, todoBeforeHoldLine
	}
	if laterStop > issue.Seq && current.StoppedBy == current.Key && claim.IsTreeRoot(current.Key, current.Tree) {
		return current.StopSeq, todoStoppedAgainLine
	}
	return current.StopSeq, ""
}

type taskLifecycleResultWrite func(context.Context, pgx.Tx, intake.Fact) (intake.Result, error)

func (fn taskLifecycleResultWrite) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return fn(ctx, tx, fact)
}

type taskLifecycleWrite func(context.Context, pgx.Tx) error

func (fn taskLifecycleWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, fn(ctx, tx)
}

// taskLifecycleFactWrite is a custody write that reads the fact as the apply transaction settled it,
// after own-write attribution.
type taskLifecycleFactWrite func(context.Context, pgx.Tx, intake.Fact) error

func (fn taskLifecycleFactWrite) Apply(ctx context.Context, tx pgx.Tx, fact intake.Fact) (intake.Result, error) {
	return intake.Result{}, fn(ctx, tx, fact)
}

func (q *taskIssueQueue) outsideSourcesForTeam(ctx context.Context, issue string) ([]string, error) {
	sources := q.outsideOfTeam(issue)
	if q.work.bootStore == nil {
		return sources, nil
	}
	saved, err := q.work.bootStore.OutsideTaskSources(ctx, issue)
	if err != nil {
		return nil, err
	}
	sources = append(sources, saved...)
	slices.Sort(sources)
	return slices.Compact(sources), nil
}

func readOutsideTaskSnapshot(ctx context.Context, read func(context.Context, string) (dispatch.WorkflowSnapshot, error), issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := read(ctx, issue)
	if err != nil {
		return dispatch.WorkflowSnapshot{}, err
	}
	if snapshot.Issue != issue || !claim.KeyOfProject(snapshot.Project, issue) {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("received workflow %s from project %s for outside issue %s", snapshot.Issue, snapshot.Project, issue)
	}
	return snapshot, nil
}

func (w *workflowRuntime) clearedOutsideTakes(ctx context.Context, client dispatch.TaskPlanClient, issue, team string) ([]string, error) {
	takes, err := w.bootStore.RecordedOutsideTakesBeforeLaunch(ctx, issue, team)
	if err != nil {
		return nil, err
	}
	bySource := make(map[string][]dispatch.WorkflowTaskSlot)
	var cleared []string
	for _, take := range takes {
		slots, read := bySource[take.Issue]
		if !read {
			source, err := readOutsideTaskSnapshot(ctx, client.WorkflowSnapshot, take.Issue)
			if err != nil {
				return cleared, err
			}
			slots = taskSlots(source)
			bySource[take.Issue] = slots
		}
		if !slices.ContainsFunc(slots, func(slot dispatch.WorkflowTaskSlot) bool {
			return slot.Key == take.Task && slot.Attempt == take.Attempt && !slot.Cancelled
		}) {
			cleared = append(cleared, take.RequestID)
		} else if w.taskIssues != nil {
			w.taskIssues.trackOutsideIssue(take.Issue, issue)
		}
	}
	return cleared, nil
}

var errStopReleasePending = errors.New("waits for its task custody to be released")

func (q *taskIssueQueue) releaseBeforeResume(ctx context.Context, snapshot dispatch.WorkflowSnapshot, err error) error {
	if errors.Is(err, errStopReleasePending) {
		return errors.Join(err, q.apply(ctx, snapshot))
	}
	return err
}

func (q *taskIssueQueue) requireStopRelease(ctx context.Context, snapshot dispatch.WorkflowSnapshot, event string) ([]string, error) {
	team, err := store.ReadOnly(ctx, q.work.pool, "read local custody affected by the stop", func(ctx context.Context, tx pgx.Tx) (string, error) {
		var team string
		err := tx.QueryRow(ctx, `
			select c.team_run::text from issues i
			join task_issue_custody c on c.issue = i.key
			where i.key = $1 and i.stopped_by <> ''
			  and not exists (select 1 from processed_events where source = 'dispatch' and event_id = $2)`,
			snapshot.Issue, event).Scan(&team)
		if errors.Is(err, pgx.ErrNoRows) {
			return "", nil
		}
		return team, err
	})
	if err != nil || team == "" {
		return nil, err
	}
	waiting, err := q.stopGrantWait(ctx, snapshot, snapshot.Tasks, team)
	if err != nil {
		return nil, err
	}
	pending := waiting != ""
	if pending {
		q.wakeLifecycleIssue(ctx, snapshot.Issue)
	}
	sources := q.outsideOfTeam(snapshot.Issue)
	if q.work.bootStore != nil {
		sources, err = q.work.bootStore.UnreleasedOutsideTaskSources(ctx, snapshot.Issue, team)
		if err != nil {
			return nil, err
		}
	}
	for _, key := range sources {
		foreign, err := readOutsideTaskSnapshot(ctx, q.client.WorkflowSnapshot, key)
		if err != nil {
			return nil, err
		}
		if q.work.bootStore != nil {
			if err := q.work.bootStore.RememberOutsideTaskGrants(ctx, outsideTaskGrantsIn(q.work.dispatchProject, foreign)); err != nil {
				return nil, err
			}
		}
		// The foreign slot retains its grant until Open, even after the process ends.
		held := slices.ContainsFunc(taskSlots(foreign), func(slot dispatch.WorkflowTaskSlot) bool {
			return !slot.Cancelled && slot.Attempt != "" && slot.TeamRun == team
		})
		if held {
			pending = true
			q.trackOutsideIssue(key, snapshot.Issue)
			q.wakeOutsideIssue(key)
		}
	}
	if waiting != "" {
		return nil, fmt.Errorf("resume of %s %w: %s", snapshot.Issue, errStopReleasePending, waiting)
	}
	if pending {
		return nil, fmt.Errorf("resume of %s waits for its task custody to be released", snapshot.Issue)
	}
	return sources, nil
}

func (q *taskIssueQueue) stopGrantWait(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slots []dispatch.WorkflowTaskSlot, team string) (string, error) {
	for _, slot := range slots {
		if slot.Cancelled || slot.Attempt == "" || slot.TeamRun != team {
			continue
		}
		if slot.ClosedAt == nil {
			return fmt.Sprintf("task %s is not closed", slot.Key), nil
		}
		waiting, err := q.work.closedTaskGrantWait(ctx, snapshot, slot)
		if err != nil || waiting != "" {
			return waiting, err
		}
	}
	return "", nil
}

func (q *taskIssueQueue) wakeLifecycleIssue(ctx context.Context, issue string) {
	read := intake.IssueHint{Issue: issue, Reload: true}
	life := q.life
	if life == nil {
		life = ctx
	}
	if !q.offer(ctx, read, q.retryAfter(life, read)) && life.Err() == nil {
		q.deferRead(read)
	}
}

// lifecycleIssues names the stop targets of source and every same-project descendant its walk of
// Dispatch's children read. The targets are each descendant Dispatch shows in the workflow, and
// source itself where marksSource is set. The managing parent's park spares its child (R35: that
// parent may resume the child it parked) while its stop holds the open issues beneath it (R36). The
// walk passes through a closed descendant, and through one parked outside the workflow (backlog,
// icebox or triage), to reach the open ones beneath it, as the local walk and Dispatch's fan-out do,
// but marks neither: a closed child has nothing a stop holds, and a mark on it would refuse its
// managing architect's rerun of it (CHILD_STOPPED); a parked one keeps its state and any earlier
// stop, since a new mark would change how it can resume.
func (q *taskIssueQueue) lifecycleIssues(ctx context.Context, source string, marksSource bool, move int64) (targets, walked, joined []string, err error) {
	recorded, err := store.ReadOnly(ctx, q.work.pool, "read the issues this daemon records beneath "+source,
		func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return recordedBeneath(ctx, tx, q.work.dispatchProject, source)
		})
	if err != nil {
		return nil, nil, nil, err
	}
	return workflow.StopWalk(ctx, q.work.dispatch, q.work.dispatchProject, source, marksSource, move, recorded...)
}

// stopNotTakenYet drops from the targets of source's stop at seq, the sequence of source's own move,
// each descendant that has already taken that stop, or a newer one of source: its stop fence for
// source (record.ClaimStopSeen, claimed where the issue.stopped notice of the stop applied) stands at
// seq or later. The producer puts that same sequence on each notice as by_seq. A descendant that
// took the stop from its notice and has run again since on its own authorized move is new work, so
// source's move arriving after it must not mark it. This only reads the fence: the workflow's stop
// in the same transaction may still claim it. source itself is never fenced: its own move marks it.
func stopNotTakenYet(ctx context.Context, tx pgx.Tx, targets []string, source string, seq int64) (marking, spared []string, err error) {
	records := record.NewStore()
	marking = make([]string, 0, len(targets))
	for _, key := range targets {
		if key != source {
			issue, err := records.Issue(ctx, tx, key)
			if err != nil {
				return nil, nil, err
			}
			if issue != nil && issue.Readmitted() != nil {
				spared = append(spared, key)
				continue
			}
			if seq > 0 {
				seen, err := records.StopsSeen(ctx, tx, key)
				if err != nil {
					return nil, nil, err
				}
				if took, found := seen[source]; found && took.BySeq >= seq {
					continue
				}
			}
		}
		marking = append(marking, key)
	}
	return marking, spared, nil
}

func (q *taskIssueQueue) wakeProvenRunsBeneath(ctx context.Context, key, source string, walked ...string) error {
	beneath, err := q.recordedBeneath(ctx, key)
	if err != nil {
		return err
	}
	beneath = append(beneath, walked...)
	slices.Sort(beneath)
	for _, member := range slices.Compact(beneath) {
		issue, err := q.readTaskIssue(ctx, "read whether a run beneath a stop began on its own proven move", member)
		if err != nil {
			return err
		}
		if issue != nil && issue.Readmitted() != nil && issue.StoppedBy != source {
			q.wakeLifecycleIssue(ctx, member)
		}
	}
	return nil
}

func (q *taskIssueQueue) wakeUnheldBeneath(ctx context.Context, key, source string) error {
	beneath, err := q.recordedBeneath(ctx, key)
	if err != nil {
		return err
	}
	for _, member := range beneath {
		if member == key {
			continue
		}
		issue, err := q.readTaskIssue(ctx, "read whether a stop holds an issue beneath a stop notice's recipient", member)
		if err != nil {
			return err
		}
		if issue != nil && (issue.StoppedBy != source || source == record.HiddenAncestor) {
			q.wakeLifecycleIssue(ctx, member)
		}
	}
	return nil
}

func (q *taskIssueQueue) requestRoster() {
	select {
	case q.roster <- struct{}{}:
	default:
	}
}

func (q *taskIssueQueue) runRoster(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-q.roster:
		}
		q.mu.Lock()
		q.retryRoster = false
		pass := q.beginBootPassLocked()
		q.mu.Unlock()
		err := errors.Join(q.work.recoverReleaseEnd(ctx), q.readRoster(ctx))
		q.endBootPass(ctx, pass, err)
		if err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not reconcile the task issue roster", "project", q.work.dispatchProject, "error", err)
			q.mu.Lock()
			q.retryRoster = true
			q.mu.Unlock()
			wake(q.work.issueReconcileWake)
		}
	}
}

// rosterPass is the boot's first roster pass: the boot it marks, and the reconciles it offered.
type rosterPass struct {
	boot    int64
	offered sync.WaitGroup
	failed  atomic.Int64
}

const bootPassLine = "legion workflow boot finished its first task roster pass"

// bootPassEvent is the processed event that marks the end of a boot's first roster pass: every issue
// the pass offered has had its reconcile, its task import among them.
func bootPassEvent(project string, boot int64) string {
	return fmt.Sprintf("boot-pass:%s:%d", project, boot)
}

func (q *taskIssueQueue) beginBootPassLocked() *rosterPass {
	if q.bootPass == 0 {
		return nil
	}
	q.pass = &rosterPass{boot: q.bootPass}
	return q.pass
}

// endBootPass marks the boot's first roster pass once each reconcile it offered has ended. A pass
// whose roster read failed leaves the mark to the next pass.
func (q *taskIssueQueue) endBootPass(ctx context.Context, pass *rosterPass, err error) {
	if pass == nil {
		return
	}
	q.mu.Lock()
	q.pass = nil
	if err == nil {
		q.bootPass = 0
	}
	q.mu.Unlock()
	if err != nil {
		return
	}
	go func() {
		ctx := pg.Worker(ctx, pg.ClassSupervise)
		pass.offered.Wait()
		if ctx.Err() != nil {
			return
		}
		if err := q.markBootPass(ctx, pass); err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not mark the end of the boot's first task roster pass", "project", q.work.dispatchProject,
				"boot", pass.boot, "error", err)
		}
	}()
}

func (q *taskIssueQueue) markBootPass(ctx context.Context, pass *rosterPass) error {
	event := bootPassEvent(q.work.dispatchProject, pass.boot)
	if err := store.Transact(ctx, q.work.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ('daemon', $1) on conflict do nothing`, event)
		return err
	}); err != nil {
		return err
	}
	q.work.log.Info(bootPassLine, "project", q.work.dispatchProject, "boot", pass.boot, "event", event, "failedReconciles", pass.failed.Load())
	return nil
}

// countInPass counts a reconcile that the boot's first roster pass offers. The returned func ends it,
// once, with the reconcile's error.
func (q *taskIssueQueue) countInPass() func(error) {
	q.mu.Lock()
	pass := q.pass
	if pass != nil {
		pass.offered.Add(1)
	}
	q.mu.Unlock()
	if pass == nil {
		return func(error) {}
	}
	var once sync.Once
	return func(err error) {
		once.Do(func() {
			if err != nil {
				pass.failed.Add(1)
			}
			pass.offered.Done()
		})
	}
}

func (q *taskIssueQueue) owesRetry() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return q.retryRoster || len(q.retryReads) != 0 || len(q.retryReplays) != 0 || len(q.retryAdmissions) != 0
}

func (q *taskIssueQueue) retry(ctx context.Context) {
	q.mu.Lock()
	roster, reads, replays := q.retryRoster, q.retryReads, q.retryReplays
	q.retryRoster, q.retryReads, q.retryReplays = false, nil, nil
	q.mu.Unlock()
	if roster {
		q.requestRoster()
	}
	for issue, revision := range reads {
		hint := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
		if !q.offer(ctx, hint, q.retryAfter(ctx, hint)) && ctx.Err() == nil {
			q.deferRead(hint)
		}
	}
	for _, replay := range replays {
		if replay.ordered {
			q.offerListedStatusReplay(ctx, replay)
			continue
		}
		q.work.offerListedEvents(ctx, replay.events, replay.listed, func(rest []intake.IssueHint) { q.deferReplay(rest, replay.listed) })
	}
	var now time.Time
	if q.work.now != nil {
		now = q.work.now()
	}
	q.retryAdmissionReads(now, true)
}

func (q *taskIssueQueue) nextAdmissionRetry() time.Time {
	q.mu.Lock()
	defer q.mu.Unlock()
	var next time.Time
	for _, at := range q.retryAdmissions {
		if !at.IsZero() && (next.IsZero() || at.Before(next)) {
			next = at
		}
	}
	return next
}

func (q *taskIssueQueue) retryAdmissionReads(now time.Time, includeUndated bool) {
	q.mu.Lock()
	var ready []string
	for issue, at := range q.retryAdmissions {
		if at.IsZero() && includeUndated || isDue(at, now) {
			ready = append(ready, issue)
			delete(q.retryAdmissions, issue)
		}
	}
	q.mu.Unlock()
	for _, issue := range ready {
		q.work.wakeIssueReconcile(issue)
	}
}

// retryNow reads one issue whose retry is owed, before the timer of all owed reads.
func (q *taskIssueQueue) retryNow(issue string) {
	q.mu.Lock()
	revision, owed := q.retryReads[issue]
	delete(q.retryReads, issue)
	q.mu.Unlock()
	hint := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
	if owed && !q.offer(q.life, hint, q.retryAfter(q.life, hint)) {
		q.deferRead(hint)
	}
}

// retryTold reads what is owed for an agent whose launcher told its state. The agents of a team also do tasks of other
// issues, and their tokens name the issue of the team.
func (q *taskIssueQueue) retryTold(issue string) {
	q.retryNow(issue)
	for _, source := range q.outsideOfTeam(issue) {
		q.retryNow(source)
	}
}

// readSoon owes a read of the issue and makes it after formerAgentRetry, also when more than one asks.
// The timer of all owed reads grows to ten minutes.
func (q *taskIssueQueue) readSoon(hint intake.IssueHint) {
	q.deferRead(hint)
	if _, set := q.soon.LoadOrStore(hint.Issue, true); set {
		return
	}
	time.AfterFunc(formerAgentRetry, func() {
		q.soon.Delete(hint.Issue)
		q.retryNow(hint.Issue)
	})
}

func (q *taskIssueQueue) retryAfter(ctx context.Context, hint intake.IssueHint) func(error) {
	return func(err error) {
		if err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not reconcile a task issue", "issue", hint.Issue, "error", err)
			q.deferRead(hint)
		}
	}
}

func (q *taskIssueQueue) deferRead(hint intake.IssueHint) {
	q.mu.Lock()
	if q.retryReads == nil {
		q.retryReads = make(map[string]int64)
	}
	q.retryReads[hint.Issue] = max(q.retryReads[hint.Issue], hint.Revision)
	q.mu.Unlock()
	wake(q.work.issueReconcileWake)
}

func (q *taskIssueQueue) deferReplay(events []intake.IssueHint, listed intake.IssueHint) {
	q.deferListedReplay(listedReplay{events: events, listed: listed})
}

func (q *taskIssueQueue) deferListedReplay(next listedReplay) {
	if len(next.events) == 0 {
		return
	}
	q.mu.Lock()
	owed := slices.IndexFunc(q.retryReplays, func(replay listedReplay) bool {
		return replay.ordered == next.ordered && replay.listed.Issue == next.listed.Issue && replay.events[0].Event == next.events[0].Event
	})
	switch {
	case owed < 0:
		q.retryReplays = append(q.retryReplays, next)
	default:
		replay := &q.retryReplays[owed]
		if len(next.events) > len(replay.events) {
			replay.events = next.events
		}
		if next.listed.Revision > replay.listed.Revision {
			replay.listed = next.listed
		}
	}
	q.mu.Unlock()
	wake(q.work.issueReconcileWake)
}

func (q *taskIssueQueue) holdListingDuringStatusReplay(issue string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	_, replaying := q.statusReplayRelists[issue]
	if replaying {
		q.statusReplayRelists[issue] = true
	}
	return replaying
}

func (q *taskIssueQueue) startListedStatusReplay(ctx context.Context, replay listedReplay) {
	q.mu.Lock()
	if _, replaying := q.statusReplayRelists[replay.listed.Issue]; replaying {
		q.statusReplayRelists[replay.listed.Issue] = true
		q.mu.Unlock()
		return
	}
	if q.statusReplayRelists == nil {
		q.statusReplayRelists = make(map[string]bool)
	}
	q.statusReplayRelists[replay.listed.Issue] = false
	q.mu.Unlock()
	q.offerListedStatusReplay(ctx, replay)
}

func (q *taskIssueQueue) offerListedStatusReplay(ctx context.Context, replay listedReplay) {
	if q.life != nil {
		ctx = q.life
	}
	hint := replay.listed
	hint.Reload = false
	if !q.offerWork(ctx, hint, nil, &replay, func(err error) {
		if err != nil && ctx.Err() == nil {
			q.work.log.Warn("could not replay the listed status history", "issue", hint.Issue, "error", err)
			q.deferListedReplay(replay)
		}
	}) && ctx.Err() == nil {
		q.deferListedReplay(replay)
	}
}

// applyListedStatusReplay applies the listed status history one event at a time. Each event but the
// last takes only the stops stored up to it, so a later stop cannot pass an earlier move. The last
// event applies as its own notification does and takes each stop stored after it, also after the
// listed revision. The next listing decides what the worker did not take, including when a gap
// prevented the worker from replaying the whole history.
func (q *taskIssueQueue) applyListedStatusReplay(ctx context.Context, replay *listedReplay) error {
	issue := replay.listed.Issue
	relistNeeded := false
	for len(replay.events) > 0 {
		hint := replay.events[0]
		stopThrough := hint.Revision
		if len(replay.events) == 1 {
			stopThrough = 0
		}
		if err := q.reconcileWithStopLimit(ctx, hint, stopThrough); err != nil {
			if ctx.Err() == nil && errors.Is(err, intake.ErrTaskLogUnusable) {
				q.work.log.Warn("the listed status history cannot be replayed, read the issue again",
					"issue", issue, "event", hint.Event, "revision", hint.Revision, "error", err)
				relistNeeded = true
				break
			}
			return fmt.Errorf("replay status event %d at revision %d: %w", hint.Event, hint.Revision, err)
		}
		if len(replay.events) == 1 {
			// Keep the last event queued if the cursor read fails. Reapplying that event is safe.
			current, err := q.work.recordOf(ctx, issue)
			if err != nil {
				return fmt.Errorf("read %s after replaying its listed status history: %w", issue, err)
			}
			relistNeeded = current != nil && current.Behind(replay.listed.Revision)
		}
		replay.events = replay.events[1:]
	}
	q.mu.Lock()
	relist := q.statusReplayRelists[issue]
	delete(q.statusReplayRelists, issue)
	if q.statusReplayed == nil {
		q.statusReplayed = make(map[string]int64)
	}
	q.statusReplayed[issue] = max(q.statusReplayed[issue], replay.listed.Revision)
	q.mu.Unlock()
	if relist || relistNeeded {
		q.work.wakeIssueReconcile(issue)
	}
	return nil
}

// statusReplayedThrough reports whether the worker has tried to replay the listed status history of
// issue through revision. The listing at that revision decides the todo itself if the worker
// finished or Dispatch could not supply a complete history.
func (q *taskIssueQueue) statusReplayedThrough(issue string, revision int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	through, replayed := q.statusReplayed[issue]
	return replayed && through >= revision
}

func (q *taskIssueQueue) deferAdmissionRead(issue string) {
	q.deferAdmissionReadUntil(issue, time.Time{})
}

func (q *taskIssueQueue) deferAdmissionReadUntil(issue string, at time.Time) {
	q.mu.Lock()
	if q.retryAdmissions == nil {
		q.retryAdmissions = make(map[string]time.Time)
	}
	if prior, exists := q.retryAdmissions[issue]; !exists || at.After(prior) {
		q.retryAdmissions[issue] = at
	}
	q.mu.Unlock()
	wake(q.work.issueReconcileWake)
}

func (q *taskIssueQueue) deferReads(hint intake.IssueHint, err error) {
	q.deferRead(hint)
	if err != nil {
		q.deferAdmissionRead(hint.Issue)
	}
}

func (q *taskIssueQueue) readRoster(ctx context.Context) error {
	listed, err := q.work.dispatch.ListIssues(ctx, q.work.dispatchProject, nil)
	if err != nil {
		return err
	}
	var orderErr error
	if q.work.admission != nil {
		orderErr = q.work.readRankOrder(ctx)
	}
	kept := make(map[string]int64, len(listed))
	for _, issue := range listed {
		if issue.HandedOver && issue.Status != "done" && !dispatch.Parked(issue.Status) {
			kept[issue.Key] = issue.LastSeq
		}
	}
	if q.retained != nil {
		retained, err := q.retained(ctx, q.work.dispatchProject)
		if err != nil {
			return err
		}
		for _, key := range retained {
			if _, exists := kept[key]; !exists {
				listed = append(listed, dispatch.IssueSummary{Key: key})
				kept[key] = 0
			}
		}
	}
	if q.work.bootStore != nil {
		pending, err := store.OutstandingOutsideTasks(ctx, q.work.pool, q.work.dispatchProject, "")
		if err != nil {
			return err
		}
		for _, take := range pending {
			q.trackOutsideIssue(take.Source, take.Team)
		}
		returns, err := q.work.pendingTaskReturns(ctx, "")
		if err != nil {
			return err
		}
		for _, take := range returns {
			if _, exists := kept[take.Issue]; !exists {
				listed = append(listed, dispatch.IssueSummary{Key: take.Issue})
				kept[take.Issue] = 0
			}
		}
	}
	grants, err := q.outsideGrants(ctx)
	for _, grant := range grants {
		q.trackOutsideIssue(grant.Issue, grant.TeamIssue)
		if _, exists := kept[grant.Issue]; !exists {
			listed = append(listed, dispatch.IssueSummary{Key: grant.Issue})
		}
		kept[grant.Issue] = max(kept[grant.Issue], grant.Revision)
	}
	for _, issue := range listed {
		revision, found := kept[issue.Key]
		if !found {
			continue
		}
		delete(kept, issue.Key)
		q.offerRosterIssue(ctx, issue.Key, revision)
	}
	return errors.Join(ctx.Err(), err, orderErr)
}

func (q *taskIssueQueue) outsideGrants(ctx context.Context) ([]dispatch.OutsideTaskGrant, error) {
	if q.work.bootStore == nil {
		return nil, nil
	}
	grants, err := q.client.OutsideTaskGrants(ctx, q.work.dispatchProject)
	if dispatch.Missing(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	known := make([]store.OutsideTaskGrant, 0, len(grants))
	for _, grant := range grants {
		known = append(known, store.OutsideTaskGrant{Issue: grant.Issue, Task: grant.Task,
			Attempt: grant.Attempt, Team: grant.TeamIssue, TeamRun: grant.TeamRun})
	}
	if err := q.work.bootStore.RememberOutsideTaskGrants(ctx, known); err != nil {
		return nil, err
	}
	return grants, nil
}

func (q *taskIssueQueue) discoverOutsideGrants(ctx context.Context, team string) error {
	grants, err := q.outsideGrants(ctx)
	if err != nil {
		return err
	}
	sources := make(map[string]int64)
	for _, grant := range grants {
		if grant.TeamIssue == team {
			q.trackOutsideIssue(grant.Issue, team)
			sources[grant.Issue] = max(sources[grant.Issue], grant.Revision)
		}
	}
	life := q.life
	if life == nil {
		life = ctx
	}
	for issue, revision := range sources {
		q.offerRosterIssue(life, issue, revision)
	}
	return ctx.Err()
}

func (q *taskIssueQueue) offerRosterIssue(ctx context.Context, issue string, revision int64) {
	hint := intake.IssueHint{Issue: issue, Revision: revision, Reload: true}
	complete, counted := q.retryAfter(ctx, hint), q.countInPass()
	if !q.offer(ctx, hint, func(err error) { complete(err); counted(err) }) {
		counted(errTaskRosterOfferRefused)
		if ctx.Err() == nil {
			q.deferRead(hint)
		}
	}
}

var errTaskRosterOfferRefused = errors.New("the reconcile queue held two reconciles of the issue")

func (q *taskIssueQueue) reconciles(issue string) bool {
	return claim.KeyOfProject(q.work.dispatchProject, issue) || q.tracksOutsideIssue(issue)
}

func (q *taskIssueQueue) enqueue(ctx context.Context, hint intake.IssueHint, complete func(error)) error {
	if !q.reconciles(hint.Issue) {
		return fmt.Errorf("cannot reconcile issue %q for project %s", hint.Issue, q.work.dispatchProject)
	}
	var stopped <-chan struct{}
	if q.life != nil {
		stopped = q.life.Done()
	}
	for ctx.Err() == nil {
		q.mu.Lock()
		room := q.room
		q.mu.Unlock()
		if q.offer(ctx, hint, complete) {
			return nil
		}
		select {
		case <-ctx.Done():
		case <-room:
		case <-stopped:
			return q.life.Err()
		}
	}
	return ctx.Err()
}

func (w *workflowRuntime) wakeTaskIssue(ctx context.Context, issue string, passed func()) error {
	hint := intake.IssueHint{Issue: issue, Reload: true}
	retry := w.taskIssues.retryAfter(w.life, hint)
	err := w.taskIssues.enqueue(ctx, hint, func(err error) {
		retry(err)
		passed()
	})
	if err != nil {
		passed()
	}
	return err
}

func (w *workflowRuntime) readAffectedTaskIssue(ctx context.Context, issue string) error {
	applied := make(chan error, 1)
	if err := w.taskIssues.enqueue(ctx, intake.IssueHint{Issue: issue, Reload: true}, func(err error) {
		applied <- err
	}); err != nil {
		return err
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case err := <-applied:
		return err
	}
}

type taskIssueFacts struct {
	admitted        bool
	generation      int64
	stoppedBy       string
	releasedForWait bool
	verifiedClose   bool
	group           string
	keptPlans       []string
	passingOver     []string
	// retroWorkers holds, for an issue Dispatch shows done, the own tasks of the issue whose current launch ran
	// the agent of an open retro after the close, with that agent's claim (closedTaskRetroWorkers).
	retroWorkers map[string]claim.Token
}

// readTaskIssueFacts reads the local facts a task pass over snapshot decides on (taskGraphInputs, then
// taskgraph.Decide): the issue's admission and stop source and, unless a stop holds the issue, the agents of its
// open retros after the close (closedTaskRetroWorkers). Each pass that decides an issue's slots reads them here, so
// that every such pass keeps the same slots.
func (w *workflowRuntime) readTaskIssueFacts(ctx context.Context, snapshot dispatch.WorkflowSnapshot, team string) (taskIssueFacts, error) {
	local, err := w.readLocalTaskIssueFacts(ctx, snapshot.Issue)
	if err != nil || local.stoppedBy != "" {
		return local, err
	}
	local.retroWorkers, err = w.closedTaskRetroWorkers(ctx, snapshot, team)
	return local, err
}

func (w *workflowRuntime) applyTaskSnapshot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, plans dispatch.TaskPlanClient, defaults []taskgraph.Role) (result error) {
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		return err
	}
	var starts *pausedTaskStarts
	if w.pauses != nil {
		if held, paused := w.pauses.service.Paused(); paused {
			starts = &pausedTaskStarts{}
			defer func() { result = starts.record(ctx, w, held, snapshot.Issue, result) }()
		}
	}
	snapshot, waitsErr := w.endTaskWaits(ctx, snapshot)
	outsideErr := errors.Join(waitsErr, w.applyOutsideTasks(ctx, snapshot, plans, starts))
	if snapshot.Project != w.dispatchProject {
		starts.examinedAll()
		return errors.Join(outsideErr, w.scheduleTaskWaits(ctx, snapshot, ""))
	}
	if err := w.closeDelivered(ctx, snapshot); err != nil {
		return err
	}
	outsideErr = errors.Join(outsideErr, w.tellTaskCheckFailures(ctx, snapshot))
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	if err := w.scheduleTaskWaits(ctx, snapshot, team); err != nil {
		return err
	}
	if err := w.reconcilePersonWaits(ctx, snapshot); err != nil {
		return err
	}
	local, err := w.readTaskIssueFacts(ctx, snapshot, team)
	if err != nil {
		return err
	}
	managed := snapshot.Labeled || snapshot.Parent != nil
	waitingForAdmission := !local.admitted && (snapshot.Admission.Eligible || snapshot.Status == "todo" && managed)
	admittedWithBlockers := local.admitted && snapshot.Open && !snapshot.Admission.Eligible
	if local.stoppedBy == "" && local.admitted && snapshot.Open && snapshot.Admission.Eligible && !snapshot.PositionalPlan() {
		blockers, err := store.ReadOnly(ctx, w.pool, "read the admitted task's visible blockers", func(ctx context.Context, tx pgx.Tx) (record.VisibleBlockers, error) {
			return w.records.VisibleBlockersForIssue(ctx, tx, w.dispatchProject, snapshot.Issue)
		})
		if err != nil {
			outsideErr = errors.Join(outsideErr, err)
		} else {
			admittedWithBlockers = blockers.Revision < snapshot.Revision && len(blockers.Keys) != 0
		}
	}
	if local.stoppedBy == "" && (waitingForAdmission || admittedWithBlockers) {
		w.wakeIssueReconcile(snapshot.Issue)
	}
	facts, slots, waitingOn := taskGraphInputs(snapshot, local, team, w.clockNow())
	taken, err := w.readTakenPodPlaces(ctx, snapshot)
	if err != nil {
		return err
	}
	w.expectPlanAgents(snapshot, taken)
	if w.admission != nil && facts.Runnable && waitingOn != "" {
		cleared, err := w.clearedOutsideTakes(ctx, plans, snapshot.Issue, team)
		if err != nil {
			outsideErr = errors.Join(outsideErr, err)
		}
		ctx = admit.WithReleasedOutsideTakes(ctx, snapshot.Issue, cleared)
	}
	if err := w.reconcileTaskWaitAdmission(ctx, snapshot, facts, waitingOn, local.releasedForWait); err != nil {
		return err
	}
	var failures []error
	if facts.Runnable && facts.Admitted && keepsOwnerPlan(snapshot, local) && !slices.Contains(local.keptPlans, planChoiceKey(*snapshot.Plan)) {
		failures = append(failures, w.tellOwnerPlanKept(ctx, snapshot.Issue, *snapshot.Plan, ownerPlanKeptWhy(snapshot), uint64(max(1, local.generation))))
	}
	if held := snapshot.Plan; held != nil && held.Source == record.PlanSourceDefault && held.Group == string(config.PlanGroupDefault) &&
		slices.ContainsFunc(local.passingOver, func(body string) bool {
			generation, _ := passingOverMarker(body)
			return generation <= held.Generation
		}) {
		failures = append(failures, w.tellPassedOverPlans(ctx, snapshot.Issue, *held))
	}
	closed := false
	actions := taskgraph.Decide(facts)
	for _, action := range actions {
		var err error
		switch action.Kind {
		case taskgraph.SelectDefault:
			err = w.selectDefaultTaskPlan(ctx, plans, snapshot, uint64(max(1, local.generation)), defaults, passesOverOwnerPlan(snapshot, local))
		case taskgraph.Launch:
			slot := slots[action.Task]
			attempt, _ := taskAttemptOf(snapshot, slot.Attempt)
			if err = starts.observe(ctx, w, snapshot, slot, attempt); err == nil {
				err = w.launchSelectedTask(ctx, snapshot, slot)
			}
			if err != nil {
				starts.fail(slot.Key)
			}
		case taskgraph.Return:
			slot := slots[action.Task]
			starts.observeReturn(slot)
			if err = w.returnSelectedTask(ctx, snapshot, slot, action); err != nil {
				starts.fail(slot.Key)
			}
		case taskgraph.Release:
			slot := slots[action.Task]
			err = w.releaseSelectedTask(ctx, snapshot, slot)
			closed = closed || err == nil && slot.ClosedAt == nil && !slot.Cancelled
			if err != nil {
				starts.fail(slot.Key)
			}
		case taskgraph.RequestClose:
			err = w.requestSettledTaskClose(ctx, snapshot)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	starts.examinedAll()
	w.closedTaskReleases.note(w.log, snapshot.Issue, facts, actions, local.retroWorkers)
	failures = append(failures, w.reopenAfterRelease(ctx, snapshot, team, closed))
	return errors.Join(outsideErr, errors.Join(failures...))
}

func (w *workflowRuntime) tellTaskCheckFailures(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || snapshot.Plan == nil {
		return nil
	}
	var failures []error
	for _, pull := range snapshot.PullRequests {
		if pull.State != "open" || taskMergerRuns(snapshot, pull) {
			continue
		}
		for _, set := range snapshot.Checks {
			if set.Head != pull.Head || !strings.EqualFold(set.Repository, pull.Repository) {
				continue
			}
			for _, check := range set.Checks {
				if !workflow.CIFailed(check.State, check.Reason, check.CI) {
					continue
				}
				if err := w.tellTaskCheckFailure(ctx, snapshot, pull, check.ID); err != nil {
					failures = append(failures, err)
				}
			}
		}
	}
	return errors.Join(failures...)
}

// taskMergerRuns reports whether a running merger of the pull request decides the response to a CI failure on it. A
// merger holds the failure while Dispatch names the work it holds (held_work, the answer of Dispatch's one hold rule),
// that work is on this pull request (taskHeldWorkOnPull), and its latest launch has a session, is not retired and is
// placed on this pull request. With no held_work field, an older Dispatch holds as before:
// while its current attempt has no report and its launch is live.
func taskMergerRuns(snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull) bool {
	return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		if len(attempt.Launches) == 0 || claim.Role(attempt.Definition.Role) != claim.RoleMerger {
			return false
		}
		launch := attempt.Launches[len(attempt.Launches)-1]
		if launch.Retired || launch.Session == "" || !taskPlacementOnPull(launch.Placement, pull) {
			return false
		}
		if attempt.HeldWork == nil {
			return attempt.Current && attempt.Report == nil
		}
		return *attempt.HeldWork != "" && taskHeldWorkOnPull(snapshot, *attempt.HeldWork, pull)
	})
}

// taskHeldWorkOnPull reports whether the work a merger holds is on pull, in taskSlotOnPull's order: the pull request
// that the work's report names, else the one its latest launch is placed on, else the one its task is bound to. Work
// that names none of them holds back no notice: a reference with no number would name every pull request of the issue.
func taskHeldWorkOnPull(snapshot dispatch.WorkflowSnapshot, held string, pull dispatch.WorkflowPull) bool {
	at := slices.IndexFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == held })
	if at < 0 {
		return false
	}
	work := snapshot.Attempts[at]
	n := len(work.Launches)
	switch {
	case work.Report != nil && work.Report.PullRequest != nil && work.Report.PullRequest.Number != 0:
		return taskNamesPull(work.Report.PullRequest.Repository, work.Report.PullRequest.Number, pull)
	case n > 0 && work.Launches[n-1].Placement != nil && work.Launches[n-1].Placement.PullRequest != 0:
		return taskNamesPull(work.Launches[n-1].Placement.Repository, work.Launches[n-1].Placement.PullRequest, pull)
	case work.Definition.PullRequest != 0:
		return taskNamesPull(work.Definition.Repository, work.Definition.PullRequest, pull)
	}
	return false
}

// taskCheckFailureRecipient chooses who hears of a CI failure at the pull request's head, among the tasks whose work
// can be on it. An implementer whose work can be the head hears first, in the order taskHeadHolders gives. Work that
// only checking tasks that attest it merge has no implementer of its own, so a checker that
// merges it hears next; a merging task of another role, such as an acceptance, hears through its launch, and the
// architect until it launches. Then any tester, any reviewer, and last the architect.
func taskCheckFailureRecipient(snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string, live map[string]bool) (claim.Role, []dispatch.WorkflowTaskSlot) {
	definitions := make(map[string]dispatch.WorkflowTask, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		definitions[task.ID] = task
	}
	held := make(map[claim.Role][]dispatch.WorkflowTaskSlot)
	var deliverers []string
	for _, slot := range snapshot.Tasks {
		if slot.Cancelled || !taskSlotOnPull(snapshot, slot, pull) {
			continue
		}
		role := taskRuntimeRole(cmp.Or(slot.Role, definitions[slot.ID].Role))
		if role == claim.RoleImplementer {
			if checkers, delivered := taskCheckerDelivery(snapshot, slot.ID); delivered {
				deliverers = append(deliverers, checkers...)
				continue
			}
			if !taskWorkCanBeHead(snapshot, slot, pull.Head) {
				continue
			}
		}
		if slot.ClosedAt == nil {
			held[role] = append(held[role], slot)
		}
	}
	if implementers := held[claim.RoleImplementer]; len(implementers) > 0 {
		return claim.RoleImplementer, taskHeadHolders(snapshot, pull, check, live, definitions, implementers)
	}
	delivering := func(slots []dispatch.WorkflowTaskSlot) []dispatch.WorkflowTaskSlot {
		return slices.DeleteFunc(slices.Clone(slots), func(slot dispatch.WorkflowTaskSlot) bool { return !slices.Contains(deliverers, slot.ID) })
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if slots := delivering(held[role]); len(slots) > 0 {
			return role, slots
		}
	}
	var others []dispatch.WorkflowTaskSlot
	for _, slot := range snapshot.Tasks {
		if role := taskRuntimeRole(cmp.Or(slot.Role, definitions[slot.ID].Role)); role != claim.RoleTester && role != claim.RoleReviewer {
			others = append(others, slot)
		}
	}
	if slots := delivering(slices.DeleteFunc(others, func(slot dispatch.WorkflowTaskSlot) bool {
		return slot.Cancelled || slot.ClosedAt != nil || !taskSlotOnPull(snapshot, slot, pull)
	})); len(slots) > 0 {
		return claim.RoleArchitect, slots
	}
	for _, role := range []claim.Role{claim.RoleTester, claim.RoleReviewer} {
		if slots := held[role]; len(slots) > 0 {
			return role, slots
		}
	}
	return claim.RoleArchitect, nil
}

// taskHeadHolders orders the implementers whose work can be the failing head. Dispatch's own decision comes first: the
// tasks whose current attempt is the fix or the source of the open repair of this check's failure, as
// taskCIFailureRepairs reads it, and whose latest launch its own session holds live, as live names. A notice goes to
// the claim of the first task's launch, at most once per head and check, so a fix whose launch no live session holds,
// whose claim another task's session holds, or that has not launched and would take an earlier launch's claim, does
// not come first: it would not hear. Dispatch's snapshot does not decide this: it shows a session until the launch
// retires and none until it is bound.
// Then the evidence that the work is the head: those whose attempt reported the head, then those whose attempt still
// runs, then those with no attempt, such as a task not yet started or one whose custody was released. Among those that
// reported the head, a producer that carries another's input comes before that input. The plan's order holds otherwise.
func taskHeadHolders(snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string, live map[string]bool, definitions map[string]dispatch.WorkflowTask, implementers []dispatch.WorkflowTaskSlot) []dispatch.WorkflowTaskSlot {
	var decided, reported, running, unheld []dispatch.WorkflowTaskSlot
	for _, slot := range implementers {
		at := slices.IndexFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == slot.Attempt })
		switch {
		case slot.Attempt == "" || at < 0:
			unheld = append(unheld, slot)
		case live[slot.Attempt] && slices.ContainsFunc(snapshot.CIFailures, func(failure dispatch.WorkflowCIFailure) bool {
			return (failure.Fix == slot.Attempt || failure.Source == slot.Attempt) && taskCIFailureRepairs(snapshot, failure, pull, check)
		}):
			decided = append(decided, slot)
		case snapshot.Attempts[at].Report == nil || snapshot.Attempts[at].Report.Commit == "":
			running = append(running, slot)
		default:
			reported = append(reported, slot)
		}
	}
	carried := func(slot dispatch.WorkflowTaskSlot) bool {
		return slices.ContainsFunc(reported, func(other dispatch.WorkflowTaskSlot) bool {
			carrier := definitions[other.ID]
			return other.ID != slot.ID && (taskNeedsTask(snapshot, carrier, slot.ID) || slices.Contains(carrier.Attests, slot.ID))
		})
	}
	inputs := slices.DeleteFunc(slices.Clone(reported), func(slot dispatch.WorkflowTaskSlot) bool { return !carried(slot) })
	return slices.Concat(decided, slices.DeleteFunc(slices.Clone(reported), carried), inputs, running, unheld)
}

// taskCIFailureRepairs reports whether Dispatch's failure record is the repair of this check's failure on this pull
// request at its head, in a round that is still open. Dispatch keeps the records of finished rounds and of other
// checks, and another pull request can share the head; the pull request is the one the failure's source reported.
func taskCIFailureRepairs(snapshot dispatch.WorkflowSnapshot, failure dispatch.WorkflowCIFailure, pull dispatch.WorkflowPull, check string) bool {
	if failure.Check != check || !strings.EqualFold(failure.Repository, pull.Repository) || !strings.EqualFold(failure.Head, pull.Head) ||
		!slices.ContainsFunc(snapshot.FailureRounds, func(round dispatch.WorkflowFailureRound) bool { return round.ID == failure.Round }) {
		return false
	}
	source, found := taskAttemptOf(snapshot, failure.Source)
	reported := taskCloseReportedPull(source)
	return found && reported != nil && reported.Number == pull.Number && strings.EqualFold(reported.Repository, pull.Repository)
}

// taskCheckerDelivery reports whether the work of task id reaches main only through checking tasks that attest it and
// merge it, as Dispatch's checkerDelivers decides, and names those tasks. Such work has no implementer of its own:
// Dispatch starts no fix of it for a CI failure, so a checker that merges it hears instead.
func taskCheckerDelivery(snapshot dispatch.WorkflowSnapshot, id string) ([]string, bool) {
	at := slices.IndexFunc(snapshot.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == id })
	if at < 0 || taskSeparatelyMerges(snapshot, snapshot.Plan.Tasks[at]) {
		return nil, false
	}
	mergers := taskWorkMergers(snapshot, id, map[string]taskMergers{})
	return mergers.checkers, !mergers.other && len(mergers.checkers) > 0
}

// taskMergers names the checking tasks that attest a task's work and merge it, and whether any other task merges it.
type taskMergers struct {
	checkers []string
	other    bool
}

// taskWorkMergers follows Dispatch's workMergers: it follows the work of task id to the local tasks that need or
// attest it and merge separately, through producers that carry it without merging. A checking task returns only the
// work it attests, so one that merges the work through its needs alone counts as another merger. A plan has no cycle
// of needs or attests, and known keeps the walk linear.
func taskWorkMergers(snapshot dispatch.WorkflowSnapshot, id string, known map[string]taskMergers) taskMergers {
	if mergers, found := known[id]; found {
		return mergers
	}
	var mergers taskMergers
	add := func(checkers ...string) {
		for _, checker := range checkers {
			if !slices.Contains(mergers.checkers, checker) {
				mergers.checkers = append(mergers.checkers, checker)
			}
		}
	}
	for _, carrier := range snapshot.Plan.Tasks {
		if carrier.ChildIssue != "" || !taskNeedsTask(snapshot, carrier, id) && !slices.Contains(carrier.Attests, id) {
			continue
		}
		switch separately := taskSeparatelyMerges(snapshot, carrier); {
		case separately && !taskProducesWork(carrier) && slices.Contains(carrier.Attests, id):
			add(carrier.ID)
		case separately:
			mergers.other = true
		case taskProducesWork(carrier):
			carried := taskWorkMergers(snapshot, carrier.ID, known)
			mergers.other = mergers.other || carried.other
			add(carried.checkers...)
		}
	}
	known[id] = mergers
	return mergers
}

// taskSeparatelyMerges follows Dispatch's Plan.SeparatelyMerges: an explicit merges choice, else a local producer that
// no other local producer needs.
func taskSeparatelyMerges(snapshot dispatch.WorkflowSnapshot, task dispatch.WorkflowTask) bool {
	if task.Merges != nil {
		return *task.Merges
	}
	if task.ChildIssue != "" || !taskProducesWork(task) {
		return false
	}
	return !slices.ContainsFunc(snapshot.Plan.Tasks, func(other dispatch.WorkflowTask) bool {
		return other.ChildIssue == "" && taskProducesWork(other) && taskNeedsTask(snapshot, other, task.ID)
	})
}

func taskProducesWork(task dispatch.WorkflowTask) bool {
	return report.IsProducerTask(task.Role, task.Type, task.Attests)
}

// taskNeedsTask reports whether task needs task id, by name or by a same-issue reference to the key of id's live slot.
func taskNeedsTask(snapshot dispatch.WorkflowSnapshot, task dispatch.WorkflowTask, id string) bool {
	if slices.Contains(task.Needs, id) {
		return true
	}
	at := slices.IndexFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool { return slot.ID == id && !slot.Cancelled })
	return at >= 0 && slices.ContainsFunc(task.QualifiedNeeds, func(need dispatch.WorkflowQualifiedNeed) bool {
		return need.Issue == snapshot.Issue && need.TaskKey == snapshot.Tasks[at].Key
	})
}

// taskSlotOnPull uses a fix's source report when the fix does not name a pull of its own.
func taskSlotOnPull(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, pull dispatch.WorkflowPull) bool {
	at := slices.IndexFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool { return attempt.ID == slot.Attempt })
	if slot.Attempt == "" || at < 0 {
		task := slices.IndexFunc(snapshot.Plan.Tasks, func(task dispatch.WorkflowTask) bool { return task.ID == slot.ID })
		return task < 0 || taskNamesPull(snapshot.Plan.Tasks[task].Repository, snapshot.Plan.Tasks[task].PullRequest, pull)
	}
	attempt := snapshot.Attempts[at]
	if attempt.Report != nil && attempt.Report.PullRequest != nil && attempt.Report.PullRequest.Number != 0 {
		return taskNamesPull(attempt.Report.PullRequest.Repository, attempt.Report.PullRequest.Number, pull)
	}
	if n := len(attempt.Launches); n > 0 && attempt.Launches[n-1].Placement != nil && attempt.Launches[n-1].Placement.PullRequest != 0 {
		return taskPlacementOnPull(attempt.Launches[n-1].Placement, pull)
	}
	if attempt.Definition.PullRequest == 0 {
		for _, failure := range snapshot.CIFailures {
			if failure.Fix != attempt.ID {
				continue
			}
			source, found := taskAttemptOf(snapshot, failure.Source)
			if reported := taskCloseReportedPull(source); found && reported != nil && reported.Number != 0 {
				return taskNamesPull(reported.Repository, reported.Number, pull)
			}
		}
	}
	return taskNamesPull(attempt.Definition.Repository, attempt.Definition.PullRequest, pull)
}

func taskPlacementOnPull(placement *report.Placement, pull dispatch.WorkflowPull) bool {
	return placement == nil || taskNamesPull(placement.Repository, placement.PullRequest, pull)
}

// taskNamesPull reports whether a pull request reference names pull; a reference with no number names any.
func taskNamesPull(repository string, number int, pull dispatch.WorkflowPull) bool {
	return number == 0 || number == pull.Number && (repository == "" || strings.EqualFold(repository, pull.Repository))
}

// taskWorkCanBeHead reports whether the slot's work can be the failing head: its task has not started, its current
// attempt still runs, or that attempt reported the head. An implementer that reported another commit has finished,
// and the head is work it does not hold, such as a checker's edit on the way to merging the implementer's input: the
// failure has no implementer, so it goes to the checker or else the architect rather than reopening the input.
func taskWorkCanBeHead(snapshot dispatch.WorkflowSnapshot, slot dispatch.WorkflowTaskSlot, head string) bool {
	if slot.Attempt == "" {
		return !slices.ContainsFunc(snapshot.Plan.Tasks, func(task dispatch.WorkflowTask) bool {
			return task.ID == slot.ID && len(task.Attests) != 0
		})
	}
	attempt, found := taskAttemptOf(snapshot, slot.Attempt)
	if !found {
		return false
	}
	if len(attempt.Definition.Attests) != 0 {
		if _, produced := taskCheckedWorkLaunch(attempt); !produced {
			return false
		}
	}
	reported := attempt.Report
	return reported == nil || reported.Commit == "" || strings.EqualFold(reported.Commit, head)
}

func selectTaskCheckFailureRecipient(ctx context.Context, pool *store.Pool, notices notify.Roles, snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string) (claim.Role, store.SavedTaskLaunch, error) {
	live, err := taskLiveLaunches(ctx, pool, notices, snapshot, pull, check)
	if err != nil {
		return "", store.SavedTaskLaunch{}, err
	}
	role, slots := taskCheckFailureRecipient(snapshot, pull, check, live)
	launch, err := taskCheckFailureLaunch(ctx, pool, snapshot, slots)
	return role, launch, err
}

func taskCheckFailureLaunch(ctx context.Context, pool *store.Pool, snapshot dispatch.WorkflowSnapshot, slots []dispatch.WorkflowTaskSlot) (store.SavedTaskLaunch, error) {
	var pending store.SavedTaskLaunch
	for _, slot := range slots {
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || !attempt.Current || attempt.TaskKey != slot.Key || slot.ClosedAt != nil || slot.Cancelled {
			continue
		}
		launch, found, err := store.LatestTaskLaunch(ctx, pool, snapshot.Issue, slot.Key, attempt.ID)
		if err != nil {
			return store.SavedTaskLaunch{}, err
		}
		if found && launch.Claim != "" {
			if attempt.Report != nil {
				if launch.EndedAt != nil || launch.ExecutionEndedAt != nil || launch.Session == "" {
					continue
				}
				return store.SavedTaskLaunch{Claim: launch.Claim}, nil
			}
			return launch, nil
		}
		if attempt.Report == nil && pending.Attempt == "" {
			pending.Task, pending.Attempt = slot.Key, attempt.ID
		}
	}
	return pending, nil
}

// taskLiveLaunches names the attempts that are the fix or the source of the open repair of this check's failure on this
// pull request, as taskCIFailureRepairs reads it, whose latest launch its own session holds live: the daemon has not
// ended the launch, and Envoy names the session the daemon recorded for the launch as the live holder of its claim.
// An agent's claim can be held by the session of another of its tasks.
func taskLiveLaunches(ctx context.Context, pool *store.Pool, notices notify.Roles, snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string) (map[string]bool, error) {
	live := map[string]bool{}
	if notices == nil {
		return live, nil
	}
	for _, slot := range snapshot.Tasks {
		if _, read := live[slot.Attempt]; read || slot.Attempt == "" || !slices.ContainsFunc(snapshot.CIFailures, func(failure dispatch.WorkflowCIFailure) bool {
			return (failure.Fix == slot.Attempt || failure.Source == slot.Attempt) && taskCIFailureRepairs(snapshot, failure, pull, check)
		}) {
			continue
		}
		live[slot.Attempt] = false
		launch, found, err := store.LatestTaskLaunch(ctx, pool, snapshot.Issue, slot.Key, slot.Attempt)
		if err != nil {
			return nil, err
		}
		if !found || launch.Claim == "" || launch.Session == "" || launch.EndedAt != nil || launch.ExecutionEndedAt != nil {
			continue
		}
		holder, err := notices.RoleHolder(ctx, string(launch.Claim))
		if err != nil {
			return nil, fmt.Errorf("read the holder of claim %s of task %s's launch: %w", launch.Claim, slot.Key, err)
		}
		live[slot.Attempt] = holder.State == notify.StateLive && holder.Session == launch.Session && !holder.Gone
	}
	return live, nil
}

func taskCheckFailureRoleWorker(ctx context.Context, tx pgx.Tx, records record.Store, issue record.Issue, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	runs, err := records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return "", err
	}
	return workflow.RoleWorker(project, issue.Key, role, runs)
}

func (w *workflowRuntime) tellTaskCheckFailure(ctx context.Context, snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string) error {
	told, err := store.ReadOnly(ctx, w.pool, "read whether a CI failure was told", func(ctx context.Context, tx pgx.Tx) (bool, error) {
		return workflow.ToldTaskCheckFailure(ctx, tx, snapshot.Issue, pull.Repository, pull.Head, check)
	})
	if err != nil || told {
		return err
	}
	var notices notify.Roles
	if w.outbox != nil {
		notices = w.outbox.notices
	}
	role, launched, err := selectTaskCheckFailureRecipient(ctx, w.pool, notices, snapshot, pull, check)
	if err != nil {
		return err
	}
	queued := false
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		queued, err = w.queueTaskCheckFailure(ctx, tx, snapshot.Issue, pull, check, role, launched)
		return err
	})
	if err == nil && queued {
		w.log.Info("workflow: queued a CI failure notice", "issue", snapshot.Issue, "check", check, "repo", pull.Repository, "head", pull.Head)
		w.wakeOutbox(snapshot.Issue, record.OutboxKindRoleMessage)
	}
	return err
}

func (w *workflowRuntime) queueTaskCheckFailure(ctx context.Context, tx pgx.Tx, key string, pull dispatch.WorkflowPull, check string, role claim.Role, launched store.SavedTaskLaunch) (bool, error) {
	return queueTaskCheckFailure(ctx, tx, w.records, key, pull, check, role, launched, w.clockNow())
}

func queueTaskCheckFailure(ctx context.Context, tx pgx.Tx, records record.Store, key string, pull dispatch.WorkflowPull, check string, role claim.Role, launched store.SavedTaskLaunch, now time.Time) (bool, error) {
	issue, err := records.Issue(ctx, tx, key)
	if err != nil || issue == nil || !record.InWorkflow(*issue) {
		return false, err
	}
	told, err := workflow.ToldTaskCheckFailure(ctx, tx, key, pull.Repository, pull.Head, check)
	if err != nil || told {
		return false, err
	}
	took, err := workflow.TakeTaskCheckFailure(ctx, tx, key, pull.Repository, pull.Head, check)
	if err != nil || !took {
		return false, err
	}
	worker := launched.Claim
	if worker == "" {
		if worker, err = taskCheckFailureRoleWorker(ctx, tx, records, *issue, role); err != nil {
			return false, err
		}
	}
	first, err := records.MarkProcessed(ctx, tx, workflow.TaskCheckFailureSource,
		workflow.TaskCheckFailureKey(key, pull.Repository, pull.Head, check, worker))
	if err != nil || !first {
		return false, err
	}
	row, err := record.NewOutboxRow(issue.Key, record.RoleMessage{Role: string(worker),
		Body: workflow.CheckFailureMessage(issue.Key, pull.Repository, pull.Number, check, pull.Head)}, now)
	if err != nil {
		return false, err
	}
	row.TaskCheckFailure = &record.TaskCheckFailure{Repository: pull.Repository, Pull: pull.Number, Head: pull.Head,
		Check: check, Task: launched.Task, Attempt: launched.Attempt}
	return true, records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) readLocalTaskIssueFacts(ctx context.Context, issue string) (taskIssueFacts, error) {
	return store.ReadOnly(ctx, w.pool, "read task admission and stop source", func(ctx context.Context, tx pgx.Tx) (taskIssueFacts, error) {
		var local taskIssueFacts
		err := tx.QueryRow(ctx, `
			select exists (select 1 from slots where issue = target.key),
			       coalesce(issues.generation, 1), coalesce(issues.stopped_by, ''), issues.released_for_wait_at is not null,
			       issues.closed_on_checks_at is not null,
			       coalesce((select plan from experiment_assignments
			                 where issue_key = target.key and plan <> '' order by experiment limit 1), ''),
			       array(select substr(event_id, length(target.key) + 2) from processed_events
			             where source = $2 and starts_with(event_id, target.key || ' ')),
			       array(select substr(event_id, length(target.key) + 2) from processed_events
			             where source = $3 and starts_with(event_id, target.key || ' '))
			from (values ($1::text)) as target(key)
			left join issues using (key)`, issue, planKeptSource, planPassingOverSource).Scan(&local.admitted, &local.generation, &local.stoppedBy,
			&local.releasedForWait, &local.verifiedClose, &local.group, &local.keptPlans, &local.passingOver)
		return local, err
	})
}

func taskGraphInputs(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts, team string, now time.Time) (taskgraph.Issue, map[string]dispatch.WorkflowTaskSlot, string) {
	closed := snapshot.Status == "done"
	stopped := taskIssueStopped(snapshot, local)
	passedOver := passesOverOwnerPlan(snapshot, local)
	taskSlots := taskWorkSlots(snapshot)
	if passedOver {
		taskSlots = nil
	}
	releasingPlan := snapshot.PlanTask != nil && snapshot.PlanTask.ReleaseRequired && team != "" && snapshot.PlanTask.TeamRun == team
	if releasingPlan {
		taskSlots = slices.Concat(taskSlots, []dispatch.WorkflowTaskSlot{*snapshot.PlanTask})
	}
	origin := snapshot.OpeningGitHubReference
	facts := taskgraph.Issue{
		Runnable:       snapshot.Open && !stopped && !closed && snapshot.Status != "todo" && snapshot.Status != "triage",
		Stopped:        stopped,
		Closed:         closed,
		Admitted:       local.admitted,
		Selected:       snapshot.Plan != nil && !passedOver || snapshot.PlanTask != nil && snapshot.PlanTask.TeamRun != "" && snapshot.PlanTask.TeamRun != team,
		DefaultBlocked: releasingPlan || origin != nil && origin.Kind != "issue" && snapshot.OpeningPullRequest == nil || awaitingIssueAnswer(snapshot, now),
		TeamRun:        team,
		Slots:          make([]taskgraph.Slot, 0, len(taskSlots)),
		SelectedWork:   selectedTaskWork(snapshot),
		AllTasksCancelled: snapshot.Plan != nil && snapshot.Plan.Source == "owner" &&
			snapshot.Plan.ArtifactID != nil && snapshot.Plan.Version != nil &&
			snapshot.Plan.Tasks != nil && len(snapshot.Plan.Tasks) == 0 &&
			slices.ContainsFunc(snapshot.Tasks, func(slot dispatch.WorkflowTaskSlot) bool {
				return slot.Cancelled && slot.CancelReason != nil
			}),
	}
	waitingOn, waitingAttempts := taskWaitStanding(snapshot, team)
	definitions := make(map[string]dispatch.WorkflowTask)
	if snapshot.Plan != nil {
		for _, task := range snapshot.Plan.Tasks {
			definitions[task.ID] = task
		}
	}
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(taskSlots))
	for _, slot := range taskSlots {
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if found && attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue {
			continue
		}
		task := definitions[slot.ID]
		bound := slot.Child != nil || task.ChildIssue != ""
		legacyProduction := legacyProductionTask(slot.Key)
		continuing := found && attempt.Current && attempt.Report == nil && attempt.TaskKey == slot.Key && attempt.TeamRun == slot.TeamRun
		facts.Slots = append(facts.Slots, taskgraph.Slot{
			Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: cmp.Or(slot.Role, task.Role),
			Ready: !legacyProduction && slot.Ready && !bound, Cancelled: slot.Cancelled,
			LaunchReady: slot.LaunchReady && !bound && !waitingAttempts[slot.Attempt] &&
				(!legacyProduction || continuing && (!closed || local.verifiedClose)),
			Releasing:          slot.ClosedAt != nil || slot.ReleaseRequired,
			ContinueAfterClose: legacyProduction && continuing,
			RetroWorker:        local.retroWorkers[slot.Key] != "",
		})
		slots[slot.Key] = slot
	}
	fillTaskReturnFacts(snapshot, &facts)
	return facts, slots, waitingOn
}

func fillTaskReturnFacts(snapshot dispatch.WorkflowSnapshot, facts *taskgraph.Issue) {
	if len(snapshot.FailureRounds) == 0 {
		return
	}
	heldWork := make(map[string]bool)
	for _, attempt := range snapshot.Attempts {
		if attempt.HeldWork != nil && *attempt.HeldWork != "" {
			heldWork[*attempt.HeldWork] = true
		}
	}
	facts.FailureAttempts = make(map[string]taskgraph.FailureAttempt, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		result := taskgraph.FailureAttempt{
			Current: attempt.Current, Delivered: attempt.Delivered, Decision: attempt.Decision, ReturnHeld: heldWork[attempt.ID],
		}
		if attempt.Report != nil {
			result.Receipt = attempt.Report.ID
		}
		if state := attempt.RoundState; state != nil {
			result.Selected, result.Excused, result.LeftHead, result.Failed = state.Selected, state.Excused, state.LeftHead, state.Failed
			result.InputsChanged = state.InputsChanged
		}
		facts.FailureAttempts[attempt.ID] = result
	}
	for _, round := range snapshot.FailureRounds {
		facts.FailureRounds = append(facts.FailureRounds, taskgraph.FailureRound{
			ID: round.ID, Members: round.Members, Failed: round.Failed, Reports: round.Reports, Released: round.Released,
			Superseded: round.Superseded,
		})
	}
	facts.CIFailures = make(map[string][]string)
	for _, failure := range snapshot.CIFailures {
		if failure.Current != nil {
			facts.CIFailures[failure.Source] = append(facts.CIFailures[failure.Source], failure.Current.Check)
		}
	}
}

func (w *workflowRuntime) returnSelectedTask(ctx context.Context, snapshot dispatch.WorkflowSnapshot,
	slot dispatch.WorkflowTaskSlot, action taskgraph.Action,
) error {
	attempt, found := taskAttemptOf(snapshot, action.Attempt)
	if !found || attempt.Report == nil || attempt.TeamProject != w.dispatchProject {
		return store.ErrTaskCustodyChanged
	}
	teamIssue := cmp.Or(attempt.TeamIssue, snapshot.Issue)
	if allowed, err := w.taskLaunchAllowed(ctx, teamIssue); !allowed || err != nil {
		return err
	}
	client, ok := w.dispatch.(dispatch.TaskWorkflowClient)
	if !ok {
		return errors.New("the daemon cannot return a task in Dispatch")
	}
	retry := &report.TaskRetry{Attempt: attempt.ID, Receipt: attempt.Report.ID,
		Inputs: append([]report.AttemptInput{}, attempt.Inputs...), Findings: append([]string{}, action.Retry.Findings...)}
	for _, round := range snapshot.FailureRounds {
		if round.ID == action.Retry.Round {
			retry.Round = &round
			break
		}
	}
	for _, failure := range snapshot.CIFailures {
		if failure.Source == attempt.ID && failure.Current != nil && slices.Contains(action.Retry.CI, failure.Current.Check) {
			retry.CI = append(retry.CI, *failure.Current)
		}
	}
	slices.SortFunc(retry.CI, func(a, b report.TaskCIResult) int { return strings.Compare(a.Check, b.Check) })
	architect, err := w.taskReturnArchitect(ctx, teamIssue)
	if err != nil {
		return err
	}
	if teamIssue != snapshot.Issue && architect == "" {
		return fmt.Errorf("the architect of %s has no proven session for returning task %s", teamIssue, slot.ID)
	}
	input := dispatch.TaskTake{TeamIssue: attempt.TeamIssue, ArchitectSession: architect, DependencyInputs: slot.DependencyInputs, Retry: retry}
	encoded, err := json.Marshal(input)
	if err != nil {
		return err
	}
	var ordinary any
	if teamIssue != snapshot.Issue {
		take := dispatch.TaskTake{TeamIssue: attempt.TeamIssue, DependencyInputs: slot.DependencyInputs}
		if repo, err := outsideTaskRepository(snapshot, attempt.Definition); err == nil {
			take.Capability = &dispatch.TaskCapability{Repository: repo.String(), Role: attempt.Definition.Role}
		}
		ordinary = take
	} else if len(slot.DependencyInputs) != 0 {
		ordinary = slot.DependencyInputs
	}
	var basis []byte
	if ordinary != nil {
		basis, err = json.Marshal(ordinary)
		if err != nil {
			return err
		}
	}
	saved, err := w.bootStore.ReserveTaskReturn(ctx, teamIssue, attempt.TeamRun, snapshot.Issue, slot.Key,
		slot.ReadinessRevision, string(basis), string(encoded))
	if errors.Is(err, store.ErrTaskCustodyChanged) || err == nil && saved.Attempt != "" {
		return nil
	}
	if err != nil {
		return err
	}
	return w.submitTaskReturn(ctx, client, saved)
}

func (w *workflowRuntime) taskReturnArchitect(ctx context.Context, issue string) (string, error) {
	return store.ReadOnly(ctx, w.pool, "read the task return's current architect", func(ctx context.Context, tx pgx.Tx) (string, error) {
		holders, err := w.records.RoleHolders(ctx, tx, issue)
		if err != nil {
			return "", err
		}
		for _, holder := range holders {
			if holder.Role == claim.RoleArchitect {
				return holder.Session, nil
			}
		}
		return "", nil
	})
}

func (w *workflowRuntime) pendingTaskReturns(ctx context.Context, issue string) ([]store.SavedTaskTake, error) {
	return store.ReadOnly(ctx, w.pool, "read unanswered task returns", func(ctx context.Context, tx pgx.Tx) ([]store.SavedTaskTake, error) {
		rows, err := tx.Query(ctx, `select r.issue, r.task_key, r.team_run::text, r.request_id::text, r.readiness_revision, r.return_basis::text
			from task_take_requests r join issues i on i.key = coalesce(nullif(r.return_basis->>'team_issue', ''), r.issue)
			where i.project = $1 and ($2 = '' or r.issue = $2)
			  and r.attempt is null and not r.refused and r.return_basis is not null
			order by r.issue, r.task_key`, w.dispatchProject, issue)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, func(row pgx.CollectableRow) (store.SavedTaskTake, error) {
			var saved store.SavedTaskTake
			err := row.Scan(&saved.Issue, &saved.Task, &saved.TeamRun, &saved.RequestID, &saved.ReadinessRevision, &saved.ReturnBasis)
			return saved, err
		})
	})
}

func (w *workflowRuntime) replayTaskReturns(ctx context.Context, client dispatch.TaskWorkflowClient, issue string) (retry, fatal error) {
	if w.bootStore == nil {
		return nil, nil
	}
	pending, err := w.pendingTaskReturns(ctx, issue)
	if err != nil {
		return nil, err
	}
	for _, saved := range pending {
		if err := w.submitTaskReturn(ctx, client, saved); err != nil {
			var refusal *dispatch.Error
			if !errors.As(err, &refusal) || refusal.Code != "QUERY_KEY_UNKNOWN" {
				return nil, err
			}
			retry = errors.Join(retry, err)
		}
	}
	return retry, nil
}

func (w *workflowRuntime) submitTaskReturn(ctx context.Context, client dispatch.TaskWorkflowClient, saved store.SavedTaskTake) error {
	grouped := saved.ReturnBasis != ""
	if !grouped {
		ctx = dispatch.WithLegacyTaskTake(ctx)
		if !strings.HasPrefix(saved.TakeBasis, "{") {
			_, err := w.sendTaskTake(ctx, client, saved)
			return err
		}
	}
	var input dispatch.TaskTake
	if err := json.Unmarshal([]byte(cmp.Or(saved.ReturnBasis, saved.TakeBasis)), &input); err != nil {
		return err
	}
	if grouped && input.Retry == nil {
		return fmt.Errorf("the pending return of task %s in %s has no return evidence", saved.Task, saved.Issue)
	}
	if !grouped {
		architect, err := w.taskReturnArchitect(ctx, input.TeamIssue)
		if err != nil {
			return err
		}
		input.ArchitectSession = architect
	}
	input.TeamRun, input.RequestID, input.ReadinessRevision = saved.TeamRun, saved.RequestID, saved.ReadinessRevision
	grant, err := client.TakeTask(ctx, saved.Issue, saved.Task, input)
	if err == nil {
		err = w.bootStore.RecordTaskTake(ctx, saved, grant.Attempt)
	} else {
		var refusal *dispatch.Error
		if !errors.As(err, &refusal) {
			return err
		}
		if !grouped {
			if refusal.Status == http.StatusConflict {
				return w.bootStore.RefuseTaskTake(ctx, saved)
			}
			return err
		}
		if refusal.Code == "QUERY_KEY_UNKNOWN" {
			return err
		}
		if refusal.Status != http.StatusConflict && refusal.Status != http.StatusForbidden &&
			refusal.Status != http.StatusNotFound && refusal.Status != http.StatusBadRequest {
			return err
		}
		if err := w.tellTaskReturnRefused(ctx, saved, cmp.Or(input.TeamIssue, saved.Issue), refusal.Message); err != nil {
			return err
		}
		err = w.bootStore.RefuseTaskTake(ctx, saved)
	}
	if err == nil {
		w.readTaskIssueAgain(saved.Issue)
	}
	return err
}

func (w *workflowRuntime) tellTaskReturnRefused(ctx context.Context, saved store.SavedTaskTake, teamIssue, reason string) error {
	worker, err := claim.NewToken(w.projectID, teamIssue, claim.RoleArchitect)
	if err != nil {
		return err
	}
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		first, err := w.records.MarkProcessed(ctx, tx, "task-return-refused", saved.RequestID)
		if err != nil || !first {
			return err
		}
		row, err := record.NewOutboxRow(teamIssue, record.RoleMessage{Role: string(worker),
			Body: fmt.Sprintf("Dispatch refused the return of task %s in %s. %s", saved.Task, saved.Issue, reason)}, w.clockNow())
		if err != nil {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
	if err == nil {
		w.wakeOutbox(teamIssue, record.OutboxKindRoleMessage)
	}
	return err
}

func passesOverOwnerPlan(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts) bool {
	return ownerPlanOfDefaultIssue(snapshot, local) && len(snapshot.Attempts) == 0 &&
		!slices.Contains(local.keptPlans, planChoiceKey(*snapshot.Plan))
}

func keepsOwnerPlan(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts) bool {
	return ownerPlanOfDefaultIssue(snapshot, local) && !passesOverOwnerPlan(snapshot, local)
}

func ownerPlanOfDefaultIssue(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts) bool {
	held := snapshot.Plan
	return local.group == string(config.PlanGroupDefault) && held != nil && held.Source == record.PlanSourceOwner &&
		held.Generation == max(1, local.generation) &&
		held.Group != string(config.PlanGroupDefault) && held.Group != string(config.PlanGroupOwnerAlone) &&
		held.ArtifactID != nil && held.Version != nil && !snapshot.PositionalPlan()
}

func planChoiceKey(plan dispatch.WorkflowPlan) string {
	return fmt.Sprintf("%s/%s/%d", plan.ID, *plan.ArtifactID, *plan.Version)
}

func passingOverMarker(body string) (int64, string) {
	generation, choice, _ := strings.Cut(body, " ")
	parsed, err := strconv.ParseInt(generation, 10, 64)
	if err != nil {
		return 0, ""
	}
	return parsed, choice
}

func taskIssueStopped(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts) bool {
	managed := snapshot.Labeled || snapshot.Parent != nil
	return local.stoppedBy != "" || dispatch.Parked(snapshot.Status) || !managed && snapshot.Status != "done"
}

func (w *workflowRuntime) taskWorkNeedsSlot(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	local, err := w.readLocalTaskIssueFacts(ctx, snapshot.Issue)
	if err != nil || local.admitted || local.stoppedBy != "" {
		return false, err
	}
	team, err := w.bootStore.TaskTeamRun(ctx, snapshot.Issue)
	if err != nil {
		return false, err
	}
	local.admitted = true
	facts, _, _ := taskGraphInputs(snapshot, local, team, w.clockNow())
	return slices.ContainsFunc(taskgraph.Decide(facts), func(action taskgraph.Action) bool {
		return action.Kind == taskgraph.Launch || action.Kind == taskgraph.Return
	}), nil
}

func taskPlanAttempt(snapshot dispatch.WorkflowSnapshot) string {
	if snapshot.PlanTask == nil {
		return ""
	}
	return snapshot.PlanTask.Attempt
}

// selectedTaskSettlement is how one task of the selected plan settles. task is that task, and attempt
// is the attempt whose result stands for the slot, empty where none does: a completion without a
// commit and the end of a child issue stand on no attempt of the slot.
type selectedTaskSettlement struct {
	task    dispatch.WorkflowTask
	slot    dispatch.WorkflowTaskSlot
	attempt string
	taskgraph.TaskSettlement
}

// taskWorkDone reports whether task, in slot, has done its work, read apart from whether the slot is
// open: attempt, the result that stands for the slot (nil where none does), is delivered as the task
// asks, and Dispatch readies neither the slot nor a launch of it again. A child issue's slot has done
// its work once the child closed done. Finished is this for an open slot, or a completion without a
// commit.
func taskWorkDone(task dispatch.WorkflowTask, slot dispatch.WorkflowTaskSlot, attempt *dispatch.WorkflowAttempt) bool {
	if child := slot.Child; child != nil {
		return !child.Open && child.Status == "done"
	}
	// Older Dispatch versions omit the selected delivery decision.
	deliveryReady := task.Merges == nil || !*task.Merges || attempt != nil && attempt.Delivered
	if slot.DeliveryReady != nil {
		deliveryReady = *slot.DeliveryReady
	}
	return !slot.Ready && !slot.LaunchReady && attempt != nil && deliveryReady
}

// standingPasses indexes by task key the attempts of snapshot whose pass stands, so each slot's
// standing result is one lookup. A key with more than one such attempt maps to nil, which names no
// attempt, and an attempt without an ID or a task key is left out.
func standingPasses(snapshot dispatch.WorkflowSnapshot) map[string]*dispatch.WorkflowAttempt {
	passes := make(map[string]*dispatch.WorkflowAttempt)
	for i := range snapshot.Attempts {
		attempt := &snapshot.Attempts[i]
		if !attempt.PassStands || attempt.TaskKey == "" || attempt.ID == "" {
			continue
		}
		// Dispatch sets PassStands on only the selected result, including after release.
		if _, duplicate := passes[attempt.TaskKey]; duplicate {
			passes[attempt.TaskKey] = nil
		} else {
			passes[attempt.TaskKey] = attempt
		}
	}
	return passes
}

func selectedTaskSettlements(snapshot dispatch.WorkflowSnapshot) []selectedTaskSettlement {
	return settleSelectedTasks(snapshot, standingPasses(snapshot))
}

// settleSelectedTasks is selectedTaskSettlements with the standing passes of snapshot already read
// (standingPasses).
func settleSelectedTasks(snapshot dispatch.WorkflowSnapshot, passes map[string]*dispatch.WorkflowAttempt) []selectedTaskSettlement {
	if snapshot.Plan == nil {
		return nil
	}
	type taskAttempt struct{ task, attempt string }
	waited := make(map[taskAttempt]bool)
	if snapshot.People != nil {
		for _, wait := range snapshot.People.Waits {
			if wait.Current && wait.AcknowledgedEventID == nil && wait.TaskKey != nil && wait.Attempt != nil {
				waited[taskAttempt{*wait.TaskKey, *wait.Attempt}] = true
			}
		}
	}
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(snapshot.Tasks))
	for _, slot := range snapshot.Tasks {
		// A retired slot can have the same slug as a task in the selected plan.
		if _, found := slots[slot.ID]; !found || !slot.Cancelled {
			slots[slot.ID] = slot
		}
	}
	selected := make([]selectedTaskSettlement, 0, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		if task.Role == "retro" {
			continue
		}
		slot := slots[task.ID]
		attempt := passes[slot.Key]
		held := slot.Attempt != ""
		if attempt != nil && (waited[taskAttempt{slot.Key, attempt.ID}] || attempt.Current != held || held && attempt.ID != slot.Attempt) {
			attempt = nil
		}
		done := taskWorkDone(task, slot, attempt)
		settled := ""
		if attempt != nil {
			settled = attempt.ID
		}
		selected = append(selected, selectedTaskSettlement{
			task: task, slot: slot, attempt: settled, TaskSettlement: taskgraph.TaskSettlement{
				Finished: slot.CompletedWithoutCommit || done && slot.ClosedAt == nil, Cancelled: slot.Cancelled,
			},
		})
	}
	return selected
}

func selectedTaskWork(snapshot dispatch.WorkflowSnapshot) []taskgraph.TaskSettlement {
	if snapshot.Plan == nil {
		return nil
	}
	standing := selectedTaskSettlements(snapshot)
	selected := make([]taskgraph.TaskSettlement, 0, len(standing))
	for _, task := range standing {
		selected = append(selected, task.TaskSettlement)
	}
	for _, slot := range snapshot.Tasks {
		if slot.Role != "merger" || slot.Serves == nil || slot.Cancelled || slot.ClosedAt != nil || slot.ReleaseID != "" {
			continue
		}
		attempt, found := taskAttemptOf(snapshot, slot.Attempt)
		if !found || !attempt.Current || attempt.TaskKey != slot.Key || attempt.TeamRun != slot.TeamRun ||
			attempt.Report != nil || len(attempt.Launches) == 0 {
			continue
		}
		launch := attempt.Launches[len(attempt.Launches)-1]
		if launch.Session != "" && !launch.Retired && launch.EndedAt == nil {
			return append(selected, taskgraph.TaskSettlement{})
		}
	}
	return selected
}

func (w *workflowRuntime) requestSettledTaskClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if held, err := w.reopenedRootCloseWaits(ctx, snapshot); err != nil || held {
		return err
	}
	request := dispatch.CloseRequest{
		RequestID:        uuid.NewSHA1(closeRequestNamespace, fmt.Appendf(nil, "task/%s/%d", snapshot.Issue, snapshot.Revision)).String(),
		ExpectedRevision: snapshot.Revision,
	}
	_, err := w.requestClose(ctx, snapshot.Issue, request)
	if err == nil {
		return nil
	}
	var refusal *dispatch.Error
	if errors.As(err, &refusal) && refusal.Status == http.StatusConflict {
		switch refusal.Code {
		case dispatch.CloseRevisionStale:
			return nil
		case "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
			"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN":
			return w.tellSettledCloseRefused(ctx, snapshot.Issue, refusal)
		}
	}
	return fmt.Errorf("ask Dispatch to close %s at revision %d: %w", snapshot.Issue, snapshot.Revision, err)
}

// Each reconcile of a settled issue asks for its close again, so the architect is told of a
// cause once: the issue stays open until someone removes what Dispatch names. The outbox picks the
// reader as for close_root's refusal: in a tree with no architect left, the notice goes to the
// issue's own architect and never to the controller.
func (w *workflowRuntime) tellSettledCloseRefused(ctx context.Context, issue string, refusal *dispatch.Error) error {
	cause := storetext.FarSideError(refusal.Error())
	remedy := "The issue stays open until a later version of its plan, or a person, removes what Dispatch names."
	if refusal.Code == "CLOSE_CHECK_FAILED" || refusal.Code == "CLOSE_CHECK_PENDING" {
		remedy = "For each check Dispatch names, you can run the check and record its result yourself, " +
			"or add a task with role design that waits for delivery, runs the check and records its result."
	}
	notice := record.Notice{Kind: "close-refused", Role: claim.RoleArchitect, Reason: fmt.Sprintf(
		"Dispatch did not close %s after its selected tasks finished. %s. %s "+
			"The daemon asks for the close again when the issue changes and tells you only of a different cause.",
		issue, strings.TrimSuffix(cause, "."), remedy)}
	var queued bool
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		fresh, err := w.records.MarkProcessed(ctx, tx, "settled-close-refused-told",
			fmt.Sprintf("%s %s %x", issue, refusal.Code, sha256.Sum256([]byte(refusal.Message))))
		if err != nil || !fresh {
			return err
		}
		queued = true
		if r := w.outboxWake.Load(); r != nil && r.records != nil && r.supervisor != nil {
			return r.tellRefusal(ctx, tx, issue, notice)
		}
		row, err := record.NewOutboxRow(issue, notice, w.clockNow())
		if err != nil {
			return err
		}
		return w.records.Enqueue(ctx, tx, row)
	})
	if err != nil {
		return fmt.Errorf("tell the architect of %s that Dispatch refused its close: %w", issue, err)
	}
	if queued {
		w.wakeOutbox(issue, record.OutboxKindNotice)
	}
	return nil
}

func (w *workflowRuntime) selectDefaultTaskPlan(ctx context.Context, plans dispatch.TaskPlanClient, snapshot dispatch.WorkflowSnapshot, generation uint64, defaults []taskgraph.Role, passing bool) error {
	issue := snapshot.Issue
	attempt := taskPlanAttempt(snapshot)
	type basis struct {
		group, architectSession string
	}
	selected, err := store.ReadOnly(ctx, w.pool, "read the default plan's group and authority", func(ctx context.Context, tx pgx.Tx) (basis, error) {
		rows, err := w.records.AssignmentsFor(ctx, tx, []string{issue})
		if err != nil {
			return basis{}, err
		}
		assigned := experiment.GroupOf(rows[issue])
		read := basis{group: assigned.Plan}
		if read.group == string(config.PlanGroupOwnerAlone) && !assigned.OwnerAlone() {
			read.group = ""
		}
		if attempt == "" {
			return read, nil
		}
		token, err := claim.NewToken(w.projectID, issue, claim.RoleArchitect)
		if err != nil {
			return basis{}, err
		}
		holders, err := w.records.RoleHolders(ctx, tx, issue)
		if err != nil {
			return basis{}, err
		}
		for _, holder := range holders {
			if holder.Claim == token && holder.Role == claim.RoleArchitect {
				read.architectSession = holder.Session
				return read, nil
			}
		}
		return basis{}, fmt.Errorf("the architect of %s has no proven session for plan attempt %s", issue, attempt)
	})
	if err != nil {
		return err
	}
	allowed, err := w.taskLaunchAllowed(ctx, issue)
	if err != nil || !allowed {
		return err
	}
	group := cmp.Or(selected.group, string(config.PlanGroupOwner))
	ownerAlone := group == string(config.PlanGroupOwnerAlone)
	graph := taskgraph.DefaultGraph(defaults, ownerAlone, snapshot.OpeningPullRequest != nil)
	if err := config.DefaultTaskAttestationError(graph); !ownerAlone && err != nil {
		reason := fmt.Sprintf("projects.%s.default_steps: %s", w.dispatchProject, err)
		key := fmt.Sprintf("%s %x", issue, sha256.Sum256(fmt.Appendf(nil, "%#v", defaults)))
		return w.tellPlanChoice(ctx, issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
			return w.queuePlanChoiceOnce(ctx, tx, issue, "task-default-plan-refused", key, reason)
		})
	}
	tasks := make([]dispatch.WorkflowTask, 0, len(graph))
	for _, task := range graph {
		definition := dispatch.WorkflowTask{
			ID: task.ID, Role: task.Role.Name, Type: task.Role.Type, Agent: task.Role.Agent, Model: task.Role.Model,
			Needs: append([]string{}, task.Needs...), Attests: task.Attests,
		}
		if task.MergeOpeningPull {
			definition.Repository = snapshot.OpeningPullRequest.Repository
			definition.PullRequest = snapshot.OpeningPullRequest.Number
			definition.Merges = new(true)
		}
		tasks = append(tasks, definition)
	}
	var passesOver *int
	marker := ""
	if passing {
		passesOver, marker = snapshot.Plan.Version, fmt.Sprintf("%s %d %s", issue, generation, planChoiceKey(*snapshot.Plan))
		if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2::text) and event_id <> $3`,
				planPassingOverSource, issue+" ", marker); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, planPassingOverSource, marker)
			return err
		}); err != nil {
			return err
		}
	}
	written, err := plans.PutTaskPlan(ctx, issue, workflow.PlanID(issue, generation), dispatch.TaskPlanWrite{
		Generation: generation, Source: "default", Group: group, Tasks: tasks,
		PlanAttempt: attempt, ArchitectSession: selected.architectSession, PassesOverVersion: passesOver,
	})
	switch {
	case err != nil || !passing:
		return err
	case written.Source == record.PlanSourceDefault:
		return w.tellPassedOverPlans(ctx, issue, written)
	case written.Source == record.PlanSourceOwner && written.ArtifactID != nil && written.Version != nil &&
		planChoiceKey(written) == planChoiceKey(*snapshot.Plan):
		return w.tellOwnerPlanKept(ctx, issue, written, ownerPlanKeptWhy(snapshot), generation)
	}
	return store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = $2`, planPassingOverSource, marker)
		return err
	})
}

const (
	planPassingOverSource = "task-plan-passing-over"
	planNotTakenSource    = "task-plan-not-taken"
	planKeptSource        = "task-plan-kept"
)

func (w *workflowRuntime) tellPassedOverPlans(ctx context.Context, issue string, selected dispatch.WorkflowPlan) error {
	return w.tellPlanChoice(ctx, issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		rows, err := tx.Query(ctx, `select substr(event_id, length($2::text) + 1) from processed_events
			where source = $1 and starts_with(event_id, $2::text)`, planPassingOverSource, issue+" ")
		if err != nil {
			return false, err
		}
		markers, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return false, err
		}
		var settled, passed []string
		for _, body := range markers {
			generation, choice := passingOverMarker(body)
			if generation > selected.Generation {
				continue
			}
			settled = append(settled, issue+" "+body)
			if generation == selected.Generation && selected.ID == workflow.PlanID(issue, uint64(generation)) {
				passed = append(passed, choice)
			}
		}
		if len(settled) == 0 {
			return false, nil
		}
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and event_id = any($2)`,
			planPassingOverSource, settled); err != nil || len(passed) == 0 {
			return false, err
		}
		assignments, err := w.records.AssignmentsFor(ctx, tx, []string{issue})
		if err != nil {
			return false, err
		}
		group := intake.GroupClause(issue, experiment.GroupOf(assignments[issue]))
		queued := false
		for _, key := range passed {
			_, rest, _ := strings.Cut(key, "/")
			cut := strings.LastIndex(rest, "/")
			told, err := w.queuePlanChoiceOnce(ctx, tx, issue, planNotTakenSource, key, fmt.Sprintf(
				"The first step of %s took no plan: version %s of document %s. %s", issue, rest[cut+1:], rest[:max(cut, 0)], group))
			if err != nil {
				return false, err
			}
			queued = queued || told
		}
		return queued, nil
	})
}

func ownerPlanKeptWhy(snapshot dispatch.WorkflowSnapshot) string {
	var started []string
	for _, attempt := range snapshot.Attempts {
		if task := cmp.Or(attempt.Task, attempt.TaskKey); !slices.Contains(started, task) {
			started = append(started, task)
		}
	}
	slices.Sort(started)
	const rule = "Legion passes over an owner plan only while the issue has no task attempt and no recorded step."
	switch len(started) {
	case 0:
		return "Dispatch kept it because the issue has a task attempt or a recorded step, and " + rule
	case 1:
		return "The issue's task " + started[0] + " has a task attempt, and " + rule
	}
	return "The issue's tasks " + strings.Join(started, ", ") + " have task attempts, and " + rule
}

func (w *workflowRuntime) tellOwnerPlanKept(ctx context.Context, issue string, kept dispatch.WorkflowPlan, why string, generation uint64) error {
	reason := fmt.Sprintf("Legion kept the owner plan instead of taking the experiment's default steps: version %d of document %s. %s",
		*kept.Version, *kept.ArtifactID, why)
	return w.tellPlanChoice(ctx, issue, func(ctx context.Context, tx pgx.Tx) (bool, error) {
		if _, err := tx.Exec(ctx, `delete from processed_events where source = $1 and starts_with(event_id, $2::text)`,
			planPassingOverSource, issue+" "); err != nil {
			return false, err
		}
		queued, err := w.queuePlanChoiceOnce(ctx, tx, issue, planKeptSource, issue+" "+planChoiceKey(kept), reason)
		if err != nil || !queued {
			return false, err
		}
		return true, w.records.MarkOwnerPlanSelected(ctx, tx, issue, generation)
	})
}

func (w *workflowRuntime) tellPlanChoice(ctx context.Context, issue string, write func(context.Context, pgx.Tx) (bool, error)) error {
	var queued bool
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		queued, err = write(ctx, tx)
		return err
	}); err != nil {
		return err
	}
	if queued {
		w.wakeOutbox(issue, record.OutboxKindNotice)
	}
	return nil
}

func (w *workflowRuntime) queuePlanChoiceOnce(ctx context.Context, tx pgx.Tx, issue, source, key, reason string) (bool, error) {
	tag, err := tx.Exec(ctx, `insert into processed_events (source, event_id) values ($1, $2) on conflict do nothing`, source, key)
	if err != nil || tag.RowsAffected() == 0 {
		return false, err
	}
	row, err := record.NewOutboxRow(issue, record.Notice{Kind: "plan-not-taken", Role: claim.RoleArchitect, Reason: reason}, w.clockNow())
	if err != nil {
		return false, err
	}
	return true, w.records.Enqueue(ctx, tx, row)
}

func closesDelivered(snapshot dispatch.WorkflowSnapshot) bool {
	if !snapshot.Open || snapshot.Status == record.DoneStatus || len(snapshot.Tasks) == 0 || len(snapshot.PullRequests) == 0 {
		return false
	}
	backlog := snapshot.Status == "backlog"
	releasedResults := make(map[string]string)
	attempts := make(map[string]dispatch.WorkflowAttempt, len(snapshot.Attempts))
	for _, attempt := range snapshot.Attempts {
		attempts[attempt.ID] = attempt
		if backlog && attempt.PassStands && attempt.TaskKey != "" {
			if _, duplicate := releasedResults[attempt.TaskKey]; duplicate || attempt.Current {
				releasedResults[attempt.TaskKey] = ""
			} else {
				releasedResults[attempt.TaskKey] = attempt.ID
			}
		}
	}
	type pullKey struct {
		repository string
		number     int
	}
	joined := make(map[pullKey]bool)
	delivered := false
	for _, slot := range snapshot.Tasks {
		if slot.Cancelled || legacyProductionTask(slot.Key) {
			continue
		}
		if backlog && slot.ID == slot.Key && strings.HasPrefix(slot.Key, claim.RetroTaskPrefix) &&
			slot.Serves != nil && *slot.Serves != "" && slot.MergeOccurrence != nil && *slot.MergeOccurrence != "" {
			continue
		}
		id := slot.Attempt
		if backlog && id == "" && !slot.Ready && !slot.LaunchReady && slot.ClosedAt == nil && slot.ReleaseID == "" {
			id = releasedResults[slot.Key]
		}
		attempt, held := attempts[id]
		if id == "" || !held {
			return false
		}
		proven := false
		if backlog && slot.DeliveryReady != nil {
			if !*slot.DeliveryReady {
				return false
			}
			if pull := taskCloseReportedPull(attempt); slot.Key != "" && slot.Key == attempt.TaskKey &&
				pull != nil && pull.Repository != "" && pull.Number > 0 {
				joined[pullKey{strings.ToLower(pull.Repository), pull.Number}] = true
				proven = true
			}
		}
		if !proven && !attempt.Delivered && !attempt.PassStands {
			return false
		}
		delivered = delivered || proven || attempt.Delivered
	}
	for _, pull := range snapshot.PullRequests {
		if pull.State != "merged" || !pull.Protected && !joined[pullKey{strings.ToLower(pull.Repository), pull.Number}] {
			return false
		}
	}
	for _, set := range snapshot.Checks {
		if !set.Current {
			continue
		}
		for _, check := range set.Checks {
			if check.State != "yes" {
				return false
			}
		}
	}
	return delivered
}

func taskCloseReportedPull(attempt dispatch.WorkflowAttempt) *report.ResultPullRequest {
	if attempt.Report == nil {
		return nil
	}
	if attempt.Report.PullRequest != nil {
		return attempt.Report.PullRequest
	}
	for _, launch := range attempt.Launches {
		if place := launch.Placement; launch.Number == attempt.Report.Launch && place != nil {
			return &report.ResultPullRequest{Repository: place.Repository, Number: place.PullRequest}
		}
	}
	return nil
}

func (w *workflowRuntime) reopenedRootCloseWaits(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	if !snapshot.Open || !snapshot.Labeled || snapshot.Parent != nil {
		return false, nil
	}
	root, err := w.recordOf(ctx, snapshot.Issue)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) {
		return false, err
	}
	snapshot = workflowReadmissionForIssue(snapshot, root)
	if snapshot.People != nil && snapshot.People.Status.Value == snapshot.Status &&
		(snapshot.Status == "todo" || intake.TaskIssueParked(snapshot.Status)) {
		move := snapshot.People.Status.Changed
		if move != nil && move.Actor.Person() && move.Actor.ID != "" {
			if root.VerifiedClosedRoot() {
				return true, nil
			}
			if root.TaskRootNeedsHistory(move.Sequence) {
				closed, err := intake.ReadUnobservedTaskClose(ctx, w.dispatch.EventsPage, root.Key, root.LastDispatchSeq, move.Sequence)
				if err != nil || closed.Event != 0 {
					return closed.Event != 0, err
				}
			}
		}
	}
	readmitted := root.Readmitted()
	if root.ClosedOnChecksAt == nil || !record.OnNextChange(*root) || readmitted == nil || readmitted.Seq <= 0 {
		return false, nil
	}
	if plan := snapshot.Plan; plan != nil && plan.Source == record.PlanSourceOwner && plan.Generation == int64(root.Generation) {
		return false, nil
	}
	if root.Status != "todo" {
		project, err := claim.ProjectToken(root.Project)
		if err != nil {
			return false, err
		}
		served, err := store.ReadOnly(ctx, w.pool, "read whether the reopened root architect has finished its turn", func(ctx context.Context, tx pgx.Tx) (bool, error) {
			generation, entry, err := w.records.ArchitectServed(ctx, tx, project, root.Tree)
			if err != nil || generation != root.ArchitectGeneration() || entry == 0 {
				return false, err
			}
			rows, err := w.records.Phases(ctx, tx, root.Key)
			return entry == record.ArchitectRow(rows).Entry, err
		})
		if err != nil || served {
			return false, err
		}
	}
	if fact := intake.TaskReadmissionFact(snapshot); fact != nil && fact.Todo != nil && fact.Todo.Seq == readmitted.Seq {
		change, move, err := intake.ReadTaskIssueChange(ctx, w.dispatch.IssueEvent, intake.IssueHint{
			Issue: root.Key, Event: fact.Todo.ID, Revision: readmitted.Seq, Kind: "issue.updated",
		})
		controller := change.Reopened && move.ControllerStatusMove && !move.DaemonActor
		if err != nil || !move.StatusChanged || move.Status != "todo" || (move.DispatchUser() == "" && !controller) {
			return false, err
		}
	} else {
		move, err := intake.ReadNewestStatusChangeThrough(ctx, w.dispatch.EventsPage, root.Key, readmitted.Seq-1, readmitted.Seq)
		if err != nil || move == nil || move.Status != "todo" || move.Person() == "" {
			return false, err
		}
	}
	w.log.Info("issue worker: reopened root waits for its architect before automatic close",
		"issue", snapshot.Issue, "revision", snapshot.Revision, "generation", root.Generation)
	return true, nil
}

func (w *workflowRuntime) readAutomaticCloseWait(ctx context.Context, issue dispatch.Issue) (held, recheck bool, err error) {
	recorded, err := w.recordOf(ctx, issue.Key)
	if err != nil || recorded == nil || !claim.IsTreeRoot(recorded.Key, recorded.Tree) {
		return false, false, err
	}
	snapshot, err := w.taskIssues.workflowSnapshot(ctx, issue.Key)
	if err != nil {
		return false, false, fmt.Errorf("read the workflow of %s before its queued close: %w", issue.Key, err)
	}
	if snapshot.Revision != issue.LastSeq {
		return false, true, nil
	}
	held, err = w.reopenedRootCloseWaits(ctx, snapshot)
	return held, false, err
}

func (w *workflowRuntime) closeDelivered(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if w.engine == nil || !closesDelivered(snapshot) {
		return nil
	}
	if held, err := w.reopenedRootCloseWaits(ctx, snapshot); err != nil || held {
		return err
	}
	pulls := make([]record.PullRequest, 0, len(snapshot.PullRequests))
	for _, pull := range snapshot.PullRequests {
		if pull.Protected {
			pulls = append(pulls, record.PullRequest{Repo: pull.Repository, Number: pull.Number})
		}
	}
	return store.TransactScoped(ctx, w.pool, "ask the close of a delivered issue", treelock.Exclusive(), func(ctx context.Context, tx pgx.Tx) error {
		if len(pulls) != 0 {
			if err := w.engine.DeliverRunAtMerge(ctx, tx, snapshot.Issue, pulls); err != nil {
				return err
			}
		}
		return w.engine.CloseDelivered(ctx, tx, snapshot.Issue, snapshot.Status)
	})
}
