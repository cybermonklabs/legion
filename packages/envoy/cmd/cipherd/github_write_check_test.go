package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/proxy"
)

func TestGitHubWriteCheckerRunsBothLegionChecks(t *testing.T) {
	for _, mode := range []struct {
		name, payload, manifest, wantRuns string
		allowed, unavailable              bool
	}{
		{"clean", "fixture-clean", strings.Repeat("a", 64), "text\ncredentials\n", true, false},
		{"private name", "fixture-private", strings.Repeat("a", 64), "text\n", false, false},
		{"credential", "fixture-credential", strings.Repeat("a", 64), "text\ncredentials\n", false, false},
		{"cannot run", "fixture-error", strings.Repeat("a", 64), "text\n", false, true},
		{"no manifest pin", "fixture-clean", "", "", false, true},
	} {
		t.Run(mode.name, func(t *testing.T) {
			dir := t.TempDir()
			legion := filepath.Join(dir, "legion")
			checker := filepath.Join(dir, "public-leak-check.sh")
			rules := filepath.Join(dir, "rules.toml")
			// The executable stands in for the installed Legion binary, not for
			// the proxy. Assert the two invocations, stdin and the limited environment.
			if err := os.WriteFile(legion, []byte(`#!/bin/sh
set -eu
[ "$1" = leak-check ] && [ "$3" = 'GitHub API write' ] || exit 2
[ "${BROKER_FIXTURE_CREDENTIAL-unset}" = unset ] || exit 2
[ "$PUBLIC_LEAK_CHECK" = "${LEGION_PRIVATE_NAME_RULES_FILE%/*}/public-leak-check.sh" ] || exit 2
[ "${#LEGION_LEAK_CHECKER_MANIFEST_SHA256}" -eq 64 ] || exit 2
printf '%s\n' "$2" >> "$LEGION_PRIVATE_NAME_RULES_FILE.runs"
case "$2:$(cat)" in
  text:fixture-private|credentials:fixture-credential) printf '%s\n' fixture-secret >&2; exit 3 ;;
  text:fixture-error) printf '%s\n' fixture-secret >&2; exit 2 ;;
  text:fixture-clean|credentials:fixture-clean|text:fixture-credential) exit 0 ;;
  *) exit 2 ;;
esac
`), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("BROKER_GITHUB_WRITE_CHECK_LEGION", legion)
			t.Setenv("PUBLIC_LEAK_CHECK", checker)
			t.Setenv("LEGION_LEAK_CHECKER_MANIFEST_SHA256", mode.manifest)
			t.Setenv("LEGION_PRIVATE_NAME_RULES_FILE", rules)
			t.Setenv("BROKER_FIXTURE_CREDENTIAL", "fixture-secret")
			check := githubWriteChecker()
			if mode.manifest == "" {
				if check != nil {
					t.Fatal("checker accepted a deployment without a manifest pin")
				}
				return
			}
			if check == nil {
				t.Fatal("checker was not configured from the supplied paths and pin")
			}
			allowed, err := check(t.Context(), proxy.GitHubWrite{Text: mode.payload})
			if allowed != mode.allowed || (err != nil) != mode.unavailable {
				t.Errorf("checker returned (%t, %v); want allowed=%t and unavailable=%t", allowed, err, mode.allowed, mode.unavailable)
			}
			if err != nil && strings.Contains(err.Error(), "fixture-secret") {
				t.Error("checker error included subprocess output")
			}
			runs, err := os.ReadFile(rules + ".runs")
			if err != nil || string(runs) != mode.wantRuns {
				t.Errorf("checker ran %q (%v); want %q", runs, err, mode.wantRuns)
			}
		})
	}
}
