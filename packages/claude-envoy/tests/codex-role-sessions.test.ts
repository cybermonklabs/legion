import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { createInterface } from "node:readline"
import { Readable } from "node:stream"
import { stateAtPhase } from "@legion/pi-shared/test/daemon-state"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { z } from "zod"
import { bootToken, entry, registration } from "./codex-role-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const scratch = temporaryDirectories("codex-role-sessions-")
const Opened = z.object({ thread: z.object({ id: z.string(), path: z.string() }) })
const ModelRequest = z.object({
  input: z.array(z.looseObject({ call_id: z.string().optional(), output: z.unknown() })),
})

function startCodex(binary: string, cwd: string, env: Record<string, string>) {
  const child = Bun.spawn([binary, "app-server"], {
    cwd,
    env,
    stdin: "pipe",
    stdout: "pipe",
    stderr: "ignore",
  })
  const waiting = new Map<string, (message: Record<string, unknown>) => void>()
  const lines = createInterface({ input: Readable.from(child.stdout) })
  lines.on("line", (line) => {
    const message = z.record(z.string(), z.unknown()).parse(JSON.parse(line))
    const key = message["method"] === undefined ? String(message["id"]) : String(message["method"])
    waiting.get(key)?.(message)
  })
  let next = 0
  const receive = (key: string): Promise<Record<string, unknown>> => {
    const { promise, resolve: settle } = Promise.withResolvers<Record<string, unknown>>()
    waiting.set(key, settle)
    return promise
  }
  const call = async (method: string, params: unknown): Promise<unknown> => {
    const id = ++next
    const answered = receive(String(id))
    child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", id, method, params })}\n`)
    const { error, result } = await settled(`Codex to answer ${method}`, answered)
    if (error !== undefined) throw new Error(`Codex refused ${method}: ${JSON.stringify(error)}`)
    return result
  }
  return {
    async initialize() {
      await call("initialize", {
        clientInfo: { name: "legion", version: "1" },
        capabilities: { experimentalApi: true },
      })
      child.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", method: "initialized" })}\n`)
    },
    call,
    async turn(threadId: string) {
      const ended = receive("turn/completed")
      await call("turn/start", { threadId, input: [{ type: "text", text: "Read your record." }] })
      await settled("Codex to end its turn", ended)
    },
    async stop() {
      await child.stdin.end()
      await child.exited
    },
  }
}

test("a second session in one Codex process does not get the first session's Legion tool", async () => {
  useRowGuard(60_000)
  const native = process.env["LEGION_TEST_CODEX"]
  if (native === undefined) throw new Error("the test target must supply the pinned Codex")
  const codex = resolve(native)
  const root = scratch()
  const [home, work, privateDirectory] = [
    join(root, "codex"),
    join(root, "work"),
    join(root, "private"),
  ]
  await Promise.all([home, work, privateDirectory].map((path) => mkdir(path, { mode: 0o700 })))
  const tokenFile = join(privateDirectory, "boot-token")
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })

  const { issues } = stateAtPhase("implementing", { completionPhase: "implementing" })
  const records = z.record(z.string(), z.unknown()).parse(issues)
  const daemonCalls: string[] = []
  const daemon = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    fetch(request) {
      const { pathname } = new URL(request.url)
      daemonCalls.push(pathname)
      if (pathname === "/legion/v1/claims/register") return Response.json(registration)
      if (pathname === "/legion/v1/claims/ready") return new Response(null, { status: 204 })
      return pathname === `/legion/v1/issues/${registration.issue}/record`
        ? Response.json(records[registration.issue])
        : new Response(null, { status: 404 })
    },
  })
  const toolAnswers: string[] = []
  const model = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      if (request.method !== "POST") return new Response(null, { status: 404 })
      const { input } = ModelRequest.parse(await request.json())
      const answer = input.find(
        ({ call_id, output }) => call_id === "call_legion" && output !== undefined,
      )
      if (answer !== undefined) toolAnswers.push(JSON.stringify(answer.output))
      const item =
        answer === undefined
          ? {
              type: "custom_tool_call",
              id: "ctc_legion",
              call_id: "call_legion",
              name: "exec",
              input:
                'text(JSON.stringify(await tools.mcp__legion__legion({ op: "read_record" })));',
            }
          : {
              type: "message",
              id: "msg_done",
              role: "assistant",
              status: "completed",
              content: [{ type: "output_text", text: "done", annotations: [] }],
            }
      const usage = {
        input_tokens: 1,
        input_tokens_details: { cached_tokens: 0 },
        output_tokens: 1,
        output_tokens_details: { reasoning_tokens: 0 },
        total_tokens: 2,
      }
      const events = [
        { type: "response.created", response: { id: "response" } },
        { type: "response.output_item.done", item },
        { type: "response.completed", response: { id: "response", usage } },
      ]
      return new Response(events.map((event) => `data: ${JSON.stringify(event)}\n\n`).join(""), {
        headers: { "Content-Type": "text/event-stream" },
      })
    },
  })

  const marker = join(home, "thread-3.json")
  const roleEnv = {
    CODEX_HOME: home,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_CODEX_CLAIM_FILE: join(privateDirectory, "claim.json"),
    LEGION_CODEX_THREAD_FILE: marker,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_GENERATION: String(registration.generation),
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
    LEGION_WORKSPACE: work,
  }
  const env = {
    ...NO_TRANSPILER_CACHE,
    PATH: process.env["PATH"] ?? "",
    HOME: root,
    HTTPS_PROXY: "http://127.0.0.1:9",
    ...roleEnv,
  }
  await writeFile(
    join(home, "config.toml"),
    `model = "gpt-5.5"
model_provider = "fixture"
approval_policy = "never"
check_for_update_on_startup = false
[features]
code_mode = true
[model_providers.fixture]
name = "fixture"
base_url = ${JSON.stringify(`${model.url.origin}/v1`)}
wire_api = "responses"
requires_openai_auth = false
[mcp_servers.legion]
command = ${JSON.stringify(process.execPath)}
args = ${JSON.stringify([entry])}
tools = { legion = { approval_mode = "approve" } }
env_vars = ${JSON.stringify([...Object.keys(roleEnv), ...Object.keys(NO_TRANSPILER_CACHE)])}
`,
    { mode: 0o600 },
  )

  try {
    const opening = startCodex(codex, work, env)
    await opening.initialize()
    const { thread: first } = Opened.parse(
      await opening.call("thread/start", {
        cwd: work,
        config: { "mcp_servers.legion.enabled": false },
      }),
    )
    await opening.call("thread/name/set", { threadId: first.id, name: "Legion fixture" })
    await opening.stop()
    await writeFile(marker, JSON.stringify({ threadId: first.id, transcriptPath: first.path }), {
      mode: 0o600,
    })
    const registered = Bun.spawn([process.execPath, entry, "register"], {
      cwd: work,
      env,
      stderr: "pipe",
    })
    expect({
      code: await registered.exited,
      stderr: await new Response(registered.stderr).text(),
    }).toEqual({
      code: 0,
      stderr: "",
    })
    daemonCalls.length = 0

    const running = startCodex(codex, work, env)
    try {
      await running.initialize()
      await running.call("thread/resume", { threadId: first.id, cwd: work })
      const { thread: second } = Opened.parse(await running.call("thread/start", { cwd: work }))
      expect(second.id).not.toBe(first.id)

      await running.turn(second.id)
      expect(toolAnswers).toHaveLength(1)
      expect(toolAnswers[0]).toContain("available only to the native parent thread")
      expect(daemonCalls).toEqual([])

      await running.turn(first.id)
      expect(toolAnswers).toHaveLength(2)
      expect(toolAnswers[1]).toContain(registration.issue)
      expect(daemonCalls).toEqual([`/legion/v1/issues/${registration.issue}/record`])
      expect(toolAnswers.join("")).not.toContain(registration.secret)
    } finally {
      await running.stop()
    }
  } finally {
    await Promise.all([daemon.stop(true), model.stop(true)])
  }
}, 60_000)
