package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func queuedRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.OutboxPayload, at time.Time) (record.OutboxRow, error) {
	start, ok := payload.(record.SuperviseRequest)
	if !ok {
		return record.NewOutboxRow(issue, payload, at)
	}
	return StartRow(ctx, tx, store, issue, start, at)
}

// StartRow builds a worker's start, including a start queued for news alone.
func StartRow(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time) (record.OutboxRow, error) {
	return startRowOnPlan(ctx, tx, store, issue, start, at, nil)
}

func startRowOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start record.SuperviseRequest, at time.Time, stored *record.StoredPlan) (record.OutboxRow, error) {
	if start.Op != "start" || (start.Task == "" && !start.News) {
		return record.NewOutboxRow(issue, start, at)
	}
	if start.Phase != "" && start.Role != claim.RoleArchitect && start.RetroRun == 0 {
		if err := nameStartBranch(ctx, tx, store, issue, &start, stored); err != nil {
			return record.OutboxRow{}, err
		}
	}
	if start.Task != "" && NamesTheRound(start.Role) && !start.RoundNamed {
		named, err := roundTaskOnPlan(ctx, tx, store, issue, &start, stored)
		if err != nil {
			return record.OutboxRow{}, err
		}
		start.Task, start.RoundNamed = named, true
	}
	return record.NewOutboxRow(issue, start, at)
}

// RoundTask names the round of the stored run this start addresses, never another task's role row.
// A task at a join whose review step runs (TaskScope.reviewOpen, tester+reviewer in testing) is
// named as in reviewing, since the reviewer works its round there.
func RoundTask(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest) (string, error) {
	return roundTaskOnPlan(ctx, tx, store, issue, start, nil)
}

func roundTaskOnPlan(ctx context.Context, tx pgx.Tx, store record.Store, issue string, start *record.SuperviseRequest, stored *record.StoredPlan) (string, error) {
	if start.RoundNamed || !NamesTheRound(start.Role) {
		return start.Task, nil
	}
	standing, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	if standing == nil {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	project, err := claim.ProjectToken(standing.Project)
	if err != nil {
		return "", err
	}
	token, err := start.ClaimOf(project, issue)
	if err != nil {
		return "", err
	}
	var run record.Run
	var found bool
	if start.PlanTask != "" && start.Entry == 0 {
		run, found, err = store.LastRunOfRole(ctx, tx, issue, standing.Generation, start.PlanTask, start.Role)
	} else if start.Entry != 0 {
		run, found, err = store.RunOfEntry(ctx, tx, issue, standing.Generation, token, start.Role, start.Entry)
	} else {
		run, found, err = store.RunOfClaim(ctx, tx, issue, standing.Generation, token)
	}
	if err != nil {
		return "", err
	}
	if !found || run.Role != start.Role || start.PlanTask != "" && run.Ref.Task().String() != start.PlanTask {
		return namingTheReviewRound(start.Task, start.Role, "", nil, record.PhaseRow{}, ""), nil
	}
	if stored == nil {
		stored, err = store.Plan(ctx, tx, issue, standing.Generation)
		if err != nil {
			return "", err
		}
	}
	rows, err := store.Phases(ctx, tx, issue)
	if err != nil {
		return "", err
	}
	row, _ := record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
	at, _ := run.Phase()
	if scope, ok := scopeOn(*standing, stored, run.Ref.Task().String()); ok {
		at = scope.at()
		if scope.reviewOpen() {
			at = phase.Reviewing
		}
	}
	var roles []record.PlanRole
	if stored != nil {
		roles = stored.Roles
	}
	if !keepsOneReviewCommit(roles, start.Role) {
		row, err = reviewHistoryRow(ctx, tx, store, *standing, run.Ref.Task().String(), row, []record.Run{run})
		if err != nil {
			return "", err
		}
	}
	row = reviewRunRow(row, run)
	other, err := otherReviewForRound(ctx, tx, store, *standing, at, stored, rows, row)
	if err != nil {
		return "", err
	}
	return namingReviewRun(start.Task, run.Role, at, stored, row, run, other), nil
}

func namingReviewRun(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, run record.Run, other string) string {
	if claim.IsDeploymentRole(role) {
		if !stepTypeNamesTheRound(role, at) || plan.Type(run.Kept.Type) != plan.TypeReview {
			return task
		}
		return namingReviewHead(task, row.ReviewedHead, other)
	}
	return namingTheReviewRound(task, role, at, stored, row, other)
}

type startMarks struct {
	resend               bool
	retryReason          string
	resumeTask           bool
	roundNamed           bool
	ruleResume           bool
	freshSession         bool
	readmission          *record.Readmission
	reasserts            bool
	afterSignOff         bool
	owedEffect           int64
	obligation           *record.ObligationRef
	obligationGeneration uint64
}

func (e *Engine) started(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, entry int64, marks startMarks) error {
	move := newsOfTheIssue
	if marks.reasserts {
		move = reassertion
	}
	worker, err := e.taskWorkerNamed(ctx, tx, s, role)
	if err != nil {
		return err
	}
	if marks.readmission == nil {
		marks.readmission = readmissionIn(ctx, s.issue.Key)
	}
	start := startRequest(s, role, worker, task, entry, marks)
	start.StartAt = startAtOf(s)
	return startOrOwe(ctx, tx, e.store, e.cfg.SlotRule, s.issue, start, e.now(), move, s.plan)
}

type readmissionKey struct{}

func withReadmission(ctx context.Context, r record.Readmission) context.Context {
	return context.WithValue(ctx, readmissionKey{}, r)
}

func readmissionIn(ctx context.Context, issue string) *record.Readmission {
	if r, ok := ctx.Value(readmissionKey{}).(record.Readmission); ok && r.Issue == issue {
		return &r
	}
	return nil
}

func startAtOf(s TaskScope) *record.StartAt {
	issue := s.issue
	if s.walk.Branch != "" && s.walk.Branch != claim.IssueBranch(issue.Key) {
		return nil
	}
	return nextChangeStartAt(issue)
}

func startRequest(s TaskScope, role claim.Role, worker claim.Token, task string, entry int64, marks startMarks) record.SuperviseRequest {
	issue := s.issue
	view := s.of(role)
	queuedPhase := s.workPhase()
	if s.join != "" {
		queuedPhase = s.join
	}
	return record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: worker, Task: task, PlanTask: s.pullRequestTask(),
		Generation: issue.GenerationOf("start", role), Phase: queuedPhase, Entry: entry, ResendEntry: marks.resend,
		ResumeTask: marks.resumeTask, RoundNamed: marks.roundNamed && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, AfterSignOff: marks.afterSignOff && role == claim.RoleMerger, Agent: stepAgent(view),
		Readmission: marks.readmission, OwedEffect: marks.owedEffect, Obligation: marks.obligation, ObligationGeneration: marks.obligationGeneration}
}

type movement bool

const (
	newsOfTheIssue movement = true
	reassertion    movement = false
)

// StartOrOwe writes the start of a phase worker as one outbox row in the caller's own
// transaction: the caller's own request, the task on it. The outbox's start case does the whole
// start on that row — it stops the role elsewhere, re-points a carried claim at this tree,
// provisions the workspace and creates the claim when there is none, records the start against
// the claim, spawns, resumes or retries it by state, and delivers the task — so a worker that
// comes back comes back with its work, rather than spending a turn asking what it is for.
//
// It is exported for the tests of other packages that queue a start the way the engine does
// (internal/admit's slot cases, internal/daemon's outbox cases), so that what those cases write
// is the row production writes. The one production caller is Engine.started, which is where the
// entry a start hands and each of its marks are set, so production code adds no caller here: a
// request composed at this call would carry no entry and no mark. Admission's start of a
// mid-phase worker goes through started too, by way of Engine.StartPromotedWorker (admit's
// startMidPhaseMembers).
//
// A start whose issue keeps one of the cap's slots in the phase it starts is marked for it,
// and the outbox holds such a row unclaimable while the issue holds no slot (store.go's
// outboxInOrder). A start in accepting, retro or merging requires a live binding for that mark.
// The cap counts the issues the daemon has started that keep a slot, each holding its row from
// its start while it stands where the rule keeps one, except while it waits on another issue
// (record.KeepsSlot, blockers.waitsOf), so a start claimable at once
// would put a worker to work on an issue holding no slot — where the cap is full that is what
// it would do — and a worker put to work on an issue the cap has not admitted is what a start
// of a phase worker may never be. A transition's start, admission's start of a mid-phase member,
// the boot's resume by rule, the silence repair and the cutover's one-time start of a merger the
// `awaiting_merge` cutover left released (cutoverMergerRepair) all come through here, and all five
// come through Engine.started, so each of them waits where the issue keeps a slot at the phase
// it starts. The mark is this function's and not the caller's: it is the slot rule's reading
// of the issue's record and the phase the start carries (record.SlotRule.KeepsSlotAt) — the
// daemon's own here, and the engine's own for every start Engine.started writes (Config.SlotRule)
// — never a decision of one request. StartOrOwe reads the issue in the caller's transaction;
// Engine.started already has the record, including any binding the transition just wrote.
// Every caller writes the phase on the record before it calls, so the payload's phase is the
// phase the issue stands in. The row carries its task while it waits, so the delivery is made as
// soon as the slot comes and the worker is up.
//
// A start the rule leaves unmarked stands in no waiting line — Store.OwedStarts lists a marked
// row alone, since that line is about slot-waiting — and it is coalesced like every other start
// of a phase worker. Store.EnqueueStart takes out the issue's pending start that names a phase,
// carries that phase's task and waits for what this start waits for, so a retro's or a merger's
// start is written in place of the start the issue already holds rather than beside it: two
// rows serving the phase the issue stands in, at its own generation and at one entry, would
// start its worker twice for one piece of work, and no fence of the outbox's ends the second.
// That pair is what the held phase's retry writes (restart, which sends the entry its row
// already names), while the first start is still queued. The one row is claimable the moment it
// commits, since no slot holds it back, and the outbox's own phase, generation and entry fences
// still end a stale one.
//
// A start that waits for a slot and one that waits for none take each other out nowhere, and
// need not: the phase, generation and entry fences end a stale row. If a binding ends without a
// phase change, ClearSlotBinding removes the mark from every queued start of the issue in
// accepting, retro and merging.
// What keeping the two waits apart keeps is the waiting line, whose place belongs to the row
// that waits and is not an unmarked row's to hand over, and the lane's own order behind a row
// that waits, a close's suspend among it (admit's promotion of a re-admitted tree queues its start
// behind that suspend, so the
// worker comes back after the stop rather than before it).
//
// A start with no task or no phase is refused here, before the mark. The two guards that would
// otherwise catch it both read the mark or the phase: record.validateOutboxPayload asks a task
// and a phase of a marked row alone, and the outbox's phase fence holds a row that names a phase
// alone (daemon's outbox, "serves a phase the issue has left"). While every start was marked,
// validation refused such a row; an unmarked one would now reach a worker with no work and no
// phase to fence it on. Every start the daemon writes here is built by Engine.started, which
// writes the phase the issue stands in and a task its caller composed, so the refusal rejects no
// start the daemon writes today. The task and the phase are also what tells a phase worker's
// start from the issue's other supervise starts, which is how Store.EnqueueStart finds the one
// row an issue holds for a wait (record's pendingPhaseStart), so a start written without them
// would stand beside that row rather than in its place.
//
// The row is written through Store.EnqueueStart, the one statement that takes out the start the
// issue already owes the same task and writes this one in its place: a start of a run with plan
// rows names the plan task whose step it starts (startRequest), and one of a run with none names
// none, so the row is matched by its plan task and not by its claim, and by its role only at a
// join. The starts of two tasks' steps stand side by side, whatever agents work them, and so do a
// tester's and a reviewer's start of one plan task at one phase, the starts of tester+reviewer,
// the one join this release runs: Store.EnqueueStart leaves a pending start of the same plan task
// and the same phase alone only where the two starts' roles differ and both are roles that run
// together (plan.RolesThatRunTogether). Every other start of a task's later step takes the place
// of its earlier step's, of another role and agent as well. The row's creation time is the issue's
// place in the waiting line: an issue that already owes a start of that task and has not had its
// slot keeps that place — what is written is a row of its own carrying that creation time — and
// carries the later transition's task instead, so two transitions of one task before the slot
// start its worker once. The superseded step is given no work, which is right — the task has
// left it, so its role never had work to do, while the role the later transition names has it.
// The claim of a superseded step that the project release stopped is still started, with no task,
// by a row the same statement writes in its place (record.ReleaseStoppedStart). A row that names
// no plan task, of a run with no plan rows or one the release before wrote, is taken out by any
// start. Where there is no row to take out — the first start, or one the lane has already leased
// because the slot came — the same statement writes the caller's own row, which is what the
// daemon has always done for back-to-back transitions.
//
// No other start of the daemon's comes through here, and none may: the tree architect's start
// (admit's promotion, awaiting_reconcile.go), which waits for no slot of its own, since the row
// the cap counts is its root's, the production check's look (check.go), the pod wake (wake.go),
// the resume of a cancelled idle release (the daemon's outbox), the roles admission brings back
// beside a member's phase worker (admit's startMidPhaseMembers), the boot's start of a claim the
// project release stopped that is not behind its entry, with no task or a phase owner's resume
// task (resume_release.go's startStoppedClaim), the start with no task that admission's repair writes for
// a claim the project release stopped, in place of a held start whose task/run fence alone, or
// whose generation, the issue has left (admit's finishFencedStarts, record.ReleaseStoppedStart),
// and the phase's resume task a ready worker level with the entry its run names is given
// (catch_up.go's readyWorkerTask) are enqueued directly and stay claimable at once. None of the
// first seven puts a worker to work on a phase it was not already at, so none of them is the cap's
// to hold, and a slot they waited for might never be offered. The last is sent to a worker already
// at work on the phase it is in — its agent has just reported ready — so in a phase that keeps a
// slot the issue holds the row the cap counts already or gave it back to wait on another issue, a
// wait that stops none of its work, and where the rule keeps no slot the issue needs none
// (record.KeepsSlot), so this one has nothing to wait for in any case. The work of an entry that
// same ready worker stands below, or a claim the project release stopped stands below, is sent
// through SendOwedEntry, and that start comes through here with the rest.
func StartOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, issue string, payload record.SuperviseRequest, at time.Time) error {
	recorded, err := store.Issue(ctx, tx, issue)
	if err != nil {
		return err
	}
	if recorded == nil {
		return fmt.Errorf("start a phase worker on %s: issue is not recorded", issue)
	}
	return startOrOwe(ctx, tx, store, record.MainRule, *recorded, payload, at, newsOfTheIssue, nil)
}

func startOrOwe(ctx context.Context, tx pgx.Tx, store record.Store, rule record.SlotRule, issue record.Issue, payload record.SuperviseRequest,
	at time.Time, move movement, stored *record.StoredPlan,
) error {
	if payload.Task == "" || payload.Phase == "" {
		return fmt.Errorf("the start of a phase worker on %s requires a task and a phase", issue.Key)
	}
	payload.NeedsSlot = rule.KeepsSlotAt(issue, payload.Phase)
	row, err := startRowOnPlan(ctx, tx, store, issue.Key, payload, at, stored)
	if err != nil {
		return err
	}
	if move == newsOfTheIssue {
		if err := store.MarkIssueMoved(ctx, tx, issue.Key, at); err != nil {
			return err
		}
	}
	if err := endWaitForStart(ctx, tx, store, issue, payload, at); err != nil {
		return err
	}
	if err := store.EnqueueStart(ctx, tx, row); err != nil {
		return err
	}
	if payload.NeedsSlot {
		noteSlotStart(ctx, issue.Key)
	}
	return nil
}
