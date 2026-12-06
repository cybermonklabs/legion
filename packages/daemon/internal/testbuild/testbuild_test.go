package testbuild

import (
	"context"
	"errors"
	"os"
	"slices"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Two digests of migration sets, which a test's templates are named by. Each test's prefix is a
// random one of its own (newTemplateRig), so the tests beside it and every other package's
// templates never share a name, a build or a lock with its own.
const (
	firstDigest  = "1111111111111111"
	secondDigest = "2222222222222222"
)

// templateRig is one test's templates on LEGION_TEST_PG_DSN's server: prefix starts the name of
// every database they make, templates, builds and clones alike.
type templateRig struct {
	dsn    string
	prefix string
}

// newTemplateRig skips t where LEGION_TEST_PG_DSN is unset, and drops every database of a prefix
// of t's own when t ends, after each clone's own drop: the templates t made, and whatever a failing
// check left.
func newTemplateRig(t *testing.T) *templateRig {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(testdb.SkipMessage)
	}
	prefix, err := testdb.RandomName("testbuild")
	if err != nil {
		t.Fatal(err)
	}
	r := &templateRig{dsn: dsn, prefix: prefix}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		for _, name := range r.databases(t, ctx) {
			if err := dropOn(ctx, dsn, name); err != nil {
				t.Errorf("drop %s, which the test made: %v", name, err)
			}
		}
	})
	return r
}

// template is a template of the rig's prefix whose migration set digests to digest.
func (r *templateRig) template(digest string) *template {
	return &template{prefix: r.prefix, clones: r.prefix + "_clone", digest: func() (string, error) { return digest, nil }}
}

// databases is every database of the rig's prefix on the server, by name.
func (r *templateRig) databases(t *testing.T, ctx context.Context) []string {
	t.Helper()
	conn := r.admin(t, ctx)
	defer conn.Close(context.Background())
	rows, err := conn.Query(ctx, "select datname from pg_database where starts_with(datname, $1) order by datname", r.prefix)
	if err != nil {
		t.Fatalf("list the databases of %s: %v", r.prefix, err)
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("list the databases of %s: %v", r.prefix, err)
	}
	return names
}

// admin is a connection to the server's templateDatabase, which the caller closes.
func (r *templateRig) admin(t *testing.T, ctx context.Context) *pgx.Conn {
	t.Helper()
	admin, err := testdb.DatabaseURL(r.dsn, templateDatabase)
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		t.Fatalf("connect to the %s database: %v", templateDatabase, err)
	}
	return conn
}

// leaveBuild makes a build of the rig's prefix and the server's login, empty and never renamed, as
// a process that died while building the template leaves it, and answers its name.
func (r *templateRig) leaveBuild(t *testing.T) string {
	t.Helper()
	ctx := testwait.Context(t)
	conn := r.admin(t, ctx)
	defer conn.Close(context.Background())
	var login string
	if err := conn.QueryRow(ctx, "select current_user").Scan(&login); err != nil {
		t.Fatal(err)
	}
	build, err := testdb.RandomName(r.prefix + "_build_" + loginKey(login))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := conn.Exec(ctx, "create database "+build+" strategy file_copy"); err != nil {
		t.Fatalf("make the leftover build %s: %v", build, err)
	}
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		t.Fatalf("turn JIT off on the leftover build %s: %v", build, err)
	}
	return build
}

// recorded is a migration that counts its runs and writes by into a table made of the database it
// migrates, then answers fault, nil for a migration that succeeds. It closes its connection before
// it returns, as a migration must.
func recorded(runs *atomic.Int32, by string, fault error) migration {
	return func(ctx context.Context, plainURL string) error {
		runs.Add(1)
		conn, err := pgx.Connect(ctx, plainURL)
		if err != nil {
			return err
		}
		_, err = conn.Exec(ctx, "create table made (by text not null)")
		if err == nil {
			_, err = conn.Exec(ctx, "insert into made values ($1)", by)
		}
		if closed := conn.Close(ctx); err == nil {
			err = closed
		}
		if err != nil {
			return err
		}
		return fault
	}
}

// made is what the migration a clone was copied from wrote into its table made.
func made(t *testing.T, clone string) string {
	t.Helper()
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, clone)
	if err != nil {
		t.Fatalf("connect to the clone: %v", err)
	}
	defer conn.Close(context.Background())
	var by string
	if err := conn.QueryRow(ctx, "select string_agg(by, ',') from made").Scan(&by); err != nil {
		t.Fatalf("read what the clone's migration wrote: %v", err)
	}
	return by
}

// waitsOnTheLock reports whether a session waits for the template lock of tpl's prefix, read on
// observer, a connection to the server's templateDatabase: the session advisory lock on
// hashtext(buildLockText), cast to bigint, whose low 32 bits pg_locks shows as objid.
func waitsOnTheLock(t *testing.T, ctx context.Context, observer *pgx.Conn, tpl *template) bool {
	t.Helper()
	var waits bool
	if err := observer.QueryRow(ctx, `select exists (select from pg_locks where locktype = 'advisory' and not granted
		and database = (select oid from pg_database where datname = current_database())
		and objsubid = 1 and objid = (hashtext($1)::bigint & 4294967295)::oid)`, tpl.buildLockText()).Scan(&waits); err != nil {
		t.Fatalf("read whether a session waits for the template lock: %v", err)
	}
	return waits
}

// Two processes that find no template at once build it once. The first takes the lock and holds
// it while its migration runs; the second waits for the lock, finds the template the first renamed
// into place, and migrates nothing. One database stands under the name, no build is left, and a
// clone of each holds what the one migration wrote.
func TestTwoPreparationsOfOneTemplateBuildItOnce(t *testing.T) {
	t.Parallel()
	r := newTemplateRig(t)
	var runs atomic.Int32
	migrating, released := make(chan struct{}), make(chan struct{})
	started, release := sync.OnceFunc(func() { close(migrating) }), sync.OnceFunc(func() { close(released) })
	held := func(ctx context.Context, plainURL string) error {
		started()
		select {
		case <-released:
		case <-ctx.Done():
			return ctx.Err()
		}
		return recorded(&runs, "made", nil)(ctx, plainURL)
	}
	first, second := r.template(firstDigest), r.template(firstDigest)
	answers := make(chan error, 2)
	var preparing sync.WaitGroup
	t.Cleanup(func() {
		release()
		preparing.Wait()
	})
	prepare := func(tpl *template) {
		preparing.Go(func() {
			_, err := tpl.readyTemplate(t, r.dsn, held)
			answers <- err
		})
	}
	prepare(first)
	testwait.Receive(t, "the first preparation's migration to start", migrating)
	prepare(second)
	ctx := testwait.Context(t)
	observer := r.admin(t, ctx)
	defer observer.Close(context.Background())
	testwait.Eventually(t, "the second preparation to wait for the template lock", func() bool {
		return waitsOnTheLock(t, ctx, observer, second)
	})
	release()
	for range 2 {
		if err := testwait.Receive(t, "a preparation's answer", answers); err != nil {
			t.Fatalf("a preparation failed: %v", err)
		}
	}
	name, _ := first.readyTemplate(t, r.dsn, held)
	if other, _ := second.readyTemplate(t, r.dsn, held); other != name {
		t.Fatalf("the two preparations answered %s and %s, want one template", name, other)
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("the migration ran %d times, want once", n)
	}
	if got := r.databases(t, testwait.Context(t)); !slices.Equal(got, []string{name}) {
		t.Fatalf("the server holds %v of the test's prefix, want only the template %s and no build", got, name)
	}
	for _, tpl := range []*template{first, second} {
		if by := made(t, tpl.cloneTemplate(t, r.dsn, held)); by != "made" {
			t.Fatalf("a clone of the template holds %q, want what the one migration wrote", by)
		}
	}
}

// A migration that fails leaves neither a database under the template's name nor its build, and
// every later caller of that process gets the same failure without a second run. A later process
// migrates again and clones what it wrote.
func TestAFailedMigrationLeavesNeitherTemplateNorBuild(t *testing.T) {
	t.Parallel()
	r := newTemplateRig(t)
	fault := errors.New("the planted migration failure")
	var failedRuns, runs atomic.Int32
	failing := r.template(firstDigest)
	if _, err := failing.readyTemplate(t, r.dsn, recorded(&failedRuns, "failed", fault)); !errors.Is(err, fault) {
		t.Fatalf("the failing preparation answered %v, want %v", err, fault)
	}
	if left := r.databases(t, testwait.Context(t)); len(left) != 0 {
		t.Fatalf("the failed migration left %v, want neither the template nor its build", left)
	}
	if _, err := failing.readyTemplate(t, r.dsn, recorded(&failedRuns, "failed", fault)); !errors.Is(err, fault) || failedRuns.Load() != 1 {
		t.Fatalf("a later caller of the failed preparation got %v after %d migrations, want the same failure after one", err, failedRuns.Load())
	}
	later := r.template(firstDigest)
	if _, err := later.readyTemplate(t, r.dsn, recorded(&runs, "later", nil)); err != nil {
		t.Fatalf("the later preparation failed: %v", err)
	}
	if n := runs.Load(); n != 1 {
		t.Fatalf("the later preparation migrated %d times, want once", n)
	}
	if by := made(t, later.cloneTemplate(t, r.dsn, recorded(&runs, "later", nil))); by != "later" {
		t.Fatalf("a clone of the later template holds %q, want what its migration wrote", by)
	}
}

// A preparation of a new migration set leaves the login's template of another set in place, and a
// clone of the old one still copies it without migrating again. A clone whose template a reset
// removed (the test drops it as legion-testpg reset would) makes it again once, and copies it.
func TestATemplateStaysUntilAResetAndAfterOneIsMadeAgain(t *testing.T) {
	t.Parallel()
	r := newTemplateRig(t)
	var oldRuns, newRuns atomic.Int32
	old := r.template(firstDigest)
	oldMigration := recorded(&oldRuns, "old", nil)
	oldName, err := old.readyTemplate(t, r.dsn, oldMigration)
	if err != nil {
		t.Fatalf("the old preparation failed: %v", err)
	}
	newName, err := r.template(secondDigest).readyTemplate(t, r.dsn, recorded(&newRuns, "new", nil))
	if err != nil {
		t.Fatalf("the new preparation failed: %v", err)
	}
	want := []string{oldName, newName}
	slices.Sort(want)
	if got := r.databases(t, testwait.Context(t)); !slices.Equal(got, want) {
		t.Fatalf("after a preparation of another migration set the server holds %v of the test's prefix, want both templates %v", got, want)
	}
	if by := made(t, old.cloneTemplate(t, r.dsn, oldMigration)); by != "old" || oldRuns.Load() != 1 {
		t.Fatalf("a clone of the old template holds %q after %d migrations, want %q after one", by, oldRuns.Load(), "old")
	}
	reset, cancel := testwait.TeardownContext(t)
	defer cancel()
	if err := dropOn(reset, r.dsn, oldName); err != nil {
		t.Fatalf("drop the old template as a reset would: %v", err)
	}
	if by := made(t, old.cloneTemplate(t, r.dsn, oldMigration)); by != "old" || oldRuns.Load() != 2 {
		t.Fatalf("a clone of the removed template holds %q after %d migrations, want %q after a second", by, oldRuns.Load(), "old")
	}
}

// A build a process left when it died before renaming it is dropped by the next preparation, which
// leaves only the template it made.
func TestALeftoverBuildIsDroppedByTheNextPreparation(t *testing.T) {
	t.Parallel()
	r := newTemplateRig(t)
	leftover := r.leaveBuild(t)
	var runs atomic.Int32
	name, err := r.template(firstDigest).readyTemplate(t, r.dsn, recorded(&runs, "made", nil))
	if err != nil {
		t.Fatalf("the preparation failed: %v", err)
	}
	if got := r.databases(t, testwait.Context(t)); !slices.Equal(got, []string{name}) {
		t.Fatalf("after the preparation the server holds %v of the test's prefix, want only the template %s, the leftover build %s dropped", got, name, leftover)
	}
}
