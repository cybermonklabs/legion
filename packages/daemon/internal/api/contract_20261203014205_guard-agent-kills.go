package api

// 20261203014205 guard-agent-kills: dispatch://INFRA-7466 R6 -- in a gVisor issue pod, where the
// launcher's memory guard would otherwise give a rise up, it ends the role's own agent, the Oh My
// Pi process its shim started, that grew the most since the first scan of the pod's stay near its
// limit, by the floor or more; the daemon tells that role why, and the role starts again in its own
// session. Two shapes of the launcher wire carry it. `launcher_memory_kill`'s `cause`
// (`shimwire.LauncherMemoryKill.Cause`, a `shimwire.MemoryKillCause`) gains `guard-agent`
// (`shimwire.MemoryKillCauseGuardAgent`), which `LauncherMemoryKill.Validate` takes beside the
// empty value, `kernel` and `kernel-protected` (entry 151), and whose note the daemon tells the
// role (workflow's guardAgentKillNote) under the same event id `memory-guard-kill:<id>:<sequence>`.
// The daemon's answer to a launcher's hello (`shimwire.LauncherHelloAck`, `launcher_hello_ack`)
// gains `agentKills` (`shimwire.LauncherHelloAck.AgentKills`), the daemon's word that it reads that
// cause, set on every issue pod's answer and on no controller pod's (sandbox's launcherHelloAck),
// and left out when false.
//
// The new cause needs the member because a daemon of an earlier release refuses a cause it does
// not know (`LauncherMemoryKill.Validate`), and would tell the role nothing of why its agent
// stopped. So the launcher's guard ends a role's agent only where that role's own newest
// acknowledgement carried `agentKills` (memoryguard's Guard.Apply), and the launcher sends a
// `guard-agent` report only on a connection whose own acknowledgement carried it, dropping it with
// its `report dropped` line on any other while the reports behind it still go (internal/launcher's
// sendMemoryKills).
//
// The skew is safe in both directions. An older launcher ignores `agentKills`, since shimwire
// decodes a frame without refusing a member it does not know, and never sends `guard-agent`: its
// guard gives such a rise up as it did. A launcher of this entry that meets a daemon of the release
// before it is answered without `agentKills`, the bytes that daemon writes, so its guard ends no
// agent and gives the rise up as before, and its other kills and their reports go on unchanged.
// The controller pod's acknowledgement is the bytes it was, and its guard ends no agent in either
// of the launcher's forms. No shape of `GET /legion/v1/state` moves, and the entry adds no row to
// a table the daemon serves from.
const guardAgentKillsContract = 20261203014205

func init() {
	registerEntry(contractEntry{id: guardAgentKillsContract, slug: "guard-agent-kills"})
}
