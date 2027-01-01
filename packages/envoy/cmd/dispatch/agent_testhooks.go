//go:build testhooks

package main

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/goingagent"
)

var wrapServedForTest func(http.Handler) http.Handler

var shapeAgentForTest func(*goingagent.Agent)

func testHookWrapServed(handler http.Handler) http.Handler {
	if wrapServedForTest == nil {
		return handler
	}
	return wrapServedForTest(handler)
}

func testHookShapeAgent(agent *goingagent.Agent) {
	if shapeAgentForTest != nil {
		shapeAgentForTest(agent)
	}
}

func agentTestSettings() []string {
	return []string{"DISPATCH_TEST_MODEL_URL", "DISPATCH_TEST_HOOKS", clockOffsetSetting}
}
