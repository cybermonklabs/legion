package main

import (
	"encoding/json"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testwait"
)

const supersedeSettingsL = "20261222194901_new_issue_settings.up.sql"

const supersedeSettingsN = "20991231235958_supersede_settings.up.sql"

type supersedeServerSet struct {
	files fstest.MapFS
	old   pgmigrate.Migration
	new   pgmigrate.Migration
}

func supersedeSet(t *testing.T, fixture, oldName, newName string) supersedeServerSet {
	t.Helper()
	files := fstest.MapFS{}
	entries, err := fs.ReadDir(store.Migrations(), "migrations")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := fs.ReadFile(store.Migrations(), "migrations/"+entry.Name())
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = &fstest.MapFile{Data: data}
	}
	set, err := pgmigrate.LoadBuilt(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	for _, landed := range set {
		if landed.Name != oldName {
			continue
		}
		for _, migration := range set {
			if migration.Baseline != nil && slices.ContainsFunc(migration.Baseline.Covers, func(row pgmigrate.Covered) bool { return row.Version == landed.Version }) {
				t.Fatalf("%s covers %s; this proof requires a landed L outside the newest baseline", migration.Name, oldName)
			}
		}
	}
	entries, err = os.ReadDir(filepath.Join("testdata", fixture))
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		data, err := os.ReadFile(filepath.Join("testdata", fixture, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[entry.Name()] = &fstest.MapFile{Data: data}
	}
	set, err = pgmigrate.LoadBuilt(files, ".")
	if err != nil {
		t.Fatal(err)
	}
	find := func(name string) pgmigrate.Migration {
		t.Helper()
		at := slices.IndexFunc(set, func(m pgmigrate.Migration) bool { return m.Name == name })
		if at < 0 {
			t.Fatalf("no migration %s in %s", name, fixture)
		}
		return set[at]
	}
	return supersedeServerSet{files: files, old: find(oldName), new: find(newName)}
}

func supersedeVersions(t *testing.T, db *store.Store) string {
	t.Helper()
	return migrateRead[string](t, db, `select coalesce(jsonb_agg(to_jsonb(m) order by version), '[]'::jsonb)::text from schema_migrations m`)
}

func requireSupersedeVersions(t *testing.T, db *store.Store, before, after string) {
	t.Helper()
	if got := supersedeVersions(t, db); got != before {
		t.Fatalf("%s changed version rows:\nbefore: %s\nafter: %s", after, before, got)
	}
}

func supersedeVersion(t *testing.T, db *store.Store, version int) string {
	t.Helper()
	return migrateRead[string](t, db, `select to_jsonb(m)::text from schema_migrations m where version = $1`, version)
}

func applySupersedeSet(t *testing.T, db *store.Store, pair supersedeServerSet) {
	t.Helper()
	if _, err := db.MigrateVersions(testwait.Context(t), pair.files, nil); err != nil {
		t.Fatalf("migrate %s with %s: %v", pair.old.Name, pair.new.Name, err)
	}
}

func requireSupersedeRecord(t *testing.T, db *store.Store, pair supersedeServerSet, skipped bool) {
	t.Helper()
	var name, checksum, applied, replacement string
	if err := db.Pool.QueryRow(testwait.Context(t), `select l.name, l.checksum, l.applied_checksum, n.applied_checksum
		from schema_migrations l cross join schema_migrations n where l.version = $1 and n.version = $2`, pair.old.Version, pair.new.Version).
		Scan(&name, &checksum, &applied, &replacement); err != nil {
		t.Fatal(err)
	}
	identity := pair.old.RecordedIdentity()
	if name != identity.Name || checksum != identity.Checksum {
		t.Fatalf("L records %s sha256:%s; want %s", name, checksum, identity)
	}
	if skipped && (applied != replacement || replacement != pair.new.AppliedChecksum()) {
		t.Fatalf("L applied %s, N applied %s; want N's %s for both", applied, replacement, pair.new.AppliedChecksum())
	}
	if !skipped && applied != pair.old.AppliedChecksum() {
		t.Fatalf("applied L records %s; want its own %s", applied, pair.old.AppliedChecksum())
	}
}

func requireSupersedeRefusal(t *testing.T, output string, pair supersedeServerSet, withNew bool) {
	t.Helper()
	var lines []string
	for line := range strings.SplitSeq(output, "\n") {
		if strings.Contains(line, pair.old.Name) {
			lines = append(lines, line)
		}
	}
	diagnostic := strings.Join(lines, "\n")
	if !strings.Contains(output, pair.old.Name) {
		t.Errorf("refusal does not name %s:\n%s", pair.old.Name, output)
	}
	if withNew && !strings.Contains(output, pair.new.Name) {
		t.Errorf("refusal does not name %s:\n%s", pair.new.Name, output)
	}
	lower := strings.ToLower(diagnostic)
	for _, want := range []string{"newest release", "later", "release record"} {
		if !strings.Contains(lower, want) {
			t.Errorf("refusal gives no %q release advice:\n%s", want, output)
		}
	}
	if withNew && !strings.Contains(lower, "before") && !strings.Contains(lower, "preceding") {
		t.Errorf("refusal gives no conditional advice for the release before N:\n%s", output)
	}
	for _, forbidden := range []string{"reset", "-- replaces:"} {
		if strings.Contains(lower, forbidden) {
			t.Errorf("refusal offers %q:\n%s", forbidden, output)
		}
	}
}

func requireSupersedeBootRefusal(t *testing.T, dsn, page string, pair supersedeServerSet, withNew, stepOn bool) {
	t.Helper()
	env := map[string]string{"GOMAXPROCS": "2"}
	if stepOn {
		env["DISPATCH_MIGRATE_STEP"] = "on"
	}
	process := startDispatchProcessWith(t, dsn, dispatchOptions{WebDist: page, Env: env})
	testwait.Until(t, "the L-only server to refuse the skipped migration", func() (withOutput[readyzObservation], bool) {
		ready := readReadyz(t, process.url(""), 2*time.Second)
		if ready.Status == http.StatusOK {
			t.Fatalf("L-only server answered /readyz 200 on skipped L:\n%s", process.Output)
		}
		select {
		case <-process.Exited:
			if code := process.Cmd.ProcessState.ExitCode(); code != 1 {
				t.Fatalf("L-only server exited %d, want refusal 1:\n%s", code, process.Output)
			}
			requireSupersedeRefusal(t, process.Output.String(), pair, withNew)
			return readWith(ready, process.Output), true
		default:
		}
		diagnostic := strings.Join(ready.Missing, "\n")
		if stepOn && ready.Err == nil && strings.Contains(diagnostic, pair.old.Name) {
			requireSupersedeRefusal(t, diagnostic, pair, withNew)
			if ready.Status != http.StatusServiceUnavailable || ready.Ready {
				t.Fatalf("L-only readiness refusal = %+v, want HTTP503 and ready false", ready)
			}
			stop(t, process)
			return readWith(ready, process.Output), true
		}
		return readWith(ready, process.Output), false
	})
}

func TestASupersededMigrationKeepsTheLOnlyServerSafe(t *testing.T) {
	t.Parallel()
	pair := supersedeSet(t, "supersede-server", supersedeSettingsL, supersedeSettingsN)
	t.Run("applied L serves its objects without changing versions", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		oldRow := supersedeVersion(t, db, pair.old.Version)
		applySupersedeSet(t, db, pair)
		requireSupersedeRecord(t, db, pair, false)
		if got := supersedeVersion(t, db, pair.old.Version); got != oldRow {
			t.Fatalf("N changed applied L's row:\n%s\n%s", oldRow, got)
		}
		before := supersedeVersions(t, db)
		process := startDispatchProcessWith(t, db.Pool.Config().ConnString(), dispatchOptions{WebDist: migrateDashboard(t), Env: map[string]string{"GOMAXPROCS": "2"}})
		process.waitHealthy(t)
		const path = "/api/v1/settings/new-issue"
		process.call(t, http.MethodGet, path, "", http.StatusOK)
		process.call(t, http.MethodPut, path, `{"label":"supersede-proof","session":""}`, http.StatusOK)
		var got struct{ Label, Session string }
		if err := json.Unmarshal(process.call(t, http.MethodGet, path, "", http.StatusOK), &got); err != nil || got.Label != "supersede-proof" || got.Session != "" {
			t.Fatalf("L-only API read after write = %+v (%v)", got, err)
		}
		process.call(t, http.MethodPut, path, `{"label":"missing-session"}`, http.StatusBadRequest)
		if label := migrateRead[string](t, db, `select label from new_issue_settings where singleton`); label != "supersede-proof" {
			t.Fatalf("L-only API stored %q after the refused write", label)
		}
		stop(t, process)
		requireSupersedeVersions(t, db, before, "L-only boot and API read/write")
	})

	t.Run("skipped L refuses every start and survives N rollback", func(t *testing.T) {
		t.Parallel()
		db := storetest.Open(t)
		env := stepEnvironment(t, db)
		env["GOMAXPROCS"] = "2"
		releaseResult(t, env, 0, "", "migrate")
		prepared := stepProcess(t, db, env)
		waitReadyz(t, prepared)
		stop(t, prepared)
		migrateSQL(t, db, `drop table new_issue_settings`)
		migrateSQL(t, db, `delete from schema_migrations where version = $1`, pair.old.Version)
		applySupersedeSet(t, db, pair)
		requireSupersedeRecord(t, db, pair, true)
		before := supersedeVersions(t, db)
		output := releaseResult(t, env, 1, pair.old.Name, "migrate")
		requireSupersedeRefusal(t, output, pair, true)
		for _, stepOn := range []bool{false, true} {
			requireSupersedeBootRefusal(t, db.Pool.Config().ConnString(), env["DISPATCH_WEB_DIST"], pair, true, stepOn)
		}
		requireSupersedeVersions(t, db, before, "refused migrate and boots")
		oldRow := supersedeVersion(t, db, pair.old.Version)
		if pair.new.Down == "" {
			t.Fatal("N has no actual down script")
		}
		if err := pgx.BeginFunc(testwait.Context(t), db.Pool, func(tx pgx.Tx) error {
			_, err := tx.Exec(testwait.Context(t), pair.new.Down)
			return err
		}); err != nil {
			t.Fatalf("run %s: %v", pair.new.DownName, err)
		}
		if got := supersedeVersion(t, db, pair.old.Version); got != oldRow {
			t.Fatalf("N's down script changed L's exact skip row:\nbefore: %s\nafter: %s", oldRow, got)
		}
		if migrateRead[bool](t, db, `select exists (select 1 from schema_migrations where version = $1)`, pair.new.Version) {
			t.Fatal("N's down script left N recorded")
		}
		requireSupersedeBootRefusal(t, db.Pool.Config().ConnString(), env["DISPATCH_WEB_DIST"], pair, false, false)
		applySupersedeSet(t, db, pair)
		requireSupersedeRecord(t, db, pair, true)
		if got := supersedeVersion(t, db, pair.old.Version); got != oldRow {
			t.Fatalf("reapplying N changed L's skip row:\n%s\n%s", oldRow, got)
		}
		if migrateRead[bool](t, db, `select to_regclass('public.new_issue_settings') is not null`) {
			t.Fatal("a refused L-only boot or the head's reapplication executed L's text")
		}
		if !migrateRead[bool](t, db, `select to_regclass('public.supersede_settings') is not null`) {
			t.Fatal("the head did not reapply N after its down script")
		}
		t.Log("prepared step-on server was ready before skip; migrate and both boots refused; N down retained L's exact row; head reapplied only N")
	})
}
