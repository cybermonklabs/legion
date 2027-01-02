package apicode

// SessionPositionConflict is a read of a list of sessions that gives after with an order other than
// sort=session_id or beside an offset above 0 (the two /api/v2 subscriber lists), answered
// INVALID_QUERY.
var SessionPositionConflict = Condition{"session position conflict"}
