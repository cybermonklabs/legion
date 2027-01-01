package apicode

import (
	"net/http"
)

var (
	AgentHistoryNoAnswer = both("AGENT_HISTORY_NO_ANSWER", http.StatusConflict, "The agent's session did not answer with a valid page of its conversation history.")
	AgentNoAnswer        = both("AGENT_NO_ANSWER", http.StatusConflict, "The agent's session was absent, did not answer, or gave an invalid answer to the request to stop its turn, to change its model or thinking level, or to take back a message.")
)

var (
	InterruptInput = both("INTERRUPT_INPUT", http.StatusBadRequest, "The turn_id of a request to stop an agent's turn is missing or not within its length limit.")
)

var (
	// InvalidSessionID prevents an agent artifact owner that no reference could name.
	InvalidSessionID = both("INVALID_SESSION_ID", http.StatusBadRequest, "The session_id of an agent artifact route or of a read of a session's answers is empty or holds /, ?, #, white space, a control character or another character that ends a reference in text.")
)

var (
	NotRemovable = both("NOT_REMOVABLE", http.StatusConflict, "The session is subscribed only through a broader topic, and removing that subscription would affect every other issue and document it covers.")
)

var (
	SessionIDInput = both("SESSION_ID_INPUT", http.StatusBadRequest, "The session_id the request names is missing or is not a session's UUID.")
	RewindInput    = v2Only("REWIND_INPUT", http.StatusBadRequest, "A take back names no valid take_back_turn, misses the caller's seq, or names another member.")
	SettingInput   = v2Only("SETTING_INPUT", http.StatusBadRequest, "The body of a change of an agent names none of model, thinking and take_back_turn, names both model and thinking, names another member beside a setting, or gives the setting an empty value.")
)

var (
	StreamUnavailable  = both("STREAM_UNAVAILABLE", http.StatusServiceUnavailable, "This deployment has no agent stream relay, or the relay could not carry the request to the agent's session.")
	SubscriberNotFound = both("SUBSCRIBER_NOT_FOUND", http.StatusNotFound, "The session is not subscribed, so there is no subscription to remove.")
)

var (
	// AnswersCursorStale requires reading the whole list again to obtain a current cursor.
	AnswersCursorStale         = v1Only("ANSWERS_CURSOR_STALE", http.StatusConflict)
	UnsubscribeRequestNotFound = v2Only("UNSUBSCRIBE_REQUEST_NOT_FOUND", http.StatusNotFound, "The unsubscribe request's event_id is malformed, unknown, of another session, or not an unsubscribe request.")
)
