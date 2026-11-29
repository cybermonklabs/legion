package notify

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
)

// capturedFixtureIDs is the id of every fixture of capturedAnswersDir, in name order: each <id>.json
// beside capture.sh (testdata/publish/README.md).
func capturedFixtureIDs(t *testing.T) []string {
	t.Helper()
	entries, err := os.ReadDir(capturedAnswersDir)
	if err != nil {
		t.Fatalf("read %s: %v", capturedAnswersDir, err)
	}
	var ids []string
	for _, entry := range entries {
		if name := entry.Name(); strings.HasSuffix(name, ".json") {
			ids = append(ids, strings.TrimSuffix(name, ".json"))
		}
	}
	if len(ids) == 0 {
		t.Fatalf("%s holds no captured fixture", capturedAnswersDir)
	}
	return ids
}

// readCapturedFixture is the fixture of id, and the exact bytes of the request body it saved: the
// gzipped file it names, or its inline body compacted (testdata/publish/README.md).
func readCapturedFixture(t *testing.T, id string) (capturedAnswer, []byte) {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(capturedAnswersDir, id+".json"))
	if err != nil {
		t.Fatalf("read the fixture %s: %v", id, err)
	}
	var fixture capturedAnswer
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the fixture %s: %v", id, err)
	}
	if fixture.Request.BodyGzip == "" {
		var body bytes.Buffer
		if err := json.Compact(&body, fixture.Request.Body); err != nil {
			t.Fatalf("compact the request body of %s: %v", id, err)
		}
		return fixture, body.Bytes()
	}
	zipped, err := os.ReadFile(filepath.Join(capturedAnswersDir, fixture.Request.BodyGzip))
	if err != nil {
		t.Fatalf("read the request body of %s: %v", id, err)
	}
	reader, err := gzip.NewReader(bytes.NewReader(zipped))
	if err != nil {
		t.Fatalf("open the request body of %s: %v", id, err)
	}
	body, err := io.ReadAll(reader)
	if err != nil {
		t.Fatalf("read the request body of %s: %v", id, err)
	}
	return fixture, body
}

// publishCaptured publishes, through Publish, the topic, message, payload and dedupe key of the
// request fixture saved (sent, its exact bytes), to a stand-in listener that answers with the
// answer fixture captured: its status, its headers but Content-Length, and its body. It answers
// what Publish answered and the body of the one request the stand-in took. The payload is the
// notice as the request carried it, a JSON document in a string, handed to Publish as that
// document (json.RawMessage), whose encoding is its own bytes.
func publishCaptured(t *testing.T, fixture capturedAnswer, sent []byte) (string, []byte, error) {
	t.Helper()
	var request struct {
		Topic     string `json:"topic"`
		Message   string `json:"message"`
		Payload   string `json:"payload"`
		DedupeKey string `json:"dedupe_key"`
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

	holder, err := New(server.URL, "capture-token").Publish(context.Background(), request.Topic, request.Message,
		json.RawMessage(request.Payload), request.DedupeKey)
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("Publish of %s sent %d requests, want one", fixture.Answer, len(bodies))
	}
	return holder, bodies[0], err
}

// For each captured fixture, the request Publish sends with that fixture's topic, message, payload
// and dedupe key equals, key for key, the request body saved with the fixture: the fixtures are
// the answers to the very request the owner-step's publish makes, "handoff": false among its keys
// (testdata/publish/README.md).
//
// The control: publish with a request that leaves "handoff" out sends a body without that key,
// which the saved request holds.
func TestPublishSendsTheCapturedRequest(t *testing.T) {
	t.Parallel()
	for _, id := range capturedFixtureIDs(t) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			fixture, saved := readCapturedFixture(t, id)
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

// capturedReading is how Publish reads an answer of the publish route, by P2's list
// (dispatch://INFRA-4382/artifact/plan-md, "The answers of the publish route"), and so what the
// owner-step's row does with it (the daemon's noticeAnswered).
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
	// readMessageRefused is ErrMessageRefused with the answer's status: retried.
	readMessageRefused
	// readRetried is a plain error: retried on the row's backoff under the same dedupe key.
	readRetried
)

// capturedReadings is the reading of each answer of the list, by its id.
var capturedReadings = map[string]capturedReading{
	"503-starting":                            readRetried,
	"401-unauthorized":                        readRetried,
	"503-identity-unchecked":                  readRetried,
	"421-host":                                readRetried,
	"413-body":                                readMessageRefused,
	"200-holder":                              readHolder,
	"200-duplicate":                           readHolder,
	"404-unclaimed":                           readNoHolder,
	"404-lapsed-unresponsive":                 readUnresponsive,
	"404-lapsed-gone":                         readNoHolder,
	"403-capability":                          readRefusedByHolder,
	"403-publish-denied":                      readPublishDenied,
	"413-forward-too-large":                   readMessageRefused,
	"500-claim-unreadable":                    readRetried,
	"503-bus-unanswered":                      readRetried,
	"503-maybe-stored-in-process":             readRetried,
	"503-stored-copy-unreadable":              readRetried,
	"503-stored-copy-unreadable-maybe-stored": readRetried,
	"504-delivery-failed":                     readNotDelivered,
	"504-receipt-timeout":                     readNotDelivered,
}

// endsParksOrHolds is the name of each error by which the owner-step's row is finished, waits or is
// held for the architect rather than published again under its key, and "" for none.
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
	return ""
}

// Publish reads every captured answer of the publish route as P2's list reads it
// (capturedReadings): the holder each 200 names, read from its body's holder; ErrNoHolder,
// ErrHolderUnresponsive, ErrRefusedByHolder naming the holder for 403-capability apart from
// ErrPublishDenied for 403-publish-denied, ErrNotDelivered with its reason and holder, and
// ErrMessageRefused with the answer's status; and for every answer the row publishes again under
// its key, the 503s that say the message may be stored among them, an error that is none of the
// four that finish, park or hold the row. Each fixture is replayed by a stand-in listener as it
// was captured.
//
// The controls: the parser that reads the holder from another key fails on 200-holder; one that
// reads every 403 as the holder's capability refusal fails on 403-publish-denied; one that reads
// every refusal naming no holder as ErrNoHolder fails on each 503.
func TestPublishAnswersTheHolderTheListenerForwardedTo(t *testing.T) {
	t.Parallel()
	for _, id := range capturedFixtureIDs(t) {
		t.Run(id, func(t *testing.T) {
			t.Parallel()
			reading, listed := capturedReadings[id]
			if !listed {
				t.Fatalf("the fixture %s has no reading in the list", id)
			}
			fixture, saved := readCapturedFixture(t, id)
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
	// Every reading names an answer a fixture holds, so no reading outlives its answer.
	ids := capturedFixtureIDs(t)
	for id := range capturedReadings {
		if !slices.Contains(ids, id) {
			t.Errorf("the reading of %s names no captured fixture", id)
		}
	}
}
