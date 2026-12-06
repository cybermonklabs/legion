package privacy

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type outputBoundaryReader struct{}

func (outputBoundaryReader) ProjectPrivacy(context.Context, string) (dispatch.Privacy, error) {
	return dispatch.Privacy{Project: "ACME", State: dispatch.PrivacyPrivate}, nil
}

func TestAReadIsPublishedOnlyAfterItsOutputBoundaryIsAcknowledged(t *testing.T) {
	t.Parallel()
	entered, release := make(chan struct{}), make(chan struct{})
	gate := New("ACME", outputBoundaryReader{}, Options{OnRead: func(Read) { close(entered); <-release }})
	finished := make(chan Read, 1)
	go func() { finished <- gate.Refresh(testwait.Context(t)) }()
	testwait.Receive(t, "the independent output observer receives the read", entered)
	if !gate.Last().At.IsZero() {
		close(release)
		t.Fatal("Last published a read before its output boundary was acknowledged")
	}
	close(release)
	read := testwait.Receive(t, "the acknowledged privacy read", finished)
	if read.Err != nil || gate.Last().Privacy.State != dispatch.PrivacyPrivate {
		t.Fatalf("acknowledged read was not published: %+v", read)
	}
}

func TestOutputStopCancelsAnInFlightInsertAndKeepsTheEarlierDeadline(t *testing.T) {
	t.Parallel()
	gate := NewOutputGate(OutputOptions{StopAfter: time.Second, AttemptTimeout: time.Hour})
	inFlight, finish := gate.attempt()
	gate.Stop()
	testwait.Receive(t, "the stop cancels the store operation already in flight", inFlight.Done())
	finish()
	first := gate.state().stop
	gate.Stop()
	if !gate.state().stop.Equal(first) {
		t.Fatal("a later child exit extended an earlier stop's deadline")
	}
	retry, cancel := gate.attempt()
	defer cancel()
	deadline, ok := retry.Deadline()
	if !ok || !deadline.Equal(first.Add(time.Second)) {
		t.Fatalf("retry deadline = %v, %v; want the original stop plus StopAfter", deadline, ok)
	}
}

func TestAnUnchangedOutputReadDoesNotCancelAHealthyStoreCall(t *testing.T) {
	t.Parallel()
	gate := NewOutputGate(OutputOptions{AttemptTimeout: time.Hour})
	read := Read{At: time.Now(), Privacy: dispatch.Privacy{State: dispatch.PrivacyPrivate}}
	gate.Observe(read)
	attempt, cancel := gate.attempt()
	defer cancel()
	gate.Observe(read)
	if err := attempt.Err(); err != nil {
		t.Fatalf("an unchanged private read cancelled a healthy store operation: %v", err)
	}
	read.Privacy.State = dispatch.PrivacyPublic
	gate.Observe(read)
	testwait.Receive(t, "a changed output policy cancels the old store wait", attempt.Done())
}
