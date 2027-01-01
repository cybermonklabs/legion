package apicode

// AgentPodsReadOnly is a read of the list of agents that asks for the pods with a read-only token (GET
// /api/v2/agents), answered READ_ONLY_TOKEN: the read of the pods records demand for them.
var AgentPodsReadOnly = Condition{"agent pods with a read-only token"}
