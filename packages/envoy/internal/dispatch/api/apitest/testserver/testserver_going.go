//go:build testhooks

package testserver

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
)

type goingTestOptions struct {
	Answerer    api.Answerer
	AnswerModel string
}

func goingTestInput(options goingTestOptions) api.GoingDepsInput {
	return api.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel}
}
