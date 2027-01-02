package shimwire

const (
	TaskScopeFlag         = "task-process-scope"
	TaskScopeEndedFrame   = "task_process_scope_ended"
	TaskScopeEndedJSON    = `{"type":"task_process_scope_ended"}`
	TaskScopeRecordedJSON = `{"type":"task_process_scope_recorded"}`
	ReapOrphansFlag       = "reap-orphans"
	AgentSecretsBinFlag   = "agent-secrets-bin"
	AgentSecretsKeygen    = "keygen"
	AgentSecretsRenew     = "renew"
)
