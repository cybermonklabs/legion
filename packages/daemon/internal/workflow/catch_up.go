package workflow

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) claimReady(ctx context.Context, tx pgx.Tx, fact intake.ClaimReady) (intake.Result, error) {
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil {
		if fact.Role != claim.RoleArchitect {
			e.gaveNoTask(ctx, fact, "", ReadyNoTaskUnrecorded)
		}
		return intake.Result{}, nil
	}
	if fact.Role == claim.RoleArchitect && fact.Reoffer == nil {
		if err := e.conflictNoticesAtLaunch(ctx, tx, *issue, nil, fact, ""); err != nil {
			return intake.Result{}, err
		}
	} else {
		runs, err := e.store.Runs(ctx, tx, []string{issue.Key})
		if err != nil {
			return intake.Result{}, err
		}
		rows, err := e.store.Phases(ctx, tx, issue.Key)
		if err != nil {
			return intake.Result{}, err
		}
		stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
		if err != nil {
			return intake.Result{}, err
		}
		ready, err := claimOf(*issue, fact.Role, fact.Claim)
		if err != nil {
			return intake.Result{}, err
		}
		scope, stepped, works, err := readyStepOf(*issue, stored, fact.Role, ready, runs)
		if err != nil {
			return intake.Result{}, err
		}
		if !works {
			last, ran, err := claimRun(ctx, e.store, tx, *issue, ready)
			if err != nil {
				return intake.Result{}, err
			}
			works = ran && last.Ref.Generation() == issue.Generation && last.Role == fact.Role
		}
		if !works {
			e.gaveNoTask(ctx, fact, issue.Phase, ReadyNoTaskNotWorker)
			return intake.Result{}, nil
		}
		if fact.Reoffer == nil {
			if err := e.conflictNoticesAtLaunch(ctx, tx, *issue, stored, fact, ready); err != nil {
				return intake.Result{}, err
			}
		}
		if !stepped {
			e.gaveNoTask(ctx, fact, issue.Phase, ReadyNoTaskNoStep)
			return intake.Result{}, nil
		}
		return intake.Result{}, e.readyWorkerTask(ctx, tx, *issue, scope, fact, ready, rows)
	}
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		if issue.Lingers() || record.OutOfWorkflow(issue.Status) {
			return intake.Result{}, nil
		}
	} else {
		if !record.InWorkflow(*issue) {
			return intake.Result{}, nil
		}
		if lingers, err := record.TreeLingers(ctx, e.store, tx, issue.Tree); err != nil || lingers {
			return intake.Result{}, err
		}
	}
	var hold func(id int64, issue string)
	if fact.Paced {
		hold = e.cfg.HoldCatchUp
	}
	if err := queueCatchUp(ctx, tx, e.store, e.cfg.Steps, *issue, fact.Launch, fact.Relaunch, e.now(), hold); err != nil {
		return intake.Result{}, err
	}
	return intake.Result{}, e.tellOwedAfterCatchUp(ctx, tx, *issue, fact.Launch, toldByCatchUp)
}

func QueueCatchUp(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, issue record.Issue, launch uint64, relaunch string, now time.Time) error {
	return queueCatchUp(ctx, tx, store, steps, issue, launch, relaunch, now, nil)
}

func queueCatchUp(ctx context.Context, tx pgx.Tx, records record.Store, steps []record.DesignStep, issue record.Issue, launch uint64,
	relaunch string, now time.Time, hold func(id int64, issue string)) error {
	tree, reason, err := TreeCatchUp(ctx, tx, records, steps, issue)
	if err != nil {
		return err
	}
	catchUp := record.CatchUp{Generation: issue.Generation, Launch: launch, Relaunch: relaunch, CatchUpTree: tree}
	if _, err := records.DropCatchUps(ctx, tx, issue.Key); err != nil {
		return err
	}
	var kept *record.KeptDecisions
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		var decided string
		if decided, kept, err = ParkedDecisionTask(ctx, tx, records, steps, issue); err != nil {
			return err
		}
		catchUp.Decided, catchUp.Kept = decided, kept
	}
	notice := record.Notice{Kind: "catch-up", Role: claim.RoleArchitect, Reason: CatchUpReason(relaunch, reason), CatchUp: &catchUp}
	if hold == nil {
		return EnqueueNaming(ctx, tx, records, issue.Key, issue.Tree, notice, kept, now)
	}
	notice.PacedAt, notice.PacedFrom = record.CatchUpHeldAt, now
	id, err := enqueueNamingID(ctx, tx, records, issue.Key, issue.Tree, notice, kept, record.CatchUpHeldAt)
	if err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { hold(id, issue.Key) })
	return nil
}

func CatchUpReason(relaunch, tree string) string {
	if relaunch == "" {
		return tree
	}
	return relaunch + "\n\n" + tree
}

func queuedRowCovers(run record.RoleRun, root record.Issue, current phase.Phase) bool {
	stop := ActingStop(run, root)
	return stop != 0 || queuedStartActs(run, stop, current)
}

const ReadyNoTaskLine = "workflow: a ready phase worker is given no phase task"

const (
	ReadyNoTaskUnrecorded    = "the issue is not recorded"
	ReadyNoTaskNotWorker     = "another claim works the role's step"
	ReadyNoTaskNoStep        = "the role has no open step"
	ReadyNoTaskOutOfWorkflow = "the issue is out of the workflow"
	ReadyNoTaskNoRoot        = "the tree root is not recorded"
	ReadyNoTaskLingers       = "the tree lingers"
	ReadyNoTaskPhaseFinished = "the phase's terminating fact has come"
	ReadyNoTaskNoClaim       = "the daemon holds no claim row of the worker"
	ReadyNoTaskHoldsWork     = "the claim holds work of the phase"
	ReadyNoTaskQueuedRow     = "a queued start or stop covers the role"
	ReadyNoTaskCompleted     = "this session completed the assignment"
)

func (e *Engine) readyWorkerTask(ctx context.Context, tx pgx.Tx, issue record.Issue, scope TaskScope, fact intake.ClaimReady, token claim.Token,
	rows []record.PhaseRow) error {
	if record.OutOfWorkflow(issue.Status) {
		e.gaveNoTask(ctx, fact, issue.Phase, ReadyNoTaskOutOfWorkflow)
		return nil
	}
	role := fact.Role
	issue, at := scope.issue, scope.at()
	stood := at
	if scope.reviewOpen() {
		stood = phase.Reviewing
	}
	root, err := e.store.Issue(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	if root == nil {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskNoRoot)
		return nil
	}
	if root.Lingers() {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskLingers)
		return nil
	}
	finished, err := phaseFinishedByRun(ctx, e.store, e.cfg.RepositoryRenames, tx, issue.Key, at)
	if err != nil {
		return err
	}
	if finished != nil {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskPhaseFinished)
		return nil
	}
	if reoffer := fact.Reoffer; reoffer != nil {
		current, err := store.ReadClaimForUpdate(ctx, tx, token)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if current.Pending != nil || current.Generation != fact.Launch || current.Session != reoffer.Session ||
			current.WorkRevisionOp != reoffer.Operation || !current.CompletedPhaseOwns(reoffer.Key) {
			return nil
		}
	}
	run, err := e.store.RoleRun(ctx, tx, token, issue, role)
	if err != nil {
		return err
	}
	held := run.Claim
	if held == nil {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskNoClaim)
		return nil
	}
	if supervise.HoldsWork(held.Pending) {
		ended, err := e.heldLookEnded(ctx, tx, issue, held.Role, *held.Pending)
		if err != nil {
			return err
		}
		if !ended {
			e.gaveNoTask(ctx, fact, at, ReadyNoTaskHoldsWork)
			return nil
		}
	}
	if queuedRowCovers(run, *root, at) {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskQueuedRow)
		return nil
	}
	entry, err := e.entryRunOn(ctx, tx, issue, scope.walk, role)
	if err != nil {
		return err
	}
	if fact.Reoffer == nil && OwedEntry(run, *root, role, entry.Entry.Entry) {
		if err := e.sendOwedEntry(ctx, tx, scope, role, entry, rows, startMarks{}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a ready worker behind the entry its run names is sent that entry's work",
			"issue", issue.Key, "role", role, "phase", at, "entry", entry.Entry.Entry, "launch", fact.Launch)
		return nil
	}
	finishedAssignment := held.CompletedPhase.Matches(held.Session, issue.GenerationOf("start", role), scope.workPhase(),
		scope.pullRequestTask(), entry.Entry.Entry, held.WorkRevision)
	switch {
	case fact.Reoffer == nil && finishedAssignment:
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskCompleted)
		return nil
	case fact.Reoffer != nil && !finishedAssignment:
		return nil
	}
	resume, err := e.resumeTaskFrom(ctx, tx, scope.of(role), rows)
	if err != nil {
		return err
	}
	named := NamesTheRound(role)
	if named {
		row := phaseRowIn(rows, issue, scope.walk, role)
		row, err = reviewHistoryRow(ctx, tx, e.store, issue, scope.walk.Task, row, []record.Run{entry})
		if err != nil {
			return err
		}
		row = reviewRunRow(row, entry)
		other, err := otherReviewForRound(ctx, tx, e.store, issue, stood, scope.plan, rows, row)
		if err != nil {
			return err
		}
		resume = namingReviewRun(resume, role, stood, scope.plan, row, entry, other)
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return err
	}
	worker, err := record.SuperviseClaimNamed(project, issue.Key, role, token)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, startRequest(scope, role, worker, resume, entry.Entry.Entry,
		startMarks{resumeTask: true, resend: true, roundNamed: named}, e.cfg.TaskPluginFloor)); err != nil {
		return err
	}
	if fact.Reoffer != nil {
		e.logOnCommit(ctx, "workflow: re-offering the completed assignment after a restarted daemon received its refusal",
			"claim", token, "key", fact.Reoffer.Key, "issue", issue.Key, "role", role)
		return nil
	}
	e.logOnCommit(ctx, "workflow: a ready worker that holds its issue's phase with no work pending is given its phase's task",
		"issue", issue.Key, "role", role, "phase", at, "launch", fact.Launch)
	return nil
}

func (e *Engine) gaveNoTask(ctx context.Context, fact intake.ClaimReady, at phase.Phase, reason string) {
	e.logOnCommit(ctx, ReadyNoTaskLine, "issue", fact.Issue, "role", fact.Role, "phase", at, "launch", fact.Launch, "reason", reason)
}

func readyStep(issue record.Issue, role claim.Role) (record.RunningStep, bool) {
	for _, step := range issue.Running {
		if issue.TakesWork(step) && step.Role == role {
			return step, true
		}
	}
	return record.RunningStep{}, false
}

func readyStepOf(issue record.Issue, stored *record.StoredPlan, role claim.Role, ready claim.Token, runs []record.Run) (scope TaskScope, stepped, works bool, err error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return TaskScope{}, false, false, err
	}
	open := false
	for _, step := range OpenStepsOf(issue) {
		if step.Role != role {
			continue
		}
		open = true
		worker, err := StepWorker(project, issue.Key, step, runs)
		if err != nil {
			return TaskScope{}, false, false, err
		}
		if worker == ready {
			scope, err = scopeOfStepOn(issue, stored, step)
			if err != nil {
				return TaskScope{}, false, false, err
			}
			scope.attachRun(runs)
			return scope, true, true, nil
		}
	}
	if open {
		return TaskScope{}, false, false, nil
	}
	workers, err := roleWorkers(project, issue.Key, role, runs)
	return TaskScope{}, false, err == nil && slices.Contains(workers, ready), err
}

func openStepIn(open []record.RunningStep, role claim.Role) (record.RunningStep, bool) {
	if at := slices.IndexFunc(open, func(step record.RunningStep) bool { return step.Role == role }); at >= 0 {
		return open[at], true
	}
	return record.RunningStep{}, false
}

func (e *Engine) heldLookEnded(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, pending supervise.Delivery) (bool, error) {
	if pending.CheckLook.Look <= 0 {
		return false, nil
	}
	check, err := e.store.ProductionCheckAt(ctx, tx, issue.Key, pending.CheckLook.OpenedAt)
	if err != nil {
		return false, err
	}
	return !record.LookHolds(&issue, check, role, pending.CheckLook, pending.LookID), nil
}

func TreeCatchUp(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, issue record.Issue) (record.CatchUpTree, string, error) {
	catchUp := record.CatchUpTree{Gates: []record.CatchUpGate{}}
	root := claim.IsTreeRoot(issue.Key, issue.Tree)
	if root {
		handed, err := ArchitectCarried(ctx, tx, store, issue)
		if err != nil {
			return record.CatchUpTree{}, "", err
		}
		if handed != nil {
			catchUp.HandedOver, catchUp.Carried = true, handed.GateCarried
		}
		gates, err := store.GatesOf(ctx, tx, issue.Key)
		if err != nil {
			return record.CatchUpTree{}, "", err
		}
		gated := classify.TreeSteps(steps, gates)
		required := record.TreeGate{Steps: steps, Rows: gates}.Required()
		catchUp.Gates = make([]record.CatchUpGate, 0, len(required))
		for _, step := range required {
			stated := record.CatchUpGate{Step: step, Gated: slices.Contains(gated, step)}
			if recorded, ok := gates[step]; ok {
				stated.Artifact, stated.Version, stated.Open = recorded.ArtifactID, recorded.LatestVersion, record.ToldStanding(recorded)
				if recorded.ApprovedVersion != nil && !recorded.OnBasis() {
					stated.Approved = *recorded.ApprovedVersion
				}
				if recorded.Basis != nil {
					stated.Pending, stated.Basis = recorded.PendingOnBasis(), record.CatchUpBasisOf(*recorded.Basis)
				}
			} else {
				stated.Unregistered = true
			}
			catchUp.Gates = append(catchUp.Gates, stated)
		}
	}
	members, err := store.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return record.CatchUpTree{}, "", err
	}
	owned := map[string]bool{issue.Key: true}
	for _, under := range record.Beneath(issue, members) {
		owned[under.Key] = true
	}
	var stepKeys []string
	for _, member := range members {
		if owned[member.Key] && member.Phase == phase.Step {
			stepKeys = append(stepKeys, member.Key)
		}
	}
	var runs []record.Run
	if len(stepKeys) > 0 {
		runs, err = store.OpenRuns(ctx, tx, stepKeys)
		if err != nil {
			return record.CatchUpTree{}, "", err
		}
	}
	catchUp.Issues = make([]record.CatchUpIssue, 0, len(owned))
	var accepting []record.Issue
	for _, member := range members {
		if !owned[member.Key] {
			continue
		}
		listed := record.CatchUpIssue{Key: member.Key, Title: member.Title, Phase: member.Phase, Status: member.Status}
		if member.Phase == phase.Step {
			listed.StepRole = member.RunWorkerAt(runs, "", phase.Step)
		}
		if member.Parent != nil {
			listed.Parent = *member.Parent
		}
		catchUp.Issues = append(catchUp.Issues, listed)
		if !record.InWorkflow(member) {
			continue
		}
		if member.Phase == phase.Accepting {
			accepting = append(accepting, member)
		}
	}
	awaiting, err := awaitingAcceptance(ctx, tx, store, issue, accepting)
	if err != nil {
		return record.CatchUpTree{}, "", err
	}
	var reason string
	if root {
		reason = fmt.Sprintf("the tree of %s at generation %d as the daemon records it now; start or resume it as your role says", issue.Key, issue.Generation)
	} else {
		reason = fmt.Sprintf("the issues under %s, which you own, at generation %d as the daemon records them now; start or resume your issue as your role says", issue.Key, issue.Generation)
	}
	if len(awaiting) > 0 {
		reason += fmt.Sprintf("; in accepting, waiting for your acceptance, which no worker gives: %s (read the evidence, then sign_off or request_backward_move)", strings.Join(awaiting, ", "))
	}
	for _, step := range catchUp.Gates {
		if !step.Unregistered {
			continue
		}
		if step.Gated {
			reason += "\n\nRegister only missing design-gate steps with `register_gate`. " +
				"If you register both documents, register Verification before the spec. " +
				"For a gated step, register the version sent for approval or already approved."
		} else {
			reason += "\n\nRegister the current spec with `register_gate`. Do not request approval for this registration."
		}
		break
	}
	return catchUp, reason, nil
}

func awaitingAcceptance(ctx context.Context, tx pgx.Tx, store record.Store, issue record.Issue, accepting []record.Issue) ([]string, error) {
	if len(accepting) == 0 {
		return nil, nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	architect, err := claim.NewToken(project, issue.Key, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	walk, err := record.ReadOwnerWalk(ctx, store, tx, project, issue.Tree)
	if err != nil {
		return nil, err
	}
	awaiting := make([]string, 0, len(accepting))
	for _, waiting := range accepting {
		owner, err := walk.Architect(waiting, false)
		if err != nil {
			return nil, err
		}
		if owner == architect {
			awaiting = append(awaiting, waiting.Key)
		}
	}
	return awaiting, nil
}
