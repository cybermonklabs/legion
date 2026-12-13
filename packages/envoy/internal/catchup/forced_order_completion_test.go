//go:build odatrace && unix

package catchup_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/topology"
)

// A quorum acknowledgement does not mean that every stream copy has applied the item.
// Holding both followers' apply makes a reader on either one report nothing pending even
// though the leader stored the item before the tail capture. Ending there would make the
// library account for the tail without ever receiving the item.
//
// nats-server randomly places R1 readers; reads placed on the leader do not exercise the
// lag. Thirty independent placements all on the leader have probability 3^-30.
const completionReaders = 30

func TestForcedOrderAReadSendsACapturedItemItsReadersCopyHasNotApplied(t *testing.T) {
	// Not parallel: testnats.Hook installs the process-wide server hook.
	const session = "ses_catchup_read_completion"
	const replies = "_INBOX_envoy.operator.read-completion"
	cluster := testnats.StartCatchupCluster(t, testnats.CatchupClusterConfig{
		ResponseThreshold: time.Duration(listenerwire.CatchupResponseThresholdDefaultMs) * time.Millisecond,
		SessionIDs:        []string{session},
	})
	catchuptest.CreateStores(t, cluster)
	operator := cluster.Connect(t, 0, cluster.Operator)
	js, err := jetstream.New(operator, testnats.RequestTimeout(t))
	if err != nil {
		t.Fatalf("open the operator's JetStream: %v", err)
	}

	var mu sync.Mutex
	answers := map[string]listenerwire.CatchupCatchupAnswer{}
	framed := map[string]uint64{}
	received := map[string]native.Frame{}
	var undecoded error
	if _, err := operator.Subscribe(replies+".>", func(msg *natsgo.Msg) {
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupCatchupAnswer](msg.Data)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			undecoded = fmt.Errorf("the answer on %s does not decode: %w", msg.Subject, err)
			return
		}
		answers[answer.RequestID] = answer
	}); err != nil {
		t.Fatalf("subscribe to the reads' answers: %v", err)
	}
	live := native.SessionLivePrefix + session + ".>"
	if _, err := operator.Subscribe(live, func(msg *natsgo.Msg) {
		frame, err := native.DecodeFrame(msg.Header)
		mu.Lock()
		defer mu.Unlock()
		if err != nil {
			undecoded = fmt.Errorf("the frame on %s does not decode: %w", msg.Subject, err)
			return
		}
		received[frame.CatchupRequestID] = frame
	}); err != nil {
		t.Fatalf("subscribe to the read's frames: %v", err)
	}
	if err := operator.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the operator's subscription: %v", err)
	}
	cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, replies+".answer")
	catchuptest.StartWith(t, cluster, func(config *catchup.Config) {
		catchup.SetHooks(config, catchup.Hooks{Framed: func(_ context.Context, request listenerwire.CatchupQueuedRequest, seq uint64) {
			mu.Lock()
			defer mu.Unlock()
			framed[request.Request.RequestID] = seq
		}})
	})

	stream, err := js.Stream(testwait.Context(t), native.MailboxStream)
	if err != nil {
		t.Fatalf("read %s: %v", native.MailboxStream, err)
	}
	info, err := stream.Info(testwait.Context(t))
	if err != nil {
		t.Fatalf("read %s's information: %v", native.MailboxStream, err)
	}
	leader := cluster.Member(info.Cluster.Leader)
	if leader < 0 {
		t.Fatalf("no member of the cluster leads %s: %+v", native.MailboxStream, info.Cluster)
	}
	contextID := id.New() + id.New()
	mailbox, err := native.SessionMailboxSubject(session, contextID)
	if err != nil {
		t.Fatal(err)
	}
	cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, native.SessionLivePrefix+session+"."+contextID)
	hooks := testnats.Hook(t)
	var held []*testnats.Hold
	for member := range cluster.Servers {
		if member != leader {
			held = append(held, hooks.Hold(testnats.StreamApply, testnats.OnServer(cluster.Servers[member]), testnats.Stream(native.MailboxStream), testnats.Subject(mailbox)))
		}
	}
	writer := catchuptest.NewWriter(t, cluster)
	stored := writer.SessionCopy(catchuptest.SessionCopy{SessionID: session, ContextID: contextID, Data: []byte(`{"copy":"the followers have not applied"}`)})
	for _, hold := range held {
		if reached := hold.Reached(t); reached.Seq != stored {
			t.Fatalf("the hold parked the apply of stream sequence %d (%s), want %d, the copy the leader acknowledged", reached.Seq, reached, stored)
		}
	}
	leaderRead := []testnats.Match{testnats.OnServer(cluster.Servers[leader]), testnats.Subject("$JS.API.STREAM.MSG.GET." + native.MailboxStream)}

	for reader := 1; reader <= completionReaders; reader++ {
		requestID := id.New()
		mark := hooks.Mark()
		cursor := uint64(0)
		writer.QueuedRequest(listenerwire.CatchupQueuedRequest{
			SessionID:    session,
			ContextID:    contextID,
			Request:      listenerwire.CatchupCatchupRequest{RequestID: requestID, MailboxSeq: &cursor},
			ReplySubject: replies + "." + requestID,
			ReceivedAt:   time.Now(),
		})
		// Read hook events before framed state: a leader-hosted reader publishes the frame
		// before any leader check, so an earlier framed-state sample could mistake it for lag.
		lagging := testwait.Until(t, "the read's answer, or its read of the leader with the copy unframed", func() (bool, bool) {
			asked := len(hooks.Events(testnats.APIWorker, append(leaderRead, testnats.After(mark))...)) != 0
			mu.Lock()
			_, answered := answers[requestID]
			unframed := framed[requestID] < stored
			mu.Unlock()
			return asked && unframed, answered || asked && unframed
		})
		if lagging {
			for _, hold := range held {
				hold.Release()
			}
		}
		answer := testwait.Until(t, "the read's answer", func() (listenerwire.CatchupCatchupAnswer, bool) {
			mu.Lock()
			defer mu.Unlock()
			if undecoded != nil {
				t.Fatal(undecoded)
			}
			answer, ok := answers[requestID]
			return answer, ok
		})
		if answer.Result == nil {
			t.Fatalf("read %d was answered %+v, want a result", reader, answer)
		}
		if result := answer.Result; result.TailSeq != stored || result.LastFrameSeq != stored || result.BoundEnded {
			t.Fatalf("read %d answered tail %d with last frame %d and bound_ended %t, want tail %d with the copy at %d as its last frame: the leader stored and acknowledged that copy before the read captured its tail",
				reader, result.TailSeq, result.LastFrameSeq, result.BoundEnded, stored, stored)
		}
		frame := testwait.Until(t, "the captured copy on the wire", func() (native.Frame, bool) {
			mu.Lock()
			defer mu.Unlock()
			if undecoded != nil {
				t.Fatal(undecoded)
			}
			frame, ok := received[requestID]
			return frame, ok
		})
		if frame.Sequence != stored || frame.LastSequence != 0 || frame.Subject != mailbox || frame.Kind != native.FrameKindCatchup {
			t.Fatalf("the read delivered %+v, want captured copy %d of %s chained from 0", frame, stored, mailbox)
		}
		if lagging {
			t.Logf("read %d's reader sat on a copy that had not applied %d: the read asked the leader, waited, and sent it once the copies applied it", reader, stored)
			return
		}
		// A read's answer comes before its request's acknowledgement, and the context's next
		// request is refused while the queue still holds this one.
		testwait.Until(t, "the read's request to leave the queue", func() (uint64, bool) {
			queue, err := js.Stream(testwait.Context(t), topology.CatchupRequestsStream)
			if err != nil {
				t.Fatalf("read %s: %v", topology.CatchupRequestsStream, err)
			}
			state, err := queue.Info(testwait.Context(t))
			if err != nil {
				t.Fatalf("read %s's information: %v", topology.CatchupRequestsStream, err)
			}
			return state.State.Msgs, state.State.Msgs == 0
		})
	}
	t.Fatalf("each of %d readers sat on the leader's copy of %s, which holds the copy: no read showed the order", completionReaders, native.MailboxStream)
}
