package actors

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// The project release (daemon projectrelease.go) reads the project's pods through
// runtime.ProjectPods. An actor runtime's pods are its actors: each issue actor and the
// controller's, from the owner records. The release suspends each actor, which keeps its volume,
// where the Agent Sandbox runtime suspends an issue's Sandbox or deletes the controller's. An actor
// runtime has no cache pod and no probe pod, so it lists none and deletes none.
var _ runtime.ProjectPods = (*Runtime)(nil)

// ProjectSandboxes lists the project's live actors that are not intended deleted, by name: an
// issue actor as the issue's, and the controller's. An actor whose record holds no UID yet, whose
// create got no answer, has none. ConfiguredImage says that the actor runs the template that
// runtime.actors names for its kind. An actor's tree is not on its record, so none is named.
func (r *Runtime) ProjectSandboxes(ctx context.Context) ([]runtime.ProjectSandbox, error) {
	owners, err := r.owners.List(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the project's actors: %w", err)
	}
	var listed []runtime.ProjectSandbox
	for _, owner := range owners {
		if owner.Deleting() {
			continue
		}
		listed = append(listed, r.projectSandbox(owner))
	}
	slices.SortFunc(listed, func(a, b runtime.ProjectSandbox) int { return strings.Compare(a.Name, b.Name) })
	return listed, nil
}

// ProjectSandboxesFromAPI is ProjectSandboxes: the owner records are the daemon's own store, so no
// other copy of them can hold more.
func (r *Runtime) ProjectSandboxesFromAPI(ctx context.Context) ([]runtime.ProjectSandbox, error) {
	return r.ProjectSandboxes(ctx)
}

func (r *Runtime) projectSandbox(owner Owner) runtime.ProjectSandbox {
	listed := runtime.ProjectSandbox{Name: owner.Name, PodUID: owner.UID}
	switch owner.Kind {
	case OwnerIssue:
		listed.Kind, listed.Issue, listed.ConfiguredImage = runtime.ProjectSandboxIssue, owner.Key, owner.Template == r.actors.IssueTemplate
	case OwnerController:
		listed.Kind, listed.ConfiguredImage = runtime.ProjectSandboxController, owner.Template == r.actors.ControllerTemplate
	default:
		listed.Kind = runtime.ProjectSandboxUnknown
	}
	return listed
}

// DeleteProjectSandbox deletes no actor: the release deletes only a cache pod or a probe pod, which
// an actor runtime has none of. A name that no live record holds is already gone; an actor's name
// is refused.
func (r *Runtime) DeleteProjectSandbox(ctx context.Context, name string) error {
	owners, err := r.owners.List(ctx)
	if err != nil {
		return fmt.Errorf("delete %s: list the project's actors: %w", name, err)
	}
	for _, owner := range owners {
		if owner.Name == name {
			return fmt.Errorf("delete %s: it is the %s actor of %s, which a project release suspends with its volume and does not delete", name, owner.Kind, owner.Key)
		}
	}
	return nil
}

// SuspendIssue suspends the issue's actor and keeps its volume, as the Agent Sandbox runtime
// suspends the issue's Sandbox, under the actor's key lock. An issue with no live actor has nothing
// to suspend: authorize still runs, and its error is returned. A tree that does not hold the issue
// is refused. Otherwise authorize runs before anything changes, and a false answer changes nothing;
// then each settle hook runs, and its error is returned with nothing suspended. The actor runtime
// makes no pod replacement (ReplacePod refuses and never calls due), so a recorded act reads as
// runtime.ActNotMade. The suspend finishes a transition the record holds, records the suspend, and
// sends SuspendActor until Agent Substrate answers, as an operator's suspend does (suspendAtRequest);
// an own-job wait does not hold it, since the issue's roles are stopped.
func (r *Runtime) SuspendIssue(ctx context.Context, issue, tree string, authorize func(context.Context) (bool, error),
	settle ...func(context.Context, runtime.ActRead) error) error {
	defer r.lock(issue)()
	owner, ok, err := r.owners.Live(ctx, OwnerIssue, issue)
	if err != nil {
		return fmt.Errorf("suspend issue %s: read its actor: %w", issue, err)
	}
	if !ok || owner.Deleting() || owner.UID == "" {
		_, err := authorize(ctx)
		return err
	}
	if tree != "" {
		held, err := r.owners.Tree(ctx, tree)
		if err != nil {
			return fmt.Errorf("suspend issue %s: read the actors of tree %s: %w", issue, tree, err)
		}
		if !slices.ContainsFunc(held, func(o Owner) bool { return o.UID == owner.UID }) {
			return fmt.Errorf("suspend issue %s: actor %s does not belong to this issue and tree %s", issue, owner.Name, tree)
		}
	}
	authorized, err := authorize(ctx)
	if err != nil || !authorized {
		return err
	}
	read := func(context.Context, runtime.RecordedAct) (runtime.ActState, error) { return runtime.ActNotMade, nil }
	for _, hook := range settle {
		if err := hook(ctx, read); err != nil {
			return fmt.Errorf("suspend issue %s: %w", issue, err)
		}
	}
	if err := r.suspendKeeping(ctx, owner); err != nil {
		return fmt.Errorf("suspend issue %s: %w", issue, err)
	}
	return nil
}

// ReleaseProjectController suspends the project's controller actor and keeps its volume, once the
// release has stopped the controller's claim: the runtime forgets the claim, and an actor that no
// live record holds, or one intended deleted, needs nothing. A token that is not this project's
// controller's names no controller actor.
func (r *Runtime) ReleaseProjectController(ctx context.Context, token claim.Token) error {
	r.forget(token)
	kind, key, err := ownerOf(r.project, token)
	if err != nil || kind != OwnerController {
		return nil
	}
	defer r.lock(key)()
	owner, ok, err := r.owners.Live(ctx, OwnerController, key)
	if err != nil {
		return fmt.Errorf("release %s: read its actor: %w", token, err)
	}
	if !ok || owner.Deleting() || owner.UID == "" {
		return nil
	}
	if err := r.suspendKeeping(ctx, owner); err != nil {
		return fmt.Errorf("release %s: %w", token, err)
	}
	return nil
}

// suspendKeeping suspends the owner's actor, whose key lock the caller holds: it finishes a
// transition the record holds, records the suspend, and sends SuspendActor until Agent Substrate
// answers. The actor keeps its volumes. An actor the record holds suspended already needs nothing.
func (r *Runtime) suspendKeeping(ctx context.Context, owner Owner) error {
	records, err := r.sleepRecords()
	if err != nil {
		return err
	}
	owner, sleep, err := r.settle(ctx, records, owner)
	if err != nil {
		return err
	}
	if sleep.Suspended {
		return nil
	}
	begun := Sleep{Suspended: true, Transition: transitionID("suspend"), Phase: SleepSuspending}
	recorded, err := records.RecordSleep(ctx, owner.UID, owner.Revision, begun)
	if err != nil {
		return fmt.Errorf("record the suspend of actor %s: %w", owner.Name, err)
	}
	if _, _, err := r.suspend(ctx, records, recorded, begun); err != nil {
		return err
	}
	r.log.Info("actor runtime: suspended an actor for its issue's or project's release; its volume stays", "key", owner.Key, "actor", owner.Name, "uid", owner.UID)
	return nil
}
