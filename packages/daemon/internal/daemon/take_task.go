package daemon

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"net/http"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghbranch"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (s *supervision) taskTaker(w *workflowRuntime) api.TaskTaker {
	queue := w.taskIssues
	if queue == nil {
		return nil
	}
	return func(ctx context.Context, architect supervise.Claim, issue, task string, current func() error) (api.TaskTakeResponse, error) {
		return s.takeOriginalTask(ctx, queue, architect, issue, task, current)
	}
}

func (s *supervision) takeOriginalTask(ctx context.Context, queue *taskIssueQueue, architect supervise.Claim, issue, task string, current func() error) (api.TaskTakeResponse, error) {
	w := queue.work
	if architect.Project != w.projectID || !claim.KeyOfProject(w.dispatchProject, architect.Issue) || issue == architect.Issue {
		return api.TaskTakeResponse{}, fmt.Errorf("%w: choose an original task on another issue for this team", api.ErrTaskTakeRefused)
	}
	allowed := func() error {
		ok, err := w.taskLaunchAllowed(ctx, architect.Issue)
		if err != nil {
			return err
		}
		if !ok {
			return fmt.Errorf("%w: the project holds launches", api.ErrTaskTakeRefused)
		}
		return current()
	}
	if err := allowed(); err != nil {
		return api.TaskTakeResponse{}, err
	}
	teamRun, err := w.bootStore.EnsureAdmittedTaskTeamRun(ctx, w.dispatchProject, architect.Issue)
	if err != nil {
		return api.TaskTakeResponse{}, err
	}
	if teamRun == "" {
		return api.TaskTakeResponse{}, fmt.Errorf("%w: %s has no active task team", api.ErrTaskTakeRefused, architect.Issue)
	}
	source, err := queue.client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return api.TaskTakeResponse{}, fmt.Errorf("read the source workflow of %s: %w", issue, err)
	}
	key := originalTaskKey(source, task)
	grant, err := queue.takeOutsideTask(ctx, architect.Issue, teamRun, architect.Session, source, key, s.proveOutsideTaskCapability(w), allowed)
	if err != nil {
		if errors.Is(err, store.ErrTaskCustodyChanged) {
			return api.TaskTakeResponse{}, fmt.Errorf("%w: %s task %q is not ready for this team", api.ErrTaskTakeRefused, issue, task)
		}
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && (refusal.Status == http.StatusConflict || refusal.Status == http.StatusForbidden) {
			return api.TaskTakeResponse{}, fmt.Errorf("%w: Dispatch refused the take of %s task %q", api.ErrTaskTakeRefused, issue, task)
		}
		return api.TaskTakeResponse{}, err
	}
	return api.TaskTakeResponse{Issue: source.Issue, Task: grant.Task, Attempt: grant.Attempt}, nil
}

// originalTaskKey gives the key of the slot the architect names by its key or by its task ID.
// Dispatch keeps one slot that is not cancelled for each task ID, because a new plan cancels the
// slots it replaces. Its key can be a block ID, default/<id> or a key carried from an earlier plan.
func originalTaskKey(source dispatch.WorkflowSnapshot, task string) string {
	if task == "@plan" {
		return task
	}
	for _, slot := range source.Tasks {
		if slot.Key == task {
			return task
		}
	}
	for _, slot := range source.Tasks {
		if slot.ID == task && !slot.Cancelled {
			return slot.Key
		}
	}
	return task
}

func (s *supervision) proveOutsideTaskCapability(w *workflowRuntime) outsideTaskCapabilityCheck {
	baseLaunch := launchSpecs(s.cfg, &s.plan, s.log, false, nil, nil, nil)
	return func(ctx context.Context, issue string, task dispatch.WorkflowTask, repo ghrepo.Repository) error {
		role := taskRuntimeRole(task.Role)
		if !claim.IsRole(role) || !s.cfg.Deployment().Lists(task.Model) {
			return fmt.Errorf("%w: the original task's role or model is unavailable", api.ErrTaskTakeRefused)
		}
		if s.cfg.Runtime.Name == "tmux" {
			for _, tool := range daemonTools {
				path := s.plan.tools[tool]
				if !filepath.IsAbs(path) || !isExecutable(path) {
					return fmt.Errorf("%w: %s is unavailable for the task's launch", api.ErrTaskTakeRefused, tool)
				}
			}
		}
		if pods, agent := outsideTaskPodSlot(s.runtime, role); pods != nil {
			_, lack, err := pods.TaskPodPlacement(ctx, issue, agent, role)
			if err != nil {
				return err
			}
			if lack.Any() {
				return fmt.Errorf("%w: the worker pod lacks %s", api.ErrTaskTakeRefused, lack.Names(agent, role))
			}
		}
		launch := taskLaunchSpec{Definition: task, Outside: true}
		if launch.usesRepositoryRole(role) {
			var err error
			launch.DefaultBranch, launch.RepositoryRole, err = w.readOutsideTaskRole(ctx, repo, 0, role)
			if err != nil {
				return err
			}
		} else if !claim.IsBuiltin(role) {
			read, err := w.defaultBranches.Fresh(ctx, repo)
			if err != nil {
				return takeRepositoryReadError(repo, err)
			}
			launch.DefaultBranch = read.DefaultBranch
		}
		worker := supervise.Claim{Issue: issue, Role: role}
		resolved, err := baseLaunch.resolveTaskRole(ctx, worker, launch, repo, launch.DefaultBranch)
		if err != nil {
			var undefinedRole undefinedTaskRoleError
			if errors.As(err, &undefinedRole) {
				return fmt.Errorf("%w: %s", api.ErrTaskTakeRefused, err)
			}
			return err
		}
		if _, err := runtime.LookupBackend(runtime.Backend(resolved.def.Backend)); err != nil {
			return fmt.Errorf("%w: %s", api.ErrTaskTakeRefused, err)
		}
		apps := appauth.RoleApps{Plan: func(context.Context, string, claim.Role) (appauth.Planned, error) {
			return appauth.Planned{Defines: resolved.source == stepplan.SourcePlan, Type: resolved.def.Type}, nil
		}}
		credential := appauth.GitHubCredential(w.apps, w.repositories.servesRepository, s.cfg.RepositoryRenames, s.plan.installed, s.plan.left, apps, s.log)
		scoped, err := baseLaunch.scopesTaskRepository(ctx, issue, repo)
		if err != nil {
			return err
		}
		if scoped {
			credential = func(ctx context.Context, issue string, role claim.Role, repo ghrepo.Repository) (ghconfig.Bundle, error) {
				who, err := apps.RepositoryRole(ctx, issue, role)
				if err != nil {
					return ghconfig.Bundle{}, err
				}
				return appauth.GitHubRepositoryCredential(w.apps, w.repositories.serving)(ctx, who, repo)
			}
		}
		bundle, err := credential(ctx, issue, role, repo)
		if err != nil {
			if errors.Is(err, appauth.ErrNotInstalled) || errors.Is(err, runtime.ErrNoGitHubOwner) || scoped && appauth.NarrowingRefused(err) {
				return fmt.Errorf("%w: no launch credential for %s", api.ErrTaskTakeRefused, repo)
			}
			return err
		}
		entry, ok := bundle.Dirs[bundle.Default]
		if !ok {
			return fmt.Errorf("the launch credential holds no token for %s", repo)
		}
		token, err := ghconfig.TokenFromHosts([]byte(entry.Hosts))
		if err != nil {
			return fmt.Errorf("read the launch credential for %s: %w", repo, err)
		}
		served := w.repositories.serving(repo)
		read, err := ghbranch.Read(ctx, githubrest.Client{Token: token, API: githubrest.RepositoryAPI(w.githubAPI, served)}, served)
		if err != nil {
			return takeRepositoryReadError(repo, err)
		}
		if !strings.EqualFold(read.Name.String(), served.String()) {
			return fmt.Errorf("the launch credential answered for %s instead of %s", read.Name, served)
		}
		_, err = baseLaunch.repositoryRole(ctx, worker, repo, read.DefaultBranch)
		return err
	}
}

func (w *workflowRuntime) readOutsideTaskRole(ctx context.Context, repo ghrepo.Repository, repositoryID int64, role claim.Role) (string, *stepplan.PlanRole, error) {
	read, err := w.defaultBranches.fetch(ctx, repo)
	if err != nil {
		return "", nil, takeRepositoryReadError(repo, err)
	}
	served := w.repositories.serving(repo)
	if !strings.EqualFold(read.Name.String(), served.String()) {
		return "", nil, fmt.Errorf("the repository role source answered for %s instead of %s", read.Name, served)
	}
	if repositoryID > 0 && read.ID != uint64(repositoryID) {
		return "", nil, fmt.Errorf("the repository role source answered for repository ID %d instead of %d", read.ID, repositoryID)
	}
	if w.roleFiles == nil {
		return "", nil, fmt.Errorf("read task role %q of %s: the daemon has no repository role reader", role, repo)
	}
	definitions, refused, err := w.roleFiles.readDefinitions(ctx, repo, read.DefaultBranch, []string{string(role)}, true)
	if err != nil {
		return "", nil, takeRoleReadError(repo, err)
	}
	if refusal, bad := refused[string(role)]; bad {
		return "", nil, fmt.Errorf("%w: %s", api.ErrTaskTakeRefused, refusal.Reason)
	}
	if len(definitions) == 0 {
		return read.DefaultBranch, nil, nil
	}
	return read.DefaultBranch, &definitions[0], nil
}

func takeRepositoryReadError(repo ghrepo.Repository, err error) error {
	if errors.Is(err, appauth.ErrNotInstalled) {
		return fmt.Errorf("%w: no GitHub App credential to read %s", api.ErrTaskTakeRefused, repo)
	}
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		_, limited := answerLimit(answer)
		if !limited && (answer.Status == http.StatusForbidden || answer.Status == http.StatusNotFound) {
			return fmt.Errorf("%w: the daemon's credential was denied access to %s", api.ErrTaskTakeRefused, repo)
		}
	}
	return err
}

// takeRoleReadError refuses the Take when GitHub denies a read of the role's files after the
// repository read passed. A 404 there stays retryable: the branch or the file can move between reads.
func takeRoleReadError(repo ghrepo.Repository, err error) error {
	var answer *githubrest.Answer
	if errors.As(err, &answer) {
		if _, limited := answerLimit(answer); !limited && answer.Status == http.StatusForbidden {
			return fmt.Errorf("%w: the daemon's credential was denied the role files of %s", api.ErrTaskTakeRefused, repo)
		}
	}
	return err
}
