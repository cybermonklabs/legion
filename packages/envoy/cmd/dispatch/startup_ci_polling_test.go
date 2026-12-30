package main

import (
	"context"
	"errors"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/cirecord"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/cireconcile"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/pglisten"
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
		github := startCIReconcileGitHub(t)
		_, pem := githubtest.Key(t)
		boot := bootConfig{
			CIReconcilePassDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
			GitHubAPIBase:           github.URL,
			VerdictAppID:            ciReconcileVerdictApp,
		}
		var leases bootLeases
		leases.jobs[jobCIReconcile] = storetest.Leases(t, database.Pool)
		leases.jobs[jobCIVerify] = storetest.Leases(t, database.Pool)
		s := &startupState{
			database:            database,
			natsClient:          client,
			appCfg:              &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
			ciReconcileInterval: 3 * time.Second,
			ciRecordClock:       clocktest.TimeoutsAtGiveUp(t, clock.Real()),
			ciInstance:          &registeredInstance{},
			runner:              jobRunner{roles: roles.All},
			leases:              leases,
			boot:                boot,
			serving:             make(chan struct{}),
			log:                 &switchedLines{direct: os.Stderr},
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

		key := cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA)
		awaitCIReconcileHeadRecord(t, ciStateBucket(t, natsURL), key)
		testwait.Until(t, "the legacy verify loop to start its request watch", func() (string, bool) {
			consumers, err := envoybustest.ListConsumers(t.Context(), client.Connection(), "KV_"+cievidence.BucketName)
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

func TestLegacyCIReconcileStaysIdle(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	if _, err := database.Pool.Exec(t.Context(), `
		insert into projects (key, name, default_assignee, default_repo)
		values ('CIR', 'CI reconcile', 'alice', $1)
	`, strings.ToLower(ciReconcileRepository)); err != nil {
		t.Fatal(err)
	}
	calls := make(chan string, 1)
	github := githubtest.Serve(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		select {
		case calls <- r.Method + " " + r.URL.Path:
		default:
		}
		http.NotFound(w, r)
	}})
	const oldInterval = 200 * time.Millisecond
	startLegacyReconcileForTest(t, database, github.URL, oldInterval)

	if call, ok := testwait.Within(calls, 5*oldInterval); ok {
		t.Errorf("legacy CI reconcile called GitHub with no heads owed a read: %s", call)
	}
}

func TestLegacyCIReconcileWakesForOwedHead(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	bucketURL := startLegacyReconcileForTest(t, database, startCIReconcileGitHub(t).URL, time.Hour)
	clearLegacyReconcileStartupPeriod(t, database)
	seedCIReconcileHead(t, database)
	waitForLegacyReconcileRecord(t, bucketURL)
}

func TestLegacyCIReconcileWakesAtRecordExpiry(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	seedCIReconcileHead(t, database)
	if _, err := database.Pool.Exec(t.Context(), `
		update pull_request_heads set ci_read_sha = head_sha, ci_read_version = ci_head_version,
			ci_record_expires_at = 'infinity'
		where repo = $1 and number = 7
	`, ciReconcileRepository); err != nil {
		t.Fatal(err)
	}
	bucketURL := startLegacyReconcileForTest(t, database, startCIReconcileGitHub(t).URL, time.Hour)
	clearLegacyReconcileStartupPeriod(t, database)
	var changed, expires time.Time
	if err := database.Pool.QueryRow(t.Context(), `
		update pull_request_heads set ci_record_expires_at = now() + interval '3 seconds'
		where repo = $1 and number = 7 returning clock_timestamp(), ci_record_expires_at
	`, ciReconcileRepository).Scan(&changed, &expires); err != nil {
		t.Fatal(err)
	}
	if readAt := waitForIdleLegacyReconcile(t, database, changed); !readAt.Before(expires) {
		t.Fatalf("reconcile did not observe the head while its expiry was still in the future: read at %s, expiry %s", readAt, expires)
	}
	waitForLegacyReconcileRecord(t, bucketURL)
}

func clearLegacyReconcileStartupPeriod(t *testing.T, database *store.Store) {
	t.Helper()
	// Keep the one-hour interval so a periodic fallback could not satisfy the test.
	testwait.Until(t, "legacy CI reconcile to record its startup lease period", func() (int64, bool) {
		tag, err := database.Pool.Exec(t.Context(), `
			delete from duty_passes where lease = $1 or starts_with(lease, $1 || '/')`, cireconcile.Lease)
		if err != nil {
			t.Fatalf("clear the reconcile startup lease period: %v", err)
		}
		return tag.RowsAffected(), tag.RowsAffected() > 0
	})
}

func startLegacyReconcileForTest(t *testing.T, database *store.Store, apiBase string, interval time.Duration) string {
	t.Helper()
	_, natsURL := testnats.Start(t)
	ci := makeCIStateBucket(t, natsURL)
	t.Cleanup(ci.StopWatch)
	client := connectDispatchPublisher(t, natsURL, natsURL)
	_, pem := githubtest.Key(t)
	var leases bootLeases
	leases.jobs[jobCIReconcile] = storetest.Leases(t, database.Pool)
	leases.jobs[jobCIVerify] = storetest.Leases(t, database.Pool)
	hub := &pglisten.Hub{Owner: "legacy-ci-test", Dial: func(ctx context.Context) (*pgx.Conn, error) {
		return database.Pool.Dedicated(ctx, "legacy-ci-test")
	}}
	wake := hub.Wake(cireconcile.WakeChannel)
	hubCtx, stopHub := context.WithCancel(t.Context())
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		hub.Run(hubCtx)
	}()
	t.Cleanup(func() {
		stopHub()
		testwait.ReceiveInCleanup(t, "the legacy CI test notification listener to stop", stopped)
	})
	testwait.Receive(t, "legacy CI LISTEN to connect", wake)
	instance := &registeredInstance{}
	instance.set(legacyReconcileTestInstance)
	s := &startupState{
		database:            database,
		natsClient:          client,
		appCfg:              &auth.AppConfig{ClientID: "Iv1.cireconcile", PEM: pem},
		ciReconcileInterval: interval,
		ciRecordClock:       clocktest.TimeoutsAtGiveUp(t, clock.Real()),
		ciInstance:          instance,
		runner:              jobRunner{roles: roles.All},
		leases:              leases,
		boot: bootConfig{
			CIReconcileAtStart:      true,
			CIReconcilePassDeadline: clock.DeadlineAt(testwait.GiveUpAt(t)),
			GitHubAPIBase:           apiBase,
			VerdictAppID:            ciReconcileVerdictApp,
		},
		wakes: startupWakes{ciReconcile: wake},
		log:   &switchedLines{direct: os.Stderr},
	}
	startLegacyPollingForTest(t, s)
	waitForIdleLegacyReconcile(t, database, time.Unix(0, 0))
	return natsURL
}

const legacyReconcileTestInstance = "da45d8e1-84da-4628-a86f-43c5c959cfe9"

func waitForIdleLegacyReconcile(t *testing.T, database *store.Store, after time.Time) time.Time {
	t.Helper()
	ctx := testwait.Context(t)
	return testwait.Until(t, "legacy CI reconcile to finish its idle read of head deadlines", func() (time.Time, bool) {
		var readAt time.Time
		// The scheduler writes both timestamps together, after the leased startup pass.
		err := database.Pool.QueryRow(ctx, `
			select owed_read_at from ci_reconcile_passes
			where instance = $1 and outcome = 'complete' and heads_known = 0 and owed_read_at > $2
			  and started_at = ended_at
			order by owed_read_at limit 1
		`, legacyReconcileTestInstance, after).Scan(&readAt)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatalf("read the idle CI reconcile receipt: %v", err)
		}
		return readAt, err == nil
	})
}

func waitForLegacyReconcileRecord(t *testing.T, natsURL string) {
	t.Helper()
	awaitCIReconcileHeadRecord(t, ciStateBucket(t, natsURL), cirecord.Key(ciReconcileOwner, ciReconcileName, "7", ciReconcileHeadSHA))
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
