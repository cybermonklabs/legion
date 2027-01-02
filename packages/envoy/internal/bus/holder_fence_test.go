package bus_test

import (
	"errors"
	"testing"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const (
	fencedSendMessage = "7a2d3c4b-5e6f-4a7b-8c9d-0e1f2a3b4c5d"
	fencedSendEpoch   = "receipt-v1-26e7bc18-8092-4c8f-aec8-25f9528cbe7e.09cfdc3a-615f-4751-b4b8-0a4a6ac331c8"
)

func writeMarker(t *testing.T, client *bus.Client, move bus.HolderMove, after uint64) uint64 {
	t.Helper()
	seq, err := client.WriteHolderMarker(testwait.Context(t), move, after)
	if err != nil || seq == 0 {
		t.Fatalf("write the marker %+v after %d: %d, %v", move, after, seq, err)
	}
	return seq
}

func readFence(t *testing.T, client *bus.Client, role string) bus.HolderFence {
	t.Helper()
	fence, err := client.ReadHolderFence(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read the fence of %s: %v", role, err)
	}
	return fence
}

func TestAHolderMarkerIsReadBackAsTheFence(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const role = "fence-reader"
	if fence := readFence(t, client, role); fence != (bus.HolderFence{Subject: bus.HolderFenceSubject(role)}) {
		t.Fatalf("the fence of a role with no marker = %+v, want its subject at sequence 0", fence)
	}
	move := bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: 1_000, GiveUpAt: 21_000}
	seq := writeMarker(t, client, move, 0)
	want := bus.HolderFence{Subject: bus.HolderFenceSubject(role), Sequence: seq, Next: "ses_b", GiveUpAt: 21_000}
	if fence := readFence(t, client, role); fence != want {
		t.Fatalf("the fence after one marker = %+v, want %+v", fence, want)
	}
	second := writeMarker(t, client, bus.HolderMove{Role: role, Previous: "ses_b", MovedAt: 2_000, GiveUpAt: 22_000}, seq)
	want = bus.HolderFence{Subject: bus.HolderFenceSubject(role), Sequence: second, GiveUpAt: 22_000}
	if fence := readFence(t, client, role); fence != want {
		t.Fatalf("the fence after a release = %+v, want %+v", fence, want)
	}
}

func TestOfTwoFirstMarkersOneLandsAndTheOtherIsRefusedAsMoved(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testwait.Context(t)
	const role = "fence-first-writers"
	if fence := readFence(t, client, role); fence.Sequence != 0 {
		t.Fatalf("the fence before any marker = %+v", fence)
	}
	first := writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
	if seq, err := client.WriteHolderMarker(ctx, bus.HolderMove{Role: role, Next: "ses_b", MovedAt: 1, GiveUpAt: 2}, 0); !errors.Is(err, bus.ErrHolderMoved) || seq != 0 {
		t.Fatalf("the second first marker = %d, %v; want a refusal wrapping ErrHolderMoved", seq, err)
	}
	if fence := readFence(t, client, role); fence.Sequence != first || fence.Next != "ses_a" {
		t.Fatalf("the fence after the race = %+v, want the first marker %d naming ses_a", fence, first)
	}
	if held := storedOn(t, client, bus.HolderFenceSubject(role)); held != 1 {
		t.Fatalf("the stream holds %d markers of %s, want 1", held, role)
	}
}

func TestAMarkerAfterAStaleSequenceIsRefusedAsMoved(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	ctx := testwait.Context(t)
	const role = "fence-stale-writer"
	first := writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
	second := writeMarker(t, client, bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: 3, GiveUpAt: 4}, first)
	if seq, err := client.WriteHolderMarker(ctx, bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_c", MovedAt: 3, GiveUpAt: 4}, first); !errors.Is(err, bus.ErrHolderMoved) || seq != 0 {
		t.Fatalf("a marker after the stale sequence %d = %d, %v; want a refusal wrapping ErrHolderMoved", first, seq, err)
	}
	if fence := readFence(t, client, role); fence.Sequence != second || fence.Next != "ses_b" {
		t.Fatalf("the fence after the stale write = %+v, want %d naming ses_b", fence, second)
	}
}

func TestAMarkerWhoseBodyIsNoMoveIsAnError(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const role = "fence-unreadable"
	if _, err := client.JS().Publish(bus.HolderFenceSubject(role), []byte("not a move")); err != nil {
		t.Fatal(err)
	}
	if fence, err := client.ReadHolderFence(testwait.Context(t), role); err == nil {
		t.Fatalf("the fence of an unreadable marker = %+v, want an error", fence)
	}
}

func fencedKept(t *testing.T, client *bus.Client, role, event string, fence bus.HolderFence) (bus.StoredAck, error) {
	t.Helper()
	item := keptEnvelope(role, event)
	return client.PublishFencedAsKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(item.DedupeKey, role), bus.Keep{}, fence)
}

func TestAFencedCopyIsStoredWhileTheFenceIsTheLastMarker(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const role = "fence-kept-current"
	writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
	ack, err := fencedKept(t, client, role, "current-1", readFence(t, client, role))
	if err != nil || ack.Duplicate || ack.Sequence == 0 {
		t.Fatalf("a copy under the current fence = %+v, %v; want it stored", ack, err)
	}
	if held := storedOn(t, client, bus.KeptRoleSubject(role)); held != 1 {
		t.Fatalf("the stream holds %d copies on %s, want 1", held, bus.KeptRoleSubject(role))
	}
}

func TestAFencedCopyIsRefusedOnceAMarkerCameAfterTheRead(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const role = "fence-kept-moved"
	first := writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
	fence := readFence(t, client, role)
	writeMarker(t, client, bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: 3, GiveUpAt: 4}, first)
	if ack, err := fencedKept(t, client, role, "moved-1", fence); !errors.Is(err, bus.ErrHolderMoved) {
		t.Fatalf("a copy under the fence read before the move = %+v, %v; want a refusal wrapping ErrHolderMoved", ack, err)
	}
	if held := storedOn(t, client, bus.KeptRoleSubject(role)); held != 0 {
		t.Fatalf("the stream holds %d copies on %s after the refusal, want 0", held, bus.KeptRoleSubject(role))
	}
}

// With no marker the fence is sequence 0 on the marker subject: a copy is stored while the role has
// no marker, and refused once a first marker lands between the read and the publish.
func TestAFenceOfNoMarkerRefusesACopyAfterTheFirstMarker(t *testing.T) {
	t.Parallel()
	client := keptClient(t)
	const role = "fence-kept-first"
	empty := readFence(t, client, role)
	if empty.Sequence != 0 || empty.Subject != bus.HolderFenceSubject(role) {
		t.Fatalf("the fence of a role with no marker = %+v", empty)
	}
	if ack, err := fencedKept(t, client, role, "first-1", empty); err != nil || ack.Sequence == 0 {
		t.Fatalf("a copy while the role has no marker = %+v, %v; want it stored", ack, err)
	}
	writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
	if ack, err := fencedKept(t, client, role, "first-2", empty); !errors.Is(err, bus.ErrHolderMoved) {
		t.Fatalf("a copy under the empty fence after the first marker = %+v, %v; want a refusal wrapping ErrHolderMoved", ack, err)
	}
	if held := storedOn(t, client, bus.KeptRoleSubject(role)); held != 1 {
		t.Fatalf("the stream holds %d copies on %s, want only the one before the marker", held, bus.KeptRoleSubject(role))
	}
}

func onEachHub(t *testing.T, check func(t *testing.T, client *bus.Client, clustered bool)) {
	t.Run("one server", func(t *testing.T) {
		t.Parallel()
		check(t, keptClient(t), false)
	})
	t.Run("three servers", func(t *testing.T) {
		t.Parallel()
		cluster := testnats.StartCluster(t, 3)
		client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
		if err != nil {
			t.Fatalf("connect to the cluster: %v", err)
		}
		t.Cleanup(client.Close)
		check(t, client, true)
	})
}

func TestAClusterRefusesWritesUnderAFenceThatAMarkerMovedPast(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	client, err := bus.ConnectOwningStream(cluster.URLs(), bus.WithReplicas(3))
	if err != nil {
		t.Fatalf("connect to the cluster: %v", err)
	}
	t.Cleanup(client.Close)
	ctx := testwait.Context(t)
	const role, session = "fence-cluster", "ses_fence_cluster"
	empty := readFence(t, client, role)
	first := writeMarker(t, client, bus.HolderMove{Role: role, Next: session, MovedAt: 1, GiveUpAt: 2}, 0)
	if seq, err := client.WriteHolderMarker(ctx, bus.HolderMove{Role: role, Next: "ses_other", MovedAt: 1, GiveUpAt: 2}, 0); !errors.Is(err, bus.ErrHolderMoved) || seq != 0 {
		t.Fatalf("a second first marker = %d, %v; want a refusal wrapping ErrHolderMoved", seq, err)
	}
	if ack, err := fencedKept(t, client, role, "cluster-empty", empty); !errors.Is(err, bus.ErrHolderMoved) {
		t.Fatalf("a copy under the fence of no marker after the first marker = %+v, %v; want a refusal wrapping ErrHolderMoved", ack, err)
	}
	fence := readFence(t, client, role)
	writeMarker(t, client, bus.HolderMove{Role: role, Previous: session, Next: "ses_other", MovedAt: 3, GiveUpAt: 4}, first)
	if seq, err := client.WriteHolderMarker(ctx, bus.HolderMove{Role: role, Previous: session, Next: "ses_third", MovedAt: 3, GiveUpAt: 4}, first); !errors.Is(err, bus.ErrHolderMoved) || seq != 0 {
		t.Fatalf("a marker after the stale sequence %d = %d, %v; want a refusal wrapping ErrHolderMoved", first, seq, err)
	}
	if ack, err := fencedKept(t, client, role, "cluster-moved", fence); !errors.Is(err, bus.ErrHolderMoved) {
		t.Fatalf("a copy under the fence read before the move = %+v, %v; want a refusal wrapping ErrHolderMoved", ack, err)
	}
	if ack, err := fencedSend(t, client, session, "cluster-moved", fence); !errors.Is(err, bus.ErrHolderMoved) {
		t.Fatalf("a send under the fence read before the move = %+v, %v; want a refusal wrapping ErrHolderMoved", ack, err)
	}
	if held := storedOn(t, client, bus.KeptRoleSubject(role)); held != 0 {
		t.Fatalf("the cluster holds %d copies on %s after the refusals, want 0", held, bus.KeptRoleSubject(role))
	}
	if held := storedOn(t, client, contracts.LegacyAgentSubject(session)); held != 0 {
		t.Fatalf("the cluster holds %d sends to %s after the refusal, want 0", held, session)
	}
	if ack, err := fencedKept(t, client, role, "cluster-current", readFence(t, client, role)); err != nil || ack.Sequence == 0 || ack.Duplicate {
		t.Fatalf("a copy under the current fence = %+v, %v; want it stored", ack, err)
	}
}

func staleRepeat(t *testing.T, clustered bool, stored bus.StoredAck) func(bus.StoredAck, error) {
	return func(repeat bus.StoredAck, err error) {
		t.Helper()
		if clustered {
			if err != nil || !repeat.Duplicate || repeat.Sequence != stored.Sequence {
				t.Fatalf("the repeat under the stale fence on a cluster = %+v, %v; want Duplicate of sequence %d", repeat, err, stored.Sequence)
			}
			return
		}
		if !errors.Is(err, bus.ErrHolderMoved) {
			t.Fatalf("the repeat under the stale fence on one server = %+v, %v; want a refusal wrapping ErrHolderMoved", repeat, err)
		}
	}
}

// A repeat of a stored copy under a fence that a marker moved past stores no second copy, but its
// answer depends on the hub. One server checks the expected last sequence of the marker subject
// before the message id, and refuses the repeat as moved though the stream holds the first copy. A
// cluster checks the message id first, and answers Duplicate of the first copy. Under the fence read
// again, both answer Duplicate of the first copy.
func TestARepeatOfAStoredCopyUnderAStaleFenceStoresNoSecondCopy(t *testing.T) {
	t.Parallel()
	onEachHub(t, func(t *testing.T, client *bus.Client, clustered bool) {
		const role = "fence-kept-repeat"
		first := writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_a", MovedAt: 1, GiveUpAt: 2}, 0)
		fence := readFence(t, client, role)
		stored, err := fencedKept(t, client, role, "repeat-1", fence)
		if err != nil || stored.Sequence == 0 {
			t.Fatalf("the first copy = %+v, %v", stored, err)
		}
		writeMarker(t, client, bus.HolderMove{Role: role, Previous: "ses_a", Next: "ses_b", MovedAt: 3, GiveUpAt: 4}, first)
		staleRepeat(t, clustered, stored)(fencedKept(t, client, role, "repeat-1", fence))
		repeat, err := fencedKept(t, client, role, "repeat-1", readFence(t, client, role))
		if err != nil || !repeat.Duplicate || repeat.Sequence != stored.Sequence {
			t.Fatalf("the repeat under the fresh fence = %+v, %v; want Duplicate of sequence %d", repeat, err, stored.Sequence)
		}
		if held := storedOn(t, client, bus.KeptRoleSubject(role)); held != 1 {
			t.Fatalf("the stream holds %d copies on %s, want 1", held, bus.KeptRoleSubject(role))
		}
	})
}

func fencedSend(t *testing.T, client *bus.Client, session, event string, fence bus.HolderFence) (bus.StoredAck, error) {
	t.Helper()
	subject := contracts.LegacyAgentSubject(session)
	item := contracts.AgentSendEnvelope(session, event, contracts.Message{Source: "dispatch", Text: "A review of the branch."})
	item.Topic = subject
	return client.PublishEnrolledDirectSendFenced(testwait.Context(t), subject, item, bus.KeyedMsgID(item, subject),
		listenerwire.DirectSend{MessageID: fencedSendMessage, Attempt: 1}, fencedSendEpoch, fence)
}

func TestAFencedDirectSendFollowsTheMarkers(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, role, session string
		send                func(t *testing.T, client *bus.Client, role, session string) error
	}{
		{"current", "fence-send-current", "ses_send_current", func(t *testing.T, client *bus.Client, role, session string) error {
			writeMarker(t, client, bus.HolderMove{Role: role, Next: session, MovedAt: 1, GiveUpAt: 2}, 0)
			ack, err := fencedSend(t, client, session, "send-current", readFence(t, client, role))
			if err != nil || ack.Sequence == 0 || ack.Duplicate {
				t.Fatalf("a send under the current fence = %+v, %v; want it stored", ack, err)
			}
			return nil
		}},
		{"moved", "fence-send-moved", "ses_send_moved", func(t *testing.T, client *bus.Client, role, session string) error {
			first := writeMarker(t, client, bus.HolderMove{Role: role, Next: session, MovedAt: 1, GiveUpAt: 2}, 0)
			fence := readFence(t, client, role)
			writeMarker(t, client, bus.HolderMove{Role: role, Previous: session, Next: "ses_other", MovedAt: 3, GiveUpAt: 4}, first)
			_, err := fencedSend(t, client, session, "send-moved", fence)
			return err
		}},
		{"first marker after an empty fence", "fence-send-first", "ses_send_first", func(t *testing.T, client *bus.Client, role, session string) error {
			empty := readFence(t, client, role)
			writeMarker(t, client, bus.HolderMove{Role: role, Next: "ses_other", MovedAt: 1, GiveUpAt: 2}, 0)
			_, err := fencedSend(t, client, session, "send-first", empty)
			return err
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			client := keptClient(t)
			err := row.send(t, client, row.role, row.session)
			held := storedOn(t, client, contracts.LegacyAgentSubject(row.session))
			if row.name == "current" {
				if held != 1 {
					t.Fatalf("the stream holds %d sends to %s, want 1", held, row.session)
				}
				return
			}
			if !errors.Is(err, bus.ErrHolderMoved) || held != 0 {
				t.Fatalf("a send under a fence the markers moved past = %v with %d stored; want a refusal wrapping ErrHolderMoved and nothing stored", err, held)
			}
		})
	}
}

func TestARepeatOfAStoredDirectSendUnderAStaleFenceStoresNoSecondSend(t *testing.T) {
	t.Parallel()
	onEachHub(t, func(t *testing.T, client *bus.Client, clustered bool) {
		const role, session = "fence-send-repeat", "ses_send_repeat"
		first := writeMarker(t, client, bus.HolderMove{Role: role, Next: session, MovedAt: 1, GiveUpAt: 2}, 0)
		fence := readFence(t, client, role)
		stored, err := fencedSend(t, client, session, "send-repeat", fence)
		if err != nil || stored.Sequence == 0 {
			t.Fatalf("the first send = %+v, %v", stored, err)
		}
		writeMarker(t, client, bus.HolderMove{Role: role, Previous: session, Next: "ses_other", MovedAt: 3, GiveUpAt: 4}, first)
		staleRepeat(t, clustered, stored)(fencedSend(t, client, session, "send-repeat", fence))
		repeat, err := fencedSend(t, client, session, "send-repeat", readFence(t, client, role))
		if err != nil || !repeat.Duplicate || repeat.Sequence != stored.Sequence {
			t.Fatalf("the repeat under the fresh fence = %+v, %v; want Duplicate of sequence %d", repeat, err, stored.Sequence)
		}
		if held := storedOn(t, client, contracts.LegacyAgentSubject(session)); held != 1 {
			t.Fatalf("the stream holds %d sends to %s, want 1", held, session)
		}
	})
}
