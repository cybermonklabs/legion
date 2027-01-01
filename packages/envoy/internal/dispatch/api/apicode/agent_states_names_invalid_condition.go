package apicode

// AgentStatesNamesInvalid is a read of named sessions, of their states or of their pods, whose
// parameters name more values than the read takes, an empty value, or one longer than any reference
// names, or no value where the read needs one (GET /api/v2/agents by ids and role, GET
// /api/v2/agents/states by id and role, and GET /api/v2/agents/pods by id alone), answered
// INVALID_QUERY.
var AgentStatesNamesInvalid = Condition{"agent states names invalid"}
