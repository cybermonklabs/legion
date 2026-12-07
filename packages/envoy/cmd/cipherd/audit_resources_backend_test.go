//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

type backendOperation struct {
	PID                                      uint32
	Serial                                   int
	Begin, End                               time.Time
	ResetOK                                  bool
	BaselineRSS, VmHWM, AnonPeak, SharedPeak int64
	MemoryContexts, TemporaryBytes           int64
}
type backendResources struct {
	t          *testing.T
	container  string
	mu         sync.Mutex
	operations []backendOperation
	current    map[uint32]int
	err        string
	stop       func()
	cancel     context.CancelFunc
	done       chan struct{}
	db         *pgx.Conn
	dbMu       sync.Mutex
	since      time.Time
	tempBefore int64
}

func startBackendResources(t *testing.T, ctx context.Context, dsn string, relay *pgrelay.Relay) *backendResources {
	t.Helper()
	r := &backendResources{t: t, container: os.Getenv("AUDIT_PG_SERVICE_CONTAINER"), current: map[uint32]int{}, since: time.Now()}
	ctx, r.cancel = context.WithCancel(ctx)
	r.done = make(chan struct{})
	conn, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	r.db = conn
	if e = conn.QueryRow(ctx, `select temp_bytes from pg_stat_database where datname=current_database()`).Scan(&r.tempBefore); e != nil {
		t.Fatal(e)
	}
	r.stop = relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		q := sourceSQL(s.SQL)
		if strings.HasPrefix(q, "declare audit_projection_v1 ") {
			r.begin(s.PID)
		}
		if q == "close audit_projection_v1" || q == "rollback" {
			r.end(ctx, s.PID)
		}
		return pgrelay.Steering{}
	})
	go func() {
		defer close(r.done)
		ticker := time.NewTicker(100 * time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				r.mu.Lock()
				pids := make([]uint32, 0, len(r.current))
				for pid := range r.current {
					pids = append(pids, pid)
				}
				r.mu.Unlock()
				for _, pid := range pids {
					r.sample(pid)
				}
			}
		}
	}()
	t.Cleanup(r.Close)
	return r
}
func (r *backendResources) fail(why string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.err == "" {
		r.err = why
	}
}

// begin, status, sample and end run in the relay's hook and the sampler's goroutine, never the
// test's, so each reports what it could not observe through fail, which Report answers, and none
// fails r.t.
func (r *backendResources) begin(pid uint32) {
	if r.container == "" {
		r.fail("AUDIT_PG_SERVICE_CONTAINER is missing")
		return
	}
	script := fmt.Sprintf("echo 5 > /proc/%d/clear_refs; printf 'reset=%%s\\n' \"$?\"", pid)
	args := r.postgresExec("sh", "-c", script)
	raw, code, err := auditDockerRun(args...)
	if err != nil {
		r.fail(err.Error())
		return
	}
	r.capture("pg-backend-clear-refs.txt", args, raw, code)
	ok := code == 0 && parseAuditClearRefs(raw)
	r.mu.Lock()
	index := len(r.operations)
	r.operations = append(r.operations, backendOperation{PID: pid, Serial: index + 1, Begin: time.Now(), ResetOK: ok})
	r.current[pid] = index
	r.mu.Unlock()
	if !ok {
		r.fail("backend clear_refs value 5 unavailable")
	}
	p, valid := r.status(pid)
	if valid {
		r.mu.Lock()
		r.operations[index].BaselineRSS = p.VmRSS
		r.mu.Unlock()
		r.observe(pid, p)
	}
}

// postgresExec is the docker argv that runs argv in the PostgreSQL service container as postgres.
func (r *backendResources) postgresExec(argv ...string) []string {
	return append([]string{"exec", "--user", "postgres", r.container}, argv...)
}

// capture keeps a hook's first docker output as the capture name, under the command that ran.
func (r *backendResources) capture(name string, args []string, raw string, code int) {
	if err := auditFixtureRecord(name, append([]string{"docker"}, args...), raw, code); err != nil {
		r.fail("keep the " + name + " capture: " + err.Error())
	}
}
func (r *backendResources) status(pid uint32) (procStatus, bool) {
	args := r.postgresExec("cat", "/proc/"+strconv.FormatUint(uint64(pid), 10)+"/status")
	raw, code, err := auditDockerRun(args...)
	if err != nil {
		r.fail(err.Error())
		return procStatus{}, false
	}
	if code != 0 {
		r.fail("owned source backend status became unavailable")
		return procStatus{}, false
	}
	r.capture("pg-backend-status.txt", args, raw, code)
	p, e := parseAuditProcStatus(raw)
	if e != nil || p.needs("VmRSS", "VmHWM", "RssAnon", "RssShmem") != nil {
		r.fail("backend VmRSS/VmHWM/RssAnon/RssShmem unavailable")
		return p, false
	}
	return p, true
}
func (r *backendResources) observe(pid uint32, p procStatus) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if i, ok := r.current[pid]; ok {
		op := &r.operations[i]
		op.VmHWM = max(op.VmHWM, p.VmHWM)
		op.AnonPeak = max(op.AnonPeak, p.RssAnon)
		op.SharedPeak = max(op.SharedPeak, p.RssShmem)
	}
}
func (r *backendResources) sample(pid uint32) {
	if r.container == "" {
		return
	}
	if p, ok := r.status(pid); ok {
		r.observe(pid, p)
	}
}
func (r *backendResources) end(ctx context.Context, pid uint32) {
	r.mu.Lock()
	_, open := r.current[pid]
	r.mu.Unlock()
	if !open {
		return
	}
	r.sample(pid)
	r.dbMu.Lock()
	var ok bool
	e := r.db.QueryRow(ctx, "select pg_log_backend_memory_contexts($1)", int32(pid)).Scan(&ok)
	r.dbMu.Unlock()
	if e != nil || !ok {
		r.fail("backend memory-context observation unavailable")
	}
	r.mu.Lock()
	if i, open := r.current[pid]; open {
		r.operations[i].End = time.Now()
		delete(r.current, pid)
	}
	r.mu.Unlock()
}
func (r *backendResources) Close() {
	if r.cancel == nil {
		return
	}
	r.stop()
	r.cancel()
	<-r.done
	r.cancel = nil
	// A hook that already passed Steer's stop may still hold the connection.
	r.dbMu.Lock()
	_ = r.db.Close(context.Background())
	r.dbMu.Unlock()
}
func (r *backendResources) Report(ctx context.Context) (map[string]any, error) {
	r.mu.Lock()
	reason := r.err
	r.mu.Unlock()
	if reason != "" {
		return nil, fmt.Errorf("%s", reason)
	}
	// Retain only these backend resource records. Server errors, statements and parameter values
	// never leave the PostgreSQL log through this fixture.
	raw, code := auditDocker(r.t, "logs", "--since", r.since.UTC().Format(time.RFC3339Nano), r.container)
	if code != 0 {
		return nil, fmt.Errorf("PostgreSQL service logs unavailable")
	}
	var safe []string
	for line := range strings.Lines(raw) {
		if strings.Contains(line, "temporary file:") || strings.Contains(line, "logging memory contexts of PID") || strings.Contains(line, "Grand total:") {
			safe = append(safe, line)
		}
	}
	capture := strings.Join(safe, "")
	auditFixtureCapture(r.t, "pg-log-resources.txt", []string{"docker", "logs", "--since", r.since.UTC().Format(time.RFC3339Nano), r.container, "[retain only temporary-file, memory PID and Grand total records]"}, capture, code)
	logs, e := parseAuditPGLogs(capture)
	if e != nil {
		return nil, e
	}
	r.mu.Lock()
	operations := append([]backendOperation(nil), r.operations...)
	r.mu.Unlock()
	for _, l := range logs {
		chosen := -1
		for i, op := range operations {
			if op.PID == l.PID && !l.At.IsZero() && !l.At.Before(op.Begin) {
				chosen = i
			}
		}
		if chosen < 0 {
			continue
		}
		if l.Kind == "temp" {
			operations[chosen].TemporaryBytes += l.Bytes
		} else {
			operations[chosen].MemoryContexts = max(operations[chosen].MemoryContexts, l.Bytes)
		}
	}
	if len(operations) == 0 {
		return nil, fmt.Errorf("no source backend operation was measured")
	}
	var cumulativeTemp int64
	for _, op := range operations {
		if !op.ResetOK || op.End.IsZero() || op.MemoryContexts == 0 {
			return nil, fmt.Errorf("backend %d operation %d lacks reset, end or memory-context observation", op.PID, op.Serial)
		}
		cumulativeTemp += op.TemporaryBytes
	}
	r.dbMu.Lock()
	defer r.dbMu.Unlock()
	var tempAfter int64
	if e := r.db.QueryRow(ctx, `select temp_bytes from pg_stat_database where datname=current_database()`).Scan(&tempAfter); e != nil {
		return nil, e
	}
	rows, e := r.db.Query(ctx, `select name,setting,coalesce(unit,'') from pg_settings where name=any($1) order by name`, []string{"work_mem", "temp_file_limit", "max_connections", "shared_buffers", "idle_in_transaction_session_timeout", "tcp_keepalives_idle", "tcp_keepalives_interval", "tcp_keepalives_count", "tcp_user_timeout", "log_temp_files", "max_stack_depth"})
	if e != nil {
		return nil, e
	}
	var settings []auditPGSetting
	tempLogging := false
	for rows.Next() {
		var s auditPGSetting
		if e = rows.Scan(&s.Name, &s.Setting, &s.Unit); e != nil {
			break
		}
		settings = append(settings, s)
		if s.Name == "log_temp_files" && s.Setting == "0" {
			tempLogging = true
		}
	}
	rows.Close()
	if e != nil {
		return nil, e
	}
	if e = rows.Err(); e != nil {
		return nil, e
	}
	b, _ := json.Marshal(settings)
	auditFixtureCapture(r.t, "pg-settings.json", []string{"SQL", "select name,setting,coalesce(unit,'') from pg_settings where name=any($1) order by name"}, string(b), 0)
	if _, e = parseAuditPGSettings(b); e != nil {
		return nil, e
	}
	if !tempLogging {
		return nil, fmt.Errorf("scenario server does not expose log_temp_files=0")
	}
	var tmp json.RawMessage
	if e := r.db.QueryRow(ctx, `select coalesce(json_agg(t),'[]') from pg_ls_tmpdir() t`).Scan(&tmp); e != nil {
		return nil, e
	}
	auditFixtureCapture(r.t, "pg-ls-tmpdir.json", []string{"SQL", "select coalesce(json_agg(t),'[]') from pg_ls_tmpdir() t"}, string(tmp), 0)
	args := r.postgresExec("sh", "-c", `cat /proc/sys/net/ipv4/tcp_retries2 /proc/sys/net/ipv4/tcp_keepalive_time /proc/sys/net/ipv4/tcp_keepalive_intvl /proc/sys/net/ipv4/tcp_keepalive_probes; df -Pk "$PGDATA"; cat /sys/fs/cgroup/memory.max`)
	kernel, code := auditDocker(r.t, args...)
	auditFixtureCapture(r.t, "pg-kernel-and-headroom.txt", append([]string{"docker"}, args...), kernel, code)
	if code != 0 {
		return nil, fmt.Errorf("database kernel/headroom observations unavailable")
	}
	return map[string]any{"operations": operations, "cumulative_backend_temp_bytes": cumulativeTemp, "database_temp_bytes": tempAfter - r.tempBefore, "settings": settings, "headroom_capture": "pg-kernel-and-headroom.txt", "residual_temp": tmp, "aggregate_verdict": "not-decided-here", "consumer": "INFRA-8223", "predicate": "sum(live RssAnon + temp) + sum(orphan RssAnon + temp for configured lifetime) + overlapping retries + shared_buffers once <= measured free database memory and temporary-storage headroom"}, nil
}
