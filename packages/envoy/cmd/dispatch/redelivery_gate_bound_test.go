package main

import (
	"context"
	"errors"
	"go/constant"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/redeliver"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A hand-back drains until the gate's LastStrikeBy plus gateClockSkew, the offset between the
// clock of the Dispatch that wrote the gate and the listener's, plus gateDrainMargin, and no later
// than the same for a gate opened at the hand-back's start for gateOpenFor, so the open of the
// bucket and the close of the gate count against that cap. Here a gate last opened until 10 s
// after the start drains to its LastStrikeBy and both seconds more; a gate opened for an hour
// drains to the cap reckoned from the start, which moves with the start and leaves a statement's
// time inside gateHandBackBound; and a gate never opened is not drained.
func TestAHandBackDrainsToTheLastStrikeWithTheClockSkewAndCapsAtItsStart(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	near := redeliver.GateState{LastUntil: start.Add(10 * time.Second)}
	if got, want := gateDrainEnd(near, start), near.LastStrikeBy().Add(gateClockSkew+gateDrainMargin); !got.Equal(want) {
		t.Errorf("a hand-back over a gate last opened until %s drains until %s, want its LastStrikeBy %s plus gateClockSkew and gateDrainMargin, %s",
			stampOf(near.LastUntil), stampOf(got), stampOf(near.LastStrikeBy()), stampOf(want))
	}
	if got, without := gateDrainEnd(near, start), near.LastStrikeBy().Add(gateDrainMargin); !got.After(without) {
		t.Errorf("a hand-back drains until %s, no later than %s with no clock skew: it leaves out the offset between the writer's clock and the listener's",
			stampOf(got), stampOf(without))
	}
	far := redeliver.GateState{LastUntil: start.Add(time.Hour)}
	limit := redeliver.GateState{Until: start.Add(gateOpenFor)}.LastStrikeBy().Add(gateClockSkew + gateDrainMargin)
	if got := gateDrainEnd(far, start); !got.Equal(limit) {
		t.Errorf("a hand-back started %s over a gate open for an hour drains until %s, want the cap %s reckoned from its start",
			stampOf(start), stampOf(got), stampOf(limit))
	}
	if got, want := gateDrainEnd(far, start.Add(10*time.Second)), limit.Add(10*time.Second); !got.Equal(want) {
		t.Errorf("a hand-back started 10 s later drains until %s, want %s: the cap must move with the start it is handed", stampOf(got), stampOf(want))
	}
	if drain := limit.Sub(start); drain+gateStatementTimeout > gateHandBackBound {
		t.Errorf("the drain cap is %s after the start, which leaves less than a statement's %s of gateHandBackBound %s", drain, gateStatementTimeout, gateHandBackBound)
	}
	if got := gateDrainEnd(redeliver.GateState{}, start); !got.IsZero() {
		t.Errorf("a hand-back over a gate never opened drains until %s, want no drain", stampOf(got))
	}
}

type stalledSession struct{}

func (stalledSession) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	<-ctx.Done()
	return erredRow{ctx.Err()}
}

func (stalledSession) Begin(ctx context.Context) (pgx.Tx, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type erredRow struct{ err error }

func (r erredRow) Scan(...any) error { return r.err }

// A hand-back whose statements stall answers its error by the end of its bound, not later: each
// statement gets gateStatementTimeout or the time left of the bound, whichever is shorter, the
// lowering of the fence too. Here the bound is 300 ms, well short of gateStatementTimeout's 5 s:
// in one case the open of the listener's bucket stalls, in the other the bucket is missing and the
// fence's statement stalls. Each hand-back must answer an error naming the passed bound no sooner
// than the bound and well before a statement's own timeout.
func TestAHandBackWhoseStatementsStallEndsByItsBound(t *testing.T) {
	t.Parallel()
	const bound = 300 * time.Millisecond
	for _, c := range []struct {
		name string
		open func(context.Context) (bus.KeyValue, error)
	}{
		{"the bucket's open stalls", func(ctx context.Context) (bus.KeyValue, error) {
			<-ctx.Done()
			return bus.KeyValue{}, ctx.Err()
		}},
		{"the fence stalls", func(context.Context) (bus.KeyValue, error) {
			return bus.KeyValue{}, natsgo.ErrBucketNotFound
		}},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			carry := &holdCarry{open: c.open, hook: "stalled", logger: slog.New(slog.DiscardHandler)}
			began := time.Now()
			report, err := handBackWithin(context.Background(), stalledSession{}, carry, "test", 1, func(time.Duration) {
				t.Error("the hand-back drained, but no gate was closed")
			}, bound)
			took := time.Since(began)
			if err == nil {
				t.Fatalf("the stalled hand-back answered no error and lowered the fence to %s", stampOf(report.fence))
			}
			if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "passed its bound") {
				t.Errorf("the stalled hand-back answered %v, want the deadline of its passed bound", err)
			}
			if took < bound || took >= gateStatementTimeout {
				t.Errorf("the stalled hand-back answered after %s, want at its bound %s, well before a statement's own %s", took, bound, gateStatementTimeout)
			}
		})
	}
}

// Where infra writes the stop grace it gives Dispatch: infraStopGraceRead is the path from this
// package's directory, infraStopGracePath names the same file from the repository root for a
// failure read in CI, and infraStopGraceName is the constant in it. infra is a Go module of its
// own, so the test reads the constant from its source rather than importing it.
const (
	infraStopGraceRead = "../../infra/gcp/dispatch.go"
	infraStopGracePath = "packages/envoy/infra/gcp/dispatch.go"
	infraStopGraceName = "dispatchStopGraceSeconds"
)

// The shutdown of a process that keeps the webhook redelivery gate waits for its hand-back
// (gateHandBackExitWait) and keeps shutdownExitReserve for the close of NATS after it. Both must
// end before Kubernetes kills the process: infra/gcp gives Dispatch dispatchStopGraceSeconds from
// SIGTERM, read here from infra's source, so a change to either side that breaks the fit fails
// here. A file that cannot be parsed, no constant of that name, or a value that is no whole
// number of seconds fails by name, since each is this check losing its other side.
func TestTheHandBackFitsTheStopGraceInfraGivesDispatch(t *testing.T) {
	t.Parallel()
	value, err := cmdtest.ConstValue(infraStopGraceRead, infraStopGraceName)
	if err != nil {
		t.Fatalf("read %s from %s: %v", infraStopGraceName, infraStopGracePath, err)
	}
	seconds, exact := constant.Int64Val(value)
	if !exact || seconds <= 0 {
		t.Fatalf("%s declares %s = %s, want a positive whole number of seconds", infraStopGracePath, infraStopGraceName, value)
	}
	infraStopGrace := time.Duration(seconds) * time.Second
	if need := gateHandBackExitWait + shutdownExitReserve; need > infraStopGrace {
		t.Errorf("the shutdown waits %s for the hand-back (gateStatementTimeout %s, gateRenewEvery %s, gateHandBackBound %s and a second) and keeps %s after it, %s in all, past the %s %s's %s gives Dispatch",
			gateHandBackExitWait, gateStatementTimeout, gateRenewEvery, gateHandBackBound, shutdownExitReserve, need, infraStopGrace, infraStopGracePath, infraStopGraceName)
	}
}

// A SIGTERM moves the hard exit out to gateHandBackExitWait while the redelivery gate runs, so the
// hand-back it starts can end; with no gate, or a gate already stopped, the exit stays at
// stopGrace less shutdownExitReserve.
func TestTheExitWaitsForTheHandBackOnlyWhileTheGateRuns(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, time.December, 24, 12, 0, 0, 0, time.UTC)
	stopped := make(chan struct{})
	close(stopped)
	for _, c := range []struct {
		name     string
		handBack <-chan struct{}
		want     time.Time
	}{
		{"no gate", nil, now.Add(stopGrace - shutdownExitReserve)},
		{"a stopped gate", stopped, now.Add(stopGrace - shutdownExitReserve)},
		{"a running gate", make(chan struct{}), now.Add(max(stopGrace-shutdownExitReserve, gateHandBackExitWait))},
	} {
		if got := exitDeadlineAt(now, c.handBack); !got.Equal(c.want) {
			t.Errorf("%s: a SIGTERM at %s arms the exit at %s, want %s", c.name, stampOf(now), stampOf(got), stampOf(c.want))
		}
	}
}

// The shutdown waits for the redelivery gate's hand-back after the intakes and before it
// deregisters and closes the pool, and gives up at the exit deadline. Here the hand-back never
// ends, the exit deadline is 300 ms after the shutdown starts, and the deregistration must come no
// sooner than that deadline, with the pool open until it.
func TestShutdownWaitsForTheRedeliveryHandBackUntilTheExitDeadline(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	documentService := docs.New(docs.Deps{Store: database, Events: events.NewBroker()})
	server := &http.Server{Handler: http.NotFoundHandler()}
	deregistered := make(chan time.Time, 1)
	poolOpen := make(chan error, 1)
	exitDeadline := time.Now().Add(300 * time.Millisecond)
	done := make(chan struct{})
	go func() {
		defer close(done)
		shutdown(clock.Real(), server, documentService, database.Pool, func() {}, func() {}, func() {
			_, err := database.Pool.Exec(context.Background(), "select 1")
			poolOpen <- err
			deregistered <- time.Now()
		}, nil, make(chan struct{}), httpDrainBeforeDocuments, exitDeadline, shutdownProbes(0))
	}()
	at := testwait.Receive(t, "the shutdown to deregister", deregistered)
	if at.Before(exitDeadline) {
		t.Errorf("the shutdown deregistered at %s, before the exit deadline %s, with the hand-back still running", stampOf(at), stampOf(exitDeadline))
	}
	if err := testwait.Receive(t, "the pool's answer at the deregistration", poolOpen); err != nil {
		t.Errorf("the pool was closed before the deregistration: %v", err)
	}
	testwait.Receive(t, "the shutdown to return", done)
}

func stampOf(at time.Time) string {
	if at.IsZero() {
		return "zero"
	}
	return at.UTC().Format(time.RFC3339Nano)
}
