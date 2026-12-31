package api

// 20261231070550 acp-model-key-command: The start of a role in acp_roles gives the
// pod's launcher the private file with model_key_command: for Claude Code in
// LEGION_CLAUDE_MODEL_KEY_COMMAND_FILE, for Codex in the order's modelGateway.
// The launcher checks the command as the role and never holds the key. A launcher
// without this entry ignores the file: its agent starts without a model key and
// nothing says so, so such a pod must be replaced before the setting is used.
const acpModelKeyCommandContract = 20261231070550

func init() {
	registerEntry(contractEntry{id: acpModelKeyCommandContract, slug: "acp-model-key-command"})
}
