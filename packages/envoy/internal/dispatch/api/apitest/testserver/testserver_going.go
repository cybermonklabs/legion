//go:build testhooks

package testserver

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type goingTestOptions struct {
	Answerer    core.Answerer
	AnswerModel string
	PlanningOff bool
}

func goingTestInput(options goingTestOptions) api.GoingDepsInput {
	input := api.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel}
	if options.Answerer != nil && !options.PlanningOff {
		input.Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second})
	}
	return input
}
