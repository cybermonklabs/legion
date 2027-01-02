package ciphertoken_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
)

const (
	firstSignIn  = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d11"
	secondSignIn = "6f1f9d5e-3c2a-4b7e-9d1a-0b5e2a9c7d12"
)

func TestAPrincipalNamesTheKindOfItsCredential(t *testing.T) {
	for _, row := range []struct {
		name   string
		caller ciphertoken.Caller
		want   string
	}{
		{"a token scoped to its person", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Projects: []string{"INFRA", "PRIV"}}, "person:ada@example.com"},
		{"a project entry's token acting for that person", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"INFRA"}}, "named:INFRA:ada@example.com"},
		{"the public-session entry's token, naming no project", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed}, "named::ada@example.com"},
		{"a machine's token naming a service and no person", ciphertoken.Caller{Session: "s", Service: "example-fleet", ProjectScope: ciphertoken.ProjectScopePerson}, "service:example-fleet"},
		{"an account entry's token naming no person", ciphertoken.Caller{Session: "s", Service: "system:serviceaccount:example-ns:example-job", ProjectScope: ciphertoken.ProjectScopeNamed}, "service:system:serviceaccount:example-ns:example-job"},
		{"a read entry's token", ciphertoken.Caller{Session: "s", Service: "example-reader", ProjectScope: ciphertoken.ProjectScopeNone, ReadOnly: true}, "read:service:example-reader"},
		{"a person's token narrowed to reading", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, ReadOnly: true}, "read:person:ada@example.com"},
		{"a Dispatch sign-in's token, its person having ticked person", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{"person"}, SignIn: firstSignIn}, "consented:ada@example.com:" + firstSignIn},
		{"the same sign-in's token approved with no scope", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{}, SignIn: firstSignIn}, "consented:ada@example.com:" + firstSignIn},
		{"a second Dispatch sign-in of the same person", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{"person"}, SignIn: secondSignIn}, "consented:ada@example.com:" + secondSignIn},
	} {
		if got := row.caller.Principal(); got != row.want {
			t.Errorf("%s: Principal() = %q; want %q", row.name, got, row.want)
		}
		if ciphertoken.TokenlessPrincipal(row.want) {
			t.Errorf("%s: TokenlessPrincipal(%q) = true; want false for the principal of a broker token", row.name, row.want)
		}
	}
	for subject, want := range map[string]string{
		"system:serviceaccount:example-ns:example-worker":       "oidc:system:serviceaccount:example-ns:example-worker",
		"example-fleet@example-project.iam.gserviceaccount.com": "oidc:example-fleet@example-project.iam.gserviceaccount.com",
		"": "",
	} {
		if got := ciphertoken.IdentityPrincipal(subject); got != want {
			t.Errorf("IdentityPrincipal(%q) = %q; want %q", subject, got, want)
		}
		if !ciphertoken.TokenlessPrincipal(want) {
			t.Errorf("TokenlessPrincipal(%q) = false; want true for a request without a broker token", want)
		}
	}
}

func TestACallerActsForThePersonOfAPrincipalOnlyWhenBothNameThatPerson(t *testing.T) {
	ada := ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson}
	held := map[string]string{
		"person":    "person:ada@example.com",
		"consented": "consented:ada@example.com:" + firstSignIn,
	}
	for name, principal := range held {
		if !ada.ActsForPersonOf(principal) {
			t.Errorf("a person-scoped caller of ada does not act for the person of the %s principal %q", name, principal)
		}
	}
	for _, row := range []struct {
		name      string
		caller    ciphertoken.Caller
		principal string
	}{
		{"ada's project entry's token", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"INFRA"}}, "person:ada@example.com"},
		{"ada's project entry's token against its own principal", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeNamed, Projects: []string{"INFRA"}}, "named:INFRA:ada@example.com"},
		{"ada's Dispatch sign-in's token", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeConsented, Consented: []string{"person"}, SignIn: secondSignIn}, "person:ada@example.com"},
		{"ada's Dispatch sign-in's token against its own sign-in", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeConsented, Consented: []string{"person"}, SignIn: firstSignIn}, "consented:ada@example.com:" + firstSignIn},
		{"another person", ciphertoken.Caller{Session: "s", Person: "eve@example.com", ProjectScope: ciphertoken.ProjectScopePerson}, "person:ada@example.com"},
		{"another person's sign-in", ciphertoken.Caller{Session: "s", Person: "eve@example.com", ProjectScope: ciphertoken.ProjectScopePerson, Consented: []string{"person"}, SignIn: firstSignIn}, "consented:ada@example.com:" + firstSignIn},
		{"a project entry's principal of the caller's own person", ada, "named:INFRA:ada@example.com"},
		{"a project entry's principal naming no project", ada, "named::ada@example.com"},
		{"a person whose name ends another's", ciphertoken.Caller{Session: "s", Person: "a@example.com", ProjectScope: ciphertoken.ProjectScopePerson}, "named:INFRA:ada@example.com"},
		{"a named principal of a person whose name holds a colon", ada, "named:INFRA:eve:ada@example.com"},
		{"a consented principal of a person whose name holds a colon", ciphertoken.Caller{Session: "s", Person: "eve", ProjectScope: ciphertoken.ProjectScopePerson}, "consented:eve:ada@example.com:" + firstSignIn},
		{"a caller whose name holds a colon", ciphertoken.Caller{Session: "s", Person: "eve:ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson}, "person:eve:ada@example.com"},
		{"a machine's token naming a service", ciphertoken.Caller{Session: "s", Service: "example-fleet", ProjectScope: ciphertoken.ProjectScopePerson}, "service:example-fleet"},
		{"a service caller against a person", ciphertoken.Caller{Session: "s", Service: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson}, "person:ada@example.com"},
		{"a person's token narrowed to reading", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, ReadOnly: true}, "person:ada@example.com"},
		{"a results token", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeResults, Projects: []string{"INFRA"}, ResultsOnly: true}, "person:ada@example.com"},
		{"an approve-only token", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopePerson, ApproveOnly: true}, "person:ada@example.com"},
		{"a delegated token", ciphertoken.Caller{Session: "s", Person: "ada@example.com", ProjectScope: ciphertoken.ProjectScopeDelegated, Delegated: true, ActingSession: "t"}, "person:ada@example.com"},
		{"a caller with no broker token", ciphertoken.Caller{}, "person:ada@example.com"},
		{"a read principal of the person", ada, "read:person:ada@example.com"},
		{"an OIDC identity", ada, ciphertoken.IdentityPrincipal("ada@example.com")},
		{"no principal", ada, ""},
		{"a person principal naming nobody", ada, "person:"},
		{"a named principal with no person", ada, "named:INFRA"},
		{"a named principal ending in its separator", ada, "named:INFRA:"},
		{"a consented principal with no sign-in separator", ada, "consented:ada@example.com"},
		{"a consented principal naming nobody", ada, "consented::" + firstSignIn},
		{"a person principal with a trailing field", ada, "person:ada@example.com:" + firstSignIn},
		{"a kind in another case", ada, "Person:ada@example.com"},
	} {
		if row.caller.ActsForPersonOf(row.principal) {
			t.Errorf("%s: ActsForPersonOf(%q) = true; want false", row.name, row.principal)
		}
	}
}

func TestThePersonBehindAPrincipalOfEachKind(t *testing.T) {
	for principal, want := range map[string]string{
		"person:ada@example.com":                   "ada@example.com",
		"read:person:ada@example.com":              "ada@example.com",
		"named:INFRA,PRIV:ada@example.com":         "ada@example.com",
		"named::ada@example.com":                   "ada@example.com",
		"consented:ada@example.com:" + firstSignIn: "ada@example.com",
		"named:INFRA:eve:ada@example.com":          "",
		"named:INFRA":                              "",
		"named:INFRA:":                             "",
		"service:example-fleet":                    "",
		"read:service:example-reader":              "",
		"project:INFRA":                            "",
		"oidc:system:serviceaccount:example-ns:w":  "",
		"person:": "",
		"":        "",
	} {
		if got := ciphertoken.PersonBehind(principal); got != want {
			t.Errorf("PersonBehind(%q) = %q; want %q", principal, got, want)
		}
	}
}
