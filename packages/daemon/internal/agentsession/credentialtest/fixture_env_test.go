package credentialtest

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
)

func TestCredentialFixtureOverrideReachesLauncher(t *testing.T) {
	const defaultPattern = `"([A-Z0-9_]+)": "\$\(rlocationpath :testdata/credential-fixtures\.json\)"`
	defaultKey := declaredKey(t, "../e2e/BUILD.bazel", defaultPattern)
	if mirror := declaredKey(t, "../auditcontrols/defs.bzl", defaultPattern); mirror != defaultKey {
		t.Fatalf("the audit mirror declares %s, but the service wrapper declares %s", mirror, defaultKey)
	}
	overrideKey := declaredKey(t, "../auditcontrols/BUILD.bazel", `data_override_env = "(LEGION_HARNESS_CREDENTIAL_FIXTURES[A-Z0-9_]*)"`)
	const clean = "_main/testdata/credential-fixtures.json"
	const patched = "/patched/credential-fixtures.json"
	for _, tc := range []struct{ name, override, want string }{
		{"patched fixture", patched, patched},
		{"clean fixture", "", clean},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// rules_itest's buildTestEnv appends the fixed service environment
			// after the inherited control export. Let Go's exec.Cmd do the same
			// duplicate-key handling before the child reads the two values.
			cmd := exec.CommandContext(t.Context(), "/bin/bash", "-c", `printf '%s\n%s' "${!1}" "${!2}"`, "fixture-env", overrideKey, defaultKey)
			cmd.Env = []string{overrideKey + "=" + tc.override, defaultKey + "=" + clean}
			out, err := cmd.Output()
			if err != nil {
				t.Fatal(err)
			}
			override, fallback, ok := strings.Cut(string(out), "\n")
			if !ok {
				t.Fatalf("service child did not report both inputs: %q", out)
			}
			t.Setenv(overrideKey, override)
			t.Setenv(defaultKey, fallback)
			if got := credentialFixtureSource(); got != tc.want {
				t.Errorf("fixture selected by the launcher: got %q, want %q (child override %q, default %q)", got, tc.want, override, fallback)
			}
		})
	}
}

func declaredKey(t *testing.T, path, pattern string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	matches := regexp.MustCompile(pattern).FindAllStringSubmatch(string(data), -1)
	if len(matches) != 1 {
		t.Fatalf("%s: expected one fixture environment declaration, got %d", path, len(matches))
	}
	return matches[0][1]
}
