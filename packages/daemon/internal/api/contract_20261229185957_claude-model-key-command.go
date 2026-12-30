package api

// 20261229185957 claude-model-key-command: A Claude Code role with model_key_command
// configured receives LEGION_CLAUDE_MODEL_KEY_COMMAND_FILE, a pointer to its private
// command file, on launch and resume. The worker's bridge reads the command and
// registers it as Claude Code's native credential helper when the role has no
// ANTHROPIC_API_KEY. Older bridges ignore the pointer, so the daemon and worker
// image must share the contract that includes it.
const claudeModelKeyCommandContract = 20261229185957

func init() {
	registerEntry(contractEntry{id: claudeModelKeyCommandContract, slug: "claude-model-key-command"})
}
