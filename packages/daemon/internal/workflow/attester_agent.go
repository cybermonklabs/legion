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
func (e *Engine) PrepareIndependentAttester(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, place record.TaskPlace,
	fromWait, enters bool, completing record.OwnerImplementationReport,
) (record.PlanStep, error) {
	s, err := e.scopeOf(ctx, tx, issue, task)
	if err != nil {
		return record.PlanStep{}, err
	}
	step, ok := s.walk.stepAt(place)
	if !ok || !s.plan.MayReplaceAttester(step) {
		return record.PlanStep{}, nil
	}
	runs, err := factRunsOf(ctx)
	if err != nil {
		return record.PlanStep{}, err
	}
	pull, err := e.attesterStartPull(ctx, tx, s, fromWait, enters)
	if err != nil {
		return record.PlanStep{}, err
	}
	s.walk.Place = place
	if err := e.assignIndependentAttester(ctx, tx, &s, &pull, completing); err != nil {
		return record.PlanStep{}, err
	}
	if runs.attesterPulls == nil {
		runs.attesterPulls = make(map[attesterPullAt]taskPull)
	}
	runs.attesterPulls[attesterPullAt{s.taskID, place}] = pull
	selected, _ := s.walk.stepAt(place)
	return selected, nil
}

type attesterPullAt struct {
	task  record.TaskID
	place record.TaskPlace
}

// The carrier must use the same row and head that we checked. In particular,
// an agent wait keeps its selected pull request, not the new top-ranked row.
func (e *Engine) attesterStartPull(ctx context.Context, tx pgx.Tx, s TaskScope, fromWait, enters bool) (taskPull, error) {
	var pull taskPull
	var err error
	switch h, handed := ctx.Value(givenStartKey{}).(handOff); {
	case handed && h.issue == s.issue.Key && h.task == s.walk.Task:
		pull = h.pull
	case fromWait:
		task, _ := s.plan.TaskOf(s.walk.Task)
		pull, err = e.waitedPull(ctx, tx, s, task.WaitedStart)
	case enters && s.run != (record.StepRef{}):
		var pr *record.PullRequest
		pr, err = e.scopePullRequestRow(ctx, tx, s)
		pull = startPullFrom(s, pr)
	default:
		pull, err = e.startPull(ctx, tx, s, taskPull{})
	}
	if err != nil {
		return taskPull{}, err
	}
	return e.resolvedFirst(ctx, tx, s, pull)
}

func preparedAttesterPull(ctx context.Context, s TaskScope) (taskPull, bool) {
	runs, err := factRunsOf(ctx)
	if err != nil {
		return taskPull{}, false
	}
	pull, ok := runs.attesterPulls[attesterPullAt{s.taskID, s.walk.Place}]
	return pull, ok
}

func forgetAttesterPull(ctx context.Context, s TaskScope) {
	if runs, err := factRunsOf(ctx); err == nil {
		delete(runs.attesterPulls, attesterPullAt{s.taskID, s.walk.Place})
	}
}

func (e *Engine) assignIndependentAttester(ctx context.Context, tx pgx.Tx, s *TaskScope, pull *taskPull, completing record.OwnerImplementationReport) error {
	if s.walk.Place.Kind != record.PlaceStep {
		return nil
	}
	step, ok := s.walk.stepAt(s.walk.Place)
	if !ok || !s.plan.MayReplaceAttester(step) {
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
		s.plan.ExcludeCurrentOwnerInputs(ownerRuns)
	}
	head := headOf(pull.row)
	if head == "" && pull.legacy {
		head, err = e.taskHead(ctx, tx, s.taskID)
		if err != nil {
			return err
		}
	}
	if head == "" && pull.row == nil {
		task, _ := s.plan.TaskOf(s.walk.Task)
		if completing.Task == task.Task {
			head = completing.Head
		}
		if head == "" {
			head = task.PassedHead
		}
		if head == "" && !s.plan.Implements(task.Task) {
			head = task.JoinedHead
		}
	}
	pull.head, pull.pinned = head, true
	if slices.ContainsFunc(ownerRuns, func(run record.OwnerImplementationRange) bool { return run.Head == "" }) {
		// The stopped run belongs to this session, but its last commit is
		// unknown. A previously stored pull request head cannot clear it.
		return e.reserveAttester(ctx, tx, s, step)
	}
	history := record.AttesterHistory{DefaultBranch: issue.DefaultBranch, Session: session, Roles: roles, OwnerRuns: ownerRuns}
	inputs, ready := s.plan.KnownJoinInputs(step.Task)
	switch {
	case head != "":
		history.Heads = []string{head}
		history.Inputs = s.plan.CarriedInputHeads(step.Task, slices.Collect(maps.Values(inputs)))
		slices.Sort(history.Inputs)
		history.Inputs = slices.Compact(history.Inputs)
	case pull.row == nil && ready && !s.plan.Implements(step.Task):
		// The first integration step is told these inputs rather than a head
		// for a join that its agent has not made yet.
		history.Heads = slices.Compact(slices.Sorted(maps.Values(inputs)))
	}
	if len(history.Heads) == 0 {
		// This session did implementation work, but the start has no head
		// we can clear. A fresh agent can still take the step.
		return e.reserveAttester(ctx, tx, s, step)
	}
	repo, err := issue.Repository()
	if err != nil {
		return err
	}
	if e.cfg.CompareAttesterHistory == nil {
		return fmt.Errorf("read authors of %s task %s: GitHub comparison is unavailable", issue.Key, step.Task)
	}
	history.Base, err = s.plan.BaseOf(issue, step.Task)
	if err != nil {
		return err
	}
	if pull.row != nil && pull.row.Repo != "" && !strings.EqualFold(repo.String(), pull.row.Repo) {
		repo, err = ghrepo.Parse("the pull request the attester reads", pull.row.Repo)
		if err != nil {
			return err
		}
		history.DefaultBranch = ""
	}
	if pull.row != nil && pull.row.Base != "" {
		history.Base = pull.row.Base
	}
	var proof strings.Builder
	for _, word := range slices.Concat(history.Heads, history.Inputs, roles) {
		proof.WriteString(word)
		proof.WriteByte(0)
	}
	// Separate the lists: an input must not alias a head or a role.
	fmt.Fprintf(&proof, "%d:%d\x00%s\x00", len(history.Heads), len(history.Inputs), history.DefaultBranch)
	for _, run := range ownerRuns {
		proof.WriteString(run.Head)
		for _, base := range run.Bases {
			proof.WriteByte(':')
			proof.WriteString(base)
		}
		proof.WriteByte(0)
	}
	site := intake.AttesterReadSite{Issue: issue.Key, Generation: step.Generation, Task: step.Task, Place: step.Position}
	matches, err := intake.CompareBeforeFact(ctx, site, repo.String(), history.Base, history.Heads[0], session, proof.String(), func(ctx context.Context) (bool, error) {
		matches, err := e.cfg.CompareAttesterHistory(ctx, repo, history)
		if err == nil || ctx.Err() != nil {
			return matches, err
		}
		e.log.WarnContext(ctx, "workflow: commit authorship was unreadable; an independent agent will attest",
			"issue", issue.Key, "task", step.Task, "head", history.Heads[0], "error", err)
		return true, nil
	})
	if err != nil || !matches {
		return err
	}
	return e.reserveAttester(ctx, tx, s, step)
}

func (e *Engine) reserveAttester(ctx context.Context, tx pgx.Tx, s *TaskScope, step record.PlanStep) error {
	name, err := e.store.ReserveIndependentAttester(ctx, tx, step)
	if err != nil {
		return err
	}
	s.walk.Steps = slices.Clone(s.walk.Steps)
	s.walk.Steps[step.Position-1].IndependentAgent = name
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
		return nil, fmt.Errorf("read implementation base of %s task %s: repository reader is unavailable", s.issue.Key, task.Task)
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

// A stopped owner can push before the pull request webhook or before opening
// a pull request. Keep the branch head of that run before the next run adopts it.
func (e *Engine) ownerImplementationEnd(ctx context.Context, tx pgx.Tx, run record.Run, known string) (headAtEnd string, unknown bool, err error) {
	ref := run.Ref
	stored, err := e.store.Plan(ctx, tx, ref.Issue(), ref.Generation())
	if err != nil || stored == nil || !stored.TaskAttestations {
		return known, false, err
	}
	task, ok := stored.TaskOf(ref.Task().String())
	if !ok {
		return known, false, nil
	}
	issue, err := e.store.Issue(ctx, tx, ref.Issue())
	if err != nil || issue == nil {
		return known, false, err
	}
	if e.cfg.ReadOwnerImplementationBase == nil {
		return known, true, nil
	}
	repo, err := issue.Repository()
	if err != nil {
		return "", false, err
	}
	branch := task.BranchOf(issue.Key)
	head, err := intake.OwnerBaseBeforeFact(ctx, repo.String(), branch, "", func(ctx context.Context) (string, error) {
		head, err := e.cfg.ReadOwnerImplementationBase(ctx, repo, branch, "")
		if err != nil && ctx.Err() != nil {
			return "", err
		}
		if err != nil {
			e.log.WarnContext(ctx, "workflow: could not refresh the branch head of a stopped owner implementation",
				"issue", issue.Key, "task", task.Task, "branch", branch, "error", err)
		}
		return head, nil
	})
	if head == "" {
		return known, true, err
	}
	return head, false, err
}
