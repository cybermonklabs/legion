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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/platform/serverlog"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	dispatchversions "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/versions"
	"github.com/cybermonklabs/legion/packages/envoy/pgdsn"
)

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

It resolves the temporary directory once to an absolute path, following symbolic links before
each "..", and uses that path for discovery and its new cluster. At its start it names on standard
error directories that a killed run of this user may have left: versions-repack-check- followed
by one or more decimal digits in the temporary directory, and /tmp/vrc- with the same digits where
that run had its socket there. The first can hold document text. Inspect each named directory
before deleting anything. It leaves unnamed only an empty directory and one that a running command
holds locked. Where the server of a named directory may still run, the line says so and gives the
reason.
If it cannot search the temporary directory, list one of this user's earlier-run directories, or
look under /tmp for the socket of such a run, it refuses with the path and error before making its
cluster.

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

const sourceURLSetting = "the URL --source-url-file names"

const (
	repackRunPrefix    = "versions-repack-check-"
	repackSocketPrefix = "vrc-"
)

const repackSocketBase = "/tmp"

const repackPort = "5432"

const repackSocketName = ".s.PGSQL." + repackPort

const repackDatabase = "repack_check"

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
	base, err := repackTemporaryDirectory()
	if err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 1
	}
	if err := nameEarlierRepackRuns(errOut, base, os.Getuid()); err != nil {
		repackSay(errOut, "versions-repack-check: %v\n", err)
		return 1
	}
	cluster, err := startRepackCluster(ctx, *pgBin, base)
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
	return dispatchversions.RepackCheck(ctx, connect, scratch, options, repackPass(database.Pool, errOut))
}

func repackPass(db dispatchversions.DB, errOut io.Writer) func(context.Context) (dispatchversions.PassReport, error) {
	logger := slog.New(serverlog.NewHandler(errOut))
	noGate := func(context.Context, dispatchversions.Querier) ([]string, error) { return nil, nil }
	return func(ctx context.Context) (dispatchversions.PassReport, error) {
		return dispatchversions.Pass(ctx, db, noGate, store.ExecLockWait, docs.TryLockDocumentRoom, dispatchversions.DefaultPassLimits, logger)
	}
}

const repackConnectWait = 30 * time.Second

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
		if !store.ReadSQLState(err).Is(pgerrcode.TooManyConnections) {
			return nil, refused
		}
		if time.Since(began)+wait > bound {
			return nil, fmt.Errorf("gave up connecting to the source after %d tries over %s, as --connect-for %s bounds it: %w", tries, time.Since(began).Round(time.Second), bound, refused)
		}
		repackSay(errOut, "versions-repack-check: the source refused try %d for the login's connection limit; trying again in %s\n", tries, wait)
		if err := clock.Real().Sleep(ctx, wait); err != nil {
			return nil, err
		}
	}
}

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

func repackSay(w io.Writer, format string, args ...any) {
	_, _ = fmt.Fprintf(w, format, args...)
}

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

type repackCluster struct {
	dir, socket string
	lock        *os.File
	server      *exec.Cmd
	exited      chan struct{}
	exit        error
}

func repackTemporaryDirectory() (string, error) {
	base := os.TempDir()
	if !filepath.IsAbs(base) {
		cwd, err := os.Getwd()
		if err != nil {
			return "", fmt.Errorf("resolve the temporary directory: %w", err)
		}
		base = cwd + string(os.PathSeparator) + base
	}
	base, err := filepath.EvalSymlinks(base)
	if err != nil {
		return "", fmt.Errorf("resolve the temporary directory: %w", err)
	}
	return base, nil
}

func startRepackCluster(ctx context.Context, pgBin, base string) (*repackCluster, error) {
	dir, err := os.MkdirTemp(base, repackRunPrefix)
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
	socket := repackSocketDirectory(dir)
	if err := os.Mkdir(socket, 0o700); err != nil {
		return cluster, fmt.Errorf("make the socket's directory: %w", err)
	}
	cluster.socket = socket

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

func repackSocketDirectory(dir string) string {
	socket := filepath.Join(dir, "socket")
	if len(filepath.Join(socket, repackSocketName)) <= repackSocketPathMax && !strings.ContainsAny(socket, `,"`) {
		return socket
	}
	return filepath.Join(repackSocketBase, repackSocketPrefix+strings.TrimPrefix(filepath.Base(dir), repackRunPrefix))
}

func (c *repackCluster) url(database string) string {
	return (&url.URL{
		Scheme:   "postgres",
		User:     url.User("postgres"),
		Path:     "/" + database,
		RawQuery: "host=" + strings.ReplaceAll(url.QueryEscape(c.socket), "+", "%20") + "&port=" + repackPort + "&sslmode=disable",
	}).String()
}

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

func nameEarlierRepackRuns(errOut io.Writer, base string, uid int) error {
	entries, err := os.ReadDir(base)
	if err != nil {
		return fmt.Errorf("search for earlier runs in %s: %w", base, err)
	}
	for _, entry := range entries {
		suffix, ok := strings.CutPrefix(entry.Name(), repackRunPrefix)
		if !ok || suffix == "" || strings.Trim(suffix, "0123456789") != "" {
			continue
		}
		dir := filepath.Join(base, entry.Name())
		own, err := ownDirectory(dir, uid)
		if err != nil {
			return fmt.Errorf("search for earlier runs in %s: %w", base, err)
		}
		if !own {
			continue
		}
		held, err := os.ReadDir(dir)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			return fmt.Errorf("search an earlier run's directory %s, which can hold document text: %w", dir, err)
		}
		if len(held) == 0 {
			continue
		}
		left, doubt := repackRunState(dir)
		if !left {
			continue
		}
		server := ""
		if doubt != nil {
			server = fmt.Sprintf(", and its server may still run (%v)", doubt)
		}
		repackSay(errOut, "versions-repack-check: an earlier run may have left %s, which can hold document text%s; inspect it before deleting anything\n", dir, server)
		socket := filepath.Join(repackSocketBase, repackSocketPrefix+suffix)
		own, err = ownDirectory(socket, uid)
		if err != nil {
			return fmt.Errorf("search for an earlier run's socket: %w", err)
		}
		if own {
			repackSay(errOut, "versions-repack-check: an earlier run may have left its socket's directory %s; inspect it before deleting anything\n", socket)
		}
	}
	return nil
}

func ownDirectory(path string, uid int) (bool, error) {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	stat, ok := info.Sys().(*syscall.Stat_t)
	return ok && info.IsDir() && int(stat.Uid) == uid, nil
}

func repackRunState(dir string) (left bool, doubt error) {
	lock, err := os.OpenFile(dir, os.O_RDONLY|syscall.O_NOFOLLOW, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return true, err
	}
	defer func() { _ = lock.Close() }()
	err = syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return false, nil
	}
	if err != nil {
		return true, fmt.Errorf("lock %s: %w", dir, err)
	}
	path := filepath.Join(dir, "data", "postmaster.pid")
	pidFile, err := readPidFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return true, nil
	}
	if err != nil {
		return true, err
	}
	first, _, _ := strings.Cut(string(pidFile), "\n")
	pid, err := strconv.ParseInt(strings.TrimSpace(first), 10, 32)
	if err != nil || pid <= 0 {
		return true, fmt.Errorf("%s names no process", path)
	}
	if errors.Is(syscall.Kill(int(pid), 0), syscall.ESRCH) {
		return true, nil
	}
	return true, fmt.Errorf("process %d exists", pid)
}

func readPidFile(path string) ([]byte, error) {
	file, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return nil, err
	}
	defer func() { _ = file.Close() }()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is no regular file", path)
	}
	return io.ReadAll(io.LimitReader(file, 4096))
}
