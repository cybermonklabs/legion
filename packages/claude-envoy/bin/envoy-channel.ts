import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { runCodexEnvoyServer, runCodexEnvoyStandby } from "../src/codex/codex-server"
import { installCodexStandbyLog } from "../src/codex/codex-standby"
import { sweepAfterCodexExits } from "../src/codex/codex-version-hold"
import { runEnvoyChannelServer } from "../src/envoy-channel-server"
import { exitProcess } from "../src/process-exit"

const args = process.argv.slice(2)
const standby = args[0] === "--codex-standby"
// A stopping Codex MCP server leaves this behind, detached, to sweep the plugin version holds
// once its codex process has exited (`sweepAfterCodexExits`): `--codex-version-sweep <pid>
// <start> <plugin data> <limit in ms, or none>`.
const versionSweep = args[0] === "--codex-version-sweep"
const codex = standby || versionSweep || args.join(" ") === "--host codex"

if (standby) installCodexStandbyLog()

scrubProcessStreams()

try {
  if (standby) await runCodexEnvoyStandby(Number(args[1]), args[2] ?? "", args[3] === "--from-hook")
  else if (versionSweep)
    await sweepAfterCodexExits(
      args[3] ?? "",
      { pid: Number(args[1]), started: args[2] ?? "" },
      args[4] === "none" ? Number.POSITIVE_INFINITY : Number(args[4] ?? 60_000),
    )
  else await (codex ? runCodexEnvoyServer() : runEnvoyChannelServer())
  await exitProcess(0)
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown channel server failure"
  process.stderr.write(`${codex ? "Codex" : "Claude"} Envoy channel server failed: ${message}\n`)
  await exitProcess(1)
}
