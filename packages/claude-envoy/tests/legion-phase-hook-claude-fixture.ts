import { expect } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readFile, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { dirname, join, resolve } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { type RoleSkillRow as Role, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { until } from "@legion/test-fixtures/wait"
import {
  MOD_ROUTE_REQUESTS,
  MOD_ROUTE_RESULTS,
  type ModRequestsBody,
  type ModResultsBody,
} from "../hooks/mod-protocol"
import { legionSessionStateFile } from "../src/legion-turn-hook"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { shellQuote } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"
import { modSocketScratch, sessionModSocket } from "./mod-socket-scratch"

type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> }

export interface Request {
  readonly path: string
  readonly body: Record<string, unknown>
}

function messageStream(blocks: readonly Block[], id: string): string {
  const events: [string, unknown][] = [
    [
      "message_start",
      {
        type: "message_start",
        message: {
          id,
          type: "message",
          role: "assistant",
          model: "standin-model",
          content: [],
          stop_reason: null,
          stop_sequence: null,
          usage: { input_tokens: 5, output_tokens: 1 },
        },
      },
    ],
  ]
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push([
        "content_block_start",
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
      ])
      events.push([
        "content_block_delta",
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      ])
    } else {
      events.push([
        "content_block_start",
        {
          type: "content_block_start",
          index,
          content_block: {
            type: "tool_use",
            id: `toolu_${id}_${index}`,
            name: block.name,
            input: {},
          },
        },
      ])
      events.push([
        "content_block_delta",
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      ])
    }
    events.push(["content_block_stop", { type: "content_block_stop", index }])
  })
  events.push([
    "message_delta",
    {
      type: "message_delta",
      delta: {
        stop_reason: blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn",
        stop_sequence: null,
      },
      usage: { output_tokens: 1 },
    },
  ])
  events.push(["message_stop", { type: "message_stop" }])
  return events.map(([name, data]) => `event: ${name}\ndata: ${JSON.stringify(data)}\n\n`).join("")
}

function serveStandin(
  answer: (url: URL, body: Record<string, unknown>) => Response | Promise<Response>,
): {
  readonly requests: Request[]
  readonly base: string
} {
  const requests: Request[] = []
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const url = new URL(request.url)
      const { body, refusal } = await readStandinBody(request)
      if (refusal !== undefined) return refusal
      requests.push({ path: url.pathname, body })
      return answer(url, body)
    },
  })
  cleanup.push(async () => {
    await server.stop(true)
  })
  return { requests, base: server.url.origin }
}

const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

export const ISSUE = "LEGION-208"
const CLAIM_TOKEN = `legion-legion-${ISSUE.toLowerCase()}-implementer`
export const WORK = `the implementing phase of ${ISSUE}`
const REGISTRATION_SECRET = fixtureSecret("reg")
const BOOT_TOKEN = fixtureSecret("boot")

const PACKAGE = resolve(import.meta.dir, "..")

let pluginScratch: string | undefined
let pluginCopy: string | undefined
let pluginBuild: Promise<string> | undefined

export function builtPlugin(): Promise<string> {
  pluginBuild ??= (async () => {
    pluginScratch = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-plugin-"))
    const out = join(pluginScratch, "plugin")
    const script = join(PACKAGE, "scripts", "build.ts")
    const build = Bun.spawn([process.execPath, script, "--out", out], {
      cwd: tmpdir(),
      stdout: "ignore",
      stderr: "pipe",
    })
    const [exitCode, stderr] = await Promise.all([build.exited, new Response(build.stderr).text()])
    if (exitCode !== 0) throw new Error(`scripts/build.ts --out exited ${exitCode}: ${stderr}`)
    pluginCopy = await mkdtemp(
      join(bunModuleRoot({ outsideRepository: true }), "claude-envoy-phase-hook-plugin-"),
    )
    const plugin = join(pluginCopy, "plugin")
    await cp(out, plugin, { recursive: true })
    return plugin
  })()
  return pluginBuild
}

export async function removePluginBuilds(): Promise<void> {
  for (const directory of [pluginScratch, pluginCopy]) {
    if (directory !== undefined) await rm(directory, { recursive: true, force: true })
  }
}

const cleanup: (() => Promise<void>)[] = []
export async function closeWorkerRuns(): Promise<void> {
  for (const step of cleanup.splice(0).reverse()) await step()
}

export function backgroundCommand() {
  const finished = Promise.withResolvers<void>()
  const server = Bun.serve({
    hostname: loopbackHost(),
    port: 0,
    async fetch(request, server) {
      server.timeout(request, 0)
      await finished.promise
      return new Response("background-done")
    },
  })
  cleanup.push(async () => {
    finished.resolve()
    await server.stop(true)
  })
  const script = `console.log(await (await fetch(${JSON.stringify(server.url.href)})).text())`
  return {
    tool: {
      type: "tool_use",
      name: "Bash",
      input: {
        command: `${shellQuote(process.execPath)} -e ${shellQuote(script)}`,
        run_in_background: true,
      },
    } satisfies Block,
    finish: finished.resolve,
  }
}

async function debugLog(configDir: string): Promise<string> {
  const directory = join(configDir, "debug")
  const files = (await readdir(directory, { withFileTypes: true })).filter(
    (entry) => entry.isFile() && entry.name.endsWith(".txt"),
  )
  const texts = await Promise.all(files.map(({ name }) => readFile(join(directory, name), "utf8")))
  return texts.sort().join("")
}

interface HookRun {
  readonly matcher: string
  readonly event: string
  readonly answer: Record<string, unknown>
}

function loggedText(log: string): string[] {
  const texts: string[] = []
  for (const line of log.split("\n")) {
    const quoted = line.indexOf('"')
    if (quoted < 0) continue
    let text: unknown
    try {
      text = JSON.parse(line.slice(quoted))
    } catch {
      continue
    }
    if (typeof text === "string") texts.push(text)
  }
  return texts
}

function hookRuns(log: string): HookRun[] {
  const runs: HookRun[] = []
  for (const text of loggedText(log)) {
    const match = /^Hook (\S+) \((\w+)\) success:\n([\s\S]*)$/.exec(text)
    if (match === null) continue
    const [, matcher = "", event = "", answer = ""] = match
    runs.push({ matcher, event, answer: JSON.parse(answer) as Record<string, unknown> })
  }
  return runs
}

function settleLines(paneLog: readonly string[]): {
  readonly stopHookActive: string[]
  readonly backgroundWork: boolean[]
} {
  const stopHookActive: string[] = []
  const backgroundWork: boolean[] = []
  for (const line of paneLog) {
    if (!line.includes("a Claude Code phase worker's turn is settling")) continue
    const parsed = JSON.parse(line.slice(line.indexOf("{"))) as {
      stopHookActive?: unknown
      backgroundWork?: unknown
    }
    stopHookActive.push(String(parsed.stopHookActive))
    backgroundWork.push(parsed.backgroundWork === true)
  }
  return { stopHookActive, backgroundWork }
}

interface WorkerRun {
  readonly events: readonly Record<string, unknown>[]
  readonly turns: readonly Request[]
  readonly daemonPaths: readonly string[]
  readonly published: readonly Request[]
  readonly hooks: readonly HookRun[]
  readonly mcpHookCalls: readonly string[]
  readonly stopHookActive: readonly string[]
  readonly backgroundWork: readonly boolean[]
  readonly activity: readonly { readonly running: boolean; readonly kinds: readonly string[] }[]
  readonly record: unknown
  readonly debug: string
}

export interface ResultDeliveryFault {
  readonly attempts: string[]
  readonly release: PromiseWithResolvers<void>
  forwarded: boolean
  acknowledged: boolean
}

async function dropFirstContinuationResult(
  nativeRuntimeDir: string,
  channelRuntimeDir: string,
  fault: ResultDeliveryFault,
): Promise<void> {
  const incoming = sessionModSocket(SESSION, { XDG_RUNTIME_DIR: nativeRuntimeDir })
  const outgoing = sessionModSocket(SESSION, { XDG_RUNTIME_DIR: channelRuntimeDir })
  await mkdir(dirname(incoming), { recursive: true, mode: 0o700 })
  let continuation: string | undefined
  const proxy = Bun.serve({
    unix: incoming,
    async fetch(request, server) {
      server.timeout(request, 0)
      const url = new URL(request.url)
      const body = request.method === "POST" ? await request.text() : undefined
      const result =
        url.pathname === MOD_ROUTE_RESULTS && body !== undefined
          ? (JSON.parse(body) as ModResultsBody).results.find(({ id }) => id === continuation)
          : undefined
      if (result !== undefined) {
        fault.attempts.push(result.id)
        if (fault.attempts.length === 1) return new Response(null, { status: 503 })
        await fault.release.promise
        fault.forwarded = true
      }
      const response = await fetch(url, {
        unix: outgoing,
        method: request.method,
        headers: request.headers,
        body,
      }).catch(() => new Response(null, { status: 503 }))
      if (response.ok && url.pathname === MOD_ROUTE_REQUESTS) {
        const { requests } = (await response.clone().json()) as ModRequestsBody
        continuation ??= requests.find(({ call }) => call === "session.message")?.id
      }
      if (result !== undefined) fault.acknowledged ||= response.ok
      return response
    },
  })
  cleanup.push(async () => {
    fault.release.resolve()
    await proxy.stop(true)
  })
}

export async function runWorker(options: {
  readonly binary: string
  readonly prompts: readonly string[]
  readonly replies: readonly (readonly Block[])[]
  readonly runs?: number
  readonly onResult?: (ended: number) => void
  readonly expectNotice?: boolean
  readonly assignBeforeSeedCompletes?: boolean
  readonly resultFault?: ResultDeliveryFault
  readonly role?: Role
  readonly prepare?: (workspace: string) => Promise<void>
  readonly holdReply?: {
    readonly reply: number
    readonly until: (events: readonly Record<string, unknown>[]) => boolean
    readonly onHold?: () => void
  }
  readonly subagent?: { readonly marker: string; readonly blocks: readonly Block[] }
}): Promise<WorkerRun> {
  const plugin = await builtPlugin()
  const root = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-"))
  cleanup.push(() => rm(root, { recursive: true, force: true }))
  const runtimeDir = await modSocketScratch("ce-turn-")
  cleanup.push(() => rm(runtimeDir, { recursive: true, force: true }))
  let channelRuntimeDir = runtimeDir
  if (options.resultFault !== undefined) {
    channelRuntimeDir = await modSocketScratch("ce-result-")
    cleanup.push(() => rm(channelRuntimeDir, { recursive: true, force: true }))
    await dropFirstContinuationResult(runtimeDir, channelRuntimeDir, options.resultFault)
  }
  const configDir = join(root, "claude")
  const workspace = join(root, "work")
  await mkdir(configDir, { recursive: true })
  await mkdir(workspace, { recursive: true })
  await options.prepare?.(workspace)
  const tokenFile = join(root, "boot-token")
  await writeFile(tokenFile, `${BOOT_TOKEN}\n`)

  const broker = new FakeNatsServer()
  cleanup.push(() => broker.stop())

  const fixture = async (name: string): Promise<Record<string, unknown>> =>
    JSON.parse(
      await readFile(resolve(PACKAGE, "../contracts/fixtures/daemon-api", name), "utf8"),
    ) as Record<string, unknown>
  const registered = await fixture("register.json")
  let ready = false
  let answered = 0
  const events: Record<string, unknown>[] = []
  const eventWaiters: (() => void)[] = []
  let assigned = false
  const assignedWork = Promise.withResolvers<void>()
  const { requests, base } = serveStandin(async (url, body) => {
    if (url.pathname === "/v1/messages") {
      const messages = Array.isArray(body["messages"]) ? body["messages"] : []
      const subagent = options.subagent
      if (subagent !== undefined && JSON.stringify(messages[0] ?? null).includes(subagent.marker)) {
        return new Response(messageStream(subagent.blocks, `msg_sub_${requests.length}`), {
          headers: { "content-type": "text/event-stream" },
        })
      }
      const index = answered
      const blocks = options.replies[index]
      answered += 1
      if (blocks === undefined) {
        return Response.json(
          { type: "error", error: { type: "invalid_request_error", message: "no reply scripted" } },
          { status: 400 },
        )
      }
      if (index === 0 && options.prompts.length > 1) {
        await until(
          "the worker claim and native mod to be ready before the seed reply",
          () =>
            ready &&
            requests.some(({ body }) => {
              const capabilities = body["capabilities"]
              return Array.isArray(capabilities) && capabilities.includes("btw")
            }),
        )
      }
      const hold = options.holdReply
      if (hold !== undefined && hold.reply === index) {
        hold.onHold?.()
        while (!hold.until(events)) {
          const next = Promise.withResolvers<void>()
          eventWaiters.push(next.resolve)
          await next.promise
        }
      }
      return new Response(messageStream(blocks, `msg_${index + 1}`), {
        headers: { "content-type": "text/event-stream" },
      })
    }
    if (url.pathname === "/legion/v1/claims/register") {
      return Response.json({
        ...registered,
        claimToken: CLAIM_TOKEN,
        tree: ISSUE,
        issue: ISSUE,
        role: "implementer",
        generation: 1,
        secret: REGISTRATION_SECRET,
      })
    }
    if (url.pathname === "/legion/v1/claims/ready") {
      ready = true
      return new Response(null, { status: 204 })
    }
    if (url.pathname === "/legion/v1/claims/owed") {
      if (options.assignBeforeSeedCompletes === true && answered === 1) {
        await assignedWork.promise
      }
      return Response.json(
        assigned
          ? { owes: true, work: WORK, workId: "implementing-work-208" }
          : { owes: false, work: "" },
      )
    }
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 })
    if (url.pathname === "/v1/messages/publish") {
      if (options.resultFault !== undefined) expect(options.resultFault.forwarded).toBe(true)
      return Response.json({
        event_id: "architect-notice",
        source_event_id: "agent.architect-notice",
        source: "agent",
        source_session: body["source_session"],
        topic: body["topic"],
        issued_at: 1,
        payload_summary: body["message"],
        trace_id: "architect-notice",
        dedupe_key: "architect-notice",
      })
    }
    if (url.pathname.startsWith("/legion/")) {
      return Response.json({ error: `no stand-in route ${url.pathname}` }, { status: 404 })
    }
    const registering = typeof body["session_id"] === "string" ? body["session_id"] : SESSION
    return Response.json({
      session_id: registering,
      machine_id: "claude-pane-machine",
      dir: workspace,
      topics: [],
      delivery: consumerDelivery(registering),
    })
  })

  const paneLogFile = join(root, "pane.log")
  const server = join(plugin, "dist", "envoy-channel.js")
  const mcpConfig = join(root, "claude-mcp.json")
  await writeFile(
    mcpConfig,
    JSON.stringify({
      mcpServers: {
        legion: {
          command: "/bin/sh",
          args: [
            "-c",
            `exec ${shellQuote(process.execPath)} ${shellQuote(server)} 2>>${shellQuote(paneLogFile)}`,
          ],
          env: {
            CLAUDE_PLUGIN_DATA: join(configDir, "envoy-plugin-data"),
            XDG_RUNTIME_DIR: channelRuntimeDir,
          },
        },
      },
    }),
  )

  const child = Bun.spawn(
    [
      options.binary,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--permission-mode",
      "bypassPermissions",
      "--strict-mcp-config",
      "--mcp-config",
      mcpConfig,
      "--plugin-dir",
      plugin,
      ...SKILL_SOURCES.flatMap((source) => [
        "--plugin-dir",
        join(plugin, "legion", "roles", options.role ?? "implementer", source),
      ]),
      "--session-id",
      SESSION,
      "--debug",
    ],
    {
      cwd: workspace,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
        XDG_RUNTIME_DIR: runtimeDir,
        CLAUDE_CONFIG_DIR: configDir,
        CLAUDE_CODE_DISABLE_CRON: "1",
        ANTHROPIC_BASE_URL: base,
        ANTHROPIC_API_KEY: fixtureSecret("standin"),
        ANTHROPIC_MODEL: "standin-model",
        DISABLE_AUTOUPDATER: "1",
        DISABLE_TELEMETRY: "1",
        DISABLE_ERROR_REPORTING: "1",
        DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
        LEGION_BOOT_TOKEN_FILE: tokenFile,
        LEGION_DAEMON_URL: base,
        LEGION_PROJECT: "legion",
        LEGION_WORKSPACE: workspace,
        ENVOY_URL: base,
        ENVOY_NATS_URL: broker.url,
        [MOD_POLL_HOLD_VARIABLE]: "250",
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  cleanup.push(async () => {
    child.kill()
    await child.exited
  })
  const prompt = (text: string): void => {
    child.stdin.write(
      `${JSON.stringify({
        type: "user",
        message: { role: "user", content: [{ type: "text", text }] },
      })}\n`,
    )
    void child.stdin.flush()
  }
  prompt(options.prompts[0] ?? "")

  const decoder = new TextDecoder()
  const reader = child.stdout.getReader()
  let buffered = ""
  let sent = 1
  let ended = 0
  for (;;) {
    const { done, value } = await reader.read()
    if (done) break
    buffered += decoder.decode(value, { stream: true })
    for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
      const line = buffered.slice(0, end)
      buffered = buffered.slice(end + 1)
      if (line.trim() === "") continue
      const event = JSON.parse(line) as Record<string, unknown>
      events.push(event)
      for (const wake of eventWaiters.splice(0)) wake()
      if (event["type"] !== "result") continue
      ended += 1
      options.onResult?.(ended)
      const next = options.prompts[sent]
      sent += 1
      if (next === undefined) {
        if (ended >= (options.runs ?? options.prompts.length)) {
          if (options.expectNotice === true) {
            await until("the architect notice after the final native completion", () =>
              requests.some(({ path }) => path === "/v1/messages/publish"),
            )
          }
          child.stdin.end()
        }
        continue
      }
      await until(
        "the pane's ready report to the daemon stand-in (POST /legion/v1/claims/ready), which its legion MCP server sends once the claim boots",
        () => ready,
      )
      if (options.assignBeforeSeedCompletes !== true) {
        await until("the seed completion to read its own owed status before assigning work", () =>
          requests.some(({ path }) => path === "/legion/v1/claims/owed"),
        )
      }
      assigned = true
      assignedWork.resolve()
      prompt(next)
    }
  }
  await child.exited

  const debug = await debugLog(configDir)
  const paneLog = (await readFile(paneLogFile, "utf8").catch(() => "")).split("\n").filter(Boolean)
  const record = await readFile(legionSessionStateFile(configDir, SESSION), "utf8")
    .then((text): unknown => JSON.parse(text))
    .catch(() => undefined)
  return {
    events,
    turns: requests.filter(
      (request) =>
        request.path === "/v1/messages" &&
        (options.subagent === undefined ||
          !JSON.stringify(
            (Array.isArray(request.body["messages"]) ? request.body["messages"] : [])[0] ?? null,
          ).includes(options.subagent.marker)),
    ),
    daemonPaths: requests
      .map(({ path }) => path)
      .filter((path) => path.startsWith("/legion/") || path === "/healthz"),
    published: requests.filter(({ path }) => path === "/v1/messages/publish"),
    hooks: hookRuns(debug),
    mcpHookCalls: debug.split("\n").flatMap((line) => {
      const match = /Hooks: mcp_tool calling (\S+) with \d+ arg\(s\)$/.exec(line)
      return match === null ? [] : [match[1] ?? ""]
    }),
    ...settleLines(paneLog),
    activity: requests
      .filter((request) => request.path === "/legion/v1/claims/activity")
      .map((request) => {
        const activity = request.body["activity"] as
          | { backgroundWork?: { running?: boolean; kinds?: string[] } }
          | undefined
        return {
          running: activity?.backgroundWork?.running === true,
          kinds: activity?.backgroundWork?.kinds ?? [],
        }
      }),
    record,
    debug,
  }
}

export function userText(request: Request): string {
  const messages = Array.isArray(request.body["messages"]) ? request.body["messages"] : []
  return JSON.stringify(
    messages.filter(
      (message: unknown) =>
        typeof message === "object" &&
        message !== null &&
        "role" in message &&
        message.role === "user",
    ),
  )
}
