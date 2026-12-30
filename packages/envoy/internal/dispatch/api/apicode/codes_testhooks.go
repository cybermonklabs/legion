//go:build testhooks

package apicode

import (
	"net/http"
	"slices"
)

var hookCodes []Code

// HookCodes is the codes only Dispatch's test hooks answer, in declaration order. The testhooks
// build alone declares them, and none is a code of All, so All is one list in both builds: the
// public documents list All (x-refusal-codes), and the hooks' own document lists these.
func HookCodes() []Code { return slices.Clone(hookCodes) }

func hookBoth(name string, status int) Code {
	code := sameInBoth(name, status)
	hookCodes = append(hookCodes, code)
	return code
}

// ByName and a Set know a hook's code as they know a code of All.
func init() {
	declared := ordinals()
	for index, code := range hookCodes {
		byName[code.Name()] = code
		declared[code] = len(all) + index
	}
}

var (
	DurationInput   = hookBoth("DURATION_INPUT", http.StatusBadRequest)
	FrameInput      = hookBoth("FRAME_INPUT", http.StatusBadRequest)
	NothingToAge    = hookBoth("NOTHING_TO_AGE", http.StatusNotFound)
	PauseArmed      = hookBoth("PAUSE_ARMED", http.StatusConflict)
	PauseNotArmed   = hookBoth("PAUSE_NOT_ARMED", http.StatusNotFound)
	PausePointInput = hookBoth("PAUSE_POINT_INPUT", http.StatusBadRequest)
	QueuedOnBus     = hookBoth("QUEUED_ON_BUS", http.StatusNotFound)
	SlowWriteCutOff = hookBoth("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable)
	TestHookFailed  = hookBoth("TEST_HOOK_FAILED", http.StatusInternalServerError)
	TestHooksOff    = hookBoth("TEST_HOOKS_OFF", http.StatusNotFound)
	WaitInput       = hookBoth("WAIT_INPUT", http.StatusBadRequest)
)
