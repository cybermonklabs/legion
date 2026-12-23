//go:build testhooks

package apicode

import (
	"net/http"
	"slices"
)

// hookCodes is the codes this file declares, in declaration order.
var hookCodes []Code

// HookCodes is the codes only Dispatch's test hooks answer, in declaration order. The testhooks
// build alone declares them, and none is a code of All, so All is one list in both builds: the
// public documents list All (x-refusal-codes), and the hooks' own document lists these.
func HookCodes() []Code { return slices.Clone(hookCodes) }

// hookBoth is a test hook's code that both versions answer with one name and one status, as both
// is the others'.
func hookBoth(name string, status int) Code {
	code := bothCode(name, status)
	hookCodes = append(hookCodes, code)
	return code
}

// The codes only the test hooks answer, which both versions answer alike.
var (
	DurationInput = hookBoth("DURATION_INPUT", http.StatusBadRequest)
	FrameInput    = hookBoth("FRAME_INPUT", http.StatusBadRequest)
	// NothingToAge is the GitHub timestamp test hook's answer when no durable record matches.
	NothingToAge    = hookBoth("NOTHING_TO_AGE", http.StatusNotFound)
	PauseArmed      = hookBoth("PAUSE_ARMED", http.StatusConflict)
	PauseNotArmed   = hookBoth("PAUSE_NOT_ARMED", http.StatusNotFound)
	PausePointInput = hookBoth("PAUSE_POINT_INPUT", http.StatusBadRequest)
	// QueuedOnBus is the queued-messages test hook's read on a process that publishes a queued
	// message to NATS, where the stream holds it (#4088).
	QueuedOnBus     = hookBoth("QUEUED_ON_BUS", http.StatusNotFound)
	SlowWriteCutOff = hookBoth("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	TestHookFailed  = hookBoth("TEST_HOOK_FAILED", http.StatusInternalServerError)
	TestHooksOff    = hookBoth("TEST_HOOKS_OFF", http.StatusNotFound)
	WaitInput       = hookBoth("WAIT_INPUT", http.StatusBadRequest)
)
