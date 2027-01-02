package notify

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/listenerwire"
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
		if r.Header.Get("Authorization") != "Bearer envoy-bearer" {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
			t.Fatalf("request = %s %s, want POST /v1/messages/publish", r.Method, r.URL.Path)
		}
		var body listenerwire.PublishRequest
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			w.WriteHeader(http.StatusBadRequest)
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

			taken, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-tester", "hold on DEMO-1", map[string]string{"step": "hold"}, "legion-outbox:9")
			if err != nil || taken.Holder != tc.holder {
				t.Fatalf("publish answered by %q = holder %q, %v; want holder %q and no error", tc.body, taken.Holder, err, tc.holder)
			}
		})
	}
}

func TestHTTPPublisherRefusalNamesTheListenerError(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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

func TestANoHolderRefusalStatesTheEventIDOnlyWhereTheListenerSaysIt(t *testing.T) {
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		stated   string
		noHolder bool
	}{
		{"a listener that names the notice's id", http.StatusNotFound, `{"error":"no holder for role legion-legion-legion-1-architect","reason":"unclaimed","claim_revision":0,"event_id":"091b54116fdda1938ee1a60758dec6b5"}`, "091b54116fdda1938ee1a60758dec6b5", true},
		{"a lapsed holder's refusal that names it", http.StatusNotFound, `{"error":"role legion-legion-legion-1-architect holder ses_a lapsed; claim retained (last seen 1)","reason":"holder_lapsed","holder":"ses_a","last_seen":1,"claim_released":false,"claim_revision":3,"event_id":"091b54116fdda1938ee1a60758dec6b5"}`, "091b54116fdda1938ee1a60758dec6b5", true},
		{"a listener of an earlier release", http.StatusNotFound, `{"error":"no holder for role legion-legion-legion-1-architect","reason":"unclaimed","claim_revision":0}`, "", true},
		{"a route the listener lacks, whatever it names", http.StatusNotFound, `{"error":"not found","event_id":"091b54116fdda1938ee1a60758dec6b5"}`, "", false},
		{"a stream that is down, whatever it names", http.StatusInternalServerError, `{"error":"nats: no response from stream","event_id":"091b54116fdda1938ee1a60758dec6b5"}`, "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()

			_, err := NewWithTransport(server.URL, http.DefaultTransport, "legion-daemon:LEGION").Publish(context.Background(),
				"notifications.role.legion-legion-legion-1-architect", "held on LEGION-1", map[string]string{"kind": "held"}, "legion-outbox:106:1767225600000000")
			if err == nil {
				t.Fatalf("publish answered by %d %s = no error, want a refusal", tc.status, tc.body)
			}
			if got := StatedEventID(err); got != tc.stated {
				t.Fatalf("StatedEventID(%v) = %q, want %q", err, got, tc.stated)
			}
			if got := errors.Is(err, ErrNoHolder); got != tc.noHolder {
				t.Fatalf("errors.Is(%v, ErrNoHolder) = %t, want %t", err, got, tc.noHolder)
			}
			if tc.noHolder && !errors.Is(err, ErrPublishRefused) {
				t.Fatalf("errors.Is(%v, ErrPublishRefused) = false, want a refusal of the message itself", err)
			}
		})
	}
	if got := StatedEventID(nil); got != "" {
		t.Fatalf("StatedEventID(nil) = %q, want none", got)
	}
}

func TestTheAcceptedNoticeNamesOnlyTheStoredCopyOfTheExactPublish(t *testing.T) {
	const (
		origin = "legion-daemon:LEGION"
		topic  = "notifications.role.legion-legion-legion-1-architect"
		key    = "legion-outbox:106:1767225600000000:r1"
		text   = "review the changed plan"
		actual = "6e42ada475bb41d1b1d24517d5c747a6"
	)
	for _, tc := range []struct {
		name   string
		change func(*listenerwire.PublishResponse)
		want   string
	}{
		{name: "the actual copy stored by the earlier listener", want: actual},
		{name: "the same stored copy on an exact replay", change: func(a *listenerwire.PublishResponse) { a.Duplicate = true }, want: actual},
		{name: "another publisher", change: func(a *listenerwire.PublishResponse) { a.SourceSession = "legion-daemon:OTHER" }},
		{name: "another topic", change: func(a *listenerwire.PublishResponse) { a.Topic = topic + "-other" }},
		{name: "another attempt", change: func(a *listenerwire.PublishResponse) { a.DedupeKey = key + "0" }},
		{name: "another summary", change: func(a *listenerwire.PublishResponse) { a.PayloadSummary = "different summary" }},
		{name: "another payload", change: func(a *listenerwire.PublishResponse) { a.Payload = `{"kind":"other"}` }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answer := listenerwire.PublishResponse{Holder: "ses-root", Envelope: listenerwire.Envelope{
				EventID: actual, Source: "agent", SourceSession: origin, Topic: topic, DedupeKey: key,
				PayloadSummary: text, Payload: `{"kind":"held"}`,
			}}
			if tc.change != nil {
				tc.change(&answer)
			}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(answer)
			}))
			t.Cleanup(server.Close)
			got, err := NewWithTransport(server.URL, http.DefaultTransport, origin).Publish(t.Context(), topic, text, map[string]string{"kind": "held"}, key)
			if err != nil || got.Holder != "ses-root" || got.StoredEventID != tc.want {
				t.Fatalf("publish answered %+v, %v, want holder ses-root and stored event ID %q", got, err, tc.want)
			}
		})
	}
}

func TestOnlyAPublisherWithTheDaemonsBrokerTokenHasANoticeOrigin(t *testing.T) {
	if got := NewWithTransport("http://listener.invalid", http.DefaultTransport, "legion-daemon:LEGION").NoticeOrigin(); got != "legion-daemon:LEGION" {
		t.Fatalf("broker publisher's NoticeOrigin() = %q, want legion-daemon:LEGION", got)
	}
	if got := New("http://listener.invalid", "envoy-token").NoticeOrigin(); got != "" {
		t.Fatalf("Envoy-token publisher's NoticeOrigin() = %q, want none", got)
	}
}

func TestAPublishTheListenerRefusesIsMarkedByItsStatusAlone(t *testing.T) {
	for _, tc := range []struct {
		name      string
		status    int
		body      string
		cut       bool
		refused   bool
		undecided string
		keeps     int
	}{
		{"404 session_stopped", http.StatusNotFound, `{"error":"the session of the role's holder stopped","reason":"session_stopped"}`, false, true, "", 0},
		{"409 session_stopped", http.StatusConflict, `{"error":"the session is stopped","reason":"session_stopped"}`, false, true, "", 0},
		{"409 lost", http.StatusConflict, `{"error":"the record of this send ended","reason":"lost"}`, false, true, "", 0},
		{"403 of another reason", http.StatusForbidden, `{"error":"this caller may not send to the role","reason":"caller"}`, false, true, "", 0},
		{"404 whose body is no JSON", http.StatusNotFound, `<html><body>404 Not Found</body></html>`, false, true, "", 0},
		{"403 whose body is no JSON", http.StatusForbidden, `Forbidden`, false, true, "", 0},
		{"403 with no error", http.StatusForbidden, `{"message":"forbidden"}`, false, true, "", 0},
		{"control: 404 whose body is cut off", http.StatusNotFound, `{"error":"no holder`, true, false, "unreadable", 0},
		{"404 whose complete body exceeds the diagnostic limit", http.StatusNotFound, strings.Repeat("Z", 5000), false, true, "", 4096},
		{"control: 404 cut off after the diagnostic limit", http.StatusNotFound, strings.Repeat("Z", 5000), true, false, "unreadable", 0},
		{"control: 401", http.StatusUnauthorized, `{"error":"unauthorized"}`, false, false, "error_401", 0},
		{"control: 410 whose body is no JSON", http.StatusGone, `<html><body>410 Gone</body></html>`, false, false, "error_410", 0},
		{"control: 421", http.StatusMisdirectedRequest, `{"error":"request Host is not a host this listener serves"}`, false, false, "error_421", 0},
		{"control: 500", http.StatusInternalServerError, `{"error":"nats: no response from stream"}`, false, false, "error_500", 0},
		{"control: 503", http.StatusServiceUnavailable, `{"error":"envoy: the message bus did not answer"}`, false, false, "error_503", 0},
		{"control: 503 whose body is cut off", http.StatusServiceUnavailable, `{"error":"envoy: the message`, true, false, "unreadable", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if tc.cut {
					w.Header().Set("Content-Length", strconv.Itoa(len(tc.body)+64))
				}
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
				if tc.cut {
					w.(http.Flusher).Flush()
					if conn, _, err := w.(http.Hijacker).Hijack(); err == nil {
						_ = conn.Close()
					}
				}
			}))
			defer server.Close()

			_, err := New(server.URL, "").Publish(context.Background(), "notifications.role.legion-demo-controller", "held on DEMO-1", map[string]string{"kind": "held"}, "legion-outbox:9:1797665400123456")
			if err == nil || errors.Is(err, ErrPublishRefused) != tc.refused || typedRefusal(err) != "" {
				t.Fatalf("publish error = %v, marked refused: %t, read as %q; want a plain refusal, marked refused: %t", err, errors.Is(err, ErrPublishRefused), typedRefusal(err), tc.refused)
			}
			var undecided *UndecidedError
			if errors.As(err, &undecided) == tc.refused || !tc.refused && (undecided.Answer != tc.undecided || undecided.Role != "legion-demo-controller") {
				t.Fatalf("publish error = %v, read as %+v; want one that decides nothing with the answer %q, or a refusal: %t", err, undecided, tc.undecided, tc.refused)
			}
			if tc.cut && !errors.Is(err, io.ErrUnexpectedEOF) {
				t.Fatalf("publish error for cut body = %v; want the unexpected end of the body it read", err)
			}
			if keeps := strings.Count(err.Error(), "Z"); keeps != tc.keeps {
				t.Fatalf("the publish error keeps %d bytes of a long refusal, want %d", keeps, tc.keeps)
			}
		})
	}
}

func TestAPublishThatTheListenerCallsEndedIsOver(t *testing.T) {
	const said = "envoy: the message to role legion-demo-implementer under this key has ended unread (expired)"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(`{"error":"` + said + `"}`))
	}))
	defer server.Close()
	publisher := New(server.URL, "")
	for name, publish := range map[string]func(context.Context, string, string, any, string) (Published, error){"kept": publisher.PublishKept, "not kept": publisher.Publish} {
		t.Run(name, func(t *testing.T) {
			taken, err := publish(t.Context(), "notifications.role.legion-demo-implementer", "held on DEMO-1", nil, "legion-outbox:11")
			var ended *EndedError
			if !errors.As(err, &ended) || ended.Reason != said || taken != (Published{}) {
				t.Fatalf("the publish answered %+v, %v; want the end with the listener's words", taken, err)
			}
			if errors.Is(err, ErrPublishRefused) || errors.As(err, new(*UndecidedError)) {
				t.Errorf("%v reads as a refusal, which goes out again under a new key, or as no decision, which goes out again under its own", err)
			}
		})
	}
}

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

			taken, err := New(server.URL, "").PublishKept(context.Background(), "notifications.role.legion-demo-implementer",
				"the end of DEMO-1's testing phase", "the end of DEMO-1's testing phase", "legion-outbox:11")
			if taken.Kept != tc.kept {
				t.Fatalf("kept publish kept = %t with %v, want %t", taken.Kept, err, tc.kept)
			}
			wantHolder := ""
			if tc.status == http.StatusOK {
				wantHolder = "ses_a"
			}
			if taken.Holder != wantHolder {
				t.Fatalf("kept publish named holder %q, want %q", taken.Holder, wantHolder)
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

func TestHTTPPublisherTellsTheConfirmedSendAnswersApart(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body         string
		notDelivered *ErrNotDelivered
		refused      *ErrRefusedByHolder
		denied       *ErrPublishDenied
	}{
		{"the holder sent no receipt", http.StatusGatewayTimeout,
			`{"error":"role legion-demo-architect: event evt-1 was not confirmed by its holder within 4s (receipt_timeout)","reason":"receipt_timeout","event_id":"evt-1","dedupe_key":"legion-outbox:9","holder":"ses_a","attempts":2}`,
			&ErrNotDelivered{Reason: "receipt_timeout", Holder: "ses_a", EventID: "evt-1"}, nil, nil},
		{"the forward never reached the server", http.StatusGatewayTimeout,
			`{"error":"role legion-demo-architect: event evt-2 was not confirmed by its holder within 4s (delivery_failed)","reason":"delivery_failed","event_id":"evt-2","dedupe_key":"legion-outbox:9","holder":"","attempts":0}`,
			&ErrNotDelivered{Reason: ReasonDeliveryFailed, EventID: "evt-2"}, nil, nil},
		{"the holder does not advertise the delivery mode", http.StatusForbidden,
			`{"error":"session ses_a (architect) does not advertise prompt","reason":"capability","holder":"ses_a"}`, nil, &ErrRefusedByHolder{Holder: "ses_a"}, nil},
		{"the listener's own grant denied the forward", http.StatusForbidden,
			`{"error":"envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to \"notifications.agent.ses_a\": nats: permissions violation: Permissions Violation for Publish to \"notifications.agent.ses_a\""}`,
			nil, nil, &ErrPublishDenied{Message: `envoy: the message bus denied the publish under this listener's own permissions: bus: NATS denied the publish to "notifications.agent.ses_a": nats: permissions violation: Permissions Violation for Publish to "notifications.agent.ses_a"`}},
		{"a gateway timeout that is not JSON", http.StatusGatewayTimeout, `upstream request timeout`, nil, nil, nil},
		{"a gateway timeout with no reason", http.StatusGatewayTimeout, `{"error":"gateway timeout"}`, nil, nil, nil},
		{"a gateway timeout with another reason", http.StatusGatewayTimeout, `{"error":"not confirmed","reason":"not_confirmed"}`, nil, nil, nil},
		{"a forbidden answer the listener does not write", http.StatusForbidden, `{"error":"forbidden"}`, nil, nil, nil},
		{"a forbidden answer that is not JSON", http.StatusForbidden, `forbidden`, nil, nil, nil},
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
			if errors.Is(err, ErrNoHolder) {
				t.Fatalf("errors.Is(%v, ErrNoHolder) = true, want a holder that exists", err)
			}
		})
	}
}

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
			err := newTestPublisher(server, "").Send(context.Background(), Message{Target: "ses_asker", SourceSession: "ses_tester", Text: "Plum.", IdempotencyKey: "k1"})
			if err == nil || !strings.Contains(err.Error(), strconv.Itoa(tc.status)) {
				t.Fatalf("a send answered %d = %v, want an error naming the status", tc.status, err)
			}
			if refused := errors.Is(err, ErrRefused); refused != tc.refused {
				t.Errorf("a send answered %d is ErrRefused %t, want %t: %v", tc.status, refused, tc.refused, err)
			}
		})
	}
}

// A send the listener answers 400 or 413 with its reason refuses the message itself, as a publish
// does (TestHTTPPublisherTellsARefusalOfTheMessageItselfApart), and stays ErrRefused for every
// caller that reads only that. Any other refusal, or a 400 or 413 with no reason, stays ErrRefused alone.
func TestSendTellsARefusalOfTheMessageItselfApart(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		status  int
		body    string
		refused *ErrMessageRefused
	}{
		{"a message NATS does not take whole", http.StatusRequestEntityTooLarge,
			`{"error":"bus: the message is too large: nats: maximum payload exceeded"}`,
			&ErrMessageRefused{Status: http.StatusRequestEntityTooLarge, Message: "bus: the message is too large: nats: maximum payload exceeded"}},
		{"a field the listener requires", http.StatusBadRequest, `{"error":"message is required","expected":["message"]}`,
			&ErrMessageRefused{Status: http.StatusBadRequest, Message: "message is required"}},
		{"control: a 413 that is not JSON", http.StatusRequestEntityTooLarge, `<html>413 Request Entity Too Large</html>`, nil},
		{"control: a 400 with no error", http.StatusBadRequest, `{}`, nil},
		{"control: no such session", http.StatusNotFound, `{"error":"no such session"}`, nil},
		{"control: a send the listener forbids", http.StatusForbidden, `{"error":"the session may not send to that target"}`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					t.Errorf("request = %s %s, want POST /v1/messages/send", r.Method, r.URL.Path)
				}
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			}))
			defer server.Close()
			err := newTestPublisher(server, "").Send(context.Background(), Message{Target: "ses_merger", SourceSession: "ses_daemon", Text: "Plum.", IdempotencyKey: "k1", LiveOnly: true})
			if !errors.Is(err, ErrRefused) {
				t.Fatalf("a send answered %d = %v, want ErrRefused, which every caller of Send reads", tc.status, err)
			}
			var refused ErrMessageRefused
			if got := errors.As(err, &refused); got != (tc.refused != nil) || got && refused != *tc.refused {
				t.Fatalf("errors.As(%v, ErrMessageRefused) = %t with %+v, want %+v", err, got, refused, tc.refused)
			}
			var denied ErrPublishDenied
			if errors.As(err, &denied) || errors.Is(err, ErrNoHolder) {
				t.Fatalf("a send answered %d = %v, want neither a publish denial nor a missing holder", tc.status, err)
			}
		})
	}
}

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
			_, err := p.PublishKept(context.Background(), topic, "owner-step on DEMO-1", "owner-step on DEMO-1", "legion-outbox:12")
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
