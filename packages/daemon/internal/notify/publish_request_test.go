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
	"time"

	"github.com/sjawhar/legion/daemon/internal/notify/publishfixture"
)

func publishCaptured(t *testing.T, fixture publishfixture.Fixture, sent []byte) (string, []byte, error) {
	delivery, body, err := replayPublishCapture(t, fixture, sent, false)
	return delivery.Holder, body, err
}

func replayPublishCapture(t *testing.T, fixture publishfixture.Fixture, sent []byte, kept bool) (Delivery, []byte, error) {
	t.Helper()
	var request struct {
		Topic     string `json:"topic"`
		Message   string `json:"message"`
		Payload   string `json:"payload"`
		DedupeKey string `json:"dedupe_key"`
		Source    string `json:"source_session"`
		KeepFor   string `json:"keep_for"`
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

	publisher := New(server.URL, "capture-token")
	var answer Delivery
	var err error
	if kept {
		window, parseErr := time.ParseDuration(request.KeepFor)
		if parseErr != nil {
			t.Fatalf("parse the capture's keep_for: %v", parseErr)
		}
		answer, err = publisher.WithSourceSession(request.Source).PublishKeptNotice(context.Background(), request.Topic,
			request.Message, json.RawMessage(request.Payload), request.DedupeKey, NoticeWindow{KeepFor: window})
	} else {
		answer.Holder, err = publisher.Publish(context.Background(), request.Topic, request.Message,
			json.RawMessage(request.Payload), request.DedupeKey)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(bodies) != 1 {
		t.Fatalf("Publish of %s sent %d requests, want one", fixture.Answer, len(bodies))
	}
	return answer, bodies[0], err
}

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

func excerptOf(value json.RawMessage) string {
	if len(value) > 120 {
		return string(value[:120]) + "…"
	}
	return string(value)
}

type capturedReading int

const (
	readHolder capturedReading = iota
	readNoHolder
	readUnresponsive
	readRefusedByHolder
	readPublishDenied
	readNotDelivered
	readMessageRefused
	readRetried
	readKept
	readAnswerLost
)

func typedRefusal(err error) string {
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
				if !errors.As(err, &refused) || refused.Holder != answer.Holder || typedRefusal(err) != "ErrRefusedByHolder" {
					t.Fatalf("Publish answered %v, want ErrRefusedByHolder naming %q", err, answer.Holder)
				}
				return
			case readPublishDenied:
				if typedRefusal(err) != "ErrPublishDenied" {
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
			if named := typedRefusal(err); named != "" {
				t.Fatalf("Publish answered %v, read as %s; want none of ErrNoHolder, ErrHolderUnresponsive, ErrRefusedByHolder and ErrPublishDenied", err, named)
			}
		})
	}
}
