package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The rows below that make shape templates run one at a time, none calling t.Parallel: each
// template step sweeps its shape's other templates on the server (sweepShapeTemplates), so two of
// them at once could drop each other's between a make and a read.

// TestShapeTemplateClonesTheServersMigratedTemplate: the template step clones the server's
// migrated template, the one storetest's Open uses (storetest.ServerTemplate), into the shape's
// template and seeds it with no migration of its own. So the template's schema_migrations, read
// through a clone of it, is the migrated template's, read through a clone storetest makes; the
// output names the migrated template found, says the seed ran no migration and names the shape's
// template made, and holds no line of a migration. A second step with the same counts, build and
// migrated template finds the template, prints no shape-seed line and runs no seed. The hand-off
// file names the template, the migrated template and the server each time, and whether the
// template was found; the subjects file of the found template is the made one's, byte for byte.
func TestShapeTemplateClonesTheServersMigratedTemplate(t *testing.T) {
	raw, server := templateServer(t)
	migrated := migratedTemplate(t, raw)
	build := newBuild(t)
	template := expectedTemplate(t, ciCountsPath, build, "ci", migrated.Name)
	dropAfter(t, server, template)
	dir := t.TempDir()
	step := templateStep{countsPath: ciCountsPath, server: raw, shape: "ci", executable: build,
		subjectsPath: filepath.Join(dir, "subjects-made.json"), outPath: filepath.Join(dir, "handoff-made.json")}

	made := runTemplate(t, step)
	if made.code != 0 {
		t.Fatalf("the template step exited %d; it wrote:\n%s", made.code, made)
	}
	for _, want := range []string{
		fmt.Sprintf("dispatch-seed: migrated template %s on %s found in ", migrated.Name, migrated.Server),
		"dispatch-seed: the seed ran no migration\n",
		fmt.Sprintf("dispatch-seed: shape template %s made in ", template),
		fmt.Sprintf(" from migrated template %s\n", migrated.Name),
	} {
		if !strings.Contains(made.stdout, want) {
			t.Errorf("the made step's output holds no %q; it wrote:\n%s", want, made)
		}
	}
	for line := range strings.SplitSeq(made.stdout, "\n") {
		if strings.HasPrefix(line, "dispatch-seed: migrated template ") {
			t.Log(line)
		}
	}
	assertNoMigrationLine(t, made)
	lines := shapeLinesOf(t, made.stdout)
	if len(lines) != 1 || lines[0].Shape != "ci" || lines[0].Step != "seed" || lines[0].Database != template {
		t.Errorf("the made step printed shape-seed lines %+v; want one, of ci's seed, naming %s", lines, template)
	}
	if got, want := readHandOff(t, step.outPath), (handOff{Template: template, MigratedTemplate: migrated.Name, Server: migrated.Server}); got != want {
		t.Errorf("the made step's hand-off file holds %+v; want %+v", got, want)
	}

	scratch := newDatabaseName(t)
	dropAfter(t, server, scratch)
	if cloned := runClone(t, "--clone-from", template, "--database-url", testdb.DatabaseURL(server, scratch)); cloned.code != 0 {
		t.Fatalf("the clone of the shape template exited %d; it wrote:\n%s", cloned.code, cloned)
	}
	ofTemplate := migrationVersionsOf(t, openStore(t, testdb.DatabaseURL(server, scratch)))
	if ofMigrated := migrationVersionsOf(t, storetest.Open(t)); len(ofMigrated) == 0 || !slices.Equal(ofTemplate, ofMigrated) {
		t.Errorf("the shape template records the migrations %v, and the migrated template %v", ofTemplate, ofMigrated)
	}

	foundStep := step
	foundStep.subjectsPath, foundStep.outPath = filepath.Join(dir, "subjects-found.json"), filepath.Join(dir, "handoff-found.json")
	found := runTemplate(t, foundStep)
	if found.code != 0 {
		t.Fatalf("the second template step exited %d; it wrote:\n%s", found.code, found)
	}
	if want := fmt.Sprintf("dispatch-seed: shape template %s found from migrated template %s\n", template, migrated.Name); !strings.Contains(found.stdout, want) {
		t.Errorf("the second step's output holds no %q; it wrote:\n%s", want, found)
	}
	if lines := shapeLinesOf(t, found.stdout); len(lines) != 0 || strings.Contains(found.stdout, "the seed ran no migration") {
		t.Errorf("the second step found the template and still seeded: shape-seed lines %+v; it wrote:\n%s", lines, found)
	}
	if got, want := readHandOff(t, foundStep.outPath), (handOff{Template: template, MigratedTemplate: migrated.Name, Server: migrated.Server, Found: true}); got != want {
		t.Errorf("the found step's hand-off file holds %+v; want %+v", got, want)
	}
	madeSubjects, err := os.ReadFile(step.subjectsPath)
	if err != nil {
		t.Fatal(err)
	}
	foundSubjects, err := os.ReadFile(foundStep.subjectsPath)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(madeSubjects, foundSubjects) {
		t.Errorf("the found template's subjects file differs from the made one's:\nmade:\n%s\nfound:\n%s", madeSubjects, foundSubjects)
	}
}

// TestShapeTemplateKeyFollowsCountsBuildAndMigrations: the shape template's key moves with each
// of its three inputs, the counts file's bytes, the digest of the seed's executable and the
// migrated template's name, and stays with the same three; the template's name is the shape's
// with "-" as "_", and the key. It needs no database.
func TestShapeTemplateKeyFollowsCountsBuildAndMigrations(t *testing.T) {
	t.Parallel()
	counts, err := readShapeCounts(ciCountsPath)
	if err != nil {
		t.Fatal(err)
	}
	encoded, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	counts.ProjectIssues++
	oneMoreIssue, err := json.Marshal(counts)
	if err != nil {
		t.Fatal(err)
	}
	build, anotherBuild := sha256.Sum256([]byte("one build")), sha256.Sum256([]byte("another build"))
	const migrated, anotherMigrated = "dispatch_shared_v1_0123456789abcdef_0123456789ab", "dispatch_shared_v1_fedcba9876543210_0123456789ab"

	key := shapeTemplateKey(encoded, build, migrated)
	if len(key) != 16 || strings.Trim(key, "0123456789abcdef") != "" {
		t.Fatalf("the key is %q; want 16 hex", key)
	}
	if again := shapeTemplateKey(slices.Clone(encoded), build, migrated); again != key {
		t.Errorf("the same counts, build and migrated template give the keys %s and %s", key, again)
	}
	for change, moved := range map[string]string{
		"a counts file with one more issue": shapeTemplateKey(oneMoreIssue, build, migrated),
		"another executable digest":         shapeTemplateKey(encoded, anotherBuild, migrated),
		"another migrated template":         shapeTemplateKey(encoded, build, anotherMigrated),
	} {
		if moved == key {
			t.Errorf("%s gives the same key, %s", change, key)
		}
	}
	if name, want := shapeTemplateName("production-10x", key), "dispatch_shape_production_10x_"+key; name != want {
		t.Errorf("production-10x's template is named %s; want %s", name, want)
	}
}

// TestShapeTemplateSweepsTheShapesOlderTemplate: a template step that makes its shape's template
// drops each other template of the shape that no process holds, so once a second key is made the
// first database is gone, and a template whose hold another connection holds, as a clone holds it
// while it copies, is kept. It makes the empty shape's templates, the quickest to seed.
func TestShapeTemplateSweepsTheShapesOlderTemplate(t *testing.T) {
	raw, server := templateServer(t)
	migrated := migratedTemplate(t, raw)
	makeTemplate := func() (string, stepResult) {
		t.Helper()
		build := newBuild(t)
		template := expectedTemplate(t, emptyCountsPath, build, "empty", migrated.Name)
		dropAfter(t, server, template)
		result := runTemplate(t, templateStep{countsPath: emptyCountsPath, server: raw, shape: "empty", executable: build})
		if result.code != 0 {
			t.Fatalf("the template step of %s exited %d; it wrote:\n%s", template, result.code, result)
		}
		return template, result
	}
	admin := adminOn(t, server)

	first, _ := makeTemplate()
	second, made := makeTemplate()
	if onServer(t, admin, first) {
		t.Errorf("%s is still on the server after %s was made; it wrote:\n%s", first, second, made)
	}
	if want := "dispatch-seed: swept " + first + ","; !strings.Contains(made.stdout, want) {
		t.Errorf("the second step's output holds no %q; it wrote:\n%s", want, made)
	}

	holder := adminOn(t, server)
	if _, err := holder.Exec(t.Context(), "select pg_advisory_lock_shared(hashtext($1), hashtext($2))", shapeHoldClass, second); err != nil {
		t.Fatalf("hold %s: %v", second, err)
	}
	third, _ := makeTemplate()
	if !onServer(t, admin, second) {
		t.Errorf("%s, whose hold another connection holds, was swept when %s was made", second, third)
	}
	if !onServer(t, admin, third) {
		t.Errorf("%s, the template the third step made, is not on the server", third)
	}
}

// TestCloneFromMakesTheStacksDatabaseFromTheShapeTemplate: --clone-from makes the database
// --database-url names as a copy of the shape's template, so every table of the clone holds the
// template's rows, and prints its shape-seed line and then its shape-seed-settings line, which
// reads jit off, as the store's session settings set it, and shared_buffers and
// max_parallel_workers_per_gather as SHOW answers them on the server; without --replace a database
// that exists is refused by its name; with --replace a database holding a row of its own is
// dropped first, and the row is gone.
func TestCloneFromMakesTheStacksDatabaseFromTheShapeTemplate(t *testing.T) {
	raw, server := templateServer(t)
	migrated := migratedTemplate(t, raw)
	build := newBuild(t)
	template := expectedTemplate(t, ciCountsPath, build, "ci", migrated.Name)
	dropAfter(t, server, template)
	if made := runTemplate(t, templateStep{countsPath: ciCountsPath, server: raw, shape: "ci", executable: build}); made.code != 0 {
		t.Fatalf("the template step exited %d; it wrote:\n%s", made.code, made)
	}
	want := templateRowCounts(t, server, template)
	target := newDatabaseName(t)
	dropAfter(t, server, target)
	targetURL := testdb.DatabaseURL(server, target)

	cloned := runClone(t, "--clone-from", template, "--database-url", targetURL)
	if cloned.code != 0 {
		t.Fatalf("the clone exited %d; it wrote:\n%s", cloned.code, cloned)
	}
	lines := shapeLinesOf(t, cloned.stdout)
	if len(lines) != 1 || lines[0].Shape != "ci" || lines[0].Step != "clone" || lines[0].Database != target ||
		lines[0].TemplateBytes == nil || *lines[0].TemplateBytes <= 0 {
		t.Errorf("the clone printed shape-seed lines %+v; want one, of ci's clone, naming %s and the template's bytes", lines, target)
	}
	assertRowCounts(t, "the clone", rowCountsIn(t, targetURL), want)
	admin := adminOn(t, server)
	wantSettings := settingsLine{Shape: "ci", Database: target, JIT: "off"}
	for setting, value := range map[string]*string{"shared_buffers": &wantSettings.SharedBuffers, "max_parallel_workers_per_gather": &wantSettings.MaxParallelWorkersPerGather} {
		if err := admin.QueryRow(t.Context(), "show "+setting).Scan(value); err != nil {
			t.Fatalf("SHOW %s on the server: %v", setting, err)
		}
	}
	if settings := settingsLinesOf(t, cloned.stdout); len(settings) != 1 || settings[0] != wantSettings {
		t.Errorf("the clone printed shape-seed-settings lines %+v; want one, %+v; it wrote:\n%s", settings, wantSettings, cloned)
	}

	refused := runClone(t, "--clone-from", template, "--database-url", targetURL)
	if refused.code == 0 || !strings.Contains(refused.stderr, target) {
		t.Errorf("a clone onto the existing %s without --replace exited %d; want a refusal naming it; it wrote:\n%s", target, refused.code, refused)
	}

	extra := openStore(t, targetURL)
	if _, err := extra.Pool.Exec(t.Context(), `insert into people (email) values ('extra@shape.invalid')`); err != nil {
		t.Fatalf("write a row of the clone's own: %v", err)
	}
	extra.Pool.Close()
	replaced := runClone(t, "--clone-from", template, "--database-url", targetURL, "--replace")
	if replaced.code != 0 {
		t.Fatalf("the clone with --replace exited %d; it wrote:\n%s", replaced.code, replaced)
	}
	counts := rowCountsIn(t, targetURL)
	assertRowCounts(t, "the replaced clone", counts, want)
	var left int
	database := openStore(t, targetURL)
	if err := database.Pool.QueryRow(t.Context(), `select count(*) from people where email = 'extra@shape.invalid'`).Scan(&left); err != nil {
		t.Fatal(err)
	}
	if left != 0 {
		t.Errorf("the row the clone held of its own is still there after --replace")
	}
}

// TestTemplateStepOverItsBoundExitsAndNamesIt: with DISPATCH_SEED_BOUND_SCALE at 0.0001, every
// bound a ten-thousandth of itself, the ci template step runs past its seed's bound, exits 1
// and names ci, seed and the bound; at 1 it passes, and its shape-seed line carries every field,
// the free bytes before and after above 0. DISPATCH_E2E_SHAPE_DISK names the row's own directory,
// since the pod's and CI's test logins may not read SHOW data_directory.
func TestTemplateStepOverItsBoundExitsAndNamesIt(t *testing.T) {
	raw, server := templateServer(t)
	t.Setenv(shapeDiskEnv, t.TempDir())
	migrated := migratedTemplate(t, raw)

	t.Setenv(boundScaleEnv, "0.0001")
	slowBuild := newBuild(t)
	dropAfter(t, server, expectedTemplate(t, ciCountsPath, slowBuild, "ci", migrated.Name))
	over := runTemplate(t, templateStep{countsPath: ciCountsPath, server: raw, shape: "ci", executable: slowBuild})
	if over.code != 1 || !strings.Contains(over.stderr, "shape-seed: ci seed over its bound: seconds ") {
		t.Errorf("the template step at a ten-thousandth of its bound exited %d; want 1, naming ci seed over its bound; it wrote:\n%s", over.code, over)
	}

	t.Setenv(boundScaleEnv, "1")
	build := newBuild(t)
	template := expectedTemplate(t, ciCountsPath, build, "ci", migrated.Name)
	dropAfter(t, server, template)
	within := runTemplate(t, templateStep{countsPath: ciCountsPath, server: raw, shape: "ci", executable: build})
	if within.code != 0 {
		t.Fatalf("the template step within its bound exited %d; it wrote:\n%s", within.code, within)
	}
	var raws []map[string]any
	for line := range strings.SplitSeq(within.stdout, "\n") {
		if text, ok := strings.CutPrefix(line, shapeLinePrefix); ok {
			var fields map[string]any
			if err := json.Unmarshal([]byte(text), &fields); err != nil {
				t.Fatalf("a shape-seed line is no JSON object: %q: %v", line, err)
			}
			raws = append(raws, fields)
		}
	}
	if len(raws) != 1 {
		t.Fatalf("the step printed %d shape-seed lines; want one; it wrote:\n%s", len(raws), within)
	}
	for _, field := range []string{"shape", "step", "database", "seconds", "template_bytes", "bound_seconds", "bound_bytes", "free_before", "free_after"} {
		if value, held := raws[0][field]; !held || value == nil {
			t.Errorf("the shape-seed line holds %q as %v; want a value: %v", field, value, raws[0])
		}
	}
	if _, held := raws[0]["bound_scale"]; held {
		t.Errorf("the shape-seed line at a bound scale of 1 prints it: %v", raws[0])
	}
	line := shapeLinesOf(t, within.stdout)[0]
	ci := shapeBounds["ci"]
	if line.Shape != "ci" || line.Step != "seed" || line.Database != template || line.Seconds <= 0 ||
		line.TemplateBytes == nil || *line.TemplateBytes <= 0 ||
		line.BoundSeconds != ci.seed.Seconds() || line.BoundBytes != ci.templateBytes ||
		line.FreeBefore == nil || *line.FreeBefore <= 0 || line.FreeAfter == nil || *line.FreeAfter <= 0 {
		t.Errorf("the shape-seed line is %+v; want ci's seed of %s within its bounds, its template's bytes and the free bytes before and after above 0", line, template)
	}
}

// ciCountsPath and emptyCountsPath are the counts files of the ci and empty shapes.
var (
	ciCountsPath    = filepath.Join("testdata", "counts-ci.json")
	emptyCountsPath = filepath.Join("testdata", "counts-empty.json")
)

// templateServer is the server the template rows make their templates on, the one
// DISPATCH_TEST_DATABASE_URL names, as given and parsed; a row skips where it is unset.
func templateServer(t *testing.T) (string, url.URL) {
	t.Helper()
	raw := os.Getenv(storetest.DatabaseURLEnv)
	if raw == "" {
		t.Skip(storetest.DatabaseURLEnv + " must be set to make a shape template")
	}
	server, err := url.Parse(raw)
	if err != nil {
		t.Fatal(storetest.DatabaseURLEnv + " does not parse")
	}
	return raw, *server
}

// migratedTemplate is the server's migrated template, which TestMain resolved (storetest.MainEager).
func migratedTemplate(t *testing.T, server string) storetest.ServerTemplateUse {
	t.Helper()
	use, err := storetest.ServerTemplate(testwait.Context(t), server)
	if err != nil {
		t.Fatalf("find the server's migrated template: %v", err)
	}
	return use
}

// newBuild is a file of random bytes that stands for a build of the seed: the template step
// digests the file its executable names into the template's key, so each call gives a key no other
// row, and no earlier run of the same test binary, gives, and a row that wants a template made
// makes it.
func newBuild(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "dispatch-seed")
	if err := os.WriteFile(path, []byte(rand.Text()), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// expectedTemplate is the name of the template the step of countsPath, build, shape and migrated
// makes or finds.
func expectedTemplate(t *testing.T, countsPath, build, shape, migrated string) string {
	t.Helper()
	counts, err := os.ReadFile(countsPath)
	if err != nil {
		t.Fatal(err)
	}
	executable, err := os.ReadFile(build)
	if err != nil {
		t.Fatal(err)
	}
	return shapeTemplateName(shape, shapeTemplateKey(counts, sha256.Sum256(executable), migrated))
}

// stepResult is one run of a step: its exit code and what it wrote to each stream.
type stepResult struct {
	code           int
	stdout, stderr string
}

func (r stepResult) String() string {
	return "stdout:\n" + r.stdout + "stderr:\n" + r.stderr
}

// runTemplate runs step, as run would with step's flags, under the row's context.
func runTemplate(t *testing.T, step templateStep) stepResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := step.run(testwait.Context(t), &stdout, &stderr)
	return stepResult{code, stdout.String(), stderr.String()}
}

// runClone runs the command with args, a clone step's flags.
func runClone(t *testing.T, args ...string) stepResult {
	t.Helper()
	var stdout, stderr bytes.Buffer
	code := run(testwait.Context(t), args, &stdout, &stderr)
	return stepResult{code, stdout.String(), stderr.String()}
}

// assertNoMigrationLine fails t where result's output holds a line of a seed that migrated a
// database (migrateDatabase's), any "dispatch-seed: migrated " line but the migrated template's.
func assertNoMigrationLine(t *testing.T, result stepResult) {
	t.Helper()
	for line := range strings.SplitSeq(result.stdout+result.stderr, "\n") {
		if strings.HasPrefix(line, "dispatch-seed: migrated ") && !strings.HasPrefix(line, "dispatch-seed: migrated template ") {
			t.Errorf("the step migrated a database: %q", line)
		}
	}
}

// shapeLinesOf is each shape-seed line of output, decoded.
func shapeLinesOf(t *testing.T, output string) []shapeLine {
	t.Helper()
	var lines []shapeLine
	for line := range strings.SplitSeq(output, "\n") {
		text, ok := strings.CutPrefix(line, shapeLinePrefix)
		if !ok {
			continue
		}
		var decoded shapeLine
		if err := json.Unmarshal([]byte(text), &decoded); err != nil {
			t.Fatalf("a shape-seed line does not decode: %q: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

// settingsLinesOf is each shape-seed-settings line of output, decoded strictly.
func settingsLinesOf(t *testing.T, output string) []settingsLine {
	t.Helper()
	var lines []settingsLine
	for line := range strings.SplitSeq(output, "\n") {
		text, ok := strings.CutPrefix(line, settingsLinePrefix)
		if !ok {
			continue
		}
		decoder := json.NewDecoder(strings.NewReader(text))
		decoder.DisallowUnknownFields()
		var decoded settingsLine
		if err := decoder.Decode(&decoded); err != nil {
			t.Fatalf("a shape-seed-settings line does not decode: %q: %v", line, err)
		}
		lines = append(lines, decoded)
	}
	return lines
}

// readHandOff is the hand-off file at path, decoded strictly.
func readHandOff(t *testing.T, path string) handOff {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read the hand-off file: %v", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var file handOff
	if err := decoder.Decode(&file); err != nil {
		t.Fatalf("decode the hand-off file %s: %v", raw, err)
	}
	return file
}

// newDatabaseName is the name of a database a row makes of its own.
func newDatabaseName(t *testing.T) string {
	t.Helper()
	name, err := testdb.NewDatabaseName("dispatch_seed_clone")
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// openStore is a store on the database databaseURL names, closed when the row ends.
func openStore(t *testing.T, databaseURL string) *store.Store {
	t.Helper()
	database, err := store.Open(t.Context(), testdb.WithConnectDeadline(t, databaseURL))
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	t.Cleanup(database.Pool.Close)
	return database
}

// rowCountsIn is the rows of each table of the database databaseURL names, read through a store
// it closes before it returns, so a later step meets no connection of it.
func rowCountsIn(t *testing.T, databaseURL string) map[string]int {
	t.Helper()
	database, err := store.Open(t.Context(), testdb.WithConnectDeadline(t, databaseURL))
	if err != nil {
		t.Fatalf("open a store: %v", err)
	}
	defer database.Pool.Close()
	counts, err := rowCountsOf(database)
	if err != nil {
		t.Fatal(err)
	}
	return counts
}

// templateRowCounts is the rows of each table of template, a shape template, which refuses every
// connection: it lets connections in for the read alone and closes it to them again.
func templateRowCounts(t *testing.T, server url.URL, template string) map[string]int {
	t.Helper()
	admin := adminOn(t, server)
	name := pgx.Identifier{template}.Sanitize()
	if _, err := admin.Exec(t.Context(), "alter database "+name+" with allow_connections true"); err != nil {
		t.Fatal(err)
	}
	counts := rowCountsIn(t, testdb.DatabaseURL(server, template))
	if _, err := admin.Exec(t.Context(), "alter database "+name+" with allow_connections false"); err != nil {
		t.Fatal(err)
	}
	return counts
}

// assertRowCounts holds got, the rows of each table of what, to want's.
func assertRowCounts(t *testing.T, what string, got, want map[string]int) {
	t.Helper()
	if len(want) == 0 {
		t.Fatalf("the template holds no table to compare %s with", what)
	}
	for table, count := range want {
		if got[table] != count {
			t.Errorf("%s holds %d rows of %s, and the template %d", what, got[table], table, count)
		}
	}
	for table := range got {
		if _, held := want[table]; !held {
			t.Errorf("%s holds the table %s, which the template does not", what, table)
		}
	}
}

// adminOn is a connection to server's postgres database for a row's own statements, closed when
// the row ends.
func adminOn(t *testing.T, server url.URL) *pgx.Conn {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), testdb.WithConnectDeadline(t, testdb.DatabaseURL(server, "postgres")))
	if err != nil {
		t.Fatalf("connect to the server's postgres database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	return conn
}

// onServer reports whether a database named name is on admin's server.
func onServer(t *testing.T, admin *pgx.Conn, name string) bool {
	t.Helper()
	var exists bool
	if err := admin.QueryRow(t.Context(), "select exists (select from pg_database where datname = $1)", name).Scan(&exists); err != nil {
		t.Fatal(err)
	}
	return exists
}

// dropAfter drops each of names, and its build, once the row ends: a plain drop, tried again while
// Postgres answers that the database is in use (SQLSTATE 55006) until the row's give-up moment,
// as storetest's teardown tries one, and then with (force).
func dropAfter(t *testing.T, server url.URL, names ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.Background()
		conn, err := pgx.Connect(ctx, testdb.WithConnectDeadline(t, testdb.DatabaseURL(server, "postgres")))
		if err != nil {
			t.Errorf("connect to drop %v: %v", names, err)
			return
		}
		defer func() { _ = conn.Close(ctx) }()
		end, bounded := testwait.GiveUpAt(t)
		for _, name := range names {
			for _, database := range []string{name, name + buildingSuffix} {
				statement := "drop database if exists " + pgx.Identifier{database}.Sanitize()
				var pgError *pgconn.PgError
				for {
					if _, err = conn.Exec(ctx, statement); err == nil || !errors.As(err, &pgError) || pgError.Code != "55006" || (bounded && time.Now().After(end)) {
						break
					}
					time.Sleep(200 * time.Millisecond)
				}
				if err != nil {
					if _, forced := conn.Exec(ctx, statement+" with (force)"); forced != nil {
						t.Errorf("drop %s: %v, after the plain drop answered: %v", database, forced, err)
					}
				}
			}
		}
	})
}
