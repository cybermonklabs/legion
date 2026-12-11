//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
)

type backendOperation struct {
	PID                                      uint32
	Serial                                   int
	Conn, DeclareOrdinal, CloseOrdinal       int
	Read                                     uint64
	Fill                                     int
	Kind                                     string
	Rows, Fetched                            []resourceRowIdentity
	Begin, End                               time.Time
	ResetOK                                  bool
	BaselineRSS, VmHWM, AnonPeak, SharedPeak int64
	MemoryContexts, TemporaryBytes           int64
}
type backendResources struct {
	t *testing.T
	// service is the PostgreSQL service container (auditPGService), nil when it cannot be read.
	service    testcontainers.Container
	mu         sync.Mutex
	operations []backendOperation
	current    map[uint32]int
	err        string
	stop       func()
	cancel     context.CancelFunc
	done       chan struct{}
	db         *pgx.Conn
	dbMu       sync.Mutex
	// logFrom is the length of the service's log when the rig started: Report reads only what the
	// log gained after it, as `docker logs --since` that moment would.
	logFrom    int
	tempBefore int64
	boundary   resourceMeasurementBoundary
}

func startBackendResources(t *testing.T, ctx context.Context, dsn string, relay *pgrelay.Relay) *backendResources {
	t.Helper()
	r := &backendResources{t: t, current: map[uint32]int{}}
	if service, err := auditPGService(); err != nil {
		r.fail(err.Error())
	} else if log, err := containerLog(ctx, service); err != nil {
		r.fail("PostgreSQL service logs unavailable")
	} else {
		r.service, r.logFrom = service, len(log)
	}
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
	r.boundary = resourceBackendBoundary(relay.Statements())
	r.stop = relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		q := sourceSQL(s.SQL)
		// Each source operation is a per-row fill's portal or a run's, from its DECLARE to its
		// CLOSE or ROLLBACK.
		if strings.HasPrefix(q, "declare "+auditFillCursor+" ") || strings.HasPrefix(q, "declare "+auditRunCursor+" ") {
			r.begin(s)
		}
		if q == "close "+auditFillCursor || q == "close "+auditRunCursor || q == "rollback" {
			r.end(ctx, s)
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
func (r *backendResources) begin(s pgrelay.StatementStart) {
	pid := s.PID
	if r.service == nil {
		// startBackendResources recorded why.
		return
	}
	raw, code, command, err := r.postgresExec("sh", "-c", fmt.Sprintf("echo 5 > /proc/%d/clear_refs; printf 'reset=%%s\\n' \"$?\"", pid))
	if err != nil {
		r.fail(err.Error())
		return
	}
	r.capture("pg-backend-clear-refs.txt", command, raw, code)
	ok := code == 0 && parseAuditClearRefs(raw)
	r.mu.Lock()
	index := len(r.operations)
	r.operations = append(r.operations, backendOperation{PID: pid, Serial: index + 1, Conn: s.Conn, DeclareOrdinal: s.Ordinal, Begin: time.Now(), ResetOK: ok})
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

// postgresExec runs argv in the PostgreSQL service container as postgres (containerExec), and
// answers with its output and status the command a capture of it records. A hook runs it, so it
// has no test's context: like the docker exec it replaces, it ends when the process does.
func (r *backendResources) postgresExec(argv ...string) (raw string, code int, command []string, err error) {
	raw, code, err = containerExec(context.Background(), r.service, "postgres", argv...)
	return raw, code, containerCommand(r.service, "exec", append([]string{"--user", "postgres"}, argv...)...), err
}

// capture keeps a hook's first output as the capture name, under the command that ran.
func (r *backendResources) capture(name string, command []string, raw string, code int) {
	if err := auditFixtureRecord(name, command, raw, code); err != nil {
		r.fail("keep the " + name + " capture: " + err.Error())
	}
}
func (r *backendResources) status(pid uint32) (procStatus, bool) {
	raw, code, command, err := r.postgresExec("cat", "/proc/"+strconv.FormatUint(uint64(pid), 10)+"/status")
	if err != nil {
		r.fail(err.Error())
		return procStatus{}, false
	}
	if code != 0 {
		r.fail("owned source backend status became unavailable")
		return procStatus{}, false
	}
	r.capture("pg-backend-status.txt", command, raw, code)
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
	if r.service == nil {
		return
	}
	if p, ok := r.status(pid); ok {
		r.observe(pid, p)
	}
}
func (r *backendResources) end(ctx context.Context, s pgrelay.StatementStart) {
	pid := s.PID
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
		r.operations[i].CloseOrdinal = s.Ordinal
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
func (r *backendResources) Report(ctx context.Context, attribution resourceAttribution) (map[string]any, error) {
	r.mu.Lock()
	reason := r.err
	r.mu.Unlock()
	if reason != "" {
		return nil, fmt.Errorf("%s", reason)
	}
	// Retain only these backend resource records. Server errors, statements and parameter values
	// never leave the PostgreSQL log through this fixture.
	log, err := containerLog(ctx, r.service)
	if err != nil {
		return nil, fmt.Errorf("PostgreSQL service logs unavailable")
	}
	if len(log) < r.logFrom {
		return nil, fmt.Errorf("the PostgreSQL service log is shorter than when this rig started")
	}
	raw := log[r.logFrom:]
	var safe []string
	for line := range strings.Lines(raw) {
		if strings.Contains(line, "temporary file:") || strings.Contains(line, "logging memory contexts of PID") || strings.Contains(line, "Grand total:") {
			safe = append(safe, line)
		}
	}
	capture := strings.Join(safe, "")
	auditFixtureCapture(r.t, "pg-log-resources.txt", containerCommand(r.service, "logs", "--from-byte", strconv.Itoa(r.logFrom), "[retain only temporary-file, memory PID and Grand total records]"), capture, 0)
	logs, e := parseAuditPGLogs(capture)
	if e != nil {
		return nil, e
	}
	r.mu.Lock()
	operations := append([]backendOperation(nil), r.operations...)
	r.mu.Unlock()
	unknown := func(err error) (map[string]any, error) {
		return map[string]any{"operations": operations, "measurement_boundary": r.boundary, "row_attribution": "UNKNOWN"}, err
	}
	if err := resourceBackendLogCosts(operations, attribution.Sources, logs); err != nil {
		return unknown(err)
	}
	if len(operations) == 0 {
		return unknown(fmt.Errorf("no source backend operation was measured"))
	}
	var cumulativeTemp int64
	for _, op := range operations {
		if !op.ResetOK || op.End.IsZero() || op.MemoryContexts == 0 {
			return unknown(fmt.Errorf("backend %d operation %d lacks reset, end or memory-context observation", op.PID, op.Serial))
		}
		cumulativeTemp += op.TemporaryBytes
	}
	operations, perRow, err := resourceBackendAttribution(operations, attribution, r.boundary)
	if err != nil {
		return unknown(err)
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
	kernel, code, command, err := r.postgresExec("sh", "-c", `cat /proc/sys/net/ipv4/tcp_retries2 /proc/sys/net/ipv4/tcp_keepalive_time /proc/sys/net/ipv4/tcp_keepalive_intvl /proc/sys/net/ipv4/tcp_keepalive_probes; df -Pk "$PGDATA"; cat /sys/fs/cgroup/memory.max`)
	if err != nil {
		return nil, fmt.Errorf("database kernel/headroom observations unavailable: %w", err)
	}
	auditFixtureCapture(r.t, "pg-kernel-and-headroom.txt", command, kernel, code)
	if code != 0 {
		return nil, fmt.Errorf("database kernel/headroom observations unavailable")
	}
	return map[string]any{"operations": operations, "measurement_boundary": r.boundary, "rows": perRow, "row_cost_rule": "full operation costs across all measured reads/retries; every selected run member includes the full SHARED cost, including prefetch/drop/fallback; overlapping row totals must not be added", "cumulative_backend_temp_bytes": cumulativeTemp, "database_temp_bytes": tempAfter - r.tempBefore, "settings": settings, "headroom_capture": "pg-kernel-and-headroom.txt", "residual_temp": tmp, "aggregate_verdict": "not-decided-here", "consumer": "the staging headroom check", "predicate": "sum(live RssAnon + temp) + sum(orphan RssAnon + temp for configured lifetime) + overlapping retries + shared_buffers once <= measured free database memory and temporary-storage headroom"}, nil
}
