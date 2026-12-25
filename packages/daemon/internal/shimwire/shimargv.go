package shimwire

const (
	ReapOrphansFlag     = "reap-orphans"
	SessionEvidenceFlag = "session-evidence-id"
	AgentSecretsBinFlag = "agent-secrets-bin"
	AgentSecretsKeygen  = "keygen"
	AgentSecretsRenew   = "renew"
)

// ReceiptsFDVariable names, in a role's shim's environment, the descriptor of the shim's GitHub
// receipts input: the roles container's launcher writes each JSON line it reads there to the
// container's log as an entry of its own, which no line on the role's standard error becomes.
const ReceiptsFDVariable = "LEGION_GITHUB_RECEIPTS_FD"
