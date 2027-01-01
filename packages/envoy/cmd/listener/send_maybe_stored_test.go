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
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

const sendMaybeStoredAnswers = "testdata/send-maybe-stored-answers.json"

type sentAnswer struct {
	Status     int            `json:"status"`
	RetryAfter string         `json:"retry_after"`
	Body       map[string]any `json:"body"`
}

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
			if len(answers) != 2 {
				t.Errorf("-update writes the whole of %s, and this run holds only the answers %+v: run both cases", sendMaybeStoredAnswers, answers)
				return
			}
			writeSentAnswers(t, answers)
			return
		}
		requireSentAnswers(t, answers)
	})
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
		if err := plugin.FlushWithContext(testnats.Context(t)); err != nil {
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

	t.Run("control: a 503 that sent nothing says bus_unanswered, not maybe_stored, and is no ErrStoreUnconfirmed", func(t *testing.T) {
		t.Parallel()
		state, relay, fake := open(t, testnats.URL(t))
		const target = "ses_maybe_stored_control"
		if err := state.sessions.Put(target, session.SessionEntry{MachineID: "test-machine", SelfSubscribed: true}); err != nil {
			t.Fatalf("register %s: %v", target, err)
		}
		relay.sever()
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
		if answer.Status != http.StatusServiceUnavailable || answer.Body["code"] != listenerwire.CodeBusUnanswered {
			t.Fatalf("the send that could not reconnect was answered %+v; want a 503 with code %q", answer, listenerwire.CodeBusUnanswered)
		}
		hold("sent_nothing", answer)
	})
}

func sendAsDispatch(t *testing.T, d *listenerDeps, mux http.Handler, target string, drive func()) sentAnswer {
	t.Helper()
	routes, token := listenerForDispatch(t, d, mux)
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
	request.Header.Set(listenerwire.ReadsHeader, listenerwire.ReadsKeyTaken)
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

func listenerPrefixOf(reason string) string {
	parts := strings.SplitN(reason, ": ", 3)
	if len(parts) < 3 {
		return reason
	}
	return parts[0] + ": " + parts[1]
}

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

func TestEveryBusUnavailableAnswerThatMayHaveStoredTheMessageSaysSo(t *testing.T) {
	t.Parallel()
	unacknowledged := fmt.Errorf("%w: %w", bus.ErrUnacknowledged, errors.New("nats: connection closed"))
	inProcess := fmt.Errorf("%w: %w", bus.ErrDuplicateInProcess,
		&natsgo.APIError{Code: 409, ErrorCode: 10158, Description: "duplicate message id is in process"})
	inProcessUntilEnded := func() error {
		item := contracts.MessageEnvelope(contracts.Message{Text: "in process"}, "notifications.team.in-process", bus.PublishDedupePrefix+uuid.NewString())
		var err error
		testwait.Bubble(t, func(t testing.TB) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			sends := 0
			_, err = publishHeld(ctx, nil, item.Topic, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
				sends++
				if sends == 2 {
					cancel()
				}
				return bus.StoredAck{}, inProcess
			}, &requestRecord{}, requestSender{}, &item)
		})
		return err
	}
	denied := fmt.Errorf("%w: nats: Permissions Violation for Publish", bus.ErrPublishDenied)
	uncertain := fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, "notifications.team.uncertain", bus.ErrPublishUnconfirmed, "notifications.team.uncertain")
	unread := func(resent bool) error {
		item := contracts.MessageEnvelope(contracts.Message{Text: "resent"}, "notifications.team.resent-unread", bus.PublishDedupePrefix+uuid.NewString())
		reader := &standInReader{stored: &bus.StoredMessage{Sequence: 7, Subject: "notifications.team.another-topic"}}
		_, err := publishHeld(context.Background(), reader, item.Topic, func(context.Context, contracts.Envelope) (bus.StoredAck, error) {
			return bus.StoredAck{Sequence: 7, Duplicate: true, Resent: resent}, nil
		}, &requestRecord{}, requestSender{}, &item)
		return err
	}
	for _, row := range []struct {
		name string
		err  error
		code string
	}{
		{"an unacknowledged send whose resend met a full stream", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull)), listenerwire.CodeMaybeStored},
		{"a kept role-route send whose keep went unacknowledged", fmt.Errorf("keep the message for role r's next holder: %w", fmt.Errorf("keep the role r message on its kept lane under k: %w", unacknowledged)), listenerwire.CodeMaybeStored},
		{"a publish refused in process until its request ended", inProcessUntilEnded(), listenerwire.CodeMaybeStored},
		{"a resend the stream answered a duplicate whose copy could not be read", unread(true), listenerwire.CodeMaybeStored},
		{"a kept role-route send denied after a try that went unacknowledged", fmt.Errorf("keep the message for role r's next holder: %w", fmt.Errorf("%w: %w", bus.ErrUnacknowledged, denied)), listenerwire.CodeMaybeStored},
		{"a publish denied while an earlier attempt was in process", fmt.Errorf("%w: %w", errEarlierAttemptInProcess, denied), listenerwire.CodeMaybeStored},
		{"a stored send refused where another send could have drawn the refusal", fmt.Errorf("bus: publish to %q: %w: %w", "notifications.team.uncertain", bus.ErrUnacknowledged, uncertain), listenerwire.CodeMaybeStored},
		{"control: a full stream that sent nothing", fmt.Errorf("%w: maximum bytes exceeded", bus.ErrStreamFull), listenerwire.CodeStreamFull},
		{"control: a keep that stored nothing", fmt.Errorf("keep the message for role r's next holder: %w", errors.New("nats: no responders")), listenerwire.CodeBusUnanswered},
		{"control: a confirmed publish whose refusal another send could have drawn", uncertain, listenerwire.CodeBusUnanswered},
		{"a kept role-route send denied after the stream knew the message", fmt.Errorf("keep the message for role r's next holder: %w", fmt.Errorf("%w: %w", errStoredCopyUnread, denied)), listenerwire.CodeStoredCopyUnread},
		{"a keep in process until its request ended, after the stream knew the message", fmt.Errorf("%w: %w", errStoredCopyUnread, errEarlierAttemptInProcess), listenerwire.CodeMaybeStored},
		{"control: a first send's duplicate whose copy could not be read", unread(false), listenerwire.CodeStoredCopyUnread},
	} {
		t.Run(row.name, func(t *testing.T) {
			recorder := httptest.NewRecorder()
			status := writeBusUnavailable(recorder, row.err)
			var body listenerwire.APIError
			if err := json.Unmarshal(recorder.Body.Bytes(), &body); err != nil {
				t.Fatalf("decode the answer %q: %v", recorder.Body.String(), err)
			}
			if status != http.StatusServiceUnavailable || body.Code != row.code || recorder.Header().Get("Retry-After") != "1" {
				t.Fatalf("answered %d, code %q, Retry-After %q (%s); want 503, code %q, Retry-After 1",
					status, body.Code, recorder.Header().Get("Retry-After"), body.Error, row.code)
			}
		})
	}
}
