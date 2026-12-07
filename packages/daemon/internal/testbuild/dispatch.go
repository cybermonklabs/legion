package testbuild

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// dispatchTemplate is the database every Dispatch database a test takes (DispatchDatabase) is a
// file copy of: an empty database brought to Dispatch's schema by this process's cmd/dispatch
// (MigrateDispatchDatabase) and kept on the server under the name Dispatch's migration files and
// the login give it (template). The migration files alone fix what it holds: the migration command
// also reads the store's block schema into memory (schemanodes.InstallFromStore), which writes
// nothing.
// Its prefix is not storetest's dispatch_template_, so a leftover of either is never taken for the
// other's.
//
// It has no initializer: DispatchDatabase gives it its prefix, clones and digest at its first call
// (dispatchTemplateSpec). The package's initializer then runs none of this file's code, so a test
// binary that links testbuild and takes no Dispatch database reaches none of it, which keptfaults
// reads from each package's init.
var (
	dispatchTemplate     template
	dispatchTemplateSpec sync.Once
)

// DispatchDatabase is a database of t's own on LEGION_TEST_PG_DSN's server, a clone of the Dispatch
// template dropped when t ends, as the plain URL a child process reads: cmd/dispatch's store.Open
// refuses a URL that sets pool_max_conns (testdb.DatabaseURL). A Dispatch server started on it finds every
// migration applied. It skips t where LEGION_TEST_PG_DSN is unset. It takes this process's
// cmd/dispatch (EnvoyBinary), which builds the template where the server holds none of these
// migrations for this login.
func DispatchDatabase(t testing.TB) string {
	t.Helper()
	dsn := os.Getenv("LEGION_TEST_PG_DSN")
	if dsn == "" {
		t.Skip(testdb.SkipMessage)
	}
	binary := EnvoyBinary(t, "./cmd/dispatch")
	dispatchTemplateSpec.Do(func() {
		dispatchTemplate.prefix = "daemon_dispatch_template"
		dispatchTemplate.clones = "dispatch_scratch_test"
		dispatchTemplate.digest = dispatchMigrationsDigest
	})
	return dispatchTemplate.cloneTemplate(t, dsn, func(ctx context.Context, plainURL string) error {
		return MigrateDispatchDatabase(ctx, binary, plainURL)
	})
}

// dispatchMigrationsDigest is the SHA-256, in hex, of Dispatch's migration files as its store embeds
// them (packages/envoy/internal/dispatch/store, //go:embed all:migrations), read from the checkout
// testbuild builds (envoyModule): every file under migrations, those whose names start with . or _
// among them, by its path, length and bytes in path order, as the broker's store.MigrationsDigest
// digests its own (packages/envoy/internal/cipher/store). This module cannot import Envoy's
// internal packages, so it reads the files from disk. The same set digests the same, and any edit
// to it moves the digest.
func dispatchMigrationsDigest() (string, error) {
	module, err := envoyModule()
	if err != nil {
		return "", err
	}
	store := os.DirFS(filepath.Join(module, "internal", "dispatch", "store"))
	digest := sha256.New()
	err = fs.WalkDir(store, "migrations", func(path string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		data, err := fs.ReadFile(store, path)
		if err != nil {
			return err
		}
		fmt.Fprintf(digest, "%s\x00%d\x00", path, len(data))
		digest.Write(data)
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("digest Dispatch's migrations: %w", err)
	}
	return hex.EncodeToString(digest.Sum(nil)), nil
}

// template is a database brought once to one migration set's schema and kept on the server, which
// each test takes a file copy of (cloneTemplate), as the broker's storetest keeps its own
// (packages/envoy/internal/cipher/store/storetest, makeTemplate). Its name is <prefix>_<16 hex
// digits of the digest>_<loginKey of the login>, so each login and migration set has a template of
// its own: Postgres copies a database only for its owner, a superuser, or where the database is
// marked a template, and a copy keeps its template's owner of schema and tables.
//
// No process drops a whole template, since none could while another copies it, so no clone waits
// for a process's end and no package needs a TestMain for it. CI's Postgres service ends with its
// job. A server that outlives runs (a pod's) keeps one template for each migration set and login,
// which `legion-testpg reset` removes.
//
// A process finds or makes it once (readyTemplate) and keeps the answer, a failure included, for
// every later clone. A clone that finds it gone, because a reset removed it, makes it again once.
//
// Its methods carry names no other declaration in the module's reach carries (cloneTemplate, not
// clone): keptfaults counts a call of a method name as a call of each declaration of that name, so
// a short name such as forget or make would make callers of tests that never clone a template.
type template struct {
	// prefix starts the template's name and its builds' names.
	prefix string
	// clones starts each clone's name (testdb.RandomName).
	clones string
	// digest is the migration set's SHA-256, in hex.
	digest func() (string, error)

	// mu guards what readyTemplate found: server, the DSN of its first call, which every clone is
	// made on; name, the template's name, "" until readyTemplate found or made it; and err, what
	// readyTemplate failed with, which every later caller fails with too.
	mu     sync.Mutex
	server string
	name   string
	err    error
}

// migration brings the empty database plainURL names to a template's migration set, closing every
// connection it opened before it returns: Postgres renames and copies no database a session is in.
type migration func(ctx context.Context, plainURL string) error

// templateDatabase is the database of the server every template, build and clone here is made,
// renamed and dropped from, and the template's lock is taken in: one every Postgres server has,
// which no template is copied from. Postgres keeps an advisory lock per database, so every process
// takes the lock in this one, whatever database its DSN names.
const templateDatabase = "postgres"

// cloneTemplate is a database of t's own on the server of the template's first readyTemplate, a
// file copy of the template with JIT off (testdb.WithoutJIT), as a plain URL (testdb.DatabaseURL).
// t's cleanup drops it before t ends, on the bound testdb.PlainDatabase's drop takes
// (testwait.TeardownContext): it ends before go test's alarm, and under -timeout 0 too. A copy that
// finds the template gone forgets it, readies it again once and copies once more; any other
// failure, or a second one, fails t.
func (tpl *template) cloneTemplate(t testing.TB, dsn string, migrate migration) string {
	t.Helper()
	name, err := tpl.readyTemplate(t, dsn, migrate)
	if err != nil {
		t.Fatal(err)
	}
	clone, err := tpl.copyTemplate(t, name)
	if gone(err) {
		tpl.forgetTemplate(name)
		if name, err = tpl.readyTemplate(t, dsn, migrate); err != nil {
			t.Fatal(err)
		}
		clone, err = tpl.copyTemplate(t, name)
	}
	if err != nil {
		t.Fatal(err)
	}
	return clone
}

// readyTemplate answers the template's name, which its first call, and its first call after
// forgetTemplate, finds or makes (findOrBuildTemplate), and every other call answers as that one
// did, a failure included. The first call's dsn names the server for good. A call waits behind one
// under way.
func (tpl *template) readyTemplate(t testing.TB, dsn string, migrate migration) (string, error) {
	tpl.mu.Lock()
	defer tpl.mu.Unlock()
	if tpl.name != "" || tpl.err != nil {
		return tpl.name, tpl.err
	}
	if tpl.server == "" {
		tpl.server = dsn
	}
	tpl.name, tpl.err = tpl.findOrBuildTemplate(t, migrate)
	return tpl.name, tpl.err
}

// forgetTemplate makes the next readyTemplate find or make the template again where readyTemplate
// last answered name, a template a copy found gone. Copies that find it gone at once make it again
// once: the first to forget it resets readyTemplate's answer, and every other finds that answer
// already moved on.
func (tpl *template) forgetTemplate(name string) {
	tpl.mu.Lock()
	defer tpl.mu.Unlock()
	if tpl.name == name {
		tpl.name = ""
	}
}

// buildLockText is the text whose hashtext keys the template's session advisory lock: one per
// prefix, the same for every login, so that no two processes of any logins build a template of one
// prefix at once, and a build of another prefix never waits on it.
func (tpl *template) buildLockText() string {
	return "legion testbuild template " + tpl.prefix
}

// loginKey is the first 12 hex digits of the SHA-256 of login, the part of the template's name, and
// of its builds' names, that is the login's own, as storetest's loginKey is: the login's name may
// hold any character and run to 63 bytes, where its hash keeps the names identifier-safe and short.
// daemon_dispatch_template_<16 hex>_<12 hex> is 54 bytes, and a build's
// daemon_dispatch_template_build_<12 hex>_<16 hex> (testdb.RandomName) is 60, within Postgres's 63.
func loginKey(login string) string {
	sum := sha256.Sum256([]byte(login))
	return hex.EncodeToString(sum[:6])
}

// findOrBuildTemplate finds or makes the template and answers its name, as storetest's makeTemplate
// does. A database of the template's name appears only through the rename that ends a build, once
// the build is whole, so one it finds is used without the lock. Otherwise it takes the template's
// session advisory lock (buildLockText) on its connection to the server's templateDatabase, which
// holds it until that connection closes, and looks again, since another process may have finished
// the template meanwhile. Under the lock, where the template is still missing, it drops the builds
// of the prefix that this login's processes died before renaming, and never a whole template. Then
// it builds the template under a name of its own, migrates it, ends every client session in it and
// closes it to connections (Postgres renames and copies no database a session is in), and renames
// it.
//
// Every statement, the wait for the lock among them, runs on testwait.Context(t): a holder that
// never lets the lock go fails t naming the lock, 30 s before the test binary's deadline, rather
// than at go test's alarm. A build that fails is dropped (abandonBuild), and one a dead process
// left is dropped by the next build.
func (tpl *template) findOrBuildTemplate(t testing.TB, migrate migration) (string, error) {
	digest, err := tpl.digest()
	if err != nil {
		return "", err
	}
	admin, err := testdb.DatabaseURL(tpl.server, templateDatabase)
	if err != nil {
		return "", err
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", fmt.Errorf("connect to the %s database of the template's server: %w", templateDatabase, err)
	}
	// Closing the connection lets the template's lock go, whatever happens below.
	defer conn.Close(context.Background())
	// The login owns every database made below, and every copy is made as it.
	var login string
	if err := conn.QueryRow(ctx, "select current_user").Scan(&login); err != nil {
		return "", fmt.Errorf("read the login of the template's server: %w", err)
	}
	key := loginKey(login)
	name := tpl.prefix + "_" + digest[:16] + "_" + key
	builds := tpl.prefix + "_build_" + key
	// find answers name where the template is on the server, and "" where it is not.
	find := func() (string, error) {
		var found bool
		if err := conn.QueryRow(ctx, "select exists (select from pg_database where datname = $1)", name).Scan(&found); err != nil {
			return "", fmt.Errorf("look for the template %s: %w", name, err)
		}
		if !found {
			return "", nil
		}
		return name, nil
	}
	if found, err := find(); err != nil || found != "" {
		return found, err
	}
	if _, err := conn.Exec(ctx, "select pg_advisory_lock(hashtext($1))", tpl.buildLockText()); err != nil {
		return "", fmt.Errorf("wait for the template lock (session advisory lock hashtext('%s') on the server's %s database): %w",
			tpl.buildLockText(), templateDatabase, err)
	}
	if found, err := find(); err != nil || found != "" {
		return found, err
	}
	// Builds of the prefix are made only under the lock, so a build of this login on the server now
	// is one whose process died before it renamed it. Only a database's owner or a superuser may drop
	// it, so another login's builds are that login's to drop when it next builds.
	rows, err := conn.Query(ctx, `select datname from pg_database
		where datdba = (select oid from pg_roles where rolname = current_user) and datname ~ $1`, "^"+builds+"_[0-9a-f]{16}$")
	if err != nil {
		return "", fmt.Errorf("list this login's unfinished builds of %s: %w", tpl.prefix, err)
	}
	leftovers, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return "", fmt.Errorf("list this login's unfinished builds of %s: %w", tpl.prefix, err)
	}
	for _, leftover := range leftovers {
		if err := testdb.Drop(ctx, conn, leftover); err != nil {
			return "", fmt.Errorf("drop the unfinished template build %s: %w", leftover, err)
		}
	}
	build, err := testdb.RandomName(builds)
	if err != nil {
		return "", err
	}
	if _, err := conn.Exec(ctx, "create database "+build+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("make the template build %s: %w", build, err)
	}
	// The migration runs as production's does, with JIT off. Each clone takes the setting itself
	// (copyTemplate), since a copy does not keep its template's settings.
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(build)); err != nil {
		return "", tpl.abandonBuild(t, build, fmt.Errorf("turn JIT off on the template build %s: %w", build, err))
	}
	plain, err := testdb.DatabaseURL(tpl.server, build)
	if err != nil {
		return "", tpl.abandonBuild(t, build, err)
	}
	if err := migrate(ctx, plain); err != nil {
		return "", tpl.abandonBuild(t, build, fmt.Errorf("migrate the template build %s: %w", build, err))
	}
	// The terminate ends only client sessions: a login that is not a superuser may not end an
	// autovacuum worker, which can visit a build its migration has just filled. The rename ends
	// those itself, waiting up to 5 s for each (RenameDatabase, through CountOtherDBBackends).
	for _, statement := range []string{
		"select pg_terminate_backend(pid) from pg_stat_activity where datname = '" + build + "' and pid <> pg_backend_pid() and backend_type = 'client backend'",
		"alter database " + build + " with allow_connections false",
		"alter database " + build + " rename to " + name,
	} {
		if _, err := conn.Exec(ctx, statement); err != nil {
			return "", tpl.abandonBuild(t, build, fmt.Errorf("finish the template (%s): %w", statement, err))
		}
	}
	return name, nil
}

// abandonBuild drops build, which findOrBuildTemplate began and cannot finish, on
// testwait.TeardownContext's bound, since findOrBuildTemplate's context may be what ended, and
// answers failure, with the drop's error joined to it where the drop failed too. A build the drop
// leaves is dropped by the login's next build (findOrBuildTemplate).
func (tpl *template) abandonBuild(t testing.TB, build string, failure error) error {
	ctx, cancel := testwait.TeardownContext(t)
	defer cancel()
	if err := dropOn(ctx, tpl.server, build); err != nil {
		return errors.Join(failure, fmt.Errorf("drop the unfinished template build %s: %w", build, err))
	}
	return failure
}

// copyTemplate makes a file copy of the template name on the template's server, its drop
// registered with t (cloneTemplate), and answers its plain URL. Each call has a connection of its
// own, closed before it returns, so nothing of the server stays open between tests.
func (tpl *template) copyTemplate(t testing.TB, name string) (string, error) {
	t.Helper()
	admin, err := testdb.DatabaseURL(tpl.server, templateDatabase)
	if err != nil {
		return "", err
	}
	clone, err := testdb.RandomName(tpl.clones)
	if err != nil {
		return "", err
	}
	plain, err := testdb.DatabaseURL(tpl.server, clone)
	if err != nil {
		return "", err
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return "", fmt.Errorf("connect to the %s database of the template's server: %w", templateDatabase, err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(ctx, "create database "+clone+" template "+name+" strategy file_copy"); err != nil {
		return "", fmt.Errorf("clone %s from the template %s: %w", clone, name, err)
	}
	t.Cleanup(func() {
		ctx, cancel := testwait.TeardownContext(t)
		defer cancel()
		if err := dropOn(ctx, tpl.server, clone); err != nil {
			t.Errorf("drop the clone %s: %v", clone, err)
		}
	})
	if _, err := conn.Exec(ctx, testdb.WithoutJIT(clone)); err != nil {
		return "", fmt.Errorf("turn JIT off on the clone %s: %w", clone, err)
	}
	return plain, nil
}

// gone reports whether err is Postgres's answer that a database does not exist (3D000): a template
// another process dropped, for a copy.
func gone(err error) bool {
	var postgres *pgconn.PgError
	return errors.As(err, &postgres) && postgres.Code == "3D000"
}

// dropOn drops name on the server dsn names (testdb.Drop), on a connection of its own to its
// templateDatabase.
func dropOn(ctx context.Context, dsn, name string) error {
	admin, err := testdb.DatabaseURL(dsn, templateDatabase)
	if err != nil {
		return err
	}
	conn, err := pgx.Connect(ctx, admin)
	if err != nil {
		return fmt.Errorf("connect to the %s database to drop %s: %w", templateDatabase, name, err)
	}
	defer conn.Close(context.Background())
	return testdb.Drop(ctx, conn, name)
}

// MigrateDispatchDatabase brings the database plainURL names to Dispatch's schema with
// `<binary> backfill-block-ids`, which opens it as a server's boot does (openMigrated): it runs
// Dispatch's migrations (store.Migrate) and reads the store's block schema into memory
// (schemanodes.InstallFromStore, which writes nothing), then finds no document to stamp in a
// database that holds none, and exits 0 with its pool closed, as Postgres requires of a database it
// renames and copies. The command runs in a home of its own, so it reads no envoy.json, and
// DISPATCH_SERVER_URL names an address that nothing serves: the command reads it as the server's
// origin and calls nothing there. The Dispatch template is migrated so; a test that holds a clone
// to a fresh migration migrates its own database with it.
func MigrateDispatchDatabase(ctx context.Context, binary, plainURL string) error {
	home, err := os.MkdirTemp("", "dispatch-migrate-")
	if err != nil {
		return fmt.Errorf("make the home of Dispatch's migration: %w", err)
	}
	defer os.RemoveAll(home)
	command := exec.CommandContext(ctx, binary, "backfill-block-ids")
	command.Dir = home
	command.Env = []string{"HOME=" + home, "DATABASE_URL=" + plainURL, "DISPATCH_SERVER_URL=http://127.0.0.1:1"}
	if output, err := command.CombinedOutput(); err != nil {
		return fmt.Errorf("migrate Dispatch's database (dispatch backfill-block-ids): %v\n%s", err, output)
	}
	return nil
}
