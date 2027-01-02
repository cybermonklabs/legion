package apicode

// SessionAnswersWindowInvalid is a read of the answers delivered to a session whose from is more than
// 7 days before the time of the read, or whose to is not after its from
// (GET /api/v2/agents/{session_id}/answers), answered INVALID_QUERY. That time is the present, or the
// past time that the read names. A from after the present is refused so too; one after a past time answers no items.
var SessionAnswersWindowInvalid = Condition{"session answers window invalid"}
