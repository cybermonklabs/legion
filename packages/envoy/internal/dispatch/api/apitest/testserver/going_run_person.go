//go:build testhooks

package testserver

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/question"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	apiMoveGoing "github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
)

// ClaimedQuestion is a question run that a planner claimed: the run's work in the agent, as an
// answer sees it and as the planner does, and the listener it reaches the server by.
type ClaimedQuestion struct {
	question.Run
	RunField agentwire.ClaimedRun
	Listener *apiMoveGoing.AgentListener
	Agent    *goingagent.Agent
	Work     *goingagent.Work
}

func (w CommandWitness) Claimed(t *testing.T, as http.Handler, words string) ClaimedQuestion {
	t.Helper()
	StartBarRun(t, as, apiMoveGoing.GoingRunInputForTest{Words: words, Line: "ask"})
	agent, listener := AgentOf(w.Server, t.Context())
	claim, refusal := apiMoveGoing.AgentListenerClaimForTest(listener, t.Context(), agentwire.ClaimRequest{Instance: "claimed-witness"})
	if refusal != nil || claim.Run == nil {
		t.Fatalf("claim the run: %+v, %v", claim, refusal)
	}
	work := goingagent.NewWork(agent, *claim.Run)
	return ClaimedQuestion{Run: work.Question(), RunField: *claim.Run, Listener: listener, Agent: agent, Work: work}
}

func (w CommandWitness) Follow(t *testing.T, as http.Handler, run string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	closed := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		closed <- apitest.DispatchRequest(t, as, http.MethodGet, apitest.CommandBarRuns+"/"+run+"/events", nil, "")
	}()
	testwait.Until(t, "the stream to open", func() (int, bool) {
		goingkit.GoingRunReadersMuForTest(api.ServerGoingReadersForTest(w.Server)).Lock()
		defer goingkit.GoingRunReadersMuForTest(api.ServerGoingReadersForTest(w.Server)).Unlock()
		return goingkit.GoingRunReadersByRunForTest(api.ServerGoingReadersForTest(w.Server))[run], goingkit.GoingRunReadersByRunForTest(api.ServerGoingReadersForTest(w.Server))[run] == 1
	})
	return closed
}
