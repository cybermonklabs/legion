package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/stream"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

const stepRecordsModelB = "stand-in/model-b"

var plannedRound = api.HandoffCompleteRequest{Summary: "planned"}

var implementedRound = api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}

func TestABootEnablesStreamPasses(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	r.boot()
	sup := r.supervisor()
	if !sup.pumping.Load() {
		t.Fatal("the daemon served without marking its stream pump running")
	}
	select {
	case <-sup.streamPassed():
	case <-time.After(5 * time.Second):
		t.Fatal("the daemon marked its stream pump running, but it did not answer a pass mark within 5 seconds")
	}
}

func TestTheReasonOfAReadThatGaveNoTotals(t *testing.T) {
	t.Parallel()
	cut := func(cause error) error { return fmt.Errorf("%w: the write was cut: %w", stream.ErrClosed, cause) }
	for _, tc := range []struct {
		name string
		err  error
		want string
	}{
		{"a shim that does not count", fmt.Errorf("worker-stream: model_totals: %w", stream.ErrNoModelTotals), "the shim does not count"},
		{"a refusal", &stream.RefusedError{Command: "model_totals", Reason: "16 reads already wait for the harness"}, "refused: 16 reads already wait for the harness"},
		{"a connection that closed", fmt.Errorf("%w: EOF", stream.ErrClosed), "no connection"},
		{"the bound", errTotalsBound, "no answer within the bound"},
		{"a write the bound cut", cut(errTotalsBound), "no answer within the bound"},
		{"a write the fact's context cut", cut(context.Canceled), "no answer within the bound"},
		{"a write past the fact's deadline", cut(context.DeadlineExceeded), "no answer within the bound"},
		{"any other failure", errors.New("decode the answer: unexpected EOF"), "refused: decode the answer: unexpected EOF"},
	} {
		if got := totalsFailure(tc.err); got != tc.want {
			t.Errorf("%s: totalsFailure(%v) = %q, want %q", tc.name, tc.err, got, tc.want)
		}
	}
}

func TestAFactWaitsForItsAgentsFinalTotalsWithinOneBound(t *testing.T) {
	t.Parallel()
	ended := record.LaunchKey{Claim: totalsPlanner, Generation: 1}
	live := record.LaunchKey{Claim: totalsPlanner, Generation: 2}
	t.Run("one bound covers a write under way and a read", func(t *testing.T) {
		read := make(chan struct{})
		walk := newTotalsWalk(t, func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(read)
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		})
		t.Cleanup(walk.sup.finals.begin(ended, record.LaunchRead{}))
		returned := walk.reads()
		testwait.Receive(t, "the planner's read", read)
		if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
			t.Fatalf("%d bounds armed while the fact waits for the write and the read, want one", readBoundsArmed(walk.clock))
		}
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want the fact's one", fired)
		}
		testwait.Receive(t, "the fact's read after its bound fired", returned)
		if _, total := walk.clock.armed(streamDrainBound); total != 1 {
			t.Fatalf("the fact armed %d bounds in all, want one for the wait and the read together", total)
		}
		if lines := linesOf(t, walk.logs, finalsWaitLine); len(lines) != 1 || lines[0]["generation"] != float64(1) || lines[0]["waited"] != float64(streamDrainBound) {
			t.Fatalf("the write the bound left under way logged %v, want one line of generation 1 that waited %s", lines, streamDrainBound)
		}
		if line := walk.noTotals(t); line["reason"] != "no answer within the bound" || line["waited"] != float64(streamDrainBound) {
			t.Fatalf("the read the bound ended logged %v, want no answer within the bound after %s", line, streamDrainBound)
		}
	})
	t.Run("an agent that withholds its count holds each of two facts in a row for one bound alone", func(t *testing.T) {
		walk := newTotalsWalk(t, func(ctx context.Context) (runtime.LaunchTotals, error) {
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		})
		for fact := 1; fact <= 2; fact++ {
			returned := walk.reads()
			if !testwait.Holds(5*time.Second, time.Millisecond, func() bool { return readBoundsArmed(walk.clock) == 1 }) {
				t.Fatalf("%d bounds armed while fact %d waits for the count, want one", readBoundsArmed(walk.clock), fact)
			}
			walk.clock.advance(streamDrainBound)
			if fired := walk.clock.fire(streamDrainBound); fired != 1 {
				t.Fatalf("firing the bound of fact %d ran %d timers, want its one", fact, fired)
			}
			testwait.Receive(t, fmt.Sprintf("the read of fact %d after its bound fired", fact), returned)
		}
		if _, total := walk.clock.armed(streamDrainBound); total != 2 {
			t.Fatalf("the two facts armed %d bounds in all, want one each", total)
		}
	})
	refused := func(context.Context) (runtime.LaunchTotals, error) {
		return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsPlanner, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
	}
	t.Run("a read refused as the harness exited waits for the final totals that follow", func(t *testing.T) {
		walk := newTotalsWalk(t, refused)
		waiting := walk.waits()
		returned := walk.reads()
		testwait.Receive(t, "the fact's wait for the final totals", waiting)
		select {
		case <-returned:
			t.Fatal("the fact went on before the final totals that follow its refused read were kept")
		default:
		}
		walk.sup.finals.begin(live, record.LaunchRead{})()
		testwait.Receive(t, "the fact's read once the final totals were kept", returned)
		walk.unbounded(t)
	})
	t.Run("a read refused after the final totals were kept goes on at once", func(t *testing.T) {
		walk := newTotalsWalk(t, refused)
		walk.sup.finals.begin(live, record.LaunchRead{})()
		testwait.Receive(t, "the fact's read", walk.reads())
		walk.unbounded(t)
	})
	t.Run("a launch with no connection waits for the final totals the stream read", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		asked, passed := make(chan struct{}), make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} {
			close(asked)
			return passed
		}
		waiting := walk.waits()
		returned := walk.reads()
		testwait.Receive(t, "the fact's ask for the stream's mark", asked)
		end := walk.sup.finals.begin(live, record.LaunchRead{})
		close(passed)
		testwait.Receive(t, "the fact's wait for the final totals", waiting)
		select {
		case <-returned:
			t.Fatal("the fact went on before the final totals the stream read were kept")
		default:
		}
		end()
		testwait.Receive(t, "the fact's read once the final totals were kept", returned)
		walk.unbounded(t)
	})
	t.Run("a launch with no connection and no final totals goes on once the stream passed", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		passed := make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} { return passed }
		returned := walk.reads()
		close(passed)
		testwait.Receive(t, "the fact's read", returned)
		walk.unbounded(t)
	})
	t.Run("a launch with no connection before the pump runs asks for no mark", func(t *testing.T) {
		walk := newTotalsWalk(t, nil)
		walk.sup.pumping.Store(false)
		asked, release := make(chan struct{}, 1), make(chan struct{})
		defer close(release)
		walk.sup.streamPassed = func() <-chan struct{} {
			asked <- struct{}{}
			return release
		}
		returned := walk.reads()
		select {
		case <-asked:
			t.Fatal("the fact asked for a pass mark before the pump runs, which nothing answers")
		case <-returned:
		case <-time.After(5 * time.Second):
			t.Fatal("the fact's read did not return within 5 seconds before the pump runs")
		}
		walk.unbounded(t)
	})
	t.Run("another claim's write holds nothing", func(t *testing.T) {
		walk := newTotalsWalk(t, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{Generation: 2}, nil
		})
		walk.keepSamples()
		t.Cleanup(walk.sup.finals.begin(record.LaunchKey{Claim: "tester", Generation: 1}, record.LaunchRead{}))
		testwait.Receive(t, "the fact's read while another claim's write is under way", walk.reads())
		walk.unbounded(t)
	})
}

func TestAFactSendsNoReadToAStartingAgentNoStepNeeds(t *testing.T) {
	t.Parallel()
	const caseBudget = time.Minute
	const cleanupReserve = caseBudget / 4
	const readBound = 5 * time.Second
	started := time.Now()
	t.Cleanup(func() {
		if elapsed := time.Since(started); elapsed > caseBudget {
			t.Errorf("the starting-agent read cases took %s including setup and cleanup, want at most %s", elapsed, caseBudget)
		}
	})
	probeEnd := started.Add(testwait.Bounded(t, caseBudget-cleanupReserve, testwait.Margin()))
	probes, cancel := context.WithDeadline(t.Context(), probeEnd)
	defer cancel()
	checkProbeStart := func(t *testing.T) {
		t.Helper()
		if !time.Now().Before(probeEnd) {
			t.Fatal("the starting-agent read probe deadline passed before this case began")
		}
	}
	sampleWalk := func(t *testing.T) *totalsWalk {
		t.Helper()
		walk := newTotalsWalk(t, nil)
		walk.keepSamples()
		if !time.Now().Before(probeEnd) {
			t.Fatal("the starting-agent read probe deadline passed during database setup")
		}
		walk.sup.ctx = t.Context()
		return walk
	}

	booting := record.LaunchKey{Claim: totalsArchitect, Generation: 2}
	answered := func(sent *atomic.Int64) func(context.Context) (runtime.LaunchTotals, error) {
		return func(context.Context) (runtime.LaunchTotals, error) {
			sent.Add(1)
			return runtime.LaunchTotals{Generation: 2}, nil
		}
	}
	t.Run("more than twenty facts while the architect starts send it no read and wait for nothing", func(t *testing.T) {
		checkProbeStart(t)
		var sent atomic.Int64
		walk := newTotalsWalk(t, nil)
		walk.agent(totalsArchitect, supervise.StateLaunching, answered(&sent))
		const facts = 21
		for range facts {
			skipped := map[record.LaunchKey]bool{}
			reads, pending := walk.readTotalsFor([]claim.Token{totalsArchitect}, func(key record.LaunchKey) bool {
				skipped[key] = true
				return true
			})
			if len(reads) != 0 || len(pending) != 0 || len(skipped) != 1 || !skipped[booting] {
				t.Fatalf("a fact while the architect starts read %+v, marked %+v and skipped %+v, want only its launch skipped", reads, pending, skipped)
			}
		}
		if n := sent.Load(); n != 0 {
			t.Fatalf("%d facts sent %d model_totals reads to the starting architect, want none", facts, n)
		}
		if _, total := walk.clock.armed(streamDrainBound); total != 0 {
			t.Fatalf("%d facts armed %d bounds, want none: no fact waits for a starting agent no step needs", facts, total)
		}
		lines := linesOf(t, walk.logs, skippedReadLine)
		if len(lines) != facts || lines[0]["claim"] != string(totalsArchitect) || lines[0]["generation"] != float64(2) {
			t.Fatalf("%d facts logged %v, want %d lines of the architect's generation 2", facts, lines, facts)
		}
	})
	t.Run("a step can request the starting architect's read after collection skips it", func(t *testing.T) {
		checkProbeStart(t)
		walk := sampleWalk(t)
		walk.clock.advance(0)
		readClock := &startingReadClock{Clock: walk.clock}
		walk.w.totalsClock = readClock
		reply := make(chan runtime.LaunchTotals, 1)
		requested := make(chan context.Context, 1)
		initialDone, targetedDone := make(chan struct{}), make(chan struct{})
		initialAgents := []claim.Token{totalsArchitect, "unsupervised"}
		walk.w.totalsRead = func(agents []claim.Token, _ workflow.FactReads) {
			switch {
			case slices.Equal(agents, initialAgents):
				close(initialDone)
			case slices.Equal(agents, []claim.Token{totalsArchitect}):
				close(targetedDone)
			default:
				panic(fmt.Sprintf("unexpected model totals collection for %v", agents))
			}
		}
		var sent atomic.Int64
		walk.agent(totalsArchitect, supervise.StateLaunching, func(ctx context.Context) (runtime.LaunchTotals, error) {
			if sent.Add(1) != 1 {
				panic("the starting architect received more than one model totals request")
			}
			readClock.readContext.Store(ctx)
			requested <- ctx
			select {
			case totals := <-reply:
				return totals, nil
			case <-ctx.Done():
				return runtime.LaunchTotals{}, context.Cause(ctx)
			}
		})
		sample := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
			return initialAgents, nil
		})
		receiveStartingReadProbe(t, probes, "the initial collection to finish without a model totals request", initialDone)
		if n := sent.Load(); n != 0 {
			t.Fatalf("the initial collection sent %d reads to a starting agent, want none", n)
		}
		if readClock.armed.Load() {
			t.Fatal("the initial collection armed a timer for a starting agent, want none")
		}
		listen := func(step string) <-chan *record.LaunchRead {
			seen := make(chan *record.LaunchRead, 1)
			var notified atomic.Bool
			sample.AfterRead(booting, func(_ context.Context, read *record.LaunchRead) {
				if notified.Swap(true) {
					panic(step + " received more than one model totals response")
				}
				seen <- read
			})
			return seen
		}
		first := listen("the first step")
		readCtx := receiveStartingReadProbe(t, probes, "a read requested by the first step", requested)
		if live, total := walk.clock.armed(readBound); live != 1 || total != 1 {
			t.Fatalf("the requested read armed %d bounds, %d still live, want one live bound", total, live)
		}
		second := listen("the second step")
		reply <- runtime.LaunchTotals{Generation: 2, Totals: shimwire.Totals{Read: 10}, StableSince: sample.Boundary, ObservedAt: time.Now()}
		if got := receiveStartingReadProbe(t, probes, "the first step's observation", first); got == nil || got.Totals.Read != 10 || !got.StableSince.Equal(sample.Boundary) {
			t.Fatalf("the first step received %+v, want read 10 covering the boundary %s", got, sample.Boundary)
		}
		if got := receiveStartingReadProbe(t, probes, "the second step's observation", second); got == nil || got.Totals.Read != 10 || !got.StableSince.Equal(sample.Boundary) {
			t.Fatalf("the second step received %+v, want read 10 covering the boundary %s", got, sample.Boundary)
		}
		receiveStartingReadProbe(t, probes, "the deferred collection to finish", targetedDone)
		receiveStartingReadProbe(t, probes, "the requested read to cancel its context", readCtx.Done())
		if cause := context.Cause(readCtx); cause != context.Canceled {
			t.Fatalf("the requested read ended with %v, want normal cancellation", cause)
		}
		if n := sent.Load(); n != 1 {
			t.Fatalf("two listeners sent %d reads of the same launch, want one", n)
		}
		walk.unbounded(t)
		if !readClock.stoppedBeforeCancel.Load() {
			t.Fatal("the requested read did not stop its bound while its context was live")
		}
	})
	t.Run("the initial collection cannot consume a requested live read with a later final", func(t *testing.T) {
		checkProbeStart(t)
		walk := sampleWalk(t)
		scanHeld, scanReleased := make(chan struct{}), make(chan struct{})
		releaseScan := sync.OnceFunc(func() { close(scanReleased) })
		t.Cleanup(releaseScan)
		walk.sup.deps.Conns = totalsConnLookup(func(agent claim.Token) (runtime.Conn, bool) {
			if agent == totalsPlanner {
				close(scanHeld)
				<-scanReleased
			}
			return walk.conns.Conn(agent)
		})
		requested := make(chan struct{})
		reply := make(chan runtime.LaunchTotals, 1)
		walk.agent(totalsArchitect, supervise.StateLaunching, func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(requested)
			select {
			case totals := <-reply:
				return totals, nil
			case <-ctx.Done():
				return runtime.LaunchTotals{}, context.Cause(ctx)
			}
		})
		initialDone := make(chan struct{})
		walk.w.totalsRead = func(agents []claim.Token, _ workflow.FactReads) {
			if slices.Contains(agents, totalsPlanner) {
				close(initialDone)
			}
		}
		sample := walk.w.collectFactTotals("LEGION-209", func(context.Context) ([]claim.Token, error) {
			return []claim.Token{totalsArchitect, totalsPlanner}, nil
		})
		receiveStartingReadProbe(t, probes, "the initial scan to skip the starting architect", scanHeld)
		seen := make(chan *record.LaunchRead, 2)
		sample.AfterRead(booting, func(_ context.Context, read *record.LaunchRead) { seen <- read })
		receiveStartingReadProbe(t, probes, "the requested live read to start", requested)
		finishedFinal := sync.OnceFunc(walk.sup.finals.begin(booting, record.LaunchRead{
			At: sample.Boundary.Add(time.Second), Totals: shimwire.Totals{Read: 11},
		}))
		t.Cleanup(finishedFinal)
		releaseScan()
		receiveStartingReadProbe(t, probes, "the initial scan to wait for the later final", walk.waits())
		finishedFinal()
		receiveStartingReadProbe(t, probes, "the initial scan to finish while the live read is still held", initialDone)
		select {
		case got := <-seen:
			t.Fatalf("the initial scan notified the step with %+v before its requested live read returned", got)
		default:
		}
		reply <- runtime.LaunchTotals{Generation: 2, Totals: shimwire.Totals{Read: 10}, StableSince: sample.Boundary, ObservedAt: time.Now()}
		if got := receiveStartingReadProbe(t, probes, "the covering live read to reach the step", seen); got == nil || got.Totals.Read != 10 {
			t.Fatalf("the step received %+v, want its covering live read numbered 10", got)
		}
	})
	t.Run("a needed read of the starting architect gives up at the bound from its own start", func(t *testing.T) {
		checkProbeStart(t)
		walk := newTotalsWalk(t, nil)
		started := make(chan struct{})
		walk.agent(totalsArchitect, supervise.StateLaunching, func(ctx context.Context) (runtime.LaunchTotals, error) {
			close(started)
			<-ctx.Done()
			return runtime.LaunchTotals{}, context.Cause(ctx)
		})
		done := make(chan workflow.FactReads, 1)
		go func() {
			reads, _ := walk.readTotalsFor([]claim.Token{totalsArchitect}, nil)
			done <- reads
		}()
		receiveStartingReadProbe(t, probes, "the needed read of the starting architect", started)
		if !testwait.Holds(min(5*time.Second, time.Until(probeEnd)), time.Millisecond, func() bool {
			live, _ := walk.clock.armed(readBound)
			return live == 1
		}) {
			live, _ := walk.clock.armed(readBound)
			t.Fatalf("%d bounds armed while the needed read waits, want one", live)
		}
		walk.clock.advance(readBound)
		if fired := walk.clock.fire(readBound); fired != 1 {
			t.Fatalf("firing the bound ran %d timers, want the needed read's one", fired)
		}
		if reads := receiveStartingReadProbe(t, probes, "the needed read after its bound fired", done); len(reads) != 0 {
			t.Fatalf("the needed read the bound ended gave %+v, want no totals", reads)
		}
		if line := walk.noTotals(t); line["claim"] != string(totalsArchitect) || line["reason"] != "no answer within the bound" || line["waited"] != float64(readBound) {
			t.Fatalf("the needed read the bound ended logged %v, want the architect's with no answer within the bound after %s", line, readBound)
		}
	})
	t.Run("a needed read of a starting architect that exited waits for the final that follows", func(t *testing.T) {
		checkProbeStart(t)
		walk := newTotalsWalk(t, nil)
		walk.agent(totalsArchitect, supervise.StateLaunching, func(context.Context) (runtime.LaunchTotals, error) {
			return runtime.LaunchTotals{}, &stream.RefusedError{Claim: totalsArchitect, Command: shimwire.TypeModelTotals, Reason: shimwire.ModelTotalsExited}
		})
		done := make(chan workflow.FactPendingFinals, 1)
		go func() {
			_, pending := walk.readTotalsFor([]claim.Token{totalsArchitect}, nil)
			done <- pending
		}()
		receiveStartingReadProbe(t, probes, "the needed read's wait for the final totals that follow its refusal", walk.waits())
		select {
		case <-done:
			t.Fatal("the needed read went on before the final totals that follow its refusal were kept")
		default:
		}
		walk.sup.finals.begin(booting, record.LaunchRead{})()
		if pending := receiveStartingReadProbe(t, probes, "the needed read once the final totals were kept", done); !pending[booting] {
			t.Fatalf("the needed read refused as the architect exited marked %+v, want its launch's final", pending)
		}
		walk.unbounded(t)
	})
	t.Run("the skip leaves the finals under way and the launches with no connection as they were", func(t *testing.T) {
		checkProbeStart(t)
		var sent atomic.Int64
		walk := newTotalsWalk(t, nil)
		walk.agent(totalsArchitect, supervise.StateLaunching, answered(&sent))
		ended := record.LaunchKey{Claim: totalsArchitect, Generation: 1}
		end := walk.sup.finals.begin(ended, record.LaunchRead{})
		asked, passed := make(chan struct{}), make(chan struct{})
		walk.sup.streamPassed = func() <-chan struct{} {
			close(asked)
			return passed
		}
		done := make(chan workflow.FactPendingFinals, 1)
		go func() {
			_, pending := walk.readTotalsFor([]claim.Token{totalsArchitect, totalsPlanner}, func(record.LaunchKey) bool { return true })
			done <- pending
		}()
		receiveStartingReadProbe(t, probes, "the fact's wait for the final the architect's last launch is writing", walk.waits())
		select {
		case <-done:
			t.Fatal("the fact went on before the final of the starting architect's last launch was kept")
		default:
		}
		end()
		receiveStartingReadProbe(t, probes, "the fact's ask for the stream's mark for the planner with no connection", asked)
		close(passed)
		pending := receiveStartingReadProbe(t, probes, "the fact once the final was kept and the stream passed", done)
		if !pending[ended] {
			t.Fatalf("the fact marked %+v, want the final the starting architect's last launch was writing", pending)
		}
		if n := sent.Load(); n != 0 {
			t.Fatalf("the fact sent %d model_totals reads to the starting architect, want none", n)
		}
		if line := walk.noTotals(t); line["claim"] != string(totalsPlanner) || line["reason"] != "no connection" {
			t.Fatalf("the fact logged %v of a read that gave no totals, want the planner's with no connection", line)
		}
		walk.unbounded(t)
	})
}

type startingReadClock struct {
	supervise.Clock
	armed               atomic.Bool
	readContext         atomic.Value
	stoppedBeforeCancel atomic.Bool
}

func (c *startingReadClock) checkArm() {
	if c.armed.Swap(true) {
		panic("the starting architect's read armed more than one timer")
	}
}

func (c *startingReadClock) AfterFunc(d time.Duration, f func()) supervise.Cancel {
	c.checkArm()
	return startingReadTimer{Cancel: c.Clock.AfterFunc(d, f), clock: c}
}

func (c *startingReadClock) At(at time.Time, f func()) supervise.Cancel {
	c.checkArm()
	return startingReadTimer{Cancel: c.Clock.At(at, f), clock: c}
}

type startingReadTimer struct {
	supervise.Cancel
	clock *startingReadClock
}

func (timer startingReadTimer) Stop() bool {
	if !timer.Cancel.Stop() {
		return false
	}
	if ctx, ok := timer.clock.readContext.Load().(context.Context); ok && ctx.Err() == nil {
		timer.clock.stoppedBeforeCancel.Store(true)
	}
	return true
}

func receiveStartingReadProbe[T any](t *testing.T, probes context.Context, what string, ch <-chan T) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-probes.Done():
	}
	select {
	case value := <-ch:
		return value
	default:
		t.Fatalf("timed out waiting for %s", what)
		var zero T
		return zero
	}
}

func TestATotalsReadKeepsTheReplacementConnectionsGeneration(t *testing.T) {
	t.Parallel()
	walk := newTotalsWalk(t, nil)
	walk.keepSamples()
	counts := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 1}}
	totals := shimwire.Totals{Read: 1, SetModel: stepRecordsModel, Counts: counts}
	reads, pending := readTotalsFromReplacement(t, walk, shimwire.ModelTotalsResult{OK: true, Totals: &totals}, nil)
	key := record.LaunchKey{Claim: totalsPlanner, Generation: 3}
	if got, ok := reads[key]; len(reads) != 1 || !ok || got.Totals.Read != 1 || !slices.Equal(got.Totals.Counts, counts) {
		t.Fatalf("totals read returned %#v, want one call keyed to the planner on launch 3", reads)
	}
	if len(pending) != 0 {
		t.Fatalf("the successful reply still awaited final totals for %v", pending)
	}
	var generation uint64
	var kept record.LaunchRead
	var samples int
	err := walk.w.pool.QueryRow(t.Context(), `select generation, newest, count(*) over() from claim_launches where claim = $1`, totalsPlanner).Scan(&generation, &kept, &samples)
	if err != nil || samples != 1 || generation != 3 || kept.Totals.Read != 1 || !slices.Equal(kept.Totals.Counts, counts) {
		t.Fatalf("committed samples = %d, first = %+v on launch %d, error %v, want only the replacement's one call", samples, kept, generation, err)
	}
	walk.unbounded(t)
}

func TestAnExitingReplacementConnectionMarksItsOwnLaunch(t *testing.T) {
	t.Parallel()
	walk := newTotalsWalk(t, nil)
	reads, pending := readTotalsFromReplacement(t, walk, shimwire.ModelTotalsResult{Error: shimwire.ModelTotalsExited}, func() {
		testwait.Receive(t, "the sampler waiting for the exiting worker's final", walk.waits())
		walk.clock.advance(streamDrainBound)
		if fired := walk.clock.fire(streamDrainBound); fired != 1 {
			t.Fatalf("firing the read bound ran %d timers, want one", fired)
		}
	})
	key := record.LaunchKey{Claim: totalsPlanner, Generation: 3}
	if len(reads) != 0 || len(pending) != 1 || !pending[key] {
		t.Fatalf("the refused read returned %v and awaits %v, want only the final for %v", reads, pending, key)
	}
}

func readTotalsFromReplacement(t *testing.T, walk *totalsWalk, reply shimwire.ModelTotalsResult, afterReply func()) (workflow.FactReads, workflow.FactPendingFinals) {
	t.Helper()
	listener, err := stream.Listen(t.Context(), "tcp://127.0.0.1:0", func(bootToken string) (claim.Token, uint64, bool, bool, error) {
		switch bootToken {
		case "first-launch":
			return totalsPlanner, 2, false, true, nil
		case "replacement-launch":
			return totalsPlanner, 3, false, true, nil
		default:
			return "", 0, false, false, nil
		}
	}, stream.Options{RPCTimeout: time.Second, Log: quietLogger()})
	if err != nil {
		t.Fatal(err)
	}
	old := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: "first-launch", ModelTotals: true})
	if got := testwait.Receive(t, "the original worker registration", listener.Events()); got != (stream.Hello{Claim: totalsPlanner, Generation: 2}) {
		t.Fatalf("the original registration was %#v, want the planner on launch 2", got)
	}

	lookup, release := make(chan struct{}), make(chan struct{})
	resume := sync.OnceFunc(func() { close(release) })
	t.Cleanup(resume)
	walk.sup.deps.Conns = totalsConnLookup(func(token claim.Token) (runtime.Conn, bool) {
		close(lookup)
		<-release
		return listener.Conn(token)
	})
	type result struct {
		reads   workflow.FactReads
		pending workflow.FactPendingFinals
	}
	sampled := make(chan result, 1)
	go func() {
		reads, pending := walk.readFactTotals()
		sampled <- result{reads, pending}
	}()

	testwait.Receive(t, "the totals reader reaching the connection lookup", lookup)
	if err := old.conn.Close(); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the original worker disconnecting", listener.Events()); got != (stream.Closed{Claim: totalsPlanner}) {
		t.Fatalf("the listener reported %#v, want the original planner disconnect", got)
	}
	replacement := dialHelloUntilAcked(t, listener.Addr(), shimwire.Hello2{BootToken: "replacement-launch", ModelTotals: true})
	if got := testwait.Receive(t, "the replacement worker registration", listener.Events()); got != (stream.Hello{Claim: totalsPlanner, Generation: 3}) {
		t.Fatalf("the replacement registration was %#v, want the planner on launch 3", got)
	}

	resume()
	frame := replacement.next()
	read, ok := frame.(shimwire.ModelTotals)
	if !ok {
		t.Fatalf("the replacement received %#v, want a model totals request", frame)
	}
	reply.ID = read.ID
	replacement.send(reply)
	if afterReply != nil {
		afterReply()
	}
	got := testwait.Receive(t, "the replacement worker's totals result", sampled)
	return got.reads, got.pending
}

type totalsConnLookup func(claim.Token) (runtime.Conn, bool)

func (lookup totalsConnLookup) Conn(token claim.Token) (runtime.Conn, bool) {
	return lookup(token)
}

const (
	totalsPlanner   = claim.Token("planner")
	totalsArchitect = claim.Token("architect")
)

type totalsWalk struct {
	t     *testing.T
	w     *workflowRuntime
	sup   *supervisor
	conns totalsConns
	clock *heldClock
	logs  *syncBuffer
	began chan struct{}
}

func newTotalsWalk(t *testing.T, read func(context.Context) (runtime.LaunchTotals, error)) *totalsWalk {
	t.Helper()
	sup := &supervisor{}
	sup.pumping.Store(true)
	walk := &totalsWalk{t: t, sup: sup, conns: totalsConns{}, clock: &heldClock{}, logs: &syncBuffer{}, began: make(chan struct{}, 8)}
	sup.deps.Conns = walk.conns
	walk.clock.advance(0)
	walk.w = &workflowRuntime{log: jsonLogger(walk.logs), totalsClock: walk.clock, finalsWaitBegan: func([]claim.Token) {
		select {
		case walk.began <- struct{}{}:
		default:
		}
	}}
	walk.w.outboxWake.Store(&outbox{supervisor: sup, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now, now: time.Now})
	walk.agent(totalsPlanner, supervise.StateReady, read)
	return walk
}

func (walk *totalsWalk) agent(token claim.Token, state supervise.ClaimState, read func(context.Context) (runtime.LaunchTotals, error)) {
	walk.t.Helper()
	machine, err := supervise.NewMachine(context.Background(), supervise.Deps{Clock: &heldClock{}, Runtime: fake.NewRuntime(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 24, RefreshGate: supervise.NewRefreshGate(0)}, supervise.Claim{Token: token, Generation: 2, State: state,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "4242:2", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1"}}})
	if err != nil {
		walk.t.Fatalf("build the machine of %s: %v", token, err)
	}
	walk.sup.members.Store(token, &member{machine: machine})
	if read != nil {
		walk.conns[token] = totalsConn{Conn: fake.NewConn(), read: read}
	}
}

func (walk *totalsWalk) reads() <-chan struct{} {
	returned := make(chan struct{})
	go func() {
		walk.readFactTotals()
		close(returned)
	}()
	return returned
}

func (walk *totalsWalk) keepSamples() {
	walk.t.Helper()
	walk.w.pool = store.NewPool(testpg.ClonePool(walk.t, "legion_sample_test"))
}

func (walk *totalsWalk) readFactTotals() (workflow.FactReads, workflow.FactPendingFinals) {
	return walk.readTotalsFor([]claim.Token{totalsPlanner}, nil)
}

func (walk *totalsWalk) readTotalsFor(agents []claim.Token, skip func(record.LaunchKey) bool) (workflow.FactReads, workflow.FactPendingFinals) {
	return walk.w.readTotals(walk.t.Context(), agents, factTotalsObserver{
		issue: "LEGION-209", boundary: time.Now(),
		started:     func(record.LaunchKey) {},
		observe:     func(record.LaunchKey, *record.LaunchRead) func() { return func() {} },
		skipBooting: skip,
	})
}

func (walk *totalsWalk) waits() <-chan struct{} { return walk.began }

func (walk *totalsWalk) unbounded(t *testing.T) {
	t.Helper()
	if live, _ := walk.clock.armed(streamDrainBound); live != 0 {
		t.Fatalf("%d bounds stay armed after the fact went on, want its own stopped", live)
	}
	if lines := linesOf(t, walk.logs, finalsWaitLine); len(lines) != 0 {
		t.Fatalf("a fact whose writes ended logged %v, want nothing", lines)
	}
}

func (walk *totalsWalk) noTotals(t *testing.T) map[string]any {
	t.Helper()
	lines := linesOf(t, walk.logs, noTotalsLine)
	if len(lines) != 1 {
		t.Fatalf("the fact logged %v of reads that gave no totals, want one", lines)
	}
	return lines[0]
}

type totalsConns map[claim.Token]runtime.Conn

func (c totalsConns) Conn(token claim.Token) (runtime.Conn, bool) {
	conn, ok := c[token]
	return conn, ok
}

type totalsConn struct {
	runtime.Conn
	read func(context.Context) (runtime.LaunchTotals, error)
}

func (c totalsConn) ModelTotals(ctx context.Context) (runtime.LaunchTotals, error) {
	return c.read(ctx)
}

func twoModelsAnswer(r *stepRecordsRig) *stepClaimant {
	r.t.Helper()
	planner := r.worker(claim.RolePlanner)
	planner.take()
	planner.answer()
	planner.answer()
	planner.model = stepRecordsModelB
	planner.answer()
	return planner
}

func twoModelsCounted(r *stepRecordsRig, planner *stepClaimant, result, endedBy string) {
	r.t.Helper()
	planning := r.waitModels(r.key, 1, 1, stepModels{result: result, setModel: stepRecordsModel,
		answers: answerList(answerOf(stepRecordsModel, 3), answerOf(stepRecordsModelB, 1)), model: stepRecordsModelB})
	end := r.waitUsedRead("the read of the planner that the end of "+planning.ID+" used", func(line usedRead) bool {
		return line.Side == "end" && line.Claim == string(planner.token) && line.Step == planning.ID
	})
	want := []shimwire.ModelCount{{Model: stepRecordsModel, Calls: 3}, {Model: stepRecordsModelB, Calls: 1}}
	if end.EndedBy != endedBy || !slices.Equal(end.Counts, want) {
		r.t.Fatalf("the end of planning used the read %+v, want one ended by %s counting %v", end, endedBy, want)
	}
}

func holdReadClock(r *stepRecordsRig) *heldClock {
	clock := &heldClock{}
	r.readClock.use(clock)
	clock.advance(0)
	return clock
}

func completeAtTheBound(r *stepRecordsRig, clock *heldClock, c *stepClaimant, word string, req api.HandoffCompleteRequest, held string) {
	t := r.t
	t.Helper()
	req.Report = r.report(c.session, word)
	req.GrantID = c.grant()
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) == 0 }) {
		t.Fatalf("a bound of an earlier read stays armed before the %s's completion", c.role)
	}
	answered := postAside(r, "/legion/v1/handoff/complete", req)
	if !testwait.Holds(stepRecordsWait, 20*time.Millisecond, func() bool { return readBoundsArmed(clock) > 0 }) {
		t.Fatalf("the %s's completion armed no bound for its read of the %s's calls within %s", c.role, c.role, stepRecordsWait)
	}
	select {
	case got := <-answered:
		t.Fatalf("the %s's completion answered %d %s (%v) before its read's bound fired, though %s", c.role, got.status, got.body, got.err, held)
	default:
	}
	clock.advance(streamDrainBound)
	if fired := clock.fire(streamDrainBound); fired == 0 {
		t.Fatalf("no bound of a read was armed when the walk fired it, though %s", held)
	}
	select {
	case got := <-answered:
		if got.err != nil || got.status != http.StatusOK {
			t.Fatalf("the %s's completion after its read's bound fired = %d %s (%v), want 200", c.role, got.status, got.body, got.err)
		}
	case <-time.After(30 * time.Second):
		t.Fatalf("the %s's completion did not answer within 30 s after the read's bound fired, while %s", c.role, held)
	}
}

type asideAnswer struct {
	status int
	body   []byte
	err    error
}

func postAside(r *stepRecordsRig, path string, body any) <-chan asideAnswer {
	r.t.Helper()
	encoded, err := json.Marshal(body)
	if err != nil {
		r.t.Fatal(err)
	}
	request, err := http.NewRequest(http.MethodPost, r.d.base+path, bytes.NewReader(encoded))
	if err != nil {
		r.t.Fatal(err)
	}
	client := &http.Client{Transport: r.d.transport, Timeout: stepRecordsWait}
	answered := make(chan asideAnswer, 1)
	go func() {
		response, err := client.Do(request)
		if err != nil {
			answered <- asideAnswer{err: err}
			return
		}
		defer response.Body.Close()
		read, err := io.ReadAll(response.Body)
		answered <- asideAnswer{status: response.StatusCode, body: read, err: err}
	}()
	return answered
}

func readBoundsArmed(clock *heldClock) int {
	live, _ := clock.armed(streamDrainBound)
	return live
}

func readOf(reads workflow.FactReads, token claim.Token) (record.LaunchKey, record.LaunchRead, bool) {
	for key, read := range reads {
		if key.Claim == token {
			return key, read, true
		}
	}
	return record.LaunchKey{}, record.LaunchRead{}, false
}

type stepModels struct {
	result, setModel string
	answers          *[]stepAnswerRead
	model            string
}

func (r *stepRecordsRig) waitModels(issue string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	return r.waitKindModels(issue, "step", place, attempt, want)
}

func (r *stepRecordsRig) waitKindModels(issue, kind string, place, attempt int, want stepModels) stepRecordRead {
	r.t.Helper()
	var found stepRecordRead
	r.waitStepsOf(issue, fmt.Sprintf("the models of %s %d attempt %d of %s", kind, place, attempt, issue), func(read stepRecordsRead) error {
		found = read.find(kind, place, attempt)
		return modelsHold(found, want)
	})
	return found
}

func modelsHold(got stepRecordRead, want stepModels) error {
	switch {
	case got.ID == "":
		return errors.New("the read holds no such record")
	case got.EndedAt == nil || got.Result != want.result:
		return fmt.Errorf("record %s ended %v with result %q, want it ended %s", got.ID, got.EndedAt, got.Result, want.result)
	case got.SetModel != want.setModel || got.Model != want.model || !sameAnswers(got.Answers, want.answers):
		return fmt.Errorf("record %s names set model %q, answers %s and model %q, want %q, %s and %q",
			got.ID, got.SetModel, answersText(got.Answers), got.Model, want.setModel, answersText(want.answers), want.model)
	}
	return nil
}

func sameAnswers(got, want *[]stepAnswerRead) bool {
	if got == nil || want == nil {
		return got == nil && want == nil
	}
	return slices.Equal(*got, *want)
}

func answersText(answers *[]stepAnswerRead) string {
	encoded, err := json.Marshal(answers)
	if err != nil {
		return fmt.Sprint(answers)
	}
	return string(encoded)
}

func answerList(answers ...stepAnswerRead) *[]stepAnswerRead {
	list := append([]stepAnswerRead{}, answers...)
	return &list
}

func answerOf(model string, calls int64) stepAnswerRead {
	return stepAnswerRead{Model: model, Calls: calls}
}

func (r *stepRecordsRig) waitUsedRead(what string, holds func(usedRead) bool) usedRead {
	r.t.Helper()
	var found usedRead
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]usedRead, error) { return r.usedReads(), nil }, func(lines []usedRead) error {
		i := slices.IndexFunc(lines, holds)
		if i < 0 {
			return fmt.Errorf("the reads its steps used are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}

func (r *stepRecordsRig) waitEmptyRead(token claim.Token, reason string) emptyRead {
	r.t.Helper()
	var found emptyRead
	what := fmt.Sprintf("a read of %s that gave no totals for %q", token, reason)
	waitRead(r, what, "the daemon's log", 50*time.Millisecond, func() ([]emptyRead, error) { return r.emptyReads(), nil }, func(lines []emptyRead) error {
		i := slices.IndexFunc(lines, func(line emptyRead) bool { return line.Claim == string(token) && line.Reason == reason })
		if i < 0 {
			return fmt.Errorf("the reads that gave none are %+v", lines)
		}
		found = lines[i]
		return nil
	})
	return found
}
