package apicode

// HandoffBodyPastCap is a handoff whose body is longer than its byte bound
// (POST /api/v2/issues/{key}/handoffs), answered REQUEST_TOO_LARGE.
var HandoffBodyPastCap = Condition{"handoff body past its bound"}
