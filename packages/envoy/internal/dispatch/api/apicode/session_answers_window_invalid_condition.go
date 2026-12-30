package apicode

// SessionAnswersWindowInvalid is a read of the answers delivered to a session whose from is more than
// 7 days ago or in the future, or whose to is not after its from (GET /api/v2/agents/{session_id}/answers),
// answered INVALID_QUERY.
var SessionAnswersWindowInvalid = Condition{"session answers window invalid"}
