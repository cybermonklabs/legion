package daemon

import (
	"context"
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
