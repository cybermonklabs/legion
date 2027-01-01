package apicode

var (
	// UnsubscribeRequestMissing is an {event_id} of PUT
	// /api/v2/agents/{session_id}/unsubscribe-requests/{event_id}/report that is malformed,
	// unknown, of another session, or not an unsubscribe request.
	UnsubscribeRequestMissing = Condition{"unsubscribe request missing"}
)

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
	RewindInvalid           = Condition{"take back with take_back_turn empty or too long, seq missing or below one, or another member"}
	SettingInvalid          = Condition{"body with none of model, thinking and take_back_turn, with both model and thinking, with another member beside a setting, or with an empty value"}
	// AgentChangesTogether is a change of an agent that asks for a change of a setting and a take back at once.
	AgentChangesTogether = Condition{"change of a setting and take back in one body"}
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
	// UnsubscribeUnproven is the unsubscription of a session by a credential that neither proves
	// that session nor holds the person scope.
	UnsubscribeUnproven = Condition{"unsubscription by a credential that neither proves the session nor holds the person scope"}
	// UnsubscribeFromEarlierPage is an unsubscription from a page that names its build and not the
	// unsubscribe-request capability: that page would say "unsubscribed" for a request.
	UnsubscribeFromEarlierPage = Condition{"unsubscription from a page that predates requests"}
)

var (
	// AgentArtifactListWithoutPersonScope is the list of an agent conversation's files and images,
	// the form that names no slug, read by a credential that does not hold the person scope.
	AgentArtifactListWithoutPersonScope = Condition{"agent conversation's file list without the person scope"}
)

var (
	// UnsubscribeRequestNotTheSession is a read or report of a session's unsubscribe requests
	// from a person's cookie or from another session.
	UnsubscribeRequestNotTheSession = Condition{"unsubscribe request read or report from a cookie or another session"}
	// MarkSessionUnread is a mark on an agent session that the request's credential does not read,
	// where that credential is not the person's own sign-in.
	MarkSessionUnread = Condition{"mark on an agent session the credential does not read"}
)
