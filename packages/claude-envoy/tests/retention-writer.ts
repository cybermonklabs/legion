import { readFileSync, statSync } from "node:fs"
import { join } from "node:path"

type Owner = {
  kind: "held" | "free" | "absent" | "unknown"
  pid?: number
  start?: string
  server?: boolean
}

export function writer(home: string, session: string): Owner {
  const path = join(home, "thread-writer-locks", `${session}.lock`)
  const file = statSync(path, { bigint: true, throwIfNoEntry: false })
  if (!file) return { kind: "absent" }
  const major = ((file.dev >> 8n) & 0xfffn) | ((file.dev >> 32n) & 0xfffff000n)
  const minor = (file.dev & 0xffn) | ((file.dev >> 12n) & 0xffffff00n)
  const entries = readFileSync("/proc/locks", "utf8").split("\n")
  for (const line of entries) {
    const match =
      /^\d+:\s+FLOCK\s+ADVISORY\s+WRITE\s+(\d+)\s+([a-f0-9]+):([a-f0-9]+):(\d+)\s/i.exec(line)
    if (
      !match ||
      match[4] === undefined ||
      BigInt(`0x${match[2]}`) !== major ||
      BigInt(`0x${match[3]}`) !== minor ||
      BigInt(match[4]) !== file.ino
    )
      continue
    const pid = Number(match[1])
    try {
      const started = () =>
        readFileSync(`/proc/${pid}/stat`, "utf8").split(") ").at(-1)?.split(" ")[19]
      const start = started()
      const server = readFileSync(`/proc/${pid}/cmdline`, "utf8").split("\0").includes("app-server")
      if (start && start === started()) return { kind: "held", pid, start, server }
    } catch {
      return { kind: "unknown" }
    }
    return { kind: "unknown" }
  }
  return { kind: "free" }
}

export function privateServer(
  before: Owner,
  now: Owner,
  tui: number,
  home: string,
  argv: string[],
  env: string[],
): boolean {
  return (
    before.kind === "held" &&
    now.kind === "held" &&
    before.server === true &&
    now.server === true &&
    before.pid !== undefined &&
    before.pid !== tui &&
    now.pid === before.pid &&
    !!before.start &&
    now.start === before.start &&
    argv[1] === "app-server" &&
    argv.includes("--managed-daemon") &&
    env.includes(`CODEX_HOME=${home}`)
  )
}

export async function afterClose(
  home: string,
  session: string,
  tui: number,
  before: Owner,
  executable: string,
  cwd: string,
  env: Record<string, string>,
): Promise<void> {
  const current = writer(home, session)
  console.log(
    "RETENTION_WRITER",
    "codex",
    2,
    "before",
    before.kind,
    "after",
    current.kind,
    "server",
    current.server === true,
    "same",
    current.pid === before.pid && current.start === before.start,
  )
  if (current.kind === "unknown") throw new Error("cannot identify Codex thread writer")
  if (current.kind === "held") {
    const argv = readFileSync(`/proc/${current.pid}/cmdline`, "utf8").split("\0")
    const environment = readFileSync(`/proc/${current.pid}/environ`, "utf8").split("\0")
    if (
      env["CODEX_HOME"] !== home ||
      !privateServer(before, writer(home, session), tui, home, argv, environment)
    ) {
      throw new Error("thread writer is not the private managed server of this test")
    }
    const stop = Bun.spawn([executable, "app-server", "daemon", "stop"], {
      cwd,
      env,
      stdin: "ignore",
      stdout: "ignore",
      stderr: "ignore",
    })
    const status = await stop.exited
    if (status !== 0) throw new Error(`private app-server stop exited ${status}`)
  }
  const released = writer(home, session)
  console.log(
    "RETENTION_RELEASED",
    "codex",
    2,
    "stopped",
    current.kind === "held",
    "writer",
    released.kind,
  )
  if (released.kind !== "free" && released.kind !== "absent") {
    throw new Error("Codex thread still has an active writer after shutdown")
  }
}
