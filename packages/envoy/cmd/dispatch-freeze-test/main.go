// Command dispatch-freeze-test drives HNSW freeze proofs and writes their wrong-build overlays.
// Scenario and seed modes use DATABASE_URL's scratch loopback PostgreSQL 18 server.
// The server needs pgvector and pg_textsearch extension files and must preload pg_textsearch at startup.
// Its login must create databases and any required extensions not inherited from their template.
// Creating pg_textsearch on plain PostgreSQL requires a superuser unless the template already holds it.
// These are scratch-server prerequisites; the proof changes no production flag and restarts no production server.
// Each scenario gets its own database; seed arms reuse one serially. Evidence is never removed.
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

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
	"github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

type options struct {
	mode, which, binary, mainBinary, seedBinary, root, output string
	timeout                                                   time.Duration
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:]))
}
func run(ctx context.Context, args []string) (code int) {
	stdoutErr = nil
	var o options
	flags := flag.NewFlagSet("dispatch-freeze-test", flag.ContinueOnError)
	flags.StringVar(&o.mode, "mode", "scenarios", "scenarios, seed or mutants")
	flags.StringVar(&o.which, "case", "all", "a through g, or all")
	flags.StringVar(&o.binary, "binary", "", "head envoy-dispatch binary")
	flags.StringVar(&o.mainBinary, "main-binary", "", "main envoy-dispatch binary for the seed control")
	flags.StringVar(&o.seedBinary, "seed-binary", "", "unmodified dispatch-seed binary")
	flags.StringVar(&o.root, "root", "", "checkout root")
	flags.StringVar(&o.output, "output", "", "durable evidence directory")
	flags.DurationVar(&o.timeout, "timeout", 4*time.Hour, "whole proof deadline (seed may take over an hour)")
	if err := flags.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if o.mode == "mutants" {
		if flags.NArg() != 0 || o.root == "" || o.output == "" {
			fmt.Fprintln(os.Stderr, "mutants requires --root and --output, with no positional arguments")
			return 2
		}
		if err := writeMutants(o.root, o.output); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		return 0
	}
	if flags.NArg() != 0 || o.binary == "" || o.output == "" || o.root == "" || o.timeout <= 0 {
		fmt.Fprintln(os.Stderr, "--binary, --root and --output are required, with no positional arguments")
		return 2
	}
	if o.mode != "scenarios" && o.mode != "seed" {
		fmt.Fprintln(os.Stderr, "--mode must be scenarios, seed or mutants")
		return 2
	}
	if o.mode == "seed" && (o.mainBinary == "" || o.seedBinary == "") {
		fmt.Fprintln(os.Stderr, "seed requires --main-binary and --seed-binary")
		return 2
	}
	allCases := []string{"a", "b", "c", "d", "e", "f", "g"}
	if o.which != "all" && !slices.Contains(allCases, o.which) {
		fmt.Fprintln(os.Stderr, "--case must be a through g or all")
		return 2
	}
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
	setupFinished := false
	defer func() {
		if !setupFinished {
			endSetup(fmt.Errorf("setup exited %d", code))
		}
	}()
	config.Database = "postgres"
	admin, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot connect to the scratch PostgreSQL admin database")
		return 1
	}
	defer admin.Close(context.Background())
	var version int
	if err = admin.QueryRow(ctx, `select current_setting('server_version_num')::int`).Scan(&version); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if version < 180000 || version >= 190000 {
		fmt.Fprintln(os.Stderr, "proof requires PostgreSQL 18")
		return 2
	}
	var settings map[string]string
	if err = admin.QueryRow(ctx, `select jsonb_object_agg(name, current_setting(name)) from pg_settings where name=any($1::text[])`,
		[]string{"fsync", "synchronous_commit", "full_page_writes", "shared_buffers", "maintenance_work_mem", "effective_cache_size", "block_size", "autovacuum_freeze_max_age", "autovacuum_naptime", "max_connections", "shared_preload_libraries", "pg_textsearch.compress_segments"}).Scan(&settings); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	compact, err := writeJSON(filepath.Join(o.output, "server.json"), map[string]any{"version": version, "settings": settings})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	say("record=server %s", compact)
	// A refused seed measurement keeps its exit 2 when this store fails too.
	stored := checkpoint(ctx, o, filepath.Join(o.output, "server.json"))
	if stored != nil {
		fmt.Fprintln(os.Stderr, stored)
	}
	if o.mode == "seed" && (settings["fsync"] != "on" || settings["synchronous_commit"] != "on" || settings["full_page_writes"] != "on") {
		fmt.Fprintln(os.Stderr, "seed measurement requires fsync, synchronous_commit and full_page_writes on")
		return 2
	}
	if stored != nil {
		return 1
	}
	setupFinished = true
	endSetup(nil)
	cases := []string{o.which}
	if o.which == "all" {
		cases = allCases
	}
	if o.mode == "seed" {
		cases = []string{"seed"}
	}
	failed := false
	for _, which := range cases {
		dir := filepath.Join(o.output, which)
		endCase := stage(which)
		caseErr := drive(ctx, admin, *serverURL, o, which, dir)
		endCase(caseErr)
		result := map[string]any{"case": which, "pass": caseErr == nil}
		if caseErr != nil {
			failed = true
			result["error"] = caseErr.Error()
			var behavioral *freezetest.Failure
			if errors.As(caseErr, &behavioral) {
				result["predicate"] = behavioral.Predicate
			} else {
				result["predicate"] = "prerequisite"
			}
		}
		verdict := filepath.Join(dir, "verdict.json")
		if compact, err = writeJSON(verdict, result); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		say("%s", compact)
		// A failed store fails a passing case; a failed case stays the reason for exit 1.
		if err = checkpoint(ctx, o, verdict); err != nil {
			fmt.Fprintln(os.Stderr, err)
			failed = true
		}
	}
	if stdoutErr != nil {
		fmt.Fprintln(os.Stderr, "progress lines were lost:", stdoutErr)
		failed = true
	}
	if failed {
		return 1
	}
	return 0
}
func fallbackHosts(config *pgx.ConnConfig) []string {
	var hosts []string
	for _, fallback := range config.Fallbacks {
		hosts = append(hosts, fallback.Host)
	}
	return hosts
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
// nothing is stored. Every call uses the proof context, including final evidence after failure.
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
	// Follow clitest.inOwnGroup: the Bash helper starts curl, so cancellation must kill
	// its owned process group rather than leave an upload running after the helper exits.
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

// seedCapture drains both child streams even if one destination fails, so a capture failure
// cannot replace the seed's own exit status. os/exec uses one copy goroutine for this shared
// stdout/stderr writer.
type seedCapture struct {
	log               *os.File
	logErr, streamErr error
}

func (w *seedCapture) Write(data []byte) (int, error) {
	if _, err := w.log.Write(data); err != nil && w.logErr == nil {
		w.logErr = fmt.Errorf("seed.log capture: %w", err)
	}
	if _, err := os.Stdout.Write(data); err != nil && w.streamErr == nil {
		w.streamErr = fmt.Errorf("seed stdout capture: %w", err)
	}
	return len(data), nil
}

func drive(ctx context.Context, admin *pgx.Conn, serverURL url.URL, o options, which, dir string) (err error) {
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	endDatabase := stage(which + "/database")
	db, name, dsn, err := prepare(ctx, admin, serverURL, o, which, dir)
	endDatabase(err)
	if db != nil {
		defer func() {
			db.Pool.Close()
			if err == nil {
				_, err = admin.Exec(ctx, `drop database `+pgx.Identifier{name}.Sanitize())
			}
		}()
	}
	if err != nil {
		return err
	}
	if which == "seed" {
		seedLog := filepath.Join(dir, "seed.log")
		log, open := os.OpenFile(seedLog, os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if open != nil {
			return open
		}
		// No source overlay or profile scaling: this is exactly the checkout's --scale 1 corpus.
		// One writer takes both of its streams to seed.log and to this command's standard output,
		// which the shell helper copies to the builds Job log.
		endSeed := stage(which + "/dispatch-seed")
		seed := exec.CommandContext(ctx, o.seedBinary, "--database-url", dsn, "--scale", "1")
		seed.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
		output := &seedCapture{log: log}
		seed.Stdout, seed.Stderr = output, output
		seedErr := seed.Run()
		if seedErr != nil {
			seedErr = fmt.Errorf("dispatch-seed failed (see seed.log): %w", seedErr)
		}
		seedErr = primary(seedErr, output.logErr)
		seedErr = primary(seedErr, output.streamErr)
		seedErr = primary(seedErr, log.Close())
		endSeed(seedErr)
		// The closed log holds the seed's row-count report.
		if err = primary(seedErr, checkpoint(ctx, o, seedLog)); err != nil {
			return err
		}
	}
	// Only completion probes are rewritten. Print every supplied record, checkpoint each
	// one-shot record immediately, and checkpoint the last probe sample when its existing
	// wait, next record or case return closes that fill stage. No storage call runs per tick.
	pending := ""
	closeRecord := func() error {
		if pending == "" {
			return nil
		}
		label := pending
		pending = ""
		return checkpoint(ctx, o, filepath.Join(dir, label+".json"))
	}
	h := freezetest.Harness{DB: db, Record: func(label string, value any) error {
		compact, err := writeJSON(filepath.Join(dir, label+".json"), value)
		if err != nil {
			return err
		}
		say("record=%s/%s %s", which, label, compact)
		if pending != label {
			if err := closeRecord(); err != nil {
				return err
			}
		}
		if strings.HasSuffix(label, "-completion-probes") {
			pending = label
			return nil
		}
		return checkpoint(ctx, o, filepath.Join(dir, label+".json"))
	}, Start: func(label string, env map[string]string) (freezetest.Process, error) {
		return start(ctx, o.binary, o.root, dsn, dir, which, label, env)
	}, Wait: func(waitCtx context.Context, what string, ready func() (bool, error)) error {
		if err := closeRecord(); err != nil {
			return err
		}
		endWait := stage(which + "/wait")
		say("wait=%s description=%q", which, what)
		waitErr := freezetest.Await(waitCtx, what, ready)
		endWait(waitErr)
		return waitErr
	}}
	if which == "seed" {
		err = h.Seed(ctx, func() (freezetest.Process, error) {
			return start(ctx, o.mainBinary, o.root, dsn, dir, which, "seed-main", nil)
		})
	} else {
		err = h.Scenario(ctx, which)
	}
	return primary(err, closeRecord())
}

// prepare creates and migrates the case's database and records its name, never its connection
// string. For scenarios it builds the search indexes before any controlled fixture or snapshot.
// For the seed it leaves index bootstrap to the seeder and disables ordinary autovacuum on the
// HNSW heaps. The store comes back with a later step's error too, so the caller closes its pool.
func prepare(ctx context.Context, admin *pgx.Conn, serverURL url.URL, o options, which, dir string) (*store.Store, string, string, error) {
	name, err := testdb.NewDatabaseName("freeze_proof_" + which)
	if err != nil {
		return nil, "", "", err
	}
	if _, err = admin.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()+` strategy file_copy`); err != nil {
		return nil, "", "", err
	}
	if _, err = admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return nil, "", "", err
	}
	compact, err := writeJSON(filepath.Join(dir, "database.json"), map[string]any{"database": name})
	if err != nil {
		return nil, "", "", err
	}
	say("record=%s/database %s", which, compact)
	if err = checkpoint(ctx, o, filepath.Join(dir, "database.json")); err != nil {
		return nil, "", "", err
	}
	dsn := testdb.DatabaseURL(serverURL, name)
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return nil, "", "", err
	}
	if err = db.Migrate(ctx); err != nil {
		return db, name, dsn, err
	}
	if which != "seed" {
		if _, err = db.BuildSearchIndexes(ctx); err != nil {
			return db, name, dsn, err
		}
	} else {
		// Keep ordinary autovacuum from changing a control's relfrozenxid. No wraparound is
		// forced in this corpus measurement, and no instance setting is changed.
		rows, read := db.Pool.Query(ctx, `select n.nspname,c.relname from pg_class c join pg_namespace n on n.oid=c.relnamespace where exists(select from pg_index i join pg_class idx on idx.oid=i.indexrelid join pg_am a on a.oid=idx.relam where i.indrelid=c.oid and a.amname='hnsw')`)
		if read != nil {
			return db, name, dsn, read
		}
		tables, read := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
			var schema, name string
			err := row.Scan(&schema, &name)
			return pgx.Identifier{schema, name}, err
		})
		if read != nil {
			return db, name, dsn, read
		}
		for _, table := range tables {
			if _, err = db.Pool.Exec(ctx, `alter table `+table.Sanitize()+` set (autovacuum_enabled=false)`); err != nil {
				return db, name, dsn, err
			}
		}
	}
	return db, name, dsn, nil
}

func start(ctx context.Context, binary, root, dsn, dir, which, label string, extra map[string]string) (_ freezetest.Process, err error) {
	// Each server's readiness, and later its stop, prints labelled begin and end lines.
	endReadiness := stage(which + "/" + label + "/readiness")
	defer func() { endReadiness(err) }()
	home := filepath.Join(dir, label+"-home")
	if err = os.MkdirAll(home, 0700); err != nil {
		return freezetest.Process{}, err
	}
	logPath := filepath.Join(dir, label+".log")
	log, err := os.OpenFile(logPath, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		return freezetest.Process{}, err
	}
	portFile := filepath.Join(dir, label+".port")
	cmd := exec.CommandContext(ctx, "python3", filepath.Join(root, "scripts/e2e/lib/held-port.py"), "exec", "--port-file", portFile, "--fd-env", "DISPATCH_LISTEN_FD", "--env", "DISPATCH_PORT={port}", "--", binary)
	env := map[string]string{"PATH": os.Getenv("PATH"), "TMPDIR": os.Getenv("TMPDIR"), "HOME": home, "XDG_CONFIG_HOME": home, "XDG_DATA_HOME": home,
		"DATABASE_URL": dsn, "DISPATCH_AGENT_TOKEN": "freeze-proof-local-agent", "DISPATCH_IDENTITY": "header:X-Dispatch-User", "DISPATCH_IDENTITY_HEADER_TRUSTED": "1",
		"DISPATCH_LISTEN_HOST": "127.0.0.1", "DISPATCH_WEB_DIST": home, "DISPATCH_TEST_HOOKS": "1", "DISPATCH_NATS_DISABLED": "1"}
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
		return freezetest.Process{}, err
	}
	done := make(chan struct{})
	var exit error
	go func() { exit = cmd.Wait(); _ = log.Close(); close(done) }()
	var once sync.Once
	var stopped error
	stop := func() error {
		once.Do(func() {
			endStop := stage(which + "/" + label + "/stop")
			defer func() { endStop(stopped) }()
			select {
			case <-done:
				stopped = exit
				return
			default:
			}
			if err := cmd.Process.Signal(syscall.SIGTERM); err != nil {
				stopped = err
				return
			}
			select {
			case <-done:
				stopped = exit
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
	err = freezetest.Await(ctx, "actual server readiness ("+label+")", func() (bool, error) {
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
			say("stage=%s/%s/readiness port-discovered", which, label)
		}
		if !listening {
			if !strings.Contains(logs(), `msg="dispatch: listening"`) {
				return false, nil
			}
			say("stage=%s/%s/readiness listening", which, label)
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
		_ = stop()
		return freezetest.Process{}, err
	}
	return freezetest.Process{Logs: logs, Stop: stop, URL: baseURL}, nil
}
