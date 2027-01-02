package daemon

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

var liveFinalLaunch = record.LaunchKey{Claim: totalsPlanner, Generation: 2}

func TestAFactMarksALiveLaunchWhoseFinalTotalsAreOnTheWay(t *testing.T) {
	t.Parallel()
	t.Run("a read refused as the harness exited marks the launch", func(t *testing.T) {
		refused := func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		}
		walk := newTotalsWalk(t, refused)
		walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})()
		reads, pending := walk.readFactTotals()
		if _, _, ok := readOf(reads, totalsPlanner); ok {
			t.Fatalf("the refused read gave totals %+v, want none", reads)
		}
		if !pending[liveFinalLaunch] {
			t.Fatalf("the refused-exited read did not mark the live launch's final totals on the way: %+v", pending)
		}
	})
	t.Run("a live launch's held final is marked when the bound ends", func(t *testing.T) {
		refused := func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		}
		walk := newTotalsWalk(t, refused)
		end := walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})
		t.Cleanup(end)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.readFactTotals()
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the wait for the held final", walk.waits())
		if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatal("the fact armed no bound while waiting for the final")
		}
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact after its bound ended", done)
		machine, ok := walk.sup.supervisedMachine(totalsPlanner)
		if !ok || machine.View().Locator == nil {
			t.Fatal("the planner no longer records the launch as live")
		}
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the live launch with a held final was not marked pending: %+v", got.pending)
		}
	})
	t.Run("a gone launch with a write begun before the read is marked at the bound", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		walk.sup.streamPassed = func() <-chan struct{} { return make(chan struct{}) }
		end := walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})
		t.Cleanup(end)
		done := make(chan workflow.FactPendingFinals, 1)
		go func() {
			_, pending := walk.readFactTotals()
			done <- pending
		}()
		testwait.Receive(t, "the wait for the held final", walk.waits())
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		pending := testwait.Receive(t, "the fact after its bound ended", done)
		if !pending[liveFinalLaunch] {
			t.Fatalf("the gone launch with a begun final was not marked pending: %+v", pending)
		}
	})
	t.Run("a connected launch whose final write began before the read is marked too", func(t *testing.T) {
		readStarted := make(chan struct{})
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			close(readStarted)
			return runtime.LaunchTotals{Generation: 2}, nil
		})
		walk.keepSamples()
		end := walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})
		t.Cleanup(end)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.readFactTotals()
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the wait for the launch's begun final", walk.waits())
		testwait.Receive(t, "the connected worker's model totals read to start", readStarted)
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want one", fired)
		}
		got := testwait.Receive(t, "the fact after its bound ended", done)
		if _, _, ok := readOf(got.reads, totalsPlanner); !ok {
			t.Fatalf("the live read gave no totals: %+v", got.reads)
		}
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("the connected launch's begun final was not marked pending: %+v", got.pending)
		}
	})
	t.Run("a launch with no connection the pump passed is marked", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		asked, passed := make(chan struct{}), make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} { close(asked); return passed }
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.readFactTotals()
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the fact's ask for the stream's mark", asked)
		end := walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})
		close(passed)
		testwait.Receive(t, "the fact's wait for the final totals", walk.waits())
		end()
		got := testwait.Receive(t, "the fact's read once the final totals were kept", done)
		if !got.pending[liveFinalLaunch] {
			t.Fatalf("a gone connection the pump passed did not mark the live launch's final totals on the way: %+v", got.pending)
		}
	})
	t.Run("a read that times out at its bound marks nothing", func(t *testing.T) {
		started := make(chan struct{})
		blocked := func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(started)
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		}
		walk := newTotalsWalk(t, blocked)
		type result struct {
			reads   workflow.FactReads
			pending workflow.FactPendingFinals
		}
		done := make(chan result, 1)
		go func() {
			reads, pending := walk.readFactTotals()
			done <- result{reads, pending}
		}()
		testwait.Receive(t, "the planner's read to start", started)
		if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatalf("%d bounds armed while the read waits, want one", readBoundsArmed(walk.clock))
		}
		walk.clock.advance(streamDrainBound)
		walk.clock.fire(streamDrainBound)
		got := testwait.Receive(t, "the fact's read after its bound fired", done)
		if len(got.pending) != 0 {
			t.Fatalf("a read that ran out its bound marked %+v on the way, want nothing: a timeout does not prove the harness exited", got.pending)
		}
	})
}

func TestAsyncSamplerKeepsAFinalFoundAfterTheDisconnect(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		kept bool
	}{
		{name: "the final is still being written"},
		{name: "the final was kept before the stream passed", kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			walk := newTotalsWalk(t, nil)
			walk.sup.ctx = t.Context()
			asked, passed := make(chan struct{}), make(chan struct{})
			walk.sup.streamPassed = func() <-chan struct{} { close(asked); return passed }
			completed := make(chan workflow.FactReads, 1)
			walk.w.totalsRead = func(_ []claim.Token, reads workflow.FactReads) { completed <- reads }
			sample := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
				return []claim.Token{totalsPlanner}, nil
			})
			if sample == nil {
				t.Fatal("the async sampler was not admitted")
			}
			if _, pending := sample.Snapshot(); pending[liveFinalLaunch] {
				t.Fatal("the collector inferred a final before the worker stream passed")
			}
			notified := make(chan *record.LaunchRead, 1)
			sample.AfterRead(liveFinalLaunch, func(_ context.Context, read *record.LaunchRead) { notified <- read })
			testwait.Receive(t, "the sampler to wait for the disconnected stream", asked)
			end := sync.OnceFunc(walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{}))
			t.Cleanup(end)
			if tc.kept {
				end()
				close(passed)
			} else {
				close(passed)
				testwait.Receive(t, "the sampler to locate the final in progress", walk.waits())
				end()
			}
			if reads := testwait.Receive(t, "the collector's underlying read to finish", completed); len(reads) != 0 {
				t.Fatalf("the disconnected worker gave nonfinal totals: %+v", reads)
			}
			if !testwait.Holds(5*time.Second, 20*time.Millisecond, func() bool {
				_, pending := sample.Snapshot()
				return pending[liveFinalLaunch]
			}) {
				t.Fatal("the async sampler lost the final the worker stream proved was in progress")
			}
			if read := testwait.Receive(t, "the ended step's deferred final notification", notified); read != nil {
				t.Fatalf("the collector gave a nonfinal read to a step that awaited a final: %+v", read)
			}
		})
	}
}

func TestAnIssueCanObserveModelTotalsWhileAnotherDiscoversItsAgents(t *testing.T) {
	t.Parallel()
	stable := time.Now()
	read := make(chan struct{}, 1)
	walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
		read <- struct{}{}
		return runtime.LaunchTotals{Generation: liveFinalLaunch.Generation, StableSince: stable, ObservedAt: time.Now()},
			&stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
	})
	walk.sup.ctx = t.Context()
	entered, release := make(chan struct{}), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	held := walk.w.collectFactTotals("LEGION-208", func(ctx context.Context) ([]claim.Token, error) {
		close(entered)
		select {
		case <-release:
		case <-ctx.Done():
		}
		return nil, nil
	})
	if held == nil {
		t.Fatal("the first issue's discovery was not admitted")
	}
	testwait.Receive(t, "the first issue to begin discovery", entered)
	other := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
		return []claim.Token{totalsPlanner}, nil
	})
	if other == nil {
		t.Fatal("the second issue's model totals were discarded while unrelated discovery was in progress")
	}
	got := make(chan *record.LaunchRead, 1)
	other.AfterRead(liveFinalLaunch, func(_ context.Context, read *record.LaunchRead) { got <- read })
	testwait.Receive(t, "the second issue's worker to answer", read)
	if observed := testwait.Receive(t, "the second issue's final notification", got); observed != nil {
		t.Fatalf("the ended worker returned nonfinal totals %+v", observed)
	}
	walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})()
}

func TestPendingTotalsReplyCoversBothWaitingFacts(t *testing.T) {
	t.Parallel()
	stable := time.Now()
	requested, release := make(chan struct{}, 2), make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unblock)
	walk := newTotalsWalk(t, func(ctx context.Context) (runtime.LaunchTotals, error) {
		requested <- struct{}{}
		select {
		case <-release:
		case <-ctx.Done():
			return runtime.LaunchTotals{}, context.Cause(ctx)
		}
		return runtime.LaunchTotals{Generation: liveFinalLaunch.Generation, StableSince: stable, ObservedAt: time.Now()},
			&stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
	})
	walk.sup.ctx = t.Context()
	joined := make(chan claim.Token, 1)
	walk.w.modelTotalsJoined = func(token claim.Token) { joined <- token }
	discover := func(context.Context) ([]claim.Token, error) { return []claim.Token{totalsPlanner}, nil }
	first := walk.w.collectFactTotals("LEGION-209", discover)
	if first == nil {
		t.Fatal("the first fact received no sampling handle")
	}
	testwait.Receive(t, "the first fact to request totals", requested)
	second := walk.w.collectFactTotals("LEGION-209", discover)
	if second == nil {
		t.Fatal("the second fact received no sampling handle")
	}
	if token := testwait.Receive(t, "the second fact to join the pending request", joined); token != totalsPlanner {
		t.Fatalf("the second fact joined %s, want %s", token, totalsPlanner)
	}
	results := make(chan *record.LaunchRead, 2)
	for _, fact := range []*workflow.FactTotals{first, second} {
		fact.AfterRead(liveFinalLaunch, func(_ context.Context, read *record.LaunchRead) { results <- read })
	}
	unblock()
	for range 2 {
		if read := testwait.Receive(t, "each fact to receive the final notification", results); read != nil {
			t.Fatalf("the ended worker gave a nonfinal read %+v", read)
		}
	}
	select {
	case <-requested:
		t.Fatal("joining the held request sent a duplicate request")
	default:
	}
	walk.sup.finals.begin(liveFinalLaunch, record.LaunchRead{})()
}

func TestJoiningModelTotalsRetriesAfterTheFirstCallersBoundEnds(t *testing.T) {
	t.Parallel()
	for _, ownerCause := range []error{errTotalsBound, context.Canceled} {
		t.Run(ownerCause.Error(), func(t *testing.T) {
			owner, cancelOwner := context.WithCancelCause(t.Context())
			t.Cleanup(func() { cancelOwner(nil) })
			stable := time.Now()
			requested := make(chan struct{}, 2)
			walk := newTotalsWalk(t, func(ctx context.Context) (runtime.LaunchTotals, error) {
				requested <- struct{}{}
				if ctx == owner {
					<-ctx.Done()
					return runtime.LaunchTotals{}, context.Cause(ctx)
				}
				return runtime.LaunchTotals{Generation: liveFinalLaunch.Generation, StableSince: stable, ObservedAt: time.Now(),
					Totals: shimwire.Totals{Read: 2}}, nil
			})
			conn, ok := walk.sup.deps.Conns.Conn(totalsPlanner)
			if !ok {
				t.Fatal("the original launch has no connection")
			}
			joined := make(chan claim.Token, 1)
			walk.w.modelTotalsJoined = func(token claim.Token) { joined <- token }
			first, second := make(chan modelTotalsObservation, 1), make(chan modelTotalsObservation, 1)
			go func() {
				result, _ := walk.w.readSharedModelTotals(owner, walk.w.readClock(), totalsPlanner, conn, stable)
				first <- result
			}()
			testwait.Receive(t, "the first request to start", requested)
			boundary := time.Now()
			go func() {
				result, _ := walk.w.readSharedModelTotals(t.Context(), walk.w.readClock(), totalsPlanner, conn, boundary)
				second <- result
			}()
			if token := testwait.Receive(t, "the second caller to join the first request", joined); token != totalsPlanner {
				t.Fatalf("the second caller joined %s, want %s", token, totalsPlanner)
			}
			cancelOwner(ownerCause)
			if result := testwait.Receive(t, "the first request to end", first); !errors.Is(result.err, ownerCause) {
				t.Fatalf("the first request returned %v, want %v", result.err, ownerCause)
			}
			result := testwait.Receive(t, "the second caller's result after the first bound ends", second)
			if result.err != nil || result.totals.Generation != liveFinalLaunch.Generation ||
				result.totals.Totals.Read != 2 || !result.totals.Covers(boundary) {
				t.Fatalf("the second caller returned %+v, want an exact new reply while its own bound is open", result)
			}
			testwait.Receive(t, "the second caller to issue a fresh request", requested)
		})
	}
}
