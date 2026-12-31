import { afterEach } from "bun:test"
import { type ProcessIdentity, processIdentity } from "../src/codex/codex-process-reads"

const running = new Set<() => Promise<void>>()
afterEach(async () => {
  for (const end of running) await end()
  running.clear()
})

export function otherProcess(): {
  readonly identity: ProcessIdentity
  readonly end: () => Promise<void>
} {
  const child = Bun.spawn(["/bin/sh", "-c", "read -r _"], {
    stdin: "pipe",
    stdout: "ignore",
    stderr: "ignore",
  })
  const end = async (): Promise<void> => {
    child.kill("SIGKILL")
    await child.exited
  }
  running.add(end)
  return { identity: processIdentity(child.pid), end }
}
