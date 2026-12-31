package api

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer core.Answerer
	// AnswerModel is the model the Answerer asks; see Deps.AnswerModel.
	AnswerModel string
	// Decider serves typed decisions; see Deps.Decider.
	Decider *core.Decider
	// ChangeWriter writes a planned change's missing words; see Deps.ChangeWriter.
	ChangeWriter core.ChangeWriter
	// WebSearch searches the web for a run, through the provider the operator configured
	// (cmd/dispatch: DISPATCH_WEB_SEARCH_KIND); nil means this server has no web search, which it
	// says to a run that asks for one.
	WebSearch websearch.Provider
	// GoingFrozenSearch is the card's frozen seeding search; see Deps.GoingFrozenSearch.
	GoingFrozenSearch *core.GoingFrozenSearch
	GoingRunEvents    *core.GoingRunEventSignal
}
