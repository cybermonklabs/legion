package actors

import (
	"context"
	"errors"
	"math"
	"slices"

	"github.com/google/uuid"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

func (r *Runtime) ActorDiagnosticsEnabled() bool {
	return r.bootstrap != nil && r.bootstrap.Diagnostics
}

func (r *Runtime) ActorStoreCheck(ctx context.Context, issue, role string, launcher bool, args []string) error {
	if !r.ActorDiagnosticsEnabled() {
		return errors.New("actor store diagnostics are disabled")
	}
	if !claim.IsIssueKey(issue) || launcher == (role != "") {
		return errors.New("store check needs an issue and exactly one credential selector")
	}
	key := r.issueKey(issue)
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		owner, err := r.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if owner.ActorUID == "" || owner.IntendedState != "running" || owner.Phase != "" || owner.MaintenanceOperation != nil {
			return errors.New("actor is not ready for diagnostics")
		}
		roles := r.opts.RoleList(owner)
		if launcher && len(roles) != 0 {
			role = string(roles[0])
		}
		if !slices.Contains(roles, claim.Role(role)) {
			return errors.New("the held actor has no such role")
		}
		binding, err := r.store.ActorRoleBinding(ctx, owner.ActorUID, role)
		if err != nil {
			return err
		}
		if binding.LauncherGeneration != owner.LauncherGeneration {
			return errors.New("role binding belongs to an ended launcher")
		}
		l, err := r.Launcher(ctx, owner)
		if err != nil {
			return err
		}
		link, err := l.wait(ctx, claim.Role(role))
		if err != nil {
			return err
		}
		id := uuid.NewString()
		result, err := link.ask(ctx, responseKey(shimwire.ActorDiagnosticResult{ID: id}), shimwire.ActorStoreCheck{
			ID: id, Session: binding.Session, FrontDoor: r.bootstrap.SessionFrontDoorURL, Arguments: args, Launcher: launcher, Binding: roleBindingFrame(owner, binding),
		})
		return diagnosticActorAnswer(result, err)
	})
}

func (r *Runtime) ActorRebind(ctx context.Context, issue, role string) error {
	if !r.ActorDiagnosticsEnabled() {
		return errors.New("actor store diagnostics are disabled")
	}
	if !claim.IsIssueKey(issue) || role == "" {
		return errors.New("actor rebind needs an issue and role")
	}
	key := r.issueKey(issue)
	return r.WithActor(ctx, key, func(ctx context.Context) error {
		owner, err := r.ActorOwner(ctx, key)
		if err != nil {
			return err
		}
		if owner.ActorUID == "" || owner.IntendedState != "running" || owner.Phase != "" || owner.MaintenanceOperation != nil || !slices.Contains(r.opts.RoleList(owner), claim.Role(role)) {
			return errors.New("the held role is not ready to rebind")
		}
		prior, err := r.store.ActorRoleBinding(ctx, owner.ActorUID, role)
		if err != nil {
			return err
		}
		if prior.LauncherGeneration != owner.LauncherGeneration || prior.BindingGeneration == math.MaxInt64 {
			return errors.New("role binding is not current")
		}
		l, err := r.Launcher(ctx, owner)
		if err != nil {
			return err
		}
		link, err := l.wait(ctx, claim.Role(role))
		if err != nil {
			return err
		}
		state, ok := l.State(claim.Role(role))
		if !ok || state.Child == nil || state.Child.Generation != uint64(prior.ProcessGeneration) {
			return errors.New("the role process did not confirm the binding's generation")
		}
		next := prior
		next.BindingGeneration++
		next, err = r.bootstrap.registerRole(ctx, owner, prior, next)
		if err != nil {
			return err
		}
		id := uuid.NewString()
		result, err := link.ask(ctx, responseKey(shimwire.ActorDiagnosticResult{ID: id}), shimwire.ActorRoleRebind{
			ID: id, ProcessGeneration: uint64(next.ProcessGeneration), Binding: *roleBindingFrame(owner, next),
		})
		return diagnosticActorAnswer(result, err)
	})
}

func diagnosticActorAnswer(frame shimwire.Frame, err error) error {
	if err != nil {
		return err
	}
	result, ok := frame.(shimwire.ActorDiagnosticResult)
	if !ok {
		return errors.New("launcher did not answer the diagnostic request")
	}
	if result.Error != "" {
		return errors.New(result.Error)
	}
	return nil
}
