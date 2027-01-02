//go:build testhooks

package testserver

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/api"
	"github.com/cybermonklabs/legion/dispatch/internal/api/apitest"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/core/requestkit"
)

type LayerVerdict struct {
	Passed  bool
	Refusal requestkit.HandlerRefusalForTest
}

func VersionedRequest(route core.ApiRouteForTest, r *http.Request) *http.Request {
	var versioned *http.Request
	api.WithAPIVersionForTest(route.Version, func(_ http.ResponseWriter, r *http.Request) { versioned = r })(httptest.NewRecorder(), r)
	return versioned
}

func GateVerdict(t *testing.T, gate func(http.HandlerFunc) http.HandlerFunc, r *http.Request) LayerVerdict {
	t.Helper()
	passed := false
	response := httptest.NewRecorder()
	gate(func(http.ResponseWriter, *http.Request) { passed = true })(response, r)
	if passed {
		return LayerVerdict{Passed: true}
	}
	var body apitest.RefusalAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatalf("the gate answered %d %s, which is no refusal: %v", response.Code, response.Body.String(), err)
	}
	return LayerVerdict{Refusal: *requestkit.NewHandlerRefusalForTest(requestkit.HandlerRefusalFieldsForTest{Status: response.Code, Code: body.Code, Message: body.Error})}
}

func JudgeVerdict(t *testing.T, served *api.ServerForTest, r *http.Request, judged requestkit.LayerJudgementForTest, err error) LayerVerdict {
	t.Helper()
	if err != nil {
		t.Fatalf("the judge failed: %v", err)
	}
	if requestkit.LayerJudgementRefusalForTest(&judged) == nil {
		return LayerVerdict{Passed: true}
	}
	return LayerVerdict{Refusal: api.ServerHandlerRefusalOfForTest(served, r, requestkit.LayerJudgementRefusalForTest(&judged))}
}
