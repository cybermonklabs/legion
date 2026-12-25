package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestLegacyCIPollingRetriesModeReadWithoutWake(t *testing.T) {
	t.Parallel()

	t.Run("recovers both loops", func(t *testing.T) {
		database, reads := legacyPollingFaultStore(t)
		seedCIReconcileHead(t, database)
		_, natsURL := testnats.Start(t)
		ci := makeCIStateBucket(t, natsURL)
		t.Cleanup(ci.StopWatch)
		client := connectDispatchPublisher(t, natsURL, natsURL)
		github := startCIReconcileGitHub(t, 0)
		_, pem := githubtest.Key(t)
		boot := bootConfig{
			CIReconcileAtStart: true,
			GitHubAPIBase:      github.URL,
			VerdictAppID:       ciReconcileVerdictApp,
		}
		s := &startupState{
			database:            database,
			natsClient:          client,
			appCfg:              &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
			ciReconcileInterval: 3 * time.Second,
			ciInstance:          &registeredInstance{},
			leases:              startupLeases{ciReconcile: storetest.Leases(t, database.Pool)},
			boot:                boot,
		}
		startLegacyPollingForTest(t, s)
		deadline := time.After(30 * time.Second)
		var lastEnd time.Time
		for attempt := 1; attempt <= 4; attempt++ {
			select {
			case read := <-reads:
				checkLegacyPollingRead(t, read, attempt <= 3)
				if !lastEnd.IsZero() && read.start.Sub(lastEnd) < 10*time.Millisecond {
					t.Fatalf("serving-mode read %d followed the failure without a retry delay", attempt)
				}
				lastEnd = read.end
			case <-deadline:
				t.Fatalf("serving-mode read %d did not run after a transient failure without a serving wake", attempt)
			}
		}

		key := cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
		awaitCIReconcileHeadRecord(t, ciStateBucket(t, natsURL), key)
		testwait.Until(t, "the legacy verify loop to start its request watch", func() (string, bool) {
			consumers, err := bus.ListConsumers(t.Context(), client.Connection(), "KV_"+bus.CIStateBucket)
			if err != nil {
				return err.Error(), false
			}
			for _, consumer := range consumers {
				if strings.HasSuffix(consumer.Config.FilterSubject, "."+bus.CIStateBucket+".verify.*.*.*.*") {
					return consumer.Name, true
				}
			}
			return "no verify-request consumer", false
		})
	})

	t.Run("cancels a pending retry", func(t *testing.T) {
		database, reads := legacyPollingFaultStore(t)
		stop := startLegacyPollingForTest(t, &startupState{database: database})
		checkLegacyPollingRead(t, testwait.Receive(t, "the first failed serving-mode read", reads), true)
		stop()
		select {
		case read := <-reads:
			t.Fatalf("serving-mode read ran again after the first failure and shutdown: %v", read.err)
		default:
		}
	})
}

// TestACapLeavesTheCIReconcilePassItsProductionBound: under DISPATCH_PERIOD_CAP the legacy CI
// reconcile runs at the cap, but a pass keeps production's bound, so a pass whose GitHub read
// answers after the cap still records its head. It fails where the cap also bounds the pass, which
// then ends every pass at the cap before GitHub answers.
func TestACapLeavesTheCIReconcilePassItsProductionBound(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	const periodCap = time.Second
	github := startCIReconcileGitHub(t, 2*periodCap)
	_, pem := githubtest.Key(t)
	boot := bootConfig{
		CIReconcileAtStart: true,
		GitHubAPIBase:      github.URL,
		VerdictAppID:       ciReconcileVerdictApp,
		PeriodCap:          periodCap,
	}
	startLegacyPollingForTest(t, &startupState{
		database:            database,
		natsClient:          client,
		appCfg:              &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
		ciReconcileInterval: boot.loopPeriods().ciReconcile,
		ciInstance:          &registeredInstance{},
		leases:              startupLeases{ciReconcile: storetest.Leases(t, database.Pool)},
		boot:                boot,
	})
	awaitCIReconcileHeadRecord(t, ciStateBucket(t, natsURL), cistore.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA))
}

func startLegacyPollingForTest(t *testing.T, s *startupState) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() {
		defer close(done)
		if endWatch := s.runLegacyCIPolling(ctx, nil); endWatch != nil {
			endWatch(time.Time{})
		}
	}()
	stop := func() {
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Error("legacy CI polling did not stop on cancellation")
		}
	}
	t.Cleanup(stop)
	return stop
}

func legacyPollingFaultStore(t *testing.T) (*store.Store, <-chan legacyPollingRead) {
	t.Helper()
	database := storetest.Open(t)
	for _, stmt := range []string{
		`create sequence legacy_polling_attempts`,
		`create function legacy_polling_mode() returns boolean language plpgsql volatile as $$
		begin
			if nextval('legacy_polling_attempts') <= 3 then
				raise exception 'transient legacy polling fixture fault';
			end if;
			return false;
		end;
		$$`,
		`create or replace view ci_lane_serving as select legacy_polling_mode() as serving`,
	} {
		if _, err := database.Pool.Exec(t.Context(), stmt); err != nil {
			t.Fatalf("set up transient serving-mode read failures: %v", err)
		}
	}
	reads := make(legacyPollingReads, 8)
	return storetest.TracedStore(t, database, reads), reads
}

type legacyPollingRead struct {
	start, end time.Time
	err        error
}

type legacyPollingReads chan legacyPollingRead

type legacyPollingReadStart struct{}

func (reads legacyPollingReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == `select serving from ci_lane_serving` {
		return context.WithValue(ctx, legacyPollingReadStart{}, time.Now())
	}
	return ctx
}

func (reads legacyPollingReads) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	if start, ok := ctx.Value(legacyPollingReadStart{}).(time.Time); ok {
		select {
		case reads <- legacyPollingRead{start: start, end: time.Now(), err: data.Err}:
		default:
		}
	}
}

func checkLegacyPollingRead(t *testing.T, read legacyPollingRead, wantFailure bool) {
	t.Helper()
	if !wantFailure {
		if read.err != nil {
			t.Fatalf("serving-mode read after three transient errors: %v; want success", read.err)
		}
		return
	}
	var pgErr *pgconn.PgError
	if !errors.As(read.err, &pgErr) || pgErr.Message != "transient legacy polling fixture fault" {
		t.Fatalf("serving-mode read: %v; want the injected transient PostgreSQL error", read.err)
	}
}
