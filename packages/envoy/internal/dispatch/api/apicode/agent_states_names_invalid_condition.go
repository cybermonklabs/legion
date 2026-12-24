package apicode

// AgentStatesNamesInvalid is a read of session states whose id and role parameters name no value,
// more than the read takes, an empty value, or one longer than any reference names (GET
// /api/v2/agents/states), answered INVALID_QUERY.
var AgentStatesNamesInvalid = Condition{"agent states names invalid"}
