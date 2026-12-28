package exchange_test

import (
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/exchange"
)

func TestARestrictedMembersMachineLoginIsNamedToItsOneProject(t *testing.T) {
	set := listed(t)
	claims, err := set.Machine(credentialID, person, "ada-devbox", []string{project}, exchange.ApproverRestricted, nil)
	if err != nil {
		t.Fatalf("Machine(a restricted member, [%s]): %v", project, err)
	}
	want := exchange.Claims{Session: "ada-devbox", Person: person, Scope: exchange.ProjectScopeNamed, Projects: []string{project},
		Principal: personPrincipal, Lifetime: exchange.RestrictedLifetime}
	if !reflect.DeepEqual(claims, want) {
		t.Fatalf("Machine(a restricted member, [%s]) = %+v, want %+v", project, claims, want)
	}
	for _, asked := range [][]string{nil, {project, "OTHER"}} {
		claims, err := set.Machine(credentialID, person, "ada-devbox", asked, exchange.ApproverRestricted, nil)
		if !errors.Is(err, exchange.ErrRestrictedOneProject) {
			t.Fatalf("Machine(a restricted member, %v) = %+v, %v; want ErrRestrictedOneProject", asked, claims, err)
		}
		for _, names := range []string{"exactly one project", person, "AGENT_SECRETS_PROJECTS"} {
			if !strings.Contains(err.Error(), names) {
				t.Errorf("Machine(a restricted member, %v) refused with %q, which does not name %q", asked, err, names)
			}
		}
	}
}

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

func TestARestrictedMembersDispatchSignInIsGivenNoToken(t *testing.T) {
	set := listed(t)
	for _, approved := range [][]string{{"person"}, {}} {
		for _, asked := range [][]string{nil, {project}} {
			claims, err := set.Machine(credentialID, person, "ada-devbox", asked, exchange.ApproverRestricted, &approved)
			if !errors.Is(err, exchange.ErrRestrictedSignIn) {
				t.Fatalf("Machine(a restricted member's sign-in approving %v, asking %v) = %+v, %v; want ErrRestrictedSignIn", approved, asked, claims, err)
			}
			for _, names := range []string{person, "restricted member", "Dispatch sign-in", "browser"} {
				if !strings.Contains(err.Error(), names) {
					t.Errorf("the refusal %q does not name %q", err, names)
				}
			}
		}
	}
	approved := []string{"person"}
	claims, err := set.Machine(credentialID, person, "ada-devbox", []string{project}, exchange.ApproverUnrestricted, &approved)
	if err != nil || claims.Scope != exchange.ProjectScopePerson || !reflect.DeepEqual(claims.Consented, approved) {
		t.Fatalf("control: Machine(a full member's sign-in) = %+v, %v; want the person scope consenting %v", claims, err, approved)
	}
}
