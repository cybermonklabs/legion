package apicode

// AgentPodsWithoutIDs is a read of the list of agents that asks for the pods and names no session in
// ids (GET /api/v2/agents), answered INVALID_QUERY.
var AgentPodsWithoutIDs = Condition{"agent pods without ids"}
