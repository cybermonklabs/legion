//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
)

type UnreadableRowDenial struct {
	What string
	Step *CapabilityStepForTest
	Call *httptest.ResponseRecorder
}

func RequireUnreadableStep(t *testing.T, what string, answer CapabilityAnswerForTest, method, route string) {
	t.Helper()
	if answer.Decision != "at-call" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 {
		t.Errorf("%s: %+v, want one at-call step and no gaps", what, answer)
		return
	}
	if step := answer.Steps[0]; step.Method != method || step.Route != route || step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" ||
		step.Code != "" || step.Path != "" || step.Input != "" || step.Message != "" {
		t.Errorf("%s: %+v, want %s %s at-call TARGET_NOT_READABLE with no path, code, input or message", what, step, method, route)
	}
}

func RequireDeniedAsItsCall(t *testing.T, what string, answer CapabilityAnswerForTest, method, route string, call *httptest.ResponseRecorder) {
	t.Helper()
	if answer.Decision != "denied" || len(answer.Steps) != 1 || len(answer.Gaps) != 0 {
		t.Errorf("%s: %+v, want one denied step and no gaps", what, answer)
		return
	}
	code, message := UnreadableRowRefusal(call)
	if step := answer.Steps[0]; call.Code < http.StatusBadRequest || call.Code >= http.StatusInternalServerError ||
		step.Method != method || step.Route != route || step.Verdict != "denied" || step.Code != code || step.Message != message {
		t.Errorf("%s: %+v, want %s %s denied with the code and message of its call for an id no row holds, which answers %d %s",
			what, step, method, route, call.Code, strings.TrimSpace(call.Body.String()))
	}
}

func UnreadableRowKeyed(key string) http.Header {
	header := http.Header{}
	header.Set(contracts.IdempotencyKeyHeader, key)
	return header
}
