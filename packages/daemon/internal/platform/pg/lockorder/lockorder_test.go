package lockorder

import (
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testcheckout"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const (
	model                = "tests/models/lock-order/lock_order.qnt"
	registry             = "internal/platform/pg/locks.go"
	sessionLogMigrations = "internal/agentsession/sessionlog/migrations/*.up.sql"
)

// inSQL names the class of each advisory lock that SQL outside the registry takes, by the first
// argument of the call.
var inSQL = map[string]string{
	"1208003":                      "tree",
	"1208004":                      "barrier",
	"1208005":                      "pull_request",
	"legion.daemon:":               "daemon",
	"legion.selected_claims.owner": "selected_claims.owner",
	"legion.apply_fact":            globalLock,
	"legion.kept_approvals":        "kept_approvals",
}

// globalLock has no place in the model's order: the model plants it as the fault
// exclusive-takes-a-global-lock.
const globalLock = "apply_fact"

// notInRegistry are the model's names that no advisory lock class has: the lock of admission is one
// key of the engine's class, and a row is no advisory lock.
var notInRegistry = []string{"admission", "outbox row"}

var (
	advisoryLock = regexp.MustCompile(`(?i)pg_(?:try_)?advisory_(?:xact_)?lock(?:_shared)?\s*\(\s*(?:hashtext(?:extended)?\s*\()?\s*'?([^',)]*)`)
	waitedFor    = regexp.MustCompile(`(?s)pure val LOCK_ORDER: List\[str\] = List\((.*?)\)`)
	neverWaited  = regexp.MustCompile(`(?s)pure val NEVER_WAITED_FOR: Set\[str\] = Set\((.*?)\)`)
	quoted       = regexp.MustCompile(`"([^"]+)"`)
)

func TestEveryAdvisoryLockClassHasAPlaceInTheLockOrderModel(t *testing.T) {
	t.Parallel()
	root := testcheckout.RepositoryRoot(t)
	placed := placedClasses(t, filepath.Join(root, model))
	known := map[string]bool{}
	for _, key := range pg.Keys() {
		known[key.Name()] = true
	}
	for argument, places := range locksInSQL(t, filepath.Join(root, "packages/daemon")) {
		class, ok := inSQL[argument]
		if !ok {
			t.Errorf("an advisory lock on %q, at %s, has no class in inSQL: name it there and give it a place in %s",
				argument, strings.Join(places, " and "), model)
			continue
		}
		known[class] = true
	}
	for _, class := range slices.Sorted(maps.Keys(known)) {
		if class != globalLock && !slices.Contains(placed, class) {
			t.Errorf("the advisory lock class %q has no place in %s: put it in LOCK_ORDER where a transaction asks for it, "+
				"or in NEVER_WAITED_FOR", class, model)
		}
	}
	for _, class := range placed {
		if !known[class] && !slices.Contains(notInRegistry, class) {
			t.Errorf("%s names the class %q, which no advisory lock of the daemon has", model, class)
		}
	}
}

func placedClasses(t *testing.T, name string) []string {
	t.Helper()
	text, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	var placed []string
	for _, list := range []*regexp.Regexp{waitedFor, neverWaited} {
		found := list.FindSubmatch(text)
		if found == nil {
			t.Fatalf("%s holds no list that matches %s", model, list)
		}
		for _, class := range quoted.FindAllSubmatch(found[1], -1) {
			if slices.Contains(placed, string(class[1])) {
				t.Errorf("%s places the class %q twice", model, class[1])
			}
			placed = append(placed, string(class[1]))
		}
	}
	return placed
}

// locksInSQL finds the advisory locks that the daemon's Go files and migrations take, apart from the
// registry's own statements, by the first argument of each call.
func locksInSQL(t *testing.T, root string) map[string][]string {
	t.Helper()
	found := map[string][]string{}
	add := func(place, text string) {
		for _, call := range advisoryLock.FindAllStringSubmatch(text, -1) {
			argument := strings.TrimSpace(call[1])
			if !slices.Contains(found[argument], place) {
				found[argument] = append(found[argument], place)
			}
		}
	}
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		add("migration "+migration.Name, migration.SQL)
	}
	logged, err := filepath.Glob(filepath.Join(root, sessionLogMigrations))
	if err != nil || len(logged) == 0 {
		t.Fatalf("find the migrations %s: %d, %v", sessionLogMigrations, len(logged), err)
	}
	for _, name := range logged {
		text, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		add("migration "+filepath.Base(name), string(text))
	}
	if err := filepath.WalkDir(root, func(name string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() && entry.Name() == "testdata" {
			return fs.SkipDir
		}
		place, err := filepath.Rel(root, name)
		if err != nil {
			return err
		}
		place = filepath.ToSlash(place)
		if entry.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || place == registry {
			return nil
		}
		text, err := os.ReadFile(name)
		if err != nil {
			return err
		}
		add(place, string(text))
		return nil
	}); err != nil {
		t.Fatalf("read the daemon's source: %v", err)
	}
	return found
}
