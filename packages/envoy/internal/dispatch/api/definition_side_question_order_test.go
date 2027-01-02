//go:build testhooks

package api_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestDefinitionSideQuestionRetriesAfterControllerDeliveryActivates(t *testing.T) {
	t.Parallel()
	const question = "What is word 1?"
	for _, tc := range []struct {
		name     string
		refusal  listenerwire.APIError
		wantOwed bool
	}{
		{
			name: "gate unavailable",
			refusal: listenerwire.APIError{
				Code:  "controller_delivery_unavailable",
				Error: `controller delivery authority is unavailable for routine Dispatch event "ev-side-question" to "notifications.agent.s1"`,
			},
			wantOwed: true,
		},
		{name: "other service unavailable", refusal: listenerwire.APIError{Error: "the listener is still starting"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var refused, delivered atomic.Int32
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodPost || r.URL.Path != "/v1/messages/send" {
					http.NotFound(w, r)
					return
				}
				var send listenerwire.SendRequest
				if err := json.NewDecoder(r.Body).Decode(&send); err != nil {
					t.Errorf("decode the definition's send: %v", err)
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				if send.Source != "dispatch" || send.TargetSession != "s1" || send.Message != question ||
					send.ControllerDelivery != contracts.ControllerDeliveryRoutine {
					t.Errorf("send = %+v, want the routine Dispatch side question to s1", send)
				}
				if !send.GuardAutomaticDelivery {
					refused.Add(1)
					core.WriteJSON(w, http.StatusServiceUnavailable, tc.refusal)
					return
				}
				delivered.Add(1)
				core.WriteJSON(w, http.StatusOK, map[string]string{"event_id": "ev-side-question", "recipient": "s1"})
			}))
			t.Cleanup(listener.Close)

			handler, database, deps, served := testserver.NewRegisteredTestServer(t, testserver.TestServerOptions{EnvoyURL: listener.URL})
			testserver.CreateTestIssue(t, handler, "WORD", "An owed side question")
			document := testserver.CreateProjectDocument(t, handler, "WORD", "Glossary", "# Glossary\n\nA word.\n").ID
			id := testserver.SweepRig{T: t, Database: database}.StrandSideQuestions(document, 1, "10 seconds")[0]
			rig := &testserver.RewriteRig{T: t, Database: database}
			ctx := t.Context()
			if err := api.ServerResumeSideQuestionForTest(served, ctx, id); err != nil {
				t.Fatalf("resume the side question before activation: %v", err)
			}
			if refused.Load() != 1 || delivered.Load() != 0 {
				t.Fatalf("before activation: %d refusals, %d delivered, want one HTTP refusal and zero sends",
					refused.Load(), delivered.Load())
			}
			stored := rig.StoredSideQuestion(id)
			if !tc.wantOwed {
				if stored.Owed || !stored.Cleared() {
					t.Fatalf("after another HTTP 503: %v, want the question and writer cleared", stored)
				}
				return
			}
			if !stored.Owed || !stored.Asks("s1", question) {
				t.Fatalf("after the gate-off HTTP 503: %v, want the same writer and question still owed", stored)
			}

			deps.ControllerDeliveryGate = true
			activated := api.NewServerForTest(core.ServerFieldsForTest{Deps: deps})
			for range 2 {
				if err := api.ServerResumeSideQuestionForTest(activated, ctx, id); err != nil {
					t.Fatalf("resume the side question after activation: %v", err)
				}
			}
			if refused.Load() != 1 || delivered.Load() != 1 {
				t.Fatalf("after activation: %d refusals, %d delivered, want one refusal and one guarded send",
					refused.Load(), delivered.Load())
			}
			if stored := rig.StoredSideQuestion(id); stored.Owed || !stored.Asks("s1", question) {
				t.Fatalf("after the guarded send: %v, want the same writer and question with the debt settled", stored)
			}
		})
	}
}
