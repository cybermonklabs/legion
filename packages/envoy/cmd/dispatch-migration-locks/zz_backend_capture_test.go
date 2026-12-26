package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
)

const (
	backendCaptureBytes   = 96 << 20
	backendCaptureRecords = 131072
	backendCapturePIDs    = 64
	backendCaptureThreads = 128
	backendCaptureWindow  = 10 * time.Second
)

var backendCaptureProcessStart = time.Now()
var backendCaptureOnce sync.Once
var backendCaptureCurrent atomic.Pointer[backendCaptureState]

type backendCaptureRecord struct {
	at   time.Time
	text string
}

type backendCaptureLog struct {
	mu      sync.Mutex
	records []backendCaptureRecord
	bytes   int
	dropped uint64
	sealed  bool
}

func (l *backendCaptureLog) add(at time.Time, format string, args ...any) {
	text := fmt.Sprintf(format, args...)
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.sealed {
		return
	}
	if len(l.records) == backendCaptureRecords || len(text) > backendCaptureBytes-l.bytes {
		l.dropped++
		return
	}
	l.records = append(l.records, backendCaptureRecord{at: at, text: text})
	l.bytes += len(text)
}

type backendCaptureServer struct {
	Address           string    `json:"address"`
	Port              int       `json:"port"`
	Started           time.Time `json:"started"`
	DataDirectory     string    `json:"data_directory"`
	LogDirectory      string    `json:"log_directory"`
	LoggingCollector  string    `json:"logging_collector"`
	LogDestination    string    `json:"log_destination"`
	LogFilename       string    `json:"log_filename"`
	Version           string    `json:"version"`
	FSync             string    `json:"fsync"`
	FullPageWrites    string    `json:"full_page_writes"`
	SynchronousCommit string    `json:"synchronous_commit"`
}

type backendCaptureActivity struct {
	PID          int        `json:"pid"`
	Application  string     `json:"application"`
	Database     *string    `json:"database"`
	BackendType  string     `json:"backend_type"`
	BackendStart *time.Time `json:"backend_start"`
	State        *string    `json:"state"`
	QueryStart   *time.Time `json:"query_start"`
	StateChange  *time.Time `json:"state_change"`
	WaitType     *string    `json:"wait_event_type"`
	WaitEvent    *string    `json:"wait_event"`
	Query        *string    `json:"query"`
}

type backendCaptureChild struct {
	pid         int
	application string
	registered  time.Time
}

type backendCaptureState struct {
	started          time.Time
	deadline         time.Time
	ctx              context.Context
	cancel           context.CancelFunc
	log              backendCaptureLog
	markerMu         sync.Mutex
	mu               sync.Mutex
	closing          bool
	checkpoint       bool
	checkpointDone   chan struct{}
	checkpointCancel context.CancelFunc
	focusUntil       time.Time
	children         map[int]backendCaptureChild
	activity         []backendCaptureActivity
	activityAt       time.Time
	server           backendCaptureServer
	serverOK         bool
	postmaster       int
	ready            chan struct{}
	readyOnce        sync.Once
	workers          sync.WaitGroup
	stopOnce         sync.Once
}

func beginBackendCapture() func() {
	backendCaptureOnce.Do(func() {
		if !flag.Parsed() {
			flag.Parse()
		}
		now := time.Now()
		deadline := now.Add(30 * time.Minute)
		if timeout := flag.Lookup("test.timeout"); timeout != nil {
			if span, err := time.ParseDuration(timeout.Value.String()); err == nil && span > 0 {
				deadline = backendCaptureProcessStart.Add(span).Add(-min(250*time.Millisecond, span/20))
			}
		}
		ctx, cancel := context.WithDeadline(context.Background(), deadline.Add(-min(5*time.Second, max(time.Duration(0), time.Until(deadline))/4)))
		s := &backendCaptureState{started: now, deadline: deadline, ctx: ctx, cancel: cancel,
			children: make(map[int]backendCaptureChild), ready: make(chan struct{}), checkpointDone: make(chan struct{})}
		s.log.records = make([]backendCaptureRecord, 0, backendCaptureRecords)
		s.log.add(now, "BEGIN checker_pid=%d teardown_deadline=%s bytes_limit=%d records_limit=%d process_window=%s", os.Getpid(), deadline.UTC().Format(time.RFC3339Nano), backendCaptureBytes, backendCaptureRecords, backendCaptureWindow)
		s.workers.Add(5)
		backendCaptureCurrent.Store(s)
		go func() { defer s.workers.Done(); s.database() }()
		go func() { defer s.workers.Done(); s.processes() }()
		go func() { defer s.workers.Done(); s.wakes() }()
		go func() { defer s.workers.Done(); s.pressure() }()
		go func() { defer s.workers.Done(); s.writes() }()
	})
	return backendCaptureCurrent.Load().stop
}

func captureMark(format string, args ...any) {
	s := backendCaptureCurrent.Load()
	if s == nil {
		return
	}
	at := time.Now()
	s.markerMu.Lock()
	defer s.markerMu.Unlock()
	s.log.add(at, "MARK "+format, args...)
}

func captureChild(pid int, application string) {
	s := backendCaptureCurrent.Load()
	if s == nil {
		return
	}
	at := time.Now()
	stat, statErr := backendCaptureRead(filepath.Join("/proc", strconv.Itoa(pid), "stat"), 4096)
	comm, commErr := backendCaptureRead(filepath.Join("/proc", strconv.Itoa(pid), "comm"), 4096)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closing || s.ctx.Err() != nil {
		return
	}
	if pid <= 0 || application == "" {
		s.log.add(at, "CHILD error=invalid-identity pid=%d application=%q", pid, application)
		return
	}
	if _, exists := s.children[pid]; !exists && len(s.children) == backendCapturePIDs {
		s.log.add(at, "CHILD error=registry-full limit=%d pid=%d application=%q", backendCapturePIDs, pid, application)
		return
	}
	s.children[pid] = backendCaptureChild{pid: pid, application: application, registered: at}
	s.log.add(at, "CHILD pid=%d application=%q registration_stat=%q registration_stat_error=%v registration_comm=%q registration_comm_error=%v", pid, application, stat, statErr, comm, commErr)
}

func captureCheckpoint(ctx context.Context, databaseURL string, application string, poll observation) {
	s := backendCaptureCurrent.Load()
	if s == nil {
		return
	}
	at := time.Now()
	s.mu.Lock()
	if s.checkpoint || s.closing || s.ctx.Err() != nil {
		s.mu.Unlock()
		return
	}
	s.checkpoint = true
	s.focusUntil = at.Add(backendCaptureWindow)
	checkpointCtx, cancel := context.WithCancel(ctx)
	stopCancel := context.AfterFunc(s.ctx, cancel)
	s.checkpointCancel = cancel
	poll.Backends = slices.Clone(poll.Backends)
	for i := range poll.Backends {
		if poll.Backends[i].XactStart != nil {
			value := *poll.Backends[i].XactStart
			poll.Backends[i].XactStart = &value
		}
		if poll.Backends[i].QueryStart != nil {
			value := *poll.Backends[i].QueryStart
			poll.Backends[i].QueryStart = &value
		}
	}
	poll.Locks = slices.Clone(poll.Locks)
	for i := range poll.Locks {
		if poll.Locks[i].WaitStart != nil {
			value := *poll.Locks[i].WaitStart
			poll.Locks[i].WaitStart = &value
		}
	}
	poll.WaitingProbes = slices.Clone(poll.WaitingProbes)
	s.workers.Add(1)
	s.mu.Unlock()
	go func() {
		defer s.workers.Done()
		defer close(s.checkpointDone)
		defer cancel()
		defer stopCancel()
		encoded, err := json.Marshal(poll)
		s.log.add(at, "CHECKPOINT_TRIGGER application=%q consumed_at=%s poll_client=%s observation=%s encode_error=%v grant_instant_unknown=true server_wide=true", application, at.UTC().Format(time.RFC3339Nano), poll.Client.UTC().Format(time.RFC3339Nano), encoded, err)
		s.checkpointCommand(checkpointCtx, databaseURL, application)
	}()
}

func awaitCaptureCheckpoint() {
	s := backendCaptureCurrent.Load()
	if s == nil {
		return
	}
	s.mu.Lock()
	triggered, done, cancel := s.checkpoint, s.checkpointDone, s.checkpointCancel
	s.mu.Unlock()
	if !triggered {
		return
	}
	began := time.Now()
	end := began.Add(3 * time.Second)
	if s.deadline.Before(end) {
		end = backendCaptureLater(began, s.deadline)
	}
	grace := time.NewTimer(max(time.Duration(0), time.Until(end)-time.Second))
	defer grace.Stop()
	select {
	case <-done:
		s.log.add(time.Now(), "CHECKPOINT_JOIN begin=%s duration=%s joined=true cancelled_by_join=false", began.UTC().Format(time.RFC3339Nano), time.Since(began))
		return
	case <-grace.C:
		cancel()
	}
	timer := time.NewTimer(max(time.Duration(0), time.Until(end)))
	defer timer.Stop()
	select {
	case <-done:
		s.log.add(time.Now(), "CHECKPOINT_JOIN begin=%s duration=%s joined=true cancelled_by_join=true", began.UTC().Format(time.RFC3339Nano), time.Since(began))
	case <-timer.C:
		s.log.add(time.Now(), "CHECKPOINT_JOIN begin=%s duration=%s joined=false cancelled_by_join=true discrimination_invalid=true", began.UTC().Format(time.RFC3339Nano), time.Since(began))
	}
}

func backendCaptureConfig(raw, application string) (*pgx.ConnConfig, error) {
	if raw == "" {
		return nil, errors.New("DISPATCH_TEST_DATABASE_URL is empty")
	}
	config, err := pgx.ParseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("parse diagnostic database URL: %w", err)
	}
	config.ConnectTimeout = 2 * time.Second
	config.DefaultQueryExecMode = pgx.QueryExecModeSimpleProtocol
	config.RuntimeParams["application_name"] = application
	return config, nil
}

const backendCaptureServerSQL = `select json_build_object(
	'address', coalesce(inet_server_addr()::text, 'unix'), 'port', current_setting('port')::int,
	'started', pg_postmaster_start_time(), 'data_directory', current_setting('data_directory'),
	'log_directory', current_setting('log_directory'), 'logging_collector', current_setting('logging_collector'),
	'log_destination', current_setting('log_destination'), 'log_filename', current_setting('log_filename'),
	'version', current_setting('server_version'), 'fsync', current_setting('fsync'),
	'full_page_writes', current_setting('full_page_writes'), 'synchronous_commit', current_setting('synchronous_commit'))`

func backendCaptureReadServer(ctx context.Context, conn *pgx.Conn) (backendCaptureServer, error) {
	var raw []byte
	var server backendCaptureServer
	if err := conn.QueryRow(ctx, backendCaptureServerSQL, pgx.QueryExecModeSimpleProtocol).Scan(&raw); err != nil {
		return server, err
	}
	err := json.Unmarshal(raw, &server)
	return server, err
}

func (s *backendCaptureState) closeConnection(conn *pgx.Conn, role string) {
	ctx, cancel := context.WithTimeout(context.Background(), 250*time.Millisecond)
	defer cancel()
	err := conn.Close(ctx)
	s.log.add(time.Now(), "CONNECTION_END role=%s error=%v", role, err)
}

func (s *backendCaptureState) database() {
	defer s.readyOnce.Do(func() { close(s.ready) })
	application := fmt.Sprintf("backend_capture_sampler_%d", os.Getpid())
	config, err := backendCaptureConfig(os.Getenv("DISPATCH_TEST_DATABASE_URL"), application)
	if err != nil {
		s.log.add(time.Now(), "DB_SAMPLER unavailable error=%q discrimination_invalid=true", err)
		return
	}
	began := time.Now()
	conn, err := pgx.ConnectConfig(s.ctx, config)
	if err != nil {
		s.log.add(time.Now(), "DB_CONNECT begin=%s duration=%s error=%q discrimination_invalid=true", began.UTC().Format(time.RFC3339Nano), time.Since(began), err)
		return
	}
	defer s.closeConnection(conn, "sampler")
	ctx, cancel := context.WithTimeout(s.ctx, 2*time.Second)
	server, err := backendCaptureReadServer(ctx, conn)
	cancel()
	if err != nil {
		s.log.add(time.Now(), "DB_IDENTITY error=%q discrimination_invalid=true", err)
		return
	}
	encoded, _ := json.Marshal(server)
	s.log.add(time.Now(), "DB_IDENTITY sampler_pid=%d application=%q config_host=%q config_port=%d remote=%q local=%q config_port_matches_server=%t server=%s", conn.PgConn().PID(), application, config.Host, config.Port, conn.PgConn().Conn().RemoteAddr(), conn.PgConn().Conn().LocalAddr(), int(config.Port) == server.Port, encoded)
	postmaster := 0
	pidfile, readErr := backendCaptureRead(filepath.Join(server.DataDirectory, "postmaster.pid"), 4096)
	if readErr == nil {
		lines := strings.Split(strings.TrimSpace(pidfile), "\n")
		if len(lines) < 4 {
			readErr = errors.New("postmaster.pid has fewer than four lines")
		} else {
			postmaster, readErr = strconv.Atoi(lines[0])
			if readErr == nil && (postmaster <= 0 || lines[1] != server.DataDirectory || lines[3] != strconv.Itoa(server.Port)) {
				readErr = errors.New("postmaster.pid identity does not match SQL data_directory and port")
			}
		}
	}
	if readErr != nil {
		postmaster = 0
	}
	s.log.add(time.Now(), "POSTMASTER_IDENTITY path=%q data=%q error=%v numeric_pid_mapping_not_assumed=true", filepath.Join(server.DataDirectory, "postmaster.pid"), pidfile, readErr)
	s.mu.Lock()
	s.server, s.serverOK, s.postmaster = server, true, postmaster
	s.mu.Unlock()
	s.readyOnce.Do(func() { close(s.ready) })
	checkpointApplication := fmt.Sprintf("backend_capture_checkpoint_%d", os.Getpid())
	query := fmt.Sprintf(`select statement_timestamp(), count(*), coalesce(json_agg(a order by a.pid), '[]'), clock_timestamp()
		from (select pid, application_name as application, datname as database, backend_type, backend_start,
			state, query_start, state_change, wait_event_type, wait_event, left(query, 512) as query
			from pg_stat_activity where application_name like 'dispatch_migration_locks_%%'
			or backend_type in ('checkpointer', 'background writer', 'postmaster')
			or pid = pg_backend_pid() or application_name = '%s'
			order by pid limit %d) a`, checkpointApplication, backendCapturePIDs+1)
	var previous time.Time
	s.repeat(20*time.Millisecond, func(due time.Time) {
		began := time.Now()
		var dbStart, dbEnd time.Time
		var count int
		var raw []byte
		err := conn.QueryRow(s.ctx, query, pgx.QueryExecModeSimpleProtocol).Scan(&dbStart, &count, &raw, &dbEnd)
		ended := time.Now()
		var activity []backendCaptureActivity
		if err == nil {
			err = json.Unmarshal(raw, &activity)
		}
		gap := time.Duration(0)
		if !previous.IsZero() {
			gap = began.Sub(previous)
		}
		previous = began
		s.log.add(ended, "DB_SAMPLE begin=%s end=%s due=%s gap=%s duration=%s db_start=%s db_end=%s count=%d truncated=%t error=%v activity=%s wait_events_are_not_lock_evidence=true", began.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano), gap, ended.Sub(began), dbStart.UTC().Format(time.RFC3339Nano), dbEnd.UTC().Format(time.RFC3339Nano), count, count > backendCapturePIDs, err, raw)
		if err == nil {
			if len(activity) > backendCapturePIDs {
				activity = activity[:backendCapturePIDs]
			}
			s.mu.Lock()
			s.activity, s.activityAt = activity, ended
			s.mu.Unlock()
		} else {
			s.log.add(ended, "DB_SAMPLE_MISSING discrimination_invalid=true last_good_sample_retained=true")
		}
	})
	s.log.add(time.Now(), "DB_SAMPLER_END context_error=%v", s.ctx.Err())
}

func (s *backendCaptureState) checkpointCommand(ctx context.Context, databaseURL, application string) {
	select {
	case <-s.ready:
	case <-ctx.Done():
		s.log.add(time.Now(), "CHECKPOINT_END stage=await-sampler error=%q", ctx.Err())
		return
	}
	s.mu.Lock()
	want, valid := s.server, s.serverOK
	s.mu.Unlock()
	if !valid {
		s.log.add(time.Now(), "CHECKPOINT_END stage=verify-server error=sampler-identity-unavailable command_not_sent=true discrimination_invalid=true")
		return
	}
	config, err := backendCaptureConfig(databaseURL, fmt.Sprintf("backend_capture_checkpoint_%d", os.Getpid()))
	if err != nil {
		s.log.add(time.Now(), "CHECKPOINT_END stage=parse error=%q", err)
		return
	}
	began := time.Now()
	config.Database = "postgres"
	s.log.add(began, "CHECKPOINT_CONNECT_BEGIN application=%q", application)
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		s.log.add(time.Now(), "CHECKPOINT_END stage=connect begin=%s duration=%s error=%q", began.UTC().Format(time.RFC3339Nano), time.Since(began), err)
		return
	}
	defer s.closeConnection(conn, "checkpoint-command")
	identityCtx, identityCancel := context.WithTimeout(ctx, 2*time.Second)
	var address, dataDirectory string
	var port int
	var started time.Time
	err = conn.QueryRow(identityCtx, `select coalesce(inet_server_addr()::text, 'unix'),
		current_setting('port')::int, pg_postmaster_start_time(), current_setting('data_directory')`,
		pgx.QueryExecModeSimpleProtocol).Scan(&address, &port, &started, &dataDirectory)
	identityCancel()
	if err != nil || address != want.Address || port != want.Port || !started.Equal(want.Started) || dataDirectory != want.DataDirectory {
		s.log.add(time.Now(), "CHECKPOINT_END stage=verify-server command_backend_pid=%d expected=%+v actual_address=%q actual_port=%d actual_started=%s actual_data_directory=%q error=%v command_not_sent=true discrimination_invalid=true", conn.PgConn().PID(), want, address, port, started.UTC().Format(time.RFC3339Nano), dataDirectory, err)
		return
	}
	sent := time.Now()
	s.log.add(sent, "CHECKPOINT_COMMAND_BEGIN command_backend_pid=%d migration_application=%q server_verified=true command_backend_is_not_checkpointer=true server_wide=true", conn.PgConn().PID(), application)
	tag, err := conn.Exec(ctx, "CHECKPOINT", pgx.QueryExecModeSimpleProtocol)
	ended := time.Now()
	s.log.add(ended, "CHECKPOINT_COMMAND_END command_backend_pid=%d begin=%s end=%s duration=%s tag=%q error=%v context_error=%v overlap_not_established_by_command_alone=true", conn.PgConn().PID(), sent.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano), ended.Sub(sent), tag.String(), err, ctx.Err())
}

func (s *backendCaptureState) repeat(interval time.Duration, fn func(time.Time)) {
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case due := <-ticker.C:
			if s.ctx.Err() != nil {
				return
			}
			fn(due)
		}
	}
}

func (s *backendCaptureState) wakes() {
	var previous time.Time
	s.repeat(10*time.Millisecond, func(due time.Time) {
		at := time.Now()
		gap := time.Duration(0)
		if !previous.IsZero() {
			gap = at.Sub(previous)
		}
		previous = at
		s.log.add(at, "WAKE due=%s lateness=%s gap=%s over_25ms=%t", due.UTC().Format(time.RFC3339Nano), at.Sub(due), gap, at.Sub(due) > 25*time.Millisecond)
	})
}

func backendCaptureRead(path string, limit int64) (string, error) {
	file, err := os.Open(path)
	if err != nil {
		return "", err
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if int64(len(data)) > limit {
		data = data[:limit]
		err = errors.Join(err, fmt.Errorf("field exceeds %d bytes; truncated", limit))
	}
	return string(data), err
}

func backendCaptureCounter(path string, keep ...string) string {
	data, err := backendCaptureRead(path, 65536)
	if err != nil {
		return "unreadable:" + err.Error()
	}
	var kept []string
	for line := range strings.SplitSeq(strings.TrimSpace(data), "\n") {
		if len(keep) == 0 || slices.ContainsFunc(keep, func(k string) bool { return strings.HasPrefix(line, k+" ") || strings.HasPrefix(line, k+":") }) {
			kept = append(kept, strings.Join(strings.Fields(line), " "))
		}
	}
	return strings.Join(kept, "; ")
}

func (s *backendCaptureState) pressure() {
	base := "/sys/fs/cgroup"
	membership, err := backendCaptureRead("/proc/self/cgroup", 16384)
	mounts, mountsErr := backendCaptureRead("/proc/self/mountinfo", 65536)
	located := false
	for line := range strings.SplitSeq(membership, "\n") {
		if current, ok := strings.CutPrefix(line, "0::"); ok {
			for mount := range strings.SplitSeq(mounts, "\n") {
				fields := strings.Fields(mount)
				_, filesystem, _ := strings.Cut(mount, " - ")
				if len(fields) < 5 || !strings.HasPrefix(filesystem, "cgroup2 ") {
					continue
				}
				root := strings.TrimSuffix(fields[3], "/")
				if current == root || strings.HasPrefix(current, root+"/") {
					base = filepath.Join(fields[4], strings.TrimPrefix(current, root))
					located = true
					break
				}
			}
		}
	}
	s.log.add(time.Now(), "CGROUP base=%q located_v2=%t membership=%q membership_error=%v mountinfo=%q mountinfo_error=%v", base, located, membership, err, mounts, mountsErr)
	s.log.add(time.Now(), "LIMITS cpu.max{%s} cpu.weight{%s} io.max{%s}", backendCaptureCounter(filepath.Join(base, "cpu.max")), backendCaptureCounter(filepath.Join(base, "cpu.weight")), backendCaptureCounter(filepath.Join(base, "io.max")))
	var previous time.Time
	s.repeat(250*time.Millisecond, func(due time.Time) {
		began := time.Now()
		gap := time.Duration(0)
		if !previous.IsZero() {
			gap = began.Sub(previous)
		}
		previous = began
		text := fmt.Sprintf("cpu.stat{%s} cpu.pressure{%s} io.pressure{%s} memory.stat{%s} node-cpu{%s} node-io{%s} meminfo{%s}",
			backendCaptureCounter(filepath.Join(base, "cpu.stat"), "usage_usec", "nr_periods", "nr_throttled", "throttled_usec"),
			backendCaptureCounter(filepath.Join(base, "cpu.pressure")), backendCaptureCounter(filepath.Join(base, "io.pressure")),
			backendCaptureCounter(filepath.Join(base, "memory.stat"), "file_dirty", "file_writeback", "pgscan"),
			backendCaptureCounter("/proc/pressure/cpu"), backendCaptureCounter("/proc/pressure/io"), backendCaptureCounter("/proc/meminfo", "Dirty", "Writeback"))
		s.log.add(time.Now(), "PRESSURE begin=%s due=%s gap=%s duration=%s cgroup_located=%t %s", began.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano), gap, time.Since(began), located, text)
	})
}

func (s *backendCaptureState) writes() {
	file, err := os.CreateTemp("", "backend-capture-write-*")
	if err != nil {
		s.log.add(time.Now(), "WRITE_SAMPLER unavailable error=%q discrimination_invalid=true", err)
		return
	}
	path := file.Name()
	defer func() {
		closeErr := file.Close()
		removeErr := os.Remove(path)
		s.log.add(time.Now(), "WRITE_END path=%q close_error=%v remove_error=%v", path, closeErr, removeErr)
	}()
	s.log.add(time.Now(), "WRITE_BEGIN path=%q bytes=8192 period=50ms fsync=false overwrite_offset=0", path)
	block := make([]byte, 8192)
	var previous time.Time
	s.repeat(50*time.Millisecond, func(due time.Time) {
		began := time.Now()
		n, err := file.WriteAt(block, 0)
		ended := time.Now()
		gap := time.Duration(0)
		if !previous.IsZero() {
			gap = began.Sub(previous)
		}
		previous = began
		s.log.add(ended, "WRITE begin=%s end=%s due=%s gap=%s duration=%s bytes=%d error=%v over_25ms=%t", began.UTC().Format(time.RFC3339Nano), ended.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano), gap, ended.Sub(began), n, err, ended.Sub(began) > 25*time.Millisecond)
	})
}

type backendCaptureProcess struct {
	pid     int
	source  string
	token   string
	threads bool
}

type backendCaptureProcessSeen struct {
	token   string
	start   string
	missing bool
}

func backendCaptureStat(raw string) (start, state, parent string, err error) {
	_, rest, ok := strings.Cut(raw, " (")
	end := strings.LastIndex(rest, ") ")
	if !ok || end < 0 {
		return "", "", "", errors.New("malformed proc stat command")
	}
	fields := strings.Fields(rest[end+2:])
	if len(fields) < 20 {
		return "", "", "", errors.New("proc stat lacks field 22")
	}
	return fields[19], fields[0], fields[1], nil
}

func (s *backendCaptureState) processes() {
	selfNamespace, namespaceErr := os.Readlink("/proc/self/ns/pid")
	s.log.add(time.Now(), "PROC_ENV checker_pid=%d pid_namespace=%q namespace_error=%v boot_id=%q uptime=%q self_status=%q proc_mounts=%q", os.Getpid(), selfNamespace, namespaceErr, backendCaptureCounter("/proc/sys/kernel/random/boot_id"), backendCaptureCounter("/proc/uptime"), backendCaptureCounter("/proc/self/status", "Name", "State", "Tgid", "Pid", "PPid", "NSpid", "NStgid", "Threads"), backendCaptureCounter("/proc/self/mounts"))
	seen := make(map[int]backendCaptureProcessSeen)
	var previous time.Time
	active := false
	s.repeat(20*time.Millisecond, func(due time.Time) {
		began := time.Now()
		s.mu.Lock()
		until, activityAt, postmaster := s.focusUntil, s.activityAt, s.postmaster
		if until.IsZero() || began.After(until) {
			s.mu.Unlock()
			if active {
				s.log.add(began, "PROCESS_WINDOW_END cutoff=%s", until.UTC().Format(time.RFC3339Nano))
				active = false
				clear(seen)
			}
			return
		}
		processes := []backendCaptureProcess{{pid: os.Getpid(), source: "checker", token: "checker", threads: true}}
		for _, child := range s.children {
			processes = append(processes, backendCaptureProcess{pid: child.pid, source: "apply:" + child.application, token: child.registered.UTC().Format(time.RFC3339Nano), threads: true})
		}
		for _, backend := range s.activity {
			processes = append(processes, backendCaptureProcess{pid: backend.PID, source: "postgres:" + backend.BackendType + ":" + backend.Application, token: fmt.Sprintf("%v", backend.BackendStart)})
		}
		if postmaster > 0 {
			processes = append(processes, backendCaptureProcess{pid: postmaster, source: "postmaster", token: "postmaster"})
		}
		s.mu.Unlock()
		if !active {
			s.log.add(began, "PROCESS_WINDOW_BEGIN cutoff=%s no_continuous_process_samples_before_trigger=true", until.UTC().Format(time.RFC3339Nano))
			active = true
		}
		slices.SortFunc(processes, func(a, b backendCaptureProcess) int { return a.pid - b.pid })
		current := make(map[int]bool, len(processes))
		for _, process := range processes {
			if s.ctx.Err() != nil {
				break
			}
			if current[process.pid] {
				continue
			}
			if len(current) == backendCapturePIDs {
				s.log.add(time.Now(), "PROCESS_LIMIT error=too-many-current-pids limit=%d candidates=%d discrimination_invalid=true", backendCapturePIDs, len(processes))
				break
			}
			current[process.pid] = true
			identity := seen[process.pid]
			if identity.token != process.token {
				identity = backendCaptureProcessSeen{token: process.token}
			}
			if identity.missing {
				continue
			}
			base := filepath.Join("/proc", strconv.Itoa(process.pid))
			start := time.Now()
			stat, statErr := backendCaptureRead(filepath.Join(base, "stat"), 4096)
			if statErr != nil {
				s.log.add(time.Now(), "PROCESS_UNAVAILABLE pid=%d source=%q begin=%s error=%q absent_or_exited=%t repeated_reads_disabled=true", process.pid, process.source, start.UTC().Format(time.RFC3339Nano), statErr, os.IsNotExist(statErr))
				identity.missing = true
				seen[process.pid] = identity
				if strings.HasPrefix(process.source, "apply:") {
					s.mu.Lock()
					if child, ok := s.children[process.pid]; ok && child.registered.UTC().Format(time.RFC3339Nano) == process.token {
						delete(s.children, process.pid)
					}
					s.mu.Unlock()
				}
				continue
			}
			ticks, state, parent, parseErr := backendCaptureStat(stat)
			if identity.start != "" && identity.start != ticks {
				s.log.add(time.Now(), "PROCESS_REUSED pid=%d source=%q old_start_ticks=%s new_start_ticks=%s attribution_stopped=true", process.pid, process.source, identity.start, ticks)
				identity.missing = true
				seen[process.pid] = identity
				continue
			}
			var data strings.Builder
			fmt.Fprintf(&data, "pid=%d source=%q token=%q start_ticks=%q state=%q parent_pid=%q stat=%q stat_parse_error=%v", process.pid, process.source, process.token, ticks, state, parent, stat, parseErr)
			if identity.start == "" {
				namespace, nsErr := os.Readlink(filepath.Join(base, "ns/pid"))
				mountNamespace, mountErr := os.Readlink(filepath.Join(base, "ns/mnt"))
				fmt.Fprintf(&data, " pid_namespace=%q pid_namespace_error=%v checker_pid_namespace=%q same_pid_namespace=%t mount_namespace=%q mount_namespace_error=%v postmaster_pid=%d parent_matches_postmaster=%t numeric_pid_mapping_requires_identity_correlation=true", namespace, nsErr, selfNamespace, nsErr == nil && namespaceErr == nil && namespace == selfNamespace, mountNamespace, mountErr, postmaster, postmaster > 0 && parent == strconv.Itoa(postmaster))
				backendCaptureField(&data, base, "status", 4096)
				backendCaptureField(&data, base, "cmdline", 4096)
			}
			identity.start = ticks
			for _, field := range []string{"comm", "schedstat", "wchan", "io", "syscall"} {
				backendCaptureField(&data, base, field, 4096)
			}
			if process.threads {
				task, taskErr := os.Open(filepath.Join(base, "task"))
				var names []string
				if taskErr == nil {
					names, taskErr = task.Readdirnames(backendCaptureThreads + 1)
					if taskErr == io.EOF {
						taskErr = nil
					}
					_ = task.Close()
				}
				fmt.Fprintf(&data, " threads_error=%v threads_truncated=%t", taskErr, len(names) > backendCaptureThreads)
				if len(names) > backendCaptureThreads {
					names = names[:backendCaptureThreads]
				}
				slices.Sort(names)
				for _, tid := range names {
					if s.ctx.Err() != nil {
						break
					}
					fmt.Fprintf(&data, " thread[%s]{", tid)
					for _, field := range []string{"stat", "schedstat", "wchan"} {
						backendCaptureField(&data, filepath.Join(base, "task", tid), field, 4096)
					}
					data.WriteString("}")
				}
			}
			s.log.add(time.Now(), "PROCESS begin=%s duration=%s activity_sample_age=%s %s", start.UTC().Format(time.RFC3339Nano), time.Since(start), began.Sub(activityAt), data.String())
			seen[process.pid] = identity
		}
		for pid := range seen {
			if !current[pid] {
				s.log.add(time.Now(), "PROCESS_NOT_IN_LATEST_SET pid=%d previous_token=%q backend_absence_is_not_completion_evidence=true", pid, seen[pid].token)
				delete(seen, pid)
			}
		}
		gap := time.Duration(0)
		if !previous.IsZero() {
			gap = began.Sub(previous)
		}
		previous = began
		s.log.add(time.Now(), "PROCESS_SAMPLE begin=%s due=%s gap=%s duration=%s current_pids=%d stale_activity=%t", began.UTC().Format(time.RFC3339Nano), due.UTC().Format(time.RFC3339Nano), gap, time.Since(began), len(current), activityAt.IsZero() || began.Sub(activityAt) > 100*time.Millisecond)
	})
}

func backendCaptureField(out *strings.Builder, base, field string, limit int64) {
	data, err := backendCaptureRead(filepath.Join(base, field), limit)
	fmt.Fprintf(out, " %s=%q %s_error=%v", field, data, field, err)
}

func (s *backendCaptureState) stop() {
	s.stopOnce.Do(func() {
		began := time.Now()
		end := began.Add(5 * time.Second)
		if s.deadline.Before(end) {
			end = backendCaptureLater(began, s.deadline)
		}
		s.mu.Lock()
		s.closing = true
		checkpoint := s.checkpoint
		s.mu.Unlock()
		s.cancel()
		joined := make(chan struct{})
		go func() { s.workers.Wait(); close(joined) }()
		timer := time.NewTimer(max(time.Duration(0), time.Until(end)-time.Second))
		defer timer.Stop()
		allJoined := false
		select {
		case <-joined:
			allJoined = true
		case <-timer.C:
		}
		s.log.add(time.Now(), "STOP begin=%s all_workers_and_checkpoint_joined=%t checkpoint_triggered=%t context_error=%v unjoined_invalidates_capture=%t", began.UTC().Format(time.RFC3339Nano), allJoined, checkpoint, s.ctx.Err(), !allJoined)
		s.log.mu.Lock()
		s.log.sealed = true
		records, dropped, retained := s.log.records, s.log.dropped, s.log.bytes
		s.log.mu.Unlock()
		dumped := make(chan error, 1)
		go func() { dumped <- s.dump(records, dropped, retained, allJoined, end) }()
		flush := time.NewTimer(max(time.Duration(0), time.Until(end)))
		defer flush.Stop()
		select {
		case err := <-dumped:
			if err != nil {
				go func() { _, _ = fmt.Fprintf(os.Stderr, "BACKEND_CAPTURE output incomplete: %v\n", err) }()
			}
		case <-flush.C:
			go func() {
				_, _ = fmt.Fprintln(os.Stderr, "BACKEND_CAPTURE output deadline reached; capture incomplete; blocked kernel/stdout I/O cannot be joined by context cancellation")
			}()
		}
	})
}

func backendCaptureLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

type backendCaptureWriter struct {
	end time.Time
}

func (w backendCaptureWriter) Write(data []byte) (int, error) {
	if time.Now().After(w.end) {
		return 0, context.DeadlineExceeded
	}
	return os.Stdout.Write(data)
}

func (s *backendCaptureState) dump(records []backendCaptureRecord, dropped uint64, retained int, joined bool, end time.Time) error {
	out := bufio.NewWriterSize(backendCaptureWriter{end: end}, 65536)
	for _, record := range records {
		if _, err := fmt.Fprintf(out, "BACKEND_CAPTURE %s elapsed=%s %s\n", record.at.UTC().Format(time.RFC3339Nano), record.at.Sub(s.started), record.text); err != nil {
			return err
		}
	}
	if _, err := fmt.Fprintf(out, "BACKEND_CAPTURE BUFFER_END records=%d retained_payload_bytes=%d dropped_records=%d all_workers_joined=%t any_drop_or_missing_sampler_invalidates_discrimination=true\n", len(records), retained, dropped, joined); err != nil {
		return err
	}
	s.mu.Lock()
	server, valid := s.server, s.serverOK
	s.mu.Unlock()
	outputs := os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	if !valid || outputs == "" {
		_, err := fmt.Fprintf(out, "BACKEND_CAPTURE POSTGRES_LOG_UNAVAILABLE server_identity_valid=%t undeclared_outputs_dir_set=%t server_logging_collector=%q no_guessed_log_source=true\n", valid, outputs != "", server.LoggingCollector)
		return errors.Join(err, out.Flush())
	}
	path := filepath.Join(outputs, fmt.Sprintf("postgres-%d.log", server.Port))
	file, err := os.Open(path)
	if err != nil {
		_, writeErr := fmt.Fprintf(out, "BACKEND_CAPTURE POSTGRES_LOG_UNAVAILABLE path=%q error=%q\n", path, err)
		return errors.Join(writeErr, out.Flush())
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_, writeErr := fmt.Fprintf(out, "BACKEND_CAPTURE POSTGRES_LOG_UNAVAILABLE path=%q stat_error=%v regular_file_required=true\n", path, err)
		return errors.Join(writeErr, out.Flush())
	}
	cutoff := time.Now()
	if _, err := fmt.Fprintf(out, "BACKEND_CAPTURE POSTGRES_LOG_BEGIN path=%q cutoff=%s captured_bytes=%d before_service_shutdown=true later_bytes_excluded=true\n", path, cutoff.UTC().Format(time.RFC3339Nano), info.Size()); err != nil {
		return err
	}
	n, copyErr := io.CopyN(out, file, info.Size())
	_, writeErr := fmt.Fprintf(out, "\nBACKEND_CAPTURE POSTGRES_LOG_END path=%q copied_bytes=%d cutoff=%s error=%v\n", path, n, cutoff.UTC().Format(time.RFC3339Nano), copyErr)
	return errors.Join(copyErr, writeErr, out.Flush())
}
