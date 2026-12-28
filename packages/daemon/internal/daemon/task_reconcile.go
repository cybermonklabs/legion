package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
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
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	apply             func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error
	prepare           func(context.Context, string) error
	lifecycleHandlers []intake.Handler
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
	// bootPass is the boot whose first roster pass still owes its durable mark, and pass counts the
	// reconciles that pass offers while it reads the roster.
	bootPass int64
	pass     *rosterPass

	// The notice composition offers delivery only while this exact parent task owns the remedy.
	offerClosedChildCheckNotice func(context.Context, pgx.Tx, string, record.ClosedChildCheckNotice) error
}

func newTaskIssueQueue(w *workflowRuntime, client dispatch.TaskIssueClient, apply func(context.Context, dispatch.WorkflowSnapshot, intake.IssueHint) error) (*taskIssueQueue, error) {
	workers, err := engine.New(engine.Config{Pool: w.pool.PG(), Project: w.dispatchProject, Log: w.log, Now: w.clockNow})
	if err != nil {
		return nil, err
	}
	return &taskIssueQueue{engine: workers, work: w, client: client, apply: apply, issues: make(map[string]*pendingTaskIssue),
		outside: make(taskIssueLinks), teamSources: make(taskIssueLinks), room: make(chan struct{}), roster: make(chan struct{}, 1)}, nil
}

func (q *taskIssueQueue) offer(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
	if q.life != nil {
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
	if hint.Reload && pending.reload != nil {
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
	accepted, err := q.engine.Offer(ctx, task, func(_ engine.Done, err error) {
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
		if hint.Reload {
			pending.reload = item
		}
	}
	q.mu.Unlock()
	if err != nil && !errors.Is(err, context.Canceled) {
		q.work.log.Error("could not schedule an issue notification", "issue", hint.Issue, "error", err)
	}
	return accepted
}

func (q *taskIssueQueue) reconcile(ctx context.Context, hint intake.IssueHint) error {
	if q.prepare != nil && claim.KeyOfProject(q.work.dispatchProject, hint.Issue) {
		if err := q.prepare(ctx, hint.Issue); err != nil {
			return err
		}
	}
	snapshot, err := q.client.WorkflowSnapshot(ctx, hint.Issue)
	if err != nil {
		if dispatch.Missing(err) {
			return nil
		}
		return err
	}
	if snapshot.Issue != hint.Issue {
		return fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, hint.Issue)
	}
	if snapshot.Revision < hint.Revision {
		return fmt.Errorf("workflow of %s is at revision %d, need at least %d", hint.Issue, snapshot.Revision, hint.Revision)
	}
	if !snapshot.PositionalPlan() {
		ctx = blockers.WithNativeAdmission(ctx, func(_ context.Context, key string) bool { return key == snapshot.Issue })
		snapshot.Admission.BlockedBy = nil
	}
	var resumed bool
	if snapshot.Project == q.work.dispatchProject {
		if snapshot.Open && snapshot.Status == "todo" && snapshot.Parent != nil {
			resumed, err = q.recoverTaskChildTodo(ctx, snapshot)
			if err != nil {
				return err
			}
		}
		if !snapshot.Open && snapshot.Status == record.DoneStatus && snapshot.Parent != nil && !snapshot.PositionalPlan() {
			if err := q.recoverVerifiedTaskChildClose(ctx, snapshot); err != nil {
				return err
			}
		}
		switch {
		case hint.Kind == "artifact.approved" && snapshot.Open && snapshot.Plan != nil:
			err = q.noticeVerificationBranchEntries(ctx, snapshot, hint)
		case snapshot.Parent == nil && (hint.Kind == "result.retracted" || snapshot.Status == record.DoneStatus &&
			(hint.Kind == "issue.closed" || hint.Kind == "result.recorded")):
			err = q.applyTaskCloseObservation(ctx, hint, snapshot)
		case snapshot.Parent != nil && (hint.Kind == "result.retracted" || !snapshot.Open &&
			snapshot.Status == record.DoneStatus && hint.Kind == "result.recorded"):
			err = q.applyTaskChildResult(ctx, snapshot, hint)
		case hint.Lifecycle && !resumed:
			resumed, err = q.applyLifecycle(ctx, snapshot, hint)
		case !hint.Lifecycle && taskSnapshotStops(snapshot):
			// A read that shows a stop no delivered event applied takes it from the current facts (R53).
			err = q.recoverTaskStopFromRead(ctx, snapshot)
		case hint.Reload && snapshot.Open && snapshot.Status == "todo" && snapshot.Parent == nil && snapshot.Labeled:
			var history *intake.TaskRootHistoryRead
			history, resumed, err = q.recoverTaskRootReopen(ctx, snapshot)
			if errors.Is(err, errTaskRootAdmissionMoved) {
				return nil
			}
			if history != nil {
				q.work.wakeIssueReconcile(snapshot.Issue)
			}
		}
		if err != nil {
			return err
		}
	}
	outside, err := q.rememberOutsideTeams(ctx, snapshot)
	if err != nil {
		return err
	}
	if snapshot.Project != q.work.dispatchProject {
		if !outside {
			return nil
		}
		snapshot = outsideSourceSnapshot(q.work.dispatchProject, snapshot)
		if snapshot.PlanTask == nil && len(snapshot.Tasks) == 0 {
			return nil
		}
	}
	if snapshot.Project == q.work.dispatchProject {
		if err := q.work.resumeProjectTaskReleases(ctx, q.client, snapshot); err != nil {
			return err
		}
	}
	if snapshot.Project == q.work.dispatchProject && !hint.Reload && !resumed {
		for _, source := range q.outsideOfTeam(snapshot.Issue) {
			q.wakeOutsideIssue(source)
		}
	}
	if err := q.applyTriageLabel(ctx, hint); err != nil {
		return err
	}
	return q.apply(ctx, snapshot, hint)
}

func (q *taskIssueQueue) configureIntake(spec *intake.ConsumerSpec) {
	q.work.engine.UseTaskSynchronize()
	spec.OutsideIssue = q.tracksOutsideIssue
	spec.HandoffIssue = q.offer
	spec.DispatchGap = q.requestRoster
	spec.SelectedTaskWorkflow = q.selectedTaskWorkflow
}

func (q *taskIssueQueue) selectedTaskWorkflow(ctx context.Context, issue string) (bool, error) {
	snapshot, err := q.client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return false, err
	}
	if snapshot.Issue != issue || snapshot.Project != q.work.dispatchProject {
		return false, fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, issue)
	}
	return snapshot.Plan != nil, nil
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
	var keepAttempt func(string)
	keepAttempt = func(id string) {
		if id == "" || needed[id] {
			return
		}
		needed[id] = true
		if attempt, found := taskAttemptOf(source, id); found {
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
	for _, attempt := range source.Attempts {
		if needed[attempt.ID] {
			filtered.Attempts = append(filtered.Attempts, attempt)
		}
	}
	return filtered
}

func taskSlots(snapshot dispatch.WorkflowSnapshot) []dispatch.WorkflowTaskSlot {
	if snapshot.PlanTask == nil {
		return snapshot.Tasks
	}
	return append(slices.Clone(snapshot.Tasks), *snapshot.PlanTask)
}

func outsideAttemptMatches(project, source string, slot dispatch.WorkflowTaskSlot, attempt dispatch.WorkflowAttempt) bool {
	return attempt.TeamProject == project && attempt.TeamIssue != source && claim.IsIssueKey(attempt.TeamIssue) &&
		claim.KeyOfProject(project, attempt.TeamIssue) && attempt.TeamRun != "" && attempt.TeamRun == slot.TeamRun &&
		slot.Key != "" && attempt.TaskKey == slot.Key &&
		(attempt.Current || slot.Cancelled || slot.ClosedAt != nil && slot.ReleaseID != "")
}

func holdsOwnPlan(team dispatch.WorkflowSnapshot, project, run string) bool {
	plan := team.PlanTask
	if team.Project != project || !team.Open || plan == nil || plan.Key != "@plan" ||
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

func (q *taskIssueQueue) recoverVerifiedTaskChildClose(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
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
	closed, err := intake.ReadVerifiedTaskChildClosure(ctx, q.work.dispatch.IssueEvent, snapshot)
	if err != nil || closed.Event == 0 {
		return err
	}
	return q.applyTaskCloseFact(ctx, snapshot, closed.Event, closed.Fact)
}

func (q *taskIssueQueue) applyTaskCloseObservation(ctx context.Context, hint intake.IssueHint, snapshot dispatch.WorkflowSnapshot) error {
	fact, err := intake.ReadTaskIssueFact(ctx, q.work.dispatch.IssueEvent, hint)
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
		if err := q.catchUpTaskClosedPeriod(ctx, snapshot, hint.Revision-1); err != nil {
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

func (q *taskIssueQueue) applyTaskChildResult(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) error {
	fact, err := intake.ReadTaskIssueFact(ctx, q.work.dispatch.IssueEvent, hint)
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
	close, err := intake.ReadTaskChildClose(ctx, q.work.dispatch.IssueEvent, snapshot, *local, result)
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

func (q *taskIssueQueue) catchUpTaskClosedPeriod(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64) error {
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
	if err != nil {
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
	if closed, ok := fact.(intake.DispatchIssue); ok && closed.VerifiedCloseAt != nil && closed.Parent == "" &&
		snapshot.Issue == closed.Key && snapshot.Parent == nil && snapshot.Status == record.DoneStatus && !snapshot.Open {
		closed.TaskCloseRetros = heldTaskCloseRetros(snapshot)
		fact = closed
	}
	return q.applyTaskCloseFactFrom(ctx, "dispatch", id, fact)
}

func heldTaskCloseRetros(snapshot dispatch.WorkflowSnapshot) []intake.TaskCloseRetro {
	var retros []intake.TaskCloseRetro
	for _, slot := range snapshot.Tasks {
		if slot.Role != string(claim.RoleRetro) || !strings.HasPrefix(slot.Key, "generated/retro/") ||
			slot.Serves == nil || *slot.Serves == "" || !slot.LaunchReady || slot.Cancelled || slot.ClosedAt != nil ||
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
		retros = append(retros, intake.TaskCloseRetro{
			TaskLaunch: claim.TaskLaunch{Issue: snapshot.Issue, Task: slot.Key, Attempt: attempt.ID, Launch: launch.Number},
			TeamRun:    attempt.TeamRun,
			Session:    launch.Session,
		})
	}
	return retros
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

var errTaskRootAdmissionMoved = errors.New("the current issue is no longer a labeled root at todo")

func (q *taskIssueQueue) recoverTaskRootReopen(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (*intake.TaskRootHistoryRead, bool, error) {
	through := snapshot.Revision
	issue, err := store.ReadOnly(ctx, q.work.pool, "read the root before recovering its reopen", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return record.NewStore().Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || issue == nil {
		return nil, false, err
	}
	closeRevision, closedAt := issue.LastDispatchSeq, issue.ClosedOnChecksAt
	var closed intake.TaskCloseObservation
	if !issue.VerifiedClosedRoot() {
		if !issue.TaskRootNeedsHistory(through) {
			return nil, false, nil
		}
		closed, err = intake.ReadUnobservedTaskClose(ctx, q.work.dispatch.EventsPage, issue.Key, issue.LastDispatchSeq, through)
		if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
			return nil, false, errTaskRootAdmissionMoved
		}
		if err != nil {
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
	recovered, err := intake.ReadTaskReopenRecovery(ctx, q.work.dispatch.EventsPage, issue.Key, closeRevision, through, *closedAt)
	if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
		return nil, false, errTaskRootAdmissionMoved
	}
	if err != nil {
		return nil, false, err
	}
	if err := q.checkTaskRootAdmission(ctx, snapshot); err != nil {
		return nil, false, err
	}
	if err := q.applyRecoveredTaskClosedPeriod(ctx, closed, recovered); err != nil {
		return nil, false, err
	}
	resumed, err := q.applyTaskLifecycle(ctx, snapshot, recovered.Hint, recovered.Change, recovered.Issue, true)
	return nil, resumed, err
}

func (q *taskIssueQueue) checkTaskRootAdmission(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || !snapshot.Labeled || snapshot.Status != "todo" {
		return errTaskRootAdmissionMoved
	}
	current, err := q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision)
	if err != nil {
		return err
	}
	if current.Parent != nil || !current.HandedOver {
		return errTaskRootAdmissionMoved
	}
	return nil
}

func (q *taskIssueQueue) applyRecoveredTaskClosedPeriod(ctx context.Context, closed intake.TaskCloseObservation, recovered intake.TaskReopenRecovery) error {
	if closed.Event != 0 {
		if err := q.applyTaskCloseFactFrom(ctx, "dispatch", closed.Event, closed.Fact); err != nil {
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
	return nil
}

func (q *taskIssueQueue) recoverVerifiedCloseBeforeTaskStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, through int64) (*intake.TaskRootHistoryRead, error) {
	issue, err := store.ReadOnly(ctx, q.work.pool, "read a root before its stop", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || issue == nil || issue.VerifiedClosedRoot() || !issue.TaskRootNeedsHistory(through) {
		return nil, err
	}
	closed, err := intake.ReadUnobservedTaskClose(ctx, q.work.dispatch.EventsPage, issue.Key, issue.LastDispatchSeq, through)
	if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	current, err := q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision)
	if err != nil || current.Parent != nil {
		return nil, err
	}
	if closed.Event == 0 {
		return &intake.TaskRootHistoryRead{After: issue.LastDispatchSeq, Through: through}, nil
	}
	fact := closed.Fact.(intake.DispatchIssue)
	recovered, err := intake.ReadTaskReopenProgress(ctx, q.work.dispatch.EventsPage, issue.Key, fact.Seq, through, *fact.VerifiedCloseAt)
	if errors.Is(err, intake.ErrTaskRootMembershipChanged) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	current, err = q.work.taskRootIssueAt(ctx, snapshot.Issue, snapshot.Project, snapshot.Status, snapshot.Revision)
	if err != nil || current.Parent != nil {
		return nil, err
	}
	return nil, q.applyRecoveredTaskClosedPeriod(ctx, closed, recovered)
}

func taskLifecycleStops(snapshot dispatch.WorkflowSnapshot, change intake.TaskIssueLifecycle) bool {
	return change.RemovedLabel && !snapshot.Labeled || change.Parked && (dispatch.Parked(snapshot.Status) || snapshot.Status == "triage")
}

func (q *taskIssueQueue) recoverTaskChildTodo(ctx context.Context, snapshot dispatch.WorkflowSnapshot) (bool, error) {
	local, err := store.ReadOnly(ctx, q.work.pool, "read the bound child before recovering its reopen", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
		return q.work.records.Issue(ctx, tx, snapshot.Issue)
	})
	if err != nil || local == nil {
		return false, err
	}
	reopen, err := intake.ReadTaskChildReopen(ctx, q.work.dispatch.IssueEvent, q.work.dispatch.EventsPage, snapshot, *local)
	if err != nil || reopen == nil {
		return false, err
	}
	ctx = intake.WithTaskChildReopen(ctx, reopen)
	return q.applyTaskLifecycle(ctx, snapshot, reopen.Hint, reopen.Change, reopen.Issue, false)
}

func (q *taskIssueQueue) applyLifecycle(ctx context.Context, snapshot dispatch.WorkflowSnapshot, hint intake.IssueHint) (bool, error) {
	change, fact, err := intake.ReadTaskIssueLifecycle(ctx, q.work.dispatch.IssueEvent, hint)
	if err != nil {
		return false, err
	}
	if snapshot.Open && snapshot.Parent == nil && taskLifecycleStops(snapshot, change) {
		history, err := q.recoverVerifiedCloseBeforeTaskStop(ctx, snapshot, hint.Revision)
		if err != nil {
			return false, err
		}
		fact.TaskRootHistory = history
	}
	if change.Resumed && snapshot.Open && snapshot.Parent == nil && !dispatch.Parked(snapshot.Status) && snapshot.Status != "triage" {
		history, resumed, err := q.recoverTaskRootReopen(ctx, snapshot)
		if errors.Is(err, errTaskRootAdmissionMoved) {
			return false, nil
		}
		if resumed || err != nil {
			return resumed, err
		}
		if history != nil && history.Through != fact.Seq {
			superseded, err := intake.TaskAdmissionSuperseded(ctx, q.work.dispatch.EventsPage, fact.Key, fact.Seq, history.Through)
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
	parked := dispatch.Parked(snapshot.Status) || snapshot.Status == "triage"
	stop := taskLifecycleStops(snapshot, change)
	ownResume, err := q.sessionResumesOwnStop(ctx, snapshot, change)
	if err != nil {
		return false, err
	}
	resume := (change.Resumed || ownResume) && !parked
	if !snapshot.Open || !stop && !resume {
		return false, nil
	}
	if err := q.work.catchUpPendingOwnWrite(ctx, fact); err != nil {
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
	if resume && (change.Reopened || recovered) && snapshot.Parent == nil {
		if !recovered {
			if err := q.catchUpTaskClosedPeriod(ctx, snapshot, hint.Revision-1); err != nil {
				return false, err
			}
		}
		ctx = intake.WithTaskRootReopen(ctx, fact.Key, fact.Seq)
	}
	resumeStopped := resume && (snapshot.Parent != nil || fact.DispatchUser() != "")
	event := intake.DispatchEventID(hint.Event)
	var targets []string
	var stoppedSources map[string][]string
	var resumedSources []string
	if stop {
		targets, err = q.lifecycleIssues(ctx, hint.Issue)
		if err != nil {
			return false, err
		}
		stoppedSources = make(map[string][]string, len(targets))
		for _, target := range targets {
			sources, err := q.outsideSourcesForTeam(ctx, target)
			if err != nil {
				return false, err
			}
			stoppedSources[target] = sources
		}
	} else if resumeStopped {
		resumedSources, err = q.requireStopRelease(ctx, snapshot, event)
		if err != nil {
			return false, err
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
	records := q.work.records
	var changed []string
	write := taskLifecycleWrite(func(ctx context.Context, tx pgx.Tx) (err error) {
		// Recovery takes admission before changing the issue or its Dispatch copy.
		if err := store.LockAdmission(ctx, tx); err != nil {
			return err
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
		switch {
		case stop:
			changed, err = records.MarkStoppedBy(ctx, tx, targets, hint.Issue, change.Actor)
		case resumeStopped && change.Resumed:
			changed, err = records.ResumeStopped(ctx, tx, hint.Issue)
		case resumeStopped:
			changed, err = records.ResumeOwnStop(ctx, tx, hint.Issue, change.Actor)
		}
		return err
	})
	// Apply the issue fact in the same transaction as its stop marker so
	// the mirror and admission see the status even after a restart.
	handlers := append([]intake.Handler{write}, q.lifecycleHandlers...)
	source := "dispatch"
	if hint.Event == 0 {
		// A stop taken from a read of current facts has no Dispatch event: it is applied once per
		// issue revision it read.
		source, event = taskStopReadSource, fmt.Sprintf("stop:%s:%d", hint.Issue, hint.Revision)
	}
	if _, err := intake.ApplyFact(ctx, q.work.pool, source, event, fact, handlers...); err != nil {
		return false, err
	}
	for _, key := range changed {
		for _, source := range stoppedSources[key] {
			q.trackOutsideIssue(source, key)
		}
		sources := resumedSources
		if stop {
			sources = q.outsideOfTeam(key)
		}
		for _, source := range sources {
			q.wakeOutsideIssue(source)
		}
		if key == hint.Issue {
			continue
		}
		q.wakeLifecycleIssue(ctx, key)
	}
	return resume, nil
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
func (q *taskIssueQueue) recoverTaskStopFromRead(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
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
	_, err = q.recoverTaskStop(ctx, snapshot, intake.ObservedIssue(issue))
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
// at work (R36, R53). It applies the issue fact read with the stop, as applyLifecycle applies the
// event's. The stop keeps the actor the workflow names for the current status (stopActorOfRead).
func (q *taskIssueQueue) recoverTaskStop(ctx context.Context, snapshot dispatch.WorkflowSnapshot, fact intake.DispatchIssue) (bool, error) {
	if snapshot.Project != q.work.dispatchProject || fact.Key != snapshot.Issue || fact.Seq != snapshot.Revision || fact.Status != snapshot.Status {
		return false, nil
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
	if snapshot.Parent == nil {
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
	return true, nil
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

type taskLifecycleWrite func(context.Context, pgx.Tx) error

func (fn taskLifecycleWrite) Apply(ctx context.Context, tx pgx.Tx, _ intake.Fact) (intake.Result, error) {
	return intake.Result{}, fn(ctx, tx)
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
	pending, err := q.stopGrantPending(ctx, snapshot, snapshot.Tasks, team)
	if err != nil {
		return nil, err
	}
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
	if pending {
		return nil, fmt.Errorf("resume of %s waits for its task custody to be released", snapshot.Issue)
	}
	return sources, nil
}

func (q *taskIssueQueue) stopGrantPending(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slots []dispatch.WorkflowTaskSlot, team string) (bool, error) {
	for _, slot := range slots {
		if slot.Cancelled || slot.Attempt == "" || slot.TeamRun != team {
			continue
		}
		if slot.ClosedAt == nil {
			return true, nil
		}
		ended, err := q.work.closedTaskGrantEnded(ctx, snapshot, slot)
		if err != nil || !ended {
			return !ended, err
		}
	}
	return false, nil
}

func (q *taskIssueQueue) wakeLifecycleIssue(ctx context.Context, issue string) {
	read := intake.IssueHint{Issue: issue, Reload: true}
	if !q.offer(ctx, read, q.retryAfter(ctx, read)) && ctx.Err() == nil {
		q.deferRead(read)
	}
}

func (q *taskIssueQueue) lifecycleIssues(ctx context.Context, source string) ([]string, error) {
	targets := []string{source}
	seen := map[string]bool{source: true}
	for i := 0; i < len(targets); i++ {
		parent := targets[i]
		children, err := q.work.dispatch.ListChildren(ctx, parent)
		if err != nil {
			return nil, fmt.Errorf("read Dispatch children of %s for the stop or resume of %s: %w", parent, source, err)
		}
		for _, child := range children {
			if seen[child.Key] || !claim.KeyOfProject(q.work.dispatchProject, child.Key) {
				continue
			}
			seen[child.Key] = true
			targets = append(targets, child.Key)
		}
	}
	return targets, nil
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
		err := q.readRoster(ctx)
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
	return q.retryRoster || len(q.retryReads) != 0
}

func (q *taskIssueQueue) retry(ctx context.Context) {
	q.mu.Lock()
	roster, reads := q.retryRoster, q.retryReads
	q.retryRoster, q.retryReads = false, nil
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
	listedSeq := make(map[string]int64, len(listed))
	for _, issue := range listed {
		listedSeq[issue.Key] = issue.LastSeq
		if issue.HandedOver && issue.Status != "done" && !dispatch.Parked(issue.Status) {
			kept[issue.Key] = issue.LastSeq
		}
	}
	held, err := q.heldHandedOverIssues(ctx)
	if err != nil {
		return err
	}
	for _, key := range held {
		if _, exists := kept[key]; !exists {
			if _, shown := listedSeq[key]; !shown {
				listed = append(listed, dispatch.IssueSummary{Key: key})
			}
			kept[key] = listedSeq[key]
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

// heldHandedOverIssues names the open issues of the project that the daemon still holds as handed over
// and that no stop holds. The gap's roster read offers them besides the listing's: the listing no
// longer shows an issue whose legion label was removed as handed over, and a waiting root holds no
// slot, so when that removal's event is lost nothing else reads the issue, and it would start on the
// next free slot (R36 spec.md:293, R53 :417). It names no issue the daemon does not hold.
func (q *taskIssueQueue) heldHandedOverIssues(ctx context.Context) ([]string, error) {
	return store.ReadOnly(ctx, q.work.pool, "read the issues the daemon holds as handed over", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
		rows, err := tx.Query(ctx, `select key from issues
			where project = $1 and handed_over and status <> 'done' and stopped_by = '' order by key`, q.work.dispatchProject)
		if err != nil {
			return nil, err
		}
		return pgx.CollectRows(rows, pgx.RowTo[string])
	})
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
	for issue, revision := range sources {
		q.offerRosterIssue(ctx, issue, revision)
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

func (q *taskIssueQueue) enqueue(ctx context.Context, hint intake.IssueHint, complete func(error)) error {
	if !claim.KeyOfProject(q.work.dispatchProject, hint.Issue) && !q.tracksOutsideIssue(hint.Issue) {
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

func (w *workflowRuntime) wakeTaskIssue(ctx context.Context, issue string) error {
	hint := intake.IssueHint{Issue: issue, Reload: true}
	return w.taskIssues.enqueue(ctx, hint, w.taskIssues.retryAfter(w.life, hint))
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
}

func (w *workflowRuntime) applyTaskSnapshot(ctx context.Context, snapshot dispatch.WorkflowSnapshot, plans dispatch.TaskPlanClient, defaults []taskgraph.Role) error {
	if err := w.settleTaskDeliveries(ctx, snapshot); err != nil {
		return err
	}
	outsideErr := w.applyOutsideTasks(ctx, snapshot, plans)
	if snapshot.Project != w.dispatchProject {
		return outsideErr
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
	local, err := w.readLocalTaskIssueFacts(ctx, snapshot.Issue)
	if err != nil {
		return err
	}
	managed := snapshot.Labeled || snapshot.Parent != nil
	waitingForAdmission := !local.admitted && (snapshot.Admission.Eligible || snapshot.Status == "todo" && managed)
	admittedWithBlockers := local.admitted && snapshot.Open && !snapshot.Admission.Eligible
	if local.stoppedBy == "" && (waitingForAdmission || admittedWithBlockers) {
		w.wakeIssueReconcile(snapshot.Issue)
	}
	facts, slots, waitingOn := taskGraphInputs(snapshot, local, team, w.clockNow())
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
	for _, action := range taskgraph.Decide(facts) {
		var err error
		switch action.Kind {
		case taskgraph.SelectDefault:
			err = w.selectDefaultTaskPlan(ctx, plans, snapshot, uint64(max(1, local.generation)), defaults)
		case taskgraph.Launch:
			err = w.launchSelectedTask(ctx, snapshot, slots[action.Task])
		case taskgraph.Release:
			err = w.releaseSelectedTask(ctx, snapshot, slots[action.Task])
		case taskgraph.RequestClose:
			err = w.requestSettledTaskClose(ctx, snapshot)
		}
		if err != nil {
			failures = append(failures, err)
		}
	}
	return errors.Join(outsideErr, errors.Join(failures...))
}

func (w *workflowRuntime) tellTaskCheckFailures(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
	if !snapshot.Open || snapshot.Plan == nil || taskMergeOrRetroRuns(snapshot) {
		return nil
	}
	for _, pull := range snapshot.PullRequests {
		if pull.State != "open" {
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
					return err
				}
			}
		}
	}
	return nil
}

func taskMergeOrRetroRuns(snapshot dispatch.WorkflowSnapshot) bool {
	return slices.ContainsFunc(snapshot.Attempts, func(attempt dispatch.WorkflowAttempt) bool {
		role := claim.Role(attempt.Definition.Role)
		return attempt.Current && attempt.Report == nil && len(attempt.Launches) > 0 && (role == claim.RoleMerger || role == claim.RoleRetro)
	})
}

func taskCheckFailureRecipient(snapshot dispatch.WorkflowSnapshot) (claim.Role, []dispatch.WorkflowTaskSlot) {
	definitions := make(map[string]string, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		definitions[task.ID] = task.Role
	}
	held := make(map[claim.Role][]dispatch.WorkflowTaskSlot)
	for _, slot := range snapshot.Tasks {
		if !slot.Cancelled {
			role := claim.Role(cmp.Or(slot.Role, definitions[slot.ID]))
			held[role] = append(held[role], slot)
		}
	}
	for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer} {
		if len(held[role]) > 0 {
			return role, held[role]
		}
	}
	return claim.RoleArchitect, nil
}

func (w *workflowRuntime) taskCheckFailureLaunch(ctx context.Context, snapshot dispatch.WorkflowSnapshot, slots []dispatch.WorkflowTaskSlot) (claim.Token, error) {
	if w.bootStore == nil {
		return "", nil
	}
	for _, slot := range slots {
		for i := len(snapshot.Attempts) - 1; i >= 0; i-- {
			attempt := snapshot.Attempts[i]
			if attempt.TaskKey != slot.Key {
				continue
			}
			launch, found, err := w.bootStore.LatestTaskLaunch(ctx, snapshot.Issue, slot.Key, attempt.ID)
			if err != nil {
				return "", err
			}
			if found && launch.Claim != "" {
				return launch.Claim, nil
			}
		}
	}
	return "", nil
}

func (w *workflowRuntime) taskCheckFailureRoleWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	runs, err := w.records.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return "", err
	}
	return workflow.RoleWorker(project, issue.Key, role, runs)
}

func (w *workflowRuntime) tellTaskCheckFailure(ctx context.Context, snapshot dispatch.WorkflowSnapshot, pull dispatch.WorkflowPull, check string) error {
	role, slots := taskCheckFailureRecipient(snapshot)
	launched, err := w.taskCheckFailureLaunch(ctx, snapshot, slots)
	if err != nil {
		return err
	}
	queued := false
	err = store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		queued, err = w.queueTaskCheckFailure(ctx, tx, snapshot.Issue, pull, check, role, launched)
		return err
	})
	if err == nil && queued {
		w.log.Info("workflow: told a CI failure", "issue", snapshot.Issue, "check", check, "repo", pull.Repository, "head", pull.Head)
		w.wakeOutbox(snapshot.Issue, record.OutboxKindRoleMessage)
	}
	return err
}

func (w *workflowRuntime) queueTaskCheckFailure(ctx context.Context, tx pgx.Tx, key string, pull dispatch.WorkflowPull, check string, role claim.Role, launched claim.Token) (bool, error) {
	issue, err := w.records.Issue(ctx, tx, key)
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
	worker := launched
	if worker == "" {
		if worker, err = w.taskCheckFailureRoleWorker(ctx, tx, *issue, role); err != nil {
			return false, err
		}
	}
	first, err := w.records.MarkProcessed(ctx, tx, workflow.TaskCheckFailureSource,
		workflow.TaskCheckFailureKey(key, pull.Repository, pull.Head, check, worker))
	if err != nil || !first {
		return false, err
	}
	row, err := record.NewOutboxRow(issue.Key, record.RoleMessage{Role: string(worker),
		Body: workflow.CheckFailureMessage(issue.Key, pull.Repository, pull.Number, check, pull.Head)}, w.clockNow())
	if err != nil {
		return false, err
	}
	return true, w.records.Enqueue(ctx, tx, row)
}

func (w *workflowRuntime) readLocalTaskIssueFacts(ctx context.Context, issue string) (taskIssueFacts, error) {
	return store.ReadOnly(ctx, w.pool, "read task admission and stop source", func(ctx context.Context, tx pgx.Tx) (taskIssueFacts, error) {
		var local taskIssueFacts
		err := tx.QueryRow(ctx, `
			select exists (select 1 from slots where issue = target.key),
			       coalesce(issues.generation, 1), coalesce(issues.stopped_by, ''), issues.released_for_wait_at is not null
			from (values ($1::text)) as target(key)
			left join issues using (key)`, issue).Scan(&local.admitted, &local.generation, &local.stoppedBy, &local.releasedForWait)
		return local, err
	})
}

func taskGraphInputs(snapshot dispatch.WorkflowSnapshot, local taskIssueFacts, team string, now time.Time) (taskgraph.Issue, map[string]dispatch.WorkflowTaskSlot, string) {
	managed := snapshot.Labeled || snapshot.Parent != nil
	closed := snapshot.Status == "done"
	stopped := local.stoppedBy != "" || dispatch.Parked(snapshot.Status) || !managed && !closed
	origin := snapshot.OpeningGitHubReference
	facts := taskgraph.Issue{
		Runnable:       snapshot.Open && !stopped && !closed && snapshot.Status != "todo" && snapshot.Status != "triage",
		Stopped:        stopped,
		Closed:         closed,
		Admitted:       local.admitted,
		Approved:       !snapshot.Approval.Required || snapshot.Approval.Approved,
		Selected:       snapshot.Plan != nil || snapshot.PlanTask != nil && snapshot.PlanTask.TeamRun != "" && snapshot.PlanTask.TeamRun != team,
		DefaultBlocked: origin != nil && origin.Kind != "issue" && snapshot.OpeningPullRequest == nil || awaitingIssueAnswer(snapshot, now),
		TeamRun:        team,
		Slots:          make([]taskgraph.Slot, 0, len(snapshot.Tasks)),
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
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(snapshot.Tasks))
	for _, slot := range snapshot.Tasks {
		if attempt, found := taskAttemptOf(snapshot, slot.Attempt); found && attempt.TeamIssue != "" && attempt.TeamIssue != snapshot.Issue {
			continue
		}
		task := definitions[slot.ID]
		facts.Slots = append(facts.Slots, taskgraph.Slot{
			Key: slot.Key, Attempt: slot.Attempt, TeamRun: slot.TeamRun, Role: cmp.Or(slot.Role, task.Role), Type: task.Type,
			Ready: slot.Ready, LaunchReady: slot.LaunchReady && !waitingAttempts[slot.Attempt], Cancelled: slot.Cancelled, Releasing: slot.ClosedAt != nil,
		})
		slots[slot.Key] = slot
	}
	return facts, slots, waitingOn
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
		return action.Kind == taskgraph.Launch
	}), nil
}

func taskPlanAttempt(snapshot dispatch.WorkflowSnapshot) string {
	if snapshot.PlanTask == nil {
		return ""
	}
	return snapshot.PlanTask.Attempt
}

func selectedTaskWork(snapshot dispatch.WorkflowSnapshot) []taskgraph.TaskSettlement {
	if snapshot.Plan == nil {
		return nil
	}
	finished := make(map[string]*dispatch.WorkflowAttempt)
	for i := range snapshot.Attempts {
		attempt := &snapshot.Attempts[i]
		if !attempt.PassStands || attempt.TaskKey == "" || attempt.ID == "" {
			continue
		}
		// Dispatch sets PassStands on only the selected result, including after release.
		if _, duplicate := finished[attempt.TaskKey]; duplicate {
			finished[attempt.TaskKey] = nil
		} else {
			finished[attempt.TaskKey] = attempt
		}
	}
	if snapshot.People != nil {
		for _, wait := range snapshot.People.Waits {
			if wait.Current && wait.AcknowledgedEventID == nil && wait.TaskKey != nil && wait.Attempt != nil {
				if attempt := finished[*wait.TaskKey]; attempt != nil && attempt.ID == *wait.Attempt {
					delete(finished, *wait.TaskKey)
				}
			}
		}
	}
	slots := make(map[string]dispatch.WorkflowTaskSlot, len(snapshot.Tasks))
	for _, slot := range snapshot.Tasks {
		slots[slot.ID] = slot
	}
	selected := make([]taskgraph.TaskSettlement, 0, len(snapshot.Plan.Tasks))
	for _, task := range snapshot.Plan.Tasks {
		if task.Role == "retro" {
			continue
		}
		slot := slots[task.ID]
		attempt := finished[slot.Key]
		held := slot.Attempt != ""
		if attempt != nil && (attempt.Current != held || held && attempt.ID != slot.Attempt) {
			attempt = nil
		}
		// Older Dispatch versions omit the selected delivery decision.
		deliveryReady := task.Merges == nil || !*task.Merges || attempt != nil && attempt.Delivered
		if slot.DeliveryReady != nil {
			deliveryReady = *slot.DeliveryReady
		}
		done := !slot.Ready && !slot.LaunchReady && attempt != nil && deliveryReady
		if child := slot.Child; child != nil {
			done = !child.Open && child.Status == "done"
		}
		selected = append(selected, taskgraph.TaskSettlement{
			Finished: slot.CompletedWithoutCommit || done && slot.ClosedAt == nil, Cancelled: slot.Cancelled,
		})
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
		case dispatch.CloseRevisionStale, "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
			"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN":
			return nil
		}
	}
	return fmt.Errorf("ask Dispatch to close %s at revision %d: %w", snapshot.Issue, snapshot.Revision, err)
}

func (w *workflowRuntime) selectDefaultTaskPlan(ctx context.Context, plans dispatch.TaskPlanClient, snapshot dispatch.WorkflowSnapshot, generation uint64, defaults []taskgraph.Role) error {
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
	group := cmp.Or(selected.group, string(config.PlanGroupOwner))
	graph := taskgraph.DefaultGraph(defaults, group == string(config.PlanGroupOwnerAlone), snapshot.OpeningPullRequest != nil)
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
	allowed, err := w.taskLaunchAllowed(ctx, issue)
	if err != nil || !allowed {
		return err
	}
	_, err = plans.PutTaskPlan(ctx, issue, workflow.PlanID(issue, generation), dispatch.TaskPlanWrite{
		Generation: generation, Source: "default", Group: group, Tasks: tasks, ProductionCheckRole: new(w.productionCheckRole()),
		PlanAttempt: attempt, ArchitectSession: selected.architectSession,
	})
	return err
}
