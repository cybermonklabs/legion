import { messageFor } from "@legion/envoy-client/errors"
import { stopOnSignals } from "../src/codex/codex-process-reads"
import { runCodexEnvoyServer, runCodexEnvoyStandby } from "../src/codex/codex-server"
import { runEnvoyChannelServer } from "../src/envoy-channel-server"
import { exitProcess } from "../src/process-exit"
import { build, takeCalls } from "./codex-native-build"

const args = process.argv.slice(2)
if (args[0] !== "--claude") stopOnSignals()
try {
  if (args[0] !== "--codex-standby" || process.connected) takeCalls()
  if (args[0] === "--codex-standby") {
    await runCodexEnvoyStandby(Number(args[1]), args[2] ?? "", args[3] === "--from-hook", build)
  } else {
    await (args[0] === "--claude" ? runEnvoyChannelServer : runCodexEnvoyServer)(build)
  }
  await exitProcess(0)
} catch (error) {
  process.stderr.write(`Native test server failed: ${messageFor(error)}\n`)
  await exitProcess(1)
}
