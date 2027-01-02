package agentstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/topicmatch"
)

type controlResponder struct {
	replies atomic.Int32
	mu      sync.Mutex
	reply   string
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

func TestAReplayIsAnsweredUnderTheSessionsOwnGrant(t *testing.T) {
	const sessionID = "ses_replay"
	history := []byte(`{"v":1,"type":"replay","frames":[]}`)
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	responder := startControlResponder(t, uri, seeds[sessionID], sessionID, history)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	replay, err := agentstream.NewNATS(dispatch).Replay(ctx, sessionID)
	if err != nil || string(replay) != string(history) {
		t.Fatalf("Replay answered %q, %v; want the session's history %q", replay, err, history)
	}
	responder.mu.Lock()
	reply := responder.reply
	responder.mu.Unlock()
	if !topicmatch.SubjectContains(envoybustest.SessionReplies(sessionID), reply) {
		t.Fatalf("the replay asked on reply subject %q, which the session's grant entry %q does not admit", reply, envoybustest.SessionReplies(sessionID))
	}

	before := responder.replies.Load()
	inbox := dispatch.NewRespInbox()
	answers, err := dispatch.SubscribeSync(inbox)
	if err != nil {
		t.Fatalf("subscribe nats.go's own request inbox: %v", err)
	}
	requireUnanswered := func() {
		t.Helper()
		if pending, _, err := answers.Pending(); err != nil || pending != 0 {
			t.Fatalf("the request on nats.go's own request inbox holds %d answers, %v; want none, the session's answer refused", pending, err)
		}
	}
	if err := dispatch.PublishRequest(contracts.AgentStreamControlSubject(sessionID), inbox, []byte(`{"v":1,"type":"replay"}`)); err != nil {
		t.Fatalf("send the request on nats.go's own request inbox: %v", err)
	}
	refusals := testwait.Until(t, "the server to refuse the session's one answer on nats.go's request inbox (the refusals last read)", func() ([]string, bool) {
		requireUnanswered()
		refusals := responder.refusals()
		if len(refusals) > 1 {
			t.Fatalf("the server refused the session %v, want exactly its one answer on nats.go's request inbox", refusals)
		}
		return refusals, len(refusals) == 1
	})
	if refusal := refusals[0]; !strings.Contains(refusal, `Permissions Violation for Publish to "`+natsgo.InboxPrefix) {
		t.Fatalf("the server refused %q, want the answer on nats.go's request inbox", refusal)
	}
	if err := dispatch.Flush(); err != nil {
		t.Fatalf("read what the server had sent Dispatch by the refusal: %v", err)
	}
	requireUnanswered()
	if responder.replies.Load() != before+1 {
		t.Fatalf("the session heard %d requests after Replay, want the one", responder.replies.Load()-before)
	}
}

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
	startControlResponder(t, uri, seeds["ses_empty"], "ses_empty", nil)
	source := agentstream.NewNATS(dispatch)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if replay, err := source.Replay(ctx, "ses_nobody"); !errors.Is(err, agentstream.ErrNoResponder) || errors.Is(err, context.DeadlineExceeded) || replay != nil {
		t.Fatalf("a replay nobody listens for answered %q, %v; want ErrNoResponder and not the deadline", replay, err)
	}

	silentCtx, silentCancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer silentCancel()
	if replay, err := source.Replay(silentCtx, "ses_silent"); !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, agentstream.ErrNoResponder) || len(replay) != 0 {
		t.Fatalf("a replay a silent session holds answered %q, %v; want no history and the deadline error, not ErrNoResponder", replay, err)
	}

	if replay, err := source.Replay(ctx, "ses_empty"); err != nil || len(replay) != 0 {
		t.Fatalf("an explicitly empty replay answered %q, %v; want empty history and no error", replay, err)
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

func checkInterruptRoundTrip(t *testing.T, source *agentstream.NATS, sub *natsgo.Subscription, sessionID, turnID string, want []byte) {
	t.Helper()
	ctx := testwait.Context(t)
	type result struct {
		answer agentstream.Frame
		err    error
	}
	replied := make(chan result, 1)
	go func() {
		answer, err := source.Interrupt(ctx, ctx, sessionID, turnID, "person:ana@example.com")
		replied <- result{answer, err}
	}()
	request, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the interrupt request: %v", err)
	}
	if !topicmatch.SubjectContains(envoybustest.SessionReplies(sessionID), request.Reply) {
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
	if reply, err := source.Interrupt(ctx, ctx, "ses_nobody", "turn-1", "person:ana@example.com"); reply != nil || !errors.Is(err, agentstream.ErrNoResponder) {
		t.Fatalf("Interrupt without a subscriber = %q, %v, want no responder", reply, err)
	}
	fake := clocktest.New(time.Now())
	silentCtx, cancel := fake.WithTimeout(ctx, time.Second)
	defer cancel()
	result := make(chan error, 1)
	go func() {
		_, err := source.Interrupt(silentCtx, silentCtx, sessionID, "turn-1", "person:ana@example.com")
		result <- err
	}()
	if _, err := silent.NextMsgWithContext(ctx); err != nil {
		t.Fatalf("the silent session never received the request: %v", err)
	}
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
			continue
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

type dialerFunc func(network, address string) (net.Conn, error)

func (dial dialerFunc) Dial(network, address string) (net.Conn, error) { return dial(network, address) }

func TestANATSSourceIsMadeWhileItsConnectionDials(t *testing.T) {
	t.Parallel()
	var tries atomic.Int32
	dialing, release := make(chan struct{}), make(chan struct{})
	noAnswer := dialerFunc(func(string, string) (net.Conn, error) {
		if try := tries.Add(1); try >= 3 {
			if try == 3 {
				close(dialing)
			}
			<-release
		}
		return nil, errors.New("no answer")
	})
	conn, err := natsgo.Connect("nats://127.0.0.1:1,nats://127.0.0.1:2", natsgo.RetryOnFailedConnect(true), natsgo.SetCustomDialer(noAnswer))
	if err != nil {
		t.Fatalf("connect with every first try failed: %v", err)
	}
	t.Cleanup(func() {
		close(release)
		conn.Close()
	})
	testwait.Receive(t, "the connection to dial in the background", dialing)
	made := make(chan struct{})
	go func() {
		defer close(made)
		agentstream.NewNATS(conn)
	}()
	testwait.Receive(t, "the source to be made while that dial has no answer", made)
}

// An agent that stores its own message names the address for the log's answer, and can name the frames of another
// agent, which would then look alive.
func TestALiveViewTakesOnlyFramesOfItsProtocol(t *testing.T) {
	t.Parallel()
	_, url := testnats.Start(t)
	conn := testnats.Connect(t, url)
	frames := make(chan agentstream.Frame, 8)
	stop, err := agentstream.NewNATS(conn).Subscribe("ses_a", func(frame agentstream.Frame) { frames <- frame })
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	const own = `{"kind":"state","v":1}`
	for _, body := range []string{
		`{"stream":"ENVOY_NOTIFICATIONS","seq":5}`,
		`{"error":{"code":503,"err_code":10077,"description":"maximum messages exceeded"},"stream":"ENVOY_NOTIFICATIONS","seq":0}`,
		`{"v":2}`, `{"v":"1"}`, `null`, `1`, ``, own,
	} {
		if err := conn.Publish(contracts.AgentStreamFramesSubject("ses_a"), []byte(body)); err != nil {
			t.Fatal(err)
		}
	}
	if got := testwait.Receive(t, "the agent's own frame", frames); string(got) != own {
		t.Errorf("the view got %s first, want %s alone", got, own)
	}
}

func TestANATSSourceSignalsEachLossOfItsConnection(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	conn, err := natsgo.Connect(proxy.URL(), natsgo.ReconnectWait(time.Hour))
	if err != nil {
		t.Fatalf("connect through the proxy: %v", err)
	}
	t.Cleanup(conn.Close)
	source := agentstream.NewNATS(conn)
	lost := source.Disconnected("")
	select {
	case <-lost:
		t.Fatal("the loss signal closed while the connection was up")
	default:
	}

	proxy.Cut()
	testwait.Receive(t, "the loss signal to close once the connection was cut", lost)
	fresh := source.Disconnected("")
	select {
	case <-fresh:
		t.Fatal("the loss signal handed out after the loss is closed, want a fresh one the loss leaves open")
	default:
	}

	direct := testnats.Connect(t, url)
	closing := agentstream.NewNATS(direct).Disconnected("")
	direct.Close()
	testwait.Receive(t, "the loss signal to close once the connection closed while it was up", closing)
	select {
	case <-agentstream.NewNATS(direct).Disconnected(""):
	default:
		t.Fatal("the loss signal of a source over a closed connection is open, want it closed: the connection has no life left")
	}
}
