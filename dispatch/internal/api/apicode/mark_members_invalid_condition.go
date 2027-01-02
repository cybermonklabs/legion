package apicode

// MarkMembersInvalid is an item of a marks write whose members do not decode as its kind's mark
// (PATCH /api/v2/me/marks), answered INVALID_JSON.
var MarkMembersInvalid = Condition{"mark members invalid"}
