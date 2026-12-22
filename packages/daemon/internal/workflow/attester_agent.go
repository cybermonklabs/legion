package workflow

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// PrepareIndependentAttester applies a replacement only for a step the core is about to start.
// A proposed start may belong to the architect, but its place identifies the work role.
func (e *Engine) PrepareIndependentAttester(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace, completing record.OwnerImplementationReport) (record.PlanStep, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return record.PlanStep{}, err
	}
	step, ok := s.walk.stepAt(place)
	if !ok || !record.MayReplaceAttester(step) {
		return record.PlanStep{}, nil
	}
	pull := taskPull{}
	if s.run != (record.StepRef{}) {
		pr, err := e.scopePullRequestRow(ctx, tx, s)
		if err != nil {
			return record.PlanStep{}, err
		}
		pull = decidedPull(pr)
	}
	pull, err = e.startPull(ctx, tx, s, pull)
	if err != nil {
		return record.PlanStep{}, err
	}
	s.walk.Place = place
	if err := e.assignIndependentAttester(ctx, tx, &s, pull, completing); err != nil {
		return record.PlanStep{}, err
	}
	selected, _ := s.walk.stepAt(place)
	return selected, nil
}

func (e *Engine) assignIndependentAttester(ctx context.Context, tx pgx.Tx, s *TaskScope, pull taskPull, completing record.OwnerImplementationReport) error {
	if s.plan == nil || !s.plan.TaskAttestations || s.walk.Place.Kind != record.PlaceStep {
		return nil
	}
	step, ok := s.walk.stepAt(s.walk.Place)
	if !ok || !record.MayReplaceAttester(step) {
		return nil
	}
	issue := s.issue
	claimed, err := record.StepRunClaim(issue.Project, issue.Key, claim.Role(step.Role), step, true)
	if err != nil {
		return err
	}
	roles, err := e.store.ImplementationRolesOf(ctx, tx, issue.Key, claimed)
	if err != nil || len(roles) == 0 && !step.PlanAgent().Owner() {
		return err
	}
	session, held, err := e.store.ClaimSession(ctx, tx, claimed)
	if err != nil || session == "" || (!step.PlanAgent().Owner() && held != "" && held != step.PlanAgent().ID()) {
		return err
	}
	var ownerRuns []record.OwnerImplementationRange
	if step.PlanAgent().Owner() {
		roles = slices.DeleteFunc(roles, func(role string) bool { return role == string(claim.RoleArchitect) })
		ownerRuns, err = e.store.OwnerImplementationRanges(ctx, tx, issue.Key, claimed, session, completing)
		if err != nil || len(ownerRuns) == 0 && len(roles) == 0 {
			return err
		}
	}
	head := headOf(pull.row)
	if head == "" && pull.legacy {
		head, err = e.taskHead(ctx, tx, s.taskID)
		if err != nil {
			return err
		}
	}
	if head == "" {
		task, _ := s.plan.TaskOf(s.walk.Task)
		head = task.JoinedHead
	}
	var heads []string
	if head != "" {
		heads = []string{head}
	} else {
		// An integration step may start before its agent joins the branches.
		// Its brief pins these inputs, not a daemon-created merge commit.
		inputs, ready := s.plan.JoinInputs(step.Task)
		if !ready || pull.row != nil {
			return fmt.Errorf("read authors of %s task %s step %d: no recorded implementation head", issue.Key, step.Task, step.Position)
		}
		heads = slices.Compact(slices.Sorted(maps.Values(inputs)))
		if len(heads) == 0 {
			return nil
		}
	}
	repo, err := issue.Repository()
	if err != nil {
		return err
	}
	if e.cfg.CompareAttesterHistory == nil {
		return fmt.Errorf("read authors of %s task %s: GitHub comparison is unavailable", issue.Key, step.Task)
	}
	base := issue.DefaultBranch
	if pull.row != nil && pull.row.Repo != "" && !strings.EqualFold(repo.String(), pull.row.Repo) {
		repo, err = ghrepo.Parse("the pull request the attester reads", pull.row.Repo)
		if err != nil {
			return err
		}
		if pull.row.Base != "" {
			base = pull.row.Base
		}
	}
	var proof strings.Builder
	for _, role := range roles {
		proof.WriteString(role)
		proof.WriteByte(0)
	}
	for _, run := range ownerRuns {
		proof.WriteString(run.Head)
		for _, base := range run.Bases {
			proof.WriteByte(':')
			proof.WriteString(base)
		}
		proof.WriteByte(0)
	}
	proofKey := proof.String()
	for _, head := range heads {
		matches, err := intake.CompareBeforeFact(ctx, repo.String(), base, head, session, proofKey, func(ctx context.Context) (bool, error) {
			return e.cfg.CompareAttesterHistory(ctx, repo, base, head, session, roles, ownerRuns)
		})
		if err != nil {
			return err
		}
		if matches {
			name, err := e.store.ReserveIndependentAttester(ctx, tx, step)
			if err != nil {
				return err
			}
			s.walk.Steps = slices.Clone(s.walk.Steps)
			s.walk.Steps[step.Position-1].IndependentAgent = name
			return nil
		}
	}
	return nil
}

func (e *Engine) ownerImplementationBases(ctx context.Context, s TaskScope, head string) ([]string, error) {
	task, ok := s.plan.TaskOf(s.walk.Task)
	if !ok {
		return nil, nil
	}
	if head != "" {
		return []string{head}, nil
	}
	if task.JoinedHead != "" {
		return []string{task.JoinedHead}, nil
	}
	if e.cfg.ReadOwnerImplementationBase == nil {
		return nil, nil
	}
	repo, err := s.issue.Repository()
	if err != nil {
		return nil, err
	}
	branch, fallback := task.BranchOf(s.issue.Key), s.issue.DefaultBranch
	base, err := intake.OwnerBaseBeforeFact(ctx, repo.String(), branch, fallback, func(ctx context.Context) (string, error) {
		return e.cfg.ReadOwnerImplementationBase(ctx, repo, branch, fallback)
	})
	if err != nil {
		return nil, err
	}
	bases := []string{base}
	if inputs, ready := s.plan.JoinInputs(task.Task); ready {
		for _, input := range slices.Compact(slices.Sorted(maps.Values(inputs))) {
			if input != base {
				bases = append(bases, input)
			}
		}
	}
	return bases, nil
}
