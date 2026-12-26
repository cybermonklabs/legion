package appauth

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

type Planned struct {
	Defines bool
	Type    plan.Type
}

var ErrRoleNotDefined = errors.New("the issue's plan does not define it")

var ErrUnknownRoleType = errors.New("the role's type is none of Legion's five")

func AppRoleFor(role claim.Role, planned Planned) (AppRole, error) {
	switch plan.SourceOf(string(role), planned.Defines) {
	case plan.SourceLegion:
		switch role {
		case claim.RoleArchitect, claim.RolePlanner, claim.RoleTester, claim.RoleReviewer, claim.RoleController, claim.RoleSubOwner, "acceptance":
			return Review, nil
		case claim.RoleImplementer, claim.RoleMerger:
			return Implement, nil
		}
		return "", fmt.Errorf("the role %s is Legion's, and AppRoleFor names no App for it", role)
	case plan.SourcePlan:
		if planned.Type == plan.TypeImplementation {
			return Implement, nil
		}
		return Review, nil
	}
	return "", fmt.Errorf("the role %s is none of Legion's, and %w", role, ErrRoleNotDefined)
}

var legionTypes = plan.BuiltinTypes()

func LeaseRoleFor(role claim.Role, planned Planned) (string, error) {
	var roleType plan.Type
	switch plan.SourceOf(string(role), planned.Defines) {
	case plan.SourceLegion:
		return string(role), nil
	case plan.SourcePlan:
		roleType = planned.Type
	default:
		return "", fmt.Errorf("the role %s is none of Legion's, and %w", role, ErrRoleNotDefined)
	}
	switch {
	case roleType == plan.TypeImplementation:
		return string(claim.RoleImplementer), nil
	case slices.Contains(legionTypes, roleType):
		return string(claim.RoleArchitect), nil
	}
	return "", fmt.Errorf("the role %s has the type %q, and %w: a token_command is told no role for it, and its lease gets no token", role, roleType, ErrUnknownRoleType)
}

type RoleApps struct {
	Plan func(ctx context.Context, issue string, role claim.Role) (Planned, error)
}

type resolvedRole struct {
	issue string
	role  claim.Role
	kind  plan.Type
}

type resolvedRoleKey struct{}

// WithResolvedRole supplies the definition already read for this launch, not a
// definition for other roles in the same pod.
func WithResolvedRole(ctx context.Context, issue string, role claim.Role, kind plan.Type) context.Context {
	return context.WithValue(ctx, resolvedRoleKey{}, resolvedRole{issue, role, kind})
}

func (a RoleApps) Of(ctx context.Context, issue string, role claim.Role) (AppRole, error) {
	planned, err := a.planned(ctx, issue, role)
	if err != nil {
		return "", err
	}
	return AppRoleFor(role, planned)
}

func (a RoleApps) lease(ctx context.Context, issue string, role claim.Role, named func(AppRole) bool) (AppRole, string, error) {
	planned, err := a.planned(ctx, issue, role)
	if err != nil {
		return "", "", err
	}
	app, err := AppRoleFor(role, planned)
	if err != nil || named == nil || !named(app) {
		return app, "", err
	}
	leaseRole, err := LeaseRoleFor(role, planned)
	if err != nil {
		return "", "", err
	}
	return app, leaseRole, nil
}

func (a RoleApps) planned(ctx context.Context, issue string, role claim.Role) (Planned, error) {
	if issue == "" || plan.IsLegionName(string(role)) {
		return Planned{}, nil
	}
	if resolved, ok := ctx.Value(resolvedRoleKey{}).(resolvedRole); ok && resolved.issue == issue && resolved.role == role {
		return Planned{Defines: true, Type: resolved.kind}, nil
	}
	if a.Plan == nil {
		return Planned{}, nil
	}
	return a.Plan(ctx, issue, role)
}
