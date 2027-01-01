//go:build testhooks

package testserver

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/going"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type goingTestOptions struct {
	Answerer      core.Answerer
	AnswerModel   string
	PlanningOff   bool
	WebSearch     websearch.Provider
	GoingRunLease time.Duration
}

func goingTestInput(options goingTestOptions) going.GoingDepsInput {
	input := going.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel, WebSearch: options.WebSearch, GoingRunLease: options.GoingRunLease}
	if options.Answerer != nil && !options.PlanningOff {
		input.Decider = core.NewDeciderForTest(core.DeciderFieldsForTest{Timeout: time.Second})
	}
	return input
}
