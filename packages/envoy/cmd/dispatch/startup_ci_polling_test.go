//go:build testhooks

package main

import (
	"context"
	"errors"
	"net"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/cirecord"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/auth"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest/hubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestLegacyCIPollingRetriesModeReadWithoutWake(t *testing.T) {
	t.Parallel()

	t.Run("recovers both loops", func(t *testing.T) {
		database, reads := legacyPollingFaultStore(t)
		s, natsURL := newLegacyPollingState(t, database)
		startLegacyPollingForTest(t, s)
		deadline := time.After(30 * time.Second)
		var lastEnd time.Time
		for attempt := 1; attempt <= 4; attempt++ {
			select {
			case read := <-reads:
				checkLegacyPollingRead(t, read, attempt <= 3)
				if attempt > 1 {
					if waited, want := read.start.Sub(lastEnd), time.Second<<(attempt-2); waited < want {
						t.Fatalf("serving-mode read %d followed failure %d after %s, want a wait of at least %s", attempt, attempt-1, waited, want)
					}
				}
				lastEnd = read.end
			case <-deadline:
				t.Fatalf("serving-mode read %d did not run after a transient failure without a serving wake", attempt)
			}
		}

		key := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
		awaitCIReconcileHeadRecord(t, ciStateBucket(t, natsURL), key)
		testwait.Until(t, "the legacy verify loop to start its request watch", func() (string, bool) {
			consumers, err := envoybustest.ListConsumers(t.Context(), s.natsClient.Connection(), "KV_"+cievidence.BucketName)
			if err != nil {
				return err.Error(), false
			}
			for _, consumer := range consumers {
				if strings.HasSuffix(consumer.Config.FilterSubject, "."+cievidence.BucketName+".verify.*.*.*.*") {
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

func TestLegacyCIPollingWaitsLongerAfterEachFailureUpToFiveSeconds(t *testing.T) {
	t.Parallel()
	testwait.Bubble(t, func(t testing.TB) {
		config, err := pgxpool.ParseConfig("postgres://dispatch@192.0.2.1/dispatch?sslmode=disable")
		if err != nil {
			t.Fatalf("parse the configuration of a pool with no database: %v", err)
		}
		dials := make(chan time.Time, 16)
		config.ConnConfig.DialFunc = func(context.Context, string, string) (net.Conn, error) {
			dials <- time.Now()
			return nil, errors.New("this pool has no database")
		}
		pool, err := pgxpool.NewWithConfig(t.Context(), config)
		if err != nil {
			t.Fatalf("open a pool with no database: %v", err)
		}
		t.Cleanup(pool.Close)
		began := time.Now()
		startLegacyPollingForTest(t, &startupState{database: &store.Store{Pool: store.NewPool(pool)}})
		want := []time.Duration{0, 1 * time.Second, 3 * time.Second, 7 * time.Second, 12 * time.Second, 17 * time.Second}
		testwait.Idle(t, 22*time.Second-time.Nanosecond, "the polling's waits of 1, 2, 4, 5, 5 and 5 seconds, the last one not yet over")
		var read []time.Duration
		for range len(dials) {
			read = append(read, (<-dials).Sub(began))
		}
		if !slices.Equal(read, want) {
			t.Errorf("the serving mode was read %v after the start, want %v", read, want)
		}
	})
}

func TestTheCIPollingLoopsStopOnTheServingModesNotification(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	s, _ := newLegacyPollingState(t, database)
	serving := hubtest.Wakes(t, database, cievents.ServingChannel)[0]
	testwait.Receive(t, "the wake that follows the hub's LISTEN", serving)
	s.wakes.ciServing = serving
	startLegacyPollingForTest(t, s)
	polling := func(want bool) func() (bool, bool) {
		return func() (bool, bool) {
			active := s.ciPollingActive.Load()
			return active, active == want
		}
	}
	testwait.Until(t, "the polling loops to run while the event lane does not serve", polling(true))
	cieventstest.ServeForTest(t, database.Pool)
	testwait.Until(t, "the polling loops to stop once the event lane serves", polling(false))
}

func newLegacyPollingState(t *testing.T, database *store.Store) (s *startupState, natsURL string) {
	t.Helper()
	seedCIReconcileHead(t, database)
	_, natsURL = testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	github := startCIReconcileGitHub(t)
	_, pem := githubtest.Key(t)
	var leases bootLeases
	leases.jobs[jobCIReconcile] = storetest.Leases(t, database.Pool)
	leases.jobs[jobCIVerify] = storetest.Leases(t, database.Pool)
	return &startupState{
		database:            database,
		natsClient:          connectDispatchPublisher(t, natsURL, natsURL),
		appCfg:              &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
		ciReconcileInterval: 3 * time.Second,
		ciRecordClock:       clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		ciInstance:          &registeredInstance{},
		runner:              jobRunner{roles: roles.All},
		leases:              leases,
		boot: bootConfig{
			CIReconcileAtStart:      true,
			CIReconcilePassDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
			GitHubAPIBase:           github.URL,
			VerdictAppID:            ciReconcileVerdictApp,
		},
		log: &switchedLines{direct: os.Stderr},
	}, natsURL
}

func startLegacyPollingForTest(t testing.TB, s *startupState) func() {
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
