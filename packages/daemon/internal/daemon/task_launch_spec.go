package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workspace"
)

type taskLaunchSpecKey struct{}

type taskLaunchSpec struct {
	Definition          dispatch.WorkflowTask
	Placement           report.Placement
	ImportedWorktree    string
	ConfirmedReviewBase *string
	ReviewComparison    *report.ReviewComparison
	Snapshot            dispatch.WorkflowSnapshot
	Outside             bool
	WorkerIssue         string
	PodUID              string
	PreparePod          func(context.Context, runtime.Locator, string) error
	DefaultBranch       string
}

func (task taskLaunchSpec) taskWorktree(issue string) runtime.TaskWorktree {
	name := task.ImportedWorktree
	if name == "" {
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
		return claimRole{}, fmt.Errorf("task role %q is undefined for %s", c.Role, c.Issue)
	}
	if task.Definition.Model != "" {
		resolved.def.Model = task.Definition.Model
	}
	if model := resolved.def.Model; model != "" && !slices.Contains(s.models, model) {
		return claimRole{}, fmt.Errorf("task role %q uses unavailable model %q", c.Role, model)
	}
	return resolved, nil
}
