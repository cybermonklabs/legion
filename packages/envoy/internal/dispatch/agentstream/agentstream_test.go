package agentstream_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream"
	"github.com/sjawhar/envoy/internal/dispatch/agentstream/agentstreamtest"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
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

func requireInboxReply(t *testing.T, sessionID, reply string) {
	t.Helper()
	if !regexp.MustCompile(`^_INBOX\.[^.]+\.` + regexp.QuoteMeta(sessionID) + `\.[A-Z2-7]{26}$`).MatchString(reply) {
		t.Fatalf("the relay asked session %s on reply subject %q, want _INBOX.<id>.<session id>.<token>", sessionID, reply)
	}
}

func TestAReplayIsAnsweredUnderTheSessionsOwnGrant(t *testing.T) {
	const sessionID = "ses_replay"
	history := []byte(`{"v":1,"type":"replay","frames":[]}`)
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	responder := startControlResponder(t, uri, seeds[sessionID], sessionID, history)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	replay, err := agentstream.NewNATS(dispatch.SessionReplies).Replay(ctx, sessionID)
	if err != nil || string(replay) != string(history) {
		t.Fatalf("Replay answered %q, %v; want the session's history %q", replay, err, history)
	}
	responder.mu.Lock()
	reply := responder.reply
	responder.mu.Unlock()
	requireInboxReply(t, sessionID, reply)

	raw, err := natsgo.Connect(agentstreamtest.AsDispatch(t, uri))
	if err != nil {
		t.Fatalf("connect as Dispatch's user: %v", err)
	}
	t.Cleanup(raw.Close)
	before := responder.replies.Load()
	oldCtx, oldCancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer oldCancel()
	if answer, err := raw.RequestWithContext(oldCtx, contracts.AgentStreamControlSubject(sessionID), []byte(`{"v":1,"type":"replay"}`)); !errors.Is(err, context.DeadlineExceeded) {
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
	source := agentstream.NewNATS(dispatch.SessionReplies)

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

func TestARelayWithoutTheInboxFamilyAsksOnceAndGetsNoAnswer(t *testing.T) {
	const sessionID = "ses_ungranted"
	seed, public := testnats.User(t)
	hub := testnats.StartGranted(t, testnats.GrantedUser{Public: public, Grant: testnats.Grant{
		Publish:   testnats.GrantRules{Allow: []string{"agentstream.*.control"}},
		Subscribe: testnats.GrantRules{Allow: []string{agentstreamtest.InboxPrefix + ".>", "agentstream.*.frames"}},
	}})
	session := testnats.Connect(t, hub.AdminURL)
	asked := make(chan *natsgo.Msg, 16)
	if _, err := session.Subscribe(contracts.AgentStreamControlSubject(sessionID), func(request *natsgo.Msg) {
		asked <- request
		if request.Reply != "" {
			_ = request.Respond([]byte(`{"v":1}`))
		}
	}); err != nil {
		t.Fatal(err)
	}
	if err := session.Flush(); err != nil {
		t.Fatal(err)
	}
	logged := new(logtest.Buffer)
	logtest.SetDefault(t, slog.NewTextHandler(logged, nil))
	source := agentstream.NewNATS(agentstreamtest.Connect(t, hub.URL(), seed).SessionReplies)

	frames := make(chan agentstream.Frame, 1)
	stop, err := source.Subscribe(sessionID, func(frame agentstream.Frame) { frames <- frame })
	if err != nil {
		t.Fatal(err)
	}
	defer stop()
	if err := source.Watch(sessionID); err != nil {
		t.Fatal(err)
	}
	if watch := testwait.Receive(t, "the session to hear the watch", asked); string(watch.Data) != `{"v":1,"type":"watch"}` {
		t.Fatalf("the session heard %q, want the watch", watch.Data)
	}

	fake := clocktest.New(time.Now())
	for _, row := range []struct {
		kind string
		ask  func(context.Context) (agentstream.Frame, error)
		want error
	}{
		{"replay", func(ctx context.Context) (agentstream.Frame, error) { return source.Replay(ctx, sessionID) }, context.DeadlineExceeded},
		{"history", func(ctx context.Context) (agentstream.Frame, error) { return source.History(ctx, sessionID, "") }, context.DeadlineExceeded},
		{"interrupt", func(ctx context.Context) (agentstream.Frame, error) {
			return source.Interrupt(ctx, ctx, sessionID, "turn")
		}, agentstream.ErrNoAnswer},
	} {
		ctx, cancel := fake.WithTimeout(t.Context(), time.Second)
		type result struct {
			frame agentstream.Frame
			err   error
		}
		returned := make(chan result, 1)
		go func() {
			frame, err := row.ask(ctx)
			returned <- result{frame, err}
		}()
		requireInboxReply(t, sessionID, testwait.Receive(t, "the session to hear the "+row.kind, asked).Reply)
		if err := session.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := session.Publish(contracts.AgentStreamFramesSubject(sessionID), []byte("after the "+row.kind)); err != nil {
			t.Fatal(err)
		}
		if frame := testwait.Receive(t, "the session's frame at the relay", frames); string(frame) != "after the "+row.kind {
			t.Fatalf("the relay delivered %q after the %s, want the session's frame", frame, row.kind)
		}
		fake.Set(fake.Now().Add(time.Second))
		got := testwait.Receive(t, "the "+row.kind+" to end at its deadline", returned)
		cancel()
		if got.frame != nil || !errors.Is(got.err, row.want) || errors.Is(got.err, agentstream.ErrNoResponder) {
			t.Fatalf("%s = %q, %v; want no answer and %v", row.kind, got.frame, got.err, row.want)
		}
		if line := logged.Lines("request=" + row.kind); strings.Count(line, "reply_family=inbox") != 1 {
			t.Fatalf("the relay logged %q for the %s, want one line naming the inbox family", line, row.kind)
		}
	}
	if err := source.Watch(sessionID); err != nil {
		t.Fatal(err)
	}
	if watch := testwait.Receive(t, "the session to hear the last watch", asked); string(watch.Data) != `{"v":1,"type":"watch"}` {
		t.Fatalf("the session heard %q after the three requests, want the watch and no retry", watch.Data)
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
		answer, err := source.Interrupt(ctx, ctx, sessionID, turnID)
		replied <- result{answer, err}
	}()
	request, err := sub.NextMsgWithContext(ctx)
	if err != nil {
		t.Fatalf("read the interrupt request: %v", err)
	}
	requireInboxReply(t, sessionID, request.Reply)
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
	dispatch := agentstreamtest.Connect(t, agentstreamtest.AsDispatch(t, hold.URL()), "")
	t.Cleanup(hold.Release)
	source := agentstream.NewNATS(dispatch.SessionReplies)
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
	dispatch.HoldReconnectUntilEnded(t, hold)
	fake.Set(fake.Now().Add(time.Second))
	if err := testwait.Receive(t, "the stop deadline", result); !errors.Is(err, agentstream.ErrNoAnswer) {
		t.Fatalf("Interrupt with a silent subscriber = %v, want no answer", err)
	}
	dispatch.RequireLockHeld(t)
}

func TestTheStopShapesAreTheContractsFixtures(t *testing.T) {
	interrupts, answers := agentstreamtest.StopCases(t)
	const sessionID = "ses_contract"
	uri, dispatch, seeds := agentstreamtest.Hub(t, sessionID)
	sub := interruptSubscription(t, uri, seeds[sessionID], sessionID)
	source := agentstream.NewNATS(dispatch.SessionReplies)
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

func TestANATSSourceSignalsEachLossOfItsConnection(t *testing.T) {
	_, url := testnats.Start(t)
	proxy := testnats.StartProxy(t, url)
	relay := agentstreamtest.Connect(t, proxy.URL(), "")
	source := agentstream.NewNATS(relay.SessionReplies)
	losses := relay.FollowLosses(t)
	lost := source.Disconnected()
	select {
	case <-lost:
		t.Fatal("the loss signal closed while the connection was up")
	default:
	}

	proxy.Cut()
	testwait.Receive(t, "the loss signal to close once the connection was cut", lost)
	testwait.Receive(t, "the connection to report the loss the signal closed on", losses)
	fresh := source.Disconnected()
	select {
	case <-fresh:
		t.Fatal("the loss signal handed out after the loss is closed, want a fresh one the loss leaves open")
	default:
	}

	direct := agentstreamtest.Connect(t, url, "")
	closing := agentstream.NewNATS(direct.SessionReplies).Disconnected()
	direct.Close()
	testwait.Receive(t, "the loss signal to close once the connection closed while it was up", closing)
	select {
	case <-agentstream.NewNATS(direct.SessionReplies).Disconnected():
	default:
		t.Fatal("the loss signal of a source over a closed connection is open, want it closed: the connection has no life left")
	}
}
