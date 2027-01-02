package apicode

import "net/http"

// SessionUnrecorded refuses a write of a session's own row in agent_sessions while Dispatch holds no
// such row: the record of the session's use failed, and the write makes no bare row. The same
// request sent again can pass.
var SessionUnrecorded = v2Only("SESSION_UNRECORDED", http.StatusServiceUnavailable,
	"Dispatch holds no record of the session's use yet, so the write of the session's own record was not applied. Send the same request again.")

// HeldReportSessionUnrecorded is a report of the messages that a session holds while agent_sessions
// has no row of that session.
var HeldReportSessionUnrecorded = Condition{"held-messages report of a session that agent_sessions has no row of"}
