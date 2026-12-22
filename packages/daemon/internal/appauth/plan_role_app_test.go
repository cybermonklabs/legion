package appauth

import (
	"context"
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// One function answers the App of every role from the role's definition: Legion's roles and the
// role acceptance by the switch, which nothing overrides; and a role of the issue's plan by its
// type, the implement App for the type implementation and the review App for every other type, no
// type among them. A role neither defines acts as no App. RoleApps.Of reads the plan of the claim's
// own issue for every role that is not Legion's.
func TestTheAppOfARoleIsItsDefinitions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		role    claim.Role
		planned Planned
		want    AppRole
	}{
		{"a role of a plan of the type implementation", "coder", Planned{Defines: true, Type: plan.TypeImplementation}, Implement},
		{"a role of a plan of the type testing", "prober", Planned{Defines: true, Type: plan.TypeTesting}, Review},
		{"a role of a plan of a type no list holds", "odd", Planned{Defines: true, Type: "fuzzing"}, Review},
		{"a role of a plan of no type", "blank", Planned{Defines: true}, Review},
		{"Legion's implementer over the plan", claim.RoleImplementer, Planned{Defines: true, Type: plan.TypeTesting}, Implement},
		{"the role acceptance", "acceptance", Planned{}, Review},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got, err := AppRoleFor(tc.role, tc.planned); err != nil || got != tc.want {
				t.Fatalf("AppRoleFor(%s) = %q, %v; want %q", tc.role, got, err, tc.want)
			}
		})
	}
	_, err := AppRoleFor("ghost", Planned{})
	const want = "the role ghost is none of Legion's, and the issue's plan does not define it"
	if !errors.Is(err, ErrRoleNotDefined) || err.Error() != want {
		t.Fatalf("AppRoleFor(ghost) = %v; want an error that is ErrRoleNotDefined and reads %q", err, want)
	}
	// Every name of Legion's a claim can be on has an App of the switch, whatever a plan says of
	// it. A name an issue pod uses for itself (claim.PodNames) is Legion's too, and no claim is on
	// it, so it acts as no App.
	for _, name := range plan.LegionNames() {
		role := claim.Role(name)
		want, baselineErr := AppRoleFor(role, Planned{})
		// The plan's type disagrees with the builtin answer, whichever App that answer names.
		typ := plan.TypeImplementation
		if want == Implement {
			typ = plan.TypeTesting
		}
		got, err := AppRoleFor(role, Planned{Defines: true, Type: typ})
		switch pod := slices.Contains(claim.PodNames, role); {
		case pod && err == nil:
			t.Errorf("AppRoleFor(%s) = %q; want no App for a name an issue pod uses for itself", name, got)
		case !pod && (baselineErr != nil || err != nil || got != want):
			t.Errorf("AppRoleFor(%s) with a conflicting plan = %q, %v; builtin = %q, %v", name, got, err, want, baselineErr)
		}
	}

	type asked struct {
		issue string
		role  claim.Role
	}
	var calls []asked
	apps := RoleApps{Plan: func(_ context.Context, issue string, role claim.Role) (Planned, error) {
		calls = append(calls, asked{issue, role})
		if issue == "LEGION-43" && role == "coder" {
			return Planned{Defines: true, Type: plan.TypeImplementation}, nil
		}
		return Planned{}, nil
	}}
	ctx := context.Background()
	if got, err := apps.Of(ctx, "LEGION-43", "coder"); err != nil || got != Implement {
		t.Errorf("Of(LEGION-43, coder) = %q, %v; want implement", got, err)
	}
	if _, err := apps.Of(ctx, "LEGION-44", "coder"); !errors.Is(err, ErrRoleNotDefined) {
		t.Errorf("Of(LEGION-44, coder) = %v; want ErrRoleNotDefined: the role is LEGION-43's alone", err)
	}
	if got, err := apps.Of(ctx, "LEGION-43", "acceptance"); err != nil || got != Review {
		t.Errorf("Of(LEGION-43, acceptance) = %q, %v; want review", got, err)
	}
	if _, err := apps.Of(ctx, "", "coder"); !errors.Is(err, ErrRoleNotDefined) {
		t.Errorf("Of of no issue, coder = %v; want ErrRoleNotDefined: a claim of no issue reads no plan", err)
	}
	for _, call := range calls {
		if call.role == "acceptance" || call.issue == "" {
			t.Errorf("Of read the plan of %q for %s, want no read for a role of Legion's or a claim of no issue", call.issue, call.role)
		}
	}
}
