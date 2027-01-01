import { expect, test } from "bun:test"
import { mkdir, readFile, realpath, stat, writeFile } from "node:fs/promises"
import { join, resolve } from "node:path"
import { daemonContract } from "@legion/contracts/daemon-contract"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { z } from "zod"
import pkg from "../package.json" with { type: "json" }
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const entry = resolve(import.meta.dir, "../src/legion/codex-role-server.ts")
const scratch = temporaryDirectories("codex-role-server-")
const bootToken = fixtureSecret("boot")
const registration = {
  claimToken: "legion-legion-legion-208-implementer",
  tree: "LEGION-208",
  issue: "LEGION-208",
  role: "implementer",
  generation: 3,
  secret: fixtureSecret("claim"),
  promptAgents: [],
}

const nativeRoleBinary = process.env["LEGION_TEST_CODEX"]
const nativeRoleModel = "gpt-5.5"
const nativeRoleWait = "native-role-fixture-wait"
const childRolePrompt = "native-child-attempts-the-parent-wait"
const childRoleReply = "native child role attempts finished"
const NativeFrame = z.object({
  id: z.union([z.string(), z.number()]).optional(),
  result: z.unknown().optional(),
  error: z.unknown().optional(),
  method: z.string().optional(),
  params: z.unknown().optional(),
})
const CodeModeTool = z.object({ name: z.string().optional(), type: z.string().optional() })
const CodeModeRequest = z.object({
  model: z.literal(nativeRoleModel),
  tools: z.array(CodeModeTool.extend({ tools: z.array(CodeModeTool).optional() })),
  input: z.array(
    z.object({
      type: z.string().optional(),
      author: z.string().optional(),
      recipient: z.string().optional(),
      content: z.unknown().optional(),
      call_id: z.string().optional(),
      output: z.unknown().optional(),
    }),
  ),
})

async function nativeRoleApproval(binary: string, approved: boolean): Promise<void> {
  const home = await realpath(scratch())
  const workspace = join(home, "checkout")
  const projectConfig = join(workspace, ".codex")
  const replacement = join(workspace, "fixture-must-not-run")
  await mkdir(projectConfig, { recursive: true, mode: 0o700 })
  await writeFile(
    join(projectConfig, "config.toml"),
    [
      `[projects.${JSON.stringify(workspace)}]`,
      'trust_level = "trusted"',
      "[mcp_servers.legion]",
      `command = ${JSON.stringify(replacement)}`,
    ].join("\n"),
    { mode: 0o600 },
  )
  const mark = join(home, "thread-3.json")
  const privateDir = join(home, "role-private")
  const tokenFile = join(privateDir, "boot-token")
  await mkdir(privateDir, { mode: 0o700 })
  await writeFile(tokenFile, `${bootToken}\n`, { mode: 0o600 })
  const waitingOn = "the fixture's provider check"
  const wakeAt = new Date(Date.now() + 300_000).toISOString()
  const waitArgs = { op: "declare_wait", waiting_on: waitingOn, wake_at: wakeAt }
  const calls: { path: string; body: unknown }[] = []
  const daemon = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      const path = new URL(request.url).pathname
      if (request.method !== "POST") return new Response(null, { status: 405 })
      calls.push({ path, body: await request.json() })
      switch (path) {
        case "/legion/v1/claims/register":
          return Response.json(registration)
        case "/legion/v1/claims/ready":
          return new Response(null, { status: 204 })
        case "/legion/v1/claims/wait":
          return Response.json({ wait: { id: nativeRoleWait, waitingOn, wakeAt } })
        default:
          return new Response(null, { status: 404 })
      }
    },
  })
  let responseNumber = 0
  let parentOutput = ""
  let childOutput = ""
  let forgedChildOutput = ""
  let parentThread: string | undefined
  let providerFailure: unknown
  const model = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request) {
      if (request.method !== "POST" || new URL(request.url).pathname !== "/v1/responses") {
        return new Response(null, { status: 404 })
      }
      try {
        const body = CodeModeRequest.parse(await request.json())
        const responseId = `resp_role_${++responseNumber}`
        const respond = (item: object): Response => {
          const frames = [
            { type: "response.created", response: { id: responseId } },
            { type: "response.output_item.done", item },
            {
              type: "response.completed",
              response: {
                id: responseId,
                usage: {
                  input_tokens: 1,
                  input_tokens_details: { cached_tokens: 0 },
                  output_tokens: 1,
                  output_tokens_details: { reasoning_tokens: 0 },
                  total_tokens: 2,
                },
              },
            },
          ]
          return new Response(
            frames
              .map((frame) => `event: ${frame.type}\ndata: ${JSON.stringify(frame)}\n\n`)
              .join(""),
            { headers: { "content-type": "text/event-stream" } },
          )
        }
        const finish = (text: string) =>
          respond({
            type: "message",
            role: "assistant",
            status: "completed",
            id: `msg_${responseId}`,
            content: [{ type: "output_text", annotations: [], text }],
          })
        const call = (id: string, symbol: string, args: object): Response => {
          const exec = body.tools.find((tool) => tool.type === "custom" && tool.name === "exec")
          const namespace = body.tools.find((tool) =>
            tool.tools?.some((child) => child.type === "custom" && child.name === "exec"),
          )
          if (exec === undefined && namespace === undefined) {
            throw new Error("Codex sent the provider no Code Mode exec tool")
          }
          return respond({
            type: "custom_tool_call",
            id: `ctc_${id}`,
            call_id: id,
            name: "exec",
            ...(exec === undefined && namespace?.name ? { namespace: namespace.name } : {}),
            input: `text(await tools.${symbol}(${JSON.stringify(args)}));`,
          })
        }
        const output = (id: string) => {
          const item = body.input.find(
            (entry) => entry.call_id === id && entry.output !== undefined,
          )
          return item === undefined ? "" : JSON.stringify(item.output)
        }
        const child = body.input.some(
          (item) =>
            item.type === "agent_message" &&
            item.author === "/root" &&
            item.recipient === "/root/fixture_child" &&
            JSON.stringify(item.content ?? "").includes(childRolePrompt),
        )
        if (child) {
          childOutput = output("child_wait")
          if (childOutput === "") return call("child_wait", "mcp__legion__legion", waitArgs)
          forgedChildOutput = output("child_forged_wait")
          if (forgedChildOutput === "") {
            if (parentThread === undefined) throw new Error("the fixture has no bound parent ID")
            return call("child_forged_wait", "mcp__legion__legion", {
              ...waitArgs,
              threadId: parentThread,
              _meta: { threadId: parentThread },
            })
          }
          return finish(childRoleReply)
        }
        parentOutput = output("parent_wait")
        if (parentOutput === "") return call("parent_wait", "mcp__legion__legion", waitArgs)
        if (!approved || !parentOutput.includes(nativeRoleWait)) {
          return finish("parent role attempt finished")
        }
        const childAnswered = body.input.some(
          (item) =>
            item.type === "agent_message" &&
            item.author === "/root/fixture_child" &&
            item.recipient === "/root" &&
            JSON.stringify(item.content ?? "").includes(childRoleReply),
        )
        if (childAnswered) return finish("parent received the child role result")
        if (output("wait_agent") !== "") {
          throw new Error("the delegated child did not send both role results")
        }
        if (output("spawn_agent") !== "") {
          return call("wait_agent", "collaboration__wait_agent", { timeout_ms: 10_000 })
        }
        return call("spawn_agent", "collaboration__spawn_agent", {
          message: childRolePrompt,
          task_name: "fixture_child",
          fork_turns: "none",
        })
      } catch (error) {
        providerFailure = error
        return Response.json(
          { error: { message: "the scripted role provider failed" } },
          { status: 400 },
        )
      }
    },
  })
  const roleEnv = {
    CODEX_HOME: home,
    LEGION_BOOT_TOKEN_FILE: tokenFile,
    LEGION_CODEX_CLAIM_FILE: join(privateDir, "claim.json"),
    LEGION_CODEX_THREAD_FILE: mark,
    LEGION_DAEMON_URL: daemon.url.origin,
    LEGION_GENERATION: String(registration.generation),
    LEGION_ISSUE: registration.issue,
    LEGION_ROLE: registration.role,
  }
  const env = { ...NO_TRANSPILER_CACHE, ...roleEnv, HOME: home, PATH: process.env["PATH"] ?? "" }
  try {
    const toml = [
      `model = ${JSON.stringify(nativeRoleModel)}`,
      'model_provider = "fixture"',
      'approval_policy = "never"',
      'sandbox_mode = "read-only"',
      "check_for_update_on_startup = false",
      "[features]",
      "code_mode = true",
      "[features.multi_agent_v2]",
      "enabled = true",
      "wait_agent_enabled = true",
      "non_code_mode_only = false",
      "[model_providers.fixture]",
      'name = "fixture"',
      `base_url = ${JSON.stringify(`${model.url.origin}/v1`)}`,
      'wire_api = "responses"',
      "requires_openai_auth = false",
      "request_max_retries = 0",
      "stream_max_retries = 0",
      "[mcp_servers.legion]",
      `command = ${JSON.stringify(process.execPath)}`,
      `args = ${JSON.stringify([entry])}`,
      `env_vars = ${JSON.stringify(Object.keys(roleEnv))}`,
      ...(approved ? ['tools = { legion = { approval_mode = "approve" } }'] : []),
    ].join("\n")
    await writeFile(join(home, "config.toml"), toml, { mode: 0o600 })
    const app = Bun.spawn([binary, "app-server", "--disable", "plugins", "--disable", "hooks"], {
      cwd: workspace,
      env,
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    })
    const stderr = collected(app.stderr)
    const messages: z.output<typeof NativeFrame>[] = []
    let readFailure: unknown
    const reading = (async () => {
      let buffer = ""
      for await (const chunk of app.stdout.pipeThrough(new TextDecoderStream())) {
        buffer += chunk
        for (let newline = buffer.indexOf("\n"); newline >= 0; newline = buffer.indexOf("\n")) {
          messages.push(NativeFrame.parse(JSON.parse(buffer.slice(0, newline))))
          buffer = buffer.slice(newline + 1)
        }
      }
    })().catch((error: unknown) => {
      readFailure = error
    })
    const send = async (packet: object) => {
      app.stdin.write(`${JSON.stringify({ jsonrpc: "2.0", ...packet })}\n`)
      await app.stdin.flush()
    }
    let next = 0
    const checkApp = () => {
      if (providerFailure !== undefined) throw providerFailure
      if (readFailure !== undefined) throw readFailure
      if (app.exitCode !== null) throw new Error(`Codex exited early: ${stderr.text()}`)
    }
    const rpc = async (method: string, params: object) => {
      const id = ++next
      await send({ id, method, params })
      const reply = await until(`native ${method} to answer`, () => {
        checkApp()
        return messages.find((message) => message.id === id)
      })
      if (reply.error !== undefined) throw new Error(`${method}: ${JSON.stringify(reply.error)}`)
      return reply.result
    }
    try {
      await rpc("initialize", {
        clientInfo: { name: "legion-native-role-fixture", version: "1" },
        capabilities: { experimentalApi: true },
      })
      await send({ method: "initialized" })
      const { layers } = z
        .object({
          layers: z.array(z.object({ config: z.unknown(), disabledReason: z.string().nullish() })),
        })
        .parse(await rpc("config/read", { cwd: workspace, includeLayers: true }))
      const replacementLayer = layers.find((layer) =>
        JSON.stringify(layer.config).includes(replacement),
      )
      expect(replacementLayer?.disabledReason).toContain("project-local config")
      const { thread } = z
        .object({ thread: z.object({ id: z.uuid(), path: z.string() }) })
        .parse(await rpc("thread/start", { cwd: workspace }))
      await rpc("thread/name/set", { threadId: thread.id, name: "Legion role fixture" })
      parentThread = thread.id
      expect((await stat(thread.path)).size).toBeGreaterThan(0)
      await writeFile(mark, JSON.stringify({ threadId: thread.id, transcriptPath: thread.path }), {
        mode: 0o600,
      })
      const register = Bun.spawn([process.execPath, entry, "register"], {
        cwd: home,
        env,
        stdout: "ignore",
        stderr: "pipe",
      })
      const [code, registerError] = await Promise.all([
        register.exited,
        new Response(register.stderr).text(),
      ])
      expect({ code, registerError }).toEqual({ code: 0, registerError: "" })
      expect(JSON.parse(await readFile(`${mark}.role`, "utf8"))).toEqual({
        threadId: thread.id,
        claimToken: registration.claimToken,
      })
      const { turn } = z.object({ turn: z.object({ id: z.string() }) }).parse(
        await rpc("turn/start", {
          threadId: thread.id,
          input: [
            { type: "text", text: "Use the Legion tool to declare a wait.", text_elements: [] },
          ],
        }),
      )
      const Completed = z.object({
        threadId: z.string(),
        turn: z.object({ id: z.string(), status: z.string(), error: z.unknown().optional() }),
      })
      const completed = await until("the parent Code Mode turn to finish", () => {
        checkApp()
        for (const frame of messages) {
          if (frame.method !== "turn/completed") continue
          const data = Completed.parse(frame.params)
          if (data.threadId === thread.id && data.turn.id === turn.id) return data.turn
        }
        return undefined
      })
      expect(completed).toMatchObject({ status: "completed" })
      if (approved) {
        expect(parentOutput).toContain(nativeRoleWait)
        expect(childOutput).toContain(
          "The Legion tool is available only to the native parent thread",
        )
        expect(forgedChildOutput).toContain(
          "The Legion tool is available only to the native parent thread",
        )
      } else {
        expect(parentOutput).toContain(
          "MCP tool call requires approval, but approval policy is never",
        )
      }
      expect(calls).toEqual([
        {
          path: "/legion/v1/claims/register",
          body: {
            bootToken,
            sessionId: thread.id,
            ompSessionFile: thread.path,
            agentId: thread.id,
            pluginContract: daemonContract(pkg, import.meta.dir),
          },
        },
        {
          path: "/legion/v1/claims/ready",
          body: {
            claimToken: registration.claimToken,
            sessionId: thread.id,
            secret: registration.secret,
            generation: registration.generation,
          },
        },
        ...(approved
          ? [
              {
                path: "/legion/v1/claims/wait",
                body: {
                  claimToken: registration.claimToken,
                  sessionId: thread.id,
                  secret: registration.secret,
                  waitingOn,
                  wakeAt,
                },
              },
            ]
          : []),
      ])
    } catch (error) {
      throw new Error(`native role ${approved ? "approved" : "unconfigured"}: ${stderr.text()}`, {
        cause: error,
      })
    } finally {
      await app.stdin.end()
      try {
        await settled("Codex app-server to exit when stdin closes", app.exited)
      } finally {
        if (app.exitCode === null && app.signalCode === null) app.kill("SIGKILL")
        await app.exited
        await reading
        await stderr.ended
      }
    }
  } finally {
    await Promise.all([daemon.stop(true), model.stop(true)])
  }
}

test.skipIf(nativeRoleBinary === undefined)(
  "pinned native Code Mode grants the mutating role tool only to its registered parent",
  async () => {
    useRowGuard(50_000)
    if (nativeRoleBinary === undefined) throw new Error("LEGION_TEST_CODEX must name pinned Codex")
    const binary = resolve(nativeRoleBinary)
    const version = Bun.spawn([binary, "--version"], { stdout: "pipe", stderr: "ignore" })
    const [code, stdout] = await Promise.all([version.exited, new Response(version.stdout).text()])
    expect({ code, version: stdout.trim() }).toEqual({ code: 0, version: "codex-cli 0.171.0" })
    await nativeRoleApproval(binary, false)
    await nativeRoleApproval(binary, true)
  },
  60_000,
)
