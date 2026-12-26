package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

type taskLaunchSpecKey struct{}

type taskLaunchSpec struct {
	Task              string
	Definition        dispatch.WorkflowTask
	Placement         report.Placement
	Snapshot          dispatch.WorkflowSnapshot
	Outside           bool
	WorkerIssue       string
	PodUID            string
	PreparePod        func(context.Context, runtime.Locator, string) error
	DefaultBranch     string
	CheckoutRequestID string
}

func taskRuntimeRole(name string) claim.Role {
	if name == "joiner" {
		return claim.RoleImplementer
	}
	return claim.Role(name)
}

func outsideTaskPodSlot(rt runtime.Runtime, role claim.Role, workspace *string) (runtime.TaskPodPlacement, claim.Agent) {
	if workspace != nil && *workspace == string(runtime.PlacePod) {
		return nil, ""
	}
	placement, _ := rt.(runtime.TaskPodPlacement)
	return placement, claim.Agent(role)
}

func withTaskLaunch(ctx context.Context, launch taskLaunchSpec) context.Context {
	return context.WithValue(ctx, taskLaunchSpecKey{}, launch)
}

func taskLaunchFrom(ctx context.Context) (taskLaunchSpec, bool) {
	task, ok := ctx.Value(taskLaunchSpecKey{}).(taskLaunchSpec)
	return task, ok
}

func (s specs) checkTaskWorkspace(task, workspace string) error {
	if s.runtimeName == "tmux" && workspace == string(runtime.PlacePod) {
		return fmt.Errorf("task %s asks for a pod of its own, and this deployment runs no pods", task)
	}
	return nil
}

// taskPlace reads the place from the launch binding rather than the plan, so every launch of an
// attempt starts where its first launch did. The branch of a task's own copy fixes its path, which
// is the path a role's own copy of that branch takes. It is named for the binding's place key,
// which is of one placement alone, so two teams that take one task id from two issues work in two
// copies on two branches.
func taskPlace(p report.Placement, task, issue string) (runtime.Place, error) {
	switch kind := runtime.PlaceKind(p.Workspace); kind {
	case runtime.PlaceIssue:
		return runtime.Place{Kind: kind}, nil
	case runtime.PlaceWorktree, runtime.PlacePod:
		return runtime.Place{Kind: kind, Task: task, Branch: claim.TaskBranch(issue, placeSlug(p.PlaceKey, issue)), At: p.Revision}, nil
	}
	return runtime.Place{}, fmt.Errorf("the launch binding of task %s names the place %q, which is none of issue, worktree or pod", task, p.Workspace)
}

// placeSlug keeps the branch of a place key that is already a task branch of the issue, which is
// what the import of a legacy run binds its launches to, so such a run goes on in the copy that
// holds its work rather than in a new copy at the commit it started from.
func placeSlug(placeKey, issue string) string {
	if key, part, ok := claim.BranchTask(placeKey); ok && part != "" && key == issue {
		return part
	}
	return stepplan.PlaceSlug(placeKey)
}

func (w *workflowRuntime) readActiveTaskPlacements(ctx context.Context, issue string) (sandbox.ActiveTaskPlacements, error) {
	client, ok := w.dispatch.(dispatch.TaskPlanClient)
	if !ok {
		return sandbox.ActiveTaskPlacements{}, fmt.Errorf("cannot read the active workflow of %s: no Dispatch snapshot reader", issue)
	}
	snapshot, err := client.WorkflowSnapshot(ctx, issue)
	if err != nil {
		return sandbox.ActiveTaskPlacements{}, fmt.Errorf("read the active workflow of %s: %w", issue, err)
	}
	if snapshot.Issue != issue || snapshot.Project != w.dispatchProject {
		return sandbox.ActiveTaskPlacements{}, fmt.Errorf("received workflow %s from project %s for %s", snapshot.Issue, snapshot.Project, issue)
	}
	if snapshot.Plan == nil {
		return sandbox.ActiveTaskPlacements{Mode: sandbox.TaskPlacementsLegacy}, nil
	}
	result := sandbox.ActiveTaskPlacements{Mode: sandbox.TaskPlacementsNative}
	if !snapshot.Open || len(snapshot.Attempts) == 0 || len(snapshot.Tasks) == 0 {
		return result, nil
	}
	team, err := w.bootStore.TaskTeamRun(ctx, issue)
	if err != nil {
		return sandbox.ActiveTaskPlacements{}, fmt.Errorf("read the current task custody of %s: %w", issue, err)
	}
	if team == "" {
		return result, nil
	}
	held := make(map[string]*dispatch.WorkflowAttempt, len(snapshot.Tasks))
	for i := range snapshot.Attempts {
		a := &snapshot.Attempts[i]
		if a.Current && a.Report == nil && a.TeamRun == team && a.TeamProject == snapshot.Project &&
			(a.TeamIssue == "" || a.TeamIssue == issue) && len(a.Launches) != 0 {
			held[a.ID] = a
		}
	}
	for _, slot := range snapshot.Tasks {
		attempt := held[slot.Attempt]
		if slot.Cancelled || slot.ClosedAt != nil || slot.TeamRun != team || attempt == nil ||
			attempt.TaskKey != slot.Key || attempt.Task != slot.ID {
			continue
		}
		p := attempt.Launches[len(attempt.Launches)-1].Placement
		if p == nil {
			continue
		}
		if p.Revision != "" && !commitid.Valid(p.Revision) {
			return sandbox.ActiveTaskPlacements{}, fmt.Errorf("the active launch of %s task %s has an invalid revision %q", issue, slot.Key, p.Revision)
		}
		place, err := taskPlace(*p, slot.Key, issue)
		if err != nil {
			return sandbox.ActiveTaskPlacements{}, err
		}
		if place.Kind == runtime.PlaceIssue {
			place.Task, place.Branch, place.At = slot.Key, claim.IssueBranch(issue), p.Revision
		}
		result.Places = append(result.Places, place)
	}
	return result, nil
}

func (s specs) resolveTaskRole(ctx context.Context, c supervise.Claim, task taskLaunchSpec, repo ghrepo.Repository, branch string) (claimRole, error) {
	var read planRoleReader
	d := task.Definition
	if c.Role == claim.RoleRetro && d.Role == string(claim.RoleRetro) &&
		d.ID == d.BlockID && strings.HasPrefix(d.ID, "generated/retro/") {
		read = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
			return record.PlanRole{Role: d.Role, Type: stepplan.TypeReview,
				Prompt: "# Retro\n\nFollow `skill://legion-retro` for the assigned delivery."}, true, nil
		}
	} else if d.RolePrompt != nil && d.Role == string(c.Role) && !stepplan.IsLegionName(d.Role) {
		read = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
			return record.PlanRole{Role: d.Role, Type: stepplan.Type(d.Type), Model: d.Model, Prompt: *d.RolePrompt}, true, nil
		}
	} else if !claim.IsBuiltin(c.Role) && s.repositoryRoles != nil && !repo.IsZero() {
		roles, err := s.repositoryRoles(ctx, repo, branch)
		if err != nil {
			return claimRole{}, err
		}
		read = func(_ context.Context, _ string, name claim.Role) (record.PlanRole, bool, error) {
			for _, definition := range roles {
				if definition.Name == string(name) {
					return record.PlanRole{Role: string(name), Type: definition.Type, Model: definition.Model, Prompt: definition.Prompt}, true, nil
				}
			}
			return record.PlanRole{}, false, nil
		}
	}
	resolved, err := resolveClaimRole(ctx, read, s.backendFor, c.Issue, c.Role)
	if err != nil {
		return claimRole{}, err
	}
	if resolved.source == stepplan.SourceNone {
		return claimRole{}, taskRoleLaunchError(task, c.Role, fmt.Errorf("task role %q is undefined for %s", c.Role, c.Issue))
	}
	if task.Definition.Model != "" {
		resolved.def.Model = task.Definition.Model
	}
	if model := resolved.def.Model; model != "" && !slices.Contains(s.models, model) {
		return claimRole{}, taskRoleLaunchError(task, c.Role, fmt.Errorf("task role %q uses unavailable model %q", c.Role, model))
	}
	return resolved, nil
}

func taskRoleLaunchError(task taskLaunchSpec, role claim.Role, err error) error {
	if task.Placement.Workspace == string(runtime.PlacePod) && task.Definition.RolePrompt == nil && !claim.IsBuiltin(role) {
		return fmt.Errorf("%w: %w", supervise.ErrTaskRoleUnavailable, err)
	}
	return err
}
