//go:build !race

// The guard is static, as lock_wait_guard_test.go's is: it reads the module's source, so the race
// detector adds nothing to it.

package api

import (
	"slices"
	"strings"
	"testing"
)

// TestTheLockWaitGuardSeesATableLockSpelledWithoutTable plants a table lock spelled as Postgres
// also takes it, with no TABLE word (LOCK [ TABLE ] [ ONLY ] name [ IN lockmode MODE ]), and
// requires the lock-wait inventory to name it, as it names the same lock spelled `lock table`
// (TestTheLockWaitGuardSeesAPlantedLock): the statement's only work is to take a lock that waits.
func TestTheLockWaitGuardSeesATableLockSpelledWithoutTable(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`lock issue_facts_cursor in share row exclusive mode`,
		`lock only issue_facts_cursor in access exclusive mode`,
	} {
		problems := takeLockWaitInventory(withPlantedFile(t, sources, "plantedBareTableLock", statement), constants).problems
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.Contains(problem, "internal/dispatch/api/planted_lock.go plantedBareTableLock takes a lock that waits") && strings.Contains(problem, statement)
		}) {
			t.Errorf("with %q planted through tx.Exec, the inventory reports no problem naming it; it reports:\n\t%s", statement, strings.Join(problems, "\n\t"))
		}
	}
}
