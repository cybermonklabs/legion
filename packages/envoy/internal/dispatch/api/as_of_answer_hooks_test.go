//go:build testhooks

package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
)

// A member that AbsentFields does not hold for the route makes the writer refuse the answer: in
// the testhooks build, every test binary among them, the handler panics, naming the member,
// rather than name a member the contract does not hold (misnamedAbsentPanics). The production
// build logs it instead (TestAMisnamedAbsentRowLogsInTheProductionBuild).
func TestAMisnamedAbsentRowPanicsInTheTestHooksBuild(t *testing.T) {
	t.Parallel()
	cut := asof.CutAt(time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC))
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/v1/issues/ASOA-1", nil)
	refusal := func() (refused any) {
		defer func() { refused = recover() }()
		serveAtCut(recorder, request, "GET /api/v1/issues/{key}", cut, accesslog.CutFromAsOf, func(w http.ResponseWriter, r *http.Request) {
			leaveOut(r.Context(), "/route_status", "/title")
			WriteJSON(w, http.StatusOK, map[string]string{"title": "Name the cut"})
		})
		return nil
	}()
	if refusal == nil || !strings.Contains(fmt.Sprint(refusal), "/title") {
		t.Fatalf("the writer took an answer that leaves out /title, which AbsentFields does not hold for the route (refusal %v)", refusal)
	}
	if named := recorder.Header().Get(contracts.DispatchAsOfAbsentHeader); named != "" {
		t.Errorf("the refused answer names %q absent", named)
	}
}
