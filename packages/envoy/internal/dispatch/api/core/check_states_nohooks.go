//go:build !testhooks

package core

import (
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// CheckStatesHooks is empty: the production build runs no code of a test's inside a settle.
type CheckStatesHooks struct{}

// RunAfterMarks does nothing.
func (CheckStatesHooks) RunAfterMarks(string) {}

// RunAfterCompute does nothing.
func (CheckStatesHooks) RunAfterCompute(string) {}

// RunAfterJoined returns the error unchanged.
func (CheckStatesHooks) RunAfterJoined(_ string, err error) error { return err }

// RunAfterWait does nothing.
func (CheckStatesHooks) RunAfterWait(string) {}

// RunAfterPart does nothing.
func (CheckStatesHooks) RunAfterPart(string) {}

// WokenHooks returns no hook.
func (CheckStatesHooks) WokenHooks() duty.WokenHooks { return duty.WokenHooks{} }
