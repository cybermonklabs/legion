//go:build natslive

package catchup_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/natsversion"
)

func TestAnAnswerWhoseFinalPermissionCheckExpiresSendsNothing(t *testing.T) {
	r := newRig(t, rigConfig{})
	check := holdHubCheck(t, natsversion.HubRule{})
	defer check.release()
	logs := &logLines{}
	type heldAnswer struct {
		ctx context.Context
		run uint64
	}
	held, released := make(chan heldAnswer, 1), make(chan struct{})
	release := sync.OnceFunc(func() { close(released) })
	defer release()
	var armed atomic.Bool
	a := r.start("answer-deadline", 0, replicaConfig{
		hubGate: check.gate,
		logger:  slog.New(slog.NewJSONHandler(logs, nil)),
		hooks: catchup.Hooks{TextsPublishing: func(ctx context.Context) {
			if armed.CompareAndSwap(true, false) {
				held <- heldAnswer{ctx: ctx, run: goroutinetest.ID()}
				<-released
			}
		}},
	})
	c := r.contextOf(1, rigSession, 0)
	c.registered(alphaTopic)
	subject := c.subject(listenerwire.CatchupVerbTexts)
	request := listenerwire.CatchupTextsRequest{RequestID: newRequestID(), Digests: topicDigests(t, []string{alphaTopic})}
	baseline, err := c.conn.RequestWithContext(testnats.Context(t), subject, encode(t, request))
	if err != nil {
		t.Fatal(err)
	}
	answer, err := listenerwire.DecodeCatchupTextsAnswer(baseline.Data, request)
	if err != nil || answer.Result == nil || !slices.Equal(answer.Result.Texts, []string{alphaTopic}) {
		t.Fatalf("the healthy texts request answered %+v (%v), want alpha's text", answer, err)
	}
	c.awaitTextsIdle()
	published := len(a.subjects(t))
	request.RequestID = newRequestID()
	armed.Store(true)
	replies := answerHubRequest(t, c.conn, subject, encode(t, request))
	pending := testwait.Receive(t, "the admitted texts answer after its last read", held)
	check.arm(a.service)
	checked := make(chan bool, 1)
	checkContext := testnats.Context(t)
	go func() { checked <- catchup.MayStoreForTest(checkContext, a.service) }()
	testwait.Receive(t, "another hub check to hold the permission turn", check.checking)
	if !catchup.HubCheckHoldsForTest(a.service) {
		t.Fatal("the held check replaced the last passing hub verdict before the answer waited")
	}
	release()
	testwait.Until(t, "the admitted answer to wait in its final permission check", func() (string, bool) {
		stack, live := goroutinetest.Trace(pending.run)
		if !live {
			t.Fatal("the admitted answer returned before reaching its final permission check")
		}
		return stack, parkedAt(stack, "select", ".(*Service).checkHub(") && strings.Contains(stack, ".(*Service).holdAnswer(")
	})
	if err := pending.ctx.Err(); err != nil {
		t.Fatalf("the admitted answer's caller ended before its permission check expired: %v", err)
	}
	testwait.Until(t, "the answer's own permission bound to end its handler while the other check stays held", func() (string, bool) {
		stack, live := goroutinetest.Trace(pending.run)
		return stack, !live
	})
	if err := catchup.FlushForTest(testnats.Context(t), a.service); err != nil {
		t.Fatal(err)
	}
	for _, sent := range a.subjects(t)[published:] {
		if strings.HasPrefix(sent, listenerwire.CatchupImportReplyPrefix) {
			t.Fatalf("the replica published an answer after its final permission check expired: %s", sent)
		}
	}
	select {
	case got := <-replies:
		t.Fatalf("the caller received an answer after its final permission check expired: %+v", got)
	default:
	}
	if !catchup.HubCheckHoldsForTest(a.service) {
		t.Fatal("the held check refused the hub instead of leaving the final permission check unfinished")
	}
	logs.mu.Lock()
	refused := false
	for line := range strings.Lines(logs.buf.String()) {
		var fields map[string]any
		if json.Unmarshal([]byte(line), &fields) == nil && fields["msg"] == "catch-up answer failed" && fields["subject"] == subject && fields["error"] == context.DeadlineExceeded.Error() {
			refused = true
			break
		}
	}
	logs.mu.Unlock()
	if !refused {
		t.Fatal("the final permission check ended without reporting its own deadline")
	}
	check.release()
	if !testwait.Receive(t, "the passing hub check after the answer was withheld", checked) {
		t.Fatal("the released hub check refused a healthy replica")
	}
}

func TestAnAnswerCancelledDuringItsPostCheckDecisionSendsNothing(t *testing.T) {
	r := newSendingRigLife(t, testnats.AnswerCapped, catchup.Hooks{}, nil, 30*time.Second)
	r.sender(t)
	leaseServes(t, r)
	subject := queuedReplies + ".answer-check-deadline." + newRequestID()
	recipient, err := r.operator.SubscribeSync(subject)
	if err != nil {
		t.Fatal(err)
	}
	defer recipient.Unsubscribe()
	if err := r.operator.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	sent, err := catchup.SendCheckedAnswerForTest(testnats.Context(t), r.p.service, bus.SubjectWrite{Subject: subject, Data: []byte("healthy")}, func() bool { return true })
	if err != nil || !sent {
		t.Fatalf("the healthy checked answer was not sent: %t (%v)", sent, err)
	}
	if err := catchup.FlushSendingForTest(testnats.Context(t), r.p.service); err != nil {
		t.Fatal(err)
	}
	baseline, err := recipient.NextMsgWithContext(testnats.Context(t))
	if err != nil || string(baseline.Data) != "healthy" {
		t.Fatalf("the healthy checked answer reached its recipient as %v (%v)", baseline, err)
	}
	before := len(r.wire.sent())
	ctx, cancel := context.WithCancel(testnats.Context(t))
	defer cancel()
	decided := false
	sent, err = catchup.SendCheckedAnswerForTest(ctx, r.p.service, bus.SubjectWrite{Subject: subject, Data: []byte("expired")}, func() bool {
		decided = true
		cancel()
		return true
	})
	sendErr := err
	if err := catchup.FlushSendingForTest(testnats.Context(t), r.p.service); err != nil {
		t.Fatal(err)
	}
	for _, publish := range r.wire.sent()[before:] {
		if publish.subject == subject {
			t.Fatal("the sending socket published an answer after its post-check decision cancelled the outer context")
		}
	}
	if pending, _, err := recipient.Pending(); err != nil || pending != 0 {
		t.Fatalf("the recipient holds %d answers after the post-check decision cancelled the outer context (%v)", pending, err)
	}
	if !decided {
		t.Fatal("the checked answer ended before its post-check decision")
	}
	if sent || !errors.Is(sendErr, context.Canceled) {
		t.Fatalf("the checked answer returned sent=%t, error=%v after its post-check decision cancelled the outer context", sent, sendErr)
	}
}
