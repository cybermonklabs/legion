package main

//ci:reads packages/envoy/scripts/testdata/audit-mutants/*.patch TestEveryRequiredAuditControlIsDeclared compares the supporting release's literal complete inventory with every actual patch header

import (
	"bufio"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// This supporting release delivers maintenance and R8, not the expansion's
// undelivered scenarios. Its inventory has no placeholder or seeded no-op rows.
var requiredMaintenanceControls = map[string]struct{ check, fail string }{
	"maintenance-hold-old-boot-lock.patch":       {"c-maintenance-prerequisite", "old-boot-during-index"},
	"maintenance-work-pool-hook.patch":           {"c-maintenance-prerequisite", "work-pool-capacity-auth"},
	"maintenance-work-pool-fallback.patch":       {"c-maintenance-prerequisite", "work-pool-capacity-auth"},
	"maintenance-proceed-without-class.patch":    {"c-maintenance-prerequisite", "migration-runner-exclusion"},
	"maintenance-blocking-runner-hold.patch":     {"c-maintenance-prerequisite", "migration-runner-idle"},
	"maintenance-return-uncertain-backend.patch": {"c-maintenance-prerequisite", "migration-runner-backend-disposal"},
	"registry-change-serving-key.patch":          {"c-ci-multiprocess", "cross-release-lock-exclusion"},
	"registry-blocking-try-hold.patch":           {"c-ci-multiprocess", "advisory-try-hold-bounded"},
}

func TestEveryRequiredAuditControlIsDeclared(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob(filepath.Join("..", "..", "scripts", "testdata", "audit-mutants", "*.patch"))
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, path := range files {
		name := filepath.Base(path)
		want, ok := requiredMaintenanceControls[name]
		if !ok {
			t.Errorf("unexpected control %s", name)
			continue
		}
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		scanner := bufio.NewScanner(file)
		var checks, fail, pass []string
		diff := false
		for scanner.Scan() {
			line := scanner.Text()
			switch {
			case strings.HasPrefix(line, "# check: "):
				checks = append(checks, strings.TrimPrefix(line, "# check: "))
			case strings.HasPrefix(line, "# must fail: "):
				fail = append(fail, strings.TrimPrefix(line, "# must fail: "))
			case strings.HasPrefix(line, "# must pass: "):
				pass = append(pass, strings.TrimPrefix(line, "# must pass: "))
			case strings.HasPrefix(line, "--- a/packages/envoy/"):
				diff = true
			}
		}
		if err := scanner.Err(); err != nil {
			t.Error(err)
		}
		file.Close()
		if len(checks) != 1 || checks[0] != want.check || len(fail) != 1 || fail[0] != want.fail || len(pass) != 0 || !diff {
			t.Errorf("%s: check=%v must_fail=%v must_pass=%v real_diff=%t; want %s/%s", name, checks, fail, pass, diff, want.check, want.fail)
		}
		seen[name] = true
	}
	for name := range requiredMaintenanceControls {
		if !seen[name] {
			t.Errorf("missing required causal control %s", name)
		}
	}
}
