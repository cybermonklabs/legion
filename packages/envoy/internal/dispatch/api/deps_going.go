package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer core.Answerer
	// AnswerModel is the model the Answerer asks; see Deps.AnswerModel.
	AnswerModel string
	// Decider serves typed decisions; see Deps.Decider.
	Decider        *core.Decider
	GoingRunEvents *core.GoingRunEventSignal
}
