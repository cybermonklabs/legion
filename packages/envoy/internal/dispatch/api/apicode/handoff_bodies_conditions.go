package apicode

var (
	// HandoffBodiesIDsInvalid is a read of handoffs' bodies whose ids name none, more than the read
	// takes, an empty id or one id twice (GET /api/v2/issues/{key}/handoffs/bodies), answered
	// INVALID_QUERY.
	HandoffBodiesIDsInvalid = Condition{"handoff bodies ids invalid"}
	// HandoffBodiesIDMalformed is a read of handoffs' bodies that names an id that is no uuid.
	HandoffBodiesIDMalformed = Condition{"handoff bodies id malformed"}
)
