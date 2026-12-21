// Command dispatch-upkeep-test drives the index upkeep's proofs against DATABASE_URL's scratch
// loopback PostgreSQL 18 server with pgvector, each in a migrated database of its own.
//
//   - rebuild runs cf-rebuild's cases (--case a to q, or all) against real servers built from the
//     head (--binary), with the fixed gauge.
//   - cycle-copy runs cf-cycle-copy: the production-shaped copy built in the migrated embeddings table
//     with the ported copy harness (scripts/e2e/index-upkeep-copy) at --live-rows, its writer at --mix
//     and --scale, and a server whose own cycle must complete within --cycle-limit.
//   - copy-inputs builds the same copy and runs the writer for --window after its warm-up, with no
//     server: the copy's inputs checked alone.
//   - mutants writes, under --output, the source overlay of each of cf-rebuild's wrong builds
//     (mutants.go), from the checkout at --root; it reads no database.
//
// cycle-copy and copy-inputs require --pgvector-version, the version the scratch server's extension
// files must ship; every verdict and the run's first progress line print it. The login must create
// databases and extensions, run CHECKPOINT, and, for case i's restart and case o's read of the server's
// /dev/shm, run programs (superuser or pg_execute_server_program). The proof changes no production
// flag and restarts no production server. Evidence is never removed.
package main

import (
	"bytes"
	"context"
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

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep"
	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/upkeeptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/pgmigrate"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type options struct {
	mode, which, binary, root, output, mix, pgvectorVersion, setupMemory, buildWorkers, buildMemory string
	timeout, caseTimeout, window, cycleLimit                                                        time.Duration
	liveRows, parts                                                                                 int
	scale                                                                                           float64
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:]))
}

func run(ctx context.Context, args []string) (code int) {
	stdoutErr = nil
	var o options
	flags := flag.NewFlagSet("dispatch-upkeep-test", flag.ContinueOnError)
	flags.StringVar(&o.mode, "mode", "", "rebuild, cycle-copy, copy-inputs, mutants or want-mutants")
	flags.StringVar(&o.which, "case", "all", "rebuild: a through q, or all")
	flags.StringVar(&o.binary, "binary", "", "rebuild and cycle-copy: the head's envoy-dispatch binary")
	flags.StringVar(&o.root, "root", "", "checkout root")
	flags.StringVar(&o.output, "output", "", "durable evidence directory")
	flags.DurationVar(&o.timeout, "timeout", 4*time.Hour, "whole proof deadline")
	// A case that waits for what never comes, as a wrong build's may, ends at this bound and the run
	// goes on to the next case.
	flags.DurationVar(&o.caseTimeout, "case-timeout", 45*time.Minute, "rebuild: each case's deadline")
	flags.IntVar(&o.liveRows, "live-rows", 0, "cycle-copy and copy-inputs: live rows of the copy")
	flags.StringVar(&o.mix, "mix", "today", "the writer's mix: today or post6816")
	flags.Float64Var(&o.scale, "scale", 1.0, "the writer's rate as a multiple of production's")
	flags.StringVar(&o.pgvectorVersion, "pgvector-version", "", "cycle-copy and copy-inputs: the pgvector version the scratch server must ship; required")
	flags.DurationVar(&o.cycleLimit, "cycle-limit", 0, "cycle-copy: the bound on the cycle from its due time to its cleanup's end; required")
	flags.DurationVar(&o.window, "window", 10*time.Minute, "copy-inputs: the writer's judged window, after its warm-up")
	flags.IntVar(&o.parts, "parts", 8, "setup.py's load and update sessions")
	// A parallel build's segment is its build memory less 3 MB, so 512MB fits the scratch sidecar's
	// 1 GiB /dev/shm beside PostgreSQL's own segments.
	flags.StringVar(&o.setupMemory, "setup-memory", "512MB", "setup.py's maintenance_work_mem for its own builds")
	flags.StringVar(&o.buildWorkers, "build-workers", "", "cycle-copy: the server's build workers; empty keeps its default")
	flags.StringVar(&o.buildMemory, "build-memory", "", "cycle-copy: the server's build memory; empty keeps its default")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if o.mode == "mutants" || o.mode == "want-mutants" {
		if flags.NArg() != 0 || o.root == "" || o.output == "" {
			fmt.Fprintln(os.Stderr, "mutants requires --root and --output, with no positional arguments")
			return 2
		}
		if err := writeMutants(o.root, o.output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return afterMutants(o.mode, o.root, o.output)
	}
	if refusal := o.refusal(flags.NArg()); refusal != "" {
		fmt.Fprintln(os.Stderr, refusal)
		return 2
	}
	// The first progress line names the version a copy's verdicts are judged at.
	say("run mode=%s case=%s pgvector_version=%s live_rows=%d mix=%s scale=%g cycle_limit=%s", o.mode, o.which,
		o.pgvectorVersion, o.liveRows, o.mix, o.scale, o.cycleLimit)
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	if err := os.MkdirAll(o.output, 0700); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	config, err := store.ConnConfig(os.Getenv("DATABASE_URL"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "DATABASE_URL does not parse")
		return 2
	}
	serverURL, err := url.Parse(os.Getenv("DATABASE_URL"))
	if err != nil || (serverURL.Scheme != "postgres" && serverURL.Scheme != "postgresql") {
		fmt.Fprintln(os.Stderr, "DATABASE_URL must be a PostgreSQL URL")
		return 2
	}
	for _, host := range append([]string{config.Host}, fallbackHosts(config)...) {
		if !routes.LoopbackName(host) {
			fmt.Fprintln(os.Stderr, "DATABASE_URL must name localhost or a loopback IP literal only")
			return 2
		}
	}
	endSetup := stage("postgres-setup")
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		endSetup(err)
		fmt.Fprintln(os.Stderr, "cannot connect to the scratch PostgreSQL admin database")
		return 1
	}
	defer func() { admin.Close(context.Background()) }()
	server, err := readServer(ctx, admin)
	if err == nil {
		_, err = writeJSON(filepath.Join(o.output, "server.json"), server)
	}
	if err == nil {
		err = checkpoint(ctx, o, filepath.Join(o.output, "server.json"))
	}
	endSetup(err)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if server.Version < 180000 || server.Version >= 190000 {
		fmt.Fprintln(os.Stderr, "proof requires PostgreSQL 18")
		return 2
	}
	if o.pgvectorVersion != "" && server.Vector != o.pgvectorVersion {
		fmt.Fprintf(os.Stderr, "the scratch server ships pgvector %q, not --pgvector-version %q\n", server.Vector, o.pgvectorVersion)
		return 2
	}
	cases := []string{o.mode}
	if o.mode == "rebuild" {
		cases = []string{o.which}
		if o.which == "all" {
			cases = upkeeptest.Cases
		}
	}
	failedRun := false
	for _, which := range cases {
		dir := filepath.Join(o.output, which)
		endCase := stage(which)
		caseCtx, cancelCase := ctx, context.CancelFunc(func() {})
		if o.mode == "rebuild" {
			caseCtx, cancelCase = context.WithTimeout(ctx, o.caseTimeout)
		}
		result, caseErr := drive(caseCtx, *config, *serverURL, o, which, dir)
		cancelCase()
		endCase(caseErr)
		result["mode"], result["case"], result["pass"] = o.mode, which, caseErr == nil
		if o.pgvectorVersion != "" {
			result["pgvector_version"] = o.pgvectorVersion
		}
		if caseErr != nil {
			failedRun = true
			result["error"] = caseErr.Error()
			var behavioral *upkeeptest.Failure
			if errors.As(caseErr, &behavioral) {
				result["predicate"] = behavioral.Predicate
			} else {
				result["predicate"] = "prerequisite"
			}
		}
		verdict := filepath.Join(dir, "verdict.json")
		compact, err := writeJSON(verdict, result)
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		say("%s", compact)
		if err = checkpoint(ctx, o, verdict); err != nil {
			fmt.Fprintln(os.Stderr, err)
			failedRun = true
		}
	}
	if stdoutErr != nil {
		fmt.Fprintln(os.Stderr, "progress lines were lost:", stdoutErr)
		failedRun = true
	}
	if failedRun {
		return 1
	}
	return 0
}

// refusal is the reason the flags cannot run, or "".
func (o options) refusal(positional int) string {
	switch {
	case positional != 0:
		return "no positional arguments"
	case o.mode != "rebuild" && o.mode != "cycle-copy" && o.mode != "copy-inputs":
		return "--mode must be rebuild, cycle-copy, copy-inputs or mutants"
	case o.root == "" || o.output == "" || o.timeout <= 0 || o.caseTimeout <= 0:
		return "--root and --output are required and --timeout and --case-timeout must be positive"
	case o.mode != "copy-inputs" && o.binary == "":
		return "--binary is required for " + o.mode
	case o.mode == "rebuild" && o.which != "all" && !slices.Contains(upkeeptest.Cases, o.which):
		return "--case must be a through q or all"
	case o.mode == "rebuild":
		return ""
	case o.pgvectorVersion == "":
		return "--pgvector-version is required: the version of pgvector the copy is judged at"
	case o.liveRows <= 0 || o.parts <= 0 || o.scale <= 0:
		return "a positive --live-rows is required, and --parts and --scale must be positive"
	case o.mix != "today" && o.mix != "post6816":
		return "--mix must be today or post6816"
	case o.mode == "cycle-copy" && o.cycleLimit <= 0:
		return "--cycle-limit is required for cycle-copy, with no default"
	case o.mode == "copy-inputs" && o.window <= 0:
		return "--window must be positive"
	}
	return ""
}

// serverRecord is what the run records of the scratch server: its version, the pgvector its
// extension files ship, and the settings the proofs depend on.
type serverRecord struct {
	Version  int               `json:"version"`
	Vector   string            `json:"pgvector_available"`
	Settings map[string]string `json:"settings"`
}

func readServer(ctx context.Context, admin *pgx.Conn) (serverRecord, error) {
	var s serverRecord
	err := admin.QueryRow(ctx, `select current_setting('server_version_num')::int,
		coalesce((select default_version from pg_available_extensions where name = 'vector'), '')`).Scan(&s.Version, &s.Vector)
	if err != nil {
		return s, err
	}
	err = admin.QueryRow(ctx, `select jsonb_object_agg(name, current_setting(name)) from pg_settings where name = any($1::text[])`,
		[]string{"fsync", "synchronous_commit", "full_page_writes", "shared_buffers", "maintenance_work_mem", "max_worker_processes",
			"max_parallel_maintenance_workers", "dynamic_shared_memory_type", "max_connections", "autovacuum",
			"autovacuum_freeze_max_age", "autovacuum_naptime", "shared_preload_libraries"}).Scan(&s.Settings)
	return s, err
}

func fallbackHosts(config *pgx.ConnConfig) []string {
	var hosts []string
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	return hosts
}

// giveWays records each give-way of the harness's own store.
type giveWays struct {
	mu   sync.Mutex
	gave []pgmigrate.GaveWay
}

func (g *giveWays) add(w pgmigrate.GaveWay) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gave = append(g.gave, w)
}

func (g *giveWays) all() []pgmigrate.GaveWay {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.gave)
}

// drive runs one case, or the copy, on a migrated database of its own, which it drops only after a
// pass. After the migrations and the search indexes it drops the indexes this release retires
// (store.RetireIndexes), as storetest's template, processestest's databases and the seed do: a
// server drops them once it serves, before a deployment names a table for the upkeep, so the copy
// starts as production stands then, without embeddings_cosine.
func drive(ctx context.Context, admin pgx.ConnConfig, serverURL url.URL, o options, which, dir string) (result map[string]any, err error) {
	result = map[string]any{}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return result, err
	}
	endDatabase := stage(which + "/database")
	conn, err := pgx.ConnectConfig(ctx, &admin)
	if err != nil {
		endDatabase(err)
		return result, err
	}
	defer func() { conn.Close(context.Background()) }()
	name, err := testdb.NewDatabaseName("upkeep_" + strings.ReplaceAll(which, "-", "_"))
	if err == nil {
		_, err = conn.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()+` strategy file_copy`)
	}
	if err == nil {
		_, err = conn.Exec(ctx, testdb.WithoutJIT(name))
	}
	if err != nil {
		endDatabase(err)
		return result, err
	}
	result["database"] = name
	dsn := testdb.DatabaseURL(serverURL, name)
	recorder := &giveWays{}
	db, err := store.Open(ctx, dsn, store.WithGiveWay(pgmigrate.GiveWay{Namespace: indexupkeep.KeyNamespace, Key: 0,
		ApplicationPrefix: store.MaintenanceApplicationPrefix, Gave: recorder.add}))
	if err != nil {
		endDatabase(err)
		return result, err
	}
	// The drop opens a connection of its own: a case that restarts PostgreSQL has ended conn.
	defer func() {
		db.Pool.Close()
		if err != nil {
			return
		}
		drop, connectErr := pgx.ConnectConfig(ctx, &admin)
		if err = connectErr; err == nil {
			_, err = drop.Exec(ctx, `drop database `+pgx.Identifier{name}.Sanitize()+` with (force)`)
			drop.Close(context.Background())
		}
	}()
	if err = db.Migrate(ctx); err == nil {
		_, err = db.BuildSearchIndexes(ctx)
	}
	if err == nil {
		_, err = db.RetireIndexes(ctx)
	}
	endDatabase(err)
	if err != nil {
		return result, err
	}
	h := upkeeptest.Harness{DB: db, GaugeFile: filepath.Join(dir, "gauge.json"), GaveWays: recorder.all,
		RestartPostgres: restartPostgres(admin),
		Record: func(label string, value any) error {
			compact, err := writeJSON(filepath.Join(dir, label+".json"), value)
			if err != nil {
				return err
			}
			say("record=%s/%s %s", which, label, compact)
			return checkpoint(ctx, o, filepath.Join(dir, label+".json"))
		},
		Start: func(label string, env map[string]string) (upkeeptest.Process, error) {
			return start(ctx, o.binary, o.root, dsn, dir, which, label, env)
		},
		Wait: func(waitCtx context.Context, what string, ready func() (bool, error)) error {
			say("wait=%s description=%q", which, what)
			return upkeeptest.Await(waitCtx, what, ready)
		}}
	libpq, err := libpqEnv(dsn)
	if err != nil {
		return result, err
	}
	copyOptions := upkeeptest.CopyOptions{Root: o.root, Dir: dir, LibPQ: libpq, Path: os.Getenv("PATH"), TempDir: os.Getenv("TMPDIR"),
		LiveRows: o.liveRows, Parts: o.parts, SetupMemory: o.setupMemory, Migrated: true, Output: os.Stdout}
	switch o.mode {
	case "rebuild":
		err = h.Rebuild(ctx, which)
	case "cycle-copy":
		err = h.CycleCopy(ctx, upkeeptest.CycleCopyOptions{Copy: copyOptions, Mix: o.mix, Scale: o.scale, CycleLimit: o.cycleLimit,
			BuildWorkers: o.buildWorkers, BuildMemory: o.buildMemory})
		err = primary(err, checkpointAll(ctx, o, dir, "setup.json", "copy-summary.json", "writer/writer.jsonl", "writer/stmts.tsv",
			"writer-rates.json", "sampler/samples.jsonl", "cycle-copy.log"))
	case "copy-inputs":
		err = copyInputs(ctx, o, copyOptions, result)
		err = primary(err, checkpointAll(ctx, o, dir, "setup.json", "copy-expected.json", "copy-read.json", "copy-summary.json",
			"setup.log", "writer.log", "writer/writer.jsonl", "writer/stmts.tsv", "writer-rates.json"))
	}
	return result, err
}

// copyInputs builds the copy, checks its statistics, and runs the writer for its warm-up and window,
// judging the window's rates.
func copyInputs(ctx context.Context, o options, copyOptions upkeeptest.CopyOptions, result map[string]any) error {
	endBuild := stage(o.mode + "/build")
	summary, err := upkeeptest.BuildCopy(ctx, copyOptions)
	endBuild(err)
	result["copy_summary"] = json.RawMessage(summary)
	if err != nil {
		return err
	}
	endWriter := stage(o.mode + "/writer")
	writer, err := upkeeptest.StartWriter(ctx, copyOptions, "writer", o.mix, o.scale)
	if err != nil {
		endWriter(err)
		return err
	}
	say("wait=%s description=%q", o.mode, "the writer's warm-up and judged window")
	deadline := time.Now().Add(upkeeptest.WarmUp + o.window)
	err = upkeeptest.Await(ctx, "the writer's warm-up and judged window", func() (bool, error) {
		if exited, exit := writer.Exited(); exited {
			return false, fmt.Errorf("writer.py exited before its stop file: %v", exit)
		}
		return time.Now().After(deadline), nil
	})
	err = primary(err, writer.Stop())
	endWriter(err)
	if err != nil {
		return err
	}
	rates, err := upkeeptest.WriterRates(ctx, copyOptions, writer, o.mix, o.scale, o.window)
	result["writer_rates"] = json.RawMessage(rates)
	return err
}

// restartPostgres restarts the scratch server: a program the server runs (COPY TO PROGRAM) sends its
// postmaster the fast-shutdown signal, and the server's container, which the builds Job restarts
// whenever it exits, starts it again on the same data. It returns once a new connection reads a later
// postmaster start time.
func restartPostgres(admin pgx.ConnConfig) func(context.Context) error {
	return func(ctx context.Context) error {
		conn, err := pgx.ConnectConfig(ctx, &admin)
		if err != nil {
			return err
		}
		var before time.Time
		var stop string
		err = conn.QueryRow(ctx, `select pg_catalog.pg_postmaster_start_time(), format('copy (select 1) to program %L',
			'kill -INT $(head -1 ' || current_setting('data_directory') || '/postmaster.pid)')`).Scan(&before, &stop)
		if err != nil {
			conn.Close(context.Background())
			return err
		}
		// The statement's own session ends with the server, so its answer is no evidence either way.
		_, _ = conn.Exec(ctx, stop)
		conn.Close(context.Background())
		say("restart=postgres sent started_before=%s", before.UTC().Format(time.RFC3339Nano))
		waitCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
		defer cancel()
		return upkeeptest.Await(waitCtx, "the scratch PostgreSQL to start again", func() (bool, error) {
			c, err := pgx.ConnectConfig(waitCtx, &admin)
			if err != nil {
				return false, nil
			}
			defer c.Close(context.Background())
			var now time.Time
			if err = c.QueryRow(waitCtx, `select pg_catalog.pg_postmaster_start_time()`).Scan(&now); err != nil {
				return false, nil
			}
			return now.After(before), nil
		})
	}
}

// libpqEnv names a database by libpq's variables, read from the same pgx parse every other client of
// the run uses.
func libpqEnv(dsn string) (map[string]string, error) {
	config, err := store.ConnConfig(dsn)
	if err != nil {
		return nil, err
	}
	mode := "disable"
	if config.TLSConfig != nil {
		mode = "require"
	}
	return map[string]string{"PGHOST": config.Host, "PGPORT": strconv.Itoa(int(config.Port)), "PGUSER": config.User,
		"PGPASSWORD": config.Password, "PGDATABASE": config.Database, "PGSSLMODE": mode}, nil
}

// start starts one envoy-dispatch with an environment of its own, adopting its socket through
// held-port.py, and waits for its listening line and /healthz.
func start(ctx context.Context, binary, root, dsn, dir, which, label string, extra map[string]string) (_ upkeeptest.Process, err error) {
	endReadiness := stage(which + "/" + label + "/readiness")
	defer func() { endReadiness(err) }()
	home := filepath.Join(dir, label+"-home")
	if err = os.MkdirAll(home, 0700); err != nil {
		return upkeeptest.Process{}, err
	}
	logPath := filepath.Join(dir, label+".log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return upkeeptest.Process{}, err
	}
	portFile := filepath.Join(dir, label+".port")
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(root, "scripts/e2e/lib/held-port.py"), "exec", "--port-file", portFile,
		"--fd-env", "DISPATCH_LISTEN_FD", "--env", "DISPATCH_PORT={port}", "--", binary)
	env := map[string]string{"PATH": os.Getenv("PATH"), "TMPDIR": os.Getenv("TMPDIR"), "HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home,
		"DATABASE_URL": dsn, "DISPATCH_AGENT_TOKEN": "upkeep-proof-local-agent", "DISPATCH_IDENTITY": "header:X-Dispatch-User",
		"DISPATCH_IDENTITY_HEADER_TRUSTED": "1", "DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_WEB_DIST": home,
		"DISPATCH_TEST_HOOKS": "1", "DISPATCH_NATS_DISABLED": "1"}
	for key, value := range extra {
		env[key] = value
	}
	for key, value := range env {
		cmd.Env = append(cmd.Env, key+"="+value)
	}
	cmd.Dir = home
	cmd.Stdout, cmd.Stderr = log, log
	if err = cmd.Start(); err != nil {
		log.Close()
		return upkeeptest.Process{}, err
	}
	done := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); _ = log.Close(); close(done) }()
	var once sync.Once
	var stopped error
	end := func(signal syscall.Signal) error {
		once.Do(func() {
			endStop := stage(which + "/" + label + "/stop")
			defer func() { endStop(stopped) }()
			select {
			case <-done:
				stopped = exit
				return
			default:
			}
			if err := cmd.Process.Signal(signal); err != nil {
				stopped = err
				return
			}
			select {
			case <-done:
				if signal == syscall.SIGTERM {
					stopped = exit
				}
			case <-time.After(time.Minute):
				_ = cmd.Process.Kill()
				<-done
				stopped = fmt.Errorf("own server did not stop within a minute")
			}
		})
		return stopped
	}
	logs := func() string { raw, _ := os.ReadFile(logPath); return string(raw) }
	baseURL := ""
	listening := false
	err = upkeeptest.Await(ctx, "actual server readiness ("+label+")", func() (bool, error) {
		select {
		case <-done:
			return false, fmt.Errorf("server exited: %v (see %s)", exit, logPath)
		default:
		}
		if baseURL == "" {
			raw, read := os.ReadFile(portFile)
			if read != nil {
				return false, nil
			}
			port, parse := strconv.Atoi(strings.TrimSpace(string(raw)))
			if parse != nil {
				return false, parse
			}
			baseURL = "http://127.0.0.1:" + strconv.Itoa(port)
		}
		if !listening {
			if !strings.Contains(logs(), `msg="dispatch: listening"`) {
				return false, nil
			}
			listening = true
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/healthz", nil)
		if err != nil {
			return false, err
		}
		response, err := (&http.Client{Timeout: 2 * time.Second}).Do(request)
		if err != nil {
			return false, nil
		}
		_, _ = io.Copy(io.Discard, response.Body)
		response.Body.Close()
		return response.StatusCode == http.StatusOK, nil
	})
	if err != nil {
		_ = end(syscall.SIGTERM)
		return upkeeptest.Process{}, err
	}
	return upkeeptest.Process{Logs: logs, URL: baseURL,
		Stop: func() error { return end(syscall.SIGTERM) },
		Kill: func() error { return end(syscall.SIGKILL) }}, nil
}

// writeJSON writes value as indented JSON with a final newline to path, mode 0600 in a 0700
// directory. It returns the compact encoding that it indented for the file, so a caller prints
// the same record without encoding it again.
func writeJSON(path string, value any) ([]byte, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return nil, err
	}
	compact, err := json.Marshal(value)
	if err != nil {
		return nil, err
	}
	var file bytes.Buffer
	if err = json.Indent(&file, compact, "", "  "); err != nil {
		return nil, err
	}
	file.WriteByte('\n')
	if err = os.WriteFile(path, file.Bytes(), 0600); err != nil {
		return nil, err
	}
	return compact, nil
}

// stdoutErr is the first failed write of a progress line; a run that lost one does not pass.
var stdoutErr error

// say prints one progress line to standard output, which the shell helper copies to the builds
// Job log and to the stage's log file. A line names stages, records and their values, never a
// connection string, an environment or a command line.
func say(format string, args ...any) {
	if _, err := fmt.Printf(format+"\n", args...); err != nil && stdoutErr == nil {
		stdoutErr = err
	}
}

// stage prints a labelled begin line and returns the function that prints its end line, with the
// elapsed seconds and whether the stage failed. An error's text goes to verdict.json, not here.
func stage(label string) func(error) {
	started := time.Now()
	say("stage=%s begin at=%s", label, started.UTC().Format(time.RFC3339))
	return func(err error) {
		status := "success"
		if err != nil {
			status = "failure"
		}
		say("stage=%s end elapsed_seconds=%.1f status=%s", label, time.Since(started).Seconds(), status)
	}
}

// checkpoint stores a closed evidence file through the builds runner's optional RT_STORE, as
// cf-<mode>/<the output directory's name>/<its path there>; rt-store prints the stored name and
// the file's SHA-256. The tool gets only PATH and TMPDIR, never DATABASE_URL. Without RT_STORE
// nothing is stored.
func checkpoint(ctx context.Context, o options, path string) error {
	tool := os.Getenv("RT_STORE")
	if tool == "" {
		return nil
	}
	rel, err := filepath.Rel(o.output, path)
	if err != nil {
		return err
	}
	name := "cf-" + o.mode + "/" + filepath.Base(o.output) + "/" + filepath.ToSlash(rel)
	say("checkpoint=%s begin", name)
	put := exec.CommandContext(ctx, tool, "put", path, name)
	// The Bash helper starts curl, so cancellation kills its process group rather than leave an
	// upload running after the helper exits.
	put.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	put.Cancel = func() error {
		if err := syscall.Kill(-put.Process.Pid, syscall.SIGKILL); !errors.Is(err, syscall.ESRCH) {
			return err
		}
		return os.ErrProcessDone
	}
	put.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
	put.Stdout, put.Stderr = os.Stdout, os.Stderr
	if err = put.Run(); err != nil {
		return fmt.Errorf("checkpoint %s: %w", name, err)
	}
	return nil
}

// checkpointAll stores each named file under dir that exists, and returns the first failed store.
func checkpointAll(ctx context.Context, o options, dir string, names ...string) error {
	var first error
	for _, name := range names {
		path := filepath.Join(dir, name)
		if _, err := os.Stat(path); err != nil {
			continue
		}
		if err := checkpoint(ctx, o, path); err != nil && first == nil {
			first = err
		}
	}
	return first
}

// primary returns err, or later when err is nil. A later error behind an earlier one is printed,
// so a failed close or store is reported without replacing the proof's own failure.
func primary(err, later error) error {
	if err == nil {
		return later
	}
	if later != nil {
		fmt.Fprintln(os.Stderr, later)
	}
	return err
}
