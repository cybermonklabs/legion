//go:build testhooks

package core

import "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"

// CheckStatesHooks is what a test runs inside a settle of check states, each hook on the settle's
// own goroutine: after the marks are read, after the states are computed and after a part commits.
type CheckStatesHooks struct {
	AfterMarks   func(issue string) `json:"-" dispatch:"private"`
	AfterCompute func(issue string) `json:"-" dispatch:"private"`
	AfterPart    func(issue string) `json:"-" dispatch:"private"`
	Woken        duty.WokenHooks    `json:"-" dispatch:"private"`
}

// RunAfterMarks runs AfterMarks when a test set it.
func (h CheckStatesHooks) RunAfterMarks(issue string) {
	if h.AfterMarks != nil {
		h.AfterMarks(issue)
	}
}

// RunAfterCompute runs AfterCompute when a test set it.
func (h CheckStatesHooks) RunAfterCompute(issue string) {
	if h.AfterCompute != nil {
		h.AfterCompute(issue)
	}
}

// RunAfterPart runs AfterPart when a test set it.
func (h CheckStatesHooks) RunAfterPart(issue string) {
	if h.AfterPart != nil {
		h.AfterPart(issue)
	}
}

// WokenHooks returns the hooks of the settler's woken loop.
func (h CheckStatesHooks) WokenHooks() duty.WokenHooks { return h.Woken }
