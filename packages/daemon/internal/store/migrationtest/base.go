package migrationtest

import (
	"archive/tar"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
)

// LoadBase reads the daemon migrations from CI's change-base snapshot in version order.
func LoadBase(t *testing.T) []migrations.Migration {
	t.Helper()
	rel := filepath.FromSlash(os.Getenv("DAEMON_MIGRATION_BASE_STATE"))
	root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
	switch {
	case rel == "":
		missingBase(t, "DAEMON_MIGRATION_BASE_STATE is unset")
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
		missingBase(t, "daemon migration base state is "+state)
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

func missingBase(t *testing.T, reason string) {
	t.Helper()
	const hint = "Run Bazel with LEGION_BASE_SHA naming the comparison base."
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		t.Fatalf("%s. %s", reason, hint)
	}
	t.Skipf("%s. %s", reason, hint)
}

// AddedVersions lists the new migrations in head. They must follow base so that fresh databases
// apply them in the same order as databases that already applied the base's migrations.
func AddedVersions(base, head []migrations.Migration) ([]int, error) {
	baseMax := base[len(base)-1].Version
	known := make(map[int]bool, len(base))
	for _, migration := range base {
		known[migration.Version] = true
	}
	var added []int
	for _, migration := range head {
		if known[migration.Version] {
			continue
		}
		if migration.Version <= baseMax {
			return nil, fmt.Errorf("%s has migration stamp %d. It must sort above the base's highest stamp %d. Read the UTC clock again with date -u +%%Y%%m%%d%%H%%M%%S and rename the file", migration.Name, migration.Version, baseMax)
		}
		added = append(added, migration.Version)
	}
	return added, nil
}
