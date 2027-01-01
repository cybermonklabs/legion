package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

//go:embed testdata/old-store.sql
var oldStoreSQL string

//go:embed testdata/base-reads.sql
var baseReadsSQL string

//go:embed testdata/seed.sql
var seedSQL string

const (
	runAsProgram     = "LEGION_STORE_CHECK_TEST_RUN"
	manifestOverride = "LEGION_STORE_CHECK_TEST_MANIFEST"
	buildOverride    = "LEGION_STORE_CHECK_TEST_BUILD"
	planted          = "sk-PLANTED-7f3a91-do-not-print"
	plantedKey       = "plantedletters"
	oldStoreVersion  = 20261223125516
	storeOwner       = "store_owner"
)

var templates struct {
	sync.Mutex
	made map[string]string
}

func TestMain(m *testing.M) {
	if os.Getenv(runAsProgram) != "" {
		if path := os.Getenv(manifestOverride); path != "" {
			changed, err := os.ReadFile(path)
			if err != nil {
				panic(err)
			}
			reviewedJSON = changed
		}
		if added := os.Getenv(buildOverride); added != "" {
			var sql map[string]string
			if err := json.Unmarshal([]byte(added), &sql); err != nil {
				panic(err)
			}
			buildMigrations = func() ([]migrations.Migration, error) { return faultyBuild(sql) }
		}
		main()
		return
	}
	code := testwait.Run(m)
	stopServers()
	os.Exit(code)
}

var programsBuild = buildMigrations

func faultyBuild(added map[string]string) ([]migrations.Migration, error) {
	all, err := programsBuild()
	for i := range all {
		all[i].SQL += added[migrationName(all[i])]
	}
	return all, err
}

const faultyMigration = "open_check_claims_over"

func losing(sql string) options {
	return options{build: map[string]string{faultyMigration: "\n" + sql}}
}

const recordedByAnother = "recover_quiet_tree_notices"

func losingAtTheEnd(t *testing.T, sql string) options {
	t.Helper()
	build, err := buildMigrations()
	if err != nil {
		t.Fatal(err)
	}
	last := len(build) - 1
	for migrationName(build[last]) == recordedByAnother {
		last--
	}
	return options{build: map[string]string{migrationName(build[last]): "\n" + sql}}
}

func programCopyRefusal() error {
	if os.Getenv(runAsProgram) != "" {
		return errors.New("a copy of the test binary that runs as the program starts no copy")
	}
	return nil
}

func databaseName(t *testing.T, what string) string {
	t.Helper()
	var suffix [6]byte
	if _, err := rand.Read(suffix[:]); err != nil {
		t.Fatal(err)
	}
	return what + "_" + hex.EncodeToString(suffix[:])
}

func template(t *testing.T, what string, sql ...string) string {
	t.Helper()
	stores := storesServer(t)
	templates.Lock()
	defer templates.Unlock()
	if name, ok := templates.made[what]; ok {
		return name
	}
	name := databaseName(t, what)
	if err := stores.execute("postgres", "create database "+name+" owner "+storeOwner+" template template0"); err != nil {
		t.Fatalf("create the %s template: %v", what, err)
	}
	if templates.made == nil {
		templates.made = map[string]string{}
	}
	templates.made[what] = name
	for i, statements := range sql {
		if err := stores.execute(name, "set role "+storeOwner+";\n"+statements); err != nil {
			t.Fatalf("fill the %s template, part %d: %v", what, i+1, err)
		}
	}
	return name
}

func emptyStore(t *testing.T) string { return copyOf(t, template(t, "empty", oldStoreSQL)) }

func seededStore(t *testing.T) string {
	return copyOf(t, template(t, "seeded", oldStoreSQL, seedSQL))
}

func copyOf(t *testing.T, from string) string {
	t.Helper()
	name := databaseName(t, "store") + "_" + untouched
	templates.Lock()
	defer templates.Unlock()
	if err := storesServer(t).execute("postgres", "create database "+name+" owner "+storeOwner+" template "+from+" strategy file_copy"); err != nil {
		t.Fatalf("copy the template: %v", err)
	}
	return name
}

func alter(t *testing.T, store string, sql string, args ...any) {
	t.Helper()
	err := storesServer(t).on(store, func(ctx context.Context, conn *pgx.Conn) error {
		if len(args) == 0 {
			_, err := conn.PgConn().Exec(ctx, sql).ReadAll()
			return err
		}
		_, err := conn.Exec(ctx, sql, args...)
		return err
	})
	if err != nil {
		t.Fatalf("change the store: %v", err)
	}
}

func dumpOf(t *testing.T, store string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "store.dump")
	output, err := exec.Command(postgresProgram(t, "pg_dump"), "-Fc", "--no-owner", "-f", path, storesServer(t).address(store)).CombinedOutput()
	if err != nil {
		t.Fatalf("pg_dump: %v: %s", err, output)
	}
	return path
}

type outcome struct {
	code           int
	stdout, stderr string
	markdown, json string
}

type options struct {
	record      func(map[string]any)
	noRecord    bool
	manifest    func(map[string]any)
	build       map[string]string
	dsn         string
	path        string
	environment []string
	during      func(*os.Process, *server)
	given       func(*check)
	back        string
	after       func(*check)
}

func rowCounts(t *testing.T, store string) (map[string]int64, []int64) {
	t.Helper()
	rows := map[string]int64{}
	var versions []int64
	err := storesServer(t).on(store, func(ctx context.Context, conn *pgx.Conn) error {
		names, err := conn.Query(ctx, `select tablename::text from pg_tables where schemaname = 'public'`)
		if err != nil {
			return err
		}
		tables, err := pgx.CollectRows(names, pgx.RowTo[string])
		if err != nil {
			return err
		}
		for _, table := range tables {
			var count int64
			if err := conn.QueryRow(ctx, "select count(*) from "+pgx.Identifier{table}.Sanitize()).Scan(&count); err != nil {
				return err
			}
			rows["public."+table] = count
		}
		found, err := conn.Query(ctx, `select version::bigint from schema_version order by version`)
		if err != nil {
			return err
		}
		versions, err = pgx.CollectRows(found, pgx.RowTo[int64])
		return err
	})
	if err != nil {
		t.Fatalf("count the store's rows: %v", err)
	}
	return rows, versions
}

func checkStore(t *testing.T, store string, o options) outcome {
	t.Helper()
	dump := dumpOf(t, store)
	rows, versions := rowCounts(t, store)
	content, err := os.ReadFile(dump)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	record := map[string]any{"project": "FIX", "name": "seeded", "sha256": hex.EncodeToString(sum[:]), "versions": versions, "rows": rows}
	return checkDump(t, dump, record, o)
}

func checkDump(t *testing.T, dump string, record map[string]any, o options) outcome {
	t.Helper()
	if o.record != nil {
		o.record(record)
	}
	if err := programCopyRefusal(); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	environment := append([]string{runAsProgram + "=1", "SNAPSHOT_DUMP=" + dump, "CHECK_ARTIFACTS=" + dir,
		"PATH=" + os.Getenv("PATH"), "HOME=" + dir}, o.environment...)
	var scratch *server
	if o.dsn == "" {
		scratch = scratchServer(t)
		o.dsn = scratch.dsn
	}
	environment = append(environment, "SCRATCH_DSN="+o.dsn)
	if o.path != "" {
		environment = append(environment, "PATH="+o.path)
	}
	if !o.noRecord {
		encoded, err := json.Marshal(record)
		if err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "record.json")
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		environment = append(environment, "SNAPSHOT_RECORD="+path)
	}
	if o.build != nil {
		encoded, err := json.Marshal(o.build)
		if err != nil {
			t.Fatal(err)
		}
		environment = append(environment, buildOverride+"="+string(encoded))
	}
	if encoded, changed := reviewedFor(t, o); changed {
		path := filepath.Join(t.TempDir(), "reviewed.json")
		if err := os.WriteFile(path, encoded, 0o600); err != nil {
			t.Fatal(err)
		}
		environment = append(environment, manifestOverride+"="+path)
	}
	program, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, program)
	cmd.Env = environment
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Start(); err != nil {
		t.Fatalf("start the check: %v", err)
	}
	if o.during != nil {
		o.during(cmd.Process, scratch)
	}
	runErr := cmd.Wait()
	var exit *exec.ExitError
	if runErr != nil && !errors.As(runErr, &exit) {
		t.Fatalf("run the check: %v", runErr)
	}
	result := outcome{code: cmd.ProcessState.ExitCode(), stdout: stdout.String(), stderr: stderr.String()}
	result.readReports(t, dir)
	t.Logf("exit %d\n%s%s", result.code, result.stdout, result.stderr)
	if scratch != nil {
		if left := scratch.databases(t); len(left) != 3 {
			t.Errorf("the check left databases behind: %q", left)
		}
		if left := scratch.roles(t); len(left) != 0 {
			t.Errorf("the check left users behind: %q", left)
		}
	}
	return result
}

func (o *outcome) readReports(t *testing.T, dir string) {
	t.Helper()
	for name, into := range map[string]*string{"report.md": &o.markdown, "report.json": &o.json} {
		content, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			t.Errorf("the check wrote no %s: %v", name, err)
		}
		*into = string(content)
	}
}

func reviewedFor(t *testing.T, o options) (encoded []byte, changed bool) {
	t.Helper()
	if o.manifest == nil && o.build == nil {
		return reviewedJSON, false
	}
	var reviewed map[string]any
	if err := json.Unmarshal(reviewedJSON, &reviewed); err != nil {
		t.Fatal(err)
	}
	if o.build != nil {
		reviewBuild(t, reviewed["migrations"].([]any), o.build)
	}
	if o.manifest != nil {
		o.manifest(reviewed)
	}
	encoded, err := json.Marshal(reviewed)
	if err != nil {
		t.Fatal(err)
	}
	return encoded, true
}

func reviewBuild(t *testing.T, reviewed []any, added map[string]string) {
	t.Helper()
	all, err := faultyBuild(added)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range all {
		if added[migrationName(migration)] == "" {
			continue
		}
		for _, entry := range reviewed {
			if entry := entry.(map[string]any); entry["name"] == migrationName(migration) {
				entry["sha256"] = migrationDigest(migration)
			}
		}
	}
}

func (o outcome) step(name string) string {
	for line := range strings.Lines(o.stdout) {
		if strings.HasPrefix(line, "step "+name+": ") {
			return strings.TrimSpace(line)
		}
	}
	return ""
}

func (o outcome) last() string {
	lines := strings.Split(strings.TrimSpace(o.stdout), "\n")
	return lines[len(lines)-1]
}

func (o outcome) everything() string {
	return o.stdout + o.stderr + o.markdown + o.json
}

type reportedGroup struct {
	Stage, Table, Difference string
	Rows                     int64
	Issues, Unreviewed       []string
	Values                   map[string]string
	Reviews                  []struct{ ID, Verdict string }
}

func (o outcome) groups(t *testing.T) []reportedGroup {
	t.Helper()
	var report struct{ Groups []reportedGroup }
	if err := json.Unmarshal([]byte(o.json), &report); err != nil {
		t.Fatal(err)
	}
	return report.Groups
}

func (g reportedGroup) reviewed(id, verdict string) bool {
	return slices.ContainsFunc(g.Reviews, func(review struct{ ID, Verdict string }) bool { return review.ID == id && review.Verdict == verdict })
}

func requireOK(t *testing.T, o outcome) {
	t.Helper()
	if o.code != 0 || !strings.HasPrefix(o.last(), "legion-store-check: OK: FIX loses no stored work") {
		t.Errorf("exit %d, last line %q; want exit 0 and OK", o.code, o.last())
	}
}

func requireRefused(t *testing.T, o outcome, step string, names ...string) {
	t.Helper()
	if o.code != 3 || !strings.HasPrefix(o.last(), "legion-store-check: REFUSED: ") {
		t.Errorf("exit %d, last line %q; want exit 3 and REFUSED", o.code, o.last())
	}
	if !strings.HasPrefix(o.step(step), fmt.Sprintf("step %s: FAIL", step)) {
		t.Errorf("step line %q; want step %s to FAIL", o.step(step), step)
	}
	found := false
	for line := range strings.Lines(o.stdout) {
		named := strings.HasPrefix(line, "  finding: ")
		for _, name := range names {
			named = named && strings.Contains(line, name)
		}
		found = found || named
	}
	if !found {
		t.Errorf("no finding line names all of %q", names)
	}
}
