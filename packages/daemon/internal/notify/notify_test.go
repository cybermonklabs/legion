package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/listenerwire"

	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

func TestLegionTopicsMatchTheirContractSubjects(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "subject-project.json"))
	if err != nil {
		t.Fatalf("read the subject fixture: %v", err)
	}
	var fixture struct {
		Builders []struct {
			Fn   string   `json:"fn"`
			Args []string `json:"args"`
			Want string   `json:"want"`
		} `json:"builders"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the subject fixture: %v", err)
	}
	builders := map[string]func(string) string{
		"legionStateSubject":  StateTopic,
		"legionWorkerSubject": WorkerTopic,
	}
	seen := make(map[string]bool, len(builders))
	for _, row := range fixture.Builders {
		build, ok := builders[row.Fn]
		if !ok {
			continue
		}
		seen[row.Fn] = true
		if len(row.Args) != 1 {
			t.Fatalf("the fixture's %s row takes %d arguments, want one", row.Fn, len(row.Args))
		}
		if got := build(row.Args[0]); got != row.Want {
			t.Errorf("%s(%q) = %q, want %q", row.Fn, row.Args[0], got, row.Want)
		}
	}
	if len(seen) != len(builders) {
		t.Fatalf("the subject fixture has rows for %d of the %d builders this test holds", len(seen), len(builders))
	}
}

// A publish the listener refuses for the message itself, 400 for a field or a topic it does not
// take and 413 for a message larger than NATS takes whole, each with its own JSON error
// (writeJSONError, writeNATSError, packages/envoy/cmd/listener/api.go), is told apart from every
// other failure: the listener answers the same message the same way however often it is sent. A
// 400 or a 413 with no such error, as a proxy in front of the listener could write, stays an
// ordinary failure, and so does every other status.
func TestHTTPPublisherTellsARefusalOfTheMessageItselfApart(t *testing.T) {
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		refused *ErrMessageRefused
	}{
		{"a topic no stream subject captures", http.StatusBadRequest,
			`{"error":"no stream subject captures notifications.legion.demo.state, so no session would receive it; publish to a notifications.team.<name> topic instead","expected":["topic"]}`,
			&ErrMessageRefused{Status: http.StatusBadRequest, Message: "no stream subject captures notifications.legion.demo.state, so no session would receive it; publish to a notifications.team.<name> topic instead"}},
		{"a message NATS does not take whole", http.StatusRequestEntityTooLarge,
			`{"error":"bus: the message is too large: nats: maximum payload exceeded"}`,
			&ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "bus: the message is too large: nats: maximum payload exceeded"}},
		{"a 413 that is not JSON", http.StatusRequestEntityTooLarge, `<html>413 Request Entity Too Large</html>`, nil},
		{"a 400 with no error", http.StatusBadRequest, `{}`, nil},
		{"the stream is down", http.StatusServiceUnavailable, `{"error":"envoy: the message bus did not answer: nats: timeout"}`, nil},
		{"a bearer the listener does not take", http.StatusUnauthorized, `{"error":"unauthorized"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, "").Publish(context.Background(), StateTopic("demo"), "DEMO state 1-1", map[string]string{"project": "DEMO"}, "legion-outbox:9")
			if err == nil || !strings.Contains(err.Error(), tc.body) {
				t.Fatalf("publish error = %v, want the listener's answer %s", err, tc.body)
			}
			var refused ErrMessageRefused
			if got := errors.As(err, &refused); got != (tc.refused != nil) || got && refused != *tc.refused {
				t.Fatalf("errors.As(%v, ErrMessageRefused) = %t with %+v, want %+v", err, got, refused, tc.refused)
			}
			var denied ErrPublishDenied
			if errors.As(err, &denied) || errors.Is(err, ErrNoHolder) {
				t.Fatalf("publish error = %v, want no denial and no missing holder", err)
			}
		})
	}
}

func TestHTTPPublisherSendsPayloadAndOutboxDedupeKey(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The Envoy listener answers an unauthenticated publish with 401 (packages/envoy/cmd/listener/apiauth.go).
		if r.Header.Get("Authorization") != "Bearer envoy-bearer" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
			t.Fatalf("request = %s %s, want POST /v1/messages/publish", r.Method, r.URL.Path)
		}
		// The body is read as the listener's publish route reads it. The daemon keeps its own
		// queue of notices, so it asks the listener to keep nothing and to answer a role nobody
		// holds with its 404 (ErrNoHolder). A missing keep would read as the listener's default,
		// which is to keep.
		var body listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest) // the listener answers "invalid json"
			return
		}
		if body.Topic != "notifications.legion.LEGION.LEGION-208" || body.Message != "worker-died on LEGION-208" || body.DedupeKey != "legion-outbox:42" {
			t.Fatalf("publish body = %#v", body)
		}
		if body.Keep == nil || *body.Keep {
			t.Fatalf("publish keep = %v, want false: the daemon keeps its own notice queue", body.Keep)
		}
		var payload map[string]string
		if body.Payload == nil {
			t.Fatal("publish carried no payload")
		}
		if err := json.Unmarshal([]byte(*body.Payload), &payload); err != nil {
			t.Fatalf("decode publish payload: %v", err)
		}
		if payload["kind"] != "worker-died" {
			t.Fatalf("payload = %#v, want worker-died", payload)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()

	if _, err := New(server.URL, "envoy-bearer").Publish(context.Background(), "notifications.legion.LEGION.LEGION-208", "worker-died on LEGION-208", map[string]string{"kind": "worker-died"}, "legion-outbox:42"); err != nil {
		t.Fatalf("publish: %v", err)
	}
}

// A role publish the listener took answers the session it stored the message for: the holder its
// 200 names (listenerwire.PublishResponse.Holder), which is the one evidence a sender has of who
// was told at the write (the listener's roleSend.delivered). An answer that names no holder, a
// 200 with no body, and one whose body is not the listener's JSON are a publish taken for a
// recipient nobody named: no error, and no holder. A hand-off's recipient
// (listenerwire.PublishResponse.Recipient) is a stopped session for which the listener queued the
// hand-off, not a named live holder. The publisher returns no holder for it, including in an answer
// to a repeat; the daemon's publishes opt out of the hand-off.
func TestHTTPPublisherAnswersTheHolderTheListenerStoredTheMessageFor(t *testing.T) {
	for _, tc := range []struct {
		name   string
		body   string
		holder string
	}{
		{"the listener names the holder", `{"event_id":"evt-1","topic":"notifications.role.legion-demo-tester","holder":"ses_fresh","holder_state":"live"}`, "ses_fresh"},
		{"a hand-off's recipient is no holder", `{"event_id":"evt-1","topic":"notifications.role.legion-demo-tester","recipient":"ses_handed"}`, ""},
		{"a repeated hand-off's recipient is no holder", `{"event_id":"evt-1","topic":"notifications.role.legion-demo-tester","recipient":"ses_handed","duplicate":true}`, ""},
		{"the listener names no holder", `{"event_id":"evt-1","topic":"notifications.legion.LEGION.LEGION-208"}`, ""},
		{"a 200 with no body", ``, ""},
		{"a 200 whose body is not the listener's JSON", `stored`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			holder, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-tester", "hold on DEMO-1", map[string]string{"step": "hold"}, "legion-outbox:9")
			if err != nil || holder != tc.holder {
				t.Fatalf("publish answered by %q = holder %q, %v; want holder %q and no error", tc.body, holder, err, tc.holder)
			}
		})
	}
}

func TestHTTPPublisherRefusalNamesTheListenerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The listener writes the JetStream publish error as {"error": ...} with 500
		// (packages/envoy/cmd/listener/api.go publishHandler); the log line is the only place it surfaces.
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusInternalServerError)
		_, _ = w.Write([]byte(`{"error":"nats: no response from stream"}`))
	}))
	defer server.Close()

	_, err := New(server.URL, "").Publish(context.Background(), "notifications.legion.LEGION.LEGION-208", "pull-request-missing on LEGION-208", map[string]string{"kind": "pull-request-missing"}, "legion-outbox:7")
	if err == nil || !strings.Contains(err.Error(), "nats: no response from stream") {
		t.Fatalf("publish error = %v, want the listener's error body", err)
	}
}

// A role publish no session can take is refused 404 with the listener's reason
// (packages/envoy/cmd/listener/api.go writeRoleHolderError): nobody claimed the role, or its
// holder's registration lapsed. That is the one refusal a caller holds a notice for, so it is told
// apart from every other failure; a 404 with no such reason (a route an older listener lacks) is
// not a missing holder, and stays an ordinary failure.
func TestHTTPPublisherTellsANoHolderRefusalFromAnyOther(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		noHolder bool
	}{
		{"nobody claimed the role", http.StatusNotFound, `{"error":"no holder for role legion-demo-controller","reason":"unclaimed"}`, true},
		{"the holder lapsed", http.StatusNotFound, `{"error":"role legion-demo-controller holder ses_a lapsed; claim retained (last seen 1)","reason":"holder_lapsed","holder":"ses_a","last_seen":1,"claim_released":false}`, true},
		{"a route the listener lacks", http.StatusNotFound, `{"error":"not found"}`, false},
		{"the stream is down", http.StatusInternalServerError, `{"error":"nats: no response from stream"}`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-controller", "held on DEMO-1", map[string]string{"kind": "held"}, "legion-outbox:9")
			if err == nil || !strings.Contains(err.Error(), tc.body) {
				t.Fatalf("publish error = %v, want the listener's refusal %s", err, tc.body)
			}
			if got := errors.Is(err, ErrNoHolder); got != tc.noHolder {
				t.Fatalf("errors.Is(%v, ErrNoHolder) = %t, want %t", err, got, tc.noHolder)
			}
		})
	}
}

// A kept publish asks the listener to keep a role message no live session holds the role for
// (keep: true), and the listener's answers are told apart by status alone: 200, a live holder
// took it; 202 kept, for a claim whose holder is not live (holder_lapsed) or a role nobody claims
// (unclaimed), the listener of cybermonklabs/legion#4079 keeping the copy on the role's kept lane
// for an hour; and the 404 holder_lapsed a listener before #4079 answers a claim whose holder is
// not live, keeping nothing, which is ErrNoHolder for a holder that is gone and
// ErrHolderUnresponsive for one that is unresponsive. A 202's body is not read, so the envelope a
// kept answer carries, however long, changes nothing.
func TestHTTPPublisherPublishKeptTellsAKeptMessageFromADeliveredOne(t *testing.T) {
	long := strings.Repeat("x", refusalBodyLimit+1)
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		kept         bool
		noHolder     bool
		unresponsive bool
		refused      bool
	}{
		{"a live holder took it", http.StatusOK,
			`{"event_id":"evt-1","topic":"notifications.role.legion-demo-implementer","holder":"ses_a","holder_state":"live"}`, false, false, false, false},
		{"kept for a holder that lapsed", http.StatusAccepted,
			`{"event_id":"evt-2","topic":"notifications.role.legion-demo-implementer","holder":"ses_a","holder_state":"gone","kept":true,"kept_reason":"holder_lapsed","kept_until":1900000000000,"last_seen":1}`, true, false, false, false},
		{"kept for a role nobody claims", http.StatusAccepted,
			`{"event_id":"evt-3","topic":"notifications.role.legion-demo-implementer","kept":true,"kept_reason":"unclaimed","kept_until":1900000000000}`, true, false, false, false},
		{"kept with an envelope past the refusal bound", http.StatusAccepted,
			`{"event_id":"evt-4","message":"` + long + `","kept":true,"kept_reason":"unclaimed","kept_until":1900000000000}`, true, false, false, false},
		{"a listener before #4079 keeps nothing for a holder that is gone", http.StatusNotFound,
			`{"error":"role legion-demo-implementer holder ses_a lapsed","reason":"holder_lapsed","holder":"ses_a","holder_state":"gone","last_seen":1,"claim_released":false}`, false, true, false, true},
		{"a listener before #4079 keeps nothing for a holder that is unresponsive", http.StatusNotFound,
			`{"error":"role legion-demo-implementer holder ses_a lapsed; claim retained (last seen 1)","reason":"holder_lapsed","holder":"ses_a","holder_state":"unresponsive","last_seen":1,"claim_released":false}`, false, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body struct {
					Topic     string `json:"topic"`
					Message   string `json:"message"`
					DedupeKey string `json:"dedupe_key"`
					Keep      *bool  `json:"keep"`
				}
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if body.Topic != "notifications.role.legion-demo-implementer" || body.Message != "the end of DEMO-1's testing phase" || body.DedupeKey != "legion-outbox:11" {
					t.Errorf("kept publish body = %#v", body)
				}
				if body.Keep == nil || !*body.Keep {
					t.Errorf("kept publish keep = %v, want true: the listener is to keep the message for the role's next holder", body.Keep)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			kept, holder, err := New(server.URL, "").PublishKept(context.Background(), "notifications.role.legion-demo-implementer",
				"the end of DEMO-1's testing phase", "the end of DEMO-1's testing phase", "legion-outbox:11")
			if kept != tc.kept {
				t.Fatalf("kept publish kept = %t with %v, want %t", kept, err, tc.kept)
			}
			// Only a message stored for a session names it: a kept one waits for the role's next
			// holder, whoever its answer says held the role before.
			wantHolder := ""
			if tc.status == http.StatusOK {
				wantHolder = "ses_a"
			}
			if holder != wantHolder {
				t.Fatalf("kept publish named holder %q, want %q", holder, wantHolder)
			}
			if (err != nil) != tc.refused {
				t.Fatalf("kept publish error = %v, want an error %t", err, tc.refused)
			}
			if tc.refused && !strings.Contains(err.Error(), tc.body) {
				t.Fatalf("kept publish error = %v, want the listener's answer %s", err, tc.body)
			}
			if got := errors.Is(err, ErrNoHolder); got != tc.noHolder {
				t.Fatalf("errors.Is(%v, ErrNoHolder) = %t, want %t", err, got, tc.noHolder)
			}
			if got := errors.Is(err, ErrHolderUnresponsive); got != tc.unresponsive {
				t.Fatalf("errors.Is(%v, ErrHolderUnresponsive) = %t, want %t", err, got, tc.unresponsive)
			}
		})
	}
}

// A listener that carries the session's state in its refusal tells an unresponsive holder from a
// dead one (dispatch://INFRA-392): `holder_lapsed` with `holder_state` `unresponsive` is a session
// past its live window but inside its gone horizon, which still holds the role, so the publish is
// held and sent again (ErrHolderUnresponsive) rather than read as a role nobody holds. A holder
// already `gone`, a role nobody claimed, and a `holder_lapsed` from a listener that names no state
// at all are each no holder.
func TestHTTPPublisherTellsAnUnresponsiveHolderFromNoHolder(t *testing.T) {
	for _, tc := range []struct {
		name string
		body string
		want error
	}{
		{"the holder is unresponsive", `{"error":"role legion-demo-controller holder ses_a lapsed; claim retained (last seen 1)","reason":"holder_lapsed","holder":"ses_a","holder_state":"unresponsive","last_seen":1,"claim_released":false}`, ErrHolderUnresponsive},
		{"the holder is gone", `{"error":"role legion-demo-controller holder ses_a lapsed","reason":"holder_lapsed","holder":"ses_a","holder_state":"gone","last_seen":1,"claim_released":false}`, ErrNoHolder},
		{"nobody claimed the role", `{"error":"no holder for role legion-demo-controller","reason":"unclaimed","holder_state":"gone"}`, ErrNoHolder},
		{"an older listener names no state", `{"error":"no live holder for role legion-demo-controller","reason":"holder_lapsed","holder":"ses_a"}`, ErrNoHolder},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusNotFound)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-controller", "held on DEMO-1", map[string]string{"kind": "held"}, "legion-outbox:9")
			if !errors.Is(err, tc.want) {
				t.Fatalf("publish error = %v, want %v", err, tc.want)
			}
			if other := ErrNoHolder; tc.want == ErrHolderUnresponsive && errors.Is(err, other) {
				t.Fatalf("publish error = %v, want an unresponsive holder told apart from no holder", err)
			}
		})
	}
}

// A listener that confirms a role message before it answers says why it did not deliver one:
// 504 with receipt_timeout or delivery_failed, naming the holder and the envelope it forwarded
// (listenerwire.RoleSendFailure), 403 with capability when the holder cannot take the payload's
// delivery mode (listenerwire.CapabilityRefusal), 403 with no reason when the NATS server denied
// the forward under the listener's own grant (writeBusUnavailable,
// packages/envoy/cmd/listener/api.go), or 409 stream_refused when the stream refused the message
// itself, which only a listener that tells the stream's refusal apart answers. Each is told apart
// from every other failure. A 504, 403 or 409 whose body is not that JSON — a proxy's gateway
// timeout, a reason this daemon does not know — gets none of those error types; a 403 or 409
// whose body arrived whole is still a final refusal below, and a 504 is not.
//
// Every answer is also read by the one rule of which answers end a role message for good
// (FinalRefusal): each 4xx is final, the 409 stream_refused among them, except a 408, any 429,
// and a complete coded 401 BROKER_TOKEN_NOT_ACTIVE whose exact presentation the broker token
// transport invalidated; no 5xx is final, a 504 and a 503 that names stream_refused among them.
// A final refusal names the answer's status and the code its body names (its code, else
// its reason), which the ERROR line that ends the row carries. The 404 that says no live session
// holds the role keeps its caller's own answer (ErrNoHolder, ErrHolderUnresponsive), which
// TestEveryOutboxKindThatPublishesARoleMessageEndsOnEachFinalAnswer holds at every role publisher.
func TestHTTPPublisherTellsTheConfirmedSendAnswersApart(t *testing.T) {
	// The 409 for a sealed stream of a listener that tells the stream's refusal apart (its captured
	// answer is testdata/publish/409-stream-refused.json): the code listenerwire.CodeStreamRefused,
	// which the daemon reads it by, and the error (that listener's words for the refusal, then the
	// bus's error), which it only carries.
	const sealed = `envoy: the message bus stream refused the message, and refuses it however often it is sent: bus: the stream did not acknowledge storing the forward: nats: invalid operation on sealed stream`
	streamRefusedBody := `{"code":"` + listenerwire.CodeStreamRefused + `","error":"` + sealed + `"}`
	for _, tc := range []struct {
		name          string
		status        int
		body          string
		notDelivered  *ErrNotDelivered
		refused       *ErrRefusedByHolder
		denied        *ErrPublishDenied
		streamRefused *ErrStreamRefused
		// final is whether FinalRefusal ends a role message on the answer, and code the code its
		// refusal names when it does.
		final bool
		code  string
	}{
		{name: "the holder sent no receipt", status: http.StatusGatewayTimeout,
			body:         `{"error":"role legion-demo-architect: event evt-1 was not confirmed by its holder within 4s (receipt_timeout)","reason":"receipt_timeout","event_id":"evt-1","dedupe_key":"legion-outbox:9","holder":"ses_a","attempts":2}`,
			notDelivered: &ErrNotDelivered{Reason: ReasonReceiptTimeout, Holder: "ses_a", EventID: "evt-1"}},
		{name: "the forward never reached the server", status: http.StatusGatewayTimeout,
			body:         `{"error":"role legion-demo-architect: event evt-2 was not confirmed by its holder within 4s (delivery_failed)","reason":"delivery_failed","event_id":"evt-2","dedupe_key":"legion-outbox:9","holder":"","attempts":0}`,
			notDelivered: &ErrNotDelivered{Reason: ReasonDeliveryFailed, EventID: "evt-2"}},
		{name: "the holder does not advertise the delivery mode", status: http.StatusForbidden,
			body:    `{"error":"session ses_a (architect) does not advertise prompt","reason":"capability","holder":"ses_a"}`,
			refused: &ErrRefusedByHolder{Holder: "ses_a"}, final: true, code: "capability"},
		{name: "the listener's own grant denied the forward", status: http.StatusForbidden,
			body:   `{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses_a\": nats: permissions violation: Permissions Violation for Publish to \"notifications.agent.ses_a\""}`,
			denied: &ErrPublishDenied{Message: `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_a": nats: permissions violation: Permissions Violation for Publish to "notifications.agent.ses_a"`},
			final:  true},
		{name: "the stream refused the message", status: http.StatusConflict, body: streamRefusedBody,
			streamRefused: &ErrStreamRefused{Message: sealed}, final: true, code: listenerwire.CodeStreamRefused},
		{name: "a conflict with another error", status: http.StatusConflict,
			body: `{"error":"role legion-demo-architect is held by another process","holder":"ses_a"}`, final: true},
		{name: "a conflict that is not JSON", status: http.StatusConflict, body: sealed, final: true},
		{name: "the stream's refusal words with no code", status: http.StatusConflict, body: `{"error":"` + sealed + `"}`, final: true},
		{name: "the stream's refusal under another status", status: http.StatusServiceUnavailable, body: streamRefusedBody},
		{name: "a gateway timeout that is not JSON", status: http.StatusGatewayTimeout, body: `upstream request timeout`},
		{name: "a gateway timeout with no reason", status: http.StatusGatewayTimeout, body: `{"error":"gateway timeout"}`},
		{name: "a gateway timeout with another reason", status: http.StatusGatewayTimeout, body: `{"error":"not confirmed","reason":"not_confirmed"}`},
		{name: "a forbidden answer the listener does not write", status: http.StatusForbidden, body: `{"error":"forbidden"}`, final: true},
		{name: "a forbidden answer that is not JSON", status: http.StatusForbidden, body: `forbidden`, final: true},
		{name: "a broker token the listener does not take", status: http.StatusUnauthorized,
			body: `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`, final: true, code: "BROKER_TOKEN_NOT_ACTIVE"},
		{name: "a host the listener does not serve", status: http.StatusMisdirectedRequest,
			body: `{"error":"request Host \"listener.internal.example\" is not a host this listener serves; an unauthenticated listener serves loopback and the names in ENVOY_ALLOWED_HOSTS"}`, final: true},
		{name: "an unprocessable request", status: http.StatusUnprocessableEntity, body: `{"error":"unprocessable entity"}`, final: true},
		{name: "a sender the listener rate limits", status: http.StatusTooManyRequests,
			body: `{"error":"Your sending is rate limited. This message was not sent. This listener lets one session send 60 messages a minute and 20 at once. You can send it again after 2 seconds.","reason":"sender_rate_limited","retry_after_seconds":2,"messages_per_minute":60,"burst":20}`},
		{name: "another too-many-requests answer", status: http.StatusTooManyRequests,
			body: `{"error":"too many access tokens checked from this address"}`},
		{name: "a not-found answer with no reason", status: http.StatusNotFound, body: `{"error":"no holder"}`, final: true},
		{name: "a not-found answer with a reason that names no missing holder", status: http.StatusNotFound,
			body: `{"error":"no holder","reason":"no_holder"}`, final: true, code: "no_holder"},
		{name: "a bad request whose body is not JSON", status: http.StatusBadRequest, body: `<html><body>400 Bad Request</body></html>`, final: true},
		{name: "a request timeout", status: http.StatusRequestTimeout, body: `{"error":"request timeout"}`},
		{name: "an error of the listener's own", status: http.StatusInternalServerError,
			body: `{"error":"envoy: the claim record of role legion-demo-architect is unreadable: unexpected end of JSON input"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-architect", "held on DEMO-1", map[string]string{"kind": "held"}, "legion-outbox:9")
			if err == nil || !strings.Contains(err.Error(), tc.body) {
				t.Fatalf("publish error = %v, want the listener's answer %s", err, tc.body)
			}
			var notDelivered ErrNotDelivered
			if got := errors.As(err, &notDelivered); got != (tc.notDelivered != nil) || got && notDelivered != *tc.notDelivered {
				t.Fatalf("errors.As(%v, ErrNotDelivered) = %t with %+v, want %+v", err, got, notDelivered, tc.notDelivered)
			}
			var refused ErrRefusedByHolder
			if got := errors.As(err, &refused); got != (tc.refused != nil) || got && refused != *tc.refused {
				t.Fatalf("errors.As(%v, ErrRefusedByHolder) = %t with %+v, want %+v", err, got, refused, tc.refused)
			}
			var denied ErrPublishDenied
			if got := errors.As(err, &denied); got != (tc.denied != nil) || got && denied != *tc.denied {
				t.Fatalf("errors.As(%v, ErrPublishDenied) = %t with %+v, want %+v", err, got, denied, tc.denied)
			}
			var streamRefused ErrStreamRefused
			if got := errors.As(err, &streamRefused); got != (tc.streamRefused != nil) || got && streamRefused != *tc.streamRefused {
				t.Fatalf("errors.As(%v, ErrStreamRefused) = %t with %+v, want %+v", err, got, streamRefused, tc.streamRefused)
			}
			if errors.Is(err, ErrNoHolder) {
				t.Fatalf("errors.Is(%v, ErrNoHolder) = true, want a holder that exists", err)
			}
			refusal, final := FinalRefusal(err)
			if final != tc.final {
				t.Fatalf("FinalRefusal(%v) = %t, want %t: an answer of status %d is final where it is a 4xx other than 408, 429, no-holder 404, or a broker-invalidated 401", err, final, tc.final, tc.status)
			}
			if want := (ErrPublishRefused{Status: tc.status, Code: tc.code}); final && refusal != want {
				t.Fatalf("FinalRefusal(%v) names %+v, want %+v: the status of the answer and the code its body names", err, refusal, want)
			}
		})
	}
	for _, id := range []string{"409-stream-refused", "503-keep-failed", "503-keep-failed-maybe-stored"} {
		t.Run("captured_"+id, func(t *testing.T) {
			fixture, body, err := publishfixture.Read(capturedAnswersDir, id)
			if err != nil {
				t.Fatalf("read captured %s: %v; in a builds Job, use a clean producer checkout of c06b521035b1ffa82e1833a7d34dd1851adacfe4 (or main after the listener change merges), not the reader-only publisher checkout; there run CAPTURE_RUN='job/<capture-job>' CAPTURE_OUT=\"$TMPDIR/publish-answers\" bash packages/daemon/internal/notify/testdata/publish/capture.sh c06b521035b1ffa82e1833a7d34dd1851adacfe4 409-stream-refused 503-keep-failed 503-keep-failed-maybe-stored (use that main commit as the argument for a newer producer); copy its JSON files into the reader checkout's packages/daemon/internal/notify/testdata/publish/", id, err)
			}
			holder, _, err := publishCaptured(t, fixture, body)
			if err == nil || holder != "" {
				t.Fatalf("captured %s answered holder %q, error %v, want no holder and the listener's refusal", id, holder, err)
			}
			refusal, final := FinalRefusal(err)
			var streamRefused ErrStreamRefused
			if id == "409-stream-refused" {
				if !errors.As(err, &streamRefused) || !final || refusal.Status != 409 || refusal.Code != listenerwire.CodeStreamRefused {
					t.Fatalf("captured %s: error %v, final %+v/%t, want ErrStreamRefused and final 409 stream_refused", id, err, refusal, final)
				}
			} else if errors.As(err, &streamRefused) || final || errors.Is(err, ErrNoHolder) || errors.Is(err, ErrHolderUnresponsive) {
				t.Fatalf("captured %s: error %v, final %+v/%t, want a retryable keep failure, not a final refusal or a no-holder wait", id, err, refusal, final)
			}
		})
	}
	t.Run("http_429_retry_after_and_unread_body", func(t *testing.T) {
		now := time.Date(2026, 12, 9, 10, 0, 0, 0, time.UTC)
		for _, tc := range []struct {
			name     string
			header   string
			body     string
			cutBody  bool
			wantWait time.Duration
		}{
			{name: "delay seconds", header: "37", body: `{"error":"too many access tokens checked from this address"}`, wantWait: 37 * time.Second},
			{name: "http date", header: now.Add(25 * time.Second).Format(http.TimeFormat), body: `{"error":"too many requests"}`, wantWait: 25 * time.Second},
			{name: "body only sender rate", body: `{"error":"rate limited","reason":"sender_rate_limited","retry_after_seconds":9}`, wantWait: 9 * time.Second},
			{name: "huge body only sender rate", body: `{"error":"rate limited","reason":"sender_rate_limited","retry_after_seconds":9223372036854775807}`, wantWait: math.MaxInt64},
			{name: "header longer than body", header: "18", body: `{"error":"rate limited","reason":"sender_rate_limited","retry_after_seconds":3}`, wantWait: 18 * time.Second},
			{name: "cut body preserves header", header: "45", body: `{"error":"partial`, cutBody: true, wantWait: 45 * time.Second},
			{name: "missing header", body: `{"error":"too many requests"}`, wantWait: 0},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var url string
				var transport http.RoundTripper
				if tc.cutBody {
					h := http.Header{}
					if tc.header != "" {
						h.Set("Retry-After", tc.header)
					}
					url = cutAnswerWithHeaders(t, http.StatusTooManyRequests, h, tc.body)
					transport = http.DefaultTransport.(*http.Transport).Clone()
					t.Cleanup(transport.(*http.Transport).CloseIdleConnections)
				} else {
					server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
						w.Header().Set("Content-Type", "application/json")
						if tc.header != "" {
							w.Header().Set("Retry-After", tc.header)
						}
						w.WriteHeader(http.StatusTooManyRequests)
						_, _ = io.WriteString(w, tc.body)
					}))
					t.Cleanup(server.Close)
					url = server.URL
					transport = server.Client().Transport
				}
				_, err := NewWithTransport(url, transport).Publish(
					context.Background(), "notifications.role.legion-demo-architect", "held", map[string]string{"kind": "held"}, "legion-outbox:9")
				if err == nil {
					t.Fatal("429 publish succeeded, want error")
				}
				if _, final := FinalRefusal(err); final {
					t.Fatalf("FinalRefusal(%v) = true, want false: every HTTP 429 is retryable", err)
				}
				if got := RetryAfter(err, now); got != tc.wantWait {
					t.Fatalf("%s: RetryAfter(%v) = %s, want %s", t.Name(), err, got, tc.wantWait)
				}
			})
		}
	})
	t.Run("arbitrary_transport_coded_401_stays_final", func(t *testing.T) {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, `{"code":"BROKER_TOKEN_NOT_ACTIVE","error":"unauthorized"}`)
		}))
		defer server.Close()
		_, err := NewWithTransport(server.URL, server.Client().Transport).Publish(
			context.Background(), "notifications.role.legion-demo-architect", "held", map[string]string{"kind": "held"}, "legion-outbox:9")
		refusal, final := FinalRefusal(err)
		if !final || refusal.Status != http.StatusUnauthorized || refusal.Code != "BROKER_TOKEN_NOT_ACTIVE" {
			t.Fatalf("FinalRefusal(%v) = (%+v, %t), want final 401 BROKER_TOKEN_NOT_ACTIVE for arbitrary NewWithTransport", err, refusal, final)
		}
	})
}

// A message in an agent's name goes through the listener's direct-message route with the fields
// its sendHandler reads (listenerwire.SendRequest, a message body plus target_session): the
// agent as source_session, the envelope it answers as in_reply_to, and the idempotency key the
// listener scopes its dedupe key by. It carries no `handoff` field, unlike every publish of the
// daemon's: a message to a target that is stopped must reach that target's own daemon, and the
// mark Send's caller puts on each such message is what keeps that daemon from answering the
// hand-off. A refusal names the listener's error.
func TestSendPostsADirectMessageInTheAgentsName(t *testing.T) {
	refuse := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer envoy-bearer" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
			t.Fatalf("request = %s %s, want POST /v1/messages/send", r.Method, r.URL.Path)
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		want := map[string]any{
			"target_session": "ses_asker", "source": "agent", "source_session": "ses_tester", "message": "Plum.",
			"in_reply_to": "evt-1", "idempotency_key": "0123456789abcdef0123456789abcdef",
		}
		for key, value := range want {
			if body[key] != value {
				t.Fatalf("send body %s = %v, want %v (body %v)", key, body[key], value, body)
			}
		}
		if len(body) != len(want) {
			t.Fatalf("send body = %v, want exactly %v", body, want)
		}
		if refuse {
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"no live session ses_asker"}`))
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	message := Message{Target: "ses_asker", SourceSession: "ses_tester", Text: "Plum.", InReplyTo: "evt-1", IdempotencyKey: "0123456789abcdef0123456789abcdef"}
	if err := New(server.URL, "envoy-bearer").Send(context.Background(), message); err != nil {
		t.Fatal(err)
	}
	refuse = true
	if err := New(server.URL, "envoy-bearer").Send(context.Background(), message); err == nil || !strings.Contains(err.Error(), "no live session ses_asker") || !errors.Is(err, ErrRefused) {
		t.Fatalf("refused send = %v, want the listener's refusal, ErrRefused", err)
	}
}

// A send's answer that is a 4xx is ErrRefused, a refusal a second send meets again, unless it is an
// outage (listenerwire.Outage): a 408 or a 429, which a later send may outlast, as RoleHolder reads
// them. A 5xx is no refusal either. Each is an error naming the status.
func TestSendRefusesForGoodOnlyA4xxThatIsNoOutage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status  int
		refused bool
	}{
		{http.StatusBadRequest, true},
		{http.StatusNotFound, true},
		{http.StatusConflict, true},
		{http.StatusRequestTimeout, false},
		{http.StatusTooManyRequests, false},
		{http.StatusInternalServerError, false},
		{http.StatusServiceUnavailable, false},
	} {
		t.Run(http.StatusText(tc.status), func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
			}))
			defer server.Close()
			err := New(server.URL, "").Send(context.Background(), Message{Target: "ses_asker", SourceSession: "ses_tester", Text: "Plum.", IdempotencyKey: "k1"})
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(tc.status)) {
				t.Fatalf("a send answered %d = %v, want an error naming the status", tc.status, err)
			}
			if refused := errors.Is(err, ErrRefused); refused != tc.refused {
				t.Errorf("a send answered %d is ErrRefused %t, want %t: %v", tc.status, refused, tc.refused, err)
			}
		})
	}
}

// A message for a session that is running now and for nobody else carries `"handoff": false`, so
// a listener that finds no live session does not hand it to that agent's daemon: the answer loop
// sends one when the agent it has an answer for started again.
func TestSendForALiveSessionOnlyCarriesHandoffFalse(t *testing.T) {
	var body map[string]any
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		w.WriteHeader(http.StatusNotFound)
		_, _ = w.Write([]byte(`{"error":"no live session ses_asker"}`))
	}))
	defer server.Close()
	message := Message{Target: "ses_asker", SourceSession: "ses_tester", Text: "Plum.", IdempotencyKey: "agent.ses_asker.k9", LiveOnly: true}
	if err := New(server.URL, "").Send(context.Background(), message); !errors.Is(err, ErrRefused) {
		t.Fatalf("send = %v, want ErrRefused", err)
	}
	if body["handoff"] != false {
		t.Fatalf("send body = %v, want handoff false", body)
	}
}

// Every publish of the daemon opts out of the listener's hand-off: its body carries "handoff":
// false, so the listener hands no notice to a stopped agent's daemon (optedOutOfHandoff,
// packages/envoy/cmd/listener). A handed-off notice answers 200, and the outbox records an
// owner-step that a 200 answers as told (ownerStepTold), although no turn of the owner heard it.
// The daemon's publishers are Publish, which answers the holder the listener stored the message
// for, and PublishKept. A stand-in listener records each request body as it came, so a body with
// no handoff field fails as a body with handoff: true does.
func TestEveryPublishOfTheDaemonOptsOutOfTheHandOff(t *testing.T) {
	const topic = "notifications.role.legion-demo-architect"
	for _, tc := range []struct {
		name    string
		publish func(*HTTPPublisher) error
	}{
		{"Publish", func(p *HTTPPublisher) error {
			_, err := p.Publish(context.Background(), topic, "owner-step on DEMO-1", "owner-step on DEMO-1", "legion-outbox:12")
			return err
		}},
		{"PublishKept", func(p *HTTPPublisher) error {
			_, _, err := p.PublishKept(context.Background(), topic, "owner-step on DEMO-1", "owner-step on DEMO-1", "legion-outbox:12")
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var bodies []map[string]json.RawMessage
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				var body map[string]json.RawMessage
				if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				bodies = append(bodies, body)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write([]byte(`{"event_id":"evt-1","topic":"` + topic + `","holder":"ses_a","holder_state":"live"}`))
			}))
			defer server.Close()

			if err := tc.publish(New(server.URL, "")); err != nil {
				t.Fatalf("%s: %v", tc.name, err)
			}
			if len(bodies) != 1 {
				t.Fatalf("%s sent %d requests, want one", tc.name, len(bodies))
			}
			handoff, ok := bodies[0]["handoff"]
			if !ok || string(handoff) != "false" {
				t.Fatalf("%s sent handoff %q (present %t), want false: the listener hands a body without it to a stopped agent's daemon, and its 200 reads as told",
					tc.name, handoff, ok)
			}
		})
	}
}
