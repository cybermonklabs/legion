package cistore

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
)

// openAggregateStore opens a store on the package's NATS server with aggregate (WithAggregateChecks,
// as ParseAggregateChecks reads the value) and a fake clock standing at loopStart, whose passes are
// counted, so a row runs the loop at cmd/listener's debounce and tick by moving the fake
// (RunSummaryLoopTo).
func openAggregateStore(t *testing.T, aggregate string) (*Store, *clocktest.Fake, *SummaryPasses) {
	t.Helper()
	checks, err := ParseAggregateChecks(aggregate)
	if err != nil {
		t.Fatalf("read the aggregate checks %q: %v", aggregate, err)
	}
	conn, cleanup := connectNATS(t)
	t.Cleanup(cleanup)
	fake := clocktest.New(loopStart)
	passes := &SummaryPasses{}
	return openStore(t, conn, WithClock(fake), WithSummaryObserver(passes), WithAggregateChecks(checks)), fake, passes
}

// A head of a repository that names an aggregate check (ENVOY_CI_AGGREGATE_CHECKS) settles only
// once that check run is in its record and finished, though every check it holds finished before.
// The head's build finishes as the loop starts, at cmd/listener's debounce and tick on a fake
// clock: past its debounce, and past the minute a repository with no aggregate check waits, the
// loop publishes nothing and arms no pass before the head has had no event for heldAfter; there
// it names the head in its held line, the aggregate check it waits for among the line's fields,
// and publishes nothing. The aggregate check then finishes, and the head settles once the debounce
// has passed after it, not a minute: published nothing up to the instant before, and once at it,
// naming both runs.
func TestASettlementWaitsForTheAggregateCheck(t *testing.T) {
	store, fake, passes := openAggregateStore(t, "example-org/example-repo=ci-ok")
	pub, logs := &recPub{}, &logtest.Buffer{}
	h := head{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"}
	if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "830", "https://example.test/830", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the build: %v", err)
	}
	waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)
	heldAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+heldAfter.Milliseconds())

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.NewWithWriter("test", logs))
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))

	RunSummaryLoopTo(t, fake, passes, heldAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements without its aggregate check, want none", got)
	}
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(heldAt) {
		t.Fatalf("the loop's timer is armed at %v with the fake at %s, want its one pass at the held line, %s: a ready head without its aggregate check waits as one not ready does",
			armed, fake.Now().Format(time.RFC3339Nano), heldAt.Format(time.RFC3339Nano))
	}
	RunSummaryLoopAt(t, fake, passes, heldAt, "the loop's pass at the head's held line")
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements at its held line, want none", got)
	}
	held := strings.TrimSpace(logs.Lines(`"msg":"checks held a head"`))
	if strings.Count(held, "\n") != 0 || !strings.Contains(held, `"aggregate_check":"ci-ok"`) || !strings.Contains(held, `"every_check_finished":true`) {
		t.Fatalf("the held lines are %q, want one naming the aggregate check ci-ok:\n%s", held, logs.String())
	}

	finished := fake.Now()
	if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "ci-ok", "831", "https://example.test/831", "completed", "success", "2026-09-07T03:10:00Z"); err != nil {
		t.Fatalf("record the aggregate check: %v", err)
	}
	waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 2)
	fake.AwaitArmedAt(t, "the loop's wake for the aggregate check", finished.Add(loopTick))
	dueAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+loopDebounce.Milliseconds())
	RunSummaryLoopTo(t, fake, passes, dueAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements before its debounce after the aggregate check ran out at %s, want none", got, dueAt.Format(time.RFC3339Nano))
	}
	RunSummaryLoopAt(t, fake, passes, dueAt, "the loop's pass at the debounce after the aggregate check")
	if got := pub.count(); got != 1 {
		t.Fatalf("the head published %d settlements at the debounce after its aggregate check, want 1", got)
	}
	var sum Summary
	if err := json.Unmarshal([]byte(pub.last().Payload), &sum); err != nil {
		t.Fatalf("decode the settlement: %v", err)
	}
	assertCheckRuns(t, sum.CheckRuns, map[string]uint64{"build": 830, "ci-ok": 831})
}

// A head of a repository that names no aggregate check, under a listener that names one for
// another repository, settles only once it has had no event for a minute (noAggregateQuiet), and a
// later event starts the minute again. The head's build finishes as the loop starts, at
// cmd/listener's debounce and tick on a fake clock: up to the instant before the minute ends,
// past the debounce, the loop publishes nothing, and its one pass armed is at the minute's end.
// Half a minute in, a lint run finishes: the minute's end passes with nothing published, the head
// publishing nothing up to the instant before a minute after the lint run, and once at it.
func TestASettlementWithoutAnAggregateCheckWaits60Seconds(t *testing.T) {
	store, fake, passes := openAggregateStore(t, "example-org/another-repo=ci-ok")
	pub := &recPub{}
	h := head{owner: "example-org", repo: "example-repo", number: "42", sha: "abcdef1234567890abcdef1234567890abcdef12"}
	if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "840", "https://example.test/840", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the build: %v", err)
	}
	waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)
	quietAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+noAggregateQuiet.Milliseconds())
	if want := loopStart.Add(60 * time.Second); !quietAt.Equal(want) {
		t.Fatalf("the build's minute ends at %s, want %s", quietAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))

	RunSummaryLoopTo(t, fake, passes, quietAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements before a minute with no event, want none", got)
	}
	if armed := fake.Armed(); len(armed) != 1 || !armed[0].Equal(quietAt) {
		t.Fatalf("the loop's timer is armed at %v with the fake at %s, want its one pass at the minute's end, %s",
			armed, fake.Now().Format(time.RFC3339Nano), quietAt.Format(time.RFC3339Nano))
	}

	// The fake moves to half a minute in, short of the one timer armed, so no pass runs.
	lintAt := loopStart.Add(30 * time.Second)
	fake.Set(lintAt)
	if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "lint", "841", "https://example.test/841", "completed", "success", "2026-09-07T03:00:30Z"); err != nil {
		t.Fatalf("record the lint run: %v", err)
	}
	waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 2)
	fake.AwaitArmedAt(t, "the loop's wake for the lint run", lintAt.Add(loopTick))
	againAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+noAggregateQuiet.Milliseconds())
	if want := lintAt.Add(60 * time.Second); !againAt.Equal(want) {
		t.Fatalf("the lint run's minute ends at %s, want %s", againAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}
	RunSummaryLoopTo(t, fake, passes, againAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements before a minute after its lint run, want none", got)
	}
	RunSummaryLoopAt(t, fake, passes, againAt, "the loop's pass a minute after the lint run")
	if got := pub.count(); got != 1 {
		t.Fatalf("the head published %d settlements a minute after its last event, want 1", got)
	}
}

// ENVOY_CI_AGGREGATE_CHECKS unset: the listener opens its store with the setting as
// ParseAggregateChecks reads the empty value (WithAggregateChecks), and that store settles a head
// on the debounce, as before the setting, not after noAggregateQuiet's minute. The head's build
// finishes as the loop starts, at cmd/listener's debounce and tick on a fake clock: the loop
// publishes nothing up to the instant before the debounce ends, and once at it.
func TestAnUnsetAggregateChecksSettingSettlesOnTheDebounce(t *testing.T) {
	store, fake, passes := openAggregateStore(t, "")
	pub := &recPub{}
	h := head{owner: "example-org", repo: "example-repo", number: "43", sha: "bcdef1234567890abcdef1234567890abcdef123"}
	if err := recordCheck(store, h.owner, h.repo, h.number, h.sha, "build", "850", "https://example.test/850", "completed", "success", "2026-09-07T03:00:00Z"); err != nil {
		t.Fatalf("record the build: %v", err)
	}
	waitCacheChecks(t, store, h.owner, h.repo, h.number, h.sha, 1)
	quietAt := gridInstant(loopStart, loopTick, getState(t, store, h.owner, h.repo, h.number, h.sha).LastEventAt+loopDebounce.Milliseconds())
	if want := loopStart.Add(loopDebounce); !quietAt.Equal(want) {
		t.Fatalf("the build's debounce ends at %s, want %s", quietAt.Format(time.RFC3339Nano), want.Format(time.RFC3339Nano))
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	StartSummaryLoop(ctx, store, pub, loopDebounce, loopTick, metrics.New().NewGauge("held", ""), logging.New("test"))
	fake.AwaitArmedAt(t, "the loop's first pass", loopStart.Add(loopTick))

	RunSummaryLoopTo(t, fake, passes, quietAt.Add(-time.Nanosecond))
	if got := pub.count(); got != 0 {
		t.Fatalf("the head published %d settlements before its debounce ended, want none", got)
	}
	RunSummaryLoopAt(t, fake, passes, quietAt, "the loop's pass at the debounce's end")
	if got := pub.count(); got != 1 {
		t.Fatalf("the head published %d settlements once its debounce ended, want 1: an unset ENVOY_CI_AGGREGATE_CHECKS keeps the debounce", got)
	}
}

// A head of a repository that names an aggregate check, whose every other check finished and whose
// aggregate check run is not in its record, waits on an end a read of GitHub mends: that run's
// webhook may be lost. Held past heldBound, it asks Dispatch to read its head, as a head holding a
// running check does, so the hold ends once the run is read rather than never.
func TestAHeadWaitingOnItsAggregateCheckAsksDispatchToReadIt(t *testing.T) {
	checks, err := ParseAggregateChecks("example-org/example-repo=ci-ok")
	if err != nil {
		t.Fatalf("read the aggregate checks: %v", err)
	}
	r := newHeldRig(t, WithAggregateChecks(checks))
	h := head{"example-org", "example-repo", "54", "5e1d000000000000000000000000000000000054"}
	r.record(h.check("build", 9701, "completed", "success", "2026-11-30T01:01:00Z"))
	st := cachedAsStored(t, r.store, h)
	r.wantMarkedAndAsked(h, st.LastEventAt+heldBound.Milliseconds()+time.Minute.Milliseconds())
	r.wantHeldLines(1, "a head waiting on its aggregate check")
	if got := r.pub.count(); got != 0 {
		t.Fatalf("a head waiting on its aggregate check published %d settlements, want none", got)
	}
}
