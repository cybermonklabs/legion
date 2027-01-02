package going

import (
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/goingkit"
	"github.com/sjawhar/envoy/internal/dispatch/websearch"
)

type GoingDepsInput struct {
	// Answerer answers a going request's question; nil means no model is
	// configured. See Deps.Answerer; cmd/dispatch builds it (newAnswerer).
	Answerer core.Answerer
	// AnswerModel is the model the Answerer asks; see Deps.AnswerModel.
	AnswerModel string
	// Decider serves typed decisions; see Deps.Decider.
	Decider       *core.Decider
	WritesChanges bool
	// WebSearch searches the web for a run, through the provider the operator configured
	// (cmd/dispatch: DISPATCH_WEB_SEARCH_KIND); nil means this server has no web search, which it
	// says to a run that asks for one.
	WebSearch websearch.Provider
	// WouldDeliver is Auto-review's delivery rule; see Deps.WouldDeliver.
	WouldDeliver goingkit.DeliveryRule
	// WouldDeliverStored is its rule over stored events; see Deps.WouldDeliverStored.
	WouldDeliverStored goingkit.StoredDeliveryRule
	GoingRunEvents     *core.GoingRunEventSignal
	// GoingRunLease replaces the thirty-second lease of a run; see Deps.GoingRunLease.
	GoingRunLease time.Duration
	// PlanListedRows replaces the rows a plan's read of a list takes; see Deps.PlanListedRows.
	PlanListedRows int
	goingkit.GoingWriterTestHooks
}
