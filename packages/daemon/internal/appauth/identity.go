package appauth

import (
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// DeploymentApps is each role the deployment defines in its settings (`roles`) with the App its
// github_app names.
type DeploymentApps map[claim.Role]AppRole

// DeploymentTypes is each role the deployment defines in its settings (`roles`) with its type
// (TypesOf).
type DeploymentTypes map[claim.Role]plan.Type

// TypesOf is each of roles, the deployment's own (`roles`), with its type: what RoleApps.Types
// holds.
func TypesOf(roles []config.Role) DeploymentTypes {
	types := make(DeploymentTypes, len(roles))
	for _, role := range roles {
		types[role.Name] = role.Type
	}
	return types
}

// Planned is what the plan in force of a claim's issue says of a role: whether it defines the
// role, and the role's type there ("" where its block names none).
type Planned struct {
	Defines bool
	Type    plan.Type
}

// ErrRoleNotDefined is AppRoleFor's answer for a role that is none of Legion's and that neither
// the deployment nor the issue's plan defines: such a role acts as no App.
var ErrRoleNotDefined = errors.New("neither the deployment nor the issue's plan defines it")

// ErrUnknownRoleType is LeaseRoleFor's answer for a role the deployment or an issue's plan defines
// whose type is none of Legion's five: it names no permission set, and its lease gets no token.
var ErrUnknownRoleType = errors.New("the role's type is none of Legion's five")

// AppRoleFor is the one role-to-App decision, the one place a change of how a role's App is
// chosen goes. Whose definition the role's name takes is plan.SourceOf's, the rule every reader of
// a role asks: a name of Legion's own acts as the App this switch names for it, which neither the
// deployment's map nor a plan overrides; a role the issue's plan defines (planned) acts as the App
// of its type there, the implement App for the type implementation and the review App for every
// other type, no type among them; a role of the deployment acts as the App deployed names for it;
// and a role nobody defines is ErrRoleNotDefined. Of Legion's names, the roles that can write an
// issue branch use implement, and every role that writes no issue branch uses review: each
// verdict-only role, the project controller, the sub-owner (claim.RoleSubOwner), which writes the
// parts of a plan in Dispatch, and the role acceptance, the fresh agent that reads the whole of a
// task's work (a review never comes from the App that wrote the change). Keep the switch
// exhaustive over plan.LegionNames but the names an issue pod uses for itself (claim.PodNames),
// which no claim is on: a name of Legion's it lacks is an error naming it, and acts as no App.
func AppRoleFor(role claim.Role, deployed DeploymentApps, planned Planned) (AppRole, error) {
	app, inDeployment := deployed[role]
	if role == claim.RoleRetro && !planned.Defines && !inDeployment {
		return Review, nil
	}
	switch plan.SourceOf(string(role), planned.Defines, inDeployment) {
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
	case plan.SourceDeployment:
		return app, nil
	}
	return "", fmt.Errorf("the role %s is none of Legion's, and %w", role, ErrRoleNotDefined)
}

// legionTypes is Legion's five types (plan.BuiltinTypes), which LeaseRoleFor reads.
var legionTypes = plan.BuiltinTypes()

// LeaseRoleFor is the role a lease of role tells its token_command (TokenCommandRole), the one
// place that name is chosen. Whose definition the role's name takes is plan.SourceOf's, as for its
// App (AppRoleFor): a name of Legion's own is told as it is, whatever type anything gives that
// name; a role the issue's plan defines (planned) or the deployment defines (types, the type of
// each role of deployed) is told by its type, which decides its permission set: implementer for
// the type implementation, architect for each other of Legion's five (plan.BuiltinTypes). A type
// that is none of the five — none at all, the word none, or a type of the deployment's own
// role_types — names no permission set, and is ErrUnknownRoleType naming the role, so its lease
// gets no token. A role nobody defines is ErrRoleNotDefined. The App a role of the deployment acts
// as is still its github_app's (AppRoleFor), so one whose github_app disagrees with its type is
// told the role its type gives.
func LeaseRoleFor(role claim.Role, deployed DeploymentApps, types DeploymentTypes, planned Planned) (string, error) {
	_, inDeployment := deployed[role]
	if role == claim.RoleRetro && !planned.Defines && !inDeployment {
		return "", nil
	}
	var roleType plan.Type
	switch plan.SourceOf(string(role), planned.Defines, inDeployment) {
	case plan.SourceLegion:
		return string(role), nil
	case plan.SourcePlan:
		roleType = planned.Type
	case plan.SourceDeployment:
		roleType = types[role]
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

// RoleApps is what a reader of a claim's App holds: the deployment's roles, and the one read of
// a role of an issue's plan in force. The daemon builds the one value (internal/daemon's
// roleApps), whose Plan is the daemon's one reader of a role of a plan.
type RoleApps struct {
	Deployed DeploymentApps
	// Types is the type of each role of Deployed, which names such a role to a token_command
	// (LeaseRoleFor); nil knows none.
	Types DeploymentTypes
	// Plan is what the plan in force of issue says of role; nil reads no plan, so a role of a plan
	// acts as no App.
	Plan func(ctx context.Context, issue string, role claim.Role) (Planned, error)
}

// Of is the App of role for a claim of issue: AppRoleFor, with the plan of issue read once for
// every role that is none of Legion's (plan.IsLegionName), a role of the deployment's too, since
// the plan wins over the deployment for a name it defines. A role of a plan is its issue's alone,
// since two issues can define one name with two types, so a reader names the claim's issue. A
// claim of no issue ("") reads no plan. A read that fails is Plan's error as it is: the daemon's
// reader names the role and the issue already (internal/daemon's planRoleIn).
func (a RoleApps) Of(ctx context.Context, issue string, role claim.Role) (AppRole, error) {
	planned, err := a.planned(ctx, issue, role)
	if err != nil {
		return "", err
	}
	return AppRoleFor(role, a.Deployed, planned)
}

// lease is role's App for a claim of issue (Of) and the role its leases tell that App's
// token_command (LeaseRoleFor), from one read of the plan. named says whether the App's leases
// tell their role (leaseRoleNamer); where it says not, as for an App the daemon holds a key for, no
// role is chosen and none is answered, so the App alone decides that role's bundle.
func (a RoleApps) lease(ctx context.Context, issue string, role claim.Role, definition *Planned, named func(AppRole) bool) (AppRole, string, bool, error) {
	var planned Planned
	if definition != nil {
		planned = *definition
	} else {
		var err error
		planned, err = a.planned(ctx, issue, role)
		if err != nil {
			return "", "", false, err
		}
	}
	_, deployed := a.Deployed[role]
	readOnly := role == claim.RoleRetro && !planned.Defines && !deployed
	app, err := AppRoleFor(role, a.Deployed, planned)
	if err != nil || named == nil || !named(app) {
		return app, "", readOnly, err
	}
	leaseRole, err := LeaseRoleFor(role, a.Deployed, a.Types, planned)
	return app, leaseRole, readOnly, err
}

// planned is what the plan in force of issue says of role, read for a role that is none of
// Legion's on a claim of an issue (Of), and nothing otherwise.
func (a RoleApps) planned(ctx context.Context, issue string, role claim.Role) (Planned, error) {
	if a.Plan == nil || issue == "" || plan.IsLegionName(string(role)) {
		return Planned{}, nil
	}
	return a.Plan(ctx, issue, role)
}
