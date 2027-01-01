package issues

import (
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/graph/graphkit"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// With no hook set, a server takes production's own steps: it starts a read worker, ends the
// keyword read that a meaning search made needless, judges a priority by the planner's statistics,
// serves one priority's page, leaves a context and the store of display trees as they are, waits for
// the roster, closes an aged socket with the code of its age, and refuses a request that names a test
// model.
func TestAServerWithNoHookSetTakesProductionsSteps(t *testing.T) {
	t.Parallel()
	server := &core.Server{}

	worked := make(chan struct{})
	server.GoReadWorker(func() { close(worked) })
	<-worked

	if got := server.Hooks.BeforeHedgedKeywordRead(t.Context()); got != t.Context() {
		t.Errorf("the hedged keyword read runs under %v, want the context it was given", got)
	}
	if got := core.RegistryOf(core.RouteDecl{}, core.V1LegacyRegistry); got != core.V1LegacyRegistry {
		t.Errorf("a route is declared in the registry %v, want its own", got.Module)
	}
	if server.Hooks.KeepsLosingKeywordRead() {
		t.Error("the keyword read that lost is kept")
	}
	if !Of(server).prioritySideDrops(t.Context(), []int16{0, 1, 2, 3}, true) {
		t.Error("a list that names every priority and none does not drop the rest")
	}
	server.PriorityShares.RereadAt.Store(math.MaxInt64)
	server.PriorityShares.Shares.Store(&core.PriorityShares{Levels: map[int16]float64{0: 0.1}})
	if Of(server).prioritySideDrops(t.Context(), []int16{0}, false) {
		t.Error("a list that names a tenth of the issues drops the rest")
	}
	if server.Hooks.PriorityPageIsOff() {
		t.Error("one priority's page is not served")
	}
	if got := server.Hooks.BeforeStoredHeadsRead(t.Context(), "acme/widgets", "abc"); got != t.Context() {
		t.Errorf("the read of a commit's stored heads runs under %v, want the context it was given", got)
	}
	server.Hooks.BeforeTreeStoreForAPI()()
	server.Rosters.Hooks.BeforeWait()()
	if code, reason := new(core.LiveSocketShut).AroundAge(4001, "max age"); code != 4001 || reason != "max age" {
		t.Errorf("a socket past its age closes with %d %q, want the code and the reason of its age", code, reason)
	}

	named := httptest.NewRequest(http.MethodPost, "/api/v2/definitions", nil)
	named.Header.Set(graphkit.TestModelHeader, "candidate-x")
	_, err := graphkit.Of(server).RequestModel(named, reviewer.Model{})
	if refused, ok := errors.AsType[*apicode.Refused](err); !ok || refused.Code != apicode.TestModelRefused {
		t.Errorf("a request that names a test model got the error %v, want the refusal of a server without test hooks", err)
	}
}
