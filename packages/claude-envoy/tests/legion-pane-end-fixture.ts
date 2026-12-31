import { dlopen, FFIType } from "bun:ffi"
import { resolve } from "node:path"

const PR_SET_PDEATHSIG = 1
const PR_SET_CHILD_SUBREAPER = 36
const SIGKILL = 9

const say = (event: Record<string, unknown>): void => {
  process.stdout.write(`${JSON.stringify(event)}\n`)
}

const child = (args: string[]): Bun.Subprocess =>
  Bun.spawn([process.execPath, ...args], {
    env: process.env,
    stdin: "inherit",
    stdout: "inherit",
    stderr: "inherit",
  })

async function reaper(): Promise<void> {
  const { symbols } = dlopen("libc.so.6", {
    prctl: { args: [FFIType.i32, FFIType.u64], returns: FFIType.i32 },
  })
  symbols.prctl(PR_SET_PDEATHSIG, SIGKILL)
  if (symbols.prctl(PR_SET_CHILD_SUBREAPER, 1) !== 0) throw new Error("no subreaper")
  process.on("SIGTERM", () => say({ reaperSignalled: true }))
  const pane = child([import.meta.path, "pane"])
  say({ process: "pane", pid: pane.pid })
  await pane.exited
  say({ paneEnded: pane.signalCode ?? pane.exitCode })
  setInterval(() => undefined, 60_000)
}

function pane(): void {
  const server = child([resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")])
  say({ process: "server", pid: server.pid })
}

if (process.argv[2] === "pane") pane()
else await reaper()
