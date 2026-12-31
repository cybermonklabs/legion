package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// indexSend is a role send of item for rig's role, vouched for, as the publish route makes one before
// it checks the role's lane for an older kept copy (roleSend.behindKept).
func indexSend(t *testing.T, rig *keptDrainRig, item contracts.Envelope) *roleSend {
	t.Helper()
	return &roleSend{d: &listenerDeps{delivery: &rig.cfg}, ctx: testwait.Context(t), role: rig.role, item: item, vouched: &vouchedSend{envelope: item}}
}

// laneReadTap records the reads of stored messages that the server receives: the sequences read
// alone, and how many reads named a subject to search from a sequence (next_by_subj).
type laneReadTap struct {
	conn      *natsgo.Conn
	sub       *natsgo.Subscription
	mu        sync.Mutex
	handled   int64
	exact     []uint64
	bySubject int
}

func tapLaneReads(t *testing.T, url string) *laneReadTap {
	t.Helper()
	tap := &laneReadTap{conn: testnats.Connect(t, url)}
	t.Cleanup(tap.conn.Close)
	sub, err := tap.conn.Subscribe("$JS.API.STREAM.MSG.GET."+bus.Stream, func(msg *natsgo.Msg) {
		var request struct {
			Seq   uint64          `json:"seq"`
			Next  string          `json:"next_by_subj"`
			Last  string          `json:"last_by_subj"`
			Start json.RawMessage `json:"start_time"`
		}
		decoded := json.Unmarshal(msg.Data, &request) == nil
		tap.mu.Lock()
		defer tap.mu.Unlock()
		tap.handled++
		if decoded && request.Next != "" {
			tap.bySubject++
		}
		if decoded && request.Seq != 0 && request.Next == "" && request.Last == "" && len(request.Start) == 0 {
			tap.exact = append(tap.exact, request.Seq)
		}
	})
	if err != nil {
		t.Fatalf("watch the stored-message reads: %v", err)
	}
	tap.sub = sub
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the stored-message reads: %v", err)
	}
	return tap
}

// settled waits until the tap has recorded every read the server sent it, and answers how many
// reads of seq alone and how many reads by subject it recorded.
func (tap *laneReadTap) settled(t *testing.T, seq uint64) (exact, bySubject int) {
	t.Helper()
	if err := tap.conn.Flush(); err != nil {
		t.Fatalf("flush the watch of the stored-message reads: %v", err)
	}
	testwait.Until(t, "the tap to record every stored-message read the server sent it", func() (string, bool) {
		pending, _, pendingErr := tap.sub.Pending()
		delivered, deliveredErr := tap.sub.Delivered()
		tap.mu.Lock()
		handled := tap.handled
		tap.mu.Unlock()
		return fmt.Sprintf("%d pending, %d delivered, %d recorded (%v, %v)", pending, delivered, handled, pendingErr, deliveredErr),
			pendingErr == nil && deliveredErr == nil && pending == 0 && delivered == handled
	})
	tap.mu.Lock()
	defer tap.mu.Unlock()
	for _, read := range tap.exact {
		if read == seq {
			exact++
		}
	}
	return exact, tap.bySubject
}

// TestARoleSendReadsTheCopyTheIndexNamesAtItsSequence keeps the send's own copy on its role's lane,
// then a later copy, and gives the listener an index that names both. The send's check for an older
// kept copy must read its own copy at its sequence alone, with no read by subject, find it and let
// the send proceed. The control row publishes no index: with two copies on the lane, the same check
// walks the kept messages by subject (NextKeptMessage), so the tap can tell the two reads apart.
func TestARoleSendReadsTheCopyTheIndexNamesAtItsSequence(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		indexed bool
	}{
		{name: "the index names the send's copy", indexed: true},
		{name: "control: no index"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "send-index-named")
			ctx := testwait.Context(t)
			own, seq := rig.keep(t, rig.role, "the send's own copy")
			_, laterSeq := rig.keep(t, rig.role, "a later copy")
			if row.indexed {
				publishIndexNaming(t, rig.cfg, keptLane{role: rig.role}, seq, laterSeq)
			}
			tap := tapLaneReads(t, rig.harness.client.Conn.ConnectedUrl())
			send := indexSend(t, rig, own)

			older, err := send.readOlderKept(ctx)
			exact, bySubject := tap.settled(t, seq)
			if err != nil || older != nil {
				t.Fatalf("the send's check of its lane answered %+v, %v; want no older copy and no error: the lane's next copy is the send's own", older, err)
			}
			if behind := send.behindKept(ctx); behind {
				t.Fatalf("the send waits behind %+v, want it to proceed: the lane's next copy is its own", send.older)
			}
			if !row.indexed {
				if bySubject == 0 {
					t.Fatalf("UNKNOWN: with no index the server received no read of the lane by subject (%d reads of %d alone), so the tap cannot tell a read by subject from one at the sequence", exact, seq)
				}
				return
			}
			if exact == 0 || bySubject != 0 {
				t.Fatalf("the server received %d reads of the named copy's sequence %d alone and %d reads by subject; want at least one read at the sequence and none by subject", exact, seq, bySubject)
			}
		})
	}
}

// TestARoleSendPassesOverACopyTheStreamGaveUp names two copies of the send's role in the index and
// deletes the first from the stream, with its keep time over, so that the index read answers it as a
// gap (keptGap, given up missing). The send's check must pass over the gap, as the sweep's wake check
// does (keptLaneWakesItsRole), and find the second copy as the older one it waits behind. The control
// row deletes nothing: the check finds the first copy.
func TestARoleSendPassesOverACopyTheStreamGaveUp(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		gone bool
	}{
		{name: "the first named copy left the stream", gone: true},
		{name: "control: the first named copy stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "send-index-gap")
			ctx := testwait.Context(t)
			client := rig.harness.client
			rig.keep(t, rig.role+"-before", "a copy before the lane")
			_, firstSeq := rig.keep(t, rig.role, "the first named copy")
			_, secondSeq := rig.keep(t, rig.role, "the second named copy")
			publishIndexNaming(t, rig.cfg, keptLane{role: rig.role}, firstSeq, secondSeq)
			first, err := client.StoredMessageAtInTurn(ctx, firstSeq)
			if err != nil {
				t.Fatalf("read the first named copy at %d: %v", firstSeq, err)
			}
			if row.gone {
				if err := client.JS().DeleteMsg(bus.Stream, firstSeq, natsgo.Context(ctx)); err != nil {
					t.Fatalf("delete the first named copy at %d: %v", firstSeq, err)
				}
				over := first.Time.Add(maxRoleKeepWindow + time.Minute)
				rig.cfg.now = func() time.Time { return over }
			}
			send := indexSend(t, rig, listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, "the send."+id.New()))

			older, err := send.readOlderKept(ctx)
			want := firstSeq
			if row.gone {
				want = secondSeq
			}
			if err != nil || older == nil || older.stored.Sequence != want {
				t.Fatalf("the send's check of its lane answered %+v, %v; want the older copy at %d", older, err, want)
			}
		})
	}
}

// TestARoleSendWaitsAtACopyTheLeaderCannotRead names two copies of the send's role in the index
// and deletes the first from the stream while its keep time runs, with the stream's first sequence
// below it, so the index read answers that the leader holds nothing there and nothing shows that
// the copy left (keptCopyUnread). The drain waits at such a copy; the send must wait too: it is
// behind the copy, and it does not pass the lane over as it does for a message NATS lists and
// cannot read (passUnreadKept). The control row deletes nothing: the check finds the copy itself.
func TestARoleSendWaitsAtACopyTheLeaderCannotRead(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		unread bool
	}{
		{name: "the leader holds nothing at the named copy", unread: true},
		{name: "control: the named copy stands"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newKeptDrainRig(t, "send-index-unread")
			ctx := testwait.Context(t)
			client := rig.harness.client
			rig.keep(t, rig.role+"-before", "a copy before the lane")
			_, seq := rig.keep(t, rig.role, "the named copy")
			_, laterSeq := rig.keep(t, rig.role, "a later copy")
			publishIndexNaming(t, rig.cfg, keptLane{role: rig.role}, seq, laterSeq)
			if row.unread {
				if err := client.JS().DeleteMsg(bus.Stream, seq, natsgo.Context(ctx)); err != nil {
					t.Fatalf("delete the named copy at %d: %v", seq, err)
				}
				if _, first, _, err := client.StreamPosition(ctx); err != nil || first >= seq {
					t.Fatalf("UNKNOWN: after the delete the stream's first sequence is %d (%v), want below the named copy at %d", first, err, seq)
				}
			}
			send := indexSend(t, rig, listenerTestEnvelope(contracts.RoleTopicPrefix+rig.role, "the send."+id.New()))
			if !row.unread {
				// behindKept would start a drain of the lane here; the check it runs is readOlderKept.
				older, err := send.readOlderKept(ctx)
				if err != nil || older == nil || older.stored.Sequence != seq {
					t.Fatalf("the send's check of its lane answered %+v, %v; want the older copy at %d", older, err, seq)
				}
				return
			}

			behind := send.behindKept(ctx)
			var unread *keptCopyUnread
			if !behind || send.older == nil || send.warnedUnread || !errors.As(send.older.err, &unread) {
				t.Fatalf("the send's check answered behind=%v with %+v and passed the lane over=%v; want it behind the named copy with a keptCopyUnread error, not passed over", behind, send.older, send.warnedUnread)
			}
		})
	}
}
