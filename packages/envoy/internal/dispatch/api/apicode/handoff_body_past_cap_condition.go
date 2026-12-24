package apicode

// HandoffBodyPastCap is a handoff whose body is longer than its byte bound
// (POST /api/v2/issues/{key}/handoffs), answered CAP_EXCEEDED at 413.
var HandoffBodyPastCap = Condition{"handoff body past its bound"}
