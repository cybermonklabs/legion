// Command dispatch-freeze-test drives HNSW freeze proofs and writes their wrong-build overlays.
// Scenario and seed modes use the scratch loopback PostgreSQL 18 server with pgvector in DATABASE_URL.
// Each scenario gets its own database; seed arms reuse one serially. Evidence is never removed.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/hnswfreeze/freezetest"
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
func run(ctx context.Context, args []string) int {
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
	if o.which != "all" && !strings.Contains("abcdefg", o.which) || len(o.which) != 1 && o.which != "all" {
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
		if host == "localhost" {
			continue
		}
		ip := net.ParseIP(host)
		if ip == nil || !ip.IsLoopback() {
			fmt.Fprintln(os.Stderr, "DATABASE_URL must name localhost or numeric loopback hosts only")
			return 2
		}
	}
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
	var settingsJSON []byte
	if err = admin.QueryRow(ctx, `select jsonb_object_agg(name, current_setting(name)) from pg_settings where name=any($1::text[])`,
		[]string{"fsync", "synchronous_commit", "full_page_writes", "shared_buffers", "maintenance_work_mem", "effective_cache_size", "block_size", "autovacuum_freeze_max_age", "autovacuum_naptime", "max_connections"}).Scan(&settingsJSON); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	var settings map[string]string
	if err = json.Unmarshal(settingsJSON, &settings); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if err = writeJSON(filepath.Join(o.output, "server.json"), map[string]any{"version": version, "settings": settings}); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if o.mode == "seed" && (settings["fsync"] != "on" || settings["synchronous_commit"] != "on" || settings["full_page_writes"] != "on") {
		fmt.Fprintln(os.Stderr, "seed measurement requires fsync, synchronous_commit and full_page_writes on")
		return 2
	}
	cases := []string{o.which}
	if o.which == "all" {
		cases = []string{"a", "b", "c", "d", "e", "f", "g"}
	}
	if o.mode == "seed" {
		cases = []string{"seed"}
	}
	failed := false
	for _, which := range cases {
		dir := filepath.Join(o.output, which)
		caseErr := drive(ctx, admin, *serverURL, o, which, dir)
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
		if err = writeJSON(filepath.Join(dir, "verdict.json"), result); err != nil {
			fmt.Fprintln(os.Stderr, err)
			return 1
		}
		encoded, _ := json.Marshal(result)
		fmt.Println(string(encoded))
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
func writeJSON(path string, value any) error {
	if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
		return err
	}
	encoded, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(encoded, '\n'), 0600)
}

func drive(ctx context.Context, admin *pgx.Conn, serverURL url.URL, o options, which, dir string) (err error) {
	if err = os.MkdirAll(dir, 0700); err != nil {
		return err
	}
	name, err := testdb.NewDatabaseName("freeze_proof_" + which)
	if err != nil {
		return err
	}
	if _, err = admin.Exec(ctx, `create database `+pgx.Identifier{name}.Sanitize()+` strategy file_copy`); err != nil {
		return err
	}
	if _, err = admin.Exec(ctx, testdb.WithoutJIT(name)); err != nil {
		return err
	}
	if err = writeJSON(filepath.Join(dir, "database.json"), map[string]any{"database": name}); err != nil {
		return err
	}
	dsn := testdb.DatabaseURL(serverURL, name)
	db, err := store.Open(ctx, dsn)
	if err != nil {
		return err
	}
	defer func() {
		db.Pool.Close()
		if err == nil {
			_, err = admin.Exec(ctx, `drop database `+pgx.Identifier{name}.Sanitize())
		}
	}()
	if err = db.Migrate(ctx); err != nil {
		return err
	}
	if which == "seed" {
		// Keep ordinary autovacuum from changing a control's relfrozenxid. No wraparound is
		// forced in this corpus measurement, and no instance setting is changed.
		rows, read := db.Pool.Query(ctx, `select n.nspname,c.relname from pg_class c join pg_namespace n on n.oid=c.relnamespace where exists(select from pg_index i join pg_class idx on idx.oid=i.indexrelid join pg_am a on a.oid=idx.relam where i.indrelid=c.oid and a.amname='hnsw')`)
		if read != nil {
			return read
		}
		tables, read := pgx.CollectRows(rows, func(row pgx.CollectableRow) (pgx.Identifier, error) {
			var schema, name string
			err := row.Scan(&schema, &name)
			return pgx.Identifier{schema, name}, err
		})
		if read != nil {
			return read
		}
		for _, table := range tables {
			if _, err = db.Pool.Exec(ctx, `alter table `+table.Sanitize()+` set (autovacuum_enabled=false)`); err != nil {
				return err
			}
		}
		log, open := os.OpenFile(filepath.Join(dir, "seed.log"), os.O_CREATE|os.O_WRONLY|os.O_EXCL, 0600)
		if open != nil {
			return open
		}
		// No source overlay or profile scaling: this is exactly the checkout's --scale 1 corpus.
		seed := exec.CommandContext(ctx, o.seedBinary, "--database-url", dsn, "--scale", "1")
		seed.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + os.Getenv("TMPDIR")}
		seed.Stdout, seed.Stderr = log, log
		seedErr := seed.Run()
		closeErr := log.Close()
		if seedErr != nil {
			return fmt.Errorf("dispatch-seed failed (see seed.log): %w", seedErr)
		}
		if closeErr != nil {
			return closeErr
		}
	}
	h := freezetest.Harness{DB: db, Record: func(label string, value any) error { return writeJSON(filepath.Join(dir, label+".json"), value) }, Start: func(label string, env map[string]string) (freezetest.Process, error) {
		return start(ctx, o.binary, o.root, dsn, dir, label, env)
	}}
	if which == "seed" {
		return h.Seed(ctx, func() (freezetest.Process, error) {
			return start(ctx, o.mainBinary, o.root, dsn, dir, "seed-main", nil)
		})
	}
	return h.Scenario(ctx, which)
}

func start(ctx context.Context, binary, root, dsn, dir, label string, extra map[string]string) (freezetest.Process, error) {
	home := filepath.Join(dir, label+"-home")
	if err := os.MkdirAll(home, 0700); err != nil {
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
	url := ""
	err = freezetest.Await(ctx, "actual server readiness ("+label+")", func() (bool, error) {
		select {
		case <-done:
			return false, fmt.Errorf("server exited: %v (see %s)", exit, logPath)
		default:
		}
		if url == "" {
			raw, read := os.ReadFile(portFile)
			if read != nil {
				return false, nil
			}
			port, parse := strconv.Atoi(strings.TrimSpace(string(raw)))
			if parse != nil {
				return false, parse
			}
			url = "http://127.0.0.1:" + strconv.Itoa(port)
		}
		if !strings.Contains(logs(), `msg="dispatch: listening"`) {
			return false, nil
		}
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, url+"/healthz", nil)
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
	return freezetest.Process{Logs: logs, Stop: stop, URL: url}, nil
}
