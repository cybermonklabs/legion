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
	row, err = reviewHistoryRow(ctx, tx, store, *standing, run.Ref.Task().String(), row, []record.Run{run})
	if err != nil {
		return "", err
	}
	row = reviewRunRow(row, run)
	other, err := otherReviewForRound(ctx, tx, store, *standing, at, stored, rows, row)
	if err != nil {
		return "", err
	}
	return namingReviewRun(start.Task, run.Role, at, stored, row, run, other), nil
}

func namingReviewRun(task string, role claim.Role, at phase.Phase, stored *record.StoredPlan, row record.PhaseRow, run record.Run, other string) string {
	if claim.IsPlanRoleName(role) {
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
	worker               claim.Token
}

func (e *Engine) started(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, task string, entry int64, marks startMarks) error {
	move := newsOfTheIssue
	if marks.reasserts {
		move = reassertion
	}
	worker, err := e.startWorkerNamed(ctx, tx, s, role, marks.worker)
	if err != nil {
		return err
	}
	if marks.readmission == nil {
		marks.readmission = readmissionIn(ctx, s.issue.Key)
	}
	start := startRequest(s, role, worker, task, entry, marks, e.cfg.TaskPluginFloor)
	start.StartAt = retainedNextChangeStartAt(s, role)
	return startOrOwe(ctx, tx, e.store, e.cfg.SlotRule, s.issue, start, e.now(), move, s.plan)
}

func (e *Engine) startWorkerNamed(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, worker claim.Token) (claim.Token, error) {
	if worker == "" {
		return e.taskWorkerNamed(ctx, tx, s, role)
	}
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	return record.SuperviseClaimNamed(project, s.issue.Key, role, worker)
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

func retainedNextChangeStartAt(s TaskScope, role claim.Role) *record.StartAt {
	issue := s.issue
	if !record.OnNextChange(issue) || !issue.NextChangeStart.Merged() ||
		(s.walk.Branch != "" && s.walk.Branch != claim.IssueBranch(issue.Key)) {
		return nil
	}
	implementationRole := false
	if role != claim.RoleImplementer {
		step, ok := record.StepAt(s.walk.Steps, s.walk.Place)
		implementationRole = ok && step.Role == string(role) && step.Type == plan.TypeImplementation
		if !implementationRole {
			return nil
		}
	}
	base := issue.NextChangeStart.Base
	if base == "" {
		base = issue.DefaultBranch
	}
	if base == "" {
		return nil
	}
	return &record.StartAt{Bookmark: claim.IssueBranch(issue.Key), Base: base,
		MergedHead: issue.NextChangeStart.Head, ImplementationRole: implementationRole}
}

func (s TaskScope) startPhase() phase.Phase {
	if s.join != "" {
		return s.join
	}
	return s.workPhase()
}

func startRequest(s TaskScope, role claim.Role, worker claim.Token, task string, entry int64, marks startMarks, floor int) record.SuperviseRequest {
	issue := s.issue
	view := s.of(role)
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: worker, Task: task, PlanTask: s.pullRequestTask(),
		Generation: issue.GenerationOf("start", role), Phase: s.startPhase(), Entry: entry, ResendEntry: marks.resend,
		ResumeTask: marks.resumeTask, RoundNamed: marks.roundNamed && NamesTheRound(role), RuleResume: marks.ruleResume,
		FreshSession: marks.freshSession, AfterSignOff: marks.afterSignOff && role == claim.RoleMerger, Agent: stepAgent(view),
		Readmission: marks.readmission, OwedEffect: marks.owedEffect, Obligation: marks.obligation, ObligationGeneration: marks.obligationGeneration}
	if task != "" {
		start.MinPluginContract = floor
	}
	return start
}

type movement bool

const (
	newsOfTheIssue movement = true
	reassertion    movement = false
)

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
