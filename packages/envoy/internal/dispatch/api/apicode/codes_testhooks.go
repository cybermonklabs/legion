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

func declareHook(code Code) Code {
	hookCodes = append(hookCodes, code)
	return code
}

func hookBoth(name string, status int) Code { return declareHook(sameInBoth(name, status)) }

func hookServer(name string, status int) Code {
	return declareHook(Code{kind: serverKind, otherName: name, otherStatus: status})
}

// ByName and a Set know a hook's code as they know a code of All.
func init() {
	declared := ordinals()
	for index, code := range hookCodes {
		if code.InV2() {
			byName[code.Name()] = code
		}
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

// TestHookTimeout is a test hook call whose time ran out, or whose caller canceled it after the
// call was sent, before every acknowledgement came.
var TestHookTimeout = hookServer("TEST_HOOK_TIMEOUT", http.StatusGatewayTimeout)

// TestHookUnavailable is a test hook call the database refused, or one its caller canceled before
// the call was sent.
var TestHookUnavailable = hookServer("TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable)
