//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/testwait"
)

func (w CommandWitness) Claimed(t *testing.T, as http.Handler, words string) core.QuestionWorkForTest {
	t.Helper()
	StartBarRun(t, as, api.GoingRunInputForTest{Words: words, Line: "ask"})
	planner := core.ServerChangePlannerForTest(w.Server.Server, t.Context())
	claim, refusal := core.AgentListenerClaimForTest(planner, t.Context(), agentwire.ClaimRequest{Instance: "claimed-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	return *core.NewQuestionWorkForTest(core.QuestionWorkFieldsForTest{ChangeWork: core.NewChangeWorkForTest(core.ChangeWorkFieldsForTest{A: planner, Run: *claim.Run})})
}

func (w CommandWitness) Follow(t *testing.T, as http.Handler, run string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	closed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		closed <- apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", nil, "")
	}()
	testwait.Until(t, "the stream to open", func() (int, bool) {
		core.GoingRunReadersMuForTest(api.ServerGoingReadersForTest(w.Server)).Lock()
		defer core.GoingRunReadersMuForTest(api.ServerGoingReadersForTest(w.Server)).Unlock()
		return core.GoingRunReadersByRunForTest(api.ServerGoingReadersForTest(w.Server))[run], core.GoingRunReadersByRunForTest(api.ServerGoingReadersForTest(w.Server))[run] == 1
	})
	return closed
}
