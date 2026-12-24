package storetest

// The measurement shared by TestCopyCost (cipher/store/storetest) and TestCopyCostDispatch
// (dispatch/store/storetest), which each copy this file into their package. COPYCOST_OUT names the
// directory of the results, where each line reported is also appended to summary.txt, and
// COPYCOST_PGLOG names the server's log, read for its checkpoint lines.
//
// A series (copyCostSeries) times, after one untimed copy with each strategy, COPYCOST_N (50)
// copies with each of STRATEGY file_copy and STRATEGY wal_log, the order of the two alternating,
// each copy followed by its drop and a pause of COPYCOST_GAP (100ms). The writers
// (copyCostWriters) write into COPYCOST_WRITERS (4) databases of their own, each at
// COPYCOST_WRITER_TPS (50) transactions a second of COPYCOST_WRITER_ROWS (10) inserts, as many
// updates of its newest 1,000 rows and, beyond 5,000 rows, as many deletes of its oldest, until the
// file COPYCOST_STOP exists; they write the file COPYCOST_READY after COPYCOST_WRITER_WARMUP (10s).

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"io/fs"
	"math"
	"math/rand/v2"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

var copyCostStrategies = [2]string{"file_copy", "wal_log"}

var copyCostSettings = []string{
	"fsync", "full_page_writes", "synchronous_commit", "max_connections", "max_prepared_transactions",
	"shared_preload_libraries", "pg_textsearch.compress_segments", "listen_addresses", "unix_socket_directories",
	"backtrace_functions", "log_error_verbosity", "log_checkpoints", "dynamic_shared_memory_type", "scram_iterations",
	"shared_buffers", "wal_level", "wal_buffers", "max_wal_size", "min_wal_size", "checkpoint_timeout",
	"checkpoint_completion_target", "checkpoint_flush_after", "bgwriter_delay", "bgwriter_lru_maxpages",
	"bgwriter_flush_after", "backend_flush_after", "wal_writer_flush_after", "file_copy_method", "io_method",
	"io_workers", "effective_io_concurrency", "jit", "data_directory", "log_timezone", "server_version",
}

type copyCostSetting struct {
	Name    string `json:"name"`
	Setting string `json:"setting"`
	Unit    string `json:"unit"`
	Source  string `json:"source"`
}

func copyCostServer(ctx context.Context, t *testing.T, admin *pgx.Conn, out string) map[string]any {
	var version string
	if err := admin.QueryRow(ctx, "select version()").Scan(&version); err != nil {
		t.Fatalf("read the server's version: %v", err)
	}
	rows, err := admin.Query(ctx, "select name, setting, coalesce(unit, ''), source from pg_settings where name = any($1) order by name", copyCostSettings)
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	settings, err := pgx.CollectRows(rows, pgx.RowToStructByPos[copyCostSetting])
	if err != nil {
		t.Fatalf("read the server's settings: %v", err)
	}
	copyCostReport(t, out, "server: "+version)
	for _, s := range settings {
		copyCostReport(t, out, fmt.Sprintf("setting %s=%s%s (%s)", s.Name, s.Setting, s.Unit, s.Source))
	}
	return map[string]any{"version": version, "settings": settings}
}

func copyCostTemplateInfo(ctx context.Context, t *testing.T, admin *pgx.Conn, out, name string) map[string]any {
	var dataDir string
	var oid uint32
	var size int64
	if err := admin.QueryRow(ctx, "select current_setting('data_directory'), oid, pg_database_size(oid) from pg_database where datname = $1", name).Scan(&dataDir, &oid, &size); err != nil {
		t.Fatalf("read the size of %s: %v", name, err)
	}
	dir := filepath.Join(dataDir, "base", strconv.FormatUint(uint64(oid), 10))
	files, onDisk, err := copyCostDirSize(dir)
	if err != nil {
		t.Fatalf("read the directory of %s: %v", name, err)
	}
	copyCostReport(t, out, fmt.Sprintf("template %s: pg_database_size %d bytes; %s holds %d files of %d bytes", name, size, dir, files, onDisk))
	return map[string]any{"template": name, "oid": oid, "pg_database_size": size, "directory": dir, "files": files, "bytes": onDisk}
}

type copyCostOp struct {
	Iteration   int       `json:"iteration"`
	Strategy    string    `json:"strategy"`
	Warmup      bool      `json:"warmup,omitempty"`
	BuildStart  time.Time `json:"build_start,omitzero"`
	BuildMS     float64   `json:"build_ms,omitempty"`
	CreateStart time.Time `json:"create_start"`
	CreateMS    float64   `json:"create_ms"`
	DropStart   time.Time `json:"drop_start"`
	DropMS      float64   `json:"drop_ms"`
	build       time.Duration
	create      time.Duration
	drop        time.Duration
}

// copyCostOrder is the strategies of iteration i: file_copy first in an even one, wal_log first
// in an odd one.
func copyCostOrder(i int) [2]string {
	if i%2 == 1 {
		return [2]string{copyCostStrategies[1], copyCostStrategies[0]}
	}
	return copyCostStrategies
}

func copyCostCopy(ctx context.Context, t *testing.T, admin *pgx.Conn, template, strategy string, op *copyCostOp) {
	database, err := testdb.NewDatabaseName("copycost")
	if err != nil {
		t.Fatal(err)
	}
	ident := pgx.Identifier{database}.Sanitize()
	op.Strategy = strategy
	op.CreateStart = time.Now()
	if _, err := admin.Exec(ctx, "create database "+ident+" template "+pgx.Identifier{template}.Sanitize()+" strategy "+strategy); err != nil {
		t.Fatalf("create database %s strategy %s: %v", database, strategy, err)
	}
	op.create = time.Since(op.CreateStart)
	op.DropStart = time.Now()
	if _, err := admin.Exec(ctx, "drop database if exists "+ident); err != nil {
		t.Fatalf("drop database %s: %v", database, err)
	}
	op.drop = time.Since(op.DropStart)
	op.CreateMS, op.DropMS = copyCostMS(op.create), copyCostMS(op.drop)
}

func copyCostSeries(ctx context.Context, t *testing.T, admin *pgx.Conn, template, label, out string, extra map[string]any) {
	n := copyCostInt(t, "COPYCOST_N", 50)
	gap := copyCostDuration(t, "COPYCOST_GAP", 100*time.Millisecond)
	var warmups []copyCostOp
	for _, strategy := range copyCostStrategies {
		op := copyCostOp{Iteration: -1, Warmup: true}
		copyCostCopy(ctx, t, admin, template, strategy, &op)
		warmups = append(warmups, op)
		time.Sleep(gap)
	}
	if extra == nil {
		extra = map[string]any{}
	}
	extra["n"], extra["gap"], extra["warmups"] = n, gap.String(), warmups
	copyCostMeasure(ctx, t, admin, out, label, template, extra, func() []copyCostOp {
		var ops []copyCostOp
		for i := range n {
			for _, strategy := range copyCostOrder(i) {
				op := copyCostOp{Iteration: i}
				copyCostCopy(ctx, t, admin, template, strategy, &op)
				ops = append(ops, op)
				time.Sleep(gap)
			}
		}
		return ops
	})
}

type copyCostCheckpoint struct {
	Start     time.Time `json:"start"`
	Flags     string    `json:"flags"`
	End       time.Time `json:"end"`
	Buffers   int       `json:"buffers"`
	WriteS    float64   `json:"write_s"`
	SyncS     float64   `json:"sync_s"`
	TotalS    float64   `json:"total_s"`
	Complete  string    `json:"complete"`
	During    string    `json:"during"`
	Iteration int       `json:"iteration"`
}

type copyCostCheckpointTotal struct {
	Count   int            `json:"count"`
	Buffers int            `json:"buffers"`
	WriteS  float64        `json:"write_s"`
	SyncS   float64        `json:"sync_s"`
	TotalS  float64        `json:"total_s"`
	MaxS    float64        `json:"max_total_s"`
	Flags   map[string]int `json:"flags"`
}

// copyCostMeasure runs run, which answers the operations it timed, between two readings of the
// server's statistics and the log, and reports and stores (series-<label>.json) each strategy's
// times and the checkpoints that began during each kind of operation.
func copyCostMeasure(ctx context.Context, t *testing.T, admin *pgx.Conn, out, label, template string, extra map[string]any, run func() []copyCostOp) {
	logPath := os.Getenv("COPYCOST_PGLOG")
	if logPath == "" {
		t.Fatal("COPYCOST_PGLOG is unset")
	}
	offset := copyCostFileSize(t, logPath)
	before := copyCostStats(ctx, t, admin)
	began := time.Now()
	ops := run()
	ended := time.Now()
	after := copyCostStats(ctx, t, admin)
	logged := copyCostReadFrom(t, logPath, offset)
	if err := os.WriteFile(filepath.Join(out, "series-"+label+"-postgres.log"), logged, 0o644); err != nil {
		t.Fatal(err)
	}
	checkpoints := copyCostCheckpoints(t, logged)
	for i := range checkpoints {
		c := &checkpoints[i]
		c.During, c.Iteration = "between", -1
		if c.Start.IsZero() {
			c.During = "begun before the series"
			continue
		}
		for _, op := range ops {
			switch {
			case op.build > 0 && copyCostWithin(c.Start, op.BuildStart, op.build):
				c.During = "build " + op.Strategy
			case copyCostWithin(c.Start, op.CreateStart, op.create):
				c.During = "create " + op.Strategy
			case copyCostWithin(c.Start, op.DropStart, op.drop):
				c.During = "drop " + op.Strategy
			default:
				continue
			}
			c.Iteration = op.Iteration
			break
		}
	}
	delta := copyCostDelta(before, after)
	summary := map[string]any{}
	for _, strategy := range copyCostStrategies {
		var builds, creates, drops []float64
		for _, op := range ops {
			if op.Strategy != strategy {
				continue
			}
			creates = append(creates, op.CreateMS)
			drops = append(drops, op.DropMS)
			if op.build > 0 {
				builds = append(builds, op.BuildMS)
			}
		}
		inBuild := copyCostCheckpointSum(checkpoints, "build "+strategy)
		inCreate := copyCostCheckpointSum(checkpoints, "create "+strategy)
		inDrop := copyCostCheckpointSum(checkpoints, "drop "+strategy)
		buildSummary, createSummary, dropSummary := copyCostSummarize(builds), copyCostSummarize(creates), copyCostSummarize(drops)
		summary[strategy] = map[string]any{
			"build_ms": buildSummary, "create_ms": createSummary, "drop_ms": dropSummary,
			"checkpoints_begun_in_build": inBuild, "checkpoints_begun_in_create": inCreate, "checkpoints_begun_in_drop": inDrop,
		}
		line := fmt.Sprintf("series %s %s: CREATE ms %s; DROP ms %s; checkpoints begun during its CREATEs: %s; during its DROPs: %s",
			label, strategy, copyCostLine(createSummary), copyCostLine(dropSummary), copyCostCheckpointLine(inCreate), copyCostCheckpointLine(inDrop))
		if len(builds) > 0 {
			line += fmt.Sprintf("; the builds before them: ms %s, checkpoints begun during them: %s", copyCostLine(buildSummary), copyCostCheckpointLine(inBuild))
		}
		copyCostReport(t, out, line)
	}
	between := copyCostCheckpointSum(checkpoints, "between")
	all := copyCostCheckpointSum(checkpoints, "")
	summary["checkpoints_between"], summary["checkpoints_all"] = between, all
	checkpointer, _ := json.Marshal(delta["pg_stat_checkpointer"])
	bgwriter, _ := json.Marshal(delta["pg_stat_bgwriter"])
	wal, _ := delta["wal_lsn_bytes"].(float64)
	copyCostReport(t, out, fmt.Sprintf("series %s: %d operations from %s in %.1f s, WAL %.1f MB; checkpoints logged: %s, of them between operations: %s; pg_stat_checkpointer delta %s; pg_stat_bgwriter delta %s",
		label, len(ops), template, ended.Sub(began).Seconds(), wal/1e6, copyCostCheckpointLine(all), copyCostCheckpointLine(between), checkpointer, bgwriter))
	result := map[string]any{
		"label": label, "template": template, "began": began, "ended": ended, "summary": summary,
		"before": before, "after": after, "delta": delta, "ops": ops, "checkpoints": checkpoints,
	}
	for key, value := range extra {
		result[key] = value
	}
	copyCostWriteJSON(t, filepath.Join(out, "series-"+label+".json"), result)
}

var (
	copyCostLogLine  = regexp.MustCompile(`^(\d{4}-\d\d-\d\d \d\d:\d\d:\d\d\.\d{3}) UTC \[\d+\] LOG:  (?:[0-9A-Z]{5}: )?checkpoint (starting|complete): (.*)$`)
	copyCostComplete = regexp.MustCompile(`wrote (\d+) buffers .*write=([0-9.]+) s, sync=([0-9.]+) s, total=([0-9.]+) s`)
)

func copyCostCheckpoints(t *testing.T, logged []byte) []copyCostCheckpoint {
	var all []copyCostCheckpoint
	seen, read := 0, 0
	scanner := bufio.NewScanner(bytes.NewReader(logged))
	scanner.Buffer(make([]byte, 1<<20), 1<<20)
	for scanner.Scan() {
		line := scanner.Text()
		if strings.Contains(line, "checkpoint starting: ") || strings.Contains(line, "checkpoint complete: ") {
			seen++
		}
		m := copyCostLogLine.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		read++
		at, err := time.ParseInLocation("2006-01-02 15:04:05.000", m[1], time.UTC)
		if err != nil {
			t.Fatalf("read the time of %q: %v", line, err)
		}
		if m[2] == "starting" {
			all = append(all, copyCostCheckpoint{Start: at, Flags: m[3]})
			continue
		}
		if len(all) == 0 || !all[len(all)-1].End.IsZero() {
			all = append(all, copyCostCheckpoint{})
		}
		c := &all[len(all)-1]
		c.End, c.Complete = at, m[3]
		d := copyCostComplete.FindStringSubmatch(m[3])
		if d == nil {
			t.Errorf("checkpoint line not read: %s", line)
			continue
		}
		c.Buffers, _ = strconv.Atoi(d[1])
		c.WriteS, _ = strconv.ParseFloat(d[2], 64)
		c.SyncS, _ = strconv.ParseFloat(d[3], 64)
		c.TotalS, _ = strconv.ParseFloat(d[4], 64)
	}
	if err := scanner.Err(); err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	if read != seen {
		t.Errorf("the log holds %d checkpoint lines and %d of them were read: a log_line_prefix or time zone other than '%%m [%%p] ' in UTC", seen, read)
	}
	return all
}

func copyCostWithin(at, start time.Time, took time.Duration) bool {
	return !at.Before(start.Truncate(time.Millisecond)) && !at.After(start.Add(took))
}

func copyCostCheckpointSum(all []copyCostCheckpoint, during string) copyCostCheckpointTotal {
	sum := copyCostCheckpointTotal{Flags: map[string]int{}}
	for _, c := range all {
		if during != "" && c.During != during {
			continue
		}
		sum.Count++
		sum.Buffers += c.Buffers
		sum.WriteS += c.WriteS
		sum.SyncS += c.SyncS
		sum.TotalS += c.TotalS
		sum.MaxS = max(sum.MaxS, c.TotalS)
		sum.Flags[c.Flags]++
	}
	return sum
}

func copyCostCheckpointLine(sum copyCostCheckpointTotal) string {
	return fmt.Sprintf("%d (%d buffers, write %.3f s, total %.3f s, longest %.3f s)", sum.Count, sum.Buffers, sum.WriteS, sum.TotalS, sum.MaxS)
}

func copyCostStats(ctx context.Context, t *testing.T, admin *pgx.Conn) map[string]any {
	var at time.Time
	var walBytes float64
	var checkpointer, bgwriter, wal string
	if err := admin.QueryRow(ctx, `select clock_timestamp(), pg_wal_lsn_diff(pg_current_wal_lsn(), '0/0')::float8,
		(select row_to_json(c)::text from pg_stat_checkpointer c),
		(select row_to_json(b)::text from pg_stat_bgwriter b),
		(select row_to_json(w)::text from pg_stat_wal w)`).Scan(&at, &walBytes, &checkpointer, &bgwriter, &wal); err != nil {
		t.Fatalf("read the server's statistics: %v", err)
	}
	stats := map[string]any{"at": at, "wal_lsn_bytes": walBytes}
	for view, text := range map[string]string{"pg_stat_checkpointer": checkpointer, "pg_stat_bgwriter": bgwriter, "pg_stat_wal": wal} {
		var values map[string]any
		if err := json.Unmarshal([]byte(text), &values); err != nil {
			t.Fatalf("read %s: %v", view, err)
		}
		stats[view] = values
	}
	return stats
}

func copyCostDelta(before, after map[string]any) map[string]any {
	delta := map[string]any{}
	for key, value := range after {
		switch value := value.(type) {
		case float64:
			if old, ok := before[key].(float64); ok {
				delta[key] = value - old
			}
		case map[string]any:
			if old, ok := before[key].(map[string]any); ok {
				delta[key] = copyCostDelta(old, value)
			}
		}
	}
	return delta
}

type copyCostWriter struct {
	Writer       int                `json:"writer"`
	Database     string             `json:"database"`
	Transactions int                `json:"transactions"`
	Inserted     int64              `json:"inserted"`
	Updated      int64              `json:"updated"`
	Deleted      int64              `json:"deleted"`
	Errors       int                `json:"errors"`
	FirstError   string             `json:"first_error,omitempty"`
	LatencyMS    map[string]float64 `json:"transaction_ms"`
	latencies    []float64
}

func copyCostWriters(ctx context.Context, t *testing.T, admin *pgx.Conn, server *url.URL, template, out string) {
	count := copyCostInt(t, "COPYCOST_WRITERS", 4)
	tps := copyCostInt(t, "COPYCOST_WRITER_TPS", 50)
	rows := copyCostInt(t, "COPYCOST_WRITER_ROWS", 10)
	warm := copyCostDuration(t, "COPYCOST_WRITER_WARMUP", 10*time.Second)
	ready, stop := os.Getenv("COPYCOST_READY"), os.Getenv("COPYCOST_STOP")
	if ready == "" || stop == "" {
		t.Fatal("COPYCOST_READY and COPYCOST_STOP must name files")
	}
	const recent, kept = 1000, 5000
	writers := make([]copyCostWriter, count)
	conns := make([]*pgx.Conn, count)
	for i := range count {
		database := fmt.Sprintf("copycost_writer_%d", i+1)
		ident := pgx.Identifier{database}.Sanitize()
		if _, err := admin.Exec(ctx, "drop database if exists "+ident); err != nil {
			t.Fatalf("drop %s: %v", database, err)
		}
		if _, err := admin.Exec(ctx, "create database "+ident+" template "+pgx.Identifier{template}.Sanitize()); err != nil {
			t.Fatalf("create %s: %v", database, err)
		}
		conn, err := pgx.Connect(ctx, testdb.DatabaseURL(*server, database))
		if err != nil {
			t.Fatalf("connect to %s: %v", database, err)
		}
		defer conn.Close(ctx)
		if _, err := conn.Exec(ctx, fmt.Sprintf(`create table copycost_load (id bigint primary key, n int not null, body text not null, updated_at timestamptz not null default now());
			create index on copycost_load (n);
			insert into copycost_load (id, n, body) select g, g %% 1000, repeat(md5(g::text), 11) from generate_series(1, %d) g`, recent)); err != nil {
			t.Fatalf("make the table of %s: %v", database, err)
		}
		conns[i] = conn
		writers[i] = copyCostWriter{Writer: i + 1, Database: database}
	}
	stopping := make(chan struct{})
	go func() {
		for {
			if _, err := os.Stat(stop); err == nil {
				close(stopping)
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
	}()
	loadStart := copyCostStats(ctx, t, admin)
	began := time.Now()
	interval := time.Second / time.Duration(tps)
	var wg sync.WaitGroup
	for i := range writers {
		wg.Add(1)
		go func(w *copyCostWriter, conn *pgx.Conn) {
			defer wg.Done()
			rng := rand.New(rand.NewPCG(uint64(w.Writer), 8088))
			next, oldest := int64(recent+1), int64(1)
			ticker := time.NewTicker(interval)
			defer ticker.Stop()
			for {
				select {
				case <-stopping:
					return
				case <-ticker.C:
				}
				inserts := make([]int64, rows)
				for k := range inserts {
					inserts[k] = next + int64(k)
				}
				low := max(oldest, next-recent)
				updates := make([]int64, rows)
				for k := range updates {
					updates[k] = low + rng.Int64N(next-low)
				}
				var deletes []int64
				if next+int64(rows)-oldest > kept {
					deletes = make([]int64, rows)
					for k := range deletes {
						deletes[k] = oldest + int64(k)
					}
				}
				start := time.Now()
				var updated, deleted int64
				err := pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
					if _, err := tx.Exec(ctx, `insert into copycost_load (id, n, body) select id, id % 1000, repeat(md5(id::text), 11) from unnest($1::bigint[]) id`, inserts); err != nil {
						return err
					}
					tag, err := tx.Exec(ctx, `update copycost_load set body = repeat(md5((id + $2)::text), 11), updated_at = now() where id = any($1)`, updates, start.UnixNano())
					if err != nil {
						return err
					}
					updated = tag.RowsAffected()
					if deletes != nil {
						tag, err := tx.Exec(ctx, `delete from copycost_load where id = any($1)`, deletes)
						if err != nil {
							return err
						}
						deleted = tag.RowsAffected()
					}
					return nil
				})
				w.latencies = append(w.latencies, copyCostMS(time.Since(start)))
				if err != nil {
					w.Errors++
					if w.FirstError == "" {
						w.FirstError = err.Error()
					}
					continue
				}
				w.Transactions++
				w.Inserted += int64(rows)
				w.Updated += updated
				w.Deleted += deleted
				next += int64(rows)
				if deletes != nil {
					oldest += int64(rows)
				}
			}
		}(&writers[i], conns[i])
	}
	select {
	case <-time.After(warm):
	case <-stopping:
	}
	warmed := copyCostStats(ctx, t, admin)
	if err := os.WriteFile(ready, []byte(time.Now().UTC().Format(time.RFC3339Nano)+"\n"), 0o644); err != nil {
		t.Fatalf("write %s: %v", ready, err)
	}
	<-stopping
	wg.Wait()
	ended := time.Now()
	loadEnd := copyCostStats(ctx, t, admin)
	elapsed := ended.Sub(began).Seconds()
	warmWAL := copyCostDelta(loadStart, warmed)["wal_lsn_bytes"].(float64)
	warmSeconds := warmed["at"].(time.Time).Sub(loadStart["at"].(time.Time)).Seconds()
	loadWAL := copyCostDelta(loadStart, loadEnd)["wal_lsn_bytes"].(float64)
	failed := 0
	for i := range writers {
		w := &writers[i]
		w.LatencyMS = copyCostSummarize(w.latencies)
		failed += w.Errors
		copyCostReport(t, out, fmt.Sprintf("writer %d (%s): %d transactions in %.1f s (%.1f/s of %d/s asked), each %d inserts, %d updates of its newest %d rows and %d deletes of its oldest beyond %d: %d inserted, %d updated, %d deleted; transaction ms %s; errors %d %s",
			w.Writer, w.Database, w.Transactions, elapsed, float64(w.Transactions)/elapsed, tps, rows, rows, recent, rows, kept,
			w.Inserted, w.Updated, w.Deleted, copyCostLine(w.LatencyMS), w.Errors, w.FirstError))
	}
	copyCostReport(t, out, fmt.Sprintf("writers: WAL %.2f MB/s over the %.1f s warm-up, the writers alone; %.2f MB/s over the whole %.1f s of writing",
		warmWAL/1e6/warmSeconds, warmSeconds, loadWAL/1e6/elapsed, elapsed))
	copyCostWriteJSON(t, filepath.Join(out, "writers.json"), map[string]any{
		"writers": writers, "tps": tps, "rows": rows, "recent": recent, "kept": kept, "began": began, "ended": ended,
		"load_start": loadStart, "warmed": warmed, "load_end": loadEnd,
		"warmup_delta": copyCostDelta(loadStart, warmed), "load_delta": copyCostDelta(loadStart, loadEnd),
	})
	if failed > 0 {
		t.Errorf("%d writer transactions failed", failed)
	}
}

func copyCostInt(t *testing.T, name string, fallback int) int {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < 1 {
		t.Fatalf("%s=%q is no positive whole number", name, raw)
	}
	return value
}

func copyCostDuration(t *testing.T, name string, fallback time.Duration) time.Duration {
	raw := os.Getenv(name)
	if raw == "" {
		return fallback
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < 0 {
		t.Fatalf("%s=%q is no duration", name, raw)
	}
	return value
}

func copyCostMS(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// copyCostSummarize gives n, min, max, mean, the median (the mean of the two middle values of an
// even n) and the 90th percentile by nearest rank (the ceil(0.9 n)-th smallest).
func copyCostSummarize(values []float64) map[string]float64 {
	if len(values) == 0 {
		return map[string]float64{"n": 0}
	}
	sorted := slices.Sorted(slices.Values(values))
	n := len(sorted)
	median := sorted[n/2]
	if n%2 == 0 {
		median = (sorted[n/2-1] + sorted[n/2]) / 2
	}
	var sum float64
	for _, v := range sorted {
		sum += v
	}
	return map[string]float64{
		"n": float64(n), "min": sorted[0], "median": median, "p90": sorted[int(math.Ceil(0.9*float64(n)))-1],
		"max": sorted[n-1], "mean": sum / float64(n),
	}
}

func copyCostLine(s map[string]float64) string {
	if s["n"] == 0 {
		return "n=0"
	}
	return fmt.Sprintf("n=%d median=%.1f p90=%.1f max=%.1f min=%.1f", int(s["n"]), s["median"], s["p90"], s["max"], s["min"])
}

func copyCostDirSize(dir string) (int, int64, error) {
	files, size := 0, int64(0)
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !entry.Type().IsRegular() {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files++
		size += info.Size()
		return nil
	})
	return files, size, err
}

func copyCostFileSize(t *testing.T, path string) int64 {
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("read the size of the server's log: %v", err)
	}
	return info.Size()
}

func copyCostReadFrom(t *testing.T, path string, offset int64) []byte {
	file, err := os.Open(path)
	if err != nil {
		t.Fatalf("open the server's log: %v", err)
	}
	defer file.Close()
	if _, err := file.Seek(offset, io.SeekStart); err != nil {
		t.Fatalf("seek in the server's log: %v", err)
	}
	logged, err := io.ReadAll(file)
	if err != nil {
		t.Fatalf("read the server's log: %v", err)
	}
	return logged
}

func copyCostWriteJSON(t *testing.T, path string, value any) {
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", path, err)
	}
	if err := os.WriteFile(path, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", path, err)
	}
}

func copyCostReport(t *testing.T, out, line string) {
	t.Log(line)
	file, err := os.OpenFile(filepath.Join(out, "summary.txt"), os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatalf("open summary.txt: %v", err)
	}
	defer file.Close()
	if _, err := fmt.Fprintln(file, line); err != nil {
		t.Fatalf("write summary.txt: %v", err)
	}
}
