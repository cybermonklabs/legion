//go:build cgo

package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const replayDSN = "LEGION_ROLLBACK_MIGRATION_DSN"
const replayMarker = "rollback replay applied candidate migrations: "
const replayClone = "rollback replay used a candidate-migrated clone"
const replayDatabase = "rollback replay database "
const exactCatalogTest = "TestMigrateAppliesNothingASecondTime"
const catalogEquivalenceTest = "TestADatabaseMainMigratedEndsAtTheSchemaOfAFreshDatabase"
const replayTestSkip = "^(" + exactCatalogTest + "|" + catalogEquivalenceTest + ")$"
const replayIndexManifest = ".rollback-indexes.json"

func applyReplayMigrations(ctx context.Context, out io.Writer, dir string) error {
	dsn := os.Getenv(replayDSN)
	if dsn == "" {
		return fmt.Errorf("%s is required", replayDSN)
	}
	all, err := migrations.Load(os.DirFS(dir))
	if err != nil {
		return err
	}
	expected, err := strconv.Atoi(os.Getenv("LEGION_ROLLBACK_EXPECTED"))
	if err != nil || expected < 1 {
		return errors.New("rollback replay requires the number of new migrations")
	}
	pool, err := pg.Open(ctx, dsn)
	if err != nil {
		return fmt.Errorf("open rollback test template: %w", err)
	}
	defer pool.Close()
	if err := checkReplayIndexes(ctx, pool, dir); err != nil {
		return err
	}
	applied, err := pool.Migrate(ctx, all)
	if err != nil {
		return err
	}
	if applied != expected {
		return fmt.Errorf("rollback replay applied %d of %d candidate migrations", applied, expected)
	}
	fmt.Fprintf(out, "%s%d\n", replayMarker, applied)
	return nil
}

func checkReplayIndexes(ctx context.Context, pool *pg.Pool, dir string) error {
	data, err := os.ReadFile(filepath.Join(dir, replayIndexManifest))
	if err != nil {
		return fmt.Errorf("read index checks for rollback replay: %w", err)
	}
	var indexes []indexCheck
	if err := json.Unmarshal(data, &indexes); err != nil {
		return fmt.Errorf("read index checks for rollback replay: %w", err)
	}
	if len(indexes) == 0 {
		return nil
	}
	ctx = pg.InClass(ctx, pg.ClassBoot)
	check := func(ctx context.Context, tx pg.Tx) error {
		var blockSize int64
		if err := tx.QueryRow(ctx, pg.Read("select pg_catalog.current_setting('block_size')::bigint")).Scan(&blockSize); err != nil {
			return fmt.Errorf("read PostgreSQL block size for rollback replay: %w", err)
		}
		const pageOverhead = 56
		const itemAlignment = 8
		const heapTIDSize = 8
		limit := (blockSize-pageOverhead)/3/itemAlignment*itemAlignment - heapTIDSize
		var problems []error
		for _, index := range indexes {
			if err := checkReplayIndex(ctx, tx, index, limit); err != nil {
				problems = append(problems, err)
			}
		}
		return errors.Join(problems...)
	}
	if !slices.ContainsFunc(indexes, func(index indexCheck) bool { return index.EarlierTempTable }) {
		return pool.Read(ctx, pg.RepeatableRead, check)
	}
	return pool.Write(ctx, func(ctx context.Context, tx pg.Tx) error {
		// PostgreSQL includes the temporary schema in current_schemas only after it exists.
		// Drop the probe before resolving names so it cannot shadow an indexed table.
		if _, err := tx.Exec(ctx, pg.Write(`
			create temporary table rollback_index_path_probe () on commit drop;
			drop table pg_temp.rollback_index_path_probe;
		`)); err != nil {
			return fmt.Errorf("read temporary schema order for rollback replay: %w", err)
		}
		return check(ctx, tx)
	})
}

func checkReplayIndex(ctx context.Context, tx pg.Tx, index indexCheck, limit int64) error {
	rows, err := tx.Query(ctx, pg.Read(`
		select target.oid is not null and not coalesce(
			$4::boolean and
			pg_catalog.array_position(pg_catalog.current_schemas(true), temp_ns.nspname) <
			pg_catalog.array_position(pg_catalog.current_schemas(true), target_ns.nspname),
			false
		), key.name,
		       coalesce(pg_catalog.format_type(a.atttypid, a.atttypmod), 'absent'),
		       case
		         when a.attlen > 0 then a.attlen::bigint
		         when a.atttypid in ('pg_catalog.varchar'::regtype, 'pg_catalog.bpchar'::regtype)
		              and a.atttypmod >= 4 then 4 + 4 * (a.atttypmod::bigint - 4)
		         else 0
		       end
		from unnest($3::text[]) as key(name)
		cross join (
			select pg_catalog.to_regclass(case when $1::text = ''
				then pg_catalog.format('%I', $2::text)
				else pg_catalog.format('%I.%I', $1::text, $2::text)
				end) as oid
		) target
		left join pg_catalog.pg_class c on c.oid = target.oid
		left join pg_catalog.pg_namespace target_ns on target_ns.oid = c.relnamespace
		left join pg_catalog.pg_namespace temp_ns on temp_ns.oid = pg_catalog.pg_my_temp_schema()
		left join pg_catalog.pg_attribute a
		     on a.attrelid = target.oid and a.attname = key.name
		    and a.attnum > 0 and not a.attisdropped
	`, index.Schema, index.Table, index.Columns, index.EarlierTempTable))
	if err != nil {
		return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
	}
	defer rows.Close()
	const tupleHeader = 16
	const alignment = 8
	var total int64 = tupleHeader
	var seen int
	for rows.Next() {
		var tableExists bool
		var name, typ string
		var width int64
		if err := rows.Scan(&tableExists, &name, &typ, &width); err != nil {
			return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
		}
		seen++
		if !tableExists {
			continue
		}
		if index.Method != "btree" {
			return index.refusal("uses an access method without a write-compatibility check for this existing table")
		}
		if width == 0 {
			return index.refusal(fmt.Sprintf("cannot prove a byte bound for column %s.%s (%s) in the previous release", index.table(), name, typ))
		}
		total += (width + alignment - 1) / alignment * alignment
	}
	if err := rows.Err(); err != nil {
		return index.refusal(fmt.Sprintf("could not read column bounds in the previous release: %v", err))
	}
	if seen == 0 || seen != len(index.Columns) {
		return index.refusal("could not read every indexed column")
	}
	if total > limit {
		return index.refusal(fmt.Sprintf("can form a %d-byte index row, exceeding the %d-byte limit", total, limit))
	}
	return nil
}

func replayMigrations(out io.Writer, previous, release, candidate string, pending int, indexes []indexCheck) error {
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		return errors.New("rollback replay requires an isolated PostgreSQL server in LEGION_TEST_PG_DSN")
	}
	base, err := os.MkdirTemp("", "daemon-rollback-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(base)
	candidateTree := filepath.Join(base, "candidate")
	if err := os.Mkdir(candidateTree, 0o700); err != nil {
		return err
	}
	migrationPath := daemon + "/internal/store/migrations"
	if err := extractTree(candidate, candidateTree, migrationPath); err != nil {
		return err
	}
	migrationsDir := filepath.Join(candidateTree, migrationPath)
	manifest, err := json.Marshal(indexes)
	if err != nil {
		return err
	}
	checks, err := os.OpenFile(filepath.Join(migrationsDir, replayIndexManifest), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("create index checks for rollback replay: %w", err)
	}
	_, err = checks.Write(manifest)
	if err := errors.Join(err, checks.Close()); err != nil {
		return fmt.Errorf("write index checks for rollback replay: %w", err)
	}
	previousTree := filepath.Join(base, "previous")
	if err := os.Mkdir(previousTree, 0o700); err != nil {
		return err
	}
	if err := extractTree(previous, previousTree); err != nil {
		return err
	}
	overlay, err := prepareReplayOverlay(base, previousTree)
	if err != nil {
		return err
	}
	binary, err := os.Executable()
	if err != nil {
		return err
	}
	tree := filepath.Join(previousTree, daemon)
	fmt.Fprintln(out, "Run previous daemon database tests on the untouched release schema")
	baseline, baselineErr := runReplayTests(out, tree, overlay, binary, "", pending)
	fmt.Fprintln(out, "Run previous daemon database tests on the candidate-migrated schema")
	migrated, migratedErr := runReplayTests(out, tree, overlay, binary, migrationsDir, pending)
	return errors.Join(baselineErr, migratedErr, compareReplay(out, release, baseline, migrated))
}

func runReplayTests(out io.Writer, tree, overlay, binary, migrationsDir string, pending int) (replaySuite, error) {
	// These two tests compare the original release's exact catalog, even when later migrations exist.
	cmd := exec.Command("go", "test", "-json", "-timeout=30m", "-count=1", "-skip", replayTestSkip, "-overlay", overlay, "./internal/store", "./internal/record")
	cmd.Dir = tree
	cmd.Env = append(os.Environ(), "LEGION_ROLLBACK_APPLIER="+binary, "LEGION_ROLLBACK_MIGRATIONS="+migrationsDir,
		"LEGION_ROLLBACK_EXPECTED="+strconv.Itoa(pending))
	cmd.Stderr = out
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return replaySuite{}, err
	}
	if err := cmd.Start(); err != nil {
		return replaySuite{}, err
	}
	suite, readErr := readReplayOutput(out, stdout)
	waitErr := cmd.Wait()
	var exit *exec.ExitError
	if errors.As(waitErr, &exit) && exit.ExitCode() == 1 && suite.hasTestFailures() {
		waitErr = nil
	}
	return suite, errors.Join(readErr, waitErr)
}

func extractTree(ref, destination string, paths ...string) error {
	archive, err := os.CreateTemp(destination, "source-*.tar")
	if err != nil {
		return err
	}
	defer os.Remove(archive.Name())
	source := exec.Command("git", append([]string{"archive", "--format=tar", ref}, paths...)...)
	source.Stdout, source.Stderr = archive, os.Stderr
	if err := errors.Join(source.Run(), archive.Close()); err != nil {
		return fmt.Errorf("archive daemon source %s: %w", ref, err)
	}
	extract := exec.Command("tar", "-xf", archive.Name(), "-C", destination)
	extract.Stderr = os.Stderr
	if err := extract.Run(); err != nil {
		return fmt.Errorf("extract daemon source %s: %w", ref, err)
	}
	return nil
}

func prepareReplayOverlay(base, previousTree string) (string, error) {
	original := filepath.Join(previousTree, daemon, "internal/testpg/testdb/template.go")
	source, err := os.ReadFile(original)
	if err != nil {
		return "", fmt.Errorf("read the previous daemon's PostgreSQL test template: %w", err)
	}
	body, err := injectReplay(string(source))
	if err != nil {
		return "", err
	}
	replacement := filepath.Join(base, "template.go")
	if err := os.WriteFile(replacement, []byte(body), 0o600); err != nil {
		return "", err
	}
	replacements := map[string]string{original: replacement}
	names := filepath.Join(previousTree, daemon, "internal/testpg/testdb/testdb.go")
	source, err = os.ReadFile(names)
	if err != nil {
		return "", fmt.Errorf("read the previous daemon's PostgreSQL test database names: %w", err)
	}
	if body, err = injectReplayDatabases(string(source)); err != nil {
		return "", err
	}
	replacements[names] = filepath.Join(base, "testdb.go")
	if err := os.WriteFile(replacements[names], []byte(body), 0o600); err != nil {
		return "", err
	}
	historical := filepath.Join(previousTree, daemon, "internal/store/migration_20261225235305_test.go")
	switch fixture, err := os.ReadFile(historical); {
	case err == nil:
		ordered := orderHistoricalClaimFixtures(string(fixture))
		if ordered != string(fixture) {
			path := filepath.Join(base, filepath.Base(historical))
			if err := os.WriteFile(path, []byte(ordered), 0o600); err != nil {
				return "", err
			}
			replacements[historical] = path
		}
	case !errors.Is(err, os.ErrNotExist):
		return "", fmt.Errorf("read historical claim fixture: %w", err)
	}
	contents, err := json.Marshal(map[string]map[string]string{"Replace": replacements})
	if err != nil {
		return "", err
	}
	overlay := filepath.Join(base, "overlay.json")
	return overlay, os.WriteFile(overlay, contents, 0o600)
}

func orderHistoricalClaimFixtures(source string) string {
	const signature = "func TestTheUpgradeMarksEachRetiredClaimAsOneWhoseEndKeptItsTask("
	const unordered = `	for token, want := range map[string]bool{
		"legion-legion-legion-2-implementer": true,
		"legion-legion-legion-2-planner":     false,
		"legion-legion-legion-2-tester":      false,
	} {`
	const ordered = `	for _, fixture := range []struct {
		token string
		want bool
	}{
		{"legion-legion-legion-2-implementer", true},
		{"legion-legion-legion-2-planner", false},
		{"legion-legion-legion-2-tester", false},
	} {
		token, want := fixture.token, fixture.want`
	prefix, testAndRest, found := strings.Cut(source, signature)
	if !found {
		return source
	}
	test, rest, hasNext := strings.Cut(testAndRest, "\nfunc ")
	test = strings.Replace(test, unordered, ordered, 1)
	if hasNext {
		test += "\nfunc " + rest
	}
	return prefix + signature + test
}

func injectReplay(source string) (string, error) {
	const migrate = `	if err := s.migrate(ctx, templateURL); err != nil {
		return fmt.Errorf("migrate the template database: %w", err)
	}`
	const clone = "\treturn clone\n"
	const imports = "import (\n"
	if strings.Count(source, migrate) != 1 || strings.Count(source, imports) != 1 || strings.Count(source, clone) != 1 {
		return "", errors.New("the previous daemon's test database template has no recognized migration hook")
	}
	source = strings.Replace(source, imports, imports+"\t\"os/exec\"\n", 1)
	source = strings.Replace(source, clone, `
	if borrowed == "" && os.Getenv("LEGION_ROLLBACK_MIGRATIONS") != "" {
		t.Log("`+replayClone+`")
	}
`+clone, 1)
	return strings.Replace(source, migrate, migrate+`
	if migrations := os.Getenv("LEGION_ROLLBACK_MIGRATIONS"); migrations != "" {
		cmd := exec.CommandContext(ctx, os.Getenv("LEGION_ROLLBACK_APPLIER"), "--apply-migrations", migrations)
		cmd.Env = append(os.Environ(), "LEGION_ROLLBACK_MIGRATION_DSN="+templateURL)
		output, err := cmd.CombinedOutput()
		if err != nil {
			return fmt.Errorf("apply candidate migrations to the previous test template: %w\n%s", err, output)
		}
		fmt.Fprint(os.Stderr, string(output))
	}`, 1), nil
}

func injectReplayDatabases(source string) (string, error) {
	const named = "\treturn prefix + \"_\" + hex.EncodeToString(suffix[:]), nil\n"
	if strings.Count(source, named) != 1 {
		return "", errors.New("the previous daemon's test database names have no recognized hook")
	}
	return strings.Replace(source, named, `	name := prefix + "_" + hex.EncodeToString(suffix[:])
	fmt.Fprintf(os.Stderr, "`+replayDatabase+`%s\n", name)
	return name, nil
`, 1), nil
}

var replayPackages = []string{
	"github.com/sjawhar/legion/daemon/internal/store",
	"github.com/sjawhar/legion/daemon/internal/record",
}

type replayCase struct {
	pkg     string
	result  string
	lines   []string
	reports []string
	clone   bool
	partial string
}

type replaySuite struct {
	cases     map[string]*replayCase
	packages  map[string]*replayCase
	databases map[string]bool
}

func (suite replaySuite) hasTestFailures() bool {
	for _, test := range suite.cases {
		if test.result == "fail" {
			return true
		}
	}
	return false
}

var replayTraceCount = regexp.MustCompile(`^sqlcheck: [0-9]+ statements sent under a tree scope; `)

var (
	replayDatabaseLine = regexp.MustCompile(`^` + regexp.QuoteMeta(replayDatabase) + `(\S+)$`)
	replayCloneLine    = regexp.MustCompile(`^\s*\S+\.go:\d+: ` + regexp.QuoteMeta(replayClone) + `$`)
	replayReport       = regexp.MustCompile(`^\s*--- (FAIL|PASS|SKIP): (\S+) \(\d+\.\d+s\)$`)
	replayNoise        = regexp.MustCompile(strings.ReplaceAll(`^(?:`+
		`=== (?:RUN|PAUSE|CONT|NAME)(?: .*)?`+
		`|`+regexp.QuoteMeta(replayMarker)+`\d+`+
		`|testdb: migrated template \S+ in \S+`+
		`|sqlcheck: no statement was sent under a tree scope, so this binary's tests checked none`+
		`|sqlcheck: \d+ statements sent under a tree scope; \d+ of them the daemon's reads of tree state across the project, or not classed`+
		`|\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} (?:`+
		`INFO outbox notice queued row=-?\d+ (?:kind=<value> issue=<value>|issue=<value> error=<value>)`+
		`|ERROR outbox notice queued outside a commit scope: its line was written at once, before its transaction committed or rolled back callers=<value>`+
		`))$`, "<value>", `(?:"(?:[^"\\]|\\.)*"|[^\s"=]+)`))
)

func (test *replayCase) read(output string, databases map[string]bool) {
	test.partial += output
	for {
		line, rest, found := strings.Cut(test.partial, "\n")
		if !found {
			return
		}
		test.partial = rest
		test.classify(line, databases)
	}
}

func (test *replayCase) finish(databases map[string]bool) {
	if line := test.partial; line != "" {
		test.partial = ""
		test.classify(line, databases)
	}
}

func (test *replayCase) classify(physical string, databases map[string]bool) {
	line := strings.TrimSuffix(physical, "\r")
	database := replayDatabaseLine.FindStringSubmatch(line)
	report := replayReport.FindStringSubmatch(line)
	switch {
	case database != nil:
		databases[database[1]] = true
	case replayCloneLine.MatchString(line):
		test.clone = true
	case report != nil:
		test.reports = append(test.reports, "--- "+report[1]+": "+report[2]+" (<duration>)")
	case !replayNoise.MatchString(line):
		test.lines = append(test.lines, line)
	}
}

func readReplayOutput(out io.Writer, stream io.Reader) (replaySuite, error) {
	suite := replaySuite{cases: map[string]*replayCase{}, packages: map[string]*replayCase{}, databases: map[string]bool{}}
	var problems []error
	scan := bufio.NewScanner(stream)
	scan.Buffer(make([]byte, 4096), 1<<20)
	for scan.Scan() {
		var event struct {
			Action      string
			Package     string
			Test        string
			Output      string
			FailedBuild string
		}
		if err := json.Unmarshal(scan.Bytes(), &event); err != nil {
			problems = append(problems, fmt.Errorf("read previous daemon test event: %w", err))
			continue
		}
		fmt.Fprint(out, event.Output)
		cases, key := suite.cases, event.Package+"/"+event.Test
		if event.Test == "" {
			cases, key = suite.packages, event.Package
			if event.FailedBuild != "" || strings.HasPrefix(event.Output, "panic:") {
				problems = append(problems, fmt.Errorf("previous daemon test infrastructure failed in %s: %s", event.Package, event.Output))
			}
		}
		test := cases[key]
		if test == nil {
			test = &replayCase{pkg: event.Package}
			cases[key] = test
		}
		switch event.Action {
		case "pass", "fail", "skip":
			test.result = event.Action
			test.finish(suite.databases)
		}
		if event.Test != "" {
			if event.Action == "output" {
				test.read(event.Output, suite.databases)
			}
			continue
		}
		line := strings.TrimSpace(event.Output)
		database := replayDatabaseLine.FindStringSubmatch(line)
		switch {
		case database != nil:
			suite.databases[database[1]] = true
		case strings.Contains(line, replayClone):
			test.clone = true
		case strings.HasPrefix(line, replayMarker), strings.HasPrefix(line, "testdb: migrated template "):
		case replayTraceCount.MatchString(line), strings.HasPrefix(line, "sqlcheck: no statement was sent under a tree scope,"):
		case line == "PASS", line == "FAIL", strings.HasPrefix(line, "ok\t"), strings.HasPrefix(line, "FAIL\t"):
		case line != "" && !strings.HasPrefix(line, "===") && !strings.HasPrefix(line, "---"):
			test.lines = append(test.lines, line)
		}
	}
	if scan.Err() != nil {
		_, _ = io.Copy(io.Discard, stream)
	}
	for _, test := range suite.cases {
		test.finish(suite.databases)
	}
	return suite, errors.Join(append(problems, scan.Err())...)
}

var volatileReplayText = []struct {
	pattern     *regexp.Regexp
	replacement string
}{
	{regexp.MustCompile(`\b\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?\b`), "<time>"},
	{regexp.MustCompile(`\b(?:\d+(?:\.\d+)?(?:ns|µs|μs|us|ms|s|m|h))+\b`), "<duration>"},
	{regexp.MustCompile(`(127\.0\.0\.1|localhost|\[::1\]):\d+\b`), `${1}:<port>`},
	{regexp.MustCompile(`\b([[:alnum:]_]+)_[0-9a-f]{16}\b`), `${1}_<database-id>`},
	{regexp.MustCompile(`\b[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}\b`), "<uuid>"},
}

func replayDiagnostic(lines []string) string {
	message := strings.Join(lines, "\n")
	if message == "" {
		return "no direct diagnostic (see any failing subtests)"
	}
	for _, volatile := range volatileReplayText {
		message = volatile.pattern.ReplaceAllString(message, volatile.replacement)
	}
	return message
}

func (suite replaySuite) diagnostic(name string) string {
	var reports []string
	for key, test := range suite.cases {
		if key == name || strings.HasPrefix(key, name+"/") {
			reports = append(reports, test.reports...)
		}
	}
	slices.SortFunc(reports, func(a, b string) int {
		_, a, _ = strings.Cut(a, ": ")
		_, b, _ = strings.Cut(b, ": ")
		return strings.Compare(a, b)
	})
	message := strings.Join(append(slices.Clone(suite.cases[name].lines), reports...), "\n")
	if message == "" {
		return "no direct diagnostic (see any failing subtests)"
	}
	names := make([]string, 0, len(suite.databases))
	for database := range suite.databases {
		names = append(names, database)
	}
	slices.SortFunc(names, func(a, b string) int {
		if len(a) != len(b) {
			return len(b) - len(a)
		}
		return strings.Compare(a, b)
	})
	pairs := make([]string, 0, 2*len(names))
	for _, database := range names {
		id := "<database>"
		if end := strings.LastIndexByte(database, '_'); end >= 0 {
			id = database[:end] + "_<database-id>"
		}
		pairs = append(pairs, database, id)
	}
	return strings.NewReplacer(pairs...).Replace(message)
}

func (suite replaySuite) validate(schema string) error {
	var problems []error
	for _, pkg := range replayPackages {
		hasResult, hasFailure := false, false
		for _, test := range suite.cases {
			if test.pkg == pkg {
				hasResult = hasResult || test.result != ""
				hasFailure = hasFailure || test.result == "fail"
			}
		}
		state := suite.packages[pkg]
		if !hasResult || state == nil || state.result == "" {
			problems = append(problems, fmt.Errorf("UNKNOWN: %s did not complete tests on the %s schema", pkg, schema))
		} else if state.result == "fail" && !hasFailure {
			problems = append(problems, fmt.Errorf("UNKNOWN: %s failed outside a named test on the %s schema", pkg, schema))
		}
	}
	return errors.Join(problems...)
}

func compareReplay(out io.Writer, release string, baseline, migrated replaySuite) error {
	fmt.Fprintf(out, "%s not covered: asserts no newer migration exists\n", exactCatalogTest)
	fmt.Fprintf(out, "%s not covered: exact catalog-equivalence assertion\nThe private database is upgraded only through the old catalog, so it lacks candidate columns and migration versions.\n", catalogEquivalenceTest)
	var problems []error
	if err := errors.Join(baseline.validate("untouched"), migrated.validate("candidate-migrated")); err != nil {
		if len(baseline.cases) == 0 || len(migrated.cases) == 0 {
			return err
		}
		problems = append(problems, err)
	}
	names := make([]string, 0, len(baseline.cases)+len(migrated.cases))
	for name := range baseline.cases {
		names = append(names, name)
	}
	for name := range migrated.cases {
		if baseline.cases[name] == nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	var withClone, withoutClone int
	covered := map[string]bool{}
	for _, name := range names {
		old, next := baseline.cases[name], migrated.cases[name]
		switch {
		case next == nil || next.result == "":
			problems = append(problems, fmt.Errorf("%s has no migrated result", name))
		case old == nil || old.result == "":
			problems = append(problems, fmt.Errorf("UNKNOWN: %s has no untouched result", name))
		case next.result == "skip" && old.result != "skip":
			problems = append(problems, fmt.Errorf("%s skipped on the candidate-migrated schema", name))
		case next.result == "fail" && old.result != "fail":
			problems = append(problems, fmt.Errorf("previous daemon test failed after the candidate migrations: %s\n%s", name, migrated.diagnostic(name)))
		case next.result == "fail" && baseline.diagnostic(name) != migrated.diagnostic(name):
			problems = append(problems, fmt.Errorf("%s failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", name, baseline.diagnostic(name), migrated.diagnostic(name)))
		case next.result == "fail":
			fmt.Fprintf(out, "%s not covered: fails on the untouched %s schema\n%s\n", name, release, migrated.diagnostic(name))
		case old.result == "pass" && next.result == "pass" && next.clone:
			covered[next.pkg] = true
			withClone++
		case old.result == "pass" && next.result == "pass":
			withoutClone++
		}
	}
	fmt.Fprintf(out, "%d tests passed on both schemas and used a candidate-migrated database. %d passed on both without using that database.\n", withClone, withoutClone)
	for _, pkg := range replayPackages {
		old, next := baseline.packages[pkg], migrated.packages[pkg]
		if old != nil && next != nil && next.result == "fail" {
			switch {
			case old.result != "fail", replayDiagnostic(old.lines) != replayDiagnostic(next.lines):
				problems = append(problems, fmt.Errorf("%s package failure changed after the candidate migrations\nuntouched: %s\nmigrated: %s", pkg, replayDiagnostic(old.lines), replayDiagnostic(next.lines)))
			case len(next.lines) > 0:
				fmt.Fprintf(out, "%s package not covered: fails on the untouched %s schema\n%s\n", pkg, release, replayDiagnostic(next.lines))
			}
		}
		if !covered[pkg] {
			problems = append(problems, fmt.Errorf("%s had no passing test against a candidate-migrated database", pkg))
		}
	}
	return errors.Join(problems...)
}
