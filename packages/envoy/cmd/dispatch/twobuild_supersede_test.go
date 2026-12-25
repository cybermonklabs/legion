//go:build twobuild

package main

import (
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const supersedeReleaseL = "20991231235957_twobuild_superseded.up.sql"

const supersedeReleaseN = "20991231235958_twobuild_superseder.up.sql"

func supersedeReleaseExecutable(t *testing.T, pair supersedeServerSet) twoBuildExecutable {
	t.Helper()
	if _, declared := os.LookupEnv("ENVOY_TEST_BINARIES"); !declared {
		t.Fatal("the supersede release proof requires its Bazel-built envoy-dispatch-supersede in ENVOY_TEST_BINARIES")
	}
	binary := unstampedTwoBuildExecutable(t, "supersede-release")
	binary.path = cmdtest.Build(t, "envoy-dispatch-supersede", serverTag)
	for _, migration := range []pgmigrate.Migration{pair.old, pair.new} {
		data, err := os.ReadFile(filepath.Join(filepath.Dir(binary.path), migration.Name))
		if err != nil || string(data) != migration.SQL {
			t.Fatalf("declared supersede executable's %s differs from the runtime pair (%v):\n%s", migration.Name, err, data)
		}
	}
	return binary
}

func supersedePreviousAPI(t *testing.T, process *dispatchProcess, key, name string) {
	t.Helper()
	process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK)
	process.createProject(t, key, name)
	if body := process.call(t, http.MethodGet, "/api/v1/projects", "", http.StatusOK); !strings.Contains(string(body), name) {
		t.Fatalf("previous release did not read its API write %q: %s", name, body)
	}
}

func TestThePreviousReleaseServesAfterASupersedingMigration(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	pair := supersedeSet(t, "supersede-release", supersedeReleaseL, supersedeReleaseN)
	head := supersedeReleaseExecutable(t, pair)
	for _, applied := range []bool{false, true} {
		name := "skipped L"
		if applied {
			name = "applied L"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := storetest.OpenBuilt(t, soloMigrationTemplate(t, previous.executable()))
			dsn := databaseURLOf(t, db)
			old := previous.executable().start(t, dsn, dispatchOptions{WebDist: previous.path("web")})
			waitTwoBuildHealthy(t, old)
			supersedePreviousAPI(t, old, "BEFORE", "Written before the supersede")
			stop(t, old)
			if applied {
				withoutNew := maps.Clone(pair.files)
				delete(withoutNew, pair.new.Name)
				if _, err := db.MigrateVersions(testwait.Context(t), withoutNew, nil); err != nil {
					t.Fatalf("apply L before N: %v", err)
				}
			}

			page := lanePage(t)
			requireLaneMigrate(t, db, page, startLaneMigrate(t, head, dsn, page))
			requireSupersedeRecord(t, db, pair, !applied)
			if exists := migrateRead[bool](t, db, `select to_regclass('public.twobuild_superseded') is not null`); exists != applied {
				t.Fatalf("after this tree's migrate, L's table exists = %t, want %t", exists, applied)
			}
			before := supersedeVersions(t, db)

			old = previous.executable().start(t, dsn, dispatchOptions{WebDist: previous.path("web")})
			waitTwoBuildHealthy(t, old)
			supersedePreviousAPI(t, old, "AFTER", "Written after the supersede")
			stop(t, old)
			requireSupersedeVersions(t, db, before, "the previous release's boot and API read and write")

			current := head.start(t, dsn, dispatchOptions{WebDist: page})
			waitTwoBuildHealthy(t, current)
			stop(t, current)
			requireSupersedeVersions(t, db, before, "this tree's second boot")
			t.Logf("previous release %s served before and after this tree migrated the pair (%s); its boot, its API read and write, and this tree's second boot left every version row unchanged", previous.commit, name)
		})
	}
}

func TestThePreviousReleaseRefusesAVersionRecordedAsSkipped(t *testing.T) {
	t.Parallel()
	previous := openPreviousBuild(t)
	db := storetest.OpenBuilt(t, soloMigrationTemplate(t, previous.executable()))
	dsn := databaseURLOf(t, db)
	options := dispatchOptions{WebDist: previous.path("web")}
	old := previous.executable().start(t, dsn, options)
	waitTwoBuildHealthy(t, old)
	stop(t, old)
	set, err := store.EmbeddedMigrations()
	if err != nil {
		t.Fatal(err)
	}
	at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == editedMigration })
	if at < 0 {
		t.Fatalf("head holds no %s", editedMigration)
	}
	landed := set[at]
	if name := migrateRead[string](t, db, `select name from schema_migrations where version = $1`, landed.Version); name != landed.RecordedIdentity().Name {
		t.Fatalf("the real previous release does not hold %s: recorded %s", landed.Name, name)
	}
	const next = "20991231235959_previous_held_superseder.up.sql"
	files := fstest.MapFS{
		landed.Name: {Data: []byte(landed.SQL)},
		next:        {Data: []byte("-- pgmigrate:supersedes " + landed.Identity().String() + "\ncreate table previous_held_superseder (value text);\n")},
	}
	migrateSQL(t, db, `delete from schema_migrations where version = $1`, landed.Version)
	if _, err := db.MigrateVersions(testwait.Context(t), files, nil); err != nil {
		t.Fatalf("record previous release's held version as skipped: %v", err)
	}
	before := supersedeVersions(t, db)
	refused := previous.executable().start(t, dsn, options)
	testwait.Until(t, "the previous release to refuse a skipped version it holds", func() (string, bool) {
		select {
		case <-refused.Exited:
			return refused.Output.String(), true
		default:
		}
		output := refused.Output.String()
		if strings.Contains(output, refused.listeningLine()) {
			t.Fatalf("the previous release started serving a skipped version it holds:\n%s", output)
		}
		return output, false
	})
	if code := refused.Cmd.ProcessState.ExitCode(); code != 1 || !strings.Contains(refused.Output.String(), landed.RecordedIdentity().Name) {
		t.Fatalf("previous release exited %d, want refusal naming %s:\n%s", code, landed.RecordedIdentity().Name, refused.Output)
	}
	requireSupersedeVersions(t, db, before, "previous release's refused boot")
	t.Logf("real previous release %s refused skipped %s", previous.commit, landed.Name)
}
