import { dlopen, FFIType } from "bun:ffi"
import { resolve } from "node:path"
import { createInterface } from "node:readline"
import { messageFor } from "@legion/envoy-client/errors"
import { Client } from "@modelcontextprotocol/sdk/client/index.js"
import { StdioClientTransport } from "@modelcontextprotocol/sdk/client/stdio.js"
import { CallToolResultSchema } from "@modelcontextprotocol/sdk/types.js"

const PR_SET_PDEATHSIG = 1
const PR_SET_CHILD_SUBREAPER = 36
const SIGKILL = 9

export interface AgentRequest {
  readonly id: number
  readonly server: number
  readonly call?: {
    readonly thread: string
    readonly tool: string
    readonly args: Record<string, unknown>
  }
}

const say = (event: Record<string, unknown>): void => {
  process.stdout.write(`${JSON.stringify(event)}\n`)
}

function env(): Record<string, string> {
  return Object.fromEntries(
    Object.entries(process.env).flatMap(([name, value]) =>
      value === undefined ? [] : [[name, value]],
    ),
  )
}

async function reaper(adapter: string): Promise<void> {
  const { symbols } = dlopen("libc.so.6", {
    prctl: { args: [FFIType.i32, FFIType.u64], returns: FFIType.i32 },
  })
  symbols.prctl(PR_SET_PDEATHSIG, SIGKILL)
  if (symbols.prctl(PR_SET_CHILD_SUBREAPER, 1) !== 0) throw new Error("no subreaper")
  process.on("SIGTERM", () => say({ reaperSignalled: true }))
  const child = Bun.spawn(["sh", adapter, process.execPath, import.meta.path], {
    env: env(),
    stdin: "inherit",
    stdout: "inherit",
    stderr: "inherit",
  })
  say({ process: "adapter", pid: child.pid })
  await child.exited
  say({ adapterEnded: child.signalCode ?? child.exitCode })
  setInterval(() => undefined, 60_000)
}

async function codex(): Promise<void> {
  say({ process: "codex", pid: process.pid })
  const servers = new Map<number, Client>()
  const server = async (name: number): Promise<Client> => {
    const known = servers.get(name)
    if (known !== undefined) return known
    const client = new Client({ name: "codex-mcp-client", version: "0.180.0" })
    const transport = new StdioClientTransport({
      command: process.execPath,
      args: [resolve(import.meta.dir, "..", "bin", "envoy-channel.ts"), "--host", "codex"],
      cwd: process.cwd(),
      env: env(),
      stderr: "inherit",
    })
    servers.set(name, client)
    const connected = client.connect(transport, { timeout: 60_000 })
    say({ process: "server", pid: transport.pid })
    await connected
    return client
  }
  for await (const line of createInterface({ input: process.stdin })) {
    const asked: AgentRequest = JSON.parse(line)
    try {
      const client = await server(asked.server)
      const { call } = asked
      const answer =
        call === undefined
          ? undefined
          : await client.request(
              {
                method: "tools/call",
                params: {
                  name: call.tool,
                  arguments: call.args,
                  _meta: { threadId: call.thread },
                },
              },
              CallToolResultSchema,
            )
      const [said] = answer?.content ?? []
      say({ id: asked.id, answer: said?.type === "text" ? JSON.parse(said.text) : undefined })
    } catch (error) {
      say({ id: asked.id, error: messageFor(error) })
    }
  }
  for (const client of servers.values()) await client.close()
}

if (import.meta.main) {
  const adapter = process.argv[2]
  await (adapter === undefined ? codex() : reaper(adapter))
}
