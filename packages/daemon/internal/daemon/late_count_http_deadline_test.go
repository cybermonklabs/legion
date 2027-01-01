package daemon

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestDeliveredEndRecoveryCountsTheLastIssueAfterThreeHTTPTimeouts(t *testing.T) {
	t.Parallel()
	fixtures := [...]struct {
		id, model string
		calls     uint64
	}{
		{"405d47c9-89ee-55be-8799-b8af898d4e20", "fixture/slow-one", 7},
		{"505d47c9-89ee-55be-8799-b8af898d4e20", "fixture/slow-two", 5},
		{"605d47c9-89ee-55be-8799-b8af898d4e20", "fixture/slow-three", 9},
		{"705d47c9-89ee-55be-8799-b8af898d4e20", "fixture/healthy", 3},
	}
	stepPath := func(issue string) string { return "/api/v1/issues/" + issue + "/steps" }
	var outage atomic.Bool
	var healthyReads atomic.Int64
	var healthyPath string
	heldReads := make(map[string]chan deliveredEndHTTPRead)
	r := deliveredRecoveryRig(t, len(fixtures)+1, func(_ http.ResponseWriter, req *http.Request) bool {
		if !outage.Load() || req.Method != http.MethodGet || req.Header.Get(dispatch.DaemonContractHeader) == "" ||
			!strings.HasPrefix(req.Header.Get("Authorization"), "DPoP ") || req.Header.Get("DPoP") == "" {
			return false
		}
		if req.URL.Path == healthyPath {
			healthyReads.Add(1)
			return false
		}
		entered := heldReads[req.URL.Path]
		if entered == nil {
			return false
		}
		started := time.Now()
		canceled := make(chan time.Duration, 1)
		ctx := req.Context()
		select {
		case entered <- deliveredEndHTTPRead{ctx: ctx, started: started, canceled: canceled}:
		default:
		}
		<-ctx.Done()
		canceled <- time.Since(started)
		return true
	})

	var counts [len(fixtures)]deliveredRecoveryCount
	for i, fixture := range fixtures {
		counts[i] = seedDeliveredRecoveryCount(t, r, r.issues[i].key, fixture.id, fixture.model, fixture.calls)
	}
	slow, healthy := counts[:3], counts[3]
	healthyPath = stepPath(healthy.Issue)
	for _, count := range slow {
		heldReads[stepPath(count.Issue)] = make(chan deliveredEndHTTPRead, 1)
	}
	legacy, err := store.ReadOnly(t.Context(), r.st.Pool(), "read the legacy counts in startup order", func(ctx context.Context, tx pgx.Tx) ([]record.LateCount, error) {
		return record.NewStore().LegacyLateCounts(ctx, tx, r.cfg.Project)
	})
	if err != nil || len(legacy) != len(counts) {
		t.Fatalf("read %d legacy counts, want %d: %v", len(legacy), len(counts), err)
	}
	const generation = 2
	for i, count := range counts {
		if row := legacy[i]; row.Issue != count.Issue || row.Record.ID != count.Record.ID || row.Record.Agent != count.Record.Agent ||
			!slices.Equal(row.Awaits, []record.AwaitedEnd{{Span: 0, Generation: generation}}) {
			t.Fatalf("legacy row %d = %+v, want %s step %s awaiting its launch %d", i, row, count.Issue, count.Record.ID, generation)
		}
		requireUnknownDeliveredEnd(t, r, count)
		launch := eventProgressLaunches(r, claim.Token(count.Record.Agent), generation).At(generation)
		wantFinal := []shimwire.ModelCount{{Model: count.model, Calls: 2 + fixtures[i].calls}}
		if launch == nil || launch.Final == nil || !launch.Final.At.Equal(count.endedAt) || launch.Final.Totals.Read != 2 ||
			!slices.Equal(launch.Final.Totals.Counts, wantFinal) {
			t.Fatalf("%s step %s launch %d has %+v, want terminal read 2 at the original end with %v", count.Issue, count.Record.ID, generation, launch, wantFinal)
		}
	}
	for _, count := range counts {
		r.heldOutbox.hold(count.Issue, record.OutboxKindStepRecord)
	}

	r.restartWith(func() { outage.Store(true) })
	deadline := time.Now().Add(testwait.Bounded(t, 35*time.Second, 5*time.Second))
	entered := func(count deliveredRecoveryCount) deliveredEndHTTPRead {
		path := stepPath(count.Issue)
		return testwait.ReceiveWithin(t, time.Until(deadline), "authenticated GET "+path, "startup must read the issue's delivered end", heldReads[path])
	}
	first := entered(slow[0])
	control := &eventProgressRequest{}
	event, applied := eventProgressTitle(r, r.issues[len(fixtures)].key, "An independent issue changes during a held step read")
	waitEventProgress(r, control, first.ctx, event)
	requireEventProgressApply(t, applied)

	for i, count := range slow {
		read := first
		if i != 0 {
			read = entered(count)
		}
		path := stepPath(count.Issue)
		elapsed := testwait.ReceiveWithin(t, time.Until(deadline), "client cancellation of GET "+path, "the proxy holds every response for this issue", read.canceled)
		if err := read.ctx.Err(); !errors.Is(err, context.Canceled) {
			t.Fatalf("GET %s ended with %v after %s, want client cancellation", path, err, elapsed)
		}
		t.Logf("authenticated GET %s arrived at %s and was canceled %s later without a response",
			path, read.started.UTC().Format(time.RFC3339Nano), elapsed.Round(time.Millisecond))
	}
	if _, err := observeEventProgress(r, control, first.ctx, event); !errors.Is(err, context.Canceled) {
		t.Fatalf("observing the same committed issue event after its held GET ended returned %v, want cancellation", err)
	}

	recovered := testwait.Holds(time.Until(deadline), 20*time.Millisecond, func() bool {
		return len(healthy.amendments(t, r)) != 0 && healthy.pending(t, r) == 0
	})
	for _, count := range slow {
		requireUnknownDeliveredEnd(t, r, count)
	}
	if !recovered || healthyReads.Load() == 0 {
		t.Fatalf("after three canceled step reads, %s received %d authenticated GETs and has %d pending rows and %d amendments for step %s, want a real read, no pending row, and one amendment",
			healthy.Issue, healthyReads.Load(), healthy.pending(t, r), len(healthy.amendments(t, r)), healthy.Record.ID)
	}
	wantCalls := fixtures[len(fixtures)-1].calls
	healthy.requireAmendment(t, r, wantCalls)
	t.Logf("%s recovered step %s through Dispatch and queued one amendment for %d calls", healthy.Issue, healthy.Record.ID, wantCalls)

	r.heldOutbox.releaseKind(healthy.Issue, record.OutboxKindStepRecord)
	want := []stepAnswerRead{{Model: healthy.model, Calls: int64(wantCalls)}}
	testwait.WithinPolling(t, 5*time.Second, 20*time.Millisecond, "Dispatch to store the original step's corrected calls and the outbox to clear", func() bool {
		got := healthy.step(t, r)
		return originalDeliveredHTTPRecord(got, healthy) && got.Answers != nil && slices.Equal(*got.Answers, want) && len(healthy.amendments(t, r)) == 0
	})
	r.heldOutbox.hold(healthy.Issue, record.OutboxKindStepRecord)
	r.restartWith(func() { outage.Store(false) })
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "startup to settle the three previously unreadable ends", func() bool {
		return !slices.ContainsFunc(slow, func(count deliveredRecoveryCount) bool { return count.pending(t, r) != 0 })
	})
	for i, count := range slow {
		count.requireAmendment(t, r, fixtures[i].calls)
	}
	if testwait.Holds(time.Second, 20*time.Millisecond, func() bool {
		return healthy.pending(t, r) != 0 || len(healthy.amendments(t, r)) != 0
	}) {
		t.Fatalf("restarting after publication restored the pending row or queued another amendment for %s step %s", healthy.Issue, healthy.Record.ID)
	}
	got := healthy.step(t, r)
	if !originalDeliveredHTTPRecord(got, healthy) || got.Answers == nil || !slices.Equal(*got.Answers, want) {
		t.Fatalf("Dispatch after replay has %+v, want the original end with %v", got, want)
	}
}

type deliveredEndHTTPRead struct {
	ctx      context.Context
	started  time.Time
	canceled <-chan time.Duration
}

func requireUnknownDeliveredEnd(t *testing.T, r *ownerStepsRig, count deliveredRecoveryCount) {
	t.Helper()
	got := count.step(t, r)
	if pending, amendments := count.pending(t, r), count.amendments(t, r); pending != 1 || len(amendments) != 0 ||
		!originalDeliveredHTTPRecord(got, count) || got.Answers != nil {
		t.Fatalf("%s step %s has %d pending rows, %d amendments, and Dispatch step %+v, want the exact original end with unknown calls and one pending row",
			count.Issue, count.Record.ID, pending, len(amendments), got)
	}
}

func originalDeliveredHTTPRecord(got stepRecordRead, count deliveredRecoveryCount) bool {
	return got.ID == count.Record.ID && got.Agent == count.Record.Agent && got.Generation == count.Record.Generation &&
		got.Task == count.Record.Task && got.Step == count.Record.Step && got.Kind == count.Record.Kind &&
		got.Role == count.Record.Role && got.Type == count.Record.Type &&
		got.StartedAt != nil && got.StartedAt.Equal(count.StartedAt) && got.EndedAt != nil && got.EndedAt.Equal(count.endedAt)
}
