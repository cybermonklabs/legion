import { scrubProcessStreams } from "@legion/contracts/held-secrets"
import { stopOnSignals } from "../src/codex/codex-process-reads"
import { runCodexEnvoyServer, runCodexEnvoyStandby } from "../src/codex/codex-server"
import { installCodexStandbyLog } from "../src/codex/codex-standby"
import { runEnvoyChannelServer } from "../src/envoy-channel-server"
import { pathToken } from "@legion/envoy-client/test/path-token"
import { exitProcess } from "../src/process-exit"

const args = process.argv.slice(2)
const standby = args[0] === "--codex-standby"
const codex = standby || args.join(" ") === "--host codex"

if (codex) stopOnSignals()

if (standby) installCodexStandbyLog()

scrubProcessStreams()

try {
  if (standby) await runCodexEnvoyStandby(Number(args[1]), args[2] ?? "", args[3] === "--from-hook")
  else await (codex ? runCodexEnvoyServer({
    removalRequestsAndReports: true,
    openSessionMail: () => {
      throw new Error("no library")
    },
    broker: (_request, session) => {
      const token = { ...pathToken("token-1", "legacy"), session }
      return { trade: async () => token, held: () => token, drop: () => undefined, admitted: () => undefined }
    },
  }) : runEnvoyChannelServer())
  await exitProcess(0)
} catch (error) {
  const message = error instanceof Error ? error.message : "unknown channel server failure"
  process.stderr.write(`${codex ? "Codex" : "Claude"} Envoy channel server failed: ${message}\n`)
  await exitProcess(1)
}
