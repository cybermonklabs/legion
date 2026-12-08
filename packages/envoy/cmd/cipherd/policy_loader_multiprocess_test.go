//go:build multiprocess

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/cipher/requests"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
	"github.com/sjawhar/envoy/internal/testport"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
)

const loaderPeriod = 300 * time.Second

// loaderFleet owns four independent store views, not four policies in the test process.
// Its SQL probes only read or stage private fixture data. Every policy action goes to a child.
type loaderFleet struct {
	*fleet
	files         [4]string
	processes     [4]*fleetProcess
	secrets       []fleetSecret
	notifications *pgx.Conn
	hints         int
	barriers      int
}

func newLoaderFleet(t *testing.T, binary string, secrets []fleetSecret, env ...string) *loaderFleet {
	t.Helper()
	r := &loaderFleet{fleet: newFleet(t, binary, secrets, env...), secrets: secrets}
	for i := range r.files {
		r.files[i] = filepath.Join(t.TempDir(), "memory-secrets.json")
		r.writeTo(t, r.files[i], secrets...)
	}
	// A failed List can release its claim before a reader sees claim_until. Record the
	// committed NEW row on insertion/replacement, never a value derived from the log.
	r.exec(t, `create table fixture_loader_claims (like policy_loader_periods including all);
		create function fixture_record_loader_claim() returns trigger language plpgsql as $$
		begin
			if TG_OP = 'INSERT' then
				insert into fixture_loader_claims values (NEW.*);
			elsif NEW.attempt_id <> OLD.attempt_id then
				insert into fixture_loader_claims values (NEW.*);
			end if;
			return NEW;
		end $$;
		alter table fixture_loader_claims drop constraint fixture_loader_claims_pkey;
		create trigger fixture_loader_claim after insert or update on policy_loader_periods
		for each row execute function fixture_record_loader_claim()`)
	r.notifications = connectToBroker(t, r.databaseURL)
	if _, err := r.notifications.Exec(t.Context(), `listen broker_policy_head_changed; listen fixture_loader_barrier`); err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *loaderFleet) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := r.conn.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("stage loader fixture: %v", err)
	}
}

func loaderResumeCleanup(t *testing.T, p *brokerProcess) {
	t.Helper()
	// This is registered after startBroker's cleanup: a failed row resumes the exact
	// child before that cleanup sends TERM and waits. No process-group signal is needed.
	t.Cleanup(func() { _ = p.Cmd.Process.Signal(syscall.SIGCONT) })
}

// loaderChildApp is child i's PostgreSQL application_name, which every connection of the child
// carries, restarts included (launchChild), so a pg_stat_activity read tells its backends apart.
func loaderChildApp(i int) string { return "loader-child-" + strconv.Itoa(i) }

func (r *loaderFleet) launchChild(t *testing.T, i int, env ...string) *brokerProcess {
	t.Helper()
	// This BROKER_DATABASE_URL comes after the fleet's, and os/exec keeps the last value of a
	// variable: the same database, with the child's application_name. The name goes in the URL,
	// not in PGAPPNAME, because an application_name the server's URL already carries would
	// override PGAPPNAME, while runnerDSN replaces that pair.
	p := r.launch(t, append([]string{"BROKER_MEMORY_SECRETS_FILE=" + r.files[i],
		"BROKER_DATABASE_URL=" + runnerDSN(t, r.databaseURL, loaderChildApp(i))}, env...))
	loaderResumeCleanup(t, p)
	return p
}

func (r *loaderFleet) bindChild(t *testing.T, i int, p *brokerProcess) *fleetProcess {
	t.Helper()
	p.AwaitListening(t)
	child := &fleetProcess{brokerProcess: p, client: newBrokerClient(t, fleetPublicURL, p.Addr, r.caller.Token)}
	r.processes[i] = child
	return child
}

// loaderBootWindow keeps a boundary out of the fixture's initial starts and freezes.
// Subsequent work still uses the actual next aligned boundary, never a seeded claim.
func loaderBootWindow(t *testing.T) {
	t.Helper()
	next := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	if time.Until(next) < 40*time.Second {
		loaderWaitUntil(t, next)
	}
}

func (r *loaderFleet) start(t *testing.T) {
	t.Helper()
	loaderBootWindow(t)
	var children [4]*brokerProcess
	for i := range children {
		children[i] = r.launchChild(t, i)
	}
	for i, child := range children {
		r.bindChild(t, i, child)
	}
	for _, p := range r.processes {
		adopted(t, p, r.head(t).revision)
		s := loaderSampleOf(t, p)
		if s.loads["initial,success"] != 1 || s.loads["catch_up,success"] < 1 {
			t.Fatalf("PID %d boot outcomes = %v; want its initial load and separate boot catch-up", p.Cmd.Process.Pid, s.loads)
		}
	}
}

func (r *loaderFleet) restart(t *testing.T, i int, env ...string) *fleetProcess {
	t.Helper()
	r.processes[i].stop(t)
	return r.bindChild(t, i, r.launchChild(t, i, env...))
}

func (r *loaderFleet) writeAll(t *testing.T, secrets []fleetSecret) {
	t.Helper()
	for _, path := range r.files {
		r.writeTo(t, path, secrets...)
	}
}

func (r *loaderFleet) invalid(t *testing.T, indexes ...int) {
	t.Helper()
	for _, i := range indexes {
		writeWhole(t, r.files[i], "{not-json\n")
	}
}

func loaderSignal(t *testing.T, p *fleetProcess, sig syscall.Signal) {
	t.Helper()
	if err := p.Cmd.Process.Signal(sig); err != nil {
		t.Fatalf("signal PID %d with %s: %v", p.Cmd.Process.Pid, sig, err)
	}
	if sig != syscall.SIGSTOP {
		return
	}
	testwait.Eventually(t, "every thread of the exact broker PID to stop", func() bool {
		paths, err := filepath.Glob(fmt.Sprintf("/proc/%d/task/*/stat", p.Cmd.Process.Pid))
		if err != nil || len(paths) == 0 {
			return false
		}
		for _, path := range paths {
			stat, err := os.ReadFile(path)
			end := strings.LastIndexByte(string(stat), ')')
			if err != nil || end < 0 || end+2 >= len(stat) || stat[end+2] != 'T' {
				return false
			}
		}
		return true
	})
}

type loaderSample struct {
	lists, describes      int
	loads                 map[string]float64
	revision, age, served float64
}

func loaderSampleOf(t *testing.T, p *fleetProcess) loaderSample {
	t.Helper()
	addr := p.MetricsAddr(t)
	body := scrapeMetrics(t, addr)
	// one is the one sample, with no labels, of metric in body, as gauge reads it.
	one := func(metric string) float64 {
		t.Helper()
		samples := metricSamples(t, addr, body, metric)
		value, ok := samples[""]
		if !ok || len(samples) != 1 {
			t.Fatalf("the broker at %s exports %s as %v; want one sample with no labels", p.Addr, metric, samples)
		}
		return value
	}
	reads := metricSamples(t, addr, body, "broker_policy_store_reads_total")
	s := loaderSample{lists: int(reads[`read="list"`]), loads: map[string]float64{},
		revision: one("broker_policy_revision"), age: one("broker_policy_age_seconds"),
		served: one("broker_policy_loader_served_period_start_seconds")}
	samples := metricSamples(t, addr, body, "broker_policy_full_loads_total")
	for _, cause := range []string{"initial", "scheduled", "catch_up"} {
		for _, result := range []string{"success", "failure", "lost_claim"} {
			if result == "lost_claim" && cause != "scheduled" {
				continue
			}
			key := fmt.Sprintf(`cause=%q,result=%q`, cause, result)
			value, ok := samples[key]
			if !ok {
				t.Fatalf("PID %d has no full-load series %s in %v", p.Cmd.Process.Pid, key, samples)
			}
			s.loads[cause+","+result] = value
		}
	}
	if len(samples) != 7 {
		t.Fatalf("PID %d exports %d full-load series; want seven", p.Cmd.Process.Pid, len(samples))
	}
	// Unlike the seven declared full-load series, NewStoreReads creates a read label
	// on its first call. An absent Describe series means this PID has not described.
	s.describes = int(reads[`read="describe"`])
	return s
}

func (r *loaderFleet) samples(t *testing.T) [4]loaderSample {
	t.Helper()
	var samples [4]loaderSample
	for i, p := range r.processes {
		s := loaderSampleOf(t, p)
		t.Logf("PID %d evidence: lists=%d describes=%d loads=%v revision=%v age=%v own_served=%v", p.Cmd.Process.Pid, s.lists, s.describes, s.loads, s.revision, s.age, s.served)
		samples[i] = s
	}
	return samples
}

type loaderClaim struct {
	seconds           int64
	start             time.Time
	attempt, claimant string
	until             time.Time
	number            int64
	retry             *time.Time
	served            bool
}

func (r *loaderFleet) claim(t *testing.T, history bool, attempt string) (loaderClaim, bool) {
	t.Helper()
	query := `select period_seconds, period_start, attempt_id::text, claimant_id::text, claim_until, attempt_number, retry_at, served from policy_loader_periods where period_seconds=300`
	var args []any
	if history {
		query = `select period_seconds, period_start, attempt_id::text, claimant_id::text, claim_until, attempt_number, retry_at, served from fixture_loader_claims where attempt_id=$1::uuid`
		args = []any{attempt}
	}
	var c loaderClaim
	err := r.conn.QueryRow(t.Context(), query, args...).Scan(&c.seconds, &c.start, &c.attempt, &c.claimant, &c.until, &c.number, &c.retry, &c.served)
	if errors.Is(err, pgx.ErrNoRows) {
		return c, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return c, true
}

func (r *loaderFleet) joinedClaims(t *testing.T) map[string]int {
	t.Helper()
	joined := map[string]int{}
	for i, p := range r.processes {
		for _, line := range recordsWith(p.Log(), policy.LoaderClaimMessage, nil) {
			attempt, _ := line["attempt_id"].(string)
			c, found := r.claim(t, true, attempt)
			if !found || !carries(line, map[string]any{"period_seconds": int(c.seconds), "period_start": c.start.UTC().Format(time.RFC3339Nano),
				"attempt_id": c.attempt, "claimant_id": c.claimant, "claim_until": c.until.UTC().Format(time.RFC3339Nano), "attempt_number": int(c.number)}) {
				t.Fatalf("PID %d claim log %v does not join committed claim %+v (found=%t)", p.Cmd.Process.Pid, line, c, found)
			}
			if previous, ok := joined[attempt]; ok && previous != i {
				t.Fatalf("claim %s belongs to two child PIDs", attempt)
			}
			joined[attempt] = i
			t.Logf("committed claim %+v joins child %d PID %d", c, i, p.Cmd.Process.Pid)
		}
	}
	return joined
}

func (r *loaderFleet) awaitClaim(t *testing.T, start time.Time, served bool) loaderClaim {
	t.Helper()
	return testwait.Until(t, "a committed claim of the real UTC period", func() (loaderClaim, bool) {
		c, found := r.claim(t, false, "")
		return c, found && c.start.Equal(start) && (!served || c.served)
	})
}

func (r *loaderFleet) claimant(t *testing.T, c loaderClaim) int {
	t.Helper()
	return testwait.Until(t, "the committed claim's line at its actual child PID", func() (int, bool) {
		i, ok := r.joinedClaims(t)[c.attempt]
		return i, ok
	})
}

func (r *loaderFleet) awaitOwnCompletion(t *testing.T, c loaderClaim, i int, before loaderSample) {
	t.Helper()
	testwait.Eventually(t, "the durable claimant to confirm its own scheduled completion", func() bool {
		s := loaderSampleOf(t, r.processes[i])
		return s.loads["scheduled,success"]-before.loads["scheduled,success"] == 1 && s.served == float64(c.start.Unix())
	})
}

func loaderWaitUntil(t *testing.T, at time.Time) {
	t.Helper()
	if remaining := time.Until(at); remaining > 0 {
		timer := time.NewTimer(remaining)
		defer timer.Stop()
		testwait.Receive(t, "the real UTC scheduling instant", timer.C)
	}
}

// Exact counts use a current-period window of at least 180 seconds. If setup used the
// end of a period, keep valid files until its next real scheduled completion, then begin.
func loaderQuietWindow(t *testing.T, f *fleet, processes []*fleetProcess) {
	t.Helper()
	next := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	if time.Until(next) >= 180*time.Second {
		return
	}
	loaderWaitUntil(t, next)
	testwait.Eventually(t, "the next boundary's served row before the exact-count window", func() bool {
		var served bool
		err := f.conn.QueryRow(t.Context(), `select served from policy_loader_periods where period_seconds=300 and period_start=$1`, next).Scan(&served)
		if err != nil && !errors.Is(err, pgx.ErrNoRows) {
			t.Fatal(err)
		}
		return err == nil && served
	})
	for _, p := range processes {
		adopted(t, p, f.head(t).revision)
	}
}

func (r *loaderFleet) quiet(t *testing.T) string {
	t.Helper()
	loaderQuietWindow(t, r.fleet, r.processes[:])
	return r.periodText(t)
}

func (r *loaderFleet) periodText(t *testing.T) string {
	t.Helper()
	var text string
	if err := r.conn.QueryRow(t.Context(), `select coalesce((select row_to_json(p)::text from policy_loader_periods p where period_seconds=300),'absent')`).Scan(&text); err != nil {
		t.Fatal(err)
	}
	return text
}

func (r *loaderFleet) unchangedPeriod(t *testing.T, before string) {
	t.Helper()
	if after := r.periodText(t); after != before {
		t.Fatalf("scheduled period changed inside the freshness/count window: before %s; after %s", before, after)
	}
}

func (r *loaderFleet) headLock(t *testing.T) pgx.Tx {
	t.Helper()
	conn := connectToBroker(t, r.databaseURL)
	tx, err := conn.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(t.Context(), `set local idle_in_transaction_session_timeout=0; select 1 from policy_head where singleton for update`); err != nil {
		t.Fatal(err)
	}
	return tx
}

// loaderIdentityRead matches the text of the head identity read (store.ReadPolicyIdentity): the
// head read whose last column is h.validated_at. The snapshot read (store.ReadPolicyHead) is the
// same statement with ", r.snapshot" after h.validated_at, which this does not match.
const loaderIdentityRead = `^select h\.revision, .*h\.validated_at\s+from policy_head h left join policy_revisions r on r\.revision=h\.revision where h\.singleton$`

// awaitHeadCheck waits until child i's periodic head check at boundary has read the head: none of
// the child's backends is inside a transaction or waits on a lock, and one of them last ran the
// head identity read at or after boundary. That read is the evidence because it is the first
// statement of the follow that the periodic check's wake starts (Current.follow), and the check
// wakes the follower only after the boundary tick's claim transaction has ended
// (Current.schedule). While the test holds the head lock, that read answers the old revision,
// which the child already publishes, so that follow publishes and verifies nothing. The age
// gauge's scrape reads the identity too, so the caller scrapes no metrics of child i between
// boundary and this wait. Each poll is one pg_stat_activity read, and a give-up prints the last.
func (r *loaderFleet) awaitHeadCheck(t *testing.T, i int, boundary time.Time) {
	t.Helper()
	type backends struct{ all, inTransaction, waiting, headReads int }
	testwait.Until(t, fmt.Sprintf("child %d's periodic head check at %s to read the head", i, boundary.Format(time.RFC3339)), func() (backends, bool) {
		var b backends
		if err := r.conn.QueryRow(t.Context(), `select count(*), count(*) filter (where xact_start is not null),
			count(*) filter (where `+lockwaittest.Waiting+`),
			count(*) filter (where query ~ $2 and query_start >= $3)
			from pg_stat_activity where datname = current_database() and application_name = $1`,
			loaderChildApp(i), loaderIdentityRead, boundary).Scan(&b.all, &b.inTransaction, &b.waiting, &b.headReads); err != nil {
			t.Fatal(err)
		}
		return b, b.inTransaction == 0 && b.waiting == 0 && b.headReads > 0
	})
}

// hintCount drains a real LISTEN connection through a same-database notification barrier.
// It counts actual committed head hints, not inferred revisions or a fixed settling sleep.
func (r *loaderFleet) hintCount(t *testing.T) int {
	t.Helper()
	r.barriers++
	marker := strconv.Itoa(r.barriers)
	r.exec(t, `select pg_notify('fixture_loader_barrier', $1)`, marker)
	for {
		n, err := r.notifications.WaitForNotification(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if n.Channel == "broker_policy_head_changed" {
			r.hints++
		}
		if n.Channel == "fixture_loader_barrier" && n.Payload == marker {
			return r.hints
		}
	}
}

type loaderState struct {
	head                      string
	revisions, changes, hints int
}

func (r *loaderFleet) state(t *testing.T) loaderState {
	t.Helper()
	return loaderState{head: printedHead(t, r.binary, r.databaseURL), revisions: r.count(t, `select count(*) from policy_revisions`),
		changes: r.count(t, `select count(*) from audit where kind='policy.changed'`), hints: r.hintCount(t)}
}

func (r *loaderFleet) unchangedState(t *testing.T, before loaderState) {
	t.Helper()
	if after := r.state(t); after != before {
		t.Fatalf("automatic verification changed durable policy or emitted a hint: before %+v; after %+v", before, after)
	}
}

func loaderFleetSecrets() []fleetSecret {
	return []fleetSecret{{name: "LOADER_AUTO", owner: ada, tier: policy.TierAgent, value: "loader-auto-value"},
		{name: "LOADER_PAGE", owner: ada, tier: policy.TierHuman, value: "loader-page-value"}}
}

// These four tests run beside one another in cipherd's existing four-way lane. Their
// databases, children and boundaries are independent; buildBroker shares the one executable.
func TestTheBrokerFleetListsOncePerPeriod(t *testing.T) {
	t.Parallel()
	r := newLoaderFleet(t, buildBroker(t), loaderFleetSecrets())
	r.start(t)
	before := r.samples(t)
	boundary := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	for _, s := range before {
		if !math.IsNaN(s.served) {
			t.Fatal("an initialized child borrowed a scheduled completion")
		}
	}
	loaderSignal(t, r.processes[2], syscall.SIGSTOP)
	loaderSignal(t, r.processes[3], syscall.SIGSTOP)
	loaderWaitUntil(t, boundary)
	served := r.awaitClaim(t, boundary, true)
	owner := r.claimant(t, served)
	r.awaitOwnCompletion(t, served, owner, before[owner])
	for _, i := range []int{2, 3} {
		loaderSignal(t, r.processes[i], syscall.SIGCONT)
		requireHealthy(t, r.processes[i].Addr)
		adopted(t, r.processes[i], r.head(t).revision)
	}
	after := r.samples(t)
	lists, successes, gauges := 0, 0, 0
	for i, s := range after {
		lists += s.lists - before[i].lists
		successes += int(s.loads["scheduled,success"] - before[i].loads["scheduled,success"])
		if s.served == float64(boundary.Unix()) {
			gauges++
			if i != owner {
				t.Fatalf("child %d reports child %d's served period", i, owner)
			}
		} else if !math.IsNaN(s.served) {
			t.Fatalf("child %d reports unexpected own served gauge %v", i, s.served)
		}
		for key, value := range s.loads {
			want := before[i].loads[key]
			if key == "scheduled,success" && i == owner {
				want++
			}
			if value != want {
				t.Fatalf("child %d outcome %s=%v, want %v", i, key, value, want)
			}
		}
	}
	if lists != 1 || successes != 1 || gauges != 1 {
		t.Fatalf("healthy period lists=%d scheduled successes=%d own gauges=%d; want one each", lists, successes, gauges)
	}
	period := r.periodText(t)
	restarted := r.restart(t, 3)
	s := loaderSampleOf(t, restarted)
	if s.lists != 2 || s.loads["initial,success"] != 1 || s.loads["catch_up,success"] != 1 || s.loads["scheduled,success"] != 0 || !math.IsNaN(s.served) {
		t.Fatalf("restart repeated scheduled work or failed to separate boot loads: %+v", s)
	}
	r.unchangedPeriod(t, period)
	for i := range 3 {
		if got := listings(t, r.processes[i]); got != after[i].lists {
			t.Fatalf("resumed child %d repeated overdue work: lists %d, want %d", i, got, after[i].lists)
		}
	}
}

func TestTheBrokerFleetRetriesAFailedPolicyClaim(t *testing.T) {
	t.Parallel()
	r := newLoaderFleet(t, buildBroker(t), loaderFleetSecrets())
	r.start(t)
	before := r.samples(t)
	boundary := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	r.invalid(t, 0, 1, 2, 3)
	loaderWaitUntil(t, boundary)
	first := r.awaitClaim(t, boundary, false)
	owner := r.claimant(t, first)
	var released loaderClaim
	testwait.Eventually(t, "the actual failed claim's durable release and shared backoff", func() bool {
		c, _ := r.claim(t, false, "")
		released = c
		return c.attempt == first.attempt && c.retry != nil && !c.served
	})
	if released.retry.Sub(released.until) < 14900*time.Millisecond || released.retry.Sub(released.until) > 15100*time.Millisecond {
		t.Fatalf("first failure's committed backoff = %s, want 15s: %+v", released.retry.Sub(released.until), released)
	}
	if !time.Now().Before(*released.retry) {
		t.Fatal("fixture did not repair peers before the real retry_at")
	}
	for i := range r.files {
		if i != owner {
			r.writeTo(t, r.files[i], r.secrets...)
		}
	}
	failed := loaderSampleOf(t, r.processes[owner])
	if failed.loads["scheduled,failure"]-before[owner].loads["scheduled,failure"] != 1 || !math.IsNaN(failed.served) {
		t.Fatalf("failed claimant falsely served or failed to count its actual failure: %+v", failed)
	}
	second := r.awaitClaim(t, boundary, true)
	winner := r.claimant(t, second)
	r.awaitOwnCompletion(t, second, winner, before[winner])
	if second.attempt == first.attempt || second.number != 2 || winner == owner || second.until.Add(-135*time.Second).Before(*released.retry) {
		t.Fatalf("same-period retry %+v (child %d) after %+v (child %d)", second, winner, released, owner)
	}
	after := r.samples(t)
	lists, success, failure := 0, 0, 0
	for i, s := range after {
		lists += s.lists - before[i].lists
		success += int(s.loads["scheduled,success"] - before[i].loads["scheduled,success"])
		failure += int(s.loads["scheduled,failure"] - before[i].loads["scheduled,failure"])
		if (i == winner && s.served != float64(boundary.Unix())) || (i != winner && !math.IsNaN(s.served)) {
			t.Fatalf("child %d own served gauge %v disagrees with committed claimant %d", i, s.served, winner)
		}
		for key, count := range s.loads {
			want := before[i].loads[key]
			if key == "scheduled,failure" && i == owner || key == "scheduled,success" && i == winner {
				want++
			}
			if count != want {
				t.Fatalf("failed-period child %d outcome %s=%v, want %v", i, key, count, want)
			}
		}
	}
	if lists != 2 || success != 1 || failure != 1 {
		t.Fatalf("failed period raw lists=%d successes=%d failures=%d; want 2,1,1", lists, success, failure)
	}
}

func TestTheBrokerFleetTakesOverAKilledPolicyClaim(t *testing.T) {
	t.Parallel()
	r := newLoaderFleet(t, buildBroker(t), loaderFleetSecrets())
	r.start(t)
	login := r.login(t, r.processes[0], ada)
	var sessions [4]fleetSession
	var browsers [4]*fleetBrowser
	for i, p := range r.processes {
		sessions[i] = login.session(t, p, fmt.Sprintf("takeover-%d", i))
		browsers[i] = r.browser(t, p)
		a := p.ask(t, sessions[i], "LOADER_PAGE", nil)
		browsers[i].SignIn(t, a.pending(t, "takeover sign-in"), ciphertest.Person(ada))
	}
	before := r.samples(t)
	boundary := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	holder := r.headLock(t)
	loaderWaitUntil(t, boundary)
	first := r.awaitClaim(t, boundary, false)
	owner := r.claimant(t, first)
	storetest.AwaitLockWaiters(t, r.conn, holder, 1)
	killedSample := loaderSampleOf(t, r.processes[owner])
	loaderSignal(t, r.processes[owner], syscall.SIGKILL)
	if err := r.processes[owner].AwaitExit(t); err == nil {
		t.Fatal("SIGKILLed claimant exited successfully")
	}
	killed := time.Now().UTC()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if killedSample.loads["scheduled,success"] != before[owner].loads["scheduled,success"] || killedSample.loads["scheduled,failure"] != before[owner].loads["scheduled,failure"] || !math.IsNaN(killedSample.served) {
		t.Fatalf("unfinished killed work acquired a terminal outcome: %+v", killedSample)
	}
	// Keep real person approvals and releases flowing for the entire recovery, not just
	// after it. No goroutine owns the fixture connection while this loop reads its row.
	decisions := 0
	var served loaderClaim
	for time.Since(boundary) < 260*time.Second {
		for i, p := range r.processes {
			if i == owner {
				continue
			}
			s := sessions[i]
			a := p.ask(t, s, "LOADER_PAGE", nil)
			recordID := a.pending(t, "approval while claimant is absent")
			answer := browsers[i].decide(t, recordID, true)
			if answer.status != http.StatusSeeOther || answer.location != decided(recordID) {
				t.Fatalf("survivor approval during takeover = %+v; no POLICY_STALE permitted", answer)
			}
			grant := r.grantOf(t, a.RequestID)
			v := p.release(t, s, grant)
			if v.Status != http.StatusOK || v.Values["LOADER_PAGE"] != "loader-page-value" {
				t.Fatalf("survivor release during takeover = %d %s; no POLICY_STALE permitted", v.Status, v.Body)
			}
			// End this grant through the real session route, so the next iteration
			// asks for a new approval rather than reusing a covering live grant.
			if status, body := p.client.Session(t, s.key, s.id, http.MethodPost, "/v1/grants/"+grant+"/revoke", nil); status != http.StatusOK {
				t.Fatalf("end the survivor's exercised grant = %d %s", status, body)
			}
			decisions++
		}
		c, _ := r.claim(t, false, "")
		if c.served {
			served = c
			break
		}
		timer := time.NewTimer(time.Second)
		testwait.Receive(t, "the next survivor approval/release drive", timer.C)
	}
	completed := time.Now().UTC()
	if !served.served || served.attempt == first.attempt || served.number != 2 || !served.start.Equal(boundary) || completed.Sub(boundary) > 260*time.Second {
		t.Fatalf("takeover did not serve within its real 260s period budget: %+v, elapsed %s", served, completed.Sub(boundary))
	}
	claimedAt := served.until.Add(-135 * time.Second)
	if claimedAt.Before(first.until) || first.until.Sub(first.start) < 135*time.Second || decisions == 0 {
		t.Fatalf("takeover skipped the real expiry or traffic: first %+v second %+v decisions %d", first, served, decisions)
	}
	winner := r.claimant(t, served)
	r.awaitOwnCompletion(t, served, winner, before[winner])
	if winner == owner {
		t.Fatal("killed PID was reported as the takeover claimant")
	}
	t.Logf("claim expires %s; killed %s; takeover claimed %s; completed %s; boundary-to-recovery=%s killed-to-recovery=%s approvals/releases=%d", first.until, killed, claimedAt, completed, completed.Sub(boundary), completed.Sub(killed), decisions)
	rawLists := killedSample.lists - before[owner].lists
	for i, p := range r.processes {
		if i == owner {
			continue
		}
		s := loaderSampleOf(t, p)
		rawLists += s.lists - before[i].lists
		want := float64(0)
		if i == winner {
			want = 1
		}
		if s.loads["scheduled,success"]-before[i].loads["scheduled,success"] != want || s.loads["scheduled,failure"] != before[i].loads["scheduled,failure"] {
			t.Fatalf("survivor %d outcomes do not match committed takeover: %+v", i, s)
		}
		if (i == winner && s.served != float64(boundary.Unix())) || (i != winner && !math.IsNaN(s.served)) {
			t.Fatalf("survivor %d own served gauge %v does not match claimant %d", i, s.served, winner)
		}
	}
	if rawLists != 2 {
		t.Fatalf("killed attempt plus takeover made %d actual Lists; want two, with no terminal outcome invented for the killed work", rawLists)
	}
}

func TestTheBrokerFleetVerifiesAChangedHead(t *testing.T) {
	t.Parallel()
	r := newLoaderFleet(t, buildBroker(t), loaderFleetSecrets())
	r.start(t)
	oldRevision := r.head(t).revision
	before := r.samples(t)
	changed := loaderFleetSecrets()
	changed[0].tags = map[string]string{policy.TagRequesters: bob}
	boundary := time.Now().UTC().Truncate(loaderPeriod).Add(loaderPeriod)
	r.writeAll(t, changed)
	holder := r.headLock(t)
	loaderWaitUntil(t, boundary)
	claim := r.awaitClaim(t, boundary, false)
	owner := r.claimant(t, claim)
	old := (owner + 1) % 4
	// Stop old only after its own periodic head check at this boundary has read the head. A
	// check still pending at the stop runs after SIGCONT as a wake of its own beside the owner's
	// head hint, and each wake that reads the changed head verifies once more. A stop inside
	// old's claim transaction would also hold the period row while old is stopped.
	r.awaitHeadCheck(t, old, boundary)
	r.writeTo(t, r.files[old], r.secrets...)
	loaderSignal(t, r.processes[old], syscall.SIGSTOP)
	storetest.AwaitLockWaiters(t, r.conn, holder, 1)
	loaderWaitUntil(t, boundary.Add(15*time.Second))
	released := time.Now().UTC()
	if err := holder.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if !released.Add(15 * time.Second).Before(claim.until) {
		t.Fatalf("15s follower deadline %s is not before real claim expiry %s", released.Add(15*time.Second), claim.until)
	}
	revision := testwait.Until(t, "matching followers to adopt and count actual verification before any operation", func() (int64, bool) {
		latest := r.head(t).revision
		if latest <= oldRevision {
			return latest, false
		}
		for i, p := range r.processes {
			if i == old || i == owner {
				continue
			}
			s := loaderSampleOf(t, p)
			if s.revision != float64(latest) || s.loads["catch_up,success"]-before[i].loads["catch_up,success"] != 1 {
				return latest, false
			}
		}
		return latest, true
	})
	adoptedAt := time.Now().UTC()
	if adoptedAt.Sub(released) > 15*time.Second || !adoptedAt.Before(claim.until) {
		t.Fatalf("matching followers adopted at %s, release %s, expiry %s; want within 15s of release and before expiry", adoptedAt, released, claim.until)
	}
	r.awaitOwnCompletion(t, claim, owner, before[owner])
	for i, p := range r.processes {
		if i != old {
			adopted(t, p, revision)
		}
	}
	t.Logf("changed-head release=%s matching adoption=%s expiry=%s elapsed=%s", released, adoptedAt, claim.until, adoptedAt.Sub(released))
	// Isolate this verification's write boundary from the matching followers'
	// permitted validation updates. Its positive failure delta must leave this
	// already committed head, observation, audit and notification baseline unchanged.
	stable := r.state(t)
	loaderSignal(t, r.processes[old], syscall.SIGCONT)
	testwait.Until(t, "old-view follower's one failed automatic verification List", func() (loaderSample, bool) {
		s := loaderSampleOf(t, r.processes[old])
		return s, s.lists-before[old].lists == 1 && s.loads["catch_up,failure"]-before[old].loads["catch_up,failure"] == 1
	})
	if s := loaderSampleOf(t, r.processes[old]); s.revision != float64(oldRevision) || s.loads["catch_up,success"] != before[old].loads["catch_up,success"] {
		t.Fatalf("old store view was automatically published: %+v", s)
	}
	if r.head(t).revision != oldRevision+1 || stable.changes != 1 {
		t.Fatalf("automatic mismatch created a competing transition: %+v", stable)
	}
	r.unchangedState(t, stable)
	// Full loading now fails, so an old-view operation must refuse rather than commit
	// a genuine older provider observation (which ordinary catch-up is allowed to do).
	r.invalid(t, old)
	p := r.processes[old]
	login := r.login(t, p, ada)
	session := login.session(t, p, "old-view-refusal")
	a := p.ask(t, session, "LOADER_AUTO", nil)
	if !policyStale(a.Status, a.Code) {
		t.Fatalf("old-view operation after failed catch-up = %d %s; want POLICY_STALE", a.Status, a.Body)
	}
	r.unchangedState(t, stable)
	r.writeTo(t, r.files[old], changed...)
	// Another real head wake retries verification; no new endpoint or production hook.
	r.exec(t, `select pg_notify('broker_policy_head_changed', '')`)
	adopted(t, p, revision)
	a = p.ask(t, login.session(t, p, "repaired-view"), "LOADER_AUTO", nil)
	if a.Status != http.StatusOK || a.State == "granted" {
		t.Fatalf("repaired follower did not enforce the new requester rule: %d %s", a.Status, a.Body)
	}
	if r.head(t).revision != revision {
		t.Fatal("repair created another policy transition")
	}
	r.joinedClaims(t)
}

func loaderReread(t *testing.T, p *fleetProcess, session fleetSession, name string) {
	t.Helper()
	status, body := p.client.Session(t, session.key, session.id, http.MethodPost, "/v1/secrets/"+name+"/reread", nil)
	var answer struct {
		Served bool `json:"served"`
	}
	if status != http.StatusOK || json.Unmarshal(body, &answer) != nil || !answer.Served {
		t.Fatalf("real reread of %s = %d %s; want it served", name, status, body)
	}
}

func TestTheBrokerFleetKeepsThePeerRereadShortcut(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	t.Run("all_matching", func(t *testing.T) {
		t.Parallel()
		r := newLoaderFleet(t, binary, loaderFleetSecrets())
		r.start(t)
		period := r.quiet(t)
		p := r.processes[0]
		session := r.login(t, p, ada).session(t, p, "matching-peer-reread")
		a := p.ask(t, session, "LOADER_PAGE", nil)
		recordID := a.pending(t, "pending approval before partial head")
		browser := r.browser(t, p)
		browser.SignIn(t, recordID, ciphertest.Person(ada))
		before := r.samples(t)
		old := r.state(t)
		changed := loaderFleetSecrets()
		changed[0].tags = map[string]string{policy.TagMaxGrant: "1h"}
		r.writeAll(t, changed)
		loaderReread(t, p, session, "LOADER_AUTO")
		revision := r.head(t).revision
		for i, peer := range r.processes {
			adopted(t, peer, revision)
			s := loaderSampleOf(t, peer)
			if s.lists != before[i].lists || !reflect.DeepEqual(s.loads, before[i].loads) {
				t.Fatalf("equal whole candidate at child %d listed: before %+v after %+v", i, before[i], s)
			}
			if !math.IsNaN(s.age) {
				t.Fatalf("partial-head adoption at child %d borrowed validation age %v", i, s.age)
			}
		}
		partial := r.state(t)
		if partial.revisions != old.revisions+1 || partial.changes != old.changes+1 {
			t.Fatalf("fan-out committed other than the origin's one partial head: before %+v after %+v", old, partial)
		}
		if h := r.head(t); h.validatedRevision != nil && *h.validatedRevision == revision {
			t.Fatal("a peer reread became a complete validation")
		}
		// Only now may an age-sensitive operation take one actual complete catch-up.
		if answer := browser.decide(t, recordID, true); answer.status != http.StatusSeeOther || answer.location != decided(recordID) {
			t.Fatalf("complete validation after zero-list adoption = %+v", answer)
		}
		if got := listings(t, p) - before[0].lists; got != 1 {
			t.Fatalf("the age-sensitive operation made %d Lists; want one real full validation", got)
		}
		if h := r.head(t); h.revision != revision || h.validatedRevision == nil || *h.validatedRevision != revision || h.validatedAt == nil {
			t.Fatalf("full catch-up did not validate the exact partial head: %+v", h)
		}
		r.commandEvidence(t, p)
		r.unchangedPeriod(t, period)
	})
	t.Run("stale_other_name", func(t *testing.T) {
		t.Parallel()
		r := newLoaderFleet(t, binary, loaderFleetSecrets())
		// Publish a genuinely older second name, then stop this exact PID before
		// current peers boot. No production hook suppresses notification processing.
		divergent := loaderFleetSecrets()
		divergent[1].tags = map[string]string{policy.TagMaxGrant: "1h"}
		r.writeTo(t, r.files[3], divergent...)
		loaderBootWindow(t)
		old := r.bindChild(t, 3, r.launchChild(t, 3))
		oldBefore := loaderSampleOf(t, old)
		loaderSignal(t, old, syscall.SIGSTOP)
		for i := range 3 {
			r.bindChild(t, i, r.launchChild(t, i))
		}
		loaderQuietWindow(t, r.fleet, r.processes[:3])
		period := r.periodText(t)
		p := r.processes[0]
		session := r.login(t, p, ada).session(t, p, "divergent-reread")
		changed := loaderFleetSecrets()
		changed[0].tags = map[string]string{policy.TagMaxGrant: "2h"}
		for i := range 3 {
			r.writeTo(t, r.files[i], changed...)
		}
		divergent[0] = changed[0]
		r.writeTo(t, r.files[3], divergent...)
		beforeChanges := r.count(t, `select count(*) from audit where kind='policy.changed'`)
		loaderReread(t, p, session, "LOADER_AUTO")
		partial := r.head(t).revision
		var before [4]loaderSample
		// Only the divergent peer stays stopped. Keep the other children running so their
		// followers can handle the partial head's hint while that peer is held. A child
		// stopped with that hint unhandled could verify the second head twice: once for the
		// pending hint and once for the second head's own hint.
		for i := range 3 {
			adopted(t, r.processes[i], partial)
			before[i] = loaderSampleOf(t, r.processes[i])
		}
		revisions := r.count(t, `select count(*) from policy_revisions`)
		loaderSignal(t, old, syscall.SIGCONT)
		var complete int64
		testwait.Until(t, "the divergent peer's ordinary catch-up and new complete head", func() (loaderSample, bool) {
			s := loaderSampleOf(t, old)
			complete = r.head(t).revision
			// Two describes: the fanned-out reread of LOADER_AUTO and the catch-up's describe of
			// the differing second name. The memory store's ListLag is zero, so the catch-up
			// keeps no reread anchor older than its start and describes none again.
			return s, complete > partial && s.lists-oldBefore.lists == 1 &&
				s.loads["catch_up,success"]-oldBefore.loads["catch_up,success"] == 1 && s.revision == float64(complete) &&
				s.describes-oldBefore.describes == 2
		})
		if h := r.head(t); h.validatedRevision == nil || *h.validatedRevision != complete {
			t.Fatalf("ordinary catch-up did not fully validate its different head: %+v", h)
		}
		stable := r.state(t)
		for i := range 3 {
			p := r.processes[i]
			testwait.Until(t, "one failed verification of the second head at each other child", func() (loaderSample, bool) {
				s := loaderSampleOf(t, p)
				return s, s.lists-before[i].lists == 1 && s.loads["catch_up,failure"]-before[i].loads["catch_up,failure"] == 1
			})
			if s := loaderSampleOf(t, p); s.revision != float64(partial) || s.loads["catch_up,success"] != before[i].loads["catch_up,success"] {
				t.Fatalf("mismatching automatic verification published at child %d: %+v", i, s)
			}
			r.unchangedState(t, stable)
		}
		if r.count(t, `select count(*) from policy_revisions`) != revisions+1 ||
			r.count(t, `select count(*) from audit where kind='policy.changed'`) != beforeChanges+2 {
			t.Fatal("the origin's partial change and divergent ordinary catch-up were not the only transitions")
		}
		r.unchangedState(t, stable)
		r.unchangedPeriod(t, period)
	})
}

// commandEvidence uses the producer's parser, serializers, commands and existing seed
// fixture. The equivalent seed copies an actual child's complete committed observation.
func (r *loaderFleet) commandEvidence(t *testing.T, p *fleetProcess) {
	t.Helper()
	descriptor := descriptorFile(t, r.binary, loaderSettings(t, r.fleet, nil))
	profiles := profilesFile(t, `{"generation":0,"profiles":[]}`)
	code, stdout, stderr := runBinary(t, r.binary, nil, "profiles", "check", profiles, "--against", profiles,
		"--config", descriptor, "--against-config", descriptor)
	if code != 0 || stderr != "" || strings.Contains(stdout, "UNKNOWN") {
		t.Fatalf("paired source profile comparison = %d %q %q", code, stdout, stderr)
	}
	lines := recordsWith(p.Log(), policy.PolicyRevisionMessage, nil)
	text, ok := lines[len(lines)-1]["identity"].(string)
	if !ok {
		t.Fatal("adoption log holds no unchanged identity string")
	}
	identityFile := writeTempFile(t, "logged-identity.json", []byte(text))
	var logged, printed policy.HeadIdentity
	if err := json.Unmarshal([]byte(text), &logged); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(printedHead(t, r.binary, r.databaseURL)), &printed); err != nil {
		t.Fatal(err)
	}
	if !sameContent(logged, printed) {
		t.Fatalf("log identity %+v differs from source command %+v", logged, printed)
	}
	if code, out, errout := headRun(t, r.binary, r.databaseURL, againstArg, identityFile); code != 0 || errout != "" || out == "" {
		t.Fatalf("logged identity comparison = %d %q %q", code, out, errout)
	}
	head, err := store.ReadPolicyHead(t.Context(), r.conn)
	if err != nil {
		t.Fatal(err)
	}
	candidate := policyrev.Candidate{SnapshotDigest: head.SnapshotDigest, ProfileGeneration: head.ProfileGeneration,
		ProfileFileDigest: head.ProfileFileDigest, ConfigurationDigest: head.ConfigurationDigest, DescriptorVersion: head.DescriptorVersion,
		Snapshot: head.Snapshot, Full: true, Started: head.ValidatedAt.Add(-time.Hour)}
	other, _ := seedHead(t, head.Revision+40, candidate)
	var equivalent policy.HeadIdentity
	if err := json.Unmarshal([]byte(printedHead(t, r.binary, other)), &equivalent); err != nil {
		t.Fatal(err)
	}
	if equivalent.Revision == printed.Revision || equivalent.ValidatedAt == nil || printed.ValidatedAt == nil ||
		*equivalent.ValidatedAt == *printed.ValidatedAt {
		t.Fatalf("equivalent-database fixture did not change revision and time: original %+v copy %+v", printed, equivalent)
	}
	if code, out, errout := headRun(t, r.binary, other, againstArg, identityFile); code != 0 || errout != "" || out == "" {
		t.Fatalf("equivalent content in another database = %d %q %q", code, out, errout)
	}
	bad := writeTempFile(t, "invalid-identity.json", []byte("{}"))
	refused := "postgres://fixture@" + testport.Refused(t) + "/fixture?sslmode=disable"
	if code, _, _ := headRun(t, r.binary, refused, againstArg, bad); code != 2 {
		t.Fatalf("invalid identity before database read exited %d, want 2", code)
	}
	for _, database := range []string{storetest.URL(t), refused} {
		for _, args := range [][]string{nil, {againstArg, identityFile}} {
			if code, _, _ := headRun(t, r.binary, database, args...); code != 3 {
				t.Fatalf("no-head/database failure exited %d, want 3", code)
			}
		}
	}
	// The initial logged identity is real but predates the reread's changed content.
	initial, _ := lines[0]["identity"].(string)
	initialFile := writeTempFile(t, "initial-identity.json", []byte(initial))
	if code, _, _ := headRun(t, r.binary, r.databaseURL, againstArg, initialFile); code != 1 {
		t.Fatalf("changed actual content exited %d, want 1", code)
	}
}

func loaderSettings(t *testing.T, f *fleet, overrides []string) map[string]string {
	t.Helper()
	env := map[string]string{}
	for _, setting := range slices.Concat(os.Environ(), productionEnv(t, f.env), []string{metricsListenEnv, drainEnv}, f.env, overrides) {
		key, value, _ := strings.Cut(setting, "=")
		env[key] = value
	}
	values := map[string]string{}
	for _, key := range policySettings(t, f.binary) {
		values[key] = env[key]
	}
	return values
}

// loaderValidation drives the production judge's Messages stream and the real airlock.
// Only their remote services are stands. The model gate ends with its caller's context.
type loaderValidation struct {
	*loaderFleet
	login            fleetLogin
	browser          *fleetBrowser
	serial           int
	profiles, caFile string
	stand            *proxyrulestest.Service
	model            *proxyrulestest.Service
	calls            chan chan string
}

func newLoaderValidation(t *testing.T, binary string) *loaderValidation {
	t.Helper()
	v := &loaderValidation{calls: make(chan chan string, 8)}
	service := func(options proxyrulestest.ServiceOptions) *proxyrulestest.Service {
		t.Helper()
		s, err := proxyrulestest.NewService(options)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	v.stand = service(proxyrulestest.ServiceOptions{Hosts: []string{heldHost}})
	v.model = service(proxyrulestest.ServiceOptions{Plain: true})
	v.model.AnswerWith(func(w http.ResponseWriter, req *http.Request, seen proxyrulestest.Request) bool {
		answer := make(chan string, 1)
		select {
		case v.calls <- answer:
		case <-req.Context().Done():
			return true
		}
		var verdict string
		select {
		case verdict = <-answer:
		case <-req.Context().Done():
			return true
		}
		model := proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: proxyrulestest.ModelAnswer{
			Text: fmt.Sprintf(`{"verdict":%q,"reason":"the fixture model evaluated the real request"}`, verdict),
		}})
		return model.Answer(w, req, seen)
	})
	dispatch := service(proxyrulestest.ServiceOptions{Plain: true})
	dispatch.AnswerWith(proxyrulestest.NewDispatchStand(proxyrulestest.DispatchOptions{}).Answer)
	metadata := service(proxyrulestest.ServiceOptions{Plain: true})
	metadata.AnswerWith(proxyrulestest.NewMetadataStand(proxyrulestest.MetadataOptions{}).Answer)
	cert, key := airlockCAFiles(t)
	v.caFile = cert
	v.profiles = profilesFile(t, heldProfiles(0))
	secrets := append(loaderFleetSecrets(),
		fleetSecret{name: "LOADER_HELD", owner: ada, tier: policy.TierAgent, value: "loader-held-value", tags: map[string]string{policy.TagProxy: heldKind}},
		fleetSecret{name: "LOADER_JUDGE", owner: ada, tier: policy.TierHuman, value: "loader-judge-value",
			tags: map[string]string{policy.TagJudge: "600", policy.TagGuidance: "grant for this fixture's policy decision"}},
		fleetSecret{name: "LOADER_OTHER", owner: ada, tier: policy.TierAgent, value: "loader-other-value"})
	v.loaderFleet = newLoaderFleet(t, binary, secrets,
		"BROKER_PROFILES_FILE="+v.profiles,
		"BROKER_AIRLOCK_PROXY_URL=http://127.0.0.1:13381",
		"BROKER_AIRLOCK_CA_CERT_FILE="+cert,
		"BROKER_AIRLOCK_CA_KEY_FILE="+key,
		"BROKER_AIRLOCK_LISTEN_ADDR=127.0.0.1:0",
		"BROKER_AIRLOCK_TEST_RESOLVE="+heldHost+"="+v.stand.Addr(),
		"BROKER_AIRLOCK_TEST_DIAL_ALLOW="+heldHost+":443",
		"BROKER_AIRLOCK_TEST_UPSTREAM_CA_FILE="+writeTempFile(t, "stand-ca.pem", v.stand.Authority().CertificatePEM()),
		"BROKER_JUDGE_MODEL_URL="+v.model.URL(),
		"BROKER_JUDGE_MODEL="+testJudgeModel,
		"BROKER_JUDGE_MODEL_AUDIENCE="+testJudgeAudience,
		"BROKER_JUDGE_DISPATCH_URL="+dispatch.URL(),
		"BROKER_JUDGE_DISPATCH_TOKEN_FILE="+judgeTokenFile(t),
		"GCE_METADATA_HOST="+metadata.Addr())
	v.start(t)
	v.login = v.loaderFleet.login(t, v.processes[0], ada)
	v.browser = v.loaderFleet.browser(t, v.processes[0])
	a := v.processes[0].ask(t, v.session(t, 0), "LOADER_PAGE", nil)
	v.browser.SignIn(t, a.pending(t, "validation browser sign-in"), ciphertest.Person(ada))
	return v
}

func (v *loaderValidation) session(t *testing.T, i int) fleetSession {
	t.Helper()
	v.serial++
	return v.login.session(t, v.processes[i], fmt.Sprintf("loader-validation-%d", v.serial))
}

type loaderPageDecision struct {
	ask    fleetAsk
	record string
	form   url.Values
}

func (v *loaderValidation) pageDecision(t *testing.T, i int) loaderPageDecision {
	t.Helper()
	v.browser.to(v.processes[i])
	a := v.processes[i].ask(t, v.session(t, i), "LOADER_PAGE", nil)
	recordID := a.pending(t, "real person's pending decision")
	form := ciphertest.DecisionForm(t, v.browser.Page(t, recordID).Body, recordID)
	if form == nil {
		t.Fatal("real approval page offered no signed form")
	}
	return loaderPageDecision{ask: a, record: recordID, form: form}
}

func (v *loaderValidation) post(t *testing.T, i int, d loaderPageDecision, approve bool) pageAnswer {
	t.Helper()
	v.browser.to(v.processes[i])
	word := "deny"
	if approve {
		word = "approve"
	}
	res := v.browser.FromPage(t, "/approve", ciphertest.Decision(d.form, word))
	answer := pageAnswer{status: res.Status, location: res.Header.Get("Location"), text: ciphertest.PageText(t, res.Body)}
	t.Logf("PID %d person %s = %+v", v.processes[i].Cmd.Process.Pid, word, answer)
	return answer
}

type loaderJudgeDecision struct {
	ask    fleetAsk
	record string
	answer chan string
}

func (v *loaderValidation) judgeDecision(t *testing.T, i int) loaderJudgeDecision {
	t.Helper()
	seconds := 300
	a := v.processes[i].ask(t, v.session(t, i), "LOADER_JUDGE", &seconds)
	recordID := a.pending(t, "real model-judge decision with explicitly signed allowed lifetime")
	answer := testwait.Receive(t, "the production judge to reach its real Messages endpoint", v.calls)
	return loaderJudgeDecision{ask: a, record: recordID, answer: answer}
}

func (v *loaderValidation) finishJudge(t *testing.T, i int, d loaderJudgeDecision, verdict string, decided bool, refusal string) {
	t.Helper()
	d.answer <- verdict
	testwait.Eventually(t, "the real judge's committed request.judged row", func() bool {
		return v.count(t, `select count(*) from audit where kind='request.judged' and request_id=$1`, d.ask.RequestID) == 1
	})
	var detail struct {
		Asked      bool   `json:"asked"`
		Applied    bool   `json:"applied"`
		Verdict    string `json:"verdict"`
		NotApplied string `json:"not_applied"`
	}
	var raw []byte
	if err := v.conn.QueryRow(t.Context(), `select detail from audit where kind='request.judged' and request_id=$1`, d.ask.RequestID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal(raw, &detail); err != nil {
		t.Fatal(err)
	}
	t.Logf("PID %d actual judge verdict row: %s", v.processes[i].Cmd.Process.Pid, raw)
	// The source's applied flag means a grant was applied. A committed denial has
	// applied=false and verdict=refused; it is not a failed or handed-over run.
	if !detail.Asked || detail.Applied != (decided && verdict == "grant") {
		t.Fatalf("judge did not record its actual model call/application: %s", raw)
	}
	state, revision := v.request(t, d.ask.RequestID)
	if decided {
		want := "granted"
		if verdict == "deny" {
			want = "denied"
		}
		wantVerdict := requests.JudgedGranted
		if verdict == "deny" {
			wantVerdict = requests.JudgedRefused
		}
		if state != want || detail.Verdict != wantVerdict || revision == nil || *revision != v.head(t).revision {
			t.Fatalf("judge %s left state=%s revision=%v, want %s under the current revision", verdict, state, revision, want)
		}
	} else {
		if state != "pending" || v.grantOf(t, d.ask.RequestID) != "" ||
			detail.Verdict != requests.JudgedHandedOver || !strings.Contains(detail.NotApplied, refusal) {
			t.Fatalf("refused judge decision wrote a terminal result or lost its refusal: state=%s row=%s", state, raw)
		}
		if v.count(t, `select count(*) from credential_request_events where record_id=$1`, d.record) != 0 {
			t.Fatal("refused judge decision appended a credential decision")
		}
		if verdict == "grant" && strings.Contains(refusal, "policy") {
			v.processes[i].AwaitRecord(t, "broker judge: the judge's approval was not applied: this broker's policy is behind the committed revision; the request waits for its person",
				map[string]any{"severity": "WARNING", "request": d.ask.RequestID})
		}
	}
}

type loaderOperations struct {
	person, denial     loaderPageDecision
	judge, judgeDenial loaderJudgeDecision
	valueSession       fleetSession
	valueGrant         string
	airlock            *airlockCaller
	airlockGrant       string
}

func (v *loaderValidation) operations(t *testing.T, i int, judges bool) loaderOperations {
	t.Helper()
	p := v.processes[i]
	o := loaderOperations{person: v.pageDecision(t, i), denial: v.pageDecision(t, i)}
	o.valueSession = v.session(t, i)
	o.valueGrant = p.ask(t, o.valueSession, "LOADER_AUTO", nil).granted(t, "Values fixture grant")
	airSession := v.session(t, i)
	o.airlockGrant = p.ask(t, airSession, "LOADER_HELD", nil).granted(t, "first unheld AirlockValues fixture grant")
	released := p.release(t, airSession, o.airlockGrant)
	if released.Status != http.StatusOK {
		t.Fatalf("get the fresh airlock placeholder = %d %s", released.Status, released.Body)
	}
	o.airlock = newAirlockCaller(t, airlockProxyAddr(t, p.brokerProcess), v.caFile, released, "LOADER_HELD")
	if judges {
		o.judge = v.judgeDecision(t, i)
		o.judgeDenial = v.judgeDecision(t, i)
	}
	return o
}

func (v *loaderValidation) age(t *testing.T, seconds float64) {
	t.Helper()
	v.exec(t, `update policy_head set validated_revision=revision, validated_at=clock_timestamp()-make_interval(secs=>$1)`, seconds)
	h := v.head(t)
	if h.validatedAt == nil {
		t.Fatal("private age fixture has no observation")
	}
	var actual float64
	if err := v.conn.QueryRow(t.Context(), `select extract(epoch from clock_timestamp()-validated_at)::float8 from policy_head`).Scan(&actual); err != nil {
		t.Fatal(err)
	}
	if (seconds < 590 && actual >= 590) || (seconds > 610 && actual <= 610) {
		t.Fatalf("real observation age %v is outside requested margin %v", actual, seconds)
	}
	t.Logf("private shared observation=%s actual_age=%fs", h.validatedAt.UTC().Format(time.RFC3339Nano), actual)
}

func (v *loaderValidation) noDecision(t *testing.T, d loaderPageDecision) {
	t.Helper()
	if state, _ := v.request(t, d.ask.RequestID); state != "pending" || v.grantOf(t, d.ask.RequestID) != "" {
		t.Fatalf("refused decision left request %s state=%s with grant %q", d.ask.RequestID, state, v.grantOf(t, d.ask.RequestID))
	}
	if v.count(t, `select count(*) from credential_request_events where record_id=$1`, d.record) != 0 {
		t.Fatal("refused page decision appended an event")
	}
}

func (v *loaderValidation) decidedAtHead(t *testing.T, d loaderPageDecision, want string) {
	t.Helper()
	if state, revision := v.request(t, d.ask.RequestID); state != want || revision == nil || *revision != v.head(t).revision {
		t.Fatalf("decision state=%s revision=%v; want %s at head %d", state, revision, want, v.head(t).revision)
	}
}

func (v *loaderValidation) freshOperations(t *testing.T, i int, o loaderOperations) {
	t.Helper()
	p := v.processes[i]
	if a := v.post(t, i, o.person, true); a.status != http.StatusSeeOther || a.location != decided(o.person.record) {
		t.Fatalf("fresh person approval = %+v", a)
	}
	v.decidedAtHead(t, o.person, "granted")
	v.finishJudge(t, i, o.judge, "grant", true, "")
	if a := p.release(t, o.valueSession, o.valueGrant); a.Status != http.StatusOK || a.Values["LOADER_AUTO"] != "loader-auto-value" {
		t.Fatalf("fresh Values = %d %s", a.Status, a.Body)
	}
	before := len(v.stand.Requests())
	if a := o.airlock.call(t); a.err != nil || a.status != http.StatusOK {
		t.Fatalf("fresh first AirlockValues = %+v", a)
	}
	if seen := v.stand.Requests()[before:]; len(seen) != 1 || seen[0].Header.Get("Authorization") != "Bearer loader-held-value" {
		t.Fatalf("first fresh airlock call did not carry the actual stored value: %+v", seen)
	}
	v.finishJudge(t, i, o.judgeDenial, "deny", true, "")
	if a := v.post(t, i, o.denial, false); a.status != http.StatusSeeOther || a.location != decided(o.denial.record) {
		t.Fatalf("fresh denial = %+v", a)
	}
	v.decidedAtHead(t, o.denial, "denied")
	for _, grant := range []string{o.valueGrant, o.airlockGrant} {
		var revision string
		if err := v.conn.QueryRow(t.Context(), `select detail->>'policy_revision' from audit where kind='grant.used' and grant_id=$1 order by id desc limit 1`, grant).Scan(&revision); err != nil || revision != strconv.FormatInt(v.head(t).revision, 10) {
			t.Fatalf("release audit revision=%q (%v), want the exact head", revision, err)
		}
	}
}

// refuseOperations asserts all four age-sensitive production entry points and, when
// identityChanged holds, Create and both denials. Failed loading stays in place throughout.
func (v *loaderValidation) refuseOperations(t *testing.T, i int, o loaderOperations, identityChanged bool, catchups int) {
	t.Helper()
	p := v.processes[i]
	loads := loaderSampleOf(t, p)
	before := v.rows(t)
	if a := v.post(t, i, o.person, true); !a.stale() {
		t.Fatalf("stale/unknown/changed person approval = %+v; want POLICY_STALE", a)
	}
	v.noDecision(t, o.person)
	v.finishJudge(t, i, o.judge, "grant", false, "policy")
	if a := p.release(t, o.valueSession, o.valueGrant); !policyStale(a.Status, a.Code) || a.Values != nil {
		t.Fatalf("stale/unknown/changed Values = %d %s", a.Status, a.Body)
	}
	seen := len(v.stand.Requests())
	a := o.airlock.call(t)
	if !((a.connect.status == http.StatusServiceUnavailable && a.connect.code == "POLICY_STALE") ||
		(a.status == http.StatusServiceUnavailable && a.code == "POLICY_STALE")) {
		t.Fatalf("first unheld AirlockValues = %+v; want POLICY_STALE", a)
	}
	if len(v.stand.Requests()) != seen {
		t.Fatal("stale first AirlockValues reached the upstream service")
	}
	v.requireUnrevoked(t, o.valueGrant, "after refused Values")
	v.requireUnrevoked(t, o.airlockGrant, "after refused AirlockValues")
	if after := v.rows(t); after != before {
		t.Fatalf("age-sensitive refusals changed requests, decisions, grants or releases: before %+v after %+v", before, after)
	}
	create := p.ask(t, v.session(t, i), "LOADER_AUTO", nil)
	deny := v.post(t, i, o.denial, false)
	if identityChanged {
		if !policyStale(create.Status, create.Code) || !deny.stale() {
			t.Fatalf("Create/denial bypassed the complete identity fence: create=%d %s deny=%+v", create.Status, create.Body, deny)
		}
		v.noDecision(t, o.denial)
		v.finishJudge(t, i, o.judgeDenial, "deny", false, "policy")
	} else {
		create.granted(t, "Create's exact-identity age exception")
		if deny.status != http.StatusSeeOther || deny.location != decided(o.denial.record) {
			t.Fatalf("exact-identity denial lost its age exception: %+v", deny)
		}
		v.decidedAtHead(t, o.denial, "denied")
		v.finishJudge(t, i, o.judgeDenial, "deny", true, "")
	}
	after := loaderSampleOf(t, p)
	if after.lists-loads.lists != catchups {
		t.Fatalf("refused operations made %d actual Lists; want %d", after.lists-loads.lists, catchups)
	}
	for key, count := range after.loads {
		want := loads.loads[key]
		if key == "catch_up,failure" {
			want += float64(catchups)
		}
		if count != want {
			t.Fatalf("refused operations outcome %s=%v; want %v from the actual failed Lists", key, count, want)
		}
	}
}

func (v *loaderValidation) recover(t *testing.T, i int, o loaderOperations, env ...string) {
	t.Helper()
	revision := v.head(t).revision
	v.writeTo(t, v.files[i], v.secrets...)
	p := v.restart(t, i, env...)
	v.browser.to(p)
	s := loaderSampleOf(t, p)
	h := v.head(t)
	if s.loads["initial,success"] != 1 || h.revision != revision || h.validatedRevision == nil || *h.validatedRevision != h.revision ||
		h.validatedAt == nil || time.Since(*h.validatedAt) >= 590*time.Second {
		t.Fatalf("exact-identity initial validation did not restore freshness: sample=%+v head=%+v", s, h)
	}
	if a := v.browser.decide(t, o.person.record, true); a.status != http.StatusSeeOther || a.location != decided(o.person.record) {
		t.Fatalf("person approval after exact-identity validation = %+v", a)
	}
	v.decidedAtHead(t, o.person, "granted")
	if a := p.release(t, o.valueSession, o.valueGrant); a.Status != http.StatusOK || a.Values["LOADER_AUTO"] != "loader-auto-value" {
		t.Fatalf("Values after exact-identity recovery = %d %s", a.Status, a.Body)
	}
	judge := v.judgeDecision(t, i)
	v.finishJudge(t, i, judge, "grant", true, "")
	session := v.session(t, i)
	grant := p.ask(t, session, "LOADER_HELD", nil).granted(t, "recovered first AirlockValues grant")
	released := p.release(t, session, grant)
	if released.Status != http.StatusOK {
		t.Fatalf("recovered airlock placeholder = %d %s", released.Status, released.Body)
	}
	seen := len(v.stand.Requests())
	if a := newAirlockCaller(t, airlockProxyAddr(t, p.brokerProcess), v.caFile, released, "LOADER_HELD").call(t); a.err != nil || a.status != http.StatusOK {
		t.Fatalf("first AirlockValues after matching validation = %+v", a)
	}
	if len(v.stand.Requests()) != seen+1 {
		t.Fatal("recovered AirlockValues did not reach the real upstream")
	}
	if got := listings(t, p); got != s.lists {
		t.Fatalf("recovered matching operations listed %d times instead of using the shared validation", got-s.lists)
	}
}

func TestTheBrokerFleetUsesOnlyMatchingLoaderValidation(t *testing.T) {
	t.Parallel()
	binary := buildBroker(t)
	t.Run("fresh_shared_observation", func(t *testing.T) {
		t.Parallel()
		v := newLoaderValidation(t, binary)
		period := v.quiet(t)
		var decisions [3]loaderPageDecision
		for i := range decisions {
			decisions[i] = v.pageDecision(t, i)
		}
		v.processes[3].stop(t)
		v.invalid(t, 0, 1, 2)
		v.age(t, 620)
		aged := v.head(t)
		for i, d := range decisions {
			before := loaderSampleOf(t, v.processes[i])
			if a := v.post(t, i, d, true); !a.stale() {
				t.Fatalf("child %d used its fresh local timestamp instead of stale shared validation: %+v", i, a)
			}
			v.noDecision(t, d)
			if got := listings(t, v.processes[i]); got != before.lists {
				t.Fatalf("old known observation caused %d Lists at child %d", got-before.lists, i)
			}
		}
		hints := v.hintCount(t)
		restarted := v.bindChild(t, 3, v.launchChild(t, 3))
		fresh := v.head(t)
		if fresh.revision != aged.revision || fresh.validatedAt == nil || !fresh.validatedAt.After(*aged.validatedAt) || v.hintCount(t) != hints {
			t.Fatalf("unchanged initial validation moved policy/emitted a hint or failed to validate: aged %+v fresh %+v", aged, fresh)
		}
		if s := loaderSampleOf(t, restarted); s.loads["initial,success"] != 1 || s.loads["catch_up,success"] != 1 {
			t.Fatalf("restarted validator did not separate initial and boot catch-up: %+v", s)
		}
		for i, d := range decisions {
			before := listings(t, v.processes[i])
			if a := v.post(t, i, d, true); a.status != http.StatusSeeOther || a.location != decided(d.record) {
				t.Fatalf("matching child %d did not use fresh shared validation: %+v", i, a)
			}
			v.decidedAtHead(t, d, "granted")
			if got := listings(t, v.processes[i]); got != before {
				t.Fatalf("matching child %d listed %d times to use another child's observation", i, got-before)
			}
		}
		v.unchangedPeriod(t, period)
	})
	t.Run("stale_and_unknown", func(t *testing.T) {
		t.Parallel()
		for _, row := range []string{"stale", "unknown"} {
			t.Run(row, func(t *testing.T) {
				v := newLoaderValidation(t, binary)
				period := v.quiet(t)
				fresh := v.operations(t, 0, true)
				v.age(t, 580)
				before := listings(t, v.processes[0])
				v.freshOperations(t, 0, fresh)
				if got := listings(t, v.processes[0]); got != before {
					t.Fatal("fresh exact-identity operations unnecessarily listed")
				}
				v.age(t, 0)
				o := v.operations(t, 0, true)
				v.invalid(t, 0, 1, 2, 3)
				if row == "stale" {
					v.age(t, 620)
				} else {
					v.exec(t, `update policy_head set validated_revision=null, validated_at=null`)
					for _, p := range v.processes {
						if age := gauge(t, p, "broker_policy_age_seconds"); !math.IsNaN(age) {
							t.Fatalf("unknown observation exported age %v, want NaN", age)
						}
					}
				}
				head := v.state(t)
				catchups := 0
				if row == "unknown" {
					catchups = 4
				}
				v.refuseOperations(t, 0, o, false, catchups)
				v.unchangedState(t, head)
				v.recover(t, 0, o)
				v.unchangedPeriod(t, period)
			})
		}
	})
	t.Run("partial_read_change", func(t *testing.T) {
		t.Parallel()
		v := newLoaderValidation(t, binary)
		period := v.quiet(t)
		o := v.operations(t, 0, true)
		old := v.head(t)
		p := v.processes[1]
		session := v.session(t, 1)
		loaderSignal(t, v.processes[0], syscall.SIGSTOP)
		v.secrets[len(v.secrets)-1].tags = map[string]string{policy.TagMaxGrant: "1h"}
		v.writeAll(t, v.secrets)
		loaderReread(t, p, session, "LOADER_OTHER")
		moved := v.head(t)
		if moved.revision <= old.revision || moved.validatedRevision != nil && *moved.validatedRevision == moved.revision {
			t.Fatalf("partial reread did not produce unknown matching freshness: old %+v moved %+v", old, moved)
		}
		v.invalid(t, 0, 1, 2, 3)
		loaderSignal(t, v.processes[0], syscall.SIGCONT)
		stable := v.state(t)
		v.refuseOperations(t, 0, o, true, 7)
		v.unchangedState(t, stable)
		v.recover(t, 0, o)
		v.unchangedPeriod(t, period)
	})
	for _, row := range []string{"higher_generation_and_file", "configuration_change"} {
		t.Run(row, func(t *testing.T) {
			t.Parallel()
			v := newLoaderValidation(t, binary)
			period := v.quiet(t)
			o := v.operations(t, 0, true)
			old := adopted(t, v.processes[0], v.head(t).revision)
			file := profilesFile(t, heldProfiles(1))
			env := []string{"BROKER_PROFILES_FILE=" + file}
			if row == "configuration_change" {
				env = append(env, "BROKER_GITHUB_APP_FIELD=off")
			}
			oldDescriptor := descriptorFile(t, binary, loaderSettings(t, v.fleet, nil))
			newValues := loaderSettings(t, v.fleet, env)
			newDescriptor := descriptorFile(t, binary, newValues)
			secrets := make([]memory.Secret, len(v.secrets))
			for i, secret := range v.secrets {
				secrets[i] = policytest.Secret(secret.name, secret.owner, secret.tier, secret.value)
				maps.Copy(secrets[i].Tags, secret.tags)
			}
			if code, stdout, stderr := runBinary(t, binary, nil, "profiles", "check", file, "--against", v.profiles,
				"--secrets-json", gcloudList(t, secrets), "--config", newDescriptor, "--against-config", oldDescriptor); code != 0 || stderr != "" || strings.Contains(stdout, "UNKNOWN") {
				t.Fatalf("source-owned profile/config activation comparison = %d %q %q", code, stdout, stderr)
			}
			launched := time.Now()
			current := v.restart(t, 3, env...)
			head := v.head(t)
			line := adopted(t, current, head.revision)
			_, descriptor := describe(t, binary, newValues)
			if line.ProfileGeneration != "1" || line.ProfileFileDigest == old.ProfileFileDigest ||
				line.ConfigurationDigest != descriptor.Digest || line.DescriptorVersion != descriptor.Version ||
				head.validatedAt == nil || head.validatedAt.Before(launched) {
				t.Fatalf("new process did not validate its exact source-owned identity: old %+v new %+v head %+v", old, line, head)
			}
			if (row == "configuration_change") != (line.ConfigurationDigest != old.ConfigurationDigest) {
				t.Fatalf("configuration-change fixture did not isolate the intended configuration difference: old %+v new %+v", old, line)
			}
			v.invalid(t, 0, 1, 2, 3)
			stable := v.state(t)
			v.refuseOperations(t, 0, o, true, 0)
			v.unchangedState(t, stable)
			v.recover(t, 0, o, env...)
			v.unchangedPeriod(t, period)
		})
	}
	t.Run("create_and_denial", func(t *testing.T) {
		t.Parallel()
		v := newLoaderValidation(t, binary)
		period := v.quiet(t)
		o := v.operations(t, 0, true)
		v.invalid(t, 0, 1, 2, 3)
		v.age(t, 620)
		before := loaderSampleOf(t, v.processes[0])
		stable := v.state(t)
		v.refuseOperations(t, 0, o, false, 0)
		if after := loaderSampleOf(t, v.processes[0]); after.lists != before.lists || !reflect.DeepEqual(after.loads, before.loads) {
			t.Fatalf("exact-identity age exceptions or known-stale refusals listed: before %+v after %+v", before, after)
		}
		v.unchangedState(t, stable)
		v.recover(t, 0, o)
		v.unchangedPeriod(t, period)
	})
	t.Run("denial_scope_mismatch", func(t *testing.T) {
		t.Parallel()
		v := newLoaderValidation(t, binary)
		period := v.quiet(t)
		d := v.pageDecision(t, 0)
		judge := v.judgeDecision(t, 0)
		oldScope := d.form.Get("scope_digest")
		for i := range v.secrets {
			if v.secrets[i].name == "LOADER_PAGE" || v.secrets[i].name == "LOADER_JUDGE" {
				tags := map[string]string{policy.TagProxy: heldKind}
				maps.Copy(tags, v.secrets[i].tags)
				v.secrets[i].tags = tags
			}
		}
		v.writeAll(t, v.secrets)
		session := v.session(t, 1)
		loaderReread(t, v.processes[1], session, "LOADER_PAGE")
		for _, p := range v.processes {
			adopted(t, p, v.head(t).revision)
		}
		loaderReread(t, v.processes[1], session, "LOADER_JUDGE")
		for _, p := range v.processes {
			adopted(t, p, v.head(t).revision)
		}
		v.browser.to(v.processes[0])
		current := ciphertest.DecisionForm(t, v.browser.Page(t, d.record).Body, d.record)
		if current == nil || current.Get("scope_digest") == oldScope {
			t.Fatal("proxy retag did not change the scope signed by the actual page")
		}
		v.invalid(t, 0, 1, 2, 3)
		before := v.rows(t)
		if a := v.post(t, 0, d, false); a.status != http.StatusSeeOther || !strings.Contains(a.location, d.record+":SCOPE_CHANGED") {
			t.Fatalf("denial from the real pre-retag signed form = %+v, want SCOPE_CHANGED", a)
		}
		v.noDecision(t, d)
		v.finishJudge(t, 0, judge, "deny", false, "scope")
		if after := v.rows(t); after != before {
			t.Fatalf("scope-mismatching denials committed a decision: before %+v after %+v", before, after)
		}
		// The newly signed scope may be denied even with unknown freshness, so the
		// previous refusal is a scope comparison, not the age check or a forged MAC.
		d.form = current
		if a := v.post(t, 0, d, false); a.status != http.StatusSeeOther || a.location != decided(d.record) {
			t.Fatalf("denial of the current signed scope = %+v", a)
		}
		v.decidedAtHead(t, d, "denied")
		v.unchangedPeriod(t, period)
	})
	t.Run("delayed_load_stale", func(t *testing.T) {
		t.Parallel()
		v := newLoaderValidation(t, binary)
		period := v.quiet(t)
		o := v.operations(t, 0, false)
		v.processes[3].stop(t)
		v.invalid(t, 0, 1, 2)
		holder := v.headLock(t)
		launched := time.Now().UTC()
		child := v.launchChild(t, 3)
		waiters := storetest.AwaitLockWaiters(t, v.conn, holder, 1)
		observed := time.Now().UTC()
		for _, pid := range waiters {
			var query string
			if err := v.conn.QueryRow(t.Context(), `select query from pg_stat_activity where pid=$1`, int32(pid)).Scan(&query); err != nil || !strings.Contains(query, "policy_head") {
				t.Fatalf("guarded-completion waiter backend %d query=%q (%v)", pid, query, err)
			}
		}
		v.invalid(t, 3)
		loaderWaitUntil(t, observed.Add(60*time.Second))
		released := time.Now().UTC()
		if err := holder.Rollback(t.Context()); err != nil {
			t.Fatal(err)
		}
		p := v.bindChild(t, 3, child)
		completed := time.Now().UTC()
		h := v.head(t)
		if h.validatedAt == nil || h.validatedAt.Before(launched) || h.validatedAt.After(observed) || completed.Before(released) {
			t.Fatalf("delayed full load used completion instead of listing start: launched=%s waiter=%s release=%s completion=%s head=%+v", launched, observed, released, completed, h)
		}
		s := loaderSampleOf(t, p)
		if s.loads["initial,success"] != 1 || s.loads["catch_up,failure"] != 1 || s.loads["catch_up,success"] != 0 {
			t.Fatalf("boot catch-up overwrote the delayed initial observation: %+v", s)
		}
		stored := *h.validatedAt
		shift := 620*time.Second - time.Since(stored)
		v.exec(t, `update policy_head set validated_at=validated_at-make_interval(secs=>$1)`, shift.Seconds())
		aged := v.head(t)
		now := time.Now().UTC()
		completionAge := now.Sub(released) + shift
		if time.Since(*aged.validatedAt) <= 610*time.Second || completionAge >= 590*time.Second {
			t.Fatalf("listing-start/completion age margins overlap: stored=%s release=%s aged=%s start_age=%s release_age=%s", stored, released, aged.validatedAt, time.Since(*aged.validatedAt), completionAge)
		}
		t.Logf("delayed load: launch=%s waiter=%s release=%s listening=%s stored_start=%s aged=%s listing_age=%s completion_age=%s", launched, observed, released, completed, stored, aged.validatedAt, now.Sub(*aged.validatedAt), completionAge)
		o.judge = v.judgeDecision(t, 0)
		o.judgeDenial = v.judgeDecision(t, 0)
		stable := v.state(t)
		v.refuseOperations(t, 0, o, false, 0)
		v.unchangedState(t, stable)
		v.recover(t, 0, o)
		v.unchangedPeriod(t, period)
	})
}
