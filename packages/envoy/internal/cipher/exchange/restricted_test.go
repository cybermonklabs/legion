package exchange_test

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/exchange"
)

// TestALimitedMembersTokensListTheirProjects holds the person scope and the lifetime cap for
// a limited member's machine login and Dispatch sign-in. Neither path requires one project.
func TestALimitedMembersTokensListTheirProjects(t *testing.T) {
	set := listed(t)
	if exchange.RestrictedLifetime != 270*time.Second {
		t.Fatalf("RestrictedLifetime = %s, want 4m30s: 300 s less the broker's 30 s cache of Dispatch's answer, the bound on how long a person taken off a project's access list keeps a token for it", exchange.RestrictedLifetime)
	}
	approved := []string{"person", "p0"}
	for _, tc := range []struct {
		name     string
		projects []string
		kind     exchange.ApproverKind
		consent  *[]string
		lifetime time.Duration
	}{
		{"limited machine, no projects", nil, exchange.ApproverRestricted, nil, exchange.RestrictedLifetime},
		{"limited machine, one project", []string{project}, exchange.ApproverRestricted, nil, exchange.RestrictedLifetime},
		{"limited machine, two projects", []string{project, "OTHER"}, exchange.ApproverRestricted, nil, exchange.RestrictedLifetime},
		{"limited sign-in, no projects", nil, exchange.ApproverRestricted, &approved, exchange.RestrictedLifetime},
		{"limited sign-in, two projects", []string{project, "OTHER"}, exchange.ApproverRestricted, &approved, exchange.RestrictedLifetime},
		{"full machine, two projects", []string{project, "OTHER"}, exchange.ApproverUnrestricted, nil, 0},
		{"full sign-in, one project", []string{project}, exchange.ApproverUnrestricted, &approved, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			claims, err := set.Machine(credentialID, person, "ada-devbox", tc.projects, tc.kind, tc.consent)
			if err != nil {
				t.Fatalf("Machine: %v", err)
			}
			if claims.Scope != exchange.ProjectScopePerson || !reflect.DeepEqual(claims.Projects, tc.projects) || claims.Lifetime != tc.lifetime {
				t.Errorf("Machine = scope %v, projects %v, lifetime %v; want person scope, projects %v, lifetime %v",
					claims.Scope, claims.Projects, claims.Lifetime, tc.projects, tc.lifetime)
			}
			if !claims.DeveloperBox {
				t.Errorf("Machine = %+v, want DeveloperBox: a machine login's and a Dispatch sign-in's token is a developer box's", claims)
			}
			if tc.consent != nil && !reflect.DeepEqual(claims.Consented, *tc.consent) {
				t.Errorf("Machine consent = %v, want %v", claims.Consented, *tc.consent)
			}
		})
	}
}

// TestAMachineLoginNotRestrictedActsAsItsPerson is the restricted rows' control: a machine login
// Dispatch calls no restricted member's is decided as it always was, the person scope with the
// list it asked for and the broker's own lifetime. One whose approver's kind nobody decided is
// refused, never read as either.
func TestAMachineLoginNotRestrictedActsAsItsPerson(t *testing.T) {
	set := listed(t)
	for _, asked := range [][]string{nil, {project}, {"OTHER", project}} {
		claims, err := set.Machine(credentialID, person, "ada-devbox", asked, exchange.ApproverUnrestricted, nil)
		if err != nil {
			t.Fatalf("Machine(a member not restricted, %v): %v", asked, err)
		}
		if claims.Scope != exchange.ProjectScopePerson || !reflect.DeepEqual(claims.Projects, asked) || claims.Lifetime != 0 {
			t.Fatalf("Machine(a member not restricted, %v) = %+v, want the person scope, the asked list and no lifetime of its own", asked, claims)
		}
	}
	claims, err := set.Machine(credentialID, person, "ada-devbox", []string{project}, exchange.ApproverUnknown, nil)
	if !errors.Is(err, exchange.ErrApproverKindUnknown) {
		t.Fatalf("Machine(an approver of no kind) = %+v, %v; want ErrApproverKindUnknown", claims, err)
	}
}
