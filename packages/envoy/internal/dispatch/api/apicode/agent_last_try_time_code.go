package apicode

// AgentLastTryTime marks an approved change that a run's last try reached after its time ran out.
// The server keeps the change as failed for that reason and does not try it.
var AgentLastTryTime = frame("LAST_TRY_TIME")
