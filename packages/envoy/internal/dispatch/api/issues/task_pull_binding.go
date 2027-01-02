package issues

import (
	"context"
	"errors"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskPullReads struct {
	observed      map[report.ResultPullRequest]*delivery.PullRequestHead
	removed       map[taskArchivePull]bool
	bound         map[report.ResultPullRequest]bool
	inherited     string
	callerProject core.ProjectTie
	locked        []string
}

func normalizeTaskPullRequests(ctx context.Context, q store.Queryer, issue string, tasks []workflowstore.PlanTask) (inherited string, until int, err error) {
	for i := range tasks {
		task := &tasks[i]
		if task.PullRequest == 0 {
			continue
		}
		if task.Repository == "" {
			if inherited == "" {
				effective, err := refs.IssueRepository(ctx, q, issue)
				if err != nil {
					return inherited, i, err
				}
				if effective != nil {
					inherited = refs.RepoKey(*effective)
				}
			}
			task.Repository = inherited
		}
		owner, repo, err := refs.ParseGitHubRepo(task.Repository)
		if err != nil || task.PullRequest < 1 || task.PullRequest > math.MaxInt32 {
			return inherited, i, core.Errorf(apicode.PlanInput, "task %s needs a positive pull request number and its source repository", task.ID)
		}
		task.Repository = refs.ExternalRepo(owner, repo)
	}
	return inherited, len(tasks), nil
}

type originalTaskPulls map[report.ResultPullRequest]originalTaskPull

type originalTaskPull struct {
	head delivery.PullRequestHead
	err  error
}

func (pulls originalTaskPulls) read(ctx context.Context, s *core.Server, ref report.ResultPullRequest) (delivery.PullRequestHead, error) {
	pull, held := pulls[ref]
	if !held {
		pull.head, pull.err = s.Deps.Attributor.ReadOriginalTaskPull(ctx, s.Deps.Store.Pool, s.Deps.GitHub, ref.Repository, ref.Number, s.Clock().Now())
		pulls[ref] = pull
	}
	return pull.head, pull.err
}

func (s *Server) prepareTaskPullRequests(ctx context.Context, issue string, callerProject core.ProjectTie, previous *workflowstore.Plan, tasks []workflowstore.PlanTask,
	pulls originalTaskPulls, prepareSlots func([]workflowstore.PlanTask),
) (taskPullReads, error) {
	pool := s.Deps.Store.Pool
	inherited, until, normalizeErr := normalizeTaskPullRequests(ctx, pool, issue, tasks)
	reads := taskPullReads{inherited: inherited, callerProject: callerProject}
	preview := slices.Clone(tasks)
	prepareSlots(preview)
	var err error
	reads.removed, err = readRemovedTaskPulls(ctx, pool, issue, previous, preview)
	if err != nil {
		return reads, err
	}
	for i, task := range preview[:until] {
		if task.PullRequest == 0 {
			continue
		}
		ref := report.ResultPullRequest{Repository: task.Repository, Number: task.PullRequest}
		if _, duplicate := reads.observed[ref]; duplicate {
			prior := slices.IndexFunc(preview[:i], func(other workflowstore.PlanTask) bool {
				return other.Repository == ref.Repository && other.PullRequest == ref.Number
			})
			return reads, core.Errorf(apicode.PlanInput, "%s",
				workflowstore.DuplicateTaskPullBindingReason(task.ID, preview[prior].ID, ref.Repository, ref.Number))
		}
		if reads.observed == nil {
			reads.observed = make(map[report.ResultPullRequest]*delivery.PullRequestHead)
		}
		reads.observed[ref] = nil
		boundIssue, boundTask, err := workflowstore.TaskPullBinding(ctx, pool, ref.Repository, ref.Number)
		if err == nil {
			if err := reads.checkTaskPullBinding(ctx, pool, issue, task, boundIssue, boundTask); err != nil {
				return reads, err
			}
			if reads.bound == nil {
				reads.bound = make(map[report.ResultPullRequest]bool)
			}
			reads.bound[ref] = true
			continue
		}
		if !errors.Is(err, pgx.ErrNoRows) {
			return reads, err
		}
		current, err := readOwnTaskPullHead(ctx, pool, issue, ref.Repository, ref.Number)
		if err != nil {
			return reads, err
		}
		headKnown := commitid.Valid(current.Head) && current.Branch != "" && current.InRepository != nil
		if headKnown && current.Identified() {
			continue
		}
		pull, err := pulls.read(ctx, s.Server, ref)
		if err != nil || pull.VerifiedHeadRepository == "" {
			if headKnown {
				return reads, unidentifiedTaskPull(task, ref.Repository)
			}
			return reads, unknownTaskPull(task, ref.Repository)
		}
		if pull.PullRepositoryID <= 0 || pull.PullRequestID <= 0 {
			return reads, unidentifiedTaskPull(task, ref.Repository)
		}
		if !strings.EqualFold(ref.Repository, pull.VerifiedHeadRepository) {
			return reads, outsideTaskPull(task, ref.Repository)
		}
		if pull.IssueKey != nil && *pull.IssueKey != issue {
			return reads, anotherIssuesTaskPull(ref.Repository, ref.Number)
		}
		reads.observed[ref] = &pull
	}
	return reads, normalizeErr
}

func (reads taskPullReads) lock(ctx context.Context, tx pgx.Tx) error {
	pulls := make([]report.ResultPullRequest, 0, len(reads.removed)+len(reads.observed))
	for pull := range reads.removed {
		pulls = append(pulls, report.ResultPullRequest{
			Repository: pull.repository, Number: pull.number, RepositoryID: pull.repositoryID, PullID: pull.id,
		})
	}
	for ref, observed := range reads.observed {
		if observed != nil {
			ref.RepositoryID, ref.PullID = observed.PullRepositoryID, observed.PullRequestID
		}
		pulls = append(pulls, ref)
	}
	return delivery.LockPullRequestHeadWrites(ctx, tx, pulls)
}

func (reads taskPullReads) issuesToTell(ctx context.Context, tx pgx.Tx, key string) ([]string, error) {
	if len(reads.observed) == 0 {
		return issuekit.IssuesWaitingOn(ctx, tx, []string{key})
	}
	pulls := make([]delivery.PullRequestHead, 0, len(reads.observed))
	for ref, observed := range reads.observed {
		if observed == nil {
			observed = &delivery.PullRequestHead{Repo: ref.Repository, Number: ref.Number}
		}
		pulls = append(pulls, *observed)
	}
	var waiting []string
	err := store.AsOwnerIn(ctx, tx, store.OwnerAttributesPullRequests, func(q store.Queryer) error {
		merged, err := delivery.IssuesMergedThrough(ctx, q, pulls)
		if err != nil {
			return err
		}
		waiting, err = issuekit.IssuesWaitingOn(ctx, q, append([]string{key}, merged...))
		return err
	})
	return waiting, err
}

func bindTaskPullRequests(ctx context.Context, tx pgx.Tx, broker *events.Broker, plan *workflowstore.Plan, reads taskPullReads) ([]model.Event, error) {
	if reads.inherited != "" {
		repository, err := refs.IssueRepository(ctx, tx, plan.Issue)
		if err != nil {
			return nil, err
		}
		if repository == nil || refs.RepoKey(*repository) != reads.inherited {
			return nil, core.ErrReportStale
		}
	}
	if err := reads.lockItemSources(ctx, tx); err != nil {
		return nil, err
	}
	var appended []model.Event
	for _, task := range plan.Tasks {
		if task.PullRequest == 0 {
			continue
		}
		ref := report.ResultPullRequest{Repository: task.Repository, Number: task.PullRequest}
		observed, prepared := reads.observed[ref]
		if !prepared {
			return nil, core.ErrReportStale
		}
		bound, err := reads.bindTaskPull(ctx, tx, broker, plan.Issue, task, observed)
		if err != nil {
			return nil, err
		}
		appended = append(appended, bound...)
	}
	return appended, nil
}

func (reads taskPullReads) lockItemSources(ctx context.Context, tx pgx.Tx) error {
	var storing []delivery.PullRequestHead
	for _, head := range reads.observed {
		if head != nil {
			storing = append(storing, *head)
		}
	}
	if len(storing) == 0 {
		return nil
	}
	return delivery.LockTaskPullItemSources(ctx, tx, storing)
}

func (reads taskPullReads) bindTaskPull(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, task workflowstore.PlanTask, observed *delivery.PullRequestHead) ([]model.Event, error) {
	repository := task.Repository
	boundIssue, boundTask, err := workflowstore.TaskPullBinding(ctx, tx, repository, task.PullRequest)
	if err == nil {
		return nil, reads.checkTaskPullBinding(ctx, tx, issue, task, boundIssue, boundTask)
	}
	if !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	if reads.bound[report.ResultPullRequest{Repository: repository, Number: task.PullRequest}] {
		return nil, core.ErrReportStale
	}
	current, err := readOwnTaskPullHead(ctx, tx, issue, repository, task.PullRequest)
	if err != nil {
		return nil, err
	}
	var appended []model.Event
	if observed != nil {
		if appended, err = delivery.RecordObservedTaskPullHead(ctx, tx, broker, *observed); err != nil {
			return nil, err
		}
		if current, err = readOwnTaskPullHead(ctx, tx, issue, repository, task.PullRequest); err != nil {
			return nil, err
		}
	}
	if !commitid.Valid(current.Head) || current.Branch == "" || current.InRepository == nil {
		return nil, unknownTaskPull(task, repository)
	}
	if !*current.InRepository {
		return nil, outsideTaskPull(task, repository)
	}
	if !current.Identified() {
		return nil, unidentifiedTaskPull(task, repository)
	}
	// GitHub's ids name the pull request, and its repository's id must be the one the issue's
	// project recorded from a GitHub answer naming the repository (ruling (a)): another id binds nothing.
	if held, reason, err := delivery.RepositoryIDHeld(ctx, tx, issue, current.RepositoryID); err != nil {
		return nil, err
	} else if !held {
		return nil, unverifiedTaskPull(task, repository, reason)
	}
	if observed != nil {
		// PostgreSQL stores EventAt with microsecond precision.
		if current.Head != observed.HeadSHA || current.Branch != observed.HeadRef ||
			current.EventAt == nil || observed.EventAt == nil || !current.EventAt.Equal(observed.EventAt.Truncate(time.Microsecond)) {
			return nil, core.ErrReportStale
		}
	}
	if _, err := tx.Exec(ctx, `
		insert into workflow_task_pull_requests
			(repo, number, issue_key, task_key, original_author, original_branch, original_repository_id, original_pull_request_id)
		values ($1, $2, $3, $4, nullif($5::text, ''), $6, $7, $8) on conflict (repo, number) do nothing`,
		repository, task.PullRequest, issue, task.TaskKey(), current.Author, current.Branch, current.RepositoryID, current.PullRequestID); err != nil {
		return nil, err
	}
	if boundIssue, boundTask, err = workflowstore.TaskPullBinding(ctx, tx, repository, task.PullRequest); err != nil {
		return nil, err
	}
	if err := reads.checkTaskPullBinding(ctx, tx, issue, task, boundIssue, boundTask); err != nil {
		return nil, err
	}
	attributed, err := delivery.RecordTaskPullAttribution(ctx, tx, broker, current.Repository, task.PullRequest, issue, reads.locked)
	if errors.Is(err, delivery.ErrIssueNotLocked) {
		return nil, core.ErrReportStale
	}
	return append(appended, attributed...), err
}

func unknownTaskPull(task workflowstore.PlanTask, repository string) error {
	return core.Errorf(apicode.PlanInput, "task %s needs the head repository of pull request %s#%d to be read before binding", task.ID, repository, task.PullRequest)
}

func unidentifiedTaskPull(task workflowstore.PlanTask, repository string) error {
	return core.Errorf(apicode.PlanInput, "task %s needs GitHub's ids of pull request %s#%d to be read before binding", task.ID, repository, task.PullRequest)
}

func unverifiedTaskPull(task workflowstore.PlanTask, repository, reason string) error {
	return core.Errorf(apicode.PlanInput, "task %s cannot bind pull request %s#%d: %s", task.ID, repository, task.PullRequest, reason)
}

func outsideTaskPull(task workflowstore.PlanTask, repository string) error {
	return core.Errorf(apicode.PlanInput, "task %s cannot bind pull request %s#%d because its head branch is outside the source repository", task.ID, repository, task.PullRequest)
}

func readOwnTaskPullHead(ctx context.Context, q store.Queryer, issue, repository string, number int) (workflowstore.TaskPullHead, error) {
	current, err := workflowstore.ReadTaskPullHead(ctx, q, repository, number)
	if err == nil && current.Issue != "" && current.Issue != issue {
		err = anotherIssuesTaskPull(repository, number)
	}
	return current, err
}

func anotherIssuesTaskPull(repository string, number int) error {
	return core.Errorf(apicode.PlanInput, "pull request %s#%d already belongs to other work", repository, number)
}

func (reads taskPullReads) checkTaskPullBinding(ctx context.Context, q store.Queryer, issue string, task workflowstore.PlanTask, boundIssue, boundTask string) error {
	if boundIssue == issue && boundTask == task.TaskKey() {
		return nil
	}
	var project, taskID string
	var private bool
	err := q.QueryRow(ctx, `
		select i.project_key, p.visibility = 'private', coalesce(slot.task_id, $2)
		from issues i join projects p on p.key = i.project_key
		left join workflow_task_slots slot on slot.issue_key = i.key and slot.task_key = $2
		where i.key = $1`, boundIssue, boundTask).Scan(&project, &private, &taskID)
	if err == nil && core.ReferenceSeen(ctx)(project) && (!private || reads.callerProject.Allows(project)) {
		return core.Errorf(apicode.PlanInput, "pull request %s#%d is already bound to task %s in %s", task.Repository, task.PullRequest, taskID, boundIssue)
	}
	return core.Errorf(apicode.PlanInput, "pull request %s#%d is already bound to another task", task.Repository, task.PullRequest)
}
