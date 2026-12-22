package cedarpolicy

import "testing"

var invalidPolicies = []string{
	`permit(principal, action == Action::"use", resource) when {resource.nosuch};`,
	`permit(principal == Nosuch::"x", action == Action::"use", resource);`,
	`permit(principal, action == Action::"use", resource) when {context.target.repository in GitHubAccount::"acme"};`,
}

func TestStrictPolicyValidation(t *testing.T) {
	for _, text := range invalidPolicies {
		if _, err := ParsePolicy("fault", text); err == nil {
			t.Errorf("accepted %s", text)
		}
	}
	for _, text := range []string{
		`forbid(principal, action == Action::"use", resource in Credential::"APP") unless {context.decision == "person"};`,
		`@maxGrant("3600s") permit(principal, action == Action::"use", resource) when {!context.session && context.lifetime <= duration("3600s")};`,
	} {
		if _, err := ParsePolicy("valid", text); err != nil {
			t.Errorf("rejected %s: %v", text, err)
		}
	}
}

func TestValidationRemovedLetsFaultsThrough(t *testing.T) {
	for _, text := range invalidPolicies {
		if _, err := parsePolicy("fault", text, nil); err != nil {
			t.Errorf("syntax alone rejected %s: %v", text, err)
		}
	}
}

func TestMixedEntitySetRefused(t *testing.T) {
	mixed := `permit(principal, action == Action::"use", resource) when {principal in [Person::"a@example.com", Group::"g@example.com"]};`
	separate := `permit(principal, action == Action::"use", resource) when {principal in [Person::"a@example.com"] || principal in [Group::"g@example.com"]};`
	if _, err := ParsePolicy("mixed", mixed); err == nil {
		t.Error("accepted a mixed entity set")
	}
	if _, err := ParsePolicy("separate", separate); err != nil {
		t.Fatal(err)
	}
}

func TestEmptySetRefused(t *testing.T) {
	if _, err := ParsePolicy("empty", `permit(principal, action == Action::"use", resource) when {principal in []};`); err == nil {
		t.Error("accepted an empty set")
	}
}

func TestIDsOfProductionNames(t *testing.T) {
	const text = `permit(principal, action == Action::"use", resource);`
	for _, id := range []string{"converted/LEGION_IMPLEMENT_APP/use/LEGION_IMPLEMENT_APP", "converted/GITHUB_APP_SJAWHAR/app-field", "converted/github.legion/select/github.legion.read"} {
		if _, err := ParsePolicy(id, text); err != nil {
			t.Errorf("rejected %q: %v", id, err)
		}
	}
	for _, id := range []string{"converted/a b", "/x"} {
		if _, err := ParsePolicy(id, text); err == nil {
			t.Errorf("accepted %q", id)
		}
	}
	if _, err := ParsePolicy("assigned", `@id("spoofed") `+text); err == nil {
		t.Error("accepted a policy-supplied ID")
	}
}

func TestAnnotationConditions(t *testing.T) {
	for _, tc := range []struct {
		annotations, condition string
		valid                  bool
	}{
		{`@judgeSeconds("60")`, `context.decision == "judge" && context.lifetime <= duration("60s")`, true},
		{``, `context.decision == "judge" && context.lifetime <= duration("60s")`, false},
		{`@judgeSeconds("59")`, `context.decision == "judge" && context.lifetime <= duration("60s")`, false},
		{`@judgeSeconds("901")`, `context.decision == "judge" && context.lifetime <= duration("901s")`, false},
		{`@judgeSeconds("60")`, `context.decision == "judge" && context.lifetime <= duration("60s") && context.lifetime <= duration("60s")`, false},
		{`@maxGrant("60s")`, `context.lifetime <= duration("60s")`, false},
		{`@maxGrant("60s")`, `!context.session && context.lifetime <= duration("60s")`, true},
		{``, `!context.session && context.lifetime <= duration("60s")`, false},
		{`@judgeSeconds("90") @maxGrant("60s")`, `context.decision == "judge" && context.lifetime <= duration("90s") && (!context.session && context.lifetime <= duration("60s"))`, true},
		{``, `context.lifetime <= duration("60s")`, false},
		{`@maxGrant("60s")`, `context.lifetime <= duration("30s") || context.decision == "person"`, false},
		{`@githubPermissions("contents:read,pull_requests:write") @note("Read and update pulls")`, `true`, true},
		{`@githubPermissions("pull_requests:write,contents:read")`, `true`, false},
		{`@githubPermissions("not_a_permission:read")`, `true`, false},
		{`@githubPermissions("contents:delete")`, `true`, false},
		{`@extra("x")`, `true`, false},
	} {
		text := tc.annotations + ` permit(principal, action == Action::"use", resource) when {` + tc.condition + `};`
		p, err := ParsePolicy("test", text)
		if err != nil {
			t.Fatalf("parse %s: %v", text, err)
		}
		if err := CheckAnnotations(p); (err == nil) != tc.valid {
			t.Errorf("CheckAnnotations(%s) = %v; valid=%v", text, err, tc.valid)
		}
	}
}
