//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/testcontainers/testcontainers-go"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest/pgrelay"
	"github.com/sjawhar/envoy/internal/testwait"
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

func (op backendOperation) matchesSource(source resourceNativeOperation) bool {
	return op.Conn == source.Conn && op.PID == source.PID && op.DeclareOrdinal == source.DeclareOrdinal
}

// backendResourceDB is the report connection and the completion hook's memory-context query.
type backendResourceDB interface {
	QueryRow(context.Context, string, ...any) pgx.Row
	Query(context.Context, string, ...any) (pgx.Rows, error)
	Close(context.Context) error
}

type backendResources struct {
	t *testing.T
	// service is the PostgreSQL service container (auditPGService), nil when it cannot be read.
	service     testcontainers.Container
	mu          sync.Mutex
	operations  []backendOperation
	current     map[uint32]int
	err         string
	stop        func()
	cutOnce     sync.Once
	closeOnce   sync.Once
	cut         bool
	detached    bool
	cutAt       time.Time
	cutDeadline time.Time
	hooks       int
	ctx         context.Context
	cancel      context.CancelFunc
	done        chan struct{}
	db          backendResourceDB
	dbMu        sync.Mutex
	// logFrom is the length of the service's log when the rig started: Report reads only what the
	// log gained after it, as `docker logs --since` that moment would.
	logFrom    int
	tempBefore int64
	boundary   resourceMeasurementBoundary
}

// newBackendResources is the rig before any observation: no open source, a sampler that has not
// stopped, a window with no recorded prefix, and an observation context under ctx that Cut
// cancels. A test sets the service, connection and hooks the rig observes through.
func newBackendResources(t *testing.T, ctx context.Context) *backendResources {
	r := &backendResources{t: t, current: map[uint32]int{}, done: make(chan struct{}), boundary: resourceBackendBoundary(nil)}
	r.ctx, r.cancel = context.WithCancel(ctx)
	return r
}

func startBackendResources(t *testing.T, ctx context.Context, dsn string, relay *pgrelay.Relay) *backendResources {
	t.Helper()
	r := newBackendResources(t, ctx)
	if service, err := auditPGService(); err != nil {
		r.fail(err.Error())
	} else if log, err := containerLog(ctx, service); err != nil {
		r.fail("PostgreSQL service logs unavailable")
	} else {
		r.service, r.logFrom = service, len(log)
	}
	ctx = r.ctx
	conn, e := pgx.Connect(ctx, dsn)
	if e != nil {
		t.Fatal(e)
	}
	r.db = conn
	if e = conn.QueryRow(ctx, `select temp_bytes from pg_stat_database where datname=current_database()`).Scan(&r.tempBefore); e != nil {
		t.Fatal(e)
	}
	// The window opens after what the relay recorded before the hook below.
	r.boundary = resourceBackendBoundary(relay.Statements())
	r.stop = relay.Steer(func(s pgrelay.StatementStart) pgrelay.Steering {
		return r.steer(ctx, s)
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
					r.sample(ctx, pid)
				}
			}
		}
	}()
	t.Cleanup(r.Close)
	return r
}

// enterHook closes admission of new sources at the cut, but still admits the completion of an
// already measured source. Detaching also rejects callbacks copied before the hook was removed.
func (r *backendResources) enterHook(s pgrelay.StatementStart, completion bool) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	i, open := r.current[s.PID]
	if r.detached || r.cut && (!completion || !open || r.operations[i].Conn != s.Conn) {
		return false
	}
	r.hooks++
	return true
}

func (r *backendResources) steer(ctx context.Context, s pgrelay.StatementStart) pgrelay.Steering {
	q := sourceSQL(s.SQL)
	declaration := strings.HasPrefix(q, "declare "+auditFillCursor+" ") || strings.HasPrefix(q, "declare "+auditRunCursor+" ")
	completion := q == "close "+auditFillCursor || q == "close "+auditRunCursor || q == "rollback"
	if (!declaration && !completion) || !r.enterHook(s, completion) {
		return pgrelay.Steering{}
	}
	defer func() {
		r.mu.Lock()
		r.hooks--
		r.mu.Unlock()
	}()
	// Each source operation is a per-row fill's portal or a run's, from DECLARE to CLOSE/ROLLBACK.
	if declaration {
		r.begin(ctx, s)
	}
	if completion {
		r.end(ctx, s)
	}
	return pgrelay.Steering{}
}

// Cut closes source admission, drains admitted sources and callbacks, detaches the hook, then
// stops the sampler. The report connection stays open until Cleanup. Repeated calls cannot renew
// the first call's deadline, including after a timeout.
func (r *backendResources) Cut(deadline time.Time) {
	r.cutOnce.Do(func() {
		r.mu.Lock()
		r.cut, r.cutAt = true, time.Now()
		r.cutDeadline = deadline
		r.boundary.CutAt = r.cutAt
		r.mu.Unlock()
		drained := testwait.Holds(time.Until(deadline), 10*time.Millisecond, func() bool {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.hooks == 0 && len(r.current) == 0
		})
		r.mu.Lock()
		r.detached = true
		r.mu.Unlock()
		if !drained {
			r.fail("backend observation callbacks did not finish or measured sources remained open before the measurement deadline")
		}
		r.stop()
		r.cancel()
		if !testwait.Holds(time.Until(deadline), 10*time.Millisecond, func() bool {
			select {
			case <-r.done:
				return true
			default:
				return false
			}
		}) {
			r.fail("backend resource sampler did not stop before the measurement deadline")
		}
	})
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
func (r *backendResources) begin(ctx context.Context, s pgrelay.StatementStart) {
	pid := s.PID
	if r.service == nil {
		// startBackendResources recorded why.
		return
	}
	raw, code, command, err := r.postgresExec(ctx, "sh", "-c", fmt.Sprintf("echo 5 > /proc/%d/clear_refs; printf 'reset=%%s\\n' \"$?\"", pid))
	if err != nil {
		r.fail(err.Error())
		return
	}
	r.capture("pg-backend-clear-refs.txt", command, raw, code)
	ok := code == 0 && parseAuditClearRefs(raw)
	r.mu.Lock()
	if r.detached {
		r.mu.Unlock()
		return
	}
	index := len(r.operations)
	r.operations = append(r.operations, backendOperation{PID: pid, Serial: index + 1, Conn: s.Conn, DeclareOrdinal: s.Ordinal, Begin: time.Now(), ResetOK: ok})
	r.current[pid] = index
	r.mu.Unlock()
	if !ok {
		r.fail("backend clear_refs value 5 unavailable")
	}
	p, valid := r.status(ctx, pid)
	if valid {
		r.mu.Lock()
		r.operations[index].BaselineRSS = p.VmRSS
		r.mu.Unlock()
		r.observe(pid, p)
	}
}

// postgresExec runs argv in the PostgreSQL service container as postgres (containerExec), and
// answers with its output, status and capture command. Observation I/O ends when Cut cancels its
// context after the bounded drain; Report supplies its own context after observation has stopped.
func (r *backendResources) postgresExec(ctx context.Context, argv ...string) (raw string, code int, command []string, err error) {
	raw, code, err = containerExec(ctx, r.service, "postgres", argv...)
	return raw, code, containerCommand(r.service, "exec", append([]string{"--user", "postgres"}, argv...)...), err
}

// capture keeps a hook's first output as the capture name, under the command that ran.
func (r *backendResources) capture(name string, command []string, raw string, code int) {
	if err := auditFixtureRecord(name, command, raw, code); err != nil {
		r.fail("keep the " + name + " capture: " + err.Error())
	}
}
func (r *backendResources) status(ctx context.Context, pid uint32) (procStatus, bool) {
	raw, code, command, err := r.postgresExec(ctx, "cat", "/proc/"+strconv.FormatUint(uint64(pid), 10)+"/status")
	if err != nil {
		// An error after ctx ends is no lost observation of its own: Cut cancels only after its
		// drain, or after recording why the drain did not finish, which an open source prevents.
		if ctx.Err() == nil {
			r.fail(err.Error())
		}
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
func (r *backendResources) sample(ctx context.Context, pid uint32) {
	if r.service == nil {
		return
	}
	if p, ok := r.status(ctx, pid); ok {
		r.observe(pid, p)
	}
}
func (r *backendResources) end(ctx context.Context, s pgrelay.StatementStart) {
	pid := s.PID
	r.mu.Lock()
	i, open := r.current[pid]
	open = open && r.operations[i].Conn == s.Conn
	r.mu.Unlock()
	if !open {
		return
	}
	r.sample(ctx, pid)
	r.dbMu.Lock()
	// Cleanup may have closed the connection after this callback missed its drain deadline.
	if r.db == nil || ctx.Err() != nil {
		r.dbMu.Unlock()
		return
	}
	var ok bool
	e := r.db.QueryRow(ctx, "select pg_log_backend_memory_contexts($1)", int32(pid)).Scan(&ok)
	r.dbMu.Unlock()
	if e != nil || !ok {
		r.fail("backend memory-context observation unavailable")
	}
	r.mu.Lock()
	if i, open := r.current[pid]; open && !r.detached {
		r.operations[i].End = time.Now()
		r.operations[i].CloseOrdinal = s.Ordinal
		delete(r.current, pid)
	}
	r.mu.Unlock()
}
func (r *backendResources) Close() {
	r.closeOnce.Do(func() {
		r.mu.Lock()
		deadline := r.cutDeadline
		r.mu.Unlock()
		if deadline.IsZero() {
			deadline = time.Now().Add(testwait.Bounded(r.t, 3*time.Minute, time.Second))
		}
		r.Cut(deadline)
		r.dbMu.Lock()
		defer r.dbMu.Unlock()
		if r.db != nil {
			_ = r.db.Close(r.ctx)
			r.db = nil
		}
	})
}

// Report answers the measurements as UNKNOWN when observation or the log read failed, and
// resourceBackendReport's own answer when attribution fails. A read that fails after attribution
// answers the attributed report with the error: the rows were attributed, and the caller records
// the incomplete report as UNKNOWN with that error.
func (r *backendResources) Report(ctx context.Context, attribution resourceAttribution) (map[string]any, error) {
	r.mu.Lock()
	measured := append([]backendOperation(nil), r.operations...)
	reason := r.err
	r.mu.Unlock()
	// An UNKNOWN before attribution carries the measurements, never a partly costed or joined
	// working copy.
	unknown := func(err error) (map[string]any, error) {
		return resourceBackendUnknown(measured, r.boundary), err
	}
	if reason != "" {
		return unknown(fmt.Errorf("%s", reason))
	}
	// Retain only these backend resource records. Server errors, statements and parameter values
	// never leave the PostgreSQL log through this fixture.
	log, err := containerLog(ctx, r.service)
	if err != nil {
		return unknown(fmt.Errorf("PostgreSQL service logs unavailable"))
	}
	if len(log) < r.logFrom {
		return unknown(fmt.Errorf("the PostgreSQL service log is shorter than when this rig started"))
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
		return unknown(e)
	}
	report, err := resourceBackendReport(measured, attribution, r.boundary, logs)
	if err != nil {
		return report, err
	}
	r.dbMu.Lock()
	defer r.dbMu.Unlock()
	var tempAfter int64
	if e := r.db.QueryRow(ctx, `select temp_bytes from pg_stat_database where datname=current_database()`).Scan(&tempAfter); e != nil {
		return report, e
	}
	rows, e := r.db.Query(ctx, `select name,setting,coalesce(unit,'') from pg_settings where name=any($1) order by name`, []string{"work_mem", "temp_file_limit", "max_connections", "shared_buffers", "idle_in_transaction_session_timeout", "tcp_keepalives_idle", "tcp_keepalives_interval", "tcp_keepalives_count", "tcp_user_timeout", "log_temp_files", "max_stack_depth"})
	if e != nil {
		return report, e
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
		return report, e
	}
	if e = rows.Err(); e != nil {
		return report, e
	}
	b, _ := json.Marshal(settings)
	auditFixtureCapture(r.t, "pg-settings.json", []string{"SQL", "select name,setting,coalesce(unit,'') from pg_settings where name=any($1) order by name"}, string(b), 0)
	if _, e = parseAuditPGSettings(b); e != nil {
		return report, e
	}
	if !tempLogging {
		return report, fmt.Errorf("scenario server does not expose log_temp_files=0")
	}
	var tmp json.RawMessage
	if e := r.db.QueryRow(ctx, `select coalesce(json_agg(t),'[]') from pg_ls_tmpdir() t`).Scan(&tmp); e != nil {
		return report, e
	}
	auditFixtureCapture(r.t, "pg-ls-tmpdir.json", []string{"SQL", "select coalesce(json_agg(t),'[]') from pg_ls_tmpdir() t"}, string(tmp), 0)
	kernel, code, command, err := r.postgresExec(ctx, "sh", "-c", `cat /proc/sys/net/ipv4/tcp_retries2 /proc/sys/net/ipv4/tcp_keepalive_time /proc/sys/net/ipv4/tcp_keepalive_intvl /proc/sys/net/ipv4/tcp_keepalive_probes; df -Pk "$PGDATA"; cat /sys/fs/cgroup/memory.max`)
	if err != nil {
		return report, fmt.Errorf("database kernel/headroom observations unavailable: %w", err)
	}
	auditFixtureCapture(r.t, "pg-kernel-and-headroom.txt", command, kernel, code)
	if code != 0 {
		return report, fmt.Errorf("database kernel/headroom observations unavailable")
	}
	maps.Copy(report, map[string]any{"row_cost_rule": "full operation costs across all measured reads/retries; every selected run member includes the full SHARED cost, including prefetch/drop/fallback; overlapping row totals must not be added", "database_temp_bytes": tempAfter - r.tempBefore, "settings": settings, "headroom_capture": "pg-kernel-and-headroom.txt", "residual_temp": tmp, "aggregate_verdict": "not-decided-here", "consumer": "the staging headroom check", "predicate": "sum(live RssAnon + temp) + sum(orphan RssAnon + temp for configured lifetime) + overlapping retries + shared_buffers once <= measured free database memory and temporary-storage headroom"})
	return report, nil
}
