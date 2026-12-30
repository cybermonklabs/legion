//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

func WithCallerTx(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, fn func(context.Context, pgx.Tx, core.RuleCallerForTest)) {
	t.Helper()
	caller, err := CheckCaller(rig.Served, class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, nil))
	if err != nil {
		t.Fatalf("resolve caller %s: %v", class.Name, err)
	}
	WithCheckTx(t, rig.Served, caller, fn)
}

// WithCheckTx runs fn in the transaction that the route begins for a check by caller: as the
// server's request role, with the caller that fn takes holding what its person reads.
func WithCheckTx(t *testing.T, served *api.ServerForTest, caller core.RuleCallerForTest, fn func(context.Context, pgx.Tx, core.RuleCallerForTest)) {
	t.Helper()
	ctx, tx, caller, err := api.ServerBeginCapabilityCheckForTest(served, api.ServerRequestContextForTest(served, t.Context()), caller)
	if err != nil {
		t.Fatalf("begin the check's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	fn(ctx, tx, caller)
}

func DirectStepAdvice(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, step api.PlannedStepForTest) apitest.PairAdviceAnswer {
	t.Helper()
	var capability *http.Request
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, apitest.CapabilityChecksPath, nil))
	var judged core.CapabilityStepAnswerForTest
	WithCallerTx(t, rig, class, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
		var err error
		judged, err = api.ServerJudgeStepForTest(rig.Served, ctx, tx, capability, caller, step, core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[api.PlannedStepRouteForTest(&step).Method+" "+api.PlannedStepRouteForTest(&step).Pattern]))
		if err != nil {
			t.Fatalf("judgeStep %s %s as %s: %v", api.PlannedStepRouteForTest(&step).Method, api.PlannedStepRouteForTest(&step).Pattern, class.Name, err)
		}
	})
	rendered := api.StepAnswerOfForTest(step, judged)
	encoded, err := json.Marshal(rendered)
	if err != nil {
		t.Fatalf("encode judged step: %v", err)
	}
	var stepForTest apitest.CapabilityStepForTest
	if err := json.Unmarshal(encoded, &stepForTest); err != nil {
		t.Fatalf("decode judged step: %v", err)
	}
	return apitest.PairAdviceAnswer{Raw: string(encoded), Step: &stepForTest}
}

func ServeRawPairCall(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, step api.PlannedStepForTest) apitest.PairCallAnswer {
	t.Helper()
	var body any
	if api.PlannedStepRouteForTest(&step).Body.Kind != api.BodyNoneForTest && len((*api.PlannedStepBodyForTest(&step))) > 0 {
		body = json.RawMessage((*api.PlannedStepBodyForTest(&step)))
	}
	response := rig.Serve(class.Request(t, api.PlannedStepRouteForTest(&step).Method, (*api.PlannedStepPathForTest(&step)), body))
	answer := apitest.PairCallAnswer{Status: response.Code, Body: response.Body.String()}
	if response.Code >= http.StatusBadRequest {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		answer.Code, answer.Message = refusal.Code, refusal.Error
	}
	return answer
}
