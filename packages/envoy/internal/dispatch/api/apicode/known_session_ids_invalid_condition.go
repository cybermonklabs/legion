package apicode

// KnownSessionIDsInvalid is a read of known sessions whose ids are none, more than the read takes,
// or one that is no session id or is longer than any reference names (GET
// /api/v2/known-sessions), answered INVALID_QUERY.
var KnownSessionIDsInvalid = Condition{"known-session ids invalid"}
