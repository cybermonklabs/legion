package issues

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// With no hook set, a server takes production's own steps: it starts a read worker, judges a
// priority by the planner's statistics, serves one priority's page, leaves a context and the store of
// display trees as they are, waits for the stored roster and reads it, closes an aged socket with the
// code of its age, gives a timeline's optional reads production's budget, keeps the answer of a list
// read, and refuses a request that names a test model.
func TestAServerWithNoHookSetTakesProductionsSteps(t *testing.T) {
	t.Parallel()
	server := &core.Server{}

	worked := make(chan struct{})
	server.GoReadWorker(t.Context(), func() { close(worked) })
	<-worked

	if !Of(server).PrioritySideDrops(t.Context(), []int16{0, 1, 2, 3}, true) {
		t.Error("a list that names every priority and none does not drop the rest")
	}
	server.PriorityShares.RereadAt.Store(math.MaxInt64)
	server.PriorityShares.Shares.Store(&core.PriorityShares{Levels: map[int16]float64{0: 0.1}})
	if Of(server).PrioritySideDrops(t.Context(), []int16{0}, false) {
		t.Error("a list that names a tenth of the issues drops the rest")
	}
	server.PriorityShares.Shares.Store(&core.PriorityShares{Levels: map[int16]float64{0: 0.9}})
	if !Of(server).PrioritySideDrops(t.Context(), []int16{0}, false) {
		t.Error("a list that names nine tenths of the issues does not drop the rest")
	}
	if server.Hooks.PriorityPageIsOff() {
		t.Error("one priority's page is not served")
	}
	if got := server.Hooks.BeforeStoredHeadsRead(t.Context(), "acme/widgets", "abc"); got != t.Context() {
		t.Errorf("the read of a commit's stored heads runs under %v, want the context it was given", got)
	}
	server.Hooks.BeforeTreeStoreForAPI()()
	server.Rosters.Hooks.BeforeWait()()
	server.Deps.Envoy = struct{ envoy.Directory }{}
	var roster pgx.Batch
	server.QueueRouteRoster(&roster)
	if roster.Len() != 1 {
		t.Errorf("a read of the roster queues %d reads of the stored roster, want 1", roster.Len())
	}
	if code, reason := new(core.LiveSocketShut).AroundAge(4001, "max age"); code != 4001 || reason != "max age" {
		t.Errorf("a socket past its age closes with %d %q, want the code and the reason of its age", code, reason)
	}
	if budget := server.Hooks.TimelineOptionalBudgetOf(issueTimelineOptionalBudget); budget != issueTimelineOptionalBudget {
		t.Errorf("a timeline's optional reads get a budget of %v, want production's %v", budget, issueTimelineOptionalBudget)
	}

	server.ListAnswers = requestkit.NewListAnswerCache(1 << 20)
	listed := core.ListAnswerKeyFor(httptest.NewRequest(http.MethodGet, "/api/v2/issues/CORE-1/events", nil), eventFeedV2Route, "CORE-1", "", core.ListReadBegun{})
	server.WriteKeptListAnswer(httptest.NewRecorder(), listed, core.ListAnswerBytes("[]\n"), false, true)
	if _, kept := server.ListAnswers.Get(listed); !kept {
		t.Error("a list read does not keep its answer")
	}

	named := httptest.NewRequest(http.MethodPost, "/api/v2/definitions", nil)
	named.Header.Set(graphkit.TestModelHeader, "candidate-x")
	_, err := graphkit.Of(server).RequestModel(named, reviewer.Model{})
	if refused, ok := errors.AsType[*apicode.Refused](err); !ok || refused.Code != apicode.TestModelRefused {
		t.Errorf("a request that names a test model got the error %v, want the refusal of a server without test hooks", err)
	}
}
