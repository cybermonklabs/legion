package daemon

import (
	"context"
	"fmt"
	"reflect"

	"github.com/cybermonklabs/legion/packages/daemon/internal/appauth"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	stepplan "github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
)

func (w *workflowRuntime) outsideTaskLease(ctx context.Context, loc runtime.Locator) (*appauth.OutsideTaskLease, error) {
	worker, found, err := w.bootStore.ReadClaim(ctx, loc.Claim)
	if err != nil {
		return nil, err
	}
	if !found || !reflect.DeepEqual(worker.Locator, &loc) || !worker.ProcessEndedAt().IsZero() {
		return nil, fmt.Errorf("the claim %s no longer holds this process: %w", loc.Claim, store.ErrTaskCustodyChanged)
	}
	launches, err := w.bootStore.TaskProcessLaunches(ctx, worker.Token, worker.Generation)
	if err != nil {
		return nil, err
	}
	var original *store.SavedTaskLaunch
	for i := range launches {
		if isOutsideTaskLaunch(launches[i]) {
			original = &launches[i]
			break
		}
	}
	if original == nil && !loc.OutsideTask {
		return nil, nil
	}
	if len(launches) != 1 || original == nil || original.BindingID == "" || original.TeamRun == "" ||
		original.EndedAt != nil || original.ScopeEnd != nil || original.Session == "" || original.Session != worker.Session ||
		!reflect.DeepEqual(original.ProcessLocator, &loc) {
		return nil, fmt.Errorf("the process %s has no single current original launch: %w", loc.Claim, store.ErrTaskCustodyChanged)
	}
	client, ok := w.dispatch.(interface {
		WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error)
		TaskLaunchEligible(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (bool, error)
	})
	if !ok {
		return nil, fmt.Errorf("Dispatch cannot read the original task %s", original.Task)
	}
	snapshot, err := readOutsideTaskSnapshot(ctx, client.WorkflowSnapshot, original.Issue)
	if err != nil {
		return nil, err
	}
	lease, err := originalTaskLease(snapshot, *original, worker.Issue, w.dispatchProject, worker.Role, worker.SessionRun.RoleType)
	if err != nil {
		return nil, err
	}
	// The snapshot names the repository and role. Whether the launch may still work is Dispatch's
	// answer for the exact launch: it refuses a stopped team, and keeps a launch a fold retains.
	eligible, err := client.TaskLaunchEligible(ctx, original.TaskLaunch, original.Session, original.TaskLaunchProof)
	if taskCustodyRefusal(err) || err == nil && !eligible {
		return nil, fmt.Errorf("Dispatch no longer holds launch %d of the original task %s: %w", original.Launch, original.Task, store.ErrTaskCustodyChanged)
	}
	if err != nil {
		return nil, err
	}
	return lease, nil
}

func originalTaskLease(snapshot dispatch.WorkflowSnapshot, saved store.SavedTaskLaunch, teamIssue, project string, role claim.Role, sessionRoleType string) (*appauth.OutsideTaskLease, error) {
	refused := func() (*appauth.OutsideTaskLease, error) {
		return nil, fmt.Errorf("the original task %s has no single current credential authority for launch %d: %w", saved.Task, saved.Launch, store.ErrTaskCustodyChanged)
	}
	var slots, attempts int
	for _, slot := range taskSlots(snapshot) {
		if slot.Key == saved.Task && slot.Attempt == saved.Attempt && slot.TeamRun == saved.TeamRun && !slot.Cancelled && slot.ClosedAt == nil {
			slots++
		}
	}
	var attempt dispatch.WorkflowAttempt
	for _, a := range snapshot.Attempts {
		if a.ID == saved.Attempt {
			attempt = a
			attempts++
		}
	}
	if snapshot.Issue != saved.Issue || slots != 1 || attempts != 1 || !attempt.Current ||
		attempt.TaskKey != saved.Task || attempt.TeamRun != saved.TeamRun || attempt.TeamIssue != teamIssue ||
		attempt.TeamProject != project || taskRuntimeRole(attempt.Definition.Role) != role {
		return refused()
	}
	var launch dispatch.WorkflowLaunch
	var matches int
	for _, l := range attempt.Launches {
		if l.Number == saved.Launch {
			launch = l
			matches++
		}
	}
	if matches != 1 || launch.Retired || launch.EndedAt != nil || launch.ScopeEndedAt != nil || launch.Session != saved.Session ||
		launch.BindingID != saved.BindingID || launch.Placement == nil {
		return refused()
	}
	repo, err := ghrepo.Parse("original task launch repository", launch.Placement.Repository)
	if err != nil {
		return nil, err
	}
	planned := appauth.Planned{}
	if !stepplan.IsLegionName(string(role)) {
		kind := launch.RoleType
		if kind == string(stepplan.TypeReview) && sessionRoleType != "" && taskBindingRoleType(attempt.Definition, sessionRoleType) == kind {
			kind = sessionRoleType
		}
		if kind == "" && attempt.Definition.RolePrompt != nil {
			kind = attempt.Definition.Type
		}
		task := taskLaunchSpec{Definition: attempt.Definition}
		if kind == "" && task.generatedRetro(role) {
			kind = string(stepplan.TypeReview)
		}
		if kind == "" {
			return refused()
		}
		planned = appauth.Planned{Defines: true, Type: stepplan.Type(kind)}
	}
	return &appauth.OutsideTaskLease{Repository: repo, Role: role, Planned: planned, BindingID: launch.BindingID}, nil
}
