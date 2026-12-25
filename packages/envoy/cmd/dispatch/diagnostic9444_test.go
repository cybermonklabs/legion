package main

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	sharedwait "github.com/sjawhar/envoy/testwait"
)

type diagnostic9444Trigger struct {
	mu      sync.Mutex
	timer   *time.Timer
	cancel  context.CancelFunc
	done    chan struct{}
	wake    chan struct{}
	fired   bool
	stopped bool
	end     time.Time
	tests   map[string]time.Time
}

var diagnostic9444Observer *diagnostic9444Trigger

func newDiagnostic9444Trigger(end time.Time, capture func(context.Context, time.Time, []string)) *diagnostic9444Trigger {
	ctx, cancel := context.WithCancel(context.Background())
	trigger := &diagnostic9444Trigger{cancel: cancel, done: make(chan struct{}), wake: make(chan struct{}, 1), end: end, tests: make(map[string]time.Time)}
	trigger.timer = time.NewTimer(max(time.Until(end.Add(-5*time.Second)), 0))
	go func() {
		defer close(trigger.done)
		defer trigger.timer.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-trigger.wake:
				trigger.mu.Lock()
				end := trigger.end
				trigger.mu.Unlock()
				trigger.timer.Reset(max(time.Until(end.Add(-5*time.Second)), 0))
			case <-trigger.timer.C:
				trigger.mu.Lock()
				if trigger.stopped {
					trigger.mu.Unlock()
					return
				}
				end := trigger.end
				if delay := time.Until(end.Add(-5 * time.Second)); delay > 0 {
					trigger.mu.Unlock()
					trigger.timer.Reset(delay)
					continue
				}
				trigger.fired = true
				tests := make([]string, 0, len(trigger.tests))
				for test := range trigger.tests {
					tests = append(tests, test)
				}
				trigger.mu.Unlock()
				capture(ctx, end, tests)
				return
			}
		}
	}()
	return trigger
}

func (trigger *diagnostic9444Trigger) stop() {
	trigger.mu.Lock()
	first := !trigger.stopped
	if first {
		trigger.stopped = true
		trigger.cancel()
	}
	fired := trigger.fired
	end := trigger.end
	trigger.mu.Unlock()
	<-trigger.done
	if first {
		diagnostic9444Record("snapshot_stopped", map[string]any{"fired": fired, "give_up_at": end.UTC().Format(time.RFC3339Nano), "trigger_at": end.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano), "remaining_ns": time.Until(end).Nanoseconds()})
	}
}

func (trigger *diagnostic9444Trigger) observe(t testing.TB, end time.Time) {
	name := t.Name()
	trigger.mu.Lock()
	_, known := trigger.tests[name]
	trigger.tests[name] = end
	if !trigger.fired && !trigger.stopped && !end.Equal(trigger.end) {
		diagnostic9444Record("snapshot_rescheduled", map[string]any{"give_up_at": end.UTC().Format(time.RFC3339Nano), "trigger_at": end.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano), "remaining_ns": time.Until(end).Nanoseconds()})
		trigger.end = end
		diagnostic9444State.Lock()
		diagnostic9444State.giveUp = end
		diagnostic9444State.Unlock()
		select {
		case trigger.wake <- struct{}{}:
		default:
		}
	}
	trigger.mu.Unlock()
	if !known {
		t.Cleanup(func() {
			diagnostic9444TestFields(t, "test cleanup ended")
			trigger.mu.Lock()
			delete(trigger.tests, name)
			trigger.mu.Unlock()
		})
	}
}

func diagnostic9444TestPhase(t testing.TB, phase string) {
	if diagnostic9444State.file == nil {
		return
	}
	diagnostic9444TestFields(t, phase)
	if end, ok := testwait.GiveUpAt(t); ok && diagnostic9444Observer != nil {
		diagnostic9444Observer.observe(t, end)
	}
}

func diagnostic9444TestFields(t testing.TB, phase string) {
	if diagnostic9444State.file == nil {
		return
	}
	fields := map[string]any{"phase": phase, "test": t.Name()}
	if end, ok := testwait.GiveUpAt(t); ok {
		fields["give_up_at"] = end.UTC().Format(time.RFC3339Nano)
		fields["remaining_ns"] = time.Until(end).Nanoseconds()
	}
	diagnostic9444Record("test_phase", fields)
}

func diagnostic9444StartObserver() func() {
	if diagnostic9444State.file == nil {
		return func() {}
	}
	if listed := flag.Lookup("test.list"); listed != nil && listed.Value.String() != "" {
		return func() {}
	}
	cmdtest.Diagnostic9444Phase = diagnostic9444TestPhase
	storetest.Diagnostic9444Phase = diagnostic9444TestPhase
	end, bounded := testwait.MainGiveUpAt()
	if outer, set := sharedwait.OuterDeadline(); set && (!bounded || outer.Add(-testwait.Margin()).Before(end)) {
		end, bounded = outer.Add(-testwait.Margin()), true
	}
	if !bounded {
		diagnostic9444Record("snapshot_unavailable", map[string]any{"error": "no testwait deadline"})
		return func() {}
	}
	diagnostic9444State.Lock()
	diagnostic9444State.giveUp = end
	diagnostic9444State.Unlock()
	diagnostic9444Record("snapshot_scheduled", map[string]any{"give_up_at": end.UTC().Format(time.RFC3339Nano), "trigger_at": end.Add(-5 * time.Second).UTC().Format(time.RFC3339Nano), "remaining_ns": time.Until(end).Nanoseconds()})
	diagnostic9444Observer = newDiagnostic9444Trigger(end, diagnostic9444Snapshot)
	return diagnostic9444Observer.stop
}

func diagnostic9444Snapshot(ctx context.Context, end time.Time, tests []string) {
	fields := map[string]any{"give_up_at": end.UTC().Format(time.RFC3339Nano), "remaining_ns": time.Until(end).Nanoseconds(), "tests": tests}
	slices.Sort(tests)
	diagnostic9444Record("snapshot_fired", fields)
	diagnostic9444Stacks("pre-cancel")
	for _, child := range cmdtest.Diagnostic9444Children() {
		select {
		case <-ctx.Done():
			diagnostic9444Record("child_stacks", map[string]any{"child_pid": child.Process.Pid, "test": child.Test, "available": false, "error": "observer stopped"})
			continue
		case <-child.Exited:
			continue
		default:
		}
		diagnostic9444SignalChild(child)
	}
	diagnostic9444PostgresSnapshot(ctx)
	diagnostic9444Record("snapshot_finished", map[string]any{"give_up_at": end.UTC().Format(time.RFC3339Nano), "remaining_ns": time.Until(end).Nanoseconds()})
}

func diagnostic9444SignalChild(child cmdtest.Diagnostic9444Child) bool {
	body, err := os.ReadFile(filepath.Join(diagnostic9444Directory, "receiver-"+child.ID+".json"))
	var receiver diagnostic9444Identity
	if err != nil || json.Unmarshal(body, &receiver) != nil {
		diagnostic9444Record("child_stacks", map[string]any{"child_pid": child.Process.Pid, "test": child.Test, "available": false, "error": "instrumented receiver unavailable; no signal sent"})
		return false
	}
	start, err := diagnostic9444ProcessStart(child.Process.Pid)
	if err != nil || receiver.PID != child.Process.Pid || receiver.ParentPID != os.Getpid() || receiver.ID != child.ID || receiver.Start != start || receiver.Signal != "SIGUSR1" {
		diagnostic9444Record("child_stacks", map[string]any{"child_pid": child.Process.Pid, "test": child.Test, "available": false, "error": "live instrumented identity not confirmed; no signal sent"})
		return false
	}
	select {
	case <-child.Exited:
		diagnostic9444Record("child_stacks", map[string]any{"child_pid": child.Process.Pid, "test": child.Test, "available": false, "error": "child exited before signal"})
		return false
	default:
	}
	err = child.Process.Signal(syscall.SIGUSR1)
	result := map[string]any{"child_pid": child.Process.Pid, "test": child.Test, "available": err == nil, "signal": "SIGUSR1"}
	if err != nil {
		result["error"] = err.Error()
	}
	diagnostic9444Record("child_stacks", result)
	return err == nil
}

func diagnostic9444PostgresSnapshot(parent context.Context) {
	raw := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if raw == "" {
		diagnostic9444Record("postgres_sample_unavailable", map[string]any{"error": "DISPATCH_TEST_DATABASE_URL unset"})
		return
	}
	ctx, cancel := context.WithTimeout(parent, 2*time.Second)
	defer cancel()
	config, err := pgx.ParseConfig(raw)
	if err != nil {
		diagnostic9444Record("postgres_sample_unavailable", map[string]any{"error": "parse isolated test server URL"})
		return
	}
	config.Database = "postgres"
	config.RuntimeParams["application_name"] = "diagnostic9444-observer"
	config.RuntimeParams["default_transaction_read_only"] = "on"
	config.RuntimeParams["statement_timeout"] = "500ms"
	config.RuntimeParams["lock_timeout"] = "500ms"
	config.ConnectTimeout = time.Second
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		diagnostic9444Record("postgres_sample_unavailable", map[string]any{"error": "connect isolated test server", "context_done": ctx.Err() != nil})
		return
	}
	defer func() {
		closeCtx, stop := context.WithTimeout(context.Background(), 250*time.Millisecond)
		defer stop()
		if err := conn.Close(closeCtx); err != nil {
			diagnostic9444Record("postgres_close_error", map[string]any{"error": "close isolated observer"})
		}
	}()
	var body []byte
	err = conn.QueryRow(ctx, `select jsonb_build_object(
		'at', clock_timestamp(),
		'activity', coalesce((select jsonb_agg(jsonb_build_object(
			'pid', pid, 'database', datname, 'application', application_name,
			'state', state, 'wait_type', wait_event_type, 'wait_event', wait_event,
			'backend_type', backend_type,
			'query_age_s', extract(epoch from clock_timestamp() - query_start),
			'transaction_age_s', extract(epoch from clock_timestamp() - xact_start),
			'blockers', case when wait_event_type = 'Lock' then pg_blocking_pids(pid) else '{}'::int[] end,
			'query_id', query_id))
			from pg_stat_activity where pid <> pg_backend_pid()), '[]'::jsonb),
		'locks', coalesce((select jsonb_agg(jsonb_build_object(
			'pid', pid, 'type', locktype, 'mode', mode, 'database', database,
			'relation', relation, 'transaction', transactionid, 'class', classid,
			'object', objid, 'granted', granted, 'wait_start', waitstart))
			from pg_locks where pid is distinct from pg_backend_pid()), '[]'::jsonb))`).Scan(&body)
	if err != nil {
		diagnostic9444Record("postgres_sample_unavailable", map[string]any{"error": "read isolated activity and locks", "context_done": ctx.Err() != nil})
		return
	}
	diagnostic9444Record("postgres_sample", map[string]any{"available": true, "snapshot": json.RawMessage(body)})
}
