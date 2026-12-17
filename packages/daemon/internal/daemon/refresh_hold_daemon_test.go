package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// inProcessWorkflowNATS is workflowNATS on a server of the in-process pool
// (testnats.InProcessURL), which needs no container runtime.
func inProcessWorkflowNATS(t *testing.T) string {
	t.Helper()
	url := testnats.InProcessURL(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	return url
}

// A whole daemon tells the owner of a held refresh once, and keeps both the hold's start and its
// telling across restarts. The first daemon's boot pass holds a stale worker whose process reports
// a job of its own running, and its machine's decision alone starts the hold (supervise's
// Deps.RefreshHeld, as openSupervision wires it): that daemon runs no minute sweep. A second daemon
// over the same store, with the clock past the hold's start by the limit and a second, tells once
// at its boot pass and its minute sweeps (reconcileOrphans, tellHeldRefreshes) add nothing. A
// third, after the telling was delivered, tells nothing more. The outbox holds every notice
// row back, so each telling stays where the test counts it.
func TestADaemonTellsTheOwnerOfAHeldRefreshOnceAcrossItsRestarts(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := workflowConfig(t, inProcessWorkflowNATS(t))
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.WorkerBackground = tellerLimit
	w := seedHeldWorker(t, cfg)
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Second)}
	start := clock.Now()
	boot := func(sweep time.Duration) (*daemon, *syncBuffer) {
		t.Helper()
		rebindHeldPorts(t, &cfg)
		rt, logs := fake.NewRuntime(), &syncBuffer{}
		o := fakeRuntime(rt, &built{})
		o.workflowTokens = &workflowTokenRecorder{}
		o.clock, o.orphanSweep = clock, sweep
		o.holdOutbox = func(row record.OutboxRow) bool { return row.Kind == record.OutboxKindNotice }
		d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
		heldAt(t, d, rt, logs, w, "boot")
		return d, logs
	}
	sweeps := func(logs *syncBuffer, n int) {
		t.Helper()
		testwait.Eventually(t, "the minute sweep's stale-plugin pass to run", func() bool {
			swept := 0
			for _, line := range loggedLines(t, logs.String(), stalePassLine) {
				if line["trigger"] == "sweep" {
					swept++
				}
			}
			return swept >= n
		})
	}

	first, _ := boot(time.Hour)
	testwait.Eventually(t, "the first daemon's boot pass to start the hold of "+string(w.token), func() bool {
		_, kept := holdIn(t, pool, w.token, 1)
		return kept
	})
	if hold, _ := holdIn(t, pool, w.token, 1); !hold.HeldSince.Equal(start) || !hold.ToldAt.IsZero() {
		t.Fatalf("the hold after the first boot = %+v, want held since %s and not told", hold, start)
	}
	first.stop()

	clock.advance(tellerLimit + time.Second)
	second, logs := boot(20 * time.Millisecond)
	testwait.Eventually(t, "the second daemon to tell the owner of the held refresh", func() bool {
		return len(tellingsIn(t, pool)) > 0
	})
	sweeps(logs, 3)
	told := tellingsIn(t, pool)
	if len(told) != 1 {
		t.Fatalf("the second daemon queued %d tellings, want one: %+v", len(told), told)
	}
	if since := told[0].notice.HeldSince; since == nil || !since.Equal(start) {
		t.Fatalf("the telling names the start %v, want the first daemon's %s", since, start)
	}
	if hold, _ := holdIn(t, pool, w.token, 1); !hold.HeldSince.Equal(start) || !hold.ToldAt.Equal(clock.Now()) {
		t.Fatalf("the hold after the telling = %+v, want held since %s and told at %s", hold, start, clock.Now())
	}
	if warned := tellerWarnings(t, logs); len(warned) != 0 {
		t.Fatalf("the teller wrote %v, want no failure", warned)
	}
	second.stop()

	if _, err := pool.Exec(context.Background(), "delete from outbox where kind = $1", string(record.OutboxKindNotice)); err != nil {
		t.Fatalf("deliver the telling: %v", err)
	}
	clock.advance(time.Hour)
	third, relogs := boot(20 * time.Millisecond)
	sweeps(relogs, 3)
	if told := tellingsIn(t, pool); len(told) != 0 {
		t.Fatalf("the third daemon queued the tellings %+v, want none", told)
	}
	third.stop()
}

// A whole daemon with no workflow tells the operator of a held refresh in one line of its log,
// once, and keeps the hold's start and its telling across restarts, through its own store
// (openSupervision's supervision.heldStore). The first daemon's boot pass starts the hold. A
// second daemon over the same store, with the clock past the hold's start by the limit and a
// second, writes the one line at its boot pass, with the operator's commands, and its minute sweeps
// add none. A third writes none. No outbox row of a telling is written.
func TestADaemonWithNoWorkflowTellsTheOperatorOfAHeldRefreshOnceAcrossItsRestarts(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	cfg := testConfig(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	cfg.WorkerBackground = tellerLimit
	w := seedHeldWorker(t, cfg)
	clock := &heldClock{at: time.Now().UTC().Truncate(time.Second)}
	start := clock.Now()
	boot := func(sweep time.Duration) (*daemon, *syncBuffer) {
		t.Helper()
		rebindHeldPorts(t, &cfg)
		rt, logs := fake.NewRuntime(), &syncBuffer{}
		o := fakeRuntime(rt, &built{})
		o.clock, o.orphanSweep = clock, sweep
		d := startDaemonLogging(t, cfg, o, jsonLogger(logs))
		heldAt(t, d, rt, logs, w, "boot")
		return d, logs
	}
	sweeps := func(logs *syncBuffer, n int) {
		t.Helper()
		testwait.Eventually(t, "the minute sweep's stale-plugin pass to run", func() bool {
			swept := 0
			for _, line := range loggedLines(t, logs.String(), stalePassLine) {
				if line["trigger"] == "sweep" {
					swept++
				}
			}
			return swept >= n
		})
	}

	first, firstLogs := boot(time.Hour)
	testwait.Eventually(t, "the first daemon's boot pass to start the hold of "+string(w.token), func() bool {
		_, kept := holdIn(t, pool, w.token, 1)
		return kept
	})
	if lines := operatorLines(t, firstLogs); len(lines) != 0 {
		t.Fatalf("the first daemon wrote %v to the operator at the hold's start, want nothing", lines)
	}
	first.stop()

	clock.advance(tellerLimit + time.Second)
	second, logs := boot(20 * time.Millisecond)
	testwait.Eventually(t, "the second daemon to tell the operator of the held refresh", func() bool {
		return len(operatorLines(t, logs)) > 0
	})
	sweeps(logs, 3)
	lines := operatorLines(t, logs)
	if len(lines) != 1 {
		t.Fatalf("the second daemon wrote %d lines to the operator, want one: %v", len(lines), lines)
	}
	if since, _ := time.Parse(time.RFC3339Nano, fmt.Sprint(lines[0]["heldSince"])); lines[0]["claim"] != string(w.token) || !since.Equal(start) {
		t.Fatalf("the line to the operator is %v, want it to name %s held since the first daemon's %s", lines[0], w.token, start)
	}
	telling, _ := lines[0]["telling"].(string)
	if got, want := operatorCommands(telling), unheardCommands(w.token, false); !slices.Equal(got, want) {
		t.Fatalf("the line to the operator names the commands %q, want %q", got, want)
	}
	if hold, _ := holdIn(t, pool, w.token, 1); !hold.HeldSince.Equal(start) || !hold.ToldAt.Equal(clock.Now()) {
		t.Fatalf("the hold after the telling = %+v, want held since %s and told at %s", hold, start, clock.Now())
	}
	second.stop()

	clock.advance(time.Hour)
	third, relogs := boot(20 * time.Millisecond)
	sweeps(relogs, 3)
	if lines := operatorLines(t, relogs); len(lines) != 0 {
		t.Fatalf("the third daemon wrote %v to the operator, want nothing", lines)
	}
	third.stop()
	var rows int
	if err := pool.QueryRow(context.Background(), `select count(*) from outbox where kind = $1 or payload->>'kind' in ($2, $3)`,
		string(record.OutboxKindDispatchMessage), string(record.RefreshHeldNotice), string(record.RefreshHeldAlertNotice)).Scan(&rows); err != nil {
		t.Fatalf("count the outbox rows of a telling: %v", err)
	}
	if rows != 0 {
		t.Fatalf("the outbox holds %d rows of a telling, want none in a deployment with no workflow", rows)
	}
}
