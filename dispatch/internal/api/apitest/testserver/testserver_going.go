//go:build testhooks

package testserver

import (
	"github.com/cybermonklabs/legion/dispatch/internal/api/core"
	"github.com/cybermonklabs/legion/dispatch/internal/api/going"
)

type goingTestOptions struct {
	Answerer    core.Answerer
	AnswerModel string
}

func goingTestInput(options goingTestOptions) going.GoingDepsInput {
	return going.GoingDepsInput{Answerer: options.Answerer, AnswerModel: options.AnswerModel}
}
