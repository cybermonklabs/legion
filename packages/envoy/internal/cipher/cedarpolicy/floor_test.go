package cedarpolicy

import (
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

func TestOneAppForbidsAndFloors(t *testing.T) {
	apps := map[string]policyrev.CredentialAttributes{"github.a": {Kind: "github-app", AppID: "123"}, "github.b": {Kind: "github-app", AppID: "456"}}
	profiles := map[string]string{"github.a.read": "github.a", "CI_READ": "github.a"}
	for _, tc := range []struct {
		name, scope, clauses string
		app, floor           bool
	}{
		{"credential scope", `resource == Credential::"github.a"`, "", true, false},
		{"credential hierarchy", `resource in Credential::"github.a"`, "", true, false},
		{"profile hierarchy", `resource is Profile in Credential::"github.a"`, "", true, false},
		{"credential condition", `resource`, ` when { resource == Credential::"github.a" }`, true, false},
		{"profile scope", `resource == Profile::"github.a.read"`, "", true, false},
		{"authored profile alias", `resource == Profile::"CI_READ"`, "", true, false},
		{"profile membership scope", `resource in Profile::"CI_READ"`, "", true, false},
		{"singleton resource membership", `resource is Credential`, ` when { resource in [Credential::"github.a"] }`, true, false},
		{"singleton set contains resource", `resource is Credential`, ` when { [Credential::"github.a"].contains(resource) }`, true, false},
		{"singleton set contains profile alias", `resource is Profile`, ` when { [Profile::"CI_READ"].contains(resource) }`, true, false},
		{"app id", `resource`, ` when { resource.appId == "123" }`, true, false},
		{"app id like", `resource`, ` when { resource.appId like "12*" }`, true, false},
		{"app id like all", `resource`, ` when { resource.appId like "*" }`, false, false},
		{"app id containsAny", `resource`, ` when { [resource.appId].containsAny(["123"]) }`, true, false},
		{"app id containsAny reversed", `resource`, ` when { ["123"].containsAny([resource.appId]) }`, true, false},
		{"credential attribute", `resource is Profile`, ` when { "github.a" == resource.credential }`, true, false},
		{"not a floor", `resource == Credential::"github.a"`, ` unless {context.decision == "automatic"}`, true, false},
		{"person floor", `resource == Credential::"github.a"`, ` unless {context.decision == "person"}`, true, true},
		{"judge floor", `resource`, ` unless {context.decision == "judge" || context.decision == "person"}`, false, true},
		{"extra unless", `resource`, ` unless {context.decision == "judge"} unless {context.decision == "person"}`, false, false},
		{"type-only scope", `resource is Profile`, "", false, false},
		{"unscoped", `resource`, "", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text := `forbid(principal, action == Action::"use", ` + tc.scope + `)` + tc.clauses + `;`
			p, err := ParsePolicy("test", text)
			if err != nil {
				t.Fatal(err)
			}
			name, ok, err := NamesOneApp(p, apps, profiles)
			if err != nil {
				t.Fatal(err)
			}
			if ok != tc.app || (ok && name != "github.a") || IsFloor(p) != tc.floor {
				t.Fatalf("NamesOneApp=(%q,%v), IsFloor=%v", name, ok, IsFloor(p))
			}
		})
	}
}

func TestResourceScopeRejectsEntitySets(t *testing.T) {
	if _, err := ParsePolicy("test", `forbid(principal, action == Action::"use", resource in [Credential::"github.a"]);`); err == nil {
		t.Fatal("accepted an entity set in a Cedar resource scope")
	}
}

func TestForbidRefusesUnknownProfile(t *testing.T) {
	apps := map[string]policyrev.CredentialAttributes{"github.a": {Kind: "github-app"}}
	for _, text := range []string{
		`forbid(principal, action == Action::"use", resource == Profile::"github.a.missing");`,
		`forbid(principal, action == Action::"use", resource is Profile) when { [Profile::"github.a.missing"].contains(resource) };`,
	} {
		p, err := ParsePolicy("test", text)
		if err != nil {
			t.Fatal(err)
		}
		if _, _, err := NamesOneApp(p, apps, nil); err == nil {
			t.Errorf("unknown profile was accepted: %s", text)
		}
	}
}
