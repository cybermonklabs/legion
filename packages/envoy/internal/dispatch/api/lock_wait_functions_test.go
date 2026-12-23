//go:build !race

// The test is static: it reads the store's migrations as text, so the race detector adds nothing
// to it.

package api

import (
	"cmp"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/lint/lockwaits"
	"github.com/sjawhar/envoy/testcheckout"
)

// serverMigrations is the text of every forward migration of the server under root
// (internal/dispatch/store/migrations/<version>_<name>.up.sql), in the order a runner applies
// them: by version, a number, as pgmigrate.Load orders them.
func serverMigrations(root string) ([]string, error) {
	dir := filepath.Join(root, "internal", "dispatch", "store", "migrations")
	paths, err := filepath.Glob(filepath.Join(dir, "*.up.sql"))
	if err != nil {
		return nil, err
	}
	if len(paths) == 0 {
		return nil, fmt.Errorf("%s holds no forward migration", dir)
	}
	versions := make(map[string]uint64, len(paths))
	for _, path := range paths {
		digits, _, _ := strings.Cut(filepath.Base(path), "_")
		version, err := strconv.ParseUint(digits, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("migration %s: its name starts with no version: %w", filepath.Base(path), err)
		}
		versions[path] = version
	}
	slices.SortFunc(paths, func(a, b string) int { return cmp.Compare(versions[a], versions[b]) })
	texts := make([]string, 0, len(paths))
	for _, path := range paths {
		text, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		texts = append(texts, string(text))
	}
	return texts, nil
}

// TestTheLockFunctionsAreTheLockWaitsAnalyzersList holds lockwaits.LockFunctions to the
// migrations. The code-rule analyzer lockwaits (internal/lint/lockwaits) holds every statement of
// the server whose only work is to take a lock that waits to the lock-wait helpers, and a select or
// a perform whose only work is to call a SQL function whose body does nothing but take such a lock
// is one, as store's lockPriorityMembersQuery's call of priority_members_lock is. The analyzer reads
// no file but its package's Go files, so it reads those functions from its list, which
// must be every SQL function the store's migrations define whose body, as the latest migration to
// define it leaves it, does that (lockwaits.LockFunctionsIn): a migration that adds such a
// function, or makes one take a lock alone or do more, fails here until the list says the same.
func TestTheLockFunctionsAreTheLockWaitsAnalyzersList(t *testing.T) {
	t.Parallel()
	migrations, err := serverMigrations(testcheckout.In(t, filepath.Join("..", "..", "..")))
	if err != nil {
		t.Fatal(err)
	}
	defined := lockwaits.LockFunctionsIn(migrations)
	if len(defined) == 0 {
		t.Fatalf("the %d migrations define no lock function, so this test could check nothing of the list", len(migrations))
	}
	listed := lockwaits.LockFunctions
	if slices.Equal(defined, listed) {
		t.Logf("the %d migrations define the lock functions %s", len(migrations), strings.Join(defined, ", "))
		return
	}
	var missing, stale []string
	for _, name := range defined {
		if !slices.Contains(listed, name) {
			missing = append(missing, name)
		}
	}
	for _, name := range listed {
		if !slices.Contains(defined, name) {
			stale = append(stale, name)
		}
	}
	t.Fatalf("lockwaits.LockFunctions is not the %d lock functions the migrations define (%s): add %q, remove %q, and keep the list sorted with each name once",
		len(defined), strings.Join(defined, ", "), missing, stale)
}
