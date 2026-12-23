package workflow

import (
	"context"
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
	if fact.Role == claim.RoleArchitect {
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
		if err := e.conflictNoticesAtLaunch(ctx, tx, *issue, stored, fact, ready); err != nil {
			return intake.Result{}, err
		}
		if err := e.askAgainAtLaunch(ctx, tx, *issue, stored, fact, ready, runs); err != nil {
			return intake.Result{}, err
		}
		if !stepped {
			scope, err = e.scopeOfRole(ctx, tx, *issue, fact.Role, ready)
			if err != nil {
				return intake.Result{}, err
			}
		}
		if err := e.holdSentWorker(ctx, tx, scope, fact.Role, ready, runs); err != nil {
			return intake.Result{}, err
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

// QueueCatchUp is the one composer of an architect's catch-up, which both the ready (claimReady)
// and a hand-over that finds a root with an architect to tell (HandOverKept) write through, so the
// two never compose one differently. It states what issue's architect owns as the record holds it
// (TreeCatchUp) — a root's whole tree, a child's own issue and every issue under it — for launch,
// the launch it was written for, so a failed forward of an older one is not queued again behind it
// (the outbox's rehold). The row is queued on issue's own key, and the outbox publishes it to
// issue's own architect and to no other (the daemon's noticeArchitect): a child's catch-up that
// reached the architect above it would be read there as that architect's own state. The issues it
// states are the record at the moment the row is queued; the outbox states them again when it
// delivers the row (the daemon's deliverNotice), from the same issue, so the architect reads the
// record as it stands then. The row still carries the whole of what it states as queued, not only
// what deliverNotice keeps of it, because an older daemon put back after a rollback delivers a
// queued row's payload as it stands (catch_up_delivery_test.go pins the queued payload for that
// reason).
//
// relaunch is the sentence of what the last let-go of the architect's process ended, which a
// launch's ready carries while the claim's record of it is untold (intake.ClaimReady.Relaunch),
// and "" from every other caller. The notice's reason — the text the architect reads of the
// catch-up — opens with it (CatchUpReason), so the architect reads what died with its last
// process before it reads its issues. The row keeps the sentence as the ready carried it
// (record.CatchUp.Relaunch), and the delivery puts it in front of the reason it composes again
// from the issues as they stand then, unchanged: it says what ended before this launch, which no
// later read of the record makes truer, while the issues are the record's now. The copy tells
// nothing: the record is the claim's, and it is told at the confirmation of a prompt the claim's
// machine sends that tells the same record (supervise's confirm, Delivery.message), which the
// outbox's publish of this notice does not see.
//
// A catch-up an earlier launch never had delivered is dropped first (DropCatchUps), so the agent is
// given one catch-up, computed now. A root's names again the decisions the dropped one named — the
// drop releases them in this transaction — with any kept since. A catch-up that carries kept
// decisions is not dropped while any row of its telling — itself, the row it copies, or a re-held
// copy of either — holds a claim (a lease token), whatever its lease_until says: that row may still
// be running or publishing past its lease, and the decisions the catch-up claims are that telling's
// to settle, so this one names only what nobody claims. A child's names no decision: what
// a person decided while nobody could hear it is kept for the tree (ParkedDecisionTask keys it by
// tree) and stays the root architect's, so a child's catch-up carries no Decided and no Kept. The
// notice goes through the outbox like any other, so it is held and re-held as they are.
//
// The catch-up is due now. The one the wake pacing holds is the paced ready's alone (claimReady,
// queueCatchUp): every other caller writes one no pacing holds (CatchUpTheTreesOwed for
// HandOverKept). Each writer of a catch-up tells the owner its owed acceptance after it by the
// ready's one rule (tellOwedAfterCatchUp): claimReady and Engine.CatchUpTheTreesOwed.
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

// CatchUpReason is a catch-up's reason: the reason of the issues its architect owns
// (TreeCatchUp), behind the sentence of what the last let-go of the architect's process ended
// where the ready carried one (QueueCatchUp's relaunch, record.CatchUp.Relaunch). The queueing and
// the delivery (the daemon's readNoticeTree) both compose it here, so the delivery's own read of
// those issues keeps the sentence the row was queued with.
func CatchUpReason(relaunch, tree string) string {
	if relaunch == "" {
		return tree
	}
	return relaunch + "\n\n" + tree
}

func queuedRowCovers(run record.RoleRun, root record.Issue, current phase.Phase) bool {
	stop := actingStop(run, root)
	return stop != 0 || queuedStartActs(run, stop, current)
}

// ReadyNoTaskLine is the message a phase worker's ready logs when it queues the worker no task,
// with the rule that decided so as its reason (the ReadyNoTask values). Such a worker waits for
// something else to prompt it, and the reason is what tells a wait the workflow meant from one no
// rule answered.
const ReadyNoTaskLine = "workflow: a ready phase worker is given no phase task"

// The reasons ReadyNoTaskLine carries: one for each rule of claimReady and readyWorkerTask that
// queues a phase worker's ready nothing.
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
	if OwedEntry(run, *root, role, entry.Entry.Entry) {
		if err := e.sendOwedEntry(ctx, tx, scope, role, entry, rows, startMarks{}); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: a ready worker behind the entry its run names is sent that entry's work",
			"issue", issue.Key, "role", role, "phase", at, "entry", entry.Entry.Entry, "launch", fact.Launch)
		return nil
	}
	if held.CompletedPhase.Matches(held.Session, issue.GenerationOf("start", role), scope.workPhase(), scope.pullRequestTask(), entry.Entry.Entry, held.WorkRevision) {
		e.gaveNoTask(ctx, fact, at, ReadyNoTaskCompleted)
		return nil
	}
	resume, err := e.resumeTaskFrom(ctx, tx, scope.of(role), rows)
	if err != nil {
		return err
	}
	named := NamesTheRound(role)
	if named {
		row := phaseRowIn(rows, issue, scope.walk, role)
		if !e.keepsOneCommit(scope.walk, role) {
			row, err = reviewHistoryRow(ctx, tx, e.store, issue, scope.walk.Task, row, []record.Run{entry})
			if err != nil {
				return err
			}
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
	if err := e.enqueue(ctx, tx, issue.Key, startRequest(scope, role, worker, resume, entry.Entry.Entry, startMarks{resumeTask: true, resend: true, roundNamed: named})); err != nil {
		return err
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

// TreeCatchUp is what issue's architect owns as the record holds it, the record half of a
// catch-up (record.CatchUpTree). A tree root's architect owns its whole tree: the catch-up says
// whether a hand-over created the root at this generation, and whether its old root's gate came
// with it, each design-gate step the root must hold open and how it stands, and every issue of the
// tree in key order. The steps are the ones the tree's work waits on (record.TreeGate.Required),
// so a criteria row the architect registered beside a deployment that gates spec and not criteria
// is listed after the spec, gated as the spec is. A child's architect owns the child and every
// issue whose recorded parent chain reaches it (record.Beneath), listed in key order at the
// child's own generation: a child registers no gate and no hand-over creates one, so its catch-up
// states no step and is neither handed over nor carried.
//
// With it comes the notice's reason, which says whose issues these are and names, in key order,
// the listed issues waiting for this architect's acceptance (awaitingAcceptance). No worker runs
// in accepting, and the one phase-finished notice that moved an issue there went to the architect
// that owned the issue then: a root's ends undelivered while the root's architect claim has failed
// (the outbox's notice), and a child's went past its failed architect to the architect above it
// (the owner walk). So an architect that comes back learns of the wait from its catch-up alone;
// the reason names these keys so that the catch-up, which a revived architect reads as its issues
// already running, says what is the architect's own to do.
//
// The reason also names, for each listed issue still in the workflow, in key order, the roots
// that rest on its approval and are still in the workflow (record.RestingRoots,
// dispatch://INFRA-3320 R8), read for all of them at once (record.RestingRootsOn): their work holds
// that issue's acceptance and its close, and a resting-root notice that told of one is ended
// undelivered when the architect's claim has failed, as the phase-finished notice is, so the
// reason names them beside the accepting list (restingClause).
//
// It is a pure read of the record in tx and writes nothing: the generation and the launch, and the
// kept decisions a catch-up names and claims, are QueueCatchUp's. It is called twice for one
// catch-up, each time for the issue the row is queued on: where the row is queued (QueueCatchUp),
// and where the outbox delivers it (the daemon's readNoticeTree, inside the delivery's own read of
// the tree), so what the architect reads is the record at the moment of delivery rather than at
// the moment the row was written (dispatch://INFRA-2819).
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
	var live []string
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
		live = append(live, member.Key)
	}
	awaiting, err := awaitingAcceptance(ctx, tx, store, issue, accepting)
	if err != nil {
		return record.CatchUpTree{}, "", err
	}
	resting, err := record.RestingRootsOn(ctx, tx, store, live)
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
	for _, key := range live {
		if roots := resting[key]; len(roots) > 0 {
			reason += restingClause(key, roots)
		}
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
