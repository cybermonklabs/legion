package apicode

var (
	// SessionIDMalformed is a {session_id} that is no session id: empty, or holding /, ?, #,
	// whitespace, a control character or <>"'`[]| (text.IsSessionID).
	SessionIDMalformed = Condition{"session id malformed"}
	// SessionIDBlank is a {session_id} of a session's conversations that is blank.
	SessionIDBlank          = Condition{"session id blank"}
	InterruptSessionNotUUID = Condition{"interrupt session id is not a uuid"}
	InterruptTurnInvalid    = Condition{"interrupt turn id missing, empty or over its length limit"}
	InterruptUnanswered     = Condition{"session absent, silent or returned an invalid stop answer"}
	InterruptUnavailable    = Condition{"agent stream relay unavailable or control request failed"}
)

// The conditions of an earlier page of an agent's conversation.
var (
	HistorySessionNotUUID = Condition{"agent history session id is not a UUID"}
	HistoryCursorInvalid  = Condition{"agent history cursor missing or invalid"}
	HistoryUnanswered     = Condition{"session did not answer with a valid history page, on a page read or on a probe without the probe header"}
	HistoryUnavailable    = Condition{"agent history relay unavailable"}
)

var (
	// SessionNotSubscribed is the unsubscription of a session that holds no topic of the owner.
	SessionNotSubscribed = Condition{"session not subscribed"}
	// TopicNotRemovable is the unsubscription of a session that only a broader topic matches.
	TopicNotRemovable = Condition{"topic not removable"}
	// UnsubscribeOfAnotherSession is the unsubscription of a session other than the one the
	// request acts as, from a credential that does not hold the person scope.
	UnsubscribeOfAnotherSession = Condition{"unsubscription of another session without the person scope"}
)

var (
	// AgentArtifactListWithoutPersonScope is the list of an agent conversation's files and images,
	// the form that names no slug, read by a credential that does not hold the person scope.
	AgentArtifactListWithoutPersonScope = Condition{"agent conversation's file list without the person scope"}
)
