package workflowcore

import (
	"cmp"
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Load builds the State of issue subject in tx: the issue's row and what the tree, the owner and
// the deployment hold of it, the plan of its generation with each task's line, standing, counts,
// attestation and pull request, its phases rows, the runs whose start raised each place's latest
// entry and each run of no entry that is the latest of its task's own place, the evidence and the
// marks of what the attestation told, the open children, the work
// beneath and the resting roots that hold its retro, and, for the task the event names, its pull
// request, the issue's linked pull requests, its implementer and a merger's receipt; the issue's
// open runs of every generation (OpenRuns), whether its tree runs nothing yet for a cause other
// than its linger (TreeWaits, read from the tree's root at each Load, never kept), its waits for an
// agent (AgentWaiters), and, for a settle, the pull request of its task at its merge's gate, else of
// its task held before its retro, else of its task whose merge a replacement pull request took
// (settleSubject); and,
// from what the runner keeps, the tasks still owed and the last effect id minted. Applied is left
// empty: the runner
// answers every spent key before the step, so the key of the event it loads for is never one the
// issue applied. A task that breaks the core's contract on the tasks that merge is refused, naming
// it (mergeContract).
//
// An issue whose change has not merged (record.ChangeMerged) and whose plan is two or more tasks
// with every stored needs array empty (record.SinksHold, record.NeedsUnrecorded,
// and not one of them standing at its merge with every other done) is held for it, at merging
// included, and its load is refused with the hold's words (corerun.HeldSubject), so the core steps
// no event of it and starts no merger. A plan whose needs are recorded loads, whatever number of
// its tasks no task needs: intake holds such a version to one (plan.Supported), so the loader gives
// the core a plan of several such tasks, for any event but the delivery of an owe, only of an issue
// whose one such task at its merge takes the issue's merge (record.StoredPlan.MergingTask), of an
// issue in verifying or at done, or from rows no writer of a plan stores (the copy's
// Progress.OneSink states these cases). The engine writes the hold, and the write that
// begins it tells the architect once (Engine.HoldForSinks); the load of a completion's report, the
// one event a caller sends, logs the refusal of that call once (Engine.RefusedForSinks), and the
// load of any other event logs nothing. A read (corerun.Reading: corerun.Runner.StateIn, which the
// reads of a round make, the state route's among them) writes nothing: it refuses the held issue
// with the same words and leaves the hold unwritten for the load of an apply. A worker lost on a
// held issue is no event the engine sends the core while the hold stands: the engine keeps the
// failure, and the version that ends the hold gives it to the core (the engine's holdLostWorker and
// giveHeldLostWorkers).
//
// The one exception: the delivered of an owe (workflow.EventDelivered) of a held issue loads, plan
// and all, since it closes the owe its effect id names and steps no work of the issue (the core's
// step: closeOwed). The outbox sends it where a start it owed reached its claim, and where a row it
// owed finished without one (the outbox's owedRowDropped); a refusal there would leave the owe open
// with nothing to close it, and the core would answer a later start of that task at that place,
// role and claim "already owed" and lose it (TestTheHoldOfAPlanOfTwoSinksLetsADeliveredOweThrough).
//
// State has one generation and its tasks have no generation field. The plan
// read below must therefore contain only plan_tasks of issue.Generation:
// task IDs are unique within a generation, not across generations.
func (c Core) Load(ctx context.Context, tx pgx.Tx, subject string, e workflow.Event, kept corerun.Kept[workflow.Effect]) (workflow.State, error) {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return workflow.State{}, err
	}
	if issue == nil {
		return workflow.State{}, fmt.Errorf("load the workflow state of %s: the record holds no such issue", subject)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return workflow.State{}, err
	}
	walk, err := record.ReadOwnerWalk(ctx, c.store, tx, project, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	// The owner is the architect claim of the issue the owner walk ends at (record.OwningArchitect),
	// and none where that issue's key makes no claim token: such an issue has no architect
	// (record.TreeByKey), and the outbox routes no notice of its tree (the daemon's readNoticeRoute).
	var owner claim.Token
	if key := walk.Owner(*issue, false); claim.IsIssueKey(key) {
		if owner, err = claim.NewToken(project, key, claim.RoleArchitect); err != nil {
			return workflow.State{}, err
		}
	}
	// A technical read can expire and record its notice without a claim. Keep the same
	// refusal of claimless keys on events that can start work.
	claimlessExpiry := e.Kind == workflow.EventWorkPoint && e.Point.Kind == workflow.ObligationTechnicalRead && !claim.IsIssueKey(subject)
	var own claim.Token
	if !claimlessExpiry {
		own, err = record.OwnerClaim(*issue)
		if err != nil {
			return workflow.State{}, err
		}
	}
	lingers, err := record.TreeLingers(ctx, c.store, tx, issue.Tree)
	if err != nil {
		return workflow.State{}, err
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return workflow.State{}, err
	}
	if sinks, holds := record.SinksHold(*issue, stored); holds && e.Kind != workflow.EventDelivered {
		// A read writes nothing, in a transaction that may be read-only (the state route's
		// snapshot). The engine's write derives the hold from the same rows (derivedStanding over
		// walksOf, whose merging task is record.StoredPlan.MergingTask), so the read refuses the
		// issue wherever that write would hold it, with the words HoldForSinks answers.
		if corerun.Reading(ctx) {
			return workflow.State{}, &corerun.HeldSubject{Words: record.PlanSinksWords(issue.Key, stored, sinks)}
		}
		words, held, err := c.flow.HoldForSinks(ctx, tx, *issue)
		if err != nil {
			return workflow.State{}, err
		}
		if held {
			if e.Kind == workflow.EventReport {
				c.flow.RefusedForSinks(ctx, *issue, stored.Version)
			}
			return workflow.State{}, &corerun.HeldSubject{Words: words}
		}
		// Its rows put it in verifying or at done, or give one task the merge, where the hold
		// leaves it as it stands (record.SinksHold).
		if issue, err = c.store.Issue(ctx, tx, subject); err != nil {
			return workflow.State{}, err
		}
	}
	owed, err := owedOn(ctx, tx, issue.Project, issue.Key, kept.Effects)
	if err != nil {
		return workflow.State{}, err
	}
	s := workflow.State{Issue: issue.Key, Tree: issue.Tree, Generation: int64(issue.Generation), Owner: string(owner),
		Lingers: lingers, MergerOwed: issue.MergerCompletionOwed, Attests: stored != nil && stored.TaskAttestations,
		MovedAt: TimeOf(issue.MovedAt), Owed: owed, LastEffect: kept.Minted, PlanRoles: planRolesOf(stored),
		OutOfWorkflow: !record.InWorkflow(*issue), OwnArchitect: string(own), ChildrenWait: childrenWaitOf(issue.ChildrenWait),
		AwaitingPerson: issue.Awaiting != nil, OwnState: string(issue.OwnState)}
	if issue.ChildrenWaitedAt != nil {
		s.ChildrenWaitedAt = TimeOf(*issue.ChildrenWaitedAt)
	}
	lines := linesOf(stored)
	for _, l := range lines {
		task, err := c.task(ctx, tx, *issue, l, !claimlessExpiry)
		if err != nil {
			return workflow.State{}, err
		}
		if task.At > 0 && task.At <= int64(len(l.phases)) {
			task.AgentHeldByChildren = record.StartHeldByChildren(*issue, stored, task.ID, l.phases[task.At-1])
		}
		s.Tasks = append(s.Tasks, task)
	}
	if err := mergeContract(s.Tasks); err != nil {
		return workflow.State{}, fmt.Errorf("load the workflow state of %s: the contract on the tasks that merge: %w", subject, err)
	}
	running, err := c.store.RunningSteps(ctx, tx, *issue, record.PhaseCopy{Phase: issue.Phase, Hold: issue.Hold})
	if err != nil {
		return workflow.State{}, err
	}
	s.RunningAgentsKnown = true
	for _, step := range running {
		occupant := workflow.AgentOccupant{Task: step.Task, Place: occupantPlace(lines, step), Agent: string(step.Agent),
			ClaimAgent: string(step.RunsAsAgent), ChildrenHeld: record.StartHeldByChildren(*issue, stored, step.Task, step.Phase)}
		// A task at its merge whose stale step runs again holds that step's agent, and a merge
		// reserves none; while that step waits for its agent the task holds none (S3; the S3 note's
		// running snapshot, CHECK's runner contract: the rerun's start remembers its agent).
		if l, ok := lineOfRun(lines, step.Task); ok && rerunAt(l) != 0 {
			if rerunWait(l) {
				continue
			}
			at := rerunAt(l)
			ti := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == l.task.Task })
			if ti < 0 || at > int64(len(s.Tasks[ti].Line)) {
				continue
			}
			line := s.Tasks[ti].Line[at-1]
			claimed, err := claimAt(*issue, l, line)
			if err != nil {
				return workflow.State{}, err
			}
			occupant.Place, occupant.Agent, occupant.ClaimAgent = at, line.Agent, cmp.Or(line.ClaimAgent, claimed)
			occupant.ChildrenHeld = record.StartHeldByChildren(*issue, stored, l.task.Task, l.phases[at-1])
		}
		s.RunningAgents = append(s.RunningAgents, occupant)
	}
	// A task that waits at its merge for its attestation or its join is in no running row
	// (RunningColumn reads only a step that waits for nothing), yet a stale step of it that runs
	// again in place holds its agent: the rerun's start remembers that agent, and an agent read free
	// here would be given out a second time after a restart (CHECK's S3OnMain finding A2).
	listed := len(s.RunningAgents)
	for _, l := range lines {
		at := rerunAt(l)
		if at == 0 || rerunWait(l) || l.task.StepWait == record.StepWaitNone ||
			slices.ContainsFunc(s.RunningAgents, func(o workflow.AgentOccupant) bool { return o.Task == l.task.Task }) {
			continue
		}
		ti := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.ID == l.task.Task })
		if ti < 0 || at > int64(len(s.Tasks[ti].Line)) || s.Tasks[ti].State != workflow.TaskRunning && s.Tasks[ti].State != workflow.TaskHeld {
			continue
		}
		line := s.Tasks[ti].Line[at-1]
		claimed, err := claimAt(*issue, l, line)
		if err != nil {
			return workflow.State{}, err
		}
		s.RunningAgents = append(s.RunningAgents, workflow.AgentOccupant{Task: l.task.Task, Place: at, Agent: line.Agent,
			ClaimAgent: cmp.Or(line.ClaimAgent, claimed), ChildrenHeld: record.StartHeldByChildren(*issue, stored, l.task.Task, l.phases[at-1])})
	}
	// The running column's order is the task id's bytes, then the place (RunningColumn), which the
	// copy reads its running agents in; a waiting task's rerun keeps that order.
	if len(s.RunningAgents) > listed {
		slices.SortStableFunc(s.RunningAgents, func(x, y workflow.AgentOccupant) int {
			return cmp.Or(strings.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place))
		})
	}
	if s.Rows, err = c.rows(ctx, tx, *issue, lines); err != nil {
		return workflow.State{}, err
	}
	if s.Runs, err = c.runs(ctx, tx, *issue, lines, s.Tasks, e.Report.Claim); err != nil {
		return workflow.State{}, err
	}
	if s.Entries, err = c.entries(ctx, tx, issue.Key); err != nil {
		return workflow.State{}, err
	}
	if s.CloseHeld, err = c.flow.CloseHeld(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	attestations, err := c.store.Attestations(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return workflow.State{}, err
	}
	s.Evidence = evidenceOf(attestations)
	readCompared(stored, attestations, s.Tasks)
	if s.Told, err = told(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.LostWorkers, err = lostWorkers(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if err := c.tree(ctx, tx, *issue, &s); err != nil {
		return workflow.State{}, err
	}
	if s.OpenRuns, err = c.openRuns(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.TreeWaits, err = c.flow.TreeWaits(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.MergeCannotLand, err = c.flow.MergeCannotLand(ctx, tx, *issue); err != nil {
		return workflow.State{}, err
	}
	if s.AgentWaiters, err = c.agentWaiters(ctx, tx, *issue, stored, lines, s); err != nil {
		return workflow.State{}, err
	}
	switch e.Kind {
	case workflow.EventReport:
		err = c.subjectOf(ctx, tx, *issue, stored, reportTask(s, e.Report), nil, &s)
		if err == nil {
			s.Receipts, err = receipts(ctx, tx, *issue, e.Report)
		}
	case workflow.EventPullRequest:
		var reviewFallback *record.PullRequest
		if e.PullRequest.Cause == workflow.CauseReview {
			reviewFallback, _ = ctx.Value(reviewRoundPullKey{}).(*record.PullRequest)
		}
		if err = c.subjectOf(ctx, tx, *issue, stored, e.PullRequest.Task, reviewFallback, &s); err == nil {
			input := pullRequestRead(ctx)
			s.PullRequestBefore, s.PullRequestReadTarget = input.before, input.target
			// Approval reset compares the old and new head. Keep the post-write row's identity
			// and open state so a first opened can still move a held implementation on.
			if head := input.before.Head; head != "" && s.OwnsPullRequest(e.PullRequest.PullRequest) {
				s.PullRequest.Head = head
			}
		}
	case workflow.EventSettle:
		if task, ok := settleSubject(s); ok {
			err = c.subjectOf(ctx, tx, *issue, stored, task, nil, &s)
		}
	case workflow.EventWorkPoint:
		if e.Point.Kind == workflow.ObligationTechnicalRead {
			err = c.technicalReadSubject(ctx, tx, *issue, stored, e.Point, &s)
		}
	case workflow.EventSignOff:
		if refusal, accepted := workflow.SignOffJudgement(s, e.SignOffTask); refusal == nil {
			err = c.subjectOf(ctx, tx, *issue, stored, accepted, nil, &s)
		}
	case workflow.EventBackward:
		// The architect's move is fenced on the run of accepting its route read (State.OpenStep): the
		// open run of that run's task at the issue's generation, as the record holds it now. An ended
		// acceptance leaves no run to read, so there the move's own task is read: an open run of another
		// task is no run of the move. This fence is the only check of the run a move names: the
		// engine's requestRefusal reads no run for a move back (intake.BackwardMove is no EnteredRequest).
		if e.Backward.Role == workflow.Architect {
			task := e.Backward.Run.Task
			if e.Backward.Task != "" && e.Backward.Run == (workflow.StepEntry{}) {
				task = e.Backward.Task
			}
			var open record.StepEntry
			if open, err = c.store.OpenStep(ctx, tx, issue.Key, issue.Generation, task); err == nil {
				s.OpenStep = StepEntryOf(open)
			}
		}
	}
	if err != nil {
		return workflow.State{}, err
	}
	return s, nil
}

func (c Core) technicalReadSubject(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, point workflow.WorkPoint, s *workflow.State) error {
	// The core selects the episode's row by the same rule (workflow.TechnicalReadRow), so the pull
	// request loaded here is the one the core judges the wait on.
	row, found := workflow.TechnicalReadRow(*s, point)
	if !found {
		return nil
	}
	wait := row.Decision.Deferred
	// A pull request of the repository the issue left is none of the issue's (subjectOf), so the
	// wait it names reads as one of no pull request of the issue's, which the point ends unread.
	own, err := c.pullRequestRow(ctx, tx, issue.Key, stored, row.Task)
	if err != nil {
		return err
	}
	if own != nil && c.flow.LeftBehind(&issue, own) {
		own = nil
	}
	pr := own
	if pr == nil || pr.Repo != wait.Repo || int64(pr.Number) != wait.Number {
		pr, err = c.store.PullRequestRowByNumber(ctx, tx, wait.Repo, int(wait.Number))
	}
	if err != nil || pr == nil || pr.Issue != issue.Key || c.flow.LeftBehind(&issue, pr) {
		return err
	}
	if own == nil && !pr.Linked {
		own = pr
	}
	if err := c.roundPulls(ctx, tx, issue, own, s); err != nil {
		return err
	}
	if pr == own {
		s.TechnicalReadPull = s.PullRequest
	} else {
		s.TechnicalReadPull = workflow.PullRequest{State: string(pr.State), Head: pr.HeadSHA, Repo: pr.Repo, Number: int64(pr.Number),
			Task: pr.Task, MergeForward: mergeForwardOf(pr.MergeForward)}
	}
	return nil
}

// mergeContract refuses tasks, the tasks of a loaded state, where one breaks a part of the core's
// contract on the tasks that merge that a stored row can break (the copy's MergeContract, which the
// core's guarantee that a task that merges is made verifying or done only once its work is on main
// reads): a task whose line holds the merge stored passed, or a task stored waiting for attestation
// or for a verifying at its merge. Neither main's engine nor the core writes any such row: each
// makes a task that merges done past its line, never passed, sets the attestation wait only where
// the task stands at a step, which every move of the task ends (record.Store.MoveTask), and holds
// for a verifying only a passed task, which does not merge, or one that waits for its attestation,
// whose release gives that wait back (the core's waitVerifying, releaseVerifying). The
// contract's other two parts, that a merge ends its line and attests nothing, hold of every line
// linesOf and lineSteps build, whatever the record holds.
func mergeContract(tasks []workflow.Task) error {
	for _, t := range tasks {
		if t.State == workflow.TaskPassed && workflow.Merges(t) {
			return fmt.Errorf("task %s merges and is stored passed", t.ID)
		}
		if t.At < 1 || t.At > int64(len(t.Line)) || t.Line[t.At-1].Phase != workflow.Merging {
			continue
		}
		switch t.Wait {
		case workflow.WaitAttestation:
			return fmt.Errorf("task %s is stored waiting for attestation at its merge", t.ID)
		case workflow.WaitVerifying:
			return fmt.Errorf("task %s is stored waiting for a verifying at its merge", t.ID)
		}
	}
	return nil
}

// settleSubject is the task whose pull request a Settle loads as the state's (State.PullRequest): a
// task that waits at its merge's gate (workflow.WaitsAtMergeGate), so that the move into its merge
// takes a merge already made and owes no merger start (the copy's MergedGate.GatePullLoaded); else
// a task held for its children; else a task signed off at its owner's acceptance
// (workflow.SignedOff, the core's own reading), whose move enters the step after the acceptance;
// else a task whose merge a replacement pull request took (workflow.ReplacedAtMerge), so that the
// settle's reset of that task (the core's resetForReplacement) writes the replacement's approval and
// tells its merger. The reason a stale step's start is told is the task's own (Task.RerunWhy), so a
// task with stale steps needs no pull request loaded for it.
func settleSubject(s workflow.State) (string, bool) {
	if i := slices.IndexFunc(s.Tasks, workflow.WaitsAtMergeGate); i >= 0 {
		return s.Tasks[i].ID, true
	}
	if i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return t.State == workflow.TaskHeldForChildren }); i >= 0 {
		return s.Tasks[i].ID, true
	}
	if i := slices.IndexFunc(s.Tasks, func(t workflow.Task) bool { return workflow.SignedOff(s, t) }); i >= 0 {
		return s.Tasks[i].ID, true
	}
	if i := slices.IndexFunc(s.Tasks, workflow.ReplacedAtMerge); i >= 0 {
		return s.Tasks[i].ID, true
	}
	return "", false
}

// occupantPlace is the place on its task's line, as the core numbers it, of step, a running step of
// the issue: its own place (record.RunningStep.At), else the task's place where it names none of its
// own, read as the engine's busy read read it; 0 where that line holds no such place.
func occupantPlace(lines []line, step record.RunningStep) int64 {
	l, ok := lineOfRun(lines, step.Task)
	if !ok {
		return 0
	}
	place := step.Place
	if step.At != (record.TaskPlace{}) {
		place = step.At
	}
	return l.place(place)
}

// reportTask selects the task whose pull request the loader supplies for a report: the named task,
// the task of the claim's highest-entry run, the merging task for the role's own claim, or the
// plan's only task, in that order.
func reportTask(s workflow.State, r workflow.Report) string {
	if r.Task != "" {
		return r.Task
	}
	var found *workflow.Run
	for i, run := range s.Runs {
		if r.Claim != "" && run.Claim == r.Claim && (found == nil || run.Entry > found.Entry) {
			found = &s.Runs[i]
		}
	}
	if found != nil {
		return found.Task
	}
	if r.OwnClaim {
		for _, t := range s.Tasks {
			if slices.ContainsFunc(t.Line, func(step workflow.LineStep) bool { return step.Phase == workflow.Merging }) {
				return t.ID
			}
		}
	}
	if len(s.Tasks) == 1 {
		return s.Tasks[0].ID
	}
	return ""
}

// task is l's task as the core reads it: its line, place and standing, its counts of returns, the
// owner's retro and the holds of its retro already told, its needs, heads and joins, what its step
// waits for, its stale steps that run again at its merge with why they are owed (Task.Reruns,
// RerunWhy), the pull request its merge stands on with that row's head (Task.MergePull,
// MergePullHead; mergePullOf), whether a running task's join wait has no task_branch row of the
// issue's generation and the task's attempt to make it (JoinUnqueued,
// record.Store.TaskBranchQueued), and the state and head of its own pull request, the one its merge
// stands on where it is bound (record.Store.PullRequestRowOfTask), and whether it merged into
// another issue's branch (record.PullRequest.MergedIntoIssueBase, which the engine decides when it
// records the merge).
func (c Core) task(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, readClaims bool) (workflow.Task, error) {
	steps, err := l.lineSteps(issue.Project, issue.Key, readClaims)
	if err != nil {
		return workflow.Task{}, err
	}
	counts := l.task.Counts
	t := workflow.Task{ID: l.task.Task, Line: steps, At: l.at(issue), State: l.state(issue),
		Pass: int64(counts.Pass)}
	if !l.planned {
		return t, nil
	}
	t.OwnersRetro = record.OwnersRetro(l.steps)
	t.Needs = slices.Clone(l.task.Needs)
	t.PassedHead, t.JoinedHead = l.task.PassedHead, l.task.JoinedHead
	t.JoinedInputs, t.ReadCompared, t.ReadComparedKnown = LoadedRead(l.task.JoinedInputs, l.task.Task)
	t.JoinAttempt, t.Wait = int64(l.task.JoinAttempt), string(l.task.StepWait)
	if len(l.task.Reruns) > 0 {
		t.Reruns, t.RerunWhy = slices.Clone(l.task.Reruns), l.task.RerunWhy
	}
	t.MergePull = int64(l.task.MergePull)
	// The record's wait of a task at its merge whose first rerun waits for its agent is that rerun's
	// wait (rerunWait, agentWaiters): the task itself waits for nothing (CHECK's runner contract:
	// the task stays at its merge, running, wait "").
	if rerunWait(l) {
		t.Wait = ""
	}
	t.JoinBlocked = len(l.task.JoinConflicts) > 0 || l.task.JoinUnmerged
	if t.State == workflow.TaskRunning && l.task.StepWait == record.StepWaitJoin {
		queued, err := c.store.TaskBranchQueued(ctx, tx, issue.Key, issue.Generation, l.task.Task, l.task.JoinAttempt)
		if err != nil {
			return workflow.Task{}, err
		}
		t.JoinUnqueued = !queued
	}
	pr, err := c.store.PullRequestRowOfTask(ctx, tx, l.task.ID)
	if err != nil {
		return workflow.Task{}, err
	}
	if pr != nil {
		t.PullState, t.PullHead, t.PullMergeForward = string(pr.State), pr.HeadSHA, mergeForwardOf(pr.MergeForward)
		t.PullMergedIntoIssueBase, t.PullRepo, t.PullNumber = pr.MergedIntoIssueBase, pr.Repo, int64(pr.Number)
		if err := c.mergePullOf(ctx, tx, *pr, &t); err != nil {
			return workflow.Task{}, err
		}
		t.Forward = forwardOf(pr.ForwardRead)
	}
	held := t.State == workflow.TaskHeldForChildren
	if t.RetroHeldTold, err = c.retroHeldTold(ctx, tx, issue, l, held); err != nil {
		return workflow.Task{}, err
	}
	if t.RetroHeldMovedBack, err = c.retroHeldMovedBack(ctx, tx, issue, l, held); err != nil {
		return workflow.Task{}, err
	}
	return t, nil
}

// retroHeldMovedBack says whether the hold before l's retro, which its task stands in (held), was
// entered by a move back out of merging: the retro-held-moved-back mark of the retro's latest run,
// as the engine's tellRetroHeld reads it (workflow/retro_hold.go:120-124). A task not held reads
// false, so a later hold of it takes its own move (Task.RetroHeldMovedBack).
func (c Core) retroHeldMovedBack(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, held bool) (bool, error) {
	if !held {
		return false, nil
	}
	run, err := c.retroRun(ctx, tx, issue, l)
	if err != nil || run == "" {
		return false, err
	}
	return c.store.Processed(ctx, tx, "retro-held-moved-back", run)
}

// retroHeldCodes are the holds of a retro (the engine's acceptance holds), whose telling the
// retro-held-told marks keep for each run of the retro.
var retroHeldCodes = []string{"SIGNOFF_CHILD_IN_WORKFLOW", "SIGNOFF_RESTING_ROOT_IN_WORKFLOW", "SIGNOFF_CHILD_OPEN"}

// retroRun is the key the marks of the hold before l's retro are kept under, "" where l holds
// neither a retro nor a merge: the latest run of the place after l's steps, its retro, else on the
// line of the retro beside the merge its merge (the engine's tellRetroHeld, Walk.afterSteps).
func (c Core) retroRun(ctx context.Context, tx pgx.Tx, issue record.Issue, l line) (string, error) {
	retro := record.TaskPlace{Kind: record.PlaceRetro}
	if l.place(retro) == 0 {
		retro = record.TaskPlace{Kind: record.PlaceMerge}
	}
	if l.place(retro) == 0 {
		return "", nil
	}
	latest, _, err := c.store.LatestRun(ctx, tx, issue.Key, retro.StepPlace(l.task.Task))
	if err != nil {
		return "", err
	}
	return fmt.Sprintf("%s:%d:%s:%d", issue.Key, issue.Generation, l.task.Task, latest.Ref.Starts()), nil
}

// retroHeldTold is each hold of l's retro its owner was told for the retro's latest run, sorted.
// Where the task already stands held before its retro (held) and no release of this kind entered
// that run's hold (no retro-held-entered mark), the hold of the issues beneath it counts as told:
// a release before this one held the parent for them alone and told its owner then, so a later read
// tells it nothing again, as the engine's tellRetroHeld reads the mark.
func (c Core) retroHeldTold(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, held bool) ([]string, error) {
	run, err := c.retroRun(ctx, tx, issue, l)
	if err != nil || run == "" {
		return nil, err
	}
	var told []string
	for _, code := range retroHeldCodes {
		marked, err := c.store.Processed(ctx, tx, "retro-held-told", run+":"+code)
		if err != nil {
			return nil, err
		}
		if marked {
			told = append(told, code)
		}
	}
	if held && !slices.Contains(told, retroHeldCodes[0]) {
		entered, err := c.store.Processed(ctx, tx, "retro-held-entered", run)
		if err != nil {
			return nil, err
		}
		if !entered {
			told = append(told, retroHeldCodes[0])
		}
	}
	slices.Sort(told)
	return told, nil
}

// subjectOf reads what the core reads of task, the task the event names: its pull request
// (pullRequestRow), the issue's linked pull requests beside it, and the claim of its implementer.
// A run that began before a correction moved the issue can name a pull request of the repository
// the issue left, which is none of the issue's (workflow.Engine.LeftBehind): its close or merge,
// written on its row alone, told nobody and moves no task, so the core reads the task as naming
// none. Only a review round can take its observed, non-linked pull request (reviewFallback) where
// the task names none, and never one the issue left behind, which no reader of the issue's work
// takes as the issue's. The completion and implementing gate need the run's explicit absence, not
// a substitute row.
func (c Core) subjectOf(ctx context.Context, tx pgx.Tx, issue record.Issue, stored *record.StoredPlan, task string, reviewFallback *record.PullRequest, s *workflow.State) error {
	pr, err := c.pullRequestRow(ctx, tx, issue.Key, stored, task)
	if err != nil {
		return err
	}
	if pr != nil && c.flow.LeftBehind(&issue, pr) {
		pr = nil
	}
	if pr == nil && reviewFallback != nil && !c.flow.LeftBehind(&issue, reviewFallback) {
		pr = reviewFallback
	}
	if err := c.roundPulls(ctx, tx, issue, pr, s); err != nil {
		return err
	}
	if _, ok := stored.TaskOf(task); stored != nil && !ok {
		return nil
	}
	implementer, err := c.flow.TaskWorker(ctx, tx, issue, task, claim.RoleImplementer)
	s.Implementer = string(implementer)
	return err
}

func (c Core) roundPulls(ctx context.Context, tx pgx.Tx, issue record.Issue, pr *record.PullRequest, s *workflow.State) error {
	if pr != nil {
		s.PullRequest = c.pullRequestOf(issue, *pr)
	}
	linked, err := c.flow.LinkedPullRequests(ctx, tx, issue, pr)
	if err != nil {
		return err
	}
	for _, other := range linked {
		s.Linked = append(s.Linked, c.pullRequestOf(issue, other))
	}
	return nil
}

// tree reads what the issue's tree holds of it: the open Dispatch children that hold a start, the
// work beneath it still to happen, and the roots that rest on it.
func (c Core) tree(ctx context.Context, tx pgx.Tx, issue record.Issue, s *workflow.State) error {
	open, err := c.flow.ChildrenOpen(ctx, tx, issue)
	if err != nil {
		return err
	}
	for _, child := range open {
		s.OpenChildren = append(s.OpenChildren, workflow.OpenChild{Key: child.Key, Status: child.Status, Cycle: child.Cycle})
	}
	slices.SortFunc(s.OpenChildren, func(x, y workflow.OpenChild) int { return cmp.Compare(x.Key, y.Key) })
	members, err := c.store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if beneath := record.WorkBeneath(issue, members); len(beneath) > 0 {
		s.Beneath = slices.Sorted(slices.Values(beneath))
	}
	resting, err := record.RestingRoots(ctx, tx, c.store, issue.Key)
	if err != nil {
		return err
	}
	for _, root := range resting {
		s.Resting = append(s.Resting, workflow.RestingRoot{Key: root.Key, Steps: record.StepNames(root.Steps), Phase: workflow.Phase(root.Phase)})
	}
	slices.SortFunc(s.Resting, func(x, y workflow.RestingRoot) int { return cmp.Compare(x.Key, y.Key) })
	return nil
}

// evidenceOf is stored, each attestation of the issue's generation (task_attestations), by task,
// attester and position.
func evidenceOf(stored []record.Attestation) []workflow.Attestation {
	var evidence []workflow.Attestation
	for _, a := range stored {
		evidence = append(evidence, workflow.Attestation{Task: a.Task, Attester: a.Attester, Position: int64(a.Position), Entry: a.Entry,
			Attempt: int64(a.Attempt), SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report})
	}
	slices.SortFunc(evidence, func(x, y workflow.Attestation) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Attester, y.Attester), cmp.Compare(x.Position, y.Position))
	})
	return evidence
}

// LoadedRead is what the loader reads of a task's joined inputs joined, as the record holds them for
// task: every input in key order (Task.JoinedInputs), and the inputs the read of the task's own head
// compared, in key order and known, where the record names them under the read's digest
// (record.ReadCompared): those beside the digest, or, for a digest-only read, the inputs its answer
// found, where their digest is the read's. Either is known whatever the inputs the task needs when it
// loads. Otherwise compared is nil and known false, and the loader reads the read by its digest at
// load (readCompared).
func LoadedRead(joined map[string]string, task string) (inputs, compared []workflow.Input, known bool) {
	inputs = inputsOf(joined)
	if c, ok := record.ReadCompared(joined, task); ok {
		return inputs, inputsOf(c), true
	}
	return inputs, nil, false
}

// readCompared sets ReadCompared and ReadComparedKnown of each task whose read Core.task left unknown
// (the loader's contract of the core's readStands). Core.task already names, through LoadedRead, the
// compared inputs of a read the record names under its digest, so the core compares them with the
// inputs the task needs at each point of the step, a pass of the settle that moved one of those inputs
// among them. Any other read is known only where its digest is that of the inputs an ancestry read of
// its head compares at load (record.ReadInputsDigest of record.StoredPlan.ReadInputs over the
// generation's evidence): the read compared exactly those inputs. Otherwise, as for a read that
// compared other inputs or a record with no read, they stay none and false.
func readCompared(stored *record.StoredPlan, evidence []record.Attestation, tasks []workflow.Task) {
	for i := range tasks {
		if tasks[i].ReadComparedKnown {
			continue
		}
		row, ok := stored.TaskOf(tasks[i].ID)
		if !ok {
			continue
		}
		inputs, ready := stored.ReadInputs(row.Task, evidence)
		if ready && row.JoinedInputs[record.ReadInputsKey(row.Task)] == record.ReadInputsDigest(inputs) {
			tasks[i].ReadCompared, tasks[i].ReadComparedKnown = inputsOf(inputs), true
		}
	}
}

// toldKinds are the kinds of what the attestation tells once, each a source of processed_events: an
// input's head told to the tasks that need it, and a rejection that returns nothing told to the
// reviewer (workflow's tellRejection).
var toldKinds = []string{workflow.ToldInputHead, workflow.ToldFailureOnMain, workflow.ToldLinkedUndecided}

// told is each mark of what the attestation told on the issue's generation, by kind and key.
func told(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]workflow.Told, error) {
	var marks []workflow.Told
	for _, kind := range toldKinds {
		keys, err := record.ProcessedUnder(ctx, tx, kind, fmt.Sprintf("%s:%d:", issue.Key, issue.Generation))
		if err != nil {
			return nil, err
		}
		for _, key := range keys {
			marks = append(marks, workflow.Told{Kind: kind, Key: key})
		}
	}
	slices.SortFunc(marks, func(x, y workflow.Told) int { return cmp.Or(cmp.Compare(x.Kind, y.Kind), cmp.Compare(x.Key, y.Key)) })
	return marks, nil
}

// lostWorkerKind is the source of processed_events that keeps the core's points of lost workers
// (workflow.State.LostWorkers), each under lostWorkerKey.
const lostWorkerKind = "worker-lost"

// lostWorkerKey is the mark of point p of issue's generation: the issue and its generation, then
// the point's claim, place, entry, number and time, then its task last, so a task id is read whole.
func lostWorkerKey(issue record.Issue, p workflow.LostWorker) string {
	return fmt.Sprintf("%s:%d:%s:%d:%d:%d:%d:%s", issue.Key, issue.Generation, p.Claim, p.Place, p.Entry, p.N, p.At, p.Task)
}

// lostWorkers is each point of a lost worker the core kept on issue's generation (lostWorkerKey), in
// the order of their claim, task, place, entry and number, the order the core kept them in for each
// run.
func lostWorkers(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]workflow.LostWorker, error) {
	prefix := fmt.Sprintf("%s:%d:", issue.Key, issue.Generation)
	keys, err := record.ProcessedUnder(ctx, tx, lostWorkerKind, prefix)
	if err != nil {
		return nil, err
	}
	points := make([]workflow.LostWorker, 0, len(keys))
	for _, key := range keys {
		parts := strings.SplitN(strings.TrimPrefix(key, prefix), ":", 6)
		if len(parts) != 6 {
			return nil, fmt.Errorf("read the lost worker mark %q of %s: want claim, place, entry, number, time and task", key, issue.Key)
		}
		var numbers [4]int64
		for i, part := range parts[1:5] {
			if numbers[i], err = strconv.ParseInt(part, 10, 64); err != nil {
				return nil, fmt.Errorf("read the lost worker mark %q of %s: %w", key, issue.Key, err)
			}
		}
		points = append(points, workflow.LostWorker{Claim: parts[0], Place: numbers[0], Entry: numbers[1], N: numbers[2],
			At: core.Time(numbers[3]), Task: parts[5]})
	}
	slices.SortFunc(points, func(x, y workflow.LostWorker) int {
		return cmp.Or(cmp.Compare(x.Claim, y.Claim), cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Entry, y.Entry),
			cmp.Compare(x.N, y.N))
	})
	return points, nil
}

// receipts is the newest receipt of the merger's completion r reports (record.ReadMergerCompletion),
// the one the core reads, none where the record keeps none.
func receipts(ctx context.Context, tx pgx.Tx, issue record.Issue, r workflow.Report) ([]workflow.MergerReceipt, error) {
	generation, entry, err := record.ReadMergerCompletion(ctx, tx, issue.Key, claim.Token(r.Claim), r.Commit)
	if err != nil || generation == 0 {
		return nil, err
	}
	return []workflow.MergerReceipt{{Claim: r.Claim, Commit: r.Commit, Generation: int64(generation), Entry: entry}}, nil
}

// rows is each phases row of issue that stands at a place of a task's line, as the core reads it,
// in the order of task, place and role. A role's row of no step stands for the row of each place
// of a planned task that role works whose own row does not stand, as record.StepRowOf reads it. The
// architect's row is no row of the core's, and neither is a row holding nothing the core reads,
// such as the one the engine's start of a step's first run writes: the core reads a missing row as
// that empty one. The row of the owner's acceptance is its sign-off (signOffRows), read afresh at
// each load from the record of the sign-off and never written to a phases row.
func (c Core) rows(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line) ([]workflow.Row, error) {
	phases, err := c.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	if q, ok := ctx.Value(startsKey{}).(*starts); ok {
		q.phaseRows = phases
	}
	signOffs, err := record.SignOffsOf(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	rows := signOffRows(issue, lines, signOffs)
	var noStep []record.PhaseRow
	type key struct {
		task  string
		place int64
		role  claim.Role
	}
	own := map[key]bool{}
	for _, row := range phases {
		if row.Role == claim.RoleArchitect {
			continue
		}
		l, ok := lineOf(lines, row.StepTask)
		if !ok {
			if row.StepTask == "" && row.StepPlace == 0 {
				noStep = append(noStep, row)
			}
			continue
		}
		place := l.rowPlace(row)
		own[key{l.task.Task, place, row.Role}] = true
		if read, ok := rowAt(l, place, row); ok {
			rows = append(rows, read)
		}
	}
	for _, row := range noStep {
		for _, l := range lines {
			for p := int64(1); l.planned && p <= int64(len(l.phases)); p++ {
				if l.role(p) != row.Role || own[key{l.task.Task, p, row.Role}] {
					continue
				}
				if read, ok := rowAt(l, p, row); ok {
					rows = append(rows, read)
				}
			}
		}
	}
	slices.SortFunc(rows, func(x, y workflow.Row) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role))
	})
	return rows, nil
}

// rowAt is row as the core reads it at place of l, false where place is no place of l or the row
// holds nothing the core reads.
func rowAt(l line, place int64, row record.PhaseRow) (workflow.Row, bool) {
	if place == 0 {
		return workflow.Row{}, false
	}
	read := workflow.Row{Task: l.task.Task, Place: place, Role: string(row.Role), Claim: string(row.Claim),
		Commit: row.HandoffCommit, Verdict: row.Verdict, Summary: row.Summary, Record: row.HandoffRecord,
		Version: int64(row.HandoffVersion), Report: row.HandoffReport, Session: row.HandoffSession, Completed: TimeOf(row.CompletedAt),
		Decision: decisionOf(row.Decision), ReviewedHead: row.ReviewedHead, Reviews: reviewsOf(row.Reviews)}
	return read, !reflect.DeepEqual(read, workflow.Row{Task: read.Task, Place: read.Place, Role: read.Role})
}

// signOffRows is the row of each owner's acceptance that signOffs, the sign-offs the record holds
// of issue, complete at issue's generation, as the core reads it. The acceptance's work is the
// owner's sign-off, which writes no phases row the core reads, so its row stands completed at the
// moment the sign-off was made (record.SignOff.SignedAt) and holds nothing else, as the empty row
// the core reads for that place before the sign-off holds nothing. A sign-off of another
// generation, or of a place that is no acceptance on its task's line, is no row.
func signOffRows(issue record.Issue, lines []line, signOffs []record.SignOff) []workflow.Row {
	var rows []workflow.Row
	for _, signOff := range signOffs {
		l, ok := lineOfRun(lines, signOff.Task)
		place := l.place(signOff.Place)
		if !ok || signOff.Generation != issue.Generation || place == 0 || l.phases[place-1] != phase.Accepting {
			continue
		}
		rows = append(rows, workflow.Row{Task: l.task.Task, Place: place, Role: string(l.role(place)), Completed: TimeOf(signOff.SignedAt)})
	}
	return rows
}

// runs is each run of issue's generation whose start raised the latest entry of its role at its
// place (record.Store.EntryRuns); each run of issue's generation whose start raised no entry (entry
// 0, which R20 keeps) where it is the latest run (record.Store.Runs) of the place one of tasks
// stands at, in place of a run of the same task, place and role EntryRuns gives, which is then an
// earlier one; and, for a report of claim, the claim's run as the engine's completion reads it
// (record.Store.RunOfClaim: its open run, else its latest, whatever its entry, entry 0 of a run no
// start raised among them), but where a run of the same task, place and role is already read and
// either has entry 0: that one is the later run. So an entry-0 run is read at its task's place
// alone, or as the report's own run, and never beside another run of its task, place and role
// (the loader's contract on runs: the later run of a task, place and role is current, by the runs'
// start, and the loader gives it alone). All are at a place of their task's line, in the order of
// task, place, role and entry.
func (c Core) runs(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, tasks []workflow.Task, token string) ([]workflow.Run, error) {
	entries, err := c.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	var runs []workflow.Run
	for _, run := range entries {
		if read, ok := c.runOf(issue, lines, run); ok {
			runs = append(runs, read)
		}
	}
	latest, err := c.store.Runs(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	for _, run := range latest {
		read, ok := c.runOf(issue, lines, run)
		if !ok || run.Entry.Entry != 0 || !slices.ContainsFunc(tasks, func(t workflow.Task) bool { return t.ID == read.Task && t.At == read.Place }) {
			continue
		}
		runs = slices.DeleteFunc(runs, func(held workflow.Run) bool {
			return held.Task == read.Task && held.Place == read.Place && held.Role == read.Role
		})
		runs = append(runs, read)
	}
	if token != "" {
		run, ran, err := c.store.RunOfClaim(ctx, tx, issue.Key, issue.Generation, claim.Token(token))
		if err != nil {
			return nil, err
		}
		if read, ok := c.runOf(issue, lines, run); ran && ok && !slices.ContainsFunc(runs, func(held workflow.Run) bool {
			return held.Task == read.Task && held.Place == read.Place && held.Role == read.Role &&
				(held.Entry == read.Entry || held.Entry == 0 || read.Entry == 0)
		}) {
			runs = append(runs, read)
		}
	}
	slices.SortFunc(runs, func(x, y workflow.Run) int {
		return cmp.Or(cmp.Compare(x.Task, y.Task), cmp.Compare(x.Place, y.Place), cmp.Compare(x.Role, y.Role), cmp.Compare(x.Entry, y.Entry))
	})
	return runs, nil
}

// entries is the highest entry the record holds for each worker role of issue, by role, as the
// engine raises a new entry above it (enter): the highest its runs raised, whatever their step,
// mark and generation (record.RoleEntryRun), and where they raised none above it, the highest its
// phases rows hold (record.PhaseRowsEntry). The architect's entry is its own row's, no run's.
func (c Core) entries(ctx context.Context, tx pgx.Tx, issue string) ([]workflow.RoleEntry, error) {
	runs, err := c.store.EntryRuns(ctx, tx, []string{issue})
	if err != nil {
		return nil, err
	}
	rows, err := c.store.Phases(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	roles := map[claim.Role]bool{}
	for _, run := range runs {
		roles[run.Role] = true
	}
	for _, row := range rows {
		roles[row.Role] = true
	}
	delete(roles, claim.RoleArchitect)
	var entries []workflow.RoleEntry
	for _, role := range slices.Sorted(maps.Keys(roles)) {
		held, _ := record.RoleEntryRun(runs, issue, role)
		if entry := max(held.Entry.Entry, record.PhaseRowsEntry(rows, role)); entry > 0 {
			entries = append(entries, workflow.RoleEntry{Role: string(role), Entry: entry})
		}
	}
	return entries, nil
}

// runOf is run as the core reads it, where it is of issue's generation and of a task of the plan:
// its place on its task's line, 0 where a later version of the plan left that place off the line;
// Phase, the phase its start recorded (record.Run.Phase); Given says its entry holds the task its
// start wrote (record.RunEntry.Task); Reviewed is the head it proves a review read
// (Engine.ProvenReview); ReviewType that its start kept a step of the type review; BeforeWait that
// it started before the issue began to wait on its children (issues.children_waited_at). The run's
// pull request can differ from the task's preferred pull request, which is not evidence of what ran.
func (c Core) runOf(issue record.Issue, lines []line, run record.Run) (workflow.Run, bool) {
	if run.Ref.Generation() != issue.Generation {
		return workflow.Run{}, false
	}
	l, ok := lineOfRun(lines, run.Ref.Task().String())
	if !ok {
		return workflow.Run{}, false
	}
	ran, _ := run.Phase()
	var pull int64
	if run.PullRequest != nil {
		pull = int64(run.PullRequest.Number)
	}
	return workflow.Run{Task: l.task.Task, Place: l.place(record.TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()}),
		Role: string(run.Role), Claim: string(run.Claim), Entry: run.Entry.Entry, MovedBack: run.Entry.MovedBack, Given: run.Entry.Task != "",
		Reviewed: c.flow.ProvenReview(run), Phase: workflow.Phase(ran), ReviewType: plan.Type(run.Kept.Type) == plan.TypeReview,
		BeforeWait: issue.ChildrenWaitedAt != nil && TimeOf(run.StartedAt) < TimeOf(*issue.ChildrenWaitedAt),
		RaisedAt:   raisedAt(run), PullRequest: pull}, true
}

// raisedAt is when run's entry was raised: its start moment where its start raised an entry
// (record.RunEntry: "The run's start moment is when the entry was raised"), 0 where it raised none
// or the record holds no moment.
func raisedAt(run record.Run) core.Time {
	if run.Entry.Entry == 0 {
		return 0
	}
	return TimeOf(run.StartedAt)
}

// pullRequestRow is the pull request of task as the engine's completion reads it: the one the
// latest run of the task's place names, where that place has a run (none where the run names
// none), else the task's own; the issue's merge pull request for a run with no plan rows. At the
// merge of a task bound to a pull request no run decides (record.PlanTask.MergeBound): the task's
// own is the one its merge stands on, the bound one while it stands open or merged as the issue's
// own, else a replacement the record ranks first, whose reset the core then makes
// (resetForReplacement), so every read of the task at its merge reads the pull request the core
// bound it to, whatever an ended run of the merge names (record's mergeStandsOn, boundMergeRun).
func (c Core) pullRequestRow(ctx context.Context, tx pgx.Tx, issue string, stored *record.StoredPlan, task string) (*record.PullRequest, error) {
	row, ok := stored.TaskOf(task)
	switch {
	case stored == nil:
		return c.store.MergePullRequestRow(ctx, tx, issue)
	case !ok:
		return nil, nil
	}
	pr, ran, err := c.store.PullRequestRowOfLatestRun(ctx, tx, row.ID, row.Place)
	if err == nil && !ran {
		pr, err = c.store.PullRequestRowOfTask(ctx, tx, row.ID)
	}
	return pr, err
}

// mergePullOf reads into t, whose own pull request is own, the head of the pull request its merge
// stands on (Task.MergePull, MergePullHead) as the record holds that row, in own's repository: own's
// where it is own; none where the record holds no such row.
func (c Core) mergePullOf(ctx context.Context, tx pgx.Tx, own record.PullRequest, t *workflow.Task) error {
	if t.MergePull == 0 {
		return nil
	}
	bound := &own
	if t.MergePull != int64(own.Number) {
		var err error
		if bound, err = c.store.PullRequestRowByNumber(ctx, tx, own.Repo, int(t.MergePull)); err != nil {
			return err
		}
	}
	if bound != nil {
		t.MergePullHead = bound.HeadSHA
	}
	return nil
}

// pullRequestOf is pr as the core reads it: its state, head and draft flag, its name, task and
// branch, the working copy a task names for it, whether it merged into another issue's branch, its
// merge forward, its pushes, GitHub's last reads of its merge state with the evidence beside them,
// the check runs on its head, the review decision it holds of its own, the project's
// review_on_github, and since S3 its base, the newest deciding review it consumed
// (record.PullRequest.ReviewSeen) and its approval, with why it last reset and the merger's mark
// (R13 v117).
func (c Core) pullRequestOf(issue record.Issue, pr record.PullRequest) workflow.PullRequest {
	read := workflow.PullRequest{State: string(pr.State), Head: pr.HeadSHA, Draft: pr.Draft, Repo: pr.Repo, Number: int64(pr.Number),
		Task: pr.Task, Branch: pr.Branch, MergedIntoIssueBase: pr.MergedIntoIssueBase, WorkingCopy: c.flow.WorkingCopyArg(issue, pr.Branch),
		MergeForward: mergeForwardOf(pr.MergeForward), MergeState: string(pr.MergeState), Mergeability: string(pr.Mergeability),
		HeadChecks: string(pr.HeadChecks), Checks: c.flow.HeadChecks(pr), NullMergeableReads: int64(pr.NullMergeableReads),
		NullMergeableSince: TimeOf(pr.NullMergeableSince), StateReadAt: TimeOf(pr.StateReadAt), EvidenceReadAt: TimeOf(pr.EvidenceReadAt),
		ConflictingHead: pr.ConflictingHead, Decision: decisionOf(pr.ReviewDecision),
		Base: pr.Base, SeenAt: TimeOf(pr.ReviewSeen.SubmittedAt), SeenID: pr.ReviewSeen.ID, CommentReviews: c.flow.CommentReviews()}
	read.Approval, read.ResetWhy, read.MergerTold = approvalOf(pr.Approval)
	for _, push := range pr.Pushes {
		read.Pushes = append(read.Pushes, workflow.Push{Before: push.Before, SHA: push.SHA})
	}
	if pr.ReviewsRequested != nil {
		read.ReviewRequests, read.ReviewRequestsRead = int64(*pr.ReviewsRequested), true
	}
	if pr.ConflictRead != nil {
		read.ConflictRead = pr.ConflictRead.Head
	}
	return read
}

func mergeForwardOf(m *record.MergeForward) workflow.MergeForward {
	if m == nil {
		return workflow.MergeForward{}
	}
	read := workflow.MergeForward{Head: m.Head, Base: m.Base, Role: string(m.Role), Phase: workflow.Phase(m.Phase), Own: m.Own,
		Landed: m.Landed, Withdrawn: m.Withdrawn}
	for _, landed := range m.Earlier {
		read.Earlier = append(read.Earlier, workflow.LandedMergeForward{Head: landed.Head, Landed: landed.Landed})
	}
	return read
}

// forwardOf is Dispatch's answer, of the pull request's newest forward-merge observation, to whether
// only merges of main lead from its From to its Head, as the core reads it (workflow.Forward): the
// pair and whether the read found it so, where the answer decides it
// (dispatch.ForwardMergeAnswer.Carries). It is no answer, From "", where the pull request holds no
// observation, its read is pending, Dispatch could not read it, or the answer decides nothing (a
// response from a Dispatch built before base_merges_only, which holds no such field): the task then
// waits, and is neither carried nor sent back.
func forwardOf(read *record.ForwardRead) workflow.Forward {
	if read == nil || read.Answer == nil {
		return workflow.Forward{}
	}
	carries, decided := read.Answer.Carries()
	if !decided {
		return workflow.Forward{}
	}
	return workflow.Forward{From: read.From, To: read.Head, Carries: carries}
}

// decisionOf is d as the core reads a review decision, the zero decision for none.
func decisionOf(d *record.ReviewDecision) workflow.ReviewDecision {
	if d == nil {
		return workflow.ReviewDecision{}
	}
	read := workflow.ReviewDecision{State: d.State, Head: d.Head, Body: d.Body, Person: d.Person, Refused: d.Refused,
		ToldHead: d.ToldStuckHead, ToldState: string(d.ToldStuckState), Review: d.Review, Entry: d.Entry, Base: d.Base,
		Stuck: slices.Clone(d.Stuck)}
	if deferred := d.DeferredStuck; deferred != nil {
		read.Deferred = workflow.DeferredStuck{Repo: deferred.Repo, Number: int64(deferred.Number), Head: deferred.Head,
			Record: deferred.HandoffRecord, Version: int64(deferred.HandoffVersion), Episode: deferred.Episode}
	}
	for _, told := range d.ToldStuck {
		read.Told = append(read.Told, workflow.StuckTold{State: string(told.State), Hold: string(told.Hold)})
	}
	return read
}

// approvalOf is a as the core reads the approval of a task's own pull request (R13 v117): yes or no,
// why it last reset and the merger's mark; the zero approval for none.
func approvalOf(a *record.Approval) (approval workflow.Approval, resetWhy, mergerTold string) {
	if a == nil {
		return workflow.Approval{}, "", ""
	}
	return workflow.Approval{Yes: a.Yes, Head: a.Head}, a.ResetWhy, a.MergerTold
}

// reviewsOf is each claim's review read of a phases row, by claim; nil for none.
func reviewsOf(reviews map[claim.Token]record.ReviewRead) []workflow.ReviewRead {
	var read []workflow.ReviewRead
	for token, review := range reviews {
		read = append(read, workflow.ReviewRead{Claim: string(token), Head: review.Head, Entry: review.Entry})
	}
	slices.SortFunc(read, func(x, y workflow.ReviewRead) int { return cmp.Compare(x.Claim, y.Claim) })
	return read
}

// childrenWaitOf is the issue's wait on its open children as the core reads it, the zero wait for
// none.
func childrenWaitOf(w *record.ChildrenWait) workflow.ChildrenWait {
	if w == nil {
		return workflow.ChildrenWait{}
	}
	return workflow.ChildrenWait{Owner: w.Owner.String(), Start: workflow.Phase(w.Start), Reason: w.Reason, Since: TimeOf(w.Since),
		Children: slices.Clone(w.Children)}
}

// planRolesOf is each role the plan defines, sorted; nil for none.
func planRolesOf(stored *record.StoredPlan) []string {
	if stored == nil {
		return nil
	}
	var roles []string
	for _, role := range stored.Roles {
		roles = append(roles, role.Role)
	}
	slices.Sort(roles)
	return roles
}

// headsOf is inputs as the record's map of key to head.
func headsOf(inputs []workflow.Input) map[string]string {
	heads := make(map[string]string, len(inputs))
	for _, input := range inputs {
		heads[input.Key] = input.Head
	}
	return heads
}

// TimeOf is t as runner time, 0 for the zero time. The daemon gives an event the moment its source
// saw it through TimeOf, as the event's source time.
func TimeOf(t time.Time) core.Time {
	if t.IsZero() {
		return 0
	}
	return core.Time(t.UnixMilli())
}

// clockOf is runner time t as a moment, the zero time for 0.
func clockOf(t core.Time) time.Time {
	if t == 0 {
		return time.Time{}
	}
	return time.UnixMilli(int64(t)).UTC()
}
