package main

import (
	"bytes"
	"cmp"
	"context"
	"flag"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/fstest"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const migrationLocksTestParallelism = 24

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(migrationLocksTestParallelism)); err != nil {
		panic("set this package's default -parallel: " + err.Error())
	}
	os.Exit(cmdtest.Run(func() int {
		code := testwait.Run(m)
		for _, shared := range []*sharedBase{&fixtureBase, &controlBase} {
			if err := shared.close(); err != nil {
				fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: remove a shared base: %v\n", err)
				code = cmp.Or(code, 1)
			}
		}
		if err := closeOwnedPostgres(); err != nil {
			fmt.Fprintf(os.Stderr, "dispatch-migration-locks tests: end the checker's PostgreSQL: %v\n", err)
			code = cmp.Or(code, 1)
		}
		return code
	}))
}

const verdictSpare = 5 * time.Second

func judgingContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), testwait.Bounded(t, 24*time.Hour, verdictSpare))
	if deadline, ok := t.Deadline(); ok {
		fixtureDeadline, _ := ctx.Deadline()
		t.Logf("target deadline %s; fixture deadline %s", deadline.UTC().Format(runTime), fixtureDeadline.UTC().Format(runTime))
	}
	t.Cleanup(cancel)
	return ctx
}

func files(pairs ...string) map[string]string {
	m := make(map[string]string, len(pairs)/2)
	for i := 0; i+1 < len(pairs); i += 2 {
		m[pairs[i]] = pairs[i+1]
	}
	return m
}

func setOf(files ...map[string]string) fstest.MapFS {
	set := fstest.MapFS{}
	for _, layer := range files {
		for name, text := range layer {
			if text == "" {
				delete(set, "migrations/"+name)
				continue
			}
			set["migrations/"+name] = &fstest.MapFile{Data: []byte(text)}
		}
	}
	return set
}

func baselineOver(base map[string]string, sql string, covers ...string) string {
	covered := map[string]string{}
	for _, name := range covers {
		covered[name] = base[name]
	}
	migrations, err := pgmigrate.Load(setOf(covered), "migrations")
	if err != nil {
		panic(err)
	}
	var text strings.Builder
	fmt.Fprintf(&text, "-- pgmigrate:baseline\n-- pgmigrate:from %s\n-- pgmigrate:release %[1]s\n", strings.Repeat("0", 40))
	for _, m := range migrations {
		text.WriteString(pgmigrate.CoveredRecord(m).Line() + "\n")
	}
	return text.String() + sql
}

var baseFiles = func() map[string]string {
	base := files(
		"1_people.up.sql", "create table people (email text primary key, member_kind text not null default 'full');\n",
		"2_messages.up.sql", "create table messages (id bigserial primary key, body text not null);\n",
		"9_things.up.sql", "create table things (id bigserial primary key, kind text);\n",
		"10_widgets.up.sql", "create table widgets (id bigserial primary key, thing_id bigint references things (id));\nalter table messages add column widget_id bigint;\n",
		"10_widgets.down.sql", "drop table widgets;\nalter table messages drop column widget_id;\n",
	)
	base["3_baseline.up.sql"] = baselineOver(base,
		base["1_people.up.sql"]+base["2_messages.up.sql"]+"create index people_from_baseline on people (member_kind);\n",
		"1_people.up.sql", "2_messages.up.sql")
	return base
}()

var baseOrder = []string{"1_people.up.sql", "2_messages.up.sql", "3_baseline.up.sql", "9_things.up.sql", "10_widgets.up.sql"}

func fixtureChange(t *testing.T, head ...map[string]string) change {
	t.Helper()
	ch, err := readChange(setOf(baseFiles), setOf(append([]map[string]string{baseFiles}, head...)...))
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

type sharedBase struct {
	once     sync.Once
	server   *server
	template string
	set      fstest.MapFS
	scratch  string
	err      error
}

var fixtureBase, controlBase sharedBase

func (b *sharedBase) close() error {
	var err error
	if b.server != nil {
		err = b.server.close()
	}
	if b.scratch != "" {
		err = cmp.Or(err, os.RemoveAll(b.scratch))
	}
	return err
}

func (b *sharedBase) build(t *testing.T, set fstest.MapFS) error {
	ctx := judgingContext(t)
	b.set = set
	migrations, err := pgmigrate.LoadBuilt(set, "migrations")
	if err != nil {
		return err
	}
	postgres, err := ownedPostgres(ctx)
	if err != nil {
		return err
	}
	if b.server, err = postgres.server(postgres.seed); err != nil {
		return err
	}
	if b.scratch, err = os.MkdirTemp("", "dispatch-migration-locks-shared-"); err != nil {
		return err
	}
	var out bytes.Buffer
	c := &checker{applyBinary: applyBinary(t), runnerTimeout: pgmigrate.LockTimeout, out: &out, server: b.server, scratch: b.scratch}
	if b.template, err = c.buildBase(ctx, set, migrations); err != nil {
		return fmt.Errorf("%w\n%s", err, out.String())
	}
	if _, err := b.server.freeze(ctx); err != nil {
		return err
	}
	b.server.shared = true
	return nil
}

func (b *sharedBase) of(t *testing.T, set func() fstest.MapFS) *sharedBase {
	t.Helper()
	serverURL(t)
	b.once.Do(func() {
		b.err = fmt.Errorf("the shared base's setup in %s did not finish", t.Name())
		b.err = b.build(t, set())
	})
	if b.err != nil {
		t.Fatalf("build the shared base: %v", b.err)
	}
	return b
}

func serverURL(t *testing.T) string {
	t.Helper()
	server := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if server == "" {
		testdb.SkipOutsideCI(t, "DISPATCH_TEST_DATABASE_URL names no PostgreSQL 18 server for the check's databases")
	}
	return server
}

func applyBinary(t *testing.T) string {
	t.Helper()
	return cmdtest.Build(t, "dispatch-migration-locks")
}

const productionBudgetVariable = "DISPATCH_MIGRATION_LOCKS_PRODUCTION_BUDGET"

func closedAtEnd(t *testing.T, s *server, err error) *server {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := s.close(); err != nil {
			t.Errorf("stop and delete the checker's cluster: %v", err)
		}
	})
	return s
}

func checkerOn(t *testing.T, s *server, out io.Writer) *checker {
	t.Helper()
	list, err := readEveryPageList(everyPageTablesJSON)
	if err != nil {
		t.Fatal(err)
	}
	if s.shared {
		forked, err := s.fork(s.resting)
		s = closedAtEnd(t, forked, err)
	}
	return &checker{applyBinary: applyBinary(t), runnerTimeout: pgmigrate.LockTimeout, productionBudget: os.Getenv(productionBudgetVariable) == "1",
		out: out, list: list, server: s, scratch: t.TempDir()}
}

func testChecker(t *testing.T, out io.Writer) *checker {
	t.Helper()
	serverURL(t)
	postgres, err := ownedPostgres(judgingContext(t))
	if err != nil {
		t.Fatal(err)
	}
	s, err := postgres.server(postgres.seed)
	return checkerOn(t, closedAtEnd(t, s, err), out)
}

func prefixChecker(t *testing.T, c *checker, tg *target) *checker {
	t.Helper()
	if _, err := c.server.freeze(judgingContext(t)); err != nil {
		t.Fatal(err)
	}
	s, err := c.server.fork(tg.Prefix)
	return c.on(closedAtEnd(t, s, err))
}

type addedJudging struct {
	ctx     context.Context
	cancel  context.CancelFunc
	checker *checker
	judging *judging
	out     logtest.Buffer
}

func judgeAdded(t *testing.T, file, sql, setupSQL string) (migrationResult, *checker, string, pgmigrate.Migration) {
	t.Helper()
	return startAdded(t, file, sql, setupSQL).finish(t)
}

func startAdded(t *testing.T, file, sql, setupSQL string) *addedJudging {
	t.Helper()
	ctx, cancel := context.WithCancel(judgingContext(t))
	t.Cleanup(cancel)
	shared := fixtureBase.of(t, func() fstest.MapFS { return setOf(baseFiles) })
	a := &addedJudging{ctx: ctx, cancel: cancel}
	c := checkerOn(t, shared.server, &a.out)
	m, dir := addedSet(t, c, "set", shared.set, file, sql)
	execOn(t, c, shared.template, setupSQL)
	tg := &target{Migration: m, Set: dir, Template: shared.template}
	a.checker, a.judging = c, c.startJudging(ctx, tg)
	t.Cleanup(func() {
		cancel()
		a.judging.proving.Wait()
		if t.Failed() {
			t.Logf("judging %s: failures %v\n%s", file, a.judging.facts.Failures, a.out.String())
		}
	})
	return a
}

func (a *addedJudging) awaitProof(t *testing.T, relation string) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		a.judging.proving.Wait()
		close(done)
		a.out.Notify()
	}()
	t.Cleanup(func() {
		a.cancel()
		<-done
	})
	awaitRetryProof(t, &a.out, relation, done)
}

func awaitRetryProof(t *testing.T, out *logtest.Buffer, relation string, done <-chan struct{}) {
	t.Helper()
	want := "run stages retry proof " + relation + ": cluster copy "
	output := testwait.UntilChanged(t, "the retry proof on "+relation+" to acquire its slot", func() (string, bool, <-chan struct{}) {
		output, changed := out.Snapshot()
		select {
		case <-done:
			return out.String(), true, nil
		default:
			return output, strings.Contains(output, want), changed
		}
	})
	if !strings.Contains(output, want) {
		t.Errorf("judging ended before the retry proof on %s acquired its slot:\n%s", relation, output)
	}
}

func (a *addedJudging) finish(t *testing.T) (migrationResult, *checker, string, pgmigrate.Migration) {
	t.Helper()
	c, tg := a.checker, a.judging.target
	c.runTables(a.ctx, a.judging)
	result := a.judging.finish()
	var report bytes.Buffer
	result.Report.write(&report)
	t.Logf("report:\n%s", report.String())
	applied := c.server.nextName("t")
	if err := c.server.create(a.ctx, applied, tg.Template); err != nil {
		t.Fatal(err)
	}
	if run, err := c.applyOnce(a.ctx, applied, tg.Set, "apply"); err != nil || run.Exit != 0 {
		t.Fatalf("apply %s once: %v %s", tg.Migration.Name, err, run.Error)
	}
	return result, c, applied, tg.Migration
}

func execOn(t *testing.T, c *checker, database, sql string) {
	t.Helper()
	if sql == "" {
		return
	}
	ctx := judgingContext(t)
	conn, err := c.server.connect(ctx, database)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(ctx)
	if _, err := conn.Exec(ctx, sql); err != nil {
		t.Fatalf("prepare the judged schema: %v", err)
	}
}

func addedSet(t *testing.T, c *checker, name string, set fstest.MapFS, file, sql string) (pgmigrate.Migration, string) {
	t.Helper()
	added, err := pgmigrate.Load(setOf(files(file, sql)), "migrations")
	if err != nil {
		t.Fatalf("load %s: %v", file, err)
	}
	if len(added) != 1 {
		t.Fatalf("%s loads as %d forward migrations, want 1", file, len(added))
	}
	with := maps.Clone(set)
	with["migrations/"+file] = &fstest.MapFile{Data: []byte(sql)}
	dir, err := writeSet(c.scratch, name, with)
	if err != nil {
		t.Fatal(err)
	}
	return added[0], dir
}

func databaseName(t *testing.T, rawURL string) string {
	t.Helper()
	parsed, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal("a test database's URL does not parse")
	}
	return strings.TrimPrefix(parsed.Path, "/")
}
