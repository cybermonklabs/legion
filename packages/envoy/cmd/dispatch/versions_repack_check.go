package main

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	dispatchversions "github.com/sjawhar/envoy/internal/dispatch/versions"
	"github.com/sjawhar/envoy/pgdsn"
)

// versionsRepackCheckUsage is what `envoy-dispatch versions-repack-check -h` prints.
const versionsRepackCheckUsage = `usage: envoy-dispatch versions-repack-check --source-url-file <path> --pg-bin <dir> [--documents 100] [--min-versions 10000] [--max-text-bytes 32GiB] [--batch-bytes 16MiB] [--connect-for 30m] [--stop-after 2]

Copies the versions of the source database's documents with the most versions into a PostgreSQL
cluster of its own, runs the version pass over the copy, stopping it after --stop-after calls and
starting it again, and compares a manifest of every version before and after. It prints how many
of those documents it copied and how many it left out for size, counts, bytes, read times and
digests, never a version's text, then ok or one differs line for each version that changed or
went missing.

It reads the source on one connection, in short SELECT statements outside any transaction, each
read whole before the copy is written, and sets no setting of the source's session: the source
login's own statement and idle timeouts hold. It prints how many statements it sent and the
longest one. When the source refuses a connection for the login's connection limit, it waits 30 s
and tries again, until --connect-for has passed.

  --source-url-file  a file holding the source database's URL, which no command line carries
  --pg-bin           the directory of PostgreSQL 18's initdb and postgres, whose library holds
                     pg_textsearch and pgvector
  --documents        the most documents to copy, those with the most versions first
  --min-versions     the fewest versions the copy may hold
  --max-text-bytes   the most bytes of text the copy may hold (KiB, MiB, GiB or TiB); a document
                     whose text would pass it is left out, and the next ones are taken
  --batch-bytes      the most stored bytes of the version rows one source statement reads; a
                     larger row is read alone
  --connect-for      how long the command tries to connect while the login's connections are
                     all in use
  --stop-after       the calls of the pass after which it is stopped and started again
`

// sourceURLSetting names the source's URL as a refusal or a connect error names it.
const sourceURLSetting = "the URL --source-url-file names"

// repackRunPrefix begins the name of each run's directory under TMPDIR, and repackSocketPrefix
// the name of a run's socket directory under /tmp, where TMPDIR leaves no room for the socket;
// both end in the same suffix, so a later run finds the one from the other.
const (
	repackRunPrefix    = "versions-repack-check-"
	repackSocketPrefix = "vrc-"
)

// repackSocketBase is where a run's socket directory goes when TMPDIR is too long for it.
const repackSocketBase = "/tmp"

// repackPort names the socket the cluster listens on, .s.PGSQL.5432; it binds no TCP port.
const repackPort = "5432"

// repackDatabase is the name of the scratch database the run makes in its cluster.
const repackDatabase = "repack_check"

// versionsRepackCheck runs `envoy-dispatch versions-repack-check` (versionsRepackCheckUsage): the
// repack check (versions.RepackCheck) of the source's documents, run on a cluster of its own
// (startRepackCluster), so no version's text reaches a server another process uses. It reads the
// source as connectSource connects to it. It stops the cluster and deletes its directories when it
// returns, also on SIGINT or SIGTERM. Exit 0 on ok; 1 when a version differs, a row is left in the
// old form, or the check failed; 2 on a usage error.
func versionsRepackCheck(ctx context.Context, args []string, _ settingValues, out, errOut io.Writer) int {
	flags := flag.NewFlagSet("versions-repack-check", flag.ContinueOnError)
	flags.SetOutput(errOut)
	flags.Usage = func() { repackSay(errOut, "%s", versionsRepackCheckUsage) }
	sourceURLFile := flags.String("source-url-file", "", "a file holding the source database's URL")
	pgBin := flags.String("pg-bin", "", "the directory of PostgreSQL's initdb and postgres")
	documents := flags.Int("documents", 100, "the most documents to copy")
	minVersions := flags.Int("min-versions", 10000, "the fewest versions the copy may hold")
	maxTextBytes := flags.String("max-text-bytes", "32GiB", "the most bytes of text the copy may hold")
	batchBytesFlag := flags.String("batch-bytes", "16MiB", "the most stored bytes one source statement reads")
	connectFor := flags.Duration("connect-for", 30*time.Minute, "how long to try to connect while the login's connections are in use")
	stopAfter := flags.Int("stop-after", 2, "the calls of the pass after which it is stopped and started again")
	if err := flags.Parse(args); err != nil {
		return 2
	}
	if flags.NArg() > 0 {
		repackSay(errOut, "versions-repack-check: unexpected argument %q\n%s", flags.Arg(0), versionsRepackCheckUsage)
		return 2
	}
	textBytes, err := parseByteCount("--max-text-bytes", *maxTextBytes)
	var batchBytes int64
	if err == nil {
		batchBytes, err = parseByteCount("--batch-bytes", *batchBytesFlag)
	}
	switch {
	case *sourceURLFile == "":
		err = errors.New("--source-url-file is required")
	case *pgBin == "":
		err = errors.New("--pg-bin is required")
	case *documents < 1:
		err = fmt.Errorf("--documents %d is below 1", *documents)
	case *minVersions < 0:
		err = fmt.Errorf("--min-versions %d is below 0", *minVersions)
	case *stopAfter < 0:
		err = fmt.Errorf("--stop-after %d is below 0", *stopAfter)
	case *connectFor < 0:
		err = fmt.Errorf("--connect-for %s is below 0", *connectFor)
	}
	if err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 2
	}
	sourceURL, err := readSourceURL(*sourceURLFile)
	if err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 1
	}

	ctx, stop := signal.NotifyContext(ctx, os.Interrupt, syscall.SIGTERM)
	defer stop()
	removeDeadRepackRuns(out, errOut)
	cluster, err := startRepackCluster(ctx, *pgBin)
	if cluster != nil {
		defer cluster.stop(errOut)
	}
	if err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 1
	}
	report, err := runRepackCheck(ctx, cluster, sourceURL, *connectFor, dispatchversions.RepackCheckOptions{
		Documents: *documents, MinVersions: *minVersions, MaxTextBytes: textBytes, BatchBytes: batchBytes, StopAfterCalls: *stopAfter,
	}, errOut)
	writeRepackCheck(out, report, textBytes)
	for _, version := range report.Differing {
		repackSay(out, "versions-repack-check: differs %s\n", version)
	}
	if err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 1
	}
	if len(report.Differing) > 0 {
		return 1
	}
	if report.OldFormAfter > 0 {
		repackSay(out, "versions-repack-check: %d rows are left in the old form\n", report.OldFormAfter)
		return 1
	}
	repackSay(out, "versions-repack-check: ok\n")
	return 0
}

// runRepackCheck makes the scratch database in cluster, migrates it, and runs the repack check
// from the source sourceURL names into it (connectSource, trying for connectFor), with
// versions.Pass at its deployment's limits and a gate that names no process, since no process but
// this one reads the copy. Each document the pass fails is logged on errOut by its artifact id.
func runRepackCheck(ctx context.Context, cluster *repackCluster, sourceURL string, connectFor time.Duration, options dispatchversions.RepackCheckOptions, errOut io.Writer) (dispatchversions.RepackCheckReport, error) {
	var none dispatchversions.RepackCheckReport
	scratchURL, err := cluster.createDatabase(ctx)
	if err != nil {
		return none, err
	}
	database, err := store.Open(ctx, scratchURL)
	if err != nil {
		return none, fmt.Errorf("open the scratch database: %w", err)
	}
	defer database.Pool.Close()
	if err := database.Migrate(ctx); err != nil {
		return none, fmt.Errorf("migrate the scratch database: %w", err)
	}
	scratch, err := store.Connect(ctx, scratchURL, "envoy-dispatch versions-repack-check")
	if err != nil {
		return none, fmt.Errorf("connect to the scratch database: %w", err)
	}
	defer func() { _ = scratch.Close(context.WithoutCancel(ctx)) }()
	connect := func(ctx context.Context) (*pgx.Conn, error) {
		return connectSource(ctx, sourceURL, connectFor, repackConnectWait, errOut)
	}
	logger := slog.New(slog.NewTextHandler(errOut, nil))
	noGate := func(context.Context, dispatchversions.Querier) ([]string, error) { return nil, nil }
	return dispatchversions.RepackCheck(ctx, connect, scratch, options, func(ctx context.Context) (dispatchversions.PassReport, error) {
		return dispatchversions.Pass(ctx, database.Pool, noGate, dispatchversions.DefaultPassLimits, logger)
	})
}

// repackConnectWait is how long connectSource waits after the source refuses a connection for
// its login's connection limit: the read login's rules ask for 30 s or more.
const repackConnectWait = 30 * time.Second

// connectSource connects to the source sourceURL names, named in pg_stat_activity and with no
// setting of its own: a statement the source's login would cancel stays cancelled. It sends
// statements unnamed, so no prepared statement stays on the session. While the source refuses the
// connection for the login's connection limit (SQLSTATE 53300), it waits wait and tries again,
// and gives up, saying how often it tried, once another wait would pass bound.
func connectSource(ctx context.Context, sourceURL string, bound, wait time.Duration, errOut io.Writer) (*pgx.Conn, error) {
	config, err := pgx.ParseConfig(sourceURL)
	if err != nil {
		return nil, pgdsn.ConnectError(sourceURLSetting, sourceURL, err)
	}
	config.RuntimeParams["application_name"] = "envoy-dispatch versions-repack-check"
	config.DefaultQueryExecMode = pgx.QueryExecModeExec
	began := time.Now()
	for tries := 1; ; tries++ {
		conn, err := pgx.ConnectConfig(ctx, config)
		if err == nil {
			return conn, nil
		}
		refused := pgdsn.ConnectError(sourceURLSetting, sourceURL, err)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.TooManyConnections {
			return nil, refused
		}
		if time.Since(began)+wait > bound {
			return nil, fmt.Errorf("gave up connecting to the source after %d tries over %s, as --connect-for %s bounds it: %w", tries, time.Since(began).Round(time.Second), bound, refused)
		}
		repackSay(errOut, "versions-repack-check: the source refused try %d for the login's connection limit; trying again in %s\n", tries, wait)
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
	}
}

// writeRepackCheck prints report's selection of the documents under maxTextBytes, its counts, its
// statements on the source, bytes, read times and digests, which hold no text: the selection once
// the documents were read, the counts and the rest once a copy was made, the statements once one
// was sent.
func writeRepackCheck(out io.Writer, report dispatchversions.RepackCheckReport, maxTextBytes int64) {
	if report.Candidates > 0 {
		repackSay(out, "versions-repack-check: candidates=%d copied=%d left_out_for_size=%d max_text_bytes=%d\n",
			report.Candidates, report.Documents, report.LeftOutForSize, maxTextBytes)
	}
	if report.Documents > 0 {
		repackSay(out, "versions-repack-check: documents=%d versions=%d old_form_before=%d old_form_after=%d changed=%d longest_equal_run=%d\n",
			report.Documents, report.Versions, report.OldFormBefore, report.OldFormAfter, report.Changed, report.LongestEqualRun)
	}
	if report.SourceStatements > 0 {
		repackSay(out, "versions-repack-check: source_statements=%d longest_source_statement=%s scratch_writes=%s\n",
			report.SourceStatements, report.LongestSourceStatement, report.ScratchWrites)
	}
	if report.Documents == 0 {
		return
	}
	repackSay(out, "versions-repack-check: text_bytes_before=%d text_bytes_after=%d live_text_bytes_before=%d live_text_bytes_after=%d\n",
		report.TextBytesBefore, report.TextBytesAfter, report.LiveTextBytesBefore, report.LiveTextBytesAfter)
	repackSay(out, "versions-repack-check: longest_run_read_p95=%s longest_run_read_max=%s\n",
		report.LongestRunReadP95, report.LongestRunReadMax)
	repackSay(out, "versions-repack-check: digest_before=%s digest_after=%s\n", report.DigestBefore, report.DigestAfter)
}

// repackSay writes the command's output on w; output it cannot write changes no outcome of the
// check.
func repackSay(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

// parseByteCount reads value, the value of flagName, as a positive whole number of bytes, with an
// optional suffix KiB, MiB, GiB or TiB.
func parseByteCount(flagName, value string) (int64, error) {
	number, unit := value, int64(1)
	for _, suffix := range []struct {
		name string
		size int64
	}{{"KiB", 1 << 10}, {"MiB", 1 << 20}, {"GiB", 1 << 30}, {"TiB", 1 << 40}} {
		if trimmed, ok := strings.CutSuffix(value, suffix.name); ok {
			number, unit = trimmed, suffix.size
			break
		}
	}
	n, err := strconv.ParseInt(number, 10, 64)
	if err != nil || n <= 0 || n > math.MaxInt64/unit {
		return 0, fmt.Errorf("%s %q is no positive whole number of bytes, KiB, MiB, GiB or TiB, such as 8GiB", flagName, value)
	}
	return n * unit, nil
}

// readSourceURL reads the source's URL from the file path names. No error names the path, which
// may be a URL pasted in its place, or the file's contents: a refused URL is named by
// sourceURLSetting alone (pgdsn.Refusal).
func readSourceURL(path string) (string, error) {
	content, err := os.ReadFile(path)
	if err != nil {
		var pathErr *fs.PathError
		if errors.As(err, &pathErr) {
			err = pathErr.Err
		}
		return "", fmt.Errorf("cannot read the file --source-url-file names: %w", err)
	}
	sourceURL := strings.TrimSpace(string(content))
	if sourceURL == "" {
		return "", errors.New("the file --source-url-file names holds no URL")
	}
	if err := pgdsn.Refusal(sourceURLSetting, sourceURL); err != nil {
		return "", err
	}
	return sourceURL, nil
}

// repackCluster is a run's own PostgreSQL cluster: its directory under TMPDIR, which holds the data
// directory, the server's log and, where it fits, the socket's directory; the socket's directory;
// the directory's lock, which marks the run alive (repackRunGone); and the server, with its exit.
type repackCluster struct {
	dir, socket string
	lock        *os.File
	server      *exec.Cmd
	exited      chan struct{}
	exit        error
}

// startRepackCluster makes a run's directory under TMPDIR, mode 0700, and its socket directory
// beside the data, or under /tmp where TMPDIR leaves the socket's path past repackSocketPathMax,
// as testtmp.Dir decides; it runs initdb from pgBin there, and starts postgres as this process's
// child, listening on no TCP address and on one unix socket, with pg_textsearch preloaded, as
// packages/envoy/scripts/corpus-copy.sh starts its own, and writing its log inside the directory.
// It answers once a connection to the postgres database succeeds. The cluster it answers, even
// beside an error, is the caller's to stop.
func startRepackCluster(ctx context.Context, pgBin string) (*repackCluster, error) {
	dir, err := os.MkdirTemp(os.TempDir(), repackRunPrefix)
	if err != nil {
		return nil, fmt.Errorf("make the cluster's directory: %w", err)
	}
	cluster := &repackCluster{dir: dir}
	if cluster.lock, err = os.Open(dir); err != nil {
		return cluster, fmt.Errorf("open the cluster's directory: %w", err)
	}
	if err := syscall.Flock(int(cluster.lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return cluster, fmt.Errorf("lock the cluster's directory: %w", err)
	}
	socketName := ".s.PGSQL." + repackPort
	cluster.socket = filepath.Join(dir, "socket")
	if len(filepath.Join(cluster.socket, socketName)) > repackSocketPathMax {
		cluster.socket = filepath.Join(repackSocketBase, repackSocketPrefix+strings.TrimPrefix(filepath.Base(dir), repackRunPrefix))
	}
	if len(filepath.Join(cluster.socket, socketName)) > repackSocketPathMax {
		return cluster, fmt.Errorf("no directory leaves room for the socket's path within the %d bytes a unix socket path holds: %s is too long", repackSocketPathMax, cluster.socket)
	}
	if err := os.Mkdir(cluster.socket, 0o700); err != nil {
		return cluster, fmt.Errorf("make the socket's directory: %w", err)
	}

	data := filepath.Join(dir, "data")
	var initdbOutput bytes.Buffer
	initdb := exec.CommandContext(ctx, filepath.Join(pgBin, "initdb"), "-D", data, "-U", "postgres",
		"--auth=trust", "--encoding=UTF8", "--no-locale", "--no-sync")
	initdb.Stdout, initdb.Stderr = &initdbOutput, &initdbOutput
	if err := initdb.Run(); err != nil {
		return cluster, fmt.Errorf("%s: %w\n%s", initdb.Path, err, &initdbOutput)
	}
	logPath := filepath.Join(dir, "postgres.log")
	log, err := os.OpenFile(logPath, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return cluster, fmt.Errorf("make the server's log: %w", err)
	}
	defer func() { _ = log.Close() }()
	// No autovacuum: an ANALYZE it runs beside the check's VACUUM FULL holds a snapshot that keeps
	// the pass's dead rows, which the byte reading after the pass would count.
	server := exec.Command(filepath.Join(pgBin, "postgres"), "-D", data, "-p", repackPort,
		"-c", "listen_addresses=", "-c", "unix_socket_directories="+cluster.socket,
		"-c", "shared_preload_libraries=pg_textsearch", "-c", "pg_textsearch.compress_segments=off",
		"-c", "dynamic_shared_memory_type=mmap", "-c", "fsync=off", "-c", "full_page_writes=off",
		"-c", "wal_level=minimal", "-c", "max_wal_senders=0", "-c", "autovacuum=off")
	server.Stdout, server.Stderr = log, log
	if err := startRepackServer(server); err != nil {
		return cluster, fmt.Errorf("start %s: %w", server.Path, err)
	}
	cluster.server = server
	cluster.exited = make(chan struct{})
	go func() {
		cluster.exit = server.Wait()
		close(cluster.exited)
	}()

	admin := cluster.url("postgres")
	deadline := time.Now().Add(time.Minute)
	for {
		conn, err := pgx.Connect(ctx, admin)
		if err == nil {
			_ = conn.Close(ctx)
			return cluster, nil
		}
		select {
		case <-cluster.exited:
			// The log holds no version's text yet: the server exited before the copy began.
			logged, _ := os.ReadFile(logPath)
			return cluster, fmt.Errorf("%s exited before it took a connection: %v\n%s", server.Path, cluster.exit, logged)
		case <-ctx.Done():
			return cluster, ctx.Err()
		case <-time.After(100 * time.Millisecond):
		}
		if time.Now().After(deadline) {
			return cluster, fmt.Errorf("%s took no connection within a minute: %w", server.Path, err)
		}
	}
}

// url is the URL of database on the cluster, as its superuser, through its socket.
func (c *repackCluster) url(database string) string {
	return (&url.URL{
		Scheme: "postgres",
		User:   url.User("postgres"),
		Path:   "/" + database,
		// url.QueryEscape writes a space as a plus, which pgx, as libpq, reads as a plus.
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(c.socket), "+", "%20") + "&port=" + repackPort + "&sslmode=disable",
	}).String()
}

// createDatabase makes the scratch database in the cluster and answers its URL.
func (c *repackCluster) createDatabase(ctx context.Context) (string, error) {
	conn, err := pgx.Connect(ctx, c.url("postgres"))
	if err != nil {
		return "", fmt.Errorf("connect to the cluster: %w", err)
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	if _, err := conn.Exec(ctx, `create database `+repackDatabase); err != nil {
		return "", fmt.Errorf("make the scratch database: %w", err)
	}
	return c.url(repackDatabase), nil
}

// stop sends the server SIGINT, its fast shutdown, waits for it to exit, and deletes the socket's
// directory and the run's, the lock last of all; whatever it cannot do it reports on errOut.
func (c *repackCluster) stop(errOut io.Writer) {
	if c.server != nil {
		if err := c.server.Process.Signal(os.Interrupt); err != nil && !errors.Is(err, os.ErrProcessDone) {
			repackSay(errOut, "versions-repack-check: send the cluster's server SIGINT: %v\n", err)
		}
		select {
		case <-c.exited:
		case <-time.After(time.Minute):
			repackSay(errOut, "versions-repack-check: the cluster's server did not exit within a minute of SIGINT; killing it\n")
			_ = c.server.Process.Kill()
			<-c.exited
		}
	}
	if c.socket != "" {
		if err := os.RemoveAll(c.socket); err != nil {
			repackSay(errOut, "versions-repack-check: delete the socket's directory: %v\n", err)
		}
	}
	if err := os.RemoveAll(c.dir); err != nil {
		repackSay(errOut, "versions-repack-check: delete the cluster's directory %s: %v\n", c.dir, err)
	}
	if c.lock != nil {
		_ = c.lock.Close()
	}
}

// removeDeadRepackRuns deletes each earlier run's directory under TMPDIR, with its socket
// directory under /tmp, whose run has ended and whose server is gone (repackRunGone), and says so
// on out; one it cannot delete it reports on errOut.
func removeDeadRepackRuns(out, errOut io.Writer) {
	entries, err := os.ReadDir(os.TempDir())
	if err != nil {
		return
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), repackRunPrefix)
		if !ok || !entry.IsDir() {
			continue
		}
		dir := filepath.Join(os.TempDir(), entry.Name())
		if !repackRunGone(dir) {
			continue
		}
		err := errors.Join(os.RemoveAll(filepath.Join(repackSocketBase, repackSocketPrefix+suffix)), os.RemoveAll(dir))
		if err != nil {
			repackSay(errOut, "versions-repack-check: delete an earlier run's directory %s: %v\n", dir, err)
			continue
		}
		repackSay(out, "versions-repack-check: deleted an earlier run's directory %s, whose server is gone\n", dir)
	}
}

// repackRunGone is whether the run of dir has ended, since no process holds its lock, and its
// server is gone: the data directory holds no postmaster.pid, or no process has that pid. A run
// that has not yet started its server holds its lock.
func repackRunGone(dir string) bool {
	lock, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer func() { _ = lock.Close() }()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return false
	}
	pidFile, err := os.ReadFile(filepath.Join(dir, "data", "postmaster.pid"))
	if errors.Is(err, fs.ErrNotExist) {
		return true
	}
	if err != nil {
		return false
	}
	first, _, _ := strings.Cut(string(pidFile), "\n")
	pid, err := strconv.Atoi(strings.TrimSpace(first))
	if err != nil || pid <= 0 {
		return false
	}
	return errors.Is(syscall.Kill(pid, 0), syscall.ESRCH)
}
