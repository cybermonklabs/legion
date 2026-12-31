import { dlopen, FFIType } from "bun:ffi"
import { resolve } from "node:path"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"

const PR_SET_PDEATHSIG = 1
const PR_SET_CHILD_SUBREAPER = 36
const SIGKILL = 9

const say = (event: Record<string, unknown>): void => {
  process.stdout.write(`${JSON.stringify(event)}\n`)
}

async function reaper(): Promise<void> {
  const { symbols } = dlopen("libc.so.6", {
    prctl: { args: [FFIType.i32, FFIType.u64], returns: FFIType.i32 },
  })
  symbols.prctl(PR_SET_PDEATHSIG, SIGKILL)
  if (symbols.prctl(PR_SET_CHILD_SUBREAPER, 1) !== 0) throw new Error("no subreaper")
  process.on("SIGTERM", () => say({ reaperSignalled: true }))
  const pane = Bun.spawn([process.execPath, import.meta.path, "pane"], {
    env: process.env,
    stdin: "ignore",
    stdout: "inherit",
    stderr: "inherit",
  })
  say({ process: "pane", pid: pane.pid })
  await pane.exited
  say({ paneEnded: pane.signalCode ?? pane.exitCode })
  setInterval(() => undefined, 60_000)
}

async function pane(): Promise<void> {
  const env = Object.fromEntries(
    Object.entries(process.env).flatMap(([name, value]) =>
      value === undefined ? [] : [[name, value]],
    ),
  )
  const transport = new StdioClientTransport({
    command: process.execPath,
    args: [resolve(import.meta.dir, "..", "bin", "envoy-channel.ts")],
    env,
  })
  const connected = new Client({ name: "pane", version: "1" }).connect(transport)
  say({ process: "server", pid: transport.pid })
  await connected
}

if (process.argv[2] === "pane") await pane()
else await reaper()
