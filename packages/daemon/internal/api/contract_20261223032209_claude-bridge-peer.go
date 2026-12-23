package api

// 20261223032209 claude-bridge-peer: a Claude launch's start command names its bridge's executable
// as `agentExecutable` (`shimwire.LauncherStart.AgentExecutable`), the `legion` whose
// `claude-bridge` runs Claude Code (sandbox's launcherCommand), where it named none. Under
// `runtime.kubernetes.session_database.writer_audience` the image's launcher admits to a Claude
// generation's session socket, beside itself, the shim's oldest direct child that runs that
// executable, pinned by its pid and start time, so the bridge's journal store reaches the session
// table, and still refuses Claude Code and every other process (`internal/launcher`'s
// sessionPeer). In a microVM pod the image's `legion claude-bridge` makes itself not dumpable
// before its first connection and refuses to start where it cannot. A launcher at this entry
// refuses a writer Claude start that names no `agentExecutable` at the start, naming the cause, as
// it refuses such an Oh My Pi start; a launcher before it ignores the field on a Claude start and
// admits its launcher alone, so its bridge's journal batches stay unconfirmed. The image probe holds
// the image's pi-legion to the daemon's number, so neither pairing runs. A deployment that sets no
// writer audience reads no `agentExecutable`. This change adds no store migration.
const claudeBridgePeerContract = 20261223032209

func init() {
	registerEntry(contractEntry{id: claudeBridgePeerContract, slug: "claude-bridge-peer"})
}
