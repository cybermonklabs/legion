package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

// publishCaptured publishes, through Publish or PublishKept according to keep, the topic, message, payload and dedupe key of the
// request fixture saved (sent, its bytes as publishfixture.Read gives them), to a stand-in
// listener that answers with the answer fixture captured: its status, its headers but
// Content-Length, and its body. It answers what Publish answered and the body of the one request
// the stand-in took. The payload is the notice as the request carried it, a JSON document in a
// string, handed to Publish as that document (json.RawMessage), whose encoding is its own bytes.
func publishCaptured(t *testing.T, fixture publishfixture.Fixture, sent []byte) (string, []byte, error) {
	t.Helper()
	var request struct {
		Topic     string `json:"topic"`
		Message   string `json:"message"`
		Payload   string `json:"payload"`
		DedupeKey string `json:"dedupe_key"`
		Keep      bool   `json:"keep"`
	}
	if err := json.Unmarshal(sent, &request); err != nil {
		t.Fatalf("decode the request %s saved: %v", fixture.Answer, err)
	}
	var mu sync.Mutex
	var bodies [][]byte
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if err != nil || r.Method != http.MethodPost || r.URL.Path != "/v1/messages/publish" {
			http.Error(w, "the stand-in takes a publish alone", http.StatusTeapot)
			return
		}
		mu.Lock()
		bodies = append(bodies, body)
		mu.Unlock()
		for name, value := range fixture.Response.Headers {
			if name != "Content-Length" {
				w.Header().Set(name, value)
			}
		}
		w.WriteHeader(fixture.Response.Status)
		_, _ = io.WriteString(w, fixture.Response.Body)
	}))
	defer server.Close()

	publisher := NewWithTransport(server.URL, server.Client().Transport)
	publisher.token = "capture-token"
	var holder string
	var err error
	if request.Keep {
		_, err = publisher.PublishKept(context.Background(), request.Topic, request.Message,
			json.RawMessage(request.Payload), request.DedupeKey)
	} else {
		holder, err = publisher.Publish(context.Background(), request.Topic, request.Message,
			json.RawMessage(request.Payload), request.DedupeKey)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("Publish of %s sent %d requests, want one", fixture.Answer, len(bodies))
	}
	return holder, bodies[0], err
}

// For each captured fixture, the request Publish sends with that fixture's topic, message, payload
// and dedupe key holds every key of the request body saved with the fixture, each with the same
// bytes, and no other key: the request each fixture saved is the role publish request Publish
// sends for those four, "handoff": false among its keys (testdata/publish/README.md).
//
// The control: publish with a request that leaves "handoff" out sends a body without that key,
// which the saved request holds.
func TestPublishSendsTheCapturedRequest(t *testing.T) {
	t.Parallel()
	for _, id := range slices.Sorted(maps.Keys(capturedAnswerRules)) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fixture, saved, err := publishfixture.Read(capturedAnswersDir, id)
			if err != nil {
				t.Fatalf("read the fixture %s: %v", id, err)
			}
			_, sent, _ := publishCaptured(t, fixture, saved)
			var want, got map[string]json.RawMessage
			if err := json.Unmarshal(saved, &want); err != nil {
				t.Fatalf("decode the request %s saved: %v", id, err)
			}
			if err := json.Unmarshal(sent, &got); err != nil {
				t.Fatalf("decode the request Publish sent: %v", err)
			}
			for key, value := range want {
				if sentValue, ok := got[key]; !ok || !bytes.Equal(sentValue, value) {
					t.Errorf("Publish sent %s %s (present %t), where the captured request holds %s", key, excerptOf(sentValue), ok, excerptOf(value))
				}
			}
			for key, value := range got {
				if _, ok := want[key]; !ok {
					t.Errorf("Publish sent %s %s, which the captured request does not hold", key, excerptOf(value))
				}
			}
		})
	}
}

// excerptOf is value as a failure names it: its first 120 bytes.
func excerptOf(value json.RawMessage) string {
	if len(value) > 120 {
		return string(value[:120]) + "…"
	}
	return string(value)
}

// capturedReading is how Publish reads an answer of the publish route, and so what a role-notice
// outbox row does with it (the daemon's noticeAnswered).
type capturedReading int

const (
	// readHolder is a 200: the holder its body names, told.
	readHolder capturedReading = iota
	// readNoHolder is ErrNoHolder: held for the architect.
	readNoHolder
	// readUnresponsive is ErrHolderUnresponsive: the row waits.
	readUnresponsive
	// readRefusedByHolder is ErrRefusedByHolder naming the holder its body names: finished
	// undelivered.
	readRefusedByHolder
	// readPublishDenied is ErrPublishDenied: finished undelivered.
	readPublishDenied
	// readNotDelivered is ErrNotDelivered with the reason and the holder its body names: held
	// again under the same key for receipt_timeout, retried under it for delivery_failed.
	readNotDelivered
	// readMessageRefused is ErrMessageRefused with the answer's status, which FinalRefusal reads
	// as final: finished undelivered.
	readMessageRefused
	// readStreamRefused is ErrStreamRefused, the 409 stream_refused, which FinalRefusal reads as
	// final: finished undelivered.
	readStreamRefused
	// readFinal is a plain refusal, which FinalRefusal reads as final by its status: finished
	// undelivered.
	readFinal
	// readRetried is a plain error that no rule ends: retried on the row's backoff under the same
	// dedupe key.
	readRetried
)

// endsParksOrHolds is the name of each error by which a role-notice outbox row is finished, waits
// or is held for the architect rather than published again under its key, and "" for none: the
// two no-holder answers, the two 403s noticeAnswered names, and every other answer FinalRefusal
// reads as final (the daemon's refusedForGood).
func endsParksOrHolds(err error) string {
	var refused ErrRefusedByHolder
	var denied ErrPublishDenied
	switch {
	case errors.Is(err, ErrNoHolder):
		return "ErrNoHolder"
	case errors.Is(err, ErrHolderUnresponsive):
		return "ErrHolderUnresponsive"
	case errors.As(err, &refused):
		return "ErrRefusedByHolder"
	case errors.As(err, &denied):
		return "ErrPublishDenied"
	}
	if _, final := FinalRefusal(err); final {
		return "FinalRefusal"
	}
	return ""
}

// Publish reads every captured answer of the publish route as its rule's reading says: the
// holder each 200 names, read from its body's holder; ErrNoHolder, ErrHolderUnresponsive,
// ErrRefusedByHolder naming the holder for 403-capability apart from ErrPublishDenied for
// 403-publish-denied, and ErrNotDelivered with its reason and holder; ErrMessageRefused with the
// answer's status for each 413, ErrStreamRefused for 409-stream-refused, and a plain refusal for
// 401-unauthorized and 421-host, each a refusal FinalRefusal reads as final, of the answer's
// status, which finishes the row; and for every answer the row publishes again under its key, the
// 503s that say the message may be stored among them, an error that is none of those that finish,
// park or hold the row (endsParksOrHolds). Each fixture is replayed by a stand-in listener as it
// was captured.
//
// The controls: the parser that reads the holder from another key fails on 200-holder; one that
// reads every 403 as the holder's capability refusal fails on 403-publish-denied; one that reads
// every refusal naming no holder as ErrNoHolder fails on each 503; a FinalRefusal that reads a
// 5xx as final fails on each 503 and on 500-claim-unreadable, and one that reads a 401 as no
// final refusal fails on 401-unauthorized.
func TestPublishAnswersTheHolderTheListenerForwardedTo(t *testing.T) {
	t.Parallel()
	for _, id := range slices.Sorted(maps.Keys(capturedAnswerRules)) {
		reading := capturedAnswerRules[id].reading
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fixture, saved, err := publishfixture.Read(capturedAnswersDir, id)
			if err != nil {
				t.Fatalf("read the fixture %s: %v", id, err)
			}
			holder, _, err := publishCaptured(t, fixture, saved)
			var answer struct {
				Holder string `json:"holder"`
				Reason string `json:"reason"`
			}
			if jsonErr := json.Unmarshal([]byte(fixture.Response.Body), &answer); jsonErr != nil {
				t.Fatalf("decode the answer of %s: %v", id, jsonErr)
			}
			if reading == readHolder {
				if err != nil || answer.Holder == "" || holder != answer.Holder {
					t.Fatalf("Publish answered %q, %v; want the holder %q the answer names, and no error", holder, err, answer.Holder)
				}
				return
			}
			if err == nil || holder != "" {
				t.Fatalf("Publish answered %q, %v; want a refusal and no holder", holder, err)
			}
			var refused ErrRefusedByHolder
			var notDelivered ErrNotDelivered
			var messageRefused ErrMessageRefused
			var streamRefused ErrStreamRefused
			switch reading {
			case readNoHolder:
				if !errors.Is(err, ErrNoHolder) || errors.Is(err, ErrHolderUnresponsive) {
					t.Fatalf("Publish answered %v, want ErrNoHolder", err)
				}
				return
			case readUnresponsive:
				if !errors.Is(err, ErrHolderUnresponsive) || errors.Is(err, ErrNoHolder) {
					t.Fatalf("Publish answered %v, want ErrHolderUnresponsive", err)
				}
				return
			case readRefusedByHolder:
				if !errors.As(err, &refused) || refused.Holder != answer.Holder || endsParksOrHolds(err) != "ErrRefusedByHolder" {
					t.Fatalf("Publish answered %v, want ErrRefusedByHolder naming %q", err, answer.Holder)
				}
				return
			case readPublishDenied:
				if endsParksOrHolds(err) != "ErrPublishDenied" {
					t.Fatalf("Publish answered %v, want ErrPublishDenied", err)
				}
				return
			case readNotDelivered:
				if !errors.As(err, &notDelivered) || notDelivered.Reason != answer.Reason || notDelivered.Holder != answer.Holder {
					t.Fatalf("Publish answered %v, want ErrNotDelivered of %q naming %q", err, answer.Reason, answer.Holder)
				}
			case readMessageRefused:
				if !errors.As(err, &messageRefused) || messageRefused.Status != fixture.Response.Status {
					t.Fatalf("Publish answered %v, want ErrMessageRefused of %d", err, fixture.Response.Status)
				}
				if refusal, final := FinalRefusal(err); !final || refusal.Status != fixture.Response.Status {
					t.Fatalf("FinalRefusal(%v) = %+v, %t, want a final refusal of %d", err, refusal, final, fixture.Response.Status)
				}
				return
			case readStreamRefused:
				if !errors.As(err, &streamRefused) {
					t.Fatalf("Publish answered %v, want ErrStreamRefused", err)
				}
				if refusal, final := FinalRefusal(err); !final || refusal.Status != 409 || refusal.Code != "stream_refused" {
					t.Fatalf("FinalRefusal(%v) = %+v, %t, want 409 stream_refused", err, refusal, final)
				}
				return
			case readFinal:
				if errors.As(err, &notDelivered) || errors.As(err, &messageRefused) || errors.As(err, &streamRefused) {
					t.Fatalf("Publish answered %v, want a plain refusal", err)
				}
				if refusal, final := FinalRefusal(err); !final || refusal.Status != fixture.Response.Status || endsParksOrHolds(err) != "FinalRefusal" {
					t.Fatalf("FinalRefusal(%v) = %+v, %t, want a final refusal of %d, which finishes the row", err, refusal, final, fixture.Response.Status)
				}
				return
			case readRetried:
				if errors.As(err, &notDelivered) || errors.As(err, &messageRefused) {
					t.Fatalf("Publish answered %v, want a plain refusal", err)
				}
			}
			if named := endsParksOrHolds(err); named != "" {
				t.Fatalf("Publish answered %v, read as %s, which ends, parks or holds the row; want it published again under its key", err, named)
			}
		})
	}
}
