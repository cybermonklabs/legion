package apicode

// AgentStatesNamesInvalid is a read of session states, or of their pods, whose id and role
// parameters name no value, more than the read takes, an empty value, or one longer than any
// reference names (GET /api/v2/agents/states, and GET /api/v2/agents/pods, which takes id alone),
// answered INVALID_QUERY.
var AgentStatesNamesInvalid = Condition{"agent states names invalid"}
