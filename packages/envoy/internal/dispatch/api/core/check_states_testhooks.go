//go:build testhooks

package core

import "github.com/sjawhar/envoy/internal/dispatch/duty"

// CheckStatesHooks is what a test runs inside a settle of check states, each hook on the settle's
// own goroutine: after the marks are read, after the states are computed, after the joined task
// merges are settled, after a mark that waits for a base is stored and before it commits, and
// after a part commits.
type CheckStatesHooks struct {
	AfterMarks   func(issue string)                  `json:"-" dispatch:"private"`
	AfterCompute func(issue string)                  `json:"-" dispatch:"private"`
	AfterJoined  func(issue string, err error) error `json:"-" dispatch:"private"`
	AfterWait    func(issue string)                  `json:"-" dispatch:"private"`
	AfterPart    func(issue string)                  `json:"-" dispatch:"private"`
	Woken        duty.WokenHooks                     `json:"-" dispatch:"private"`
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

// RunAfterJoined returns what AfterJoined makes of the joined task merges' error when a test set
// it, and the error unchanged when not.
func (h CheckStatesHooks) RunAfterJoined(issue string, err error) error {
	if h.AfterJoined != nil {
		return h.AfterJoined(issue, err)
	}
	return err
}

// RunAfterWait runs AfterWait when a test set it.
func (h CheckStatesHooks) RunAfterWait(issue string) {
	if h.AfterWait != nil {
		h.AfterWait(issue)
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
