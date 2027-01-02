package messagekit

import (
	"github.com/sjawhar/envoy/internal/dispatch/asks/compare"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
)

// AskCompare is what compares a new ask with the answered ones: the model that reads them.
type AskCompare struct {
	Model reviewer.Model `json:"-" dispatch:"private"`
}

func init() { routing.ClosedSets["ask_comparison_reason"] = compare.Reasons }
