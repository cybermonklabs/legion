package store

import (
	"archive/tar"
	"cmp"
	"errors"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestADatabaseMainMigratedTakesThisBranchsMigrationsLast(t *testing.T) {
	t.Parallel()
	base := daemonChangeBaseMigrations(t)
	ctx := testwait.Context(t)
	store := emptyStore(t)
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	known := make(map[int]bool, len(base))
	newest := 0
	for _, migration := range base {
		known[migration.Version] = true
		newest = max(newest, migration.Version)
	}
	var added []int
	for _, migration := range head {
		newest = max(newest, migration.Version)
		if !known[migration.Version] {
			added = append(added, migration.Version)
		}
	}
	t.Logf("change base holds %d migrations; this tree adds %d: %v", len(base), len(added), added)

	if applied, err := store.migrate(ctx, base); err != nil || applied != len(base) {
		t.Fatalf("apply the change base to an empty database: applied %d of %d, error %v", applied, len(base), err)
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != len(added) {
		t.Fatalf("upgrade after the change base: applied %d, want %d (%v), error %v", applied, len(added), added, err)
	}
	for _, version := range added {
		var count int
		if err := store.Pool().QueryRow(ctx, `select count(*) from schema_version where version = $1`, version).Scan(&count); err != nil || count != 1 {
			t.Errorf("upgrade recorded migration %d %d times, want once, error %v", version, count, err)
		}
	}
	if got, err := store.SchemaVersion(ctx); err != nil || got != newest {
		t.Errorf("schema version after upgrade = %d, want %d, error %v", got, newest, err)
	}
}

func daemonChangeBaseMigrations(t *testing.T) []migrations.Migration {
	t.Helper()
	rel := filepath.FromSlash(os.Getenv("DAEMON_MIGRATION_BASE_STATE"))
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case rel == "":
		testdb.SkipOutsideCI(t, "DAEMON_MIGRATION_BASE_STATE is unset; run Bazel with LEGION_BASE_SHA naming the comparison base")
	case !filepath.IsLocal(rel) || root == "":
		t.Fatalf("DAEMON_MIGRATION_BASE_STATE must name a relative path in the test runfiles, got %q", rel)
	}
	stateFile := filepath.Join(root, rel)
	state, err := os.ReadFile(stateFile)
	if err != nil {
		t.Fatalf("read daemon migration base state: %v", err)
	}
	switch state := strings.TrimSpace(string(state)); state {
	case "base":
	case "none", "unset":
		testdb.SkipOutsideCI(t, "daemon migration base state is %s; run Bazel with LEGION_BASE_SHA naming the comparison base", state)
	default:
		t.Fatalf("unknown daemon migration base state %q", state)
	}
	archive, err := os.Open(filepath.Join(filepath.Dir(stateFile), "files.tar"))
	if err != nil {
		t.Fatalf("open daemon migration base archive: %v", err)
	}
	defer archive.Close()
	const prefix = "packages/daemon/internal/store/migrations/"
	r := tar.NewReader(archive)
	files := fstest.MapFS{}
	for {
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			t.Fatalf("read daemon migration base archive: %v", err)
		}
		name, match := strings.CutPrefix(path.Clean(h.Name), prefix)
		if !match || h.Typeflag != tar.TypeReg || strings.Contains(name, "/") || !strings.HasSuffix(name, ".up.sql") {
			continue
		}
		if _, exists := files[name]; exists {
			t.Fatalf("daemon migration base repeats %s", name)
		}
		data, err := io.ReadAll(r)
		if err != nil {
			t.Fatalf("read daemon base migration %s: %v", name, err)
		}
		files[name] = &fstest.MapFile{Data: data}
	}
	base, err := migrations.Load(files)
	if err != nil || len(base) == 0 {
		t.Fatalf("load daemon change base migrations: %d migrations, error %v", len(base), err)
	}
	return base
}
