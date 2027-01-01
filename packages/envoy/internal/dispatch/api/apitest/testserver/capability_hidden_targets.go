//go:build testhooks

package testserver

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/requestkit"
)

func WithCallerTx(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, fn func(context.Context, pgx.Tx, core.RuleCallerForTest)) {
	t.Helper()
	ctx := t.Context()
	tx, err := rig.Database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin read-only transaction for %s: %v", class.Name, err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	caller, err := CheckCaller(rig.Served, class.Request(t, http.MethodPost, apitest.CapabilityChecksPath, nil))
	if err == nil {
		caller, err = core.RuleCallerWithViewerForTest(caller, ctx, tx)
	}
	if err != nil {
		t.Fatalf("resolve caller %s: %v", class.Name, err)
	}
	fn(ctx, tx, caller)
}

func DirectStepAdvice(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, step requestkit.PlannedStepForTest) apitest.PairAdviceAnswer {
	t.Helper()
	var capability *http.Request
	api.WithAPIVersionForTest(core.ApiV2ForTest, func(_ http.ResponseWriter, r *http.Request) { capability = r })(
		httptest.NewRecorder(), httptest.NewRequest(http.MethodPost, apitest.CapabilityChecksPath, nil))
	var judged core.CapabilityStepAnswerForTest
	WithCallerTx(t, rig, class, func(ctx context.Context, tx pgx.Tx, caller core.RuleCallerForTest) {
		var err error
		judged, err = api.ServerJudgeStepForTest(rig.Served, ctx, tx, capability, caller, step, core.JudgedRouteJudgeOfForTest(core.JudgedRoutesForTest[requestkit.PlannedStepRouteForTest(&step).Method+" "+requestkit.PlannedStepRouteForTest(&step).Pattern]))
		if err != nil {
			t.Fatalf("judgeStep %s %s as %s: %v", requestkit.PlannedStepRouteForTest(&step).Method, requestkit.PlannedStepRouteForTest(&step).Pattern, class.Name, err)
		}
	})
	rendered := requestkit.StepAnswerOfForTest(step, judged)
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

func ServeRawPairCall(t *testing.T, rig *BrokerTokenRig, class apitest.CredentialClass, step requestkit.PlannedStepForTest) apitest.PairCallAnswer {
	t.Helper()
	var body any
	if requestkit.PlannedStepRouteForTest(&step).Body.Kind != requestkit.BodyNoneForTest && len((*requestkit.PlannedStepBodyForTest(&step))) > 0 {
		body = json.RawMessage((*requestkit.PlannedStepBodyForTest(&step)))
	}
	response := rig.Serve(class.Request(t, requestkit.PlannedStepRouteForTest(&step).Method, (*requestkit.PlannedStepPathForTest(&step)), body))
	answer := apitest.PairCallAnswer{Status: response.Code, Body: response.Body.String()}
	if response.Code >= http.StatusBadRequest {
		var refusal apitest.RefusalAnswer
		_ = json.Unmarshal(response.Body.Bytes(), &refusal)
		answer.Code, answer.Message = refusal.Code, refusal.Error
	}
	return answer
}
