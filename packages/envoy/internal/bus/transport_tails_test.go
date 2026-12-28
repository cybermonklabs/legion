package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func releasing(r *transportReservation) {
	if r != nil {
		r.release()
	}
}

func TestAStoppedTransportOwnerAdmitsOnlyARunningReservationsDescendants(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var tails transportTails
		ancestor := tails.admit(context.Background())
		if ancestor == nil {
			t.Fatal("a fresh transport owner refused its first lower call")
		}
		defer releasing(ancestor)
		joined := make(chan struct{})
		go func() {
			tails.join()
			close(joined)
		}()
		synctest.Wait()
		if late := tails.admit(context.Background()); late != nil {
			late.release()
			t.Fatal("the stopped transport owner admitted a launch no running reservation holds")
		}
		var other transportTails
		foreign := other.admit(context.Background())
		crossed := tails.admit(foreign.within(context.Background()))
		foreign.release()
		if crossed != nil {
			crossed.release()
			t.Fatal("the stopped transport owner admitted a launch another owner's reservation holds")
		}
		descendant := tails.admit(ancestor.within(context.Background()))
		defer releasing(descendant)
		if descendant == nil {
			t.Fatal("the stopped transport owner refused a descendant its running reservation launched")
		}
		ancestor.release()
		ancestor.release()
		synctest.Wait()
		select {
		case <-joined:
			t.Fatal("the transport join returned before the descendant its ancestor launched")
		default:
		}
		if orphan := tails.admit(ancestor.within(context.Background())); orphan != nil {
			orphan.release()
			t.Fatal("the stopped transport owner admitted a launch under a reservation that had returned")
		}
		descendant.release()
		synctest.Wait()
		select {
		case <-joined:
		default:
			t.Fatal("the transport join did not return after the descendant's actual return")
		}
	})
}

func TestCapturedTransportJoinKeepsItsConnectionWhenTheClientChanges(t *testing.T) {
	t.Parallel()
	client := exitCloseClient(t, testnats.URL(t))
	captured := client.Connection()
	request := retainRequest(context.Background(), captured)
	if request.tail == nil {
		t.Fatal("the bus lower call acquired no exact-connection transport reservation")
	}
	returnRequest := sync.OnceFunc(request.returned)
	t.Cleanup(returnRequest)
	closeIt, release, joinTransport := client.CaptureClose()
	if unrelated := retainRequest(context.Background(), captured); !unrelated.refused {
		unrelated.returned()
		t.Fatal("the captured connection admitted a lower call no running reservation launched")
	}
	child := retainRequest(request.context(context.Background()), nil)
	if child.refused || child.tail == nil {
		t.Fatal("the captured connection refused a descendant its running lower call launched")
	}
	returnChild := sync.OnceFunc(child.returned)
	t.Cleanup(returnChild)
	other := testnats.Connect(t, testnats.URL(t))
	client.mu.Lock()
	client.Conn = other
	client.mu.Unlock()
	t.Cleanup(func() {
		client.mu.Lock()
		client.Conn = captured
		client.mu.Unlock()
	})
	joiner, joined := callExitClose(t, joinTransport)
	t.Cleanup(func() {
		returnRequest()
		returnChild()
		testwait.ReceiveInCleanup(t, "the captured owner's join", joined)
	})
	awaitExitCloseFrame(t, joiner, ".(*transportTails).join(", joined)
	release()
	closeIt()
	awaitExitCloseFrame(t, joiner, ".(*transportTails).join(", joined)
	if err := other.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("the capture's release affected another connection: %v", err)
	}
	returnRequest()
	awaitExitCloseFrame(t, joiner, ".(*transportTails).join(", joined)
	returnChild()
	testwait.Receive(t, "the captured owner's join after the descendant's actual return", joined)
	run := startBounded(transportContext(context.Background(), captured), func() (int, error) { return 1, nil })
	got := testwait.Receive(t, "the late lower call's answer", run.answers)
	if !errors.Is(got.err, nats.ErrConnectionClosed) || got.value != 0 {
		t.Fatalf("a late lower call on the joined connection answered %d, %v; want its refusal, nats.ErrConnectionClosed", got.value, got.err)
	}
	admitted := false
	testwait.Returns(t, "an invocation's late lower call on the joined connection to be refused", func() {
		RetainRequests(transportContext(context.Background(), captured), func(ctx context.Context) {
			late := retainRequest(ctx, nil)
			admitted = !late.refused
			if admitted {
				late.returned()
			}
		})
	})
	if admitted {
		t.Fatal("the joined connection admitted an invocation's lower call that no running reservation launched")
	}
}

func TestCapturedReleaseDoesNotCloseACredentialProbeSocket(t *testing.T) {
	t.Parallel()
	client := exitCloseClient(t, testnats.URL(t))
	conn := client.Connection()
	dialer := conn.Opts.CustomDialer.(*severableDialer)
	probe, err := nats.Connect(conn.ConnectedUrl(), nats.SetCustomDialer(dialer.ProbeDialer()))
	if err != nil {
		t.Fatalf("open a credential probe through its borrowed dialer: %v", err)
	}
	t.Cleanup(probe.Close)
	closeIt, release, joinTransport := client.CaptureClose()
	if err := dialer.Reconnect(conn); !errors.Is(err, errStopped) {
		t.Fatalf("a credential reconnect after capture and before the transport join = %v, want errStopped", err)
	}
	release()
	closeIt()
	joinTransport()
	if err := probe.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("captured publisher release closed the credential probe's independent socket: %v", err)
	}
}
