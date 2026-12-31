//go:build testhooks

package testserver

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type goingTestOptions struct {
	Answerer    core.Answerer
	AnswerModel string
	PlanningOff bool
	WebSearch   websearch.Provider
}

func goingTestInput(options goingTestOptions) api.GoingDepsInput {
	input := api.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel, WebSearch: options.WebSearch}
	if options.Answerer != nil && !options.PlanningOff {
		input.Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second})
	}
	return input
}
