package main

import (
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cievidence"
	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/delivery"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const oldestOwedSampleInterval = time.Second

const oldestOwedSigningKey = "oldest-owed-head-signing-key"

type oldestOwedPair struct {
	database  *store.Store
	processes [2]*dispatchProcess
}

func startOldestOwedPair(t *testing.T, seed func(database *store.Store)) *oldestOwedPair {
	t.Helper()
	dispatchSlots.reserve(t, 2)
	pair := &oldestOwedPair{database: storetest.Open(t)}
	seed(pair.database)
	_, natsURL := testnats.Start(t)
	makeCIStateBucket(t, natsURL)
	github := startCIReconcileGitHub(t)
	_, pemText := githubtest.Key(t)
	env := map[string]string{
		"DISPATCH_APP_CLIENT_ID":                   "Iv1.oldestowed",
		"DISPATCH_APP_PEM_B64":                     pemText,
		"DISPATCH_GITHUB_API_BASE":                 github.URL,
		"DISPATCH_TEST_CI_RECONCILE_INTERVAL":      "1s",
		"DISPATCH_TEST_CI_RECONCILE_AT_START":      "1",
		"DISPATCH_TEST_CI_RECONCILE_PASS_DEADLINE": clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
		"DISPATCH_TEST_DB_SAMPLE_INTERVAL":         oldestOwedSampleInterval.String(),
	}
	for i := range pair.processes {
		pair.processes[i] = startDispatchProcessWith(t, pair.database.Pool.Config().ConnString(), dispatchOptions{
			NATSURL: natsURL, SigningKey: oldestOwedSigningKey, Env: env,
		})
	}
	for _, process := range pair.processes {
		process.waitHealthy(t)
	}
	return pair
}

func seedOwedHead(t *testing.T, database *store.Store, number int, eventAt *time.Time) {
	t.Helper()
	read := time.Now()
	if err := delivery.UpsertPullRequestHead(t.Context(), database.Pool, nil, delivery.PullRequestHead{
		Repo: ciReconcileRepository, Number: number, HeadSHA: ciReconcileHeadSHA, HeadRef: fmt.Sprintf("topic-%d", number), BaseRef: "main",
		State: "open", AttributionSource: "none", AttributionComplete: true, Title: "the work",
		URL: fmt.Sprintf("https://github.com/%s/pull/%d", ciReconcileRepository, number), EventAt: eventAt, CheckedAt: &read,
	}); err != nil {
		t.Fatalf("store the head row of %s#%d: %v", ciReconcileRepository, number, err)
	}
}

func databaseMinutesAgo(t *testing.T, database *store.Store, minutes int) time.Time {
	t.Helper()
	var at time.Time
	if err := database.Pool.QueryRow(t.Context(), `select now() - make_interval(mins => $1)`, minutes).Scan(&at); err != nil {
		t.Fatalf("read the database's clock less %d minutes: %v", minutes, err)
	}
	return at
}

func sampledBy(process *dispatchProcess) (map[string]int64, error) {
	body, err := process.tryCall(http.MethodGet, "/metrics", "", http.StatusOK)
	if err != nil {
		return nil, err
	}
	series := map[string]int64{}
	for line := range strings.Lines(string(body)) {
		name, value, ok := strings.Cut(strings.TrimSpace(line), " ")
		if !ok {
			continue
		}
		switch name {
		case store.DBXidNextMetric, store.DBXidAgeMetric, store.DBWALBytesMetric, store.DBSampledAtMetric,
			store.CIOldestUnreadHeadMetric, store.CIUnreadUndatedHeadsMetric:
			number, err := strconv.ParseInt(value, 10, 64)
			if err != nil {
				return nil, fmt.Errorf("the sample %q holds no whole number: %w", line, err)
			}
			series[name] = number
		}
	}
	return series, nil
}

func (p *oldestOwedPair) bothServe(t *testing.T, what string, holds func(series map[string]int64) bool) [2]map[string]int64 {
	t.Helper()
	everyOutput := outputs{{label: "A", process: p.processes[0]}, {label: "B", process: p.processes[1]}}
	var scrapes [2]map[string]int64
	testwait.Until(t, what, func() (withOutput[string], bool) {
		for i, process := range p.processes {
			series, err := sampledBy(process)
			if err != nil {
				return readWith(err.Error(), everyOutput), false
			}
			scrapes[i] = series
		}
		return readWith(fmt.Sprintf("A serves %v, B serves %v", scrapes[0], scrapes[1]), everyOutput),
			holds(scrapes[0]) && holds(scrapes[1])
	})
	return scrapes
}

func (p *oldestOwedPair) sampledSince(t *testing.T, what string, at time.Time) [2]map[string]int64 {
	t.Helper()
	return p.bothServe(t, what, func(series map[string]int64) bool {
		sampledAt, ok := series[store.DBSampledAtMetric]
		return ok && sampledAt > at.Unix()
	})
}

// TestOldestUnreadHeadAgeIsServedByEveryProcess runs two Dispatch processes on one database, which
// take turns at the CI reconcile pass, and reads what each serves of the pass's oldest owed head:
// every process serves the same reading, the one the last pass that read its heads wrote, whichever
// process ran it.
//
// The rows: one owed head with no event has both serve the undated count 1 and no age, and once
// it closes and a pass finds none owed both serve age 0 and count 0; three owed heads with events
// 40, 30 and 20 minutes old have both serve an age of 2,400 s or more, within one sampler interval
// of each other, and once they close both serve 0; with one owed head and a limit in force that
// ends every pass before it reads, neither serves either series, and neither serves 0; where the
// newest pass that read its heads read them 16 minutes before, neither serves them either, and
// where it read them 14 minutes before both do. Once event-fed CI serves, both serve the age of the
// oldest receipt that waits instead.
func TestOldestUnreadHeadAgeIsServedByEveryProcess(t *testing.T) {
	t.Parallel()
	ageOf := func(series map[string]int64) (int64, bool) {
		age, ok := series[store.CIOldestUnreadHeadMetric]
		return age, ok
	}
	noneOwed := func(series map[string]int64) bool {
		age, aged := ageOf(series)
		undated, counted := series[store.CIUnreadUndatedHeadsMetric]
		return aged && counted && age == 0 && undated == 0
	}
	closeEveryHead := func(t *testing.T, database *store.Store) {
		t.Helper()
		if _, err := database.Pool.Exec(t.Context(), `update pull_request_heads set state = 'closed'`); err != nil {
			t.Fatalf("close every head: %v", err)
		}
	}

	t.Run("an undated head owed alone, then none owed", func(t *testing.T) {
		t.Parallel()
		pair := startOldestOwedPair(t, func(database *store.Store) {
			seedOwedHead(t, database, 7, nil)
		})
		pair.bothServe(t, "both processes to serve one undated head owed and no age", func(series map[string]int64) bool {
			_, aged := ageOf(series)
			undated, counted := series[store.CIUnreadUndatedHeadsMetric]
			return counted && undated == 1 && !aged
		})
		closeEveryHead(t, pair.database)
		pair.bothServe(t, "both processes to serve age 0 and no undated head once none is owed", noneOwed)
	})

	t.Run("dated heads owed, the oldest 40 minutes old, then none owed", func(t *testing.T) {
		t.Parallel()
		pair := startOldestOwedPair(t, func(database *store.Store) {
			for number, minutes := range map[int]int{1: 40, 2: 30, 3: 20} {
				eventAt := databaseMinutesAgo(t, database, minutes)
				seedOwedHead(t, database, number, &eventAt)
			}
		})
		scrapes := pair.bothServe(t, "both processes to serve the 40-minute head's age", func(series map[string]int64) bool {
			age, aged := ageOf(series)
			undated, counted := series[store.CIUnreadUndatedHeadsMetric]
			return aged && age >= 40*60 && counted && undated == 0
		})
		a, _ := ageOf(scrapes[0])
		b, _ := ageOf(scrapes[1])
		if gap := max(a-b, b-a); gap > int64(oldestOwedSampleInterval/time.Second)+1 {
			t.Errorf("A serves an age of %d s and B one of %d s, %d s apart, want them within one sampler interval of each other", a, b, gap)
		}
		closeEveryHead(t, pair.database)
		pair.bothServe(t, "both processes to serve age 0 and no undated head once none is owed", noneOwed)
	})

	t.Run("a head owed to the passes, then the oldest receipt once event-fed CI serves", func(t *testing.T) {
		t.Parallel()
		pair := startOldestOwedPair(t, func(database *store.Store) {
			eventAt := databaseMinutesAgo(t, database, 40)
			seedOwedHead(t, database, 1, &eventAt)
		})
		between := func(minutes int64) func(map[string]int64) bool {
			return func(series map[string]int64) bool {
				age, aged := ageOf(series)
				return aged && age >= minutes*60 && age < (minutes+30)*60
			}
		}
		pair.bothServe(t, "both processes to serve the owed head's age", between(40))
		if _, err := pair.database.Pool.Exec(t.Context(), `
			insert into ci_lane_controls (generation, op, id, digest, recorded_at, stream_epoch, stream_seq, delivery, control, serving, backfill_completed_at)
			values (1, 'activate', 'event-fed', 'test', now() - interval '1 day', 1, 0, 'lane-control:1:event-fed', '{}', true, now())`); err != nil {
			t.Fatalf("switch to event-fed CI: %v", err)
		}
		testwait.Eventually(t, "a receipt of the stream that the CI intake reads", func() bool {
			tag, err := pair.database.Pool.Exec(t.Context(), `
				insert into ci_receipt_debts (repo, repository_id, head_sha, kind, object_id, context, attempt, delivery_guid, stream_epoch, raw_seq, raw_stream, received_at)
				select $1, 1, $2, 'check_run', 1, '', 0, 'waits', stream_epoch, last_applied_seq + 1, $3, now() - interval '3 hours'
				from ci_event_positions where durable = $4 and worker = 0`,
				ciReconcileRepository, ciReconcileHeadSHA, cievidence.CopiesStream, envoybustest.DispatchCICopiesPosition)
			if err != nil {
				t.Fatalf("store a receipt that waits: %v", err)
			}
			return tag.RowsAffected() == 1
		})
		pair.bothServe(t, "both processes to serve the receipt's age", between(180))
	})

	t.Run("passes a limit ends before they read, then a newest reading 16 and 14 minutes old", func(t *testing.T) {
		t.Parallel()
		pair := startOldestOwedPair(t, func(database *store.Store) {
			eventAt := databaseMinutesAgo(t, database, 40)
			seedOwedHead(t, database, 1, &eventAt)
			if _, err := ratelimit.New(database.Pool).Record(t.Context(), githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
				t.Fatalf("record a limit on the App: %v", err)
			}
		})
		var limitedAt time.Time
		testwait.Until(t, "a pass the limit ended to record its row", func() (string, bool) {
			err := pair.database.Pool.QueryRow(t.Context(),
				`select max(ended_at) from ci_reconcile_passes where outcome = 'rate_limit' having count(*) > 0`).Scan(&limitedAt)
			return fmt.Sprint(err), err == nil
		})
		var count int
		if err := pair.database.Pool.QueryRow(t.Context(), `select count(*) from ci_reconcile_passes where owed_read_at is not null`).Scan(&count); err != nil || count != 0 {
			t.Fatalf("a pass a limit ended recorded a read of its heads (%d rows, %v)", count, err)
		}
		neitherServes := func(why string, scrapes [2]map[string]int64) {
			t.Helper()
			for i, series := range scrapes {
				for _, name := range []string{store.CIOldestUnreadHeadMetric, store.CIUnreadUndatedHeadsMetric} {
					if value, ok := series[name]; ok {
						t.Errorf("%s: process %c serves %s %d, want no sample", why, 'A'+i, name, value)
					}
				}
			}
		}
		neitherServes("with only passes a limit ended", pair.sampledSince(t, "both processes to read after a pass the limit ended", limitedAt))

		var stored time.Time
		if err := pair.database.Pool.QueryRow(t.Context(), `
			insert into ci_reconcile_passes (instance, started_at, ended_at, outcome, owed_read_at, oldest_owed_event_at, owed_undated)
			values (gen_random_uuid(), now() - interval '16 minutes', now() - interval '16 minutes', 'complete',
			        now() - interval '16 minutes', now() - interval '40 minutes', 0)
			returning clock_timestamp()`).Scan(&stored); err != nil {
			t.Fatalf("store a pass that read its heads 16 minutes ago: %v", err)
		}
		neitherServes("with the newest pass that read its heads 16 minutes old", pair.sampledSince(t, "both processes to read after the 16-minute reading was stored", stored))

		if _, err := pair.database.Pool.Exec(t.Context(), `
			update ci_reconcile_passes set owed_read_at = now() - interval '14 minutes' where owed_read_at is not null`); err != nil {
			t.Fatalf("move the reading to 14 minutes ago: %v", err)
		}
		pair.bothServe(t, "both processes to serve the reading once it is 14 minutes old", func(series map[string]int64) bool {
			age, aged := ageOf(series)
			return aged && age >= 40*60
		})
	})
}
