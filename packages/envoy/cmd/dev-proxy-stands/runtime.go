package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/gcstest"
)

// runtimeStands steers faults without changing the product processes or their routes.
type runtimeStands struct {
	mu              sync.Mutex
	model           modelAnswerRequest
	dispatchFailure string
	calls           int
	answerCalls     int
	bucket          *gcstest.GCS
	answers         []dispatchAnswerReceipt
}

func newRuntimeStands() *runtimeStands {
	return &runtimeStands{model: modelAnswerRequest{Verdict: "grant"}, bucket: gcstest.New("judge-runtime")}
}

type dispatchAnswerReceipt struct {
	AskID string          `json:"ask_id"`
	Body  json.RawMessage `json:"body"`
}

func (s *runtimeStands) modelAnswer(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
	s.mu.Lock()
	answer := s.model
	s.calls++
	s.answerCalls++
	answerCall := s.answerCalls
	s.mu.Unlock()
	if answer.Error {
		http.Error(w, "controlled model error", http.StatusBadRequest)
		return true
	}
	if answer.Replay {
		reason := modelReason(seen.Body)
		answer.Verdict = "deny"
		var day int
		if i := strings.LastIndex(reason, "(request "); i >= 0 {
			if _, err := fmt.Sscanf(reason[i:], "(request %d)", &day); err == nil && day%2 == 0 {
				answer.Verdict = "grant"
			}
		}
		if strings.Contains(reason, "runtime-rule-person") {
			answer.Verdict = "person"
		}
		if strings.Contains(reason, "runtime-rule-grant") {
			answer.Verdict = "grant"
		}
		if answer.GrantCall > 0 && answerCall == answer.GrantCall {
			answer.Verdict = "grant"
		}
	}
	read, err := modelAnswerOf(answer)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return true
	}
	return proxyrulestest.NewModelStand(proxyrulestest.ModelOptions{Answer: read}).Answer(w, r, seen)
}

func modelReason(body string) string {
	var call struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	_ = json.Unmarshal([]byte(body), &call)
	for _, message := range call.Messages {
		if message.Role != "user" {
			continue
		}
		var text string
		if json.Unmarshal(message.Content, &text) != nil {
			var blocks []struct {
				Text string `json:"text"`
			}
			_ = json.Unmarshal(message.Content, &blocks)
			for _, block := range blocks {
				text += block.Text
			}
		}
		var data struct {
			Reason string `json:"reason"`
		}
		_ = json.Unmarshal([]byte(text), &data)
		return data.Reason
	}
	return ""
}

func (s *runtimeStands) dispatchAnswer(base *proxyrulestest.DispatchStand) proxyrulestest.Answer {
	return func(w http.ResponseWriter, r *http.Request, seen proxyrulestest.Request) bool {
		if seen.Method == http.MethodPost && seen.Path == "/api/v1/asks/"+standInAnsweredAsk+"/answer" {
			if !strings.HasPrefix(seen.Header.Get("Authorization"), "Bearer ") {
				http.Error(w, "the stand-in Dispatch takes a bearer token", http.StatusUnauthorized)
				return true
			}
			var body struct {
				Selected         []string        `json:"selected"`
				Text             *string         `json:"text"`
				ExpectedEditedAt json.RawMessage `json:"expected_edited_at"`
				Actor            json.RawMessage `json:"actor"`
			}
			decoder := json.NewDecoder(strings.NewReader(seen.Body))
			decoder.DisallowUnknownFields()
			if decoder.Decode(&body) != nil || len(body.ExpectedEditedAt) == 0 {
				http.Error(w, "answer requires selected, text and expected_edited_at", http.StatusBadRequest)
				return true
			}
			s.mu.Lock()
			s.answers = append(s.answers, dispatchAnswerReceipt{AskID: standInAnsweredAsk, Body: json.RawMessage(seen.Body)})
			s.mu.Unlock()
			_ = json.NewEncoder(w).Encode(map[string]any{"id": standInAnsweredAsk, "state": "answered", "answer": body})
			return true
		}
		s.mu.Lock()
		failure := s.dispatchFailure
		s.mu.Unlock()
		if failure != "" && ((failure == "plan" && strings.Contains(seen.Query, "slug=plan-md")) || (failure == "approvals" && strings.HasSuffix(seen.Path, "/asks"))) {
			http.Error(w, "controlled Dispatch read failure", http.StatusServiceUnavailable)
			return true
		}
		if strings.HasPrefix(seen.Path, "/api/v2/issues/") && strings.HasSuffix(seen.Path, "/artifacts") {
			capture := httptest.NewRecorder()
			if !base.Answer(capture, r, seen) {
				return false
			}
			var page map[string]any
			if capture.Code == http.StatusOK && json.Unmarshal(capture.Body.Bytes(), &page) == nil {
				if items, ok := page["items"].([]any); ok {
					for _, item := range items {
						if doc, ok := item.(map[string]any); ok {
							doc["version"] = 7
							doc["approval"] = map[string]any{"state": "approved", "version": 7, "by": map[string]any{"kind": "user", "id": "approver@example.test", "proven": true}, "reason": "Approved runtime plan"}
						}
					}
				}
				_ = json.NewEncoder(w).Encode(page)
				return true
			}
			w.WriteHeader(capture.Code)
			_, _ = w.Write(capture.Body.Bytes())
			return true
		}
		return base.Answer(w, r, seen)
	}
}

func (s *runtimeStands) controls(base http.Handler) http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /answers/model", func(w http.ResponseWriter, r *http.Request) {
		var answer modelAnswerRequest
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxAnswerBody)).Decode(&answer) != nil {
			http.Error(w, "invalid answer", 400)
			return
		}
		if answer.Replay {
			answer.Verdict = "deny"
		}
		if !answer.Error {
			if _, err := modelAnswerOf(answer); err != nil {
				http.Error(w, err.Error(), 400)
				return
			}
		}
		s.mu.Lock()
		s.model = answer
		s.answerCalls = 0
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(answer)
	})
	mux.HandleFunc("GET /counts/model", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		n := s.calls
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(map[string]int{"calls": n})
	})
	mux.HandleFunc("POST /answers/dispatch", func(w http.ResponseWriter, r *http.Request) {
		var answer struct {
			Failure string `json:"failure"`
		}
		if json.NewDecoder(r.Body).Decode(&answer) != nil || (answer.Failure != "" && answer.Failure != "plan" && answer.Failure != "approvals") {
			http.Error(w, "invalid Dispatch failure", 400)
			return
		}
		s.mu.Lock()
		s.dispatchFailure = answer.Failure
		s.mu.Unlock()
		w.WriteHeader(204)
	})
	mux.HandleFunc("GET /gcs", func(w http.ResponseWriter, _ *http.Request) { _, _ = fmt.Fprint(w, s.bucket.URL()) })
	mux.HandleFunc("GET /archive/listing.txt", func(w http.ResponseWriter, _ *http.Request) {
		for _, key := range s.bucket.Keys() {
			_, _ = fmt.Fprintf(w, "gs://judge-runtime/%s\n", key)
		}
	})
	mux.HandleFunc("GET /archive/object", func(w http.ResponseWriter, r *http.Request) {
		mime, body, ok := s.bucket.Object(r.URL.Query().Get("key"))
		if !ok {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", mime)
		w.Header().Set("Content-Length", strconv.Itoa(len(body)))
		_, _ = w.Write(body)
	})
	mux.HandleFunc("GET /receipts/dispatch", func(w http.ResponseWriter, _ *http.Request) {
		s.mu.Lock()
		receipts := append([]dispatchAnswerReceipt{}, s.answers...)
		s.mu.Unlock()
		_ = json.NewEncoder(w).Encode(receipts)
	})
	mux.Handle("/", base)
	return mux
}
