//go:build !race

// The guard is static, as lock_wait_guard_test.go's is: it reads the module's source, so the race
// detector adds nothing to it.

package api

import (
	"fmt"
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

// TestTheLockWaitGuardSeesATableLockWithARuntimeNameASemicolonOrAStatementBeforeIt plants table
// locks that Postgres takes and that wait, each through tx.Exec in a new file: one whose table's
// name fmt.Sprintf fills at run time, with no TABLE word (the scan reads the name as the gap
// literalText leaves), one with no TABLE word and no mode that a semicolon ends (no English text
// reads so), and one after a statement in the same text that is not a select or a perform. It
// requires the lock-wait inventory to name each, as it names the same lock spelled with a literal
// name and a mode (TestTheLockWaitGuardSeesATableLockSpelledWithoutTable).
func TestTheLockWaitGuardSeesATableLockWithARuntimeNameASemicolonOrAStatementBeforeIt(t *testing.T) {
	t.Parallel()
	sources := moduleSources(t)
	constants, err := stringConstants(sources)
	if err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`fmt.Sprintf("lock %s in exclusive mode", table)`,
		`fmt.Sprintf("LOCK ONLY %s IN SHARE ROW EXCLUSIVE MODE", table)`,
		"`lock issues;`",
		"`set local statement_timeout = 0; lock table issues in share mode`",
	} {
		text := fmt.Sprintf("package api\n\nimport (\n\t\"context\"\n\t\"fmt\"\n\n\t\"github.com/jackc/pgx/v5\"\n)\n\nvar _ = fmt.Sprintf\n\n"+
			"func plantedRuntimeTableLock(ctx context.Context, tx pgx.Tx, table string) error {\n\t_, err := tx.Exec(ctx, %s)\n\treturn err\n}\n", statement)
		planted := append(slices.Clone(sources), parsedSource(t, moduleRoot+"/internal/dispatch/api/planted_lock.go", text))
		problems := takeLockWaitInventory(planted, constants).problems
		if !slices.ContainsFunc(problems, func(problem string) bool {
			return strings.Contains(problem, "internal/dispatch/api/planted_lock.go plantedRuntimeTableLock takes a lock that waits")
		}) {
			t.Errorf("with tx.Exec(ctx, %s) planted, the inventory reports no problem naming it; it reports:\n\t%s", statement, strings.Join(problems, "\n\t"))
		}
	}
}
