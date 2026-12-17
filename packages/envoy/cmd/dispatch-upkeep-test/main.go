// Command dispatch-upkeep-test drives the index upkeep's proofs against DATABASE_URL's scratch
// loopback PostgreSQL 18 server with pgvector. Mode copy-inputs builds the production-shaped copy
// with the ported copy harness (scripts/e2e/index-upkeep-copy) at --live-rows, checks its summary
// statistics against the generator's, and runs the copy's writer at --mix and --scale for --window
// after a warm-up, judging its rates. The login must create databases and the vector, pageinspect
// and pgstattuple extensions. The proof changes no production flag and restarts no production
// server. Each run gets its own database; evidence is never removed.
package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/indexupkeep/upkeeptest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

// warmUp is how long the writer runs before the judged window, so every pending row's life, at
// most 65 s from its arrival to its settle, runs inside the window as at production's steady rate.
const warmUp = 2 * time.Minute

type options struct {
	mode, root, output, mix, pgvectorVersion, setupMemory string
	timeout, window                                       time.Duration
	liveRows, parts                                       int
	scale                                                 float64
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
	flags.StringVar(&o.mode, "mode", "", "copy-inputs")
	flags.StringVar(&o.root, "root", "", "checkout root")
	flags.StringVar(&o.output, "output", "", "durable evidence directory")
	flags.DurationVar(&o.timeout, "timeout", 2*time.Hour, "whole proof deadline")
	flags.IntVar(&o.liveRows, "live-rows", 0, "live rows of the copy")
	flags.StringVar(&o.mix, "mix", "today", "the writer's mix: today or post6816")
	flags.Float64Var(&o.scale, "scale", 1.0, "the writer's rate as a multiple of production's")
	flags.StringVar(&o.pgvectorVersion, "pgvector-version", "", "pgvector version the scratch server must ship; required")
	flags.DurationVar(&o.window, "window", 10*time.Minute, "the writer's judged window, after its warm-up")
	flags.IntVar(&o.parts, "parts", 8, "setup.py's load and update sessions")
	// A parallel build's segment is its build memory less 3 MB, so 512MB fits the scratch sidecar's
	// 1 GiB /dev/shm beside PostgreSQL's own segments.
	flags.StringVar(&o.setupMemory, "setup-memory", "512MB", "setup.py's maintenance_work_mem for its own builds")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if flags.NArg() != 0 || o.mode != "copy-inputs" {
		fmt.Fprintln(os.Stderr, "--mode copy-inputs is required, with no positional arguments")
		return 2
	}
	if o.root == "" || o.output == "" || o.timeout <= 0 || o.liveRows <= 0 || o.parts <= 0 || o.window <= 0 || o.scale <= 0 {
		fmt.Fprintln(os.Stderr, "--root, --output and a positive --live-rows are required; --timeout, --window, --parts and --scale must be positive")
		return 2
	}
	if o.mix != "today" && o.mix != "post6816" {
		fmt.Fprintln(os.Stderr, "--mix must be today or post6816")
		return 2
	}
	if o.pgvectorVersion == "" {
		fmt.Fprintln(os.Stderr, "--pgvector-version is required: the version of pgvector the copy is judged at")
		return 2
	}
	// The first progress line names the version every verdict of the run is judged at.
	say("run mode=%s pgvector_version=%s live_rows=%d mix=%s scale=%g window=%s", o.mode, o.pgvectorVersion, o.liveRows, o.mix, o.scale, o.window)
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
	defer admin.Close(context.Background())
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
	if server.Vector != o.pgvectorVersion {
		fmt.Fprintf(os.Stderr, "the scratch server ships pgvector %q, not --pgvector-version %q\n", server.Vector, o.pgvectorVersion)
		return 2
	}
	dir := filepath.Join(o.output, o.mode)
	endCase := stage(o.mode)
	result, caseErr := copyInputs(ctx, admin, *serverURL, o, dir)
	endCase(caseErr)
	result["mode"] = o.mode
	result["pgvector_version"] = o.pgvectorVersion
	result["live_rows"] = o.liveRows
	result["pass"] = caseErr == nil
	if caseErr != nil {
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
	failedRun := caseErr != nil
	if err = checkpoint(ctx, o, verdict); err != nil {
		fmt.Fprintln(os.Stderr, err)
		failedRun = true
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

// serverRecord is what the run records of the scratch server: its version, the pgvector its
// extension files ship, and the settings a copy's build and writer depend on.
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
			"max_parallel_maintenance_workers", "dynamic_shared_memory_type", "max_connections", "autovacuum"}).Scan(&s.Settings)
	return s, err
}

func fallbackHosts(config *pgx.ConnConfig) []string {
	var hosts []string
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	return hosts
}

// copyInputs builds the copy in a database of its own, checks its statistics, and runs the writer
// for its warm-up and window, judging the window's rates. It drops the database only after a pass.
func copyInputs(ctx context.Context, admin *pgx.Conn, serverURL url.URL, o options, dir string) (result map[string]any, err error) {
	result = map[string]any{}
	if err = os.MkdirAll(dir, 0700); err != nil {
		return result, err
	}
	name, err := testdb.NewDatabaseName("upkeep_copy")
	if err != nil {
		return result, err
	}
	if _, err = admin.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()); err != nil {
		return result, err
	}
	defer func() {
		if err == nil {
			_, err = admin.Exec(ctx, `drop database `+pgx.Identifier{name}.Sanitize())
		}
	}()
	if _, err = admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return result, err
	}
	result["database"] = name
	libpq, err := libpqEnv(testdb.DatabaseURL(serverURL, name))
	if err != nil {
		return result, err
	}
	copyOptions := upkeeptest.CopyOptions{Root: o.root, Dir: dir, LibPQ: libpq, LiveRows: o.liveRows, Parts: o.parts,
		SetupMemory: o.setupMemory, Output: os.Stdout}
	endBuild := stage(o.mode + "/build")
	summary, err := upkeeptest.BuildCopy(ctx, copyOptions)
	endBuild(err)
	result["copy_summary"] = summary
	err = primary(err, checkpointAll(ctx, o, dir, "setup.json", "copy-expected.json", "copy-read.json", "copy-summary.json", "setup.log"))
	if err != nil {
		return result, err
	}
	endWriter := stage(o.mode + "/writer")
	writer, err := upkeeptest.StartWriter(ctx, copyOptions, "writer", o.mix, o.scale)
	if err != nil {
		endWriter(err)
		return result, err
	}
	say("wait=%s description=%q", o.mode, "the writer's warm-up and judged window")
	deadline := time.Now().Add(warmUp + o.window)
	err = upkeeptest.Await(ctx, "the writer's warm-up and judged window", func() (bool, error) {
		if exited, exit := writer.Exited(); exited {
			return false, fmt.Errorf("writer.py exited before its stop file: %v", exit)
		}
		return time.Now().After(deadline), nil
	})
	err = primary(err, writer.Stop())
	endWriter(err)
	if err != nil {
		return result, primary(err, checkpointAll(ctx, o, dir, "writer.log", "writer/writer.jsonl", "writer/stmts.tsv"))
	}
	rates, err := upkeeptest.WriterRates(ctx, copyOptions, writer, o.mix, o.scale, o.window)
	result["writer_rates"] = rates
	return result, primary(err, checkpointAll(ctx, o, dir, "writer.log", "writer/writer.jsonl", "writer/stmts.tsv", "writer-rates.json"))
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
