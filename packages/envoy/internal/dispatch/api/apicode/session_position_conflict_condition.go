package apicode

// SessionPositionConflict is a read of a list of sessions that gives after with an order other than
// sort=session_id or beside an offset above 0 (GET /api/v2/agents and the two /api/v2 subscriber
// lists), answered INVALID_QUERY.
var SessionPositionConflict = Condition{"session position conflict"}
