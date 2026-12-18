package storetest

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testtmp"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testservicetiming"
)

// ownServerPort is the port a server of ownServer's is told. It binds no TCP port, since the
// server listens on no TCP address: it names the server's socket file, .s.PGSQL.5432, in a
// directory no other server uses, so every such server can have the same one.
const ownServerPort = 5432

// ownServer starts a Postgres server of t's own and returns its URL as the server's superuser,
// postgres, naming its postgres database: for a test whose server no other test binary may reach,
// such as one that holds a lock every broker test binary on a shared server takes. The programs
// are initdb and postgres of PostgreSQL pgmigrate.MinServerMajor or later, since t runs the
// broker's migrations on the server (serverPrograms), which TestMain finds once for the test
// binary, from the pinned archive when BROKER_TEST_POSTGRES is set and from the host otherwise.
// Host programs missing from every place serverPrograms looks, or a process that runs as root,
// which both programs refuse, skip t, naming why, and fail t on GitHub Actions
// (testdb.SkipOutsideCI). Host programs that are there but each of an older major fail t
// everywhere, naming what each place gave, and so does an invalid archive configuration.
//
// The data directory, data under t.TempDir(), is a copy of the test binary's one untouched data
// directory, which TestMain has initdb make before any test runs (main_test.go), with trust
// authentication, UTF8 and the C locale whatever the machine's is, syncing nothing to disk
// (--no-sync). The copy is there because the tests that call ownServer run in parallel from
// the binary's start, so an initdb of each one's own, or a lazy one run by the first test to ask,
// would be paid inside a test: in an issue pod initdb took about 0.8 s, the copy about
// 0.15 s. An initdb that failed fails t with what initdb wrote. postgres runs as a child of the
// test process with fsync off, listening on no TCP address (listen_addresses is empty) and on one
// unix socket, in a directory from testtmp.Dir, since a socket under t.TempDir() can pass the
// helper's socket-path limit (docs/testing.md, "Unix sockets in Go tests"). That directory is the
// test's alone (mode 0700), and the URL goes to no other binary. What postgres writes is kept, and
// printed when t has failed. ownServer returns once a connection to the postgres database succeeds
// (testwait.Until, whose failure names the last error), and fails t at once where postgres exits
// first. When t ends, a cleanup sends postgres SIGINT, its fast shutdown, waits for it to exit
// (testwait.Receive) and fails t unless it exited cleanly; the two directories go after it.
//
// A test binary that ends without running t's cleanups, killed or ended by go test's alarm
// (-timeout), sends postgres no SIGINT and removes neither directory. On Linux postgres stops with
// it all the same: it starts with SIGINT as its parent-death signal (startServer), which the kernel
// sends it when the thread that started it ends, as each of the binary's threads does when the
// binary ends; the two directories are left, and so is TestMain's untouched one. On any other
// system postgres keeps running, fsync off, until someone stops it.
// pgrep -f 'postgres -D .*/data -p 5432 -c listen_addresses=' prints the pid of each such server
// still running, kill -INT <pid> stops one as the cleanup does, and ps -o command= -p <pid> shows
// its data directory after -D: data in t.TempDir(), under TMPDIR (GOTMPDIR where that is set) in a
// directory named for the test. That directory, and the socket directory after
// unix_socket_directories=, can go once postgres has exited.
//
// The URL has no host in its authority and names the socket directory in its host pair, which
// pgx reads as a unix socket's directory, so testdb.DatabaseURL and testdb.DatabaseOn, which
// replace the path and keep the other pairs byte for byte, name the server's other databases.
// Every connect to it waits until the test binary's deadline (testdb.WithConnectDeadline), as one
// to serverURL's does.
// The timing file holds this server's copy and preparation through startServer's return as
// process-start, and that return through its first successful connection as process-ready,
// with the server's own pid; TestMain's once-per-binary initdb is process-prepare instead.
func ownServer(t *testing.T) url.URL {
	t.Helper()
	var unavailable serverUnavailable
	if errors.As(ownServerErr, &unavailable) {
		testdb.SkipOutsideCI(t, "%s", unavailable)
	}
	if ownServerErr != nil {
		t.Fatal(ownServerErr)
	}
	began := time.Now()
	data := filepath.Join(t.TempDir(), "data")
	// Every copy of the untouched directory has the cluster's one system identifier, which only
	// replication reads, and none of these servers replicates, so each copy is a cluster of its own.
	if err := os.CopyFS(data, os.DirFS(pristineData)); err != nil {
		t.Fatalf("copy the test binary's untouched data directory %s: %v", pristineData, err)
	}
	// postgres refuses a data directory that others may enter or its group may write, and CopyFS
	// makes each directory 0777 less the umask; 0700 is the mode initdb gives it.
	if err := os.Chmod(data, 0o700); err != nil {
		t.Fatalf("make the copy of the untouched data directory its owner's alone: %v", err)
	}
	port := strconv.Itoa(ownServerPort)
	sockets := testtmp.Dir(t, ".s.PGSQL."+port)
	server := exec.Command(ownServerPostgres, "-D", data, "-p", port,
		"-c", "listen_addresses=", "-c", "unix_socket_directories="+sockets, "-c", "fsync=off",
		"-c", "pg_textsearch.compress_segments=off")
	// One writer for both, so exec copies them through one pipe on one goroutine; it is read only
	// once that goroutine is done, after the process has exited.
	var output bytes.Buffer
	server.Stdout, server.Stderr = &output, &output
	if err := startServer(server); err != nil {
		t.Fatalf("start %s: %v", ownServerPostgres, err)
	}
	started := time.Now()
	// exited is closed once postgres has exited, with exit its Wait's answer.
	exited := make(chan struct{})
	var exit error
	go func() {
		exit = server.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		if err := server.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			t.Errorf("send the test's own Postgres server SIGINT: %v", err)
		}
		testwait.Receive(t, "the test's own Postgres server to exit after SIGINT, its fast shutdown", exited)
		if exit != nil {
			t.Errorf("the test's own Postgres server exited with %v", exit)
		}
		if t.Failed() {
			t.Logf("the test's own Postgres server wrote:\n%s", &output)
		}
	})
	own := url.URL{
		Scheme: "postgres",
		User:   url.User("postgres"),
		Path:   "/postgres",
		// url.QueryEscape writes a space as a plus, which pgx, as libpq, reads as a plus.
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(sockets), "+", "%20") + "&port=" + port,
	}
	raw := testdb.WithConnectDeadline(t, own.String())
	ctx := context.Background()
	var ready time.Time
	testwait.Until(t, "the test's own Postgres server to take a connection to its postgres database", func() (error, bool) {
		select {
		case <-exited:
			t.Fatalf("the test's own Postgres server exited before it took a connection: %v", exit)
		default:
		}
		conn, err := pgx.Connect(ctx, raw)
		if err != nil {
			return err, false
		}
		ready = time.Now()
		conn.Close(ctx)
		return nil, true
	})
	if err := testservicetiming.Process("postgres", server.Process.Pid, began, started, ready, testservicetiming.Server(testdb.Endpoint(own.String()))); err != nil {
		t.Fatal(err)
	}
	bounded, err := url.Parse(raw)
	if err != nil {
		t.Fatal("the URL of the test's own Postgres server does not parse")
	}
	return *bounded
}

// serverUnavailable is why no Postgres server of a test's own can start on this machine: no place
// serverPrograms looks in that gives both server programs, or a process that runs as root, which
// both programs refuse. ownServer skips its test with it, and fails the test with it on GitHub
// Actions (testdb.SkipOutsideCI), where an error of any other kind fails the test everywhere, as
// serverPrograms' answer that every server it found is older than the broker's migrations run on.
type serverUnavailable string

func (reason serverUnavailable) Error() string { return string(reason) }

// postgresEnv optionally names the runfiles path of the pinned PostgreSQL 18's bin/postgres.
// An opted-in target supplies $(rlocationpath //bazel/postgres:bin_postgres) and that archive's
// tree in data. With no variable, serverPrograms keeps the host lookup.
const postgresEnv = "BROKER_TEST_POSTGRES"

// postgresLibraries holds a directory <major>/bin for each PostgreSQL server major that Debian's
// and Ubuntu's postgresql-<major> installed, each with its initdb and postgres, off the PATH. It
// is a variable so that a test can point serverPrograms at a directory of its own.
var postgresLibraries = "/usr/lib/postgresql"

// serverPrograms is the paths of initdb and postgres of one PostgreSQL major, from one place, of
// pgmigrate.MinServerMajor or later: each server of a test's own runs the broker's migrations,
// which fail on an older one. With postgresEnv present they come only from the test's runfiles,
// under RUNFILES_DIR or TEST_SRCDIR, with initdb beside postgres so both are of one release, and
// missing or invalid archive inputs are errors, never a host lookup. Otherwise it looks first in
// the directory pg_config --bindir names where pg_config is on the PATH, as on a Debian or Ubuntu
// machine, whose server programs are off the PATH, and at the two the PATH gives where it is not;
// then in each postgresLibraries/<major>/bin, newest major first, where Debian and Ubuntu install
// each server major. It takes the first place that gives both programs and whose postgres prints
// a major of the floor or later for --version.
//
// Where no place gives both programs, the answer is a serverUnavailable naming what each place
// lacks. Where a place gives both but none prints such a major, it is an error naming the floor and
// what each place gave, which fails the test everywhere rather than skipping it: the machine has a
// server, one the migrations refuse, and a skip would count as a pass that ran nothing. A
// pg_config whose --bindir fails is an error too. TestMain looks them up once for the test binary
// (makePristineData) and keeps either answer for ownServer to report.
func serverPrograms() (initdb, postgres string, err error) {
	if rel, configured := os.LookupEnv(postgresEnv); configured {
		root := os.Getenv("RUNFILES_DIR")
		if root == "" {
			root = os.Getenv("TEST_SRCDIR")
		}
		switch {
		case !filepath.IsLocal(filepath.FromSlash(rel)):
			return "", "", fmt.Errorf("%s must name a relative path inside the test's runfiles", postgresEnv)
		case root == "":
			return "", "", fmt.Errorf("%s is set, but neither RUNFILES_DIR nor TEST_SRCDIR is set", postgresEnv)
		}
		postgres = filepath.Join(root, filepath.FromSlash(rel))
		initdb = filepath.Join(filepath.Dir(postgres), "initdb")
		for _, program := range []string{initdb, postgres} {
			info, err := os.Stat(program)
			switch {
			case err != nil:
				return "", "", fmt.Errorf("the pinned PostgreSQL 18 in the test's runfiles: %w", err)
			case !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0:
				return "", "", fmt.Errorf("the pinned PostgreSQL 18 in the test's runfiles: %s is not an executable file", program)
			}
		}
		return initdb, postgres, nil
	}
	major := regexp.MustCompile(`\(PostgreSQL\) (\d+)`)
	var tried []string
	// givesBoth is whether some place gave both programs, whatever its postgres printed.
	givesBoth := false
	// take answers the two programs find gives, as the place from, where it gives both and its
	// postgres runs and prints a major of the floor or later for --version. Where it does not, it
	// adds from to tried, with the program it lacks or what its postgres printed.
	take := func(from string, find func(name string) (string, error)) (string, string, bool) {
		var paths []string
		for _, name := range []string{"initdb", "postgres"} {
			path, err := find(name)
			if err != nil {
				tried = append(tried, fmt.Sprintf("%s gives no %s (%v)", from, name, err))
				return "", "", false
			}
			paths = append(paths, path)
		}
		givesBoth = true
		output, err := exec.Command(paths[1], "--version").CombinedOutput()
		printed := strings.TrimSpace(string(output))
		if err != nil {
			tried = append(tried, fmt.Sprintf("%s gives %s, which does not run (%v): %q", from, paths[1], err, printed))
			return "", "", false
		}
		if found := major.FindStringSubmatch(printed); found != nil {
			if serverMajor, err := strconv.Atoi(found[1]); err == nil && serverMajor >= pgmigrate.MinServerMajor {
				return paths[0], paths[1], true
			}
		}
		tried = append(tried, fmt.Sprintf("%s gives %s %q", from, paths[1], printed))
		return "", "", false
	}
	in := func(directory string) func(name string) (string, error) {
		return func(name string) (string, error) { return exec.LookPath(filepath.Join(directory, name)) }
	}

	from, find, pgConfigBin := "PATH", exec.LookPath, ""
	if pgConfig, err := exec.LookPath("pg_config"); err == nil {
		out, err := exec.Command(pgConfig, "--bindir").Output()
		if err != nil {
			var exit *exec.ExitError
			if errors.As(err, &exit) {
				return "", "", fmt.Errorf("%s --bindir: %v: %s", pgConfig, err, exit.Stderr)
			}
			return "", "", fmt.Errorf("%s --bindir: %v", pgConfig, err)
		}
		pgConfigBin = strings.TrimSpace(string(out))
		from, find = fmt.Sprintf("%s (%s --bindir)", pgConfigBin, pgConfig), in(pgConfigBin)
	}
	if initdb, postgres, ok := take(from, find); ok {
		return initdb, postgres, nil
	}
	entries, err := os.ReadDir(postgresLibraries)
	if err != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", postgresLibraries, err))
	}
	var majors []int
	for _, entry := range entries {
		if libraryMajor, err := strconv.Atoi(entry.Name()); err == nil {
			majors = append(majors, libraryMajor)
		}
	}
	slices.Sort(majors)
	slices.Reverse(majors)
	for _, libraryMajor := range majors {
		directory := filepath.Join(postgresLibraries, strconv.Itoa(libraryMajor), "bin")
		// The directory pg_config named was tried first, and would answer the same again.
		if pgConfigBin != "" && filepath.Clean(pgConfigBin) == directory {
			continue
		}
		if initdb, postgres, ok := take(directory, in(directory)); ok {
			return initdb, postgres, nil
		}
	}
	if !givesBoth {
		return "", "", serverUnavailable(fmt.Sprintf("a Postgres server of the test's own needs initdb and postgres from one place, and none gives both: %s",
			strings.Join(tried, "; ")))
	}
	return "", "", fmt.Errorf("a Postgres server of the test's own needs initdb and postgres of PostgreSQL %d or later from one place, the oldest major the broker's migrations run on (pgmigrate.MinServerMajor), and none gives both: %s; install a server of that major or later, which Debian and Ubuntu put in %s/<major>/bin",
		pgmigrate.MinServerMajor, strings.Join(tried, "; "), postgresLibraries)
}
