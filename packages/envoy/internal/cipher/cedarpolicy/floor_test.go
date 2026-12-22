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
		{"credential condition", `resource`, ` when { resource == Credential::"github.a" }`, true, false},
		{"profile scope", `resource == Profile::"github.a.read"`, "", true, false},
		{"authored profile alias", `resource == Profile::"CI_READ"`, "", true, false},
		{"app id", `resource`, ` when { resource.appId == "123" }`, true, false},
		{"credential attribute", `resource is Profile`, ` when { "github.a" == resource.credential }`, true, false},
		{"not a floor", `resource == Credential::"github.a"`, ` unless {context.decision == "automatic"}`, true, false},
		{"person floor", `resource == Credential::"github.a"`, ` unless {context.decision == "person"}`, true, true},
		{"judge floor", `resource`, ` unless {context.decision == "judge" || context.decision == "person"}`, false, true},
		{"extra unless", `resource`, ` unless {context.decision == "judge"} unless {context.decision == "person"}`, false, false},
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

func TestForbidRefusesUnknownProfile(t *testing.T) {
	p, err := ParsePolicy("test", `forbid(principal, action == Action::"use", resource == Profile::"github.a.missing");`)
	if err != nil {
		t.Fatal(err)
	}
	apps := map[string]policyrev.CredentialAttributes{"github.a": {Kind: "github-app"}}
	if _, _, err := NamesOneApp(p, apps, nil); err == nil {
		t.Fatal("unknown profile was accepted")
	}
}
