package agentstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestResetAnswersLeavesNoSessionAnswering(t *testing.T) {
	m := agentstream.NewMemory()
	ctx := context.Background()
	frame := agentstream.Frame(`{"type":"fixture"}`)
	m.SetReplay("s1", frame)
	m.SetResponder("s2", true)
	m.SetHistory("s1", "c1", frame)
	m.SetInterrupt("s1", frame)

	if replay, err := m.Replay(ctx, "s1", nil); err != nil || !slices.Equal(replay, frame) {
		t.Fatalf("Replay(s1) before reset = %q, %v; want %q and no error", replay, err, frame)
	}
	if replay, err := m.Replay(ctx, "s2", nil); err != nil || len(replay) != 0 {
		t.Fatalf("Replay(s2) before reset = %q, %v; want an empty answer and no error", replay, err)
	}
	if history, err := m.History(ctx, "s1", "c1"); err != nil || !slices.Equal(history, frame) {
		t.Fatalf("History before reset = %q, %v; want %q and no error", history, err, frame)
	}
	if interrupt, err := m.Interrupt(ctx, ctx, "s1", "turn-1"); err != nil || !slices.Equal(interrupt, frame) {
		t.Fatalf("Interrupt before reset = %q, %v; want %q and no error", interrupt, err, frame)
	}

	m.ResetAnswers()

	for _, sessionID := range []string{"s1", "s2"} {
		if replay, err := m.Replay(ctx, sessionID, nil); !errors.Is(err, agentstream.ErrNoResponder) {
			t.Errorf("Replay(%q) after reset = %q, %v; want ErrNoResponder", sessionID, replay, err)
		}
	}
	if history, err := m.History(ctx, "s1", "c1"); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("History after reset = %q, %v; want ErrNoResponder", history, err)
	}
	if interrupt, err := m.Interrupt(ctx, ctx, "s1", "turn-1"); !errors.Is(err, agentstream.ErrNoResponder) {
		t.Errorf("Interrupt after reset = %q, %v; want ErrNoResponder", interrupt, err)
	}

	// A responder the next row seeds without a replay answers with no frame, not the one the
	// reset cleared.
	m.SetResponder("s1", true)
	if replay, err := m.Replay(ctx, "s1", nil); err != nil || len(replay) != 0 {
		t.Errorf("Replay(s1) after reset and a new responder = %q, %v; want an empty answer and no error", replay, err)
	}
}

// controlResponder is a session on its control subject, answering every replay request with
// history, as both plugins do; refused records each publish the server refused it.
type controlResponder struct {
	replies atomic.Int32
	mu      sync.Mutex
	reply   string
	request string
	refused []string
}

func startControlResponder(t *testing.T, uri, seed, sessionID string, history []byte) *controlResponder {
	t.Helper()
	responder := &controlResponder{}
	conn, err := testnats.ConnectSeed(t, uri, seed, natsgo.ErrorHandler(func(_ *natsgo.Conn, _ *natsgo.Subscription, err error) {
		responder.mu.Lock()
		defer responder.mu.Unlock()
		responder.refused = append(responder.refused, err.Error())
	}))
	if err != nil {
		t.Fatalf("connect as session %s: %v", sessionID, err)
	}
	t.Cleanup(conn.Close)
	if _, err := conn.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(msg *natsgo.Msg) {
		if msg.Reply == "" {
			return
		}
		responder.mu.Lock()
		responder.reply = msg.Reply
		responder.request = string(msg.Data)
		responder.mu.Unlock()
		responder.replies.Add(1)
		_ = msg.Respond(history)
	}); err != nil {
		t.Fatalf("subscribe the control subject of %s: %v", sessionID, err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the subscription: %v", err)
	}
	return responder
}

func (r *controlResponder) refusals() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.refused)
}

// A session holding only its own grant answers Dispatch's replay request, which asks on a reply
// subject naming that session (bus.SessionReplySubject), and Replay returns the history. The
// control is the request Replay made before, on nats.go's own request inbox: the same session's
// answer to it is refused by the server and the request waits out its deadline, so the grant the
// session holds is one that would keep its history from the viewer had Replay not moved.
func TestAReplayIsAnsweredUnderTheSessionsOwnGrant(t *testing.T) {
	const sessionID = "ses_replay"
	history := []byte(`{"v":1,"type":"replay","frames":[]}`)
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	responder := startControlResponder(t, uri, seeds[sessionID], sessionID, history)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	replay, err := agentstream.NewNATS(dispatch).Replay(ctx, sessionID, []string{"plan", "subagents"})
	if err != nil || string(replay) != string(history) {
		t.Fatalf("Replay answered %q, %v; want the session's history %q", replay, err, history)
	}
	responder.mu.Lock()
	request := responder.request
	responder.mu.Unlock()
	if want := `{"v":1,"type":"replay","frames":["plan","subagents"]}`; request != want {
		t.Fatalf("the replay request was %s, want %s: the viewer's state frames named", request, want)
	}
	responder.mu.Lock()
	reply := responder.reply
	responder.mu.Unlock()
	if !bus.SubjectContains(bus.SessionReplies(sessionID), reply) {
		t.Fatalf("the replay asked on reply subject %q, which the session's grant entry %q does not admit", reply, bus.SessionReplies(sessionID))
	}

	before := responder.replies.Load()
	oldCtx, oldCancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer oldCancel()
	if answer, err := dispatch.RequestWithContext(oldCtx, contracts.AgentStreamControlSubject(sessionID), []byte(`{"v":1,"type":"replay"}`)); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the request on nats.go's own inbox answered %v, %v; want its deadline, the session's answer refused", answer, err)
	}
	refusals := testwait.Until(t, "the server to refuse the session's one answer on nats.go's request inbox (the refusals last read)", func() ([]string, bool) {
		refusals := responder.refusals()
		if len(refusals) > 1 {
			t.Fatalf("the server refused the session %v, want exactly its one answer on nats.go's request inbox", refusals)
		}
		return refusals, len(refusals) == 1
	})
	if refusal := refusals[0]; !strings.Contains(refusal, `Permissions Violation for Publish to "`+natsgo.InboxPrefix) {
		t.Fatalf("the server refused %q, want the answer on nats.go's request inbox", refusal)
	}
	// Read only now: the request's deadline can pass before the session's callback runs, and the
	// refusal above comes after that callback counted the request and answered it.
	if responder.replies.Load() != before+1 {
		t.Fatalf("the session heard %d requests after Replay, want the one", responder.replies.Load()-before)
	}
}

// No subscriber, a subscriber that stays silent, and a subscriber that sends an empty reply have
// distinct answers on Replay's own reply subject. The relay retries the first two and accepts the
// last as empty history.
func TestAReplayDistinguishesNoResponderTimeoutAndEmptyReply(t *testing.T) {
	uri, dispatch, seeds := agentstreamtest.Hub(t, "ses_silent", "ses_empty")
	silent, err := testnats.ConnectSeed(t, uri, seeds["ses_silent"])
	if err != nil {
		t.Fatalf("connect the silent session: %v", err)
	}
	t.Cleanup(silent.Close)
	if _, err := silent.SubscribeSync(contracts.AgentStreamControlSubject("ses_silent")); err != nil {
		t.Fatalf("subscribe the silent session: %v", err)
	}
	if err := silent.Flush(); err != nil {
		t.Fatalf("flush the silent session: %v", err)
	}
	responder := startControlResponder(t, uri, seeds["ses_empty"], "ses_empty", nil)
	source := agentstream.NewNATS(dispatch)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if replay, err := source.Replay(ctx, "ses_nobody", nil); !errors.Is(err, agentstream.ErrNoResponder) || errors.Is(err, context.DeadlineExceeded) || replay != nil {
		t.Fatalf("a replay nobody listens for answered %q, %v; want ErrNoResponder and not the deadline", replay, err)
	}

	silentCtx, silentCancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer silentCancel()
	if replay, err := source.Replay(silentCtx, "ses_silent", nil); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, agentstream.ErrNoResponder) || len(replay) != 0 {
		t.Fatalf("a replay a silent session holds answered %q, %v; want no history and the deadline error, not ErrNoResponder", replay, err)
	}

	if replay, err := source.Replay(ctx, "ses_empty", nil); err != nil || len(replay) != 0 {
		t.Fatalf("an explicitly empty replay answered %q, %v; want empty history and no error", replay, err)
	}
	responder.mu.Lock()
	request := responder.request
	responder.mu.Unlock()
	if want := `{"v":1,"type":"replay"}`; request != want {
		t.Fatalf("a replay that names no state frame asked %s, want %s, as an older relay asks", request, want)
	}
}

func interruptSubscription(t *testing.T, uri, seed, sessionID string) *natsgo.Subscription {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, uri, seed)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	sub, err := conn.SubscribeSync(contracts.AgentStreamControlSubject(sessionID))
	if err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	return sub
}

func TestAnInterruptIsAnsweredUnderTheSessionsOwnGrant(t *testing.T) {
	const sessionID = "ses_interrupt"
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	sub := interruptSubscription(t, uri, seeds[sessionID], sessionID)
	checkInterruptRoundTrip(t, agentstream.NewNATS(dispatch), sub, sessionID, "turn-1",
		[]byte(`{"v":1,"type":"interrupt","turnId":"turn-1"}`))
}

func checkInterruptRoundTrip(t *testing.T, source *agentstream.NATS, sub *natsgo.Subscription, sessionID, turnID string, want []byte) {
	t.Helper()
	ctx := testwait.Context(t)
	type result struct {
		answer agentstream.Frame
		err    error
	}
	replied := make(chan result, 1)
	go func() {
		answer, err := source.Interrupt(ctx, ctx, sessionID, turnID)
		replied <- result{answer, err}
	}()
	request, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the interrupt request: %v", err)
	}
	if !bus.SubjectContains(bus.SessionReplies(sessionID), request.Reply) {
		t.Fatalf("reply subject %q is outside the session's grant", request.Reply)
	}
	var gotJSON, wantJSON any
	if json.Unmarshal(request.Data, &gotJSON) != nil || json.Unmarshal(want, &wantJSON) != nil || !reflect.DeepEqual(gotJSON, wantJSON) {
		t.Fatalf("interrupt = %s, want %s", request.Data, want)
	}
	const answer = `{"v":1,"outcome":"stopped","withdrawn":[],"extra":1}`
	if err := request.Respond([]byte(answer)); err != nil {
		t.Fatal(err)
	}
	got := testwait.Receive(t, "the answer on the session's granted reply subject", replied)
	if string(got.answer) != answer || got.err != nil {
		t.Fatalf("Interrupt answered %q, %v, want %s", got.answer, got.err, answer)
	}
}

func TestAnInterruptNobodyAnswersIsNoResponderOrNoAnswer(t *testing.T) {
	const sessionID = "ses_silent"
	uri, _, seeds := agentstreamtest.Hub(t, sessionID)
	silent := interruptSubscription(t, uri, seeds[sessionID], sessionID)
	hold := testnats.StartHandshakeHold(t, uri)
	dispatch, err := natsgo.Connect(hold.URL(), natsgo.UserInfo("dispatch", "dispatch"))
	if err != nil {
		t.Fatalf("connect Dispatch through the handshake hold: %v", err)
	}
	t.Cleanup(dispatch.Close)
	t.Cleanup(hold.Release)
	source := agentstream.NewNATS(dispatch)
	ctx := testwait.Context(t)
	if reply, err := source.Interrupt(ctx, ctx, "ses_nobody", "turn-1"); reply != nil || !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("Interrupt without a subscriber = %q, %v, want no responder", reply, err)
	}
	fake := clocktest.New(time.Now())
	silentCtx, cancel := fake.WithTimeout(ctx, time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := source.Interrupt(silentCtx, silentCtx, sessionID, "turn-1")
		result <- err
	}()
	if _, err := silent.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("the silent session never received the request: %v", err)
	}
	// The request is waiting for a reply. Hold the connection lock before ending its wait.
	hold.HoldReconnectUntilEnded(t, dispatch)
	fake.Set(fake.Now().Add(time.Second))
	if err := testwait.Receive(t, "the stop deadline", result); !errors.Is(err, agentstream.ErrNoAnswer) {
		t.Fatalf("Interrupt with a silent subscriber = %v, want no answer", err)
	}
	testnats.RequireLockHeld(t, dispatch)
}

func TestTheStopShapesAreTheContractsFixtures(t *testing.T) {
	interrupts, answers := agentstreamtest.StopCases(t)
	const sessionID = "ses_contract"
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	sub := interruptSubscription(t, uri, seeds[sessionID], sessionID)
	source := agentstream.NewNATS(dispatch)
	for _, row := range interrupts {
		if !row.Valid {
			continue // Dispatch writes only the supported version, type and turn ID.
		}
		t.Run(row.Name, func(t *testing.T) {
			var input struct{ TurnID string }
			if err := json.Unmarshal(row.Value, &input); err != nil || !agentstream.ValidTurnID(input.TurnID) {
				t.Fatalf("decode turn ID in fixture %q: %v", row.Value, err)
			}
			checkInterruptRoundTrip(t, source, sub, sessionID, input.TurnID, row.Value)
		})
	}
	for _, row := range answers {
		t.Run(row.Name, func(t *testing.T) {
			got, ok := agentstream.ParseInterruptAnswer(agentstream.Frame(row.Value))
			if ok != row.Valid {
				t.Fatalf("accepted = %t for %s, want %t", ok, row.Value, row.Valid)
			}
			if row.Valid {
				var want agentstream.InterruptAnswer
				if err := json.Unmarshal(row.Value, &want); err != nil || !reflect.DeepEqual(got, want) {
					t.Fatalf("decoded = %+v, want %+v (%v)", got, want, err)
				}
			}
		})
	}
	if _, ok := agentstream.ParseInterruptAnswer(agentstream.Frame(`{"v":1,"outcome":"nothing_to_stop","extension":null}`)); !ok {
		t.Fatal("an unrelated extension made the answer invalid")
	}
}

// A session answers the history request for an image's cursor with one piece of the image's bytes,
// as each publisher writes it (`AgentStreamImagePiece`, packages/contracts/src/agent-stream-tools.ts):
// at its largest, the base64 the publishers fit in a history page's budget and a cursor at the
// cursor bound. The relay answers 409 to anything ValidHistoryPage refuses, so a piece it refuses
// is a picture no viewer can draw.
func TestAnImagePieceIsAHistoryPageTheRelayPasses(t *testing.T) {
	const sessionID = "ses_picture"
	data := strings.Repeat("QUJD", (contracts.AgentStreamHistoryBytes-1024)/4)
	next := strings.Repeat("c", contracts.AgentStreamHistoryCursorBytes)
	for name, piece := range map[string]string{
		"a piece before another": `{"frames":[],"image":{"data":"` + data + `","next":"` + next + `"},"kind":"history","session_id":"` + sessionID + `","v":1}`,
		"the last piece":         `{"frames":[],"image":{"data":"` + data + `"},"kind":"history","session_id":"` + sessionID + `","v":1}`,
	} {
		if !agentstream.ValidHistoryPage(agentstream.Frame(piece), sessionID) {
			t.Errorf("%s: ValidHistoryPage refuses the piece a publisher writes", name)
		}
	}
}

// A NATS source closes the channel Disconnected handed out once its connection is lost: from then
// until nats.go has subscribed again on a new connection, a frame a session publishes reaches no
// subscription. A later call gets a fresh channel, which that loss leaves open. A close is a loss
// too, also one that comes straight from connected, as nats.go closes a connection for a server
// error it does not know; and a connection closed for good has no life left, so every later call
// gets a closed channel rather than one that a following of the closed connection would hold open.
//
// The cut ends the connection's read, after which nats.go waits a whole ReconnectWait before it
// redials (doReconnect, nats.go v1.55.0): an hour, so no failed redial reports a second loss while
// the row reads the fresh channel.
func TestANATSSourceSignalsEachLossOfItsConnection(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn, err := natsgo.Connect(proxy.URL(), natsgo.ReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	source := agentstream.NewNATS(conn)
	lost := source.Disconnected()
	select {
	case <-lost:
		t.Fatal("the loss signal closed while the connection was up")
	default:
	}

	proxy.Cut()
	testwait.Receive(t, "the loss signal to close once the connection was cut", lost)
	fresh := source.Disconnected()
	select {
	case <-fresh:
		t.Fatal("the loss signal handed out after the loss is closed, want a fresh one the loss leaves open")
	default:
	}

	direct := testnats.Connect(t, url)
	closing := agentstream.NewNATS(direct).Disconnected()
	direct.Close()
	testwait.Receive(t, "the loss signal to close once the connection closed while it was up", closing)
	select {
	case <-agentstream.NewNATS(direct).Disconnected():
	default:
		t.Fatal("the loss signal of a source over a closed connection is open, want it closed: the connection has no life left")
	}
}
