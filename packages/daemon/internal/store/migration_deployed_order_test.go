package store

import (
	"archive/tar"
	"cmp"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"path/filepath"
	"slices"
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
	head, err := migrations.All()
	if err != nil {
		t.Fatalf("read embedded migrations: %v", err)
	}
	added, err := addedMigrationVersions(base, head)
	if err != nil {
		t.Fatal(err)
	}
	newest := base[len(base)-1].Version
	if len(head) > 0 {
		newest = max(newest, head[len(head)-1].Version)
	}
	t.Logf("change base holds %d migrations; this tree adds %d: %v", len(base), len(added), added)

	ctx := testwait.Context(t)
	store := emptyStore(t)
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

func addedMigrationVersions(base, head []migrations.Migration) ([]int, error) {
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

func TestAddedMigrationVersionsFollowChangeBase(t *testing.T) {
	t.Parallel()
	history := migrations.Migration{Version: 67, Name: "0067_phase_assignment.up.sql"}
	originalBase := migrations.Migration{Version: 20261226022227, Name: "20261226022227_start_plugin_contract_floor.up.sql"}
	newBase := migrations.Migration{Version: 20261226171120, Name: "20261226171120_base_advance.up.sql"}
	above := migrations.Migration{Version: 20261226171121, Name: "20261226171121_claims_launch_from.up.sql"}
	for _, tc := range []struct {
		name      string
		base      []migrations.Migration
		added     migrations.Migration
		want      []int
		wantError []string
	}{
		{
			name:      "launch migration below base",
			base:      []migrations.Migration{history, originalBase},
			added:     migrations.Migration{Version: 20261225083748, Name: "20261225083748_claims_launch_from.up.sql"},
			wantError: []string{"20261225083748_claims_launch_from.up.sql", "20261226022227", "date -u"},
		},
		{
			name:      "start fence below base",
			base:      []migrations.Migration{history, originalBase},
			added:     migrations.Migration{Version: 20261225083749, Name: "20261225083749_claims_start_fence.up.sql"},
			wantError: []string{"20261225083749_claims_start_fence.up.sql", "20261226022227", "date -u"},
		},
		{
			name:  "above original base",
			base:  []migrations.Migration{history, originalBase},
			added: above,
			want:  []int{20261226171121},
		},
		{
			name:  "above newer base after rebase",
			base:  []migrations.Migration{history, originalBase, newBase},
			added: above,
			want:  []int{20261226171121},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := append(slices.Clone(tc.base), tc.added)
			slices.SortFunc(head, func(a, b migrations.Migration) int { return cmp.Compare(a.Version, b.Version) })
			got, err := addedMigrationVersions(tc.base, head)
			if len(tc.wantError) == 0 {
				if err != nil || !slices.Equal(got, tc.want) {
					t.Fatalf("added versions = %v, error = %v, want %v", got, err, tc.want)
				}
				t.Logf("accepted added versions %v", got)
				return
			}
			if err == nil {
				t.Fatalf("accepted %s as an added migration, want refusal", tc.added.Name)
			}
			for _, text := range tc.wantError {
				if !strings.Contains(err.Error(), text) {
					t.Errorf("refusal %q is missing %q", err, text)
				}
			}
			t.Log(err)
		})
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
