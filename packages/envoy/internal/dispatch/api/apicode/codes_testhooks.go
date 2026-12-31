//go:build testhooks

package apicode

import (
	"net/http"
	"slices"
)

var hookCodes []Code

// HookCodes is the codes only Dispatch's test hooks answer, in declaration order. The testhooks
// build alone declares them, and none is a code of All, so All is one list in both builds: the
// public documents list All (x-refusal-codes), and the hooks' own document lists those of these
// that /api/v2 answers.
func HookCodes() []Code { return slices.Clone(hookCodes) }

func declareHook(code Code) Code {
	hookCodes = append(hookCodes, code)
	return code
}

func hookBoth(name string, status int, meaning string) Code {
	return declareHook(sameInBoth(name, status, meaning))
}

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
	DurationInput   = hookBoth("DURATION_INPUT", http.StatusBadRequest, "The hold-persistence test hook's duration is not a positive Go duration, such as 300ms.")
	FrameInput      = hookBoth("FRAME_INPUT", http.StatusBadRequest, "The agent stream test hook's frame or responder body is refused: for example the frame cannot be read or is not UTF-8 text, or the responder body is not JSON that decodes as an object with a boolean responding.")
	NothingToAge    = hookBoth("NOTHING_TO_AGE", http.StatusNotFound, "No durable GitHub state matches the GitHub state test hook's aging.")
	PauseArmed      = hookBoth("PAUSE_ARMED", http.StatusConflict, "A test hook's pause is already armed: a live write's, a document socket's or a content write's pause at that document and point, or the task progress worker's pause.")
	PauseNotArmed   = hookBoth("PAUSE_NOT_ARMED", http.StatusNotFound, "A test hook waits for or releases a pause nobody armed.")
	PausePointInput = hookBoth("PAUSE_POINT_INPUT", http.StatusBadRequest, "A pause test hook names a point the pause does not have; the error lists the points it has.")
	QueuedOnBus     = hookBoth("QUEUED_ON_BUS", http.StatusNotFound, "The queued-messages test hook reads a process that queues targeted messages on the bus, not in the hook's recorder.")
	SlowWriteCutOff = hookBoth("SLOW_WRITE_CUT_OFF", http.StatusServiceUnavailable, "A write the slow-write test hook delayed ended before the delay did: the handler never ran, and nothing is written.")
	TestHookFailed  = hookBoth("TEST_HOOK_FAILED", http.StatusInternalServerError, "A test hook failed: a document test hook's failure, or a call to every process of the server that one of them could not read or answer.")
	TestHooksOff    = hookBoth("TEST_HOOKS_OFF", http.StatusNotFound, "The server's document service runs without its test hooks, or the server holds no switches of the safe delete.")
	WaitInput       = hookBoth("WAIT_INPUT", http.StatusBadRequest, "A pause test hook's wait is not a positive Go duration, such as 10s.")
)

// TestHookTimeout is a test hook call whose time ran out, or whose caller canceled it after the
// call was sent, before every acknowledgement came.
var TestHookTimeout = hookServer("TEST_HOOK_TIMEOUT", http.StatusGatewayTimeout)

// TestHookUnavailable is a test hook call whose database read or send failed, or one its caller
// canceled before the call was sent.
var TestHookUnavailable = hookServer("TEST_HOOK_UNAVAILABLE", http.StatusServiceUnavailable)
