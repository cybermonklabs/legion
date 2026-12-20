package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

// sendMaybeStoredAnswers holds the listener's answers to the sends of
// TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored, by its row's name: the test of that
// name in internal/dispatch/envoy has Dispatch's client read each, so the client is held to the
// wire this listener writes. The test compares the whole file with the rows it answered, so a row
// whose subtest is gone fails it rather than staying for Dispatch's test to read. -update writes
// it (testdata/README.md).
const sendMaybeStoredAnswers = "testdata/send-maybe-stored-answers.json"

// sentAnswer is one answer of the send route as sendMaybeStoredAnswers holds it: its status, its
// Retry-After and its body, whose error is cut to the listener's own prefix, which names what went
// wrong, before the message bus's error after it, which names how.
type sentAnswer struct {
	Status     int            `json:"status"`
	RetryAfter string         `json:"retry_after"`
	Body       map[string]any `json:"body"`
}

// A send whose publish went out and was never acknowledged may be stored: the send route answers
// 503 with the code that says so (listenerwire.CodeMaybeStored), which Dispatch's client reads as a
// send that may have landed (ErrStoreUnconfirmed), and not as one that stored nothing: the test of
// this name in internal/dispatch/envoy has the client read the answers this one holds to
// sendMaybeStoredAnswers. The relay sees the publish leave the listener's NATS connection but
// withholds it, so no acknowledgement can arrive. The control disconnects that connection before
// the send: the listener waits to reconnect and never publishes, and answers 503 with no code. The
// send budget ends both waits. Each send is the one Dispatch makes on its own identity, to a
// listener that names Dispatch's principal (dispatchsListener).
func TestASendWhosePublishWasNeverAcknowledgedIsReadAsMaybeStored(t *testing.T) {
	t.Parallel()
	open := func(t *testing.T, url string) (*listenerDeps, *listenerRelay, *clocktest.Fake) {
		t.Helper()
		relay := startListenerRelay(t, url)
		fake := clocktest.New(time.Unix(0, 0))
		client, err := bus.ConnectOwningStream([]string{relay.relayed}, bus.WithReplicas(1), bus.WithPublishAcknowledgementClock(fake))
		if err != nil {
			t.Fatalf("connect the listener through the relay: %v", err)
		}
		t.Cleanup(client.Close)
		bustest.Fixture(client.Conn)
		return budgetRouteDeps(t, client, fake), relay, fake
	}
	var answersMu sync.Mutex
	answers := map[string]sentAnswer{}
	t.Cleanup(func() {
		if t.Failed() {
			return
		}
		if *update {
			writeSentAnswers(t, answers)
			return
		}
		requireSentAnswers(t, answers)
	})
	// hold records answer as row's, for the cleanup above to hold sendMaybeStoredAnswers to.
	hold := func(row string, answer sentAnswer) {
		answersMu.Lock()
		defer answersMu.Unlock()
		answers[row] = answer
	}
	t.Run("the publish went out and was never acknowledged: 503 maybe_stored, ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		uri := testnats.URL(t)
		state, relay, fake := open(t, uri)
		const target = "ses_maybe_stored_target"
		if err := state.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true, Delivery: session.DeliveryConsumer}); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		plugin := testnats.Connect(t, uri)
		t.Cleanup(plugin.Close)
		probed := make(chan error, 1)
		if _, err := plugin.Subscribe(bus.DeliverSubject(target), func(msg *natsgo.Msg) {
			if msg.Header.Get(bus.ConnectionProbeHeader) != "" {
				probed <- msg.Respond([]byte("done"))
			}
		}); err != nil {
			t.Fatalf("subscribe %s's relay subject: %v", target, err)
		}
		ctx, cancel := clock.WithShownDeadline(testwait.Context(t))
		defer cancel()
		if err := plugin.FlushWithContext(ctx); err != nil {
			t.Fatalf("flush the relay subscription: %v", err)
		}
		relay.arm(contracts.LegacyAgentSubject(target)+" ", 1)
		deadline := fake.Now().Add(sendRequestBudget)
		answer := sendAsDispatch(t, state, sendHandler(state, logging.New("test")), target, func() {
			fake.AwaitArmedAt(t, "the send request budget", deadline)
			if err := testwait.Receive(t, "the target's plug-in to answer the connection probe", probed); err != nil {
				t.Fatalf("answer %s's connection probe: %v", target, err)
			}
			testwait.Receive(t, "the relay to see and withhold the send's stored publish", relay.swallowed)
			fake.Set(deadline)
		})
		if answer.Status != http.StatusServiceUnavailable || answer.Body["code"] != listenerwire.CodeMaybeStored {
			t.Fatalf("the send whose publish was never acknowledged was answered %+v; want 503 with code %q", answer, listenerwire.CodeMaybeStored)
		}
		hold("maybe_stored", answer)
	})

	t.Run("control: a 503 that sent nothing carries no code and is no ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		state, relay, fake := open(t, testnats.URL(t))
		const target = "ses_maybe_stored_control"
		if err := state.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		relay.cut()
		testwait.Until(t, "the listener's connection to wait for a reconnect after the link is cut", func() (natsgo.Status, bool) {
			status := state.client.Connection().Status()
			return status, status == natsgo.RECONNECTING
		})
		started := fake.Now()
		answer := sendAsDispatch(t, state, sendHandler(state, logging.New("test")), target, func() {
			deadline := started.Add(sendRequestBudget)
			fake.AwaitArmedAt(t, "the send request budget", deadline)
			armed := fake.AwaitArmed(t, "the route budget and publish acknowledgement bound during reconnect", 2)
			if len(armed) != 2 || !armed[0].Equal(deadline) || !armed[1].After(deadline) {
				t.Fatalf("armed deadlines = %v, want the route deadline %v followed by the publish acknowledgement bound", armed, deadline)
			}
			fake.Set(deadline)
		})
		if code, coded := answer.Body["code"]; answer.Status != http.StatusServiceUnavailable || (coded && code != "") {
			t.Fatalf("the send that could not reconnect was answered %+v; want a 503 with no code", answer)
		}
		hold("sent_nothing", answer)
	})
}

// sendAsDispatch posts the send Dispatch's client makes of one message to target, its body the
// wire type that client sends (listenerwire.SendRequest), through mux, d's routes, behind the API
// auth of a listener that names Dispatch's principal, on Dispatch's own identity
// (dispatchsListener), and answers the route's answer as sendMaybeStoredAnswers holds it. drive
// advances the listener while the send waits on it.
func sendAsDispatch(t *testing.T, d *listenerDeps, mux http.Handler, target string, drive func()) sentAnswer {
	t.Helper()
	routes, token := dispatchsListener(t, d, mux)
	listener := httptest.NewServer(routes)
	t.Cleanup(func() {
		testwait.Returns(t, "the HTTP listener to close after the send request ends", listener.Close)
	})
	payload := "{}"
	body, err := json.Marshal(listenerwire.SendRequest{
		MessageBody: listenerwire.MessageBody{
			Source: "dispatch", Message: "may be stored", Payload: &payload, IdempotencyKey: "maybe-stored-" + target,
		},
		TargetSession: target,
	})
	if err != nil {
		t.Fatalf("encode the send to %s: %v", target, err)
	}
	request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, listener.URL+"/v1/messages/send", bytes.NewReader(body))
	if err != nil {
		t.Fatalf("build the send to %s: %v", target, err)
	}
	request.Header.Set("Authorization", "Bearer "+token)
	request.Header.Set("Content-Type", "application/json")
	type sent struct {
		answer sentAnswer
		err    error
	}
	done := make(chan sent, 1)
	go func() {
		response, err := (&http.Client{Transport: &http.Transport{}}).Do(request)
		if err != nil {
			done <- sent{err: err}
			return
		}
		defer response.Body.Close()
		answer := sentAnswer{Status: response.StatusCode, RetryAfter: response.Header.Get("Retry-After")}
		data, err := io.ReadAll(response.Body)
		if err == nil {
			err = json.Unmarshal(data, &answer.Body)
		}
		if reason, ok := answer.Body["error"].(string); ok {
			answer.Body["error"] = listenerPrefixOf(reason)
		}
		done <- sent{answer: answer, err: err}
	}()
	drive()
	got := testwait.Receive(t, "the listener's answer to the send to "+target, done)
	if got.err != nil {
		t.Fatalf("the send to %s: %v", target, got.err)
	}
	return got.answer
}

// listenerPrefixOf is reason cut to the listener's own prefix, "envoy: " and the one clause after
// it (contracts.BusUnansweredPrefix, contracts.MessageNotSentPrefix and the rest), which a send's
// 503 opens its error with before the message bus's error.
func listenerPrefixOf(reason string) string {
	parts := strings.SplitN(reason, ": ", 3)
	if len(parts) < 3 {
		return reason
	}
	return parts[0] + ": " + parts[1]
}

// requireSentAnswers fails t unless sendMaybeStoredAnswers holds answers and no other row: each
// row's answer as the listener answered it, and no row whose subtest is gone.
func requireSentAnswers(t *testing.T, answers map[string]sentAnswer) {
	t.Helper()
	var held map[string]sentAnswer
	data, err := os.ReadFile(sendMaybeStoredAnswers)
	if err == nil {
		err = json.Unmarshal(data, &held)
	}
	if err != nil {
		t.Errorf("read %s (-update writes it): %v", sendMaybeStoredAnswers, err)
		return
	}
	if !reflect.DeepEqual(held, answers) {
		t.Errorf("the listener answered %+v, and %s holds %+v: write it again with -update, and run Dispatch's test of this name",
			answers, sendMaybeStoredAnswers, held)
	}
}

// writeSentAnswers writes answers into sendMaybeStoredAnswers.
func writeSentAnswers(t *testing.T, answers map[string]sentAnswer) {
	t.Helper()
	data, err := json.MarshalIndent(answers, "", "  ")
	if err != nil {
		t.Fatalf("encode %s: %v", sendMaybeStoredAnswers, err)
	}
	if err := os.WriteFile(sendMaybeStoredAnswers, append(data, '\n'), 0o644); err != nil {
		t.Fatalf("write %s: %v", sendMaybeStoredAnswers, err)
	}
}

// A publish whose first send went unanswered and whose resend the full stream refused is both
// bus.ErrUnacknowledged and bus.ErrStreamFull (bus.sendStored), and a kept role-route send whose
// keep's publish went unacknowledged reaches the 503 wrapped (keepRoleSend): either may have stored
// the message, so its 503 carries listenerwire.CodeMaybeStored. So does a send or a topic publish
// the stream refused as in process under an earlier publish until its request ended, which
// publishHeld publishes again past each refusal (publishPastInProcess), since the stream may store
// that earlier publish yet, and one whose resend the stream answered a duplicate
// (bus.StoredAck.Resent) whose copy could not be read back: that copy may be this request's own,
// stored by the first send. The controls are a full stream that sent nothing, a keep that stored
// nothing, and a first send's duplicate whose copy could not be read, which carry no code.
func TestEveryBusUnavailableAnswerThatMayHaveStoredTheMessageSaysSo(t *testing.T) {
	t.Parallel()
	unacknowledged := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, errors.New("nats: connection closed"))
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&natsgo.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	// inProcessUntilEnded is the error publishHeld answers a publish the stream refuses as in
	// process on every send until the request's context ends.
	inProcessUntilEnded := func() error {
		item := contracts.MessageEnvelope(contracts.Message{Text: "in process"}, "notifications.team.in-process", bus.PublishDedupePrefix+uuid.NewString())
		var err error
		testwait.Bubble(t, func(t testing.TB) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sends := 0
			_, err = publishHeld(ctx, nil, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
				sends++
				if sends == 2 {
					cancel()
				}
				return bus.StoredAck{}, inProcess
			}, &requestRecord{}, requestSender{}, &item)
		})
		return err
	}
	// unread is the error publishHeld answers a duplicate verdict at sequence 7, a resend's where
	// resent is set, whose read finds the subject's next message at 8 and so no copy at 7.
	unread := func(resent bool) error {
		item := contracts.MessageEnvelope(contracts.Message{Text: "resent"}, "notifications.team.resent-unread", bus.PublishDedupePrefix+uuid.NewString())
		reader := &standInReader{stored: &bus.StoredMessage{Sequence: 8, Subject: item.Topic}}
		_, err := publishHeld(context.Background(), reader, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
			return bus.StoredAck{Sequence: 7, Duplicate: true, Resent: resent}, nil
		}, &requestRecord{}, requestSender{}, &item)
		return err
	}
	for _, row := range []struct {
		name  string
		err   error
		maybe bool
	}{
		{"an unacknowledged send whose resend met a full stream", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull)), true},
		{"a kept role-route send whose keep went unacknowledged", fmt.Errorf("the kept lane of role r did not store the message: %w", fmt.Errorf("keep the role r message on its kept lane under k: %w", unacknowledged)), true},
		{"a publish refused in process until its request ended", inProcessUntilEnded(), true},
		{"a resend the stream answered a duplicate whose copy could not be read", unread(true), true},
		{"control: a full stream that sent nothing", fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull), false},
		{"control: a keep that stored nothing", fmt.Errorf("the kept lane of role r did not store the message: %w", errors.New("nats: no responders")), false},
		{"control: a first send's duplicate whose copy could not be read", unread(false), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			status := writeBusUnavailable(recorder, row.err)
			var body listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode the answer %q: %v", recorder.Body.String(), err)
			}
			want := ""
			if row.maybe {
				want = listenerwire.CodeMaybeStored
			}
			if status != http.StatusServiceUnavailable || body.Code != want || recorder.Header().Get("Retry-After") != "1" {
				t.Fatalf("answered %d, code %q, Retry-After %q (%s); want 503, code %q, Retry-After 1",
					status, body.Code, recorder.Header().Get("Retry-After"), body.Error, want)
			}
		})
	}
}
