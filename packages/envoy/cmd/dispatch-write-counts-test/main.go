// Command dispatch-write-counts-test checks the write counts of embeddings against a real
// envoy-dispatch process, and writes the overlays of the wrong builds that check must reject.
//
// Cases mode makes one scratch database for each case it runs, on the loopback PostgreSQL 18 server
// that DATABASE_URL names (with pgvector, and pg_textsearch preloaded; its login creates databases
// and extensions), runs `migrate` of the envoy-dispatch binary --binary names on it, starts that
// binary, and drives the case through SQL, reading only the database. Each case writes its verdict,
// with every predicate it failed, to <output>/<case>/verdict.json and prints it; a case whose step
// failed for any other cause, a build, a boot, an SQL error or a server that exited before the
// driver stopped it, records that error, which is never taken for a rejected wrong build. A case's
// database is dropped when it passes and kept when it fails. Mutants mode writes each wrong build's
// changed sources and its go build -overlay file under <output>. scripts/e2e/write-counts.sh runs
// both modes in a builds Job.
package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/dispatchlog"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/testdispatchstep"
)

// allCases are the cases of the check, in the order cases mode reports them. Case c also runs (d)
// on its row, whose predicates are named d/…. Cases i and g start their servers themselves; every
// other case runs on one server that has installed the triggers.
var allCases = []string{"i", "triggers", "a", "b", "c", "e", "f", "g"}

type options struct {
	mode, which, binary, root, output string
	timeout                           time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:]))
}

func run(ctx context.Context, args []string) int {
	var o options
	flags := flag.NewFlagSet("dispatch-write-counts-test", flag.ContinueOnError)
	flags.StringVar(&o.mode, "mode", "cases", "cases or mutants")
	flags.StringVar(&o.which, "case", "all", "one of "+strings.Join(allCases, ", ")+", or all")
	flags.StringVar(&o.binary, "binary", "", "the envoy-dispatch binary under test")
	flags.StringVar(&o.root, "root", "", "the checkout's root")
	flags.StringVar(&o.output, "output", "", "the evidence directory")
	flags.DurationVar(&o.timeout, "timeout", 3*time.Hour+30*time.Minute, "the whole run's deadline; case c waits for an hour boundary, at most three")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || o.root == "" || o.output == "" {
		fmt.Fprintln(os.Stderr, "--root and --output are required, with no positional arguments")
		return 2
	}
	switch o.mode {
	case "mutants":
		if err := writeMutants(o.root, o.output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	case "cases":
	default:
		fmt.Fprintln(os.Stderr, "--mode must be cases or mutants")
		return 2
	}
	if o.binary == "" || o.timeout <= 0 {
		fmt.Fprintln(os.Stderr, "cases mode requires --binary and a positive --timeout")
		return 2
	}
	cases := []string{o.which}
	if o.which == "all" {
		cases = allCases
	} else if !slices.Contains(allCases, o.which) {
		fmt.Fprintln(os.Stderr, "--case must be one of "+strings.Join(allCases, ", ")+", or all")
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()

	server, admin, code := connectAdmin(ctx)
	if code != 0 {
		return code
	}
	defer func() { _ = admin.Close(context.Background()) }()
	if err := os.MkdirAll(o.output, 0o700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}

	// Each case runs on a database and a server of its own, all at once: case c waits for an hour
	// boundary, which the others need not wait behind, and no case's writes reach another's reads.
	verdicts := make([]verdict, len(cases))
	var wg sync.WaitGroup
	var adminMu sync.Mutex
	for i, which := range cases {
		wg.Go(func() {
			verdicts[i] = driveCase(ctx, o, server, admin, &adminMu, which)
		})
	}
	wg.Wait()
	failed := false
	for _, v := range verdicts {
		failed = failed || !v.Pass
	}
	if stdoutErr != nil {
		fmt.Fprintln(os.Stderr, "progress lines were lost:", stdoutErr)
		return 1
	}
	if failed {
		return 1
	}
	return 0
}

// connectAdmin checks that DATABASE_URL names a loopback PostgreSQL 18 server and connects to its
// postgres database, which makes and drops each case's database.
func connectAdmin(ctx context.Context) (url.URL, *pgx.Conn, int) {
	raw := os.Getenv("DATABASE_URL")
	server, err := url.Parse(raw)
	if err != nil || (server.Scheme != "postgres" && server.Scheme != "postgresql") {
		fmt.Fprintln(os.Stderr, "DATABASE_URL must be a PostgreSQL URL")
		return url.URL{}, nil, 2
	}
	config, err := store.ConnConfig(raw)
	if err != nil {
		fmt.Fprintln(os.Stderr, "DATABASE_URL does not parse")
		return url.URL{}, nil, 2
	}
	hosts := []string{config.Host}
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	for _, host := range hosts {
		if !routes.LoopbackName(host) {
			fmt.Fprintln(os.Stderr, "DATABASE_URL must name localhost or a loopback IP literal only: this run makes and drops databases there")
			return url.URL{}, nil, 2
		}
	}
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot connect to the scratch server's postgres database")
		return url.URL{}, nil, 1
	}
	var version int
	if err := admin.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		fmt.Fprintln(os.Stderr, err)
		_ = admin.Close(context.Background())
		return url.URL{}, nil, 1
	}
	if version < 180000 || version >= 190000 {
		fmt.Fprintln(os.Stderr, "the check requires PostgreSQL 18, as production runs")
		_ = admin.Close(context.Background())
		return url.URL{}, nil, 2
	}
	say("record=server version=%d", version)
	return *server, admin, 0
}

// verdict is one case's outcome. Failures are the behavioral predicates it failed; Error is a
// step that failed for any other cause, which makes the case fail with no predicate.
type verdict struct {
	Case     string    `json:"case"`
	Pass     bool      `json:"pass"`
	Failures []finding `json:"failures,omitempty"`
	Error    string    `json:"error,omitempty"`
}

// finding is one failed predicate and what the case read.
type finding struct {
	Predicate string `json:"predicate"`
	Detail    string `json:"detail"`
}

// driveCase makes the case's database, starts the server on it, runs the case, and writes and
// prints its verdict.
func driveCase(ctx context.Context, o options, server url.URL, admin *pgx.Conn, adminMu *sync.Mutex, which string) verdict {
	dir := filepath.Join(o.output, which)
	end := stage(which)
	v := verdict{Case: which}
	findings, err := driveCaseOn(ctx, o, server, admin, adminMu, which, dir)
	v.Failures = findings
	if err != nil {
		v.Error = err.Error()
	}
	v.Pass = err == nil && len(findings) == 0
	end(v.Pass)
	compact, werr := writeJSON(filepath.Join(dir, "verdict.json"), v)
	if werr != nil {
		fmt.Fprintln(os.Stderr, werr)
		v.Pass = false
		return v
	}
	say("verdict=%s %s", which, compact)
	return v
}

func driveCaseOn(ctx context.Context, o options, server url.URL, admin *pgx.Conn, adminMu *sync.Mutex, which, dir string) (findings []finding, err error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	name, err := testdb.NewDatabaseName("write_counts_" + which)
	if err != nil {
		return nil, err
	}
	adminExec := func(sql string) error {
		adminMu.Lock()
		defer adminMu.Unlock()
		_, err := admin.Exec(ctx, sql)
		return err
	}
	if err := adminExec(`create database ` + pgx.Identifier{name}.Sanitize() + ` strategy file_copy`); err != nil {
		return nil, err
	}
	if err := adminExec(testdb.WithoutJIT(name)); err != nil {
		return nil, err
	}
	if _, err := writeJSON(filepath.Join(dir, "database.json"), map[string]string{"database": name}); err != nil {
		return nil, err
	}
	dsn := testdb.DatabaseURL(server, name)
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		return nil, err
	}
	defer pool.Close()
	c := &caseRun{name: which, pool: pool, dir: dir, binary: o.binary, root: o.root, dsn: dsn}
	defer func() {
		if stopErr := c.stopServers(); stopErr != nil && err == nil {
			err = stopErr
		}
	}()
	if which != "i" && which != "g" {
		process, err := c.startServer(ctx, "server", serverReadiness)
		if err != nil {
			return nil, err
		}
		if err := waitForLine(ctx, process, triggersInPlaceLine, triggersInstallBound); err != nil {
			return nil, err
		}
	}
	if err := caseFuncs[which](ctx, c); err != nil {
		return c.failures, err
	}
	if len(c.failures) == 0 {
		pool.Close()
		if stopErr := c.stopServers(); stopErr != nil {
			return nil, stopErr
		}
		dropCtx, cancel := context.WithTimeout(ctx, 2*time.Minute)
		defer cancel()
		adminMu.Lock()
		defer adminMu.Unlock()
		if err := testdb.Drop(dropCtx, admin, name); err != nil {
			return nil, fmt.Errorf("drop the case's database: %w", err)
		}
	}
	return c.failures, nil
}

// serverReadiness bounds a server's boot to its /healthz 200 where nothing is meant to hold it up.
const serverReadiness = 10 * time.Minute

// triggersInstallBound bounds the wait for a server's line that the write counts' triggers are in
// place: the maintenance pass makes its first attempt a minute after the boot, and one a minute
// after, so three minutes leave two attempts to spare.
const triggersInstallBound = 3 * time.Minute

// The lines of the server's install attempts (api's InstallWriteCountsTriggers) a case waits for.
const (
	triggersInPlaceLine = "the write counts' triggers are on embeddings"
	triggersHeldLine    = "that the write counts' triggers wait for"
	triggersFailedLine  = "installing the write counts' triggers on embeddings failed"
)

// waitForLine waits, at most bound, until the server's log holds line, and fails where the server
// exits first.
func waitForLine(ctx context.Context, process serverProcess, line string, bound time.Duration) error {
	return await(ctx, fmt.Sprintf("the line %q in %s", line, process.logPath), bound, func() (bool, error) {
		logged, err := os.ReadFile(process.logPath)
		if err != nil {
			return false, err
		}
		if bytes.Contains(logged, []byte(line)) {
			return true, nil
		}
		if process.exited() {
			return false, fmt.Errorf("the server exited: %s (see %s)", lastError(process.logPath), process.logPath)
		}
		return false, nil
	})
}

func lastError(path string) string {
	logged, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	last, isError := "", false
	for line := range strings.Lines(string(logged)) {
		if named := strings.Contains(line, "ERROR"); named || !isError {
			last, isError = strings.TrimSpace(line), named
		}
	}
	return last
}

// serverProcess is one envoy-dispatch process the run started (supervise), and its log.
type serverProcess struct {
	stop    func() error
	exited  func() bool
	logPath string
}

// errNotServing is a server that did not answer /healthz 200 within its bound, or exited first.
var errNotServing = errors.New("the server did not serve")

// signingKey is the one cookie signing key every server of the run is given, 32 random bytes in
// hex: servers sharing a database refuse to start beside a live process that signs with another
// key, and case i boots two at once. It is never printed.
var signingKey = func() string {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		panic(err)
	}
	return hex.EncodeToString(key)
}()

// supervised is a started process, its exit once done is closed, and how it is stopped.
type supervised struct {
	cmd     *exec.Cmd
	done    chan struct{}
	exit    error
	once    sync.Once
	stopped error
}

// supervise waits for cmd, started, in the background, and closes done once it has exited.
func supervise(cmd *exec.Cmd, onExit func()) *supervised {
	s := &supervised{cmd: cmd, done: make(chan struct{})}
	go func() {
		s.exit = cmd.Wait()
		onExit()
		close(s.done)
	}()
	return s
}

// stop sends the process SIGTERM, waits a minute and then kills it, once. It answers nil only
// where the process was still running and SIGTERM ended it, by the signal or with exit status 0:
// a process that exited before stop asked it to, or exited any other way, answers an error, since
// a case that ran beside a server that died proved nothing of it. SIGTERM reaches a process that
// has exited and not yet been waited for, so the exit is read after the signal too; where the wait
// reaped it between the check of done and the signal, the signal finds no process
// (os.ErrProcessDone), and stop answers its exit as one before the stop.
func (s *supervised) stop() error {
	s.once.Do(func() {
		exitedBefore := func() {
			<-s.done
			s.stopped = fmt.Errorf("the server exited before the driver stopped it: %v", s.exit)
		}
		select {
		case <-s.done:
			exitedBefore()
			return
		default:
		}
		if err := s.cmd.Process.Signal(syscall.SIGTERM); errors.Is(err, os.ErrProcessDone) {
			exitedBefore()
			return
		} else if err != nil {
			s.stopped = err
			return
		}
		select {
		case <-s.done:
		case <-time.After(time.Minute):
			_ = s.cmd.Process.Kill()
			<-s.done
			s.stopped = errors.New("the server did not stop within a minute of SIGTERM")
			return
		}
		s.stopped = endedBySIGTERM(s.exit)
	})
	return s.stopped
}

// endedBySIGTERM answers nil for the exit of a process that SIGTERM ended: killed by the signal,
// or exited 0. Any other exit answers an error that names it.
func endedBySIGTERM(exit error) error {
	if exit == nil {
		return nil
	}
	var exitErr *exec.ExitError
	if errors.As(exit, &exitErr) {
		if status, ok := exitErr.Sys().(syscall.WaitStatus); ok && status.Signaled() && status.Signal() == syscall.SIGTERM {
			return nil
		}
	}
	return fmt.Errorf("the server exited %v when the driver stopped it, not by SIGTERM", exit)
}

// start runs binary on dsn, after its migrate step, with the environment of a scratch server and
// nothing of this process's own but PATH and TMPDIR, its files under dir/label, and waits, at most
// bound for the step and bound for the server, for it to listen and answer /healthz 200. Its port comes from scripts/e2e/lib/held-port.py, which holds it open
// until the server takes it. A step that fails, and a server that does not serve within bound or
// exits first, which is stopped, are answered with errNotServing.
func start(ctx context.Context, binary, root, dsn, dir, label string, bound time.Duration) (_ serverProcess, err error) {
	end := stage(filepath.Base(dir) + "/" + label + "-readiness")
	defer func() { end(err == nil) }()
	dir = filepath.Join(dir, label)
	home := filepath.Join(dir, "server-home")
	if err = os.MkdirAll(home, 0o700); err != nil {
		return serverProcess{}, err
	}
	logPath := filepath.Join(dir, "server.log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if err != nil {
		return serverProcess{}, err
	}
	portFile := filepath.Join(dir, "server.port")
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(root, "scripts/e2e/lib/held-port.py"), "exec",
		"--port-file", portFile, "--fd-env", "DISPATCH_LISTEN_FD", "--env", "DISPATCH_PORT={port}", "--", binary)
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "XDG_DATA_HOME=" + home,
		"DATABASE_URL=" + dsn, "DISPATCH_AGENT_TOKEN=write-counts-local-agent", "DISPATCH_IDENTITY=header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED=1", "DISPATCH_LISTEN_HOST=127.0.0.1", "DISPATCH_WEB_DIST=" + home, "DISPATCH_NATS_DISABLED=1",
		"DISPATCH_SIGNING_KEY=" + signingKey,
	}
	cmd.Dir = home
	cmd.Stdout, cmd.Stderr = log, log
	stepCtx, endStep := context.WithTimeout(ctx, bound)
	err = testdispatchstep.Run(stepCtx, binary, cmd)
	endStep()
	if err != nil {
		_ = log.Close()
		return serverProcess{}, fmt.Errorf("%w: %v", errNotServing, err)
	}
	if err = cmd.Start(); err != nil {
		_ = log.Close()
		return serverProcess{}, err
	}
	s := supervise(cmd, func() { _ = log.Close() })
	process := serverProcess{
		stop: func() error {
			if err := s.stop(); err != nil {
				return fmt.Errorf("%w (see %s)", err, logPath)
			}
			return nil
		},
		exited: func() bool {
			select {
			case <-s.done:
				return true
			default:
				return false
			}
		},
		logPath: logPath,
	}
	baseURL := ""
	exited := errors.New("exited")
	err = await(ctx, "the server's /healthz ("+label+")", bound, func() (bool, error) {
		if process.exited() {
			return false, exited
		}
		if baseURL == "" {
			raw, readErr := os.ReadFile(portFile)
			if readErr != nil {
				return false, nil
			}
			port, parseErr := strconv.Atoi(strings.TrimSpace(string(raw)))
			if parseErr != nil {
				return false, parseErr
			}
			baseURL = "http://127.0.0.1:" + strconv.Itoa(port)
		}
		logged, _ := os.ReadFile(logPath)
		if !saysListening(string(logged)) {
			return false, nil
		}
		request, reqErr := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/healthz", nil)
		if reqErr != nil {
			return false, reqErr
		}
		response, getErr := (&http.Client{Timeout: 2 * time.Second}).Do(request)
		if getErr != nil {
			return false, nil
		}
		_, _ = io.Copy(io.Discard, response.Body)
		_ = response.Body.Close()
		return response.StatusCode == http.StatusOK, nil
	})
	if err != nil {
		_ = s.stop()
		if errors.Is(err, exited) || errors.Is(err, errNotWithin) {
			return serverProcess{}, fmt.Errorf("%w within %v: %v (exit %v: %s, see %s)", errNotServing, bound, err, s.exit, lastError(logPath), logPath)
		}
		return serverProcess{}, err
	}
	return process, nil
}

func saysListening(output string) bool {
	return slices.ContainsFunc(dispatchlog.ServerLines(output), func(line dispatchlog.Line) bool {
		return line.Message == "dispatch: listening"
	})
}

// errNotWithin is await's bound running out.
var errNotWithin = errors.New("not within its bound")

// await asks ready every 200 ms until it answers true or an error, or until bound or ctx ends.
func await(ctx context.Context, what string, bound time.Duration, ready func() (bool, error)) error {
	deadline := time.Now().Add(bound)
	for {
		ok, err := ready()
		if err != nil {
			return fmt.Errorf("%s: %w", what, err)
		}
		if ok {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("%s: %w (%v)", what, errNotWithin, bound)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%s: %w", what, ctx.Err())
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// writeJSON writes value as indented JSON with a final newline to path, mode 0600 in a 0700
// directory, and answers its compact encoding for a progress line.
func writeJSON(path string, value any) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	compact, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var file bytes.Buffer
	if err := json.Indent(&file, compact, "", "  "); err != nil {
		return nil, err
	}
	file.WriteByte('\n')
	if err := os.WriteFile(path, file.Bytes(), 0o600); err != nil {
		return nil, err
	}
	return compact, nil
}

// stdoutMu orders the progress lines of the cases that run at once; stdoutErr is the first write
// of one that failed, and a run that lost a line does not pass.
var (
	stdoutMu  sync.Mutex
	stdoutErr error
)

// say prints one progress line. A line names a stage, a record or a verdict, never a connection
// string, an environment or a command line.
func say(format string, args ...any) {
	stdoutMu.Lock()
	defer stdoutMu.Unlock()
	if _, err := fmt.Printf(format+"\n", args...); err != nil && stdoutErr == nil {
		stdoutErr = err
	}
}

// stage prints a labelled begin line and returns the function that prints its end line, with the
// elapsed seconds and whether it succeeded.
func stage(label string) func(bool) {
	started := time.Now()
	say("stage=%s begin at=%s", label, started.UTC().Format(time.RFC3339))
	return func(ok bool) {
		status := "success"
		if !ok {
			status = "failure"
		}
		say("stage=%s end elapsed_seconds=%.1f status=%s", label, time.Since(started).Seconds(), status)
	}
}
