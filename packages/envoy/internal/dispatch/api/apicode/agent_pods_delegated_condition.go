package apicode

// AgentPodsDelegated is a read of the list of agents that asks for the pods with a delegated token (GET
// /api/v2/agents), answered DELEGATION_ONLY_TOKEN: the read of the pods records demand for them.
var AgentPodsDelegated = Condition{"agent pods with a delegated token"}
