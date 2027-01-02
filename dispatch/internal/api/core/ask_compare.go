package core

import (
	"github.com/cybermonklabs/legion/dispatch/internal/asks/compare"
	"github.com/cybermonklabs/legion/dispatch/internal/platform/routing"
	"github.com/cybermonklabs/legion/dispatch/internal/reviewer"
)

// AskCompare is what compares a new ask with the answered ones: the model that reads them.
type AskCompare struct {
	Model reviewer.Model `json:"-" dispatch:"private"`
}

func init() { routing.ClosedSets["ask_comparison_reason"] = compare.Reasons }
