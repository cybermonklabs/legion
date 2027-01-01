package apicode

var (
	// HeldReportSessionUnproven is a report of the messages that a session holds, on a credential
	// that does not prove the session, where a project of the session records proven sessions,
	// answered SESSION_SCOPE.
	HeldReportSessionUnproven = Condition{"held-messages report on a credential that does not prove a session of a project that records proven sessions"}
	// HeldReportInvalid is a change of an agent's session that names no change or a member the route
	// does not take, or a report of the messages that a session holds whose count is missing, below 0
	// or past an integer column, or whose reason is missing at a count above 0, named at count 0, or
	// no reason Dispatch knows, answered INVALID_BODY.
	HeldReportInvalid = Condition{"change of an agent with no change, an unknown member, or an invalid held count or reason"}
)
