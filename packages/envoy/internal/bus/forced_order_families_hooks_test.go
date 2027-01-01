//go:build odatrace && testhooks

package bus

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderARestartKilledBeforeItsCreateDeliversEveryMessageAfterRecoveryInAnotherProcess(t *testing.T) {
	forEachTopology(t, aRestartKilledBeforeItsCreate)
}

func aRestartKilledBeforeItsCreate(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	s := r.pendingSession(t, "ses_forced_killed_restart")
	r.leavePullWaiting(t, s.id, s.start)
	killed := errors.New("the process was killed before its create")
	var fired atomic.Int32
	r.consumers.SetCreateFault(func(string) error {
		fired.Add(1)
		return killed
	})
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := r.consumers.RestartAtFloor(ctx, s.id, []string{s.agent})
		return err
	}); !errors.Is(err, killed) {
		t.Fatalf("the restart = %v, want the kill", err)
	}
	if fired.Load() == 0 {
		t.Fatal("control: the kill never reached a create, so the row interrupts nothing")
	}
	r.consumers.Close()
	other := forcedProcess(t, r.urls)
	var recovered SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		recovered, err = other.Ensure(ctx, s.id, []string{s.agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	got := deliveredAfter(t, s.pulledAt, s.seqs[forcedAcked:], func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, recovered, s.id) })
	requireDeliveredFrom(t, got, s.seqs[forcedAcked:], s.seqs, "the consumer the other process recovered")
}

// If this test fails because it is brittle, delete it.
//
//nolint:paralleltest // it installs the server's forced-order hook (testnats.Hook, through forcedorder.Start in newForcedRig), a process-wide CompareAndSwap that refuses a second test hooking the server at once.
func TestForcedOrderAPausedCreatorThatFinishesAfterAnotherProcessRegisteredCreatesNoNameTwice(t *testing.T) {
	forEachTopology(t, aPausedCreator)
}

func aPausedCreator(t *testing.T, topo forcedTopology) {
	r := newForcedRig(t, topo)
	ctx := testwait.Context(t)
	mark := r.Hooks.Mark()
	id := "ses_forced_paused_creator"
	agent := contracts.LegacyAgentSubject(id)
	seqs := r.publish(t, agent, forcedMessages)
	reached, release := make(chan string, 1), make(chan struct{})
	r.consumers.SetCreateFault(func(name string) error {
		reached <- name
		<-release
		return nil
	})
	first := make(chan error, 1)
	go func() {
		first <- madeAgainOnceBack(ctx, func() error {
			_, err := r.consumers.Ensure(ctx, id, []string{agent}, seqs[0])
			return err
		})
	}()
	name := testwait.Receive(t, "control: the first creator to reach its create", reached)
	t.Logf("the first creator is paused in its create of %s", name)
	other := forcedProcess(t, r.urls)
	var registered SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		registered, err = other.Ensure(ctx, id, []string{agent}, seqs[0])
		return err
	}); err != nil {
		t.Fatalf("the other process's registration: %v", err)
	}
	close(release)
	err := testwait.Receive(t, "the paused creator to answer once released", first)
	t.Logf("the paused creator answered %v once released", err)
	forcedCleanup(t, other, id)
	creates, _ := r.requestsAfter(t, mark, r.consumers.client.Connection(), other.client.Connection())
	if twice := createdTwice(creates); twice != "" {
		t.Fatalf("%s was sent to the server's create twice: %v", twice, creates)
	}
	if names := r.streamConsumerNames(t); len(names) != 1 || names[0] != forcedName(registered, id) {
		t.Fatalf("the stream holds %v, want the one consumer %s", names, forcedName(registered, id))
	}
	got := delivered(t, seqs, func(ctx context.Context) (*SessionPull, error) { return forcedPull(t, ctx, other, registered, id) })
	requireDelivered(t, got, seqs, "the session's one consumer")
}
