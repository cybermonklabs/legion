package apicode

import (
	"net/http"
)

var (
	AgentHistoryNoAnswer = both("AGENT_HISTORY_NO_ANSWER", http.StatusConflict)
	AgentNoAnswer        = both("AGENT_NO_ANSWER", http.StatusConflict)
)

var (
	FrameInput = both("FRAME_INPUT", http.StatusBadRequest)
)

var (
	InterruptInput = both("INTERRUPT_INPUT", http.StatusBadRequest)
)

var (
	// InvalidSessionID refuses an empty session_id on an agent artifact route, or one containing
	// /, ?, #, whitespace, a control character or another character that ends a reference
	// in text. No reference could name what the session owns. Nothing is written.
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
	// AnswersCursorStale refuses a read of a session's answers after a cursor the event log no
	// longer holds (sessionanswers.ErrCursorStale): its event is gone or the id names another
	// event, as it does once the log is reset, or the log's events after it reach back past the
	// oldest window an answers read renders. The caller reads the whole list again, which answers
	// a cursor of its own. The ?after= read is one a merge on main added after /api/v2's freeze.
	AnswersCursorStale = v1Only("ANSWERS_CURSOR_STALE", http.StatusConflict)
	// UnsubscribeRequestNotFound is a report of an unsubscribe request whose event_id is
	// malformed, unknown, of another session, or not an unsubscribe request.
	UnsubscribeRequestNotFound = v2Only("UNSUBSCRIBE_REQUEST_NOT_FOUND", http.StatusNotFound)
)
