//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type goingTestOptions struct {
	Answerer    core.Answerer
	AnswerModel string
}

func goingTestInput(options goingTestOptions) api.GoingDepsInput {
	return api.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel}
}
