package main

import (
	"bufio"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Maintenance and advisory-registry controls have a complete literal inventory,
// with no placeholder or seeded no-op rows. Each lists every property it must fail.
var requiredMaintenanceControls = map[string]struct {
	check string
	fail  []string
}{
	"maintenance-hold-old-boot-lock.patch":             {"c-maintenance-prerequisite", []string{"old-boot-during-index", "old-boot-lock-observations"}},
	"maintenance-serving-boot-builds-concurrent.patch": {"c-maintenance-prerequisite", []string{"serving-boot-skips-concurrent"}},
	"maintenance-record-before-concurrent-build.patch": {"c-maintenance-prerequisite", []string{"failed-concurrent-unrecorded"}},
	"maintenance-work-pool-hook.patch":                 {"c-maintenance-prerequisite", []string{"work-pool-capacity-auth"}},
	"maintenance-work-pool-fallback.patch":             {"c-maintenance-prerequisite", []string{"work-pool-capacity-auth"}},
	"maintenance-work-pool-token-reuse.patch":          {"c-maintenance-prerequisite", []string{"work-pool-token-redial"}},
	"maintenance-proceed-without-class.patch":          {"c-maintenance-prerequisite", []string{"migration-runner-exclusion"}},
	"maintenance-blocking-runner-hold.patch":           {"c-maintenance-prerequisite", []string{"migration-runner-idle"}},
	"maintenance-return-uncertain-backend.patch":       {"c-maintenance-prerequisite", []string{"migration-runner-backend-disposal"}},
	"maintenance-closed-set-boot-without-key.patch":    {"c-maintenance-prerequisite", []string{"closed-set-boot-lock"}},
	"maintenance-closed-set-without-recheck.patch":     {"c-maintenance-prerequisite", []string{"closed-set-recheck"}},
	"maintenance-explicit-without-mixed-key.patch":     {"c-maintenance-prerequisite", []string{"closed-set-builder-exclusion"}},
	"maintenance-mixed-key-unrelated-build.patch":      {"c-maintenance-prerequisite", []string{"old-boot-progress-unrelated-build"}},
	"maintenance-blocking-mixed-hold.patch":            {"c-maintenance-prerequisite", []string{"closed-set-idle-retry"}},
	"maintenance-boot-keeps-mixed-key.patch":           {"c-maintenance-prerequisite", []string{"closed-set-boot-release"}},
	"maintenance-serving-boot-always-loads.patch":      {"c-maintenance-prerequisite", []string{"closed-set-boot-release"}},
	"maintenance-serving-boot-never-loads.patch":       {"c-maintenance-prerequisite", []string{"closed-set-boot-lock"}},
	"maintenance-mixed-before-runner-class.patch":      {"c-maintenance-prerequisite", []string{"runner-lock-order"}},
	"maintenance-mixed-key-uncertain-unlock.patch":     {"c-maintenance-prerequisite", []string{"migration-runner-backend-disposal"}},
	"registry-change-serving-key.patch":                {"c-ci-multiprocess", []string{"cross-release-lock-exclusion"}},
	"registry-blocking-try-hold.patch":                 {"c-ci-multiprocess", []string{"advisory-try-hold-bounded"}},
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
		if len(checks) != 1 || checks[0] != want.check || !slices.Equal(fail, want.fail) || len(pass) != 0 || !diff {
			t.Errorf("%s: check=%v must_fail=%v must_pass=%v real_diff=%t; want %s/%v", name, checks, fail, pass, diff, want.check, want.fail)
		}
		seen[name] = true
	}
	for name := range requiredMaintenanceControls {
		if !seen[name] {
			t.Errorf("missing required causal control %s", name)
		}
	}
}
