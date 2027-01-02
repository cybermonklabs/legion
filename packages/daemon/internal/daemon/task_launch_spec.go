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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

type taskLaunchSpecKey struct{}

type taskLaunchSpec struct {
	Definition          dispatch.WorkflowTask
	Placement           report.Placement
	ImportedWorktree    string
	RetroWorktree       runtime.TaskWorktree
	SandboxWorktree     *string
	ConfirmedReviewBase *string
	ReviewComparison    *report.ReviewComparison
	Snapshot            dispatch.WorkflowSnapshot
	Outside             bool
	WorkerIssue         string
	PodUID              string
	PreparePod          func(context.Context, runtime.Locator, string) error
	DefaultBranch       string
	RepositoryRole      *stepplan.PlanRole
	Way                 *agentWay
	Worker              claim.Token
}

func (task taskLaunchSpec) usesRepositoryRole(role claim.Role) bool {
	return role != "" && !stepplan.IsLegionName(string(role)) && task.Definition.RolePrompt == nil && !task.generatedRetro(role)
}

func (task taskLaunchSpec) generatedRetro(role claim.Role) bool {
	d := task.Definition
	return role == claim.RoleRetro && d.Role == string(role) && d.ID == d.BlockID && strings.HasPrefix(d.ID, claim.RetroTaskPrefix)
}

func retroWorktree(snapshot dispatch.WorkflowSnapshot, attempt dispatch.WorkflowAttempt, issue string, place report.Placement) runtime.TaskWorktree {
	task := taskLaunchSpec{Definition: attempt.Definition}
	if !task.generatedRetro(taskRuntimeRole(attempt.Definition.Role)) || place.Repository == "" {
		return runtime.TaskWorktree{}
	}
	_, sourceKey, _ := strings.Cut(strings.TrimPrefix(attempt.TaskKey, claim.RetroTaskPrefix), "/")
	revision := place.Revision
	for _, input := range attempt.Inputs {
		if source, ok := taskAttemptOf(snapshot, input.Attempt); ok && source.TaskKey == sourceKey &&
			source.Report != nil && preparedCommit(source.Report.Commit) {
			revision = source.Report.Commit
			break
		}
	}
	if !preparedCommit(revision) {
		return runtime.TaskWorktree{}
	}
	return runtime.TaskWorktree{Name: workspace.NativeRetroWorktree(issue, attempt.TaskKey, revision), Revision: revision, RequireBase: true}
}

func (task taskLaunchSpec) usesTaskWorktree() bool {
	return task.RetroWorktree.Name != "" ||
		(task.Placement.Workspace == "worktree" || task.usesMergeCopy()) && (task.SandboxWorktree == nil || *task.SandboxWorktree != "")
}

func (task taskLaunchSpec) usesMergeCopy() bool {
	p := task.Placement
	return task.mergeCopyAgent() && p.Repository != "" && p.PullRequest > 0 && commitid.Valid(p.Revision) && !commitid.Zero(p.Revision)
}

func (task taskLaunchSpec) mergeCopyAgent() bool {
	role, place := taskRuntimeRole(task.Definition.Role), task.Placement.Workspace
	return (role == claim.RoleMerger || role == claim.RoleRetro) && !task.Outside && task.Worker != "" && (place == "" || place == "issue")
}

func (task taskLaunchSpec) mergeCopy(issue string) string {
	return workspace.NativeTaskWorktree(issue, "merge-copy:"+string(task.Worker))
}

func (task taskLaunchSpec) taskWorktree(issue string) runtime.TaskWorktree {
	if task.RetroWorktree.Name != "" {
		return task.RetroWorktree
	}
	name := task.ImportedWorktree
	if task.SandboxWorktree != nil {
		name = *task.SandboxWorktree
	}
	switch {
	case name != "":
	case task.usesMergeCopy():
		name = task.mergeCopy(issue)
	default:
		name = workspace.NativeTaskWorktree(issue, task.Placement.PlaceKey)
	}
	return runtime.TaskWorktree{Name: name, Revision: task.Placement.Revision}
}

func taskRuntimeRole(name string) claim.Role {
	if name == "joiner" {
		return claim.RoleImplementer
	}
	return claim.Role(name)
}

func outsideTaskPodSlot(rt runtime.Runtime, role claim.Role) (runtime.TaskPodPlacement, claim.Agent) {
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

type undefinedTaskRoleError struct {
	role  claim.Role
	issue string
}

func (e undefinedTaskRoleError) Error() string {
	return fmt.Sprintf("task role %q is undefined for %s", e.role, e.issue)
}

// serveByCommand gives a role of the plan or the repository the program of the built-in role that it serves
// as, where that role's agents get their tasks by command. Every other such role runs on Oh My Pi.
func (s specs) serveByCommand(c supervise.Claim, serves claim.Role, resolved *claimRole) {
	if resolved.source != stepplan.SourcePlan || serves == "" || s.backendFor == nil {
		return
	}
	resolved.typeServes = serves
	if backend := s.backendFor(serves); s.runsAgentProgram(c, backend) {
		resolved.servesAs, resolved.def.Backend = serves, string(backend)
	}
}

func (s specs) resolveTaskRole(ctx context.Context, c supervise.Claim, task taskLaunchSpec, repo ghrepo.Repository, branch string) (claimRole, error) {
	var read planRoleReader
	d := task.Definition
	if task.generatedRetro(c.Role) {
		read = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
			return record.PlanRole{Role: d.Role, Type: stepplan.TypeReview,
				Prompt: "# Retro\n\nFollow `skill://legion-retro` for the assigned delivery."}, true, nil
		}
	} else if d.RolePrompt != nil && d.Role == string(c.Role) && !stepplan.IsLegionName(d.Role) {
		read = func(context.Context, string, claim.Role) (record.PlanRole, bool, error) {
			return record.PlanRole{Role: d.Role, Type: stepplan.Type(d.Type), Model: d.Model, Prompt: *d.RolePrompt}, true, nil
		}
	} else if !claim.IsBuiltin(c.Role) {
		var roles []stepplan.PlanRole
		switch {
		case task.Outside:
			if task.RepositoryRole != nil {
				roles = []stepplan.PlanRole{*task.RepositoryRole}
			}
		case s.repositoryRoles != nil && !repo.IsZero():
			var err error
			roles, err = s.repositoryRoles(ctx, repo, branch)
			if err != nil {
				return claimRole{}, err
			}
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
		return claimRole{}, undefinedTaskRoleError{role: c.Role, issue: c.Issue}
	}
	serves := resolved.def.Type.ServesAs()
	if task.generatedRetro(c.Role) {
		// The skills of the implementer hold the one that a retro follows.
		serves = claim.RoleImplementer
	}
	if task.Way != nil {
		s.way = *task.Way
	}
	s.serveByCommand(c, serves, &resolved)
	if task.Definition.Model != "" {
		resolved.def.Model = task.Definition.Model
	}
	if model := resolved.def.Model; model != "" && !slices.Contains(s.models, model) {
		return claimRole{}, fmt.Errorf("task role %q uses unavailable model %q", c.Role, model)
	}
	return resolved, nil
}
