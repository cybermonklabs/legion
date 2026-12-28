package apicode

import (
	"net/http"
)

var (
	AgentHistoryNoAnswer = both("AGENT_HISTORY_NO_ANSWER", http.StatusConflict)
	AgentNoAnswer        = both("AGENT_NO_ANSWER", http.StatusConflict)
)

var (
	// FrameInput refuses the agent stream test hook's frame that cannot be read or is not UTF-8
	// text, and a responder body that is not {"responding": bool}.
	FrameInput = both("FRAME_INPUT", http.StatusBadRequest)
)

var (
	InterruptInput = both("INTERRUPT_INPUT", http.StatusBadRequest)
)

var (
	// InvalidSessionID prevents an agent artifact owner that no reference could name.
	InvalidSessionID = both("INVALID_SESSION_ID", http.StatusBadRequest)
)

var (
	NotRemovable = both("NOT_REMOVABLE", http.StatusConflict)
)

var (
	SessionIDInput = both("SESSION_ID_INPUT", http.StatusBadRequest)
)

var (
	StreamUnavailable  = both("STREAM_UNAVAILABLE", http.StatusServiceUnavailable)
	SubscriberNotFound = both("SUBSCRIBER_NOT_FOUND", http.StatusNotFound)
)

var (
	// AnswersCursorStale requires reading the whole list again to obtain a current cursor.
	AnswersCursorStale = v1Only("ANSWERS_CURSOR_STALE", http.StatusConflict)
)
