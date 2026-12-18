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
// are initdb and postgres (serverPrograms), which TestMain finds once for the test binary, from
// the pinned archive when BROKER_TEST_POSTGRES is set and from the host otherwise: there, an
// initdb and a postgres of one major, serverFloor or later, from one directory. No such host
// pair, or a process that runs as root, which both programs refuse, skips t, naming why, and
// fails t on GitHub Actions (testdb.SkipOutsideCI). An invalid archive configuration fails t.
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

// serverUnavailable is why no Postgres server of a test's own can start on this machine: no initdb
// and postgres of one major, serverFloor or later, in one directory (serverSearch.programs), or a
// process that runs as root, which both programs refuse. ownServer skips its test with it, and
// fails the test with it on GitHub Actions (testdb.SkipOutsideCI), where an error of any other
// kind fails the test everywhere.
type serverUnavailable string

func (reason serverUnavailable) Error() string { return string(reason) }

// serverFloor is the oldest PostgreSQL major whose initdb and postgres serverPrograms takes from
// the host, the supported floor: the migrations' index builds pin transaction_timeout, which
// PostgreSQL 17 added (pgmigrate's indexBuildSettings).
const serverFloor = 17

// serverVersionMajor matches the line initdb or postgres prints for --version, such as
// "initdb (PostgreSQL) 18.1", and captures its major, 18.
var serverVersionMajor = regexp.MustCompile(`\(PostgreSQL\) (\d+)`)

// postgresqlLibraries holds a directory <major>/bin for each major of the PostgreSQL server that
// Debian's and Ubuntu's postgresql-<major> installed, each with its initdb and postgres, off the
// PATH.
const postgresqlLibraries = "/usr/lib/postgresql"

// postgresEnv optionally names the runfiles path of the pinned PostgreSQL 18's bin/postgres.
// An opted-in target supplies $(rlocationpath //bazel/postgres:bin_postgres) and that archive's
// tree in data. With no variable, serverPrograms keeps the host lookup.
const postgresEnv = "BROKER_TEST_POSTGRES"

// serverPrograms is the paths of initdb and postgres. With postgresEnv present they come only
// from the test's runfiles, under RUNFILES_DIR or TEST_SRCDIR, with initdb beside postgres so both
// are of one release. Missing or invalid archive inputs are errors, never a host lookup.
// Otherwise it takes them from STORETEST_POSTGRES_BIN when that is nonempty, and else searches
// the machine's PATH and postgresqlLibraries (serverSearch.programs). TestMain calls it once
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
	return serverSearch{directory: os.Getenv("STORETEST_POSTGRES_BIN"), lookPath: exec.LookPath, libraries: postgresqlLibraries}.programs()
}

// serverSearch selects directory alone when nonempty. Otherwise lookPath finds programs as
// exec.LookPath does, and libraries holds <major>/bin directories as postgresqlLibraries does.
// Tests supply their own paths without reading or changing the machine's PATH or installed files.
type serverSearch struct {
	directory string
	lookPath  func(file string) (string, error)
	libraries string
}

// programs takes initdb and postgres from one directory when both run and print one supported major.
// The major must be serverFloor or later. A nonempty directory is the only candidate.
// An invalid explicit pair returns serverUnavailable without discovery.
//
// With no explicit directory, it tries PATH's initdb directory, then pg_config --bindir, then
// libraries/<major>/bin directories, newest first. An older discovered pair hides no newer pair.
// The serverUnavailable names each attempted pair and its versions or execution errors.
// It also names failed discovery lookups. It installs nothing.
func (search serverSearch) programs() (initdb, postgres string, err error) {
	// version answers the program at path and what it prints for --version, or why it does not
	// run, and the major it prints, or 0 where it prints none.
	version := func(path string) (string, int) {
		output, err := exec.Command(path, "--version").Output()
		if err != nil {
			return fmt.Sprintf("%s, none that runs (%v)", path, err), 0
		}
		printed := strings.TrimSpace(string(output))
		found := serverVersionMajor.FindStringSubmatch(printed)
		if found == nil {
			return fmt.Sprintf("%s %q", path, printed), 0
		}
		programMajor, _ := strconv.Atoi(found[1])
		return fmt.Sprintf("%s %q", path, printed), programMajor
	}
	var tried []string
	// take answers whether the initdb and the postgres in directory both run and print one major,
	// serverFloor or later, and sets initdb and postgres to their paths; where they do not, it
	// adds them to tried, as from's pair.
	take := func(from, directory string) bool {
		initdb, postgres = filepath.Join(directory, "initdb"), filepath.Join(directory, "postgres")
		initdbVersion, initdbMajor := version(initdb)
		postgresVersion, postgresMajor := version(postgres)
		if initdbMajor >= serverFloor && postgresMajor == initdbMajor {
			return true
		}
		tried = append(tried, fmt.Sprintf("%s gives %s and %s", from, initdbVersion, postgresVersion))
		return false
	}

	if search.directory != "" {
		directory, err := filepath.Abs(search.directory)
		if err != nil {
			return "", "", serverUnavailable(fmt.Sprintf("resolve STORETEST_POSTGRES_BIN %q: %v", search.directory, err))
		}
		if take("STORETEST_POSTGRES_BIN", directory) {
			return initdb, postgres, nil
		}
		return "", "", serverUnavailable(fmt.Sprintf("the explicitly selected Postgres directory needs an initdb and a postgres of one major, %d or later: %s",
			serverFloor, tried[0]))
	}

	if path, err := search.lookPath("initdb"); err != nil {
		tried = append(tried, fmt.Sprintf("PATH gives no initdb (%v)", err))
	} else if take("PATH", filepath.Dir(path)) {
		return initdb, postgres, nil
	}
	if pgConfig, err := search.lookPath("pg_config"); err != nil {
		tried = append(tried, fmt.Sprintf("PATH gives no pg_config (%v)", err))
	} else if out, err := exec.Command(pgConfig, "--bindir").Output(); err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			tried = append(tried, fmt.Sprintf("%s --bindir fails (%v: %s)", pgConfig, err, bytes.TrimSpace(exit.Stderr)))
		} else {
			tried = append(tried, fmt.Sprintf("%s --bindir fails (%v)", pgConfig, err))
		}
	} else if bin := strings.TrimSpace(string(out)); bin == "" {
		// filepath.Join would make a bare name of each program, which exec looks up on the PATH.
		tried = append(tried, fmt.Sprintf("%s --bindir names no directory", pgConfig))
	} else if take(pgConfig+" --bindir", bin) {
		return initdb, postgres, nil
	}
	entries, readErr := os.ReadDir(search.libraries)
	if readErr != nil {
		tried = append(tried, fmt.Sprintf("%s gives none (%v)", search.libraries, readErr))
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
		if take(search.libraries, filepath.Join(search.libraries, strconv.Itoa(libraryMajor), "bin")) {
			return initdb, postgres, nil
		}
	}
	return "", "", serverUnavailable(fmt.Sprintf("a Postgres server of the test's own needs an initdb and a postgres of one major, %d or later, from one directory, and none gives both: %s",
		serverFloor, strings.Join(tried, "; ")))
}
