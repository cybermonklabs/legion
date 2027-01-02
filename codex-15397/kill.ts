import { startHostAbiServer } from "../head/plugins/host-abi/src/server"
import { mkdirSync } from "node:fs"
const dir = process.argv[2]!
mkdirSync(dir, { recursive: true })
try {
  const s = await startHostAbiServer({ hostPid: Number(process.argv[3]), socketDir: dir, pointerFile: dir + "/p" })
  console.log(process.argv[4], "listening", s.socketPath)
  if (process.argv[4] === "first") process.kill(process.pid, "SIGKILL")
  await s.stop()
} catch (e) { console.log(process.argv[4], "FAILED", (e as Error).message) }
process.exit(0)
