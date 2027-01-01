import { afterAll, afterEach, beforeEach, expect, test } from "bun:test"
import { cp, mkdir, mkdtemp, readdir, readFile, realpath, rm, writeFile } from "node:fs/promises"
import { tmpdir } from "node:os"
import { join, resolve } from "node:path"
import { consumerDelivery } from "@legion/envoy-client/test/subscribe-answer"
import { owedReminder } from "@legion/pi-shared/phase-stall"
import { type RoleSkillRow as Role, roleSkills, SKILL_SOURCES } from "@legion/pi-shared/role-skills"
import { bunModuleRoot } from "@legion/test-fixtures/bun-module-root"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import { settled, until } from "@legion/test-fixtures/wait"
import { phaseStallFile } from "../src/legion-phase-hook"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { shellQuote } from "./channel-session-harness"
import { FakeNatsServer } from "./fake-nats-server"

type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> }

interface Request {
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

const claude = process.env["LEGION_TEST_CLAUDE"]
const skipped = claude === undefined && process.env["GITHUB_ACTIONS"] !== "true"

const SESSION = "6f1c2d3e-4a5b-4c6d-8e7f-9a0b1c2d3e4f"

const ISSUE = "LEGION-208"
const CLAIM_TOKEN = `legion-legion-${ISSUE.toLowerCase()}-implementer`
const WORK = `the implementing phase of ${ISSUE}`
const REMINDER = owedReminder(WORK)
const REGISTRATION_SECRET = fixtureSecret("reg")
const BOOT_TOKEN = fixtureSecret("boot")

const PACKAGE = resolve(import.meta.dir, "..")

let pluginScratch: string | undefined
let pluginCopy: string | undefined
let pluginBuild: Promise<string> | undefined

function builtPlugin(): Promise<string> {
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

afterAll(async () => {
  for (const directory of [pluginScratch, pluginCopy]) {
    if (directory !== undefined) await rm(directory, { recursive: true, force: true })
  }
}, 150_000)

const QUIET_LIMITS: Record<string, string> = {
  LEGION_STALL_REMINDER_MS: "600000",
  LEGION_STALL_RESUME_MS: "600000",
  LEGION_STALL_ARCHITECT_AFTER: "9",
}

const cleanup: (() => Promise<void>)[] = []
afterEach(async () => {
  for (const step of cleanup.splice(0).reverse()) await step()
}, 150_000)

const ROW_TIMEOUT_MS = 180_000
beforeEach(() => useRowGuard(ROW_TIMEOUT_MS))

function backgroundCommand() {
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
  readonly hooks: readonly HookRun[]
  readonly mcpHookCalls: readonly string[]
  readonly stopHookActive: readonly string[]
  readonly backgroundWork: readonly boolean[]
  readonly activity: readonly { readonly running: boolean; readonly kinds: readonly string[] }[]
  readonly record: unknown
  readonly debug: string
  readonly workspace: string
}

async function runWorker(options: {
  readonly binary: string
  readonly prompts: readonly string[]
  readonly replies: readonly (readonly Block[])[]
  readonly runs?: number
  readonly onResult?: (ended: number) => void
  readonly role?: Role
  readonly prepare?: (workspace: string) => Promise<void>
  readonly holdReply?: {
    readonly reply: number
    readonly until: (events: readonly Record<string, unknown>[]) => boolean
    readonly onHold?: () => void
  }
  readonly subagent?: {
    readonly marker: string
    readonly blocks: readonly Block[]
    readonly after: Promise<void>
  }
  readonly env?: Readonly<Record<string, string>>
  // Load the Lattice save hook's plugin, as the daemon does for a Lattice pod alone.
  readonly lattice?: boolean
}): Promise<WorkerRun> {
  const plugin = await builtPlugin()
  const root = await mkdtemp(join(tmpdir(), "claude-envoy-phase-hook-"))
  cleanup.push(() => rm(root, { recursive: true, force: true }))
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
  const held = new Set<string>()
  const events: Record<string, unknown>[] = []
  const eventWaiters: (() => void)[] = []
  let assigned = false
  const { requests, base } = serveStandin(async (url, body) => {
    if (url.pathname === "/v1/messages") {
      const messages = Array.isArray(body["messages"]) ? body["messages"] : []
      const subagent = options.subagent
      if (subagent !== undefined && JSON.stringify(messages[0] ?? null).includes(subagent.marker)) {
        held.add("the subagent's reply")
        await settled("the worker's request that lets the subagent's reply go", subagent.after)
        held.delete("the subagent's reply")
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
      const hold = options.holdReply
      if (hold !== undefined && hold.reply === index) {
        held.add("the worker's reply")
        hold.onHold?.()
        while (!hold.until(events)) {
          const next = Promise.withResolvers<void>()
          eventWaiters.push(next.resolve)
          await next.promise
        }
        held.delete("the worker's reply")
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
      return Response.json(assigned ? { owes: true, work: WORK } : { owes: false, work: "" })
    }
    if (url.pathname === "/legion/v1/claims/activity") return new Response(null, { status: 204 })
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
          env: { CLAUDE_PLUGIN_DATA: join(configDir, "envoy-plugin-data") },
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
      ...(options.lattice === true ? ["--plugin-dir", join(plugin, "legion", "lattice")] : []),
      "--session-id",
      SESSION,
      "--debug",
    ],
    {
      cwd: workspace,
      env: {
        PATH: process.env["PATH"] ?? "",
        HOME: root,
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
        ...QUIET_LIMITS,
        ...options.env,
      },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  cleanup.push(async () => {
    child.kill()
    await settled("the worker to exit on SIGTERM", child.exited).catch(() => child.kill("SIGKILL"))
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
  const runs = options.runs ?? options.prompts.length
  const progress = (): string => {
    const last = events
      .slice(-12)
      .map(({ type, subtype }) => [type, subtype].filter(Boolean).join("/"))
    return [
      `the worker had written ${events.length} events, ${ended} of ${runs} results among them`,
      ...(last.length === 0 ? [] : [`its last events: ${last.join(", ")}`]),
      `it had asked the stand-in for ${answered} replies, of ${options.replies.length} scripted`,
      ...(held.size === 0 ? [] : [`the stand-in was holding back ${[...held].join(" and ")}`]),
    ].join("; ")
  }
  for (;;) {
    const { done, value } = await settled("the worker's next stdout", reader.read()).catch(
      (error: Error) => {
        throw new Error(`${error.message}; ${progress()}`, { cause: error })
      },
    )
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
        if (ended >= runs) child.stdin.end()
        continue
      }
      await until(
        "the pane's ready report to the daemon stand-in (POST /legion/v1/claims/ready), which its legion MCP server sends once the claim boots",
        () => ready,
      )
      assigned = true
      prompt(next)
    }
  }
  await settled("the worker to exit after its stdin closed", child.exited)

  const debug = await debugLog(configDir)
  const paneLog = (await readFile(paneLogFile, "utf8").catch(() => "")).split("\n").filter(Boolean)
  const record = await readFile(phaseStallFile(configDir, SESSION), "utf8")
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
    workspace,
  }
}

function userText(request: Request): string {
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

function syntheticMessages(run: WorkerRun): string[] {
  return run.events.flatMap((event) => {
    if (event["type"] !== "user" || event["isSynthetic"] !== true) return []
    const message = event["message"] as { content?: unknown }
    const content = Array.isArray(message.content) ? message.content : []
    return content.flatMap((block: unknown) =>
      typeof block === "object" && block !== null && "text" in block ? [String(block.text)] : [],
    )
  })
}

test.skipIf(skipped)(
  "the generated hook entries arm on the real binary: a Stop answered with a block carries the reminder into one more turn of the same session",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        [{ type: "text", text: "Still going." }],
      ],
    })

    expect(run.debug).toContain(
      `Read hooks.json for plugin legion (enabled=true): ${join(await builtPlugin(), "legion", "roles", "implementer", "legion", "hooks", "hooks.json")}`,
    )
    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "Stop",
    ])

    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(run.hooks.length)
    const init = run.events.find((event) => event["subtype"] === "init")
    expect(init).toBeDefined()
    expect(init?.["mcp_servers"]).toEqual([
      { name: "legion", status: "connected", source: "dynamic" },
    ])
    expect(init?.["tools"]).toContain("mcp__legion__legion_phase_hook")

    expect(run.hooks.at(-2)?.answer).toEqual({ decision: "block", reason: REMINDER })
    expect(syntheticMessages(run)).toEqual([`Stop hook feedback:\n${REMINDER}`])
    expect(run.turns).toHaveLength(3)
    expect(userText(run.turns[2] as Request)).toContain(REMINDER)
    expect(run.stopHookActive.slice(-2)).toEqual(["false", "true"])
    expect(run.hooks.at(-1)?.answer).toEqual({})

    expect(run.hooks.filter(({ event }) => event === "PostToolUse")).toEqual([])
    expect(run.record).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "Still going.",
    })

    expect(run.daemonPaths).toContain("/legion/v1/claims/owed")
    expect(run.daemonPaths).not.toContain("/legion/v1/state")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "PostToolUse fires for the model's own tool call and for no call the hook itself makes",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      replies: [
        [{ type: "text", text: "Seeded." }],
        [{ type: "text", text: "I have started." }],
        [{ type: "tool_use", name: "Bash", input: { command: "echo working" } }],
        [{ type: "text", text: "Done for now." }],
      ],
    })

    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "PostToolUse",
      "Stop",
    ])
    expect(
      run.hooks.filter(({ event }) => event === "PostToolUse").map(({ matcher }) => matcher),
    ).toEqual(["PostToolUse:Bash"])
    expect([...new Set(run.mcpHookCalls)]).toEqual(["legion/legion_phase_hook"])
    expect(run.mcpHookCalls).toHaveLength(6)
    expect(run.record).toEqual({
      state: "active",
      count: 0,
      reported: false,
      lastMessage: "Done for now.",
    })
    expect(run.stopHookActive.slice(-2)).toEqual(["false", "true"])
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "a turn that ends with a background task running earns no reminder, and the task's result starts the next turn, which is reminded",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const background = backgroundCommand()
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session.", `Implement ${ISSUE}.`],
      runs: 3,
      onResult: (ended) => {
        if (ended === 2) background.finish()
      },
      replies: [
        [{ type: "text", text: "Seeded." }],
        [background.tool],
        [{ type: "text", text: "I started the build; I will be woken when it is done." }],
        [{ type: "text", text: "The build is done." }],
        [{ type: "text", text: "I will complete the step." }],
      ],
    })

    expect(run.hooks.map(({ event }) => event)).toEqual([
      "UserPromptSubmit",
      "Stop",
      "UserPromptSubmit",
      "PostToolUse",
      "Stop",
      "UserPromptSubmit",
      "Stop",
      "Stop",
    ])
    expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
    expect(run.hooks.map(({ answer }) => answer)).toEqual([
      {},
      {},
      {},
      {},
      {},
      {},
      { decision: "block", reason: REMINDER },
      {},
    ])
    expect(syntheticMessages(run)).toEqual([`Stop hook feedback:\n${REMINDER}`])
    expect(run.stopHookActive.slice(-3)).toEqual(["false", "false", "true"])
    expect(run.turns).toHaveLength(5)
    const notification = run.events.find(
      (event) => event["type"] === "system" && event["subtype"] === "task_notification",
    )
    const taskId = notification?.["task_id"]
    const output = notification?.["output_file"]
    if (typeof taskId !== "string" || typeof output !== "string") {
      throw new Error("the background completion did not name its task and output file")
    }
    expect(notification?.["status"]).toBe("completed")
    expect(userText(run.turns[3] as Request)).toContain(`<task-id>${taskId}</task-id>`)
    expect((await readFile(output, "utf8")).split("\n")[0]).toBe("background-done")
    expect(userText(run.turns[4] as Request)).toContain(REMINDER)
    expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(3)
    expect(run.record).toEqual({
      state: "active",
      count: 1,
      reported: false,
      lastMessage: "I will complete the step.",
    })
  },
  ROW_TIMEOUT_MS,
)

const resultQueued = (events: readonly Record<string, unknown>[]): boolean =>
  events.some((event) => event["type"] === "system" && event["subtype"] === "task_notification")

for (const kind of ["a background subagent", "a backgrounded command"]) {
  test.skipIf(skipped)(
    `${kind} that finished inside its turn is reported as background work until its result starts the next turn`,
    async () => {
      if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
      const background = kind === "a backgrounded command" ? backgroundCommand() : undefined
      const turnHeld = Promise.withResolvers<void>()
      const run = await runWorker({
        binary: claude,
        prompts: ["Seed the session.", `Implement ${ISSUE}.`],
        runs: 3,
        replies: [
          [{ type: "text", text: "Seeded." }],
          [
            background?.tool ?? {
              type: "tool_use",
              name: "Agent",
              input: {
                subagent_type: "general-purpose",
                description: "Scratch check",
                prompt: "SUBAGENT-SCRATCH: run the scratch check.",
              },
            },
          ],
          [{ type: "text", text: "I will be woken when the task is done." }],
          [{ type: "text", text: "The task is done." }],
          [{ type: "text", text: "I will complete the step." }],
        ],
        holdReply: {
          reply: 2,
          until: resultQueued,
          onHold: background?.finish ?? turnHeld.resolve,
        },
        subagent: {
          marker: "SUBAGENT-SCRATCH",
          blocks: [{ type: "text", text: "The scratch check printed nothing." }],
          after: turnHeld.promise,
        },
      })

      expect(run.backgroundWork.slice(-3)).toEqual([true, false, false])
      expect(run.activity.slice(-3)).toEqual([
        { running: true, kinds: ["claude-background-task"] },
        { running: false, kinds: [] },
        { running: false, kinds: [] },
      ])
      expect(run.turns).toHaveLength(5)
      expect(userText(run.turns[3] as Request)).toContain("task-notification")
      expect(userText(run.turns[4] as Request)).toContain(REMINDER)
      expect(run.events.filter((event) => event["subtype"] === "init")).toHaveLength(3)
      expect(
        run.hooks
          .filter(({ event }) => event === "Stop")
          .map(({ answer }) => answer)
          .slice(-3),
      ).toEqual([{}, { decision: "block", reason: REMINDER }, {}])
    },
    180_000,
  )
}

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "each role loads its own generated plugins: the skills of its row under each source's own plugin name, and no question tool",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const prefixes = SKILL_SOURCES.map((source) => `${source}:`)
    const offered = async (role: Role) => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [[{ type: "text", text: "Seeded." }]],
      })
      const init = run.events.find((event) => event["subtype"] === "init")
      const first = run.turns[0]
      if (init === undefined || first === undefined) {
        throw new Error(`the ${role} run wrote no init event or sent no model request`)
      }
      const tools = Array.isArray(first.body["tools"]) ? first.body["tools"] : []
      const skills = (Array.isArray(init["skills"]) ? init["skills"] : []).map(String)
      const row = skills.filter((name) => prefixes.some((prefix) => name.startsWith(prefix)))
      return {
        row: row.sort(),
        others: skills.filter((name) => !row.includes(name)).sort(),
        initTools: (Array.isArray(init["tools"]) ? init["tools"] : []).map(String),
        requestTools: tools.map((tool: unknown) =>
          typeof tool === "object" && tool !== null && "name" in tool ? String(tool.name) : "",
        ),
        request: JSON.stringify(first.body),
      }
    }

    const architect = await offered("architect")
    const tester = await offered("tester")
    const planner = await offered("planner")
    for (const [role, seen] of [
      ["architect", architect],
      ["tester", tester],
      ["planner", planner],
    ] as const) {
      const expected = SKILL_SOURCES.flatMap((source) =>
        roleSkills(role)[source].map((name) => `${source}:${name}`),
      )
      expect(seen.row, role).toEqual(expected.sort())
      expect(seen.others, role).not.toContain("claude-envoy:sdd")
      expect(seen.initTools, role).not.toContain("AskUserQuestion")
      expect(seen.requestTools, role).not.toContain("AskUserQuestion")
    }
    expect(architect.row).toContain("superpowers:writing-plans")
    expect(architect.request).toContain("superpowers:brainstorming")
    expect(tester.request).not.toContain("superpowers:brainstorming")
    expect(tester.others).toEqual(architect.others)
    expect(planner.others).toEqual(architect.others)
    expect(tester.others).toContain("claude-envoy:dispatch-first")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "a role loads a community skill by its package's plugin name, and a skill's script runs its sibling skill's script by its path",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const plugin = await builtPlugin()
    const own = join(plugin, "legion", "roles", "implementer", "superpowers", "skills")
    const taskStart = join(own, "executing-plans", "scripts", "task-start")
    let head = ""
    const run = await runWorker({
      binary: claude,
      prompts: ["Seed the session."],
      prepare: async (workspace) => {
        const env = { PATH: process.env["PATH"] ?? "", HOME: workspace, GIT_CONFIG_NOSYSTEM: "1" }
        const git = (...args: string[]) => {
          const identity = ["-c", "user.name=t", "-c", "user.email=t@example.com"]
          const ran = Bun.spawnSync(["git", ...identity, ...args], { cwd: workspace, env })
          if (ran.exitCode !== 0) {
            throw new Error(
              `git ${args.join(" ")} exited ${ran.exitCode}: ${ran.stderr.toString()}`,
            )
          }
          return ran.stdout.toString().trim()
        }
        await writeFile(
          join(workspace, "plan.md"),
          "# Plan\n\n### Task 1: Say hello\n\nRun `true`.\n",
        )
        git("init", "-q")
        git("add", "plan.md")
        git("commit", "-q", "-m", "plan")
        head = git("rev-parse", "HEAD")
      },
      replies: [
        [
          {
            type: "tool_use",
            name: "Skill",
            input: { skill: "superpowers:test-driven-development" },
          },
        ],
        [{ type: "tool_use", name: "Skill", input: { skill: "superpowers:brainstorming" } }],
        [{ type: "tool_use", name: "Bash", input: { command: `${taskStart} plan.md 1` } }],
        [{ type: "text", text: "Ran the task brief." }],
      ],
    })

    expect(run.turns).toHaveLength(4)
    const [, loaded = "", refused = "", ran = ""] = run.turns.map(userText)
    expect(loaded).toContain(
      join("implementer", "superpowers", "skills", "test-driven-development"),
    )
    expect(refused).toContain('"is_error":true')
    expect(refused).not.toContain(join("superpowers", "skills", "brainstorming"))
    expect(ran).toContain("brief: ")
    expect(ran).toContain(`base: ${head}`)
    expect(ran).not.toContain("Permission denied")
  },
  ROW_TIMEOUT_MS,
)

test.skipIf(skipped)(
  "the tester's row loads ce-dogfood and the implementer's row refuses it",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const asks = async (role: Role): Promise<string> => {
      const run = await runWorker({
        binary: claude,
        role,
        prompts: ["Seed the session."],
        replies: [
          [
            {
              type: "tool_use",
              name: "Skill",
              input: { skill: "compound-engineering:ce-dogfood" },
            },
          ],
          [{ type: "text", text: "Done with the skill." }],
        ],
      })
      expect(run.turns, role).toHaveLength(2)
      const [, answered = ""] = run.turns.map(userText)
      return answered
    }

    const tester = await asks("tester")
    expect(tester).toContain(join("tester", "compound-engineering", "skills", "ce-dogfood"))
    expect(tester).not.toContain('"is_error":true')
    const implementer = await asks("implementer")
    expect(implementer).toContain('"is_error":true')
    expect(implementer).not.toContain(join("compound-engineering", "skills", "ce-dogfood"))
  },
  ROW_TIMEOUT_MS,
)

// A Lattice pod's launcher: it answers each save request on its Unix socket with one receipt.
const LATTICE = "https://lattice.example.test:8443"
const LATTICE_WORKSPACE = "/legion/workspaces/acme/widgets/demo-1"
const SAVE_RECEIPT = {
  workingCopy: "/legion/workspaces/acme/widgets/demo-1",
  state: "stored",
  reason: "saved for the tool",
  notCovered: ["/legion/scratch", "build/out"],
}
const SAVE_LINE =
  "Lattice save of /legion/workspaces/acme/widgets/demo-1: stored (saved for the tool). Not covered: /legion/scratch, build/out."
const WRITE_THEN_FAIL = "printf saved > written.txt; exit 3"

interface SaveRequest {
  readonly path: string
  readonly body: unknown
}

async function serveLauncher(): Promise<{
  readonly socket: string
  readonly saves: SaveRequest[]
}> {
  const prefix = "claude-envoy-lattice-"
  const root = socketRoot("the Lattice launcher's save socket", (base) =>
    socketPathRefusal(join(base, `${prefix}XXXXXX`, "save.sock")),
  )
  const directory = await mkdtemp(join(root, prefix))
  cleanup.push(() => rm(directory, { recursive: true, force: true }))
  const socket = join(directory, "save.sock")
  const saves: SaveRequest[] = []
  const server = Bun.serve({
    unix: socket,
    async fetch(request) {
      const text = await request.text()
      let body: unknown = text
      try {
        body = JSON.parse(text)
      } catch {}
      saves.push({ path: new URL(request.url).pathname, body })
      return Response.json(SAVE_RECEIPT)
    },
  })
  cleanup.push(async () => {
    await server.stop(true)
  })
  return { socket, saves }
}

// The model request that carries the result of the one tool call the stand-in asked for.
function resultTurn(run: WorkerRun): Request {
  const turn = run.turns.find((request) =>
    JSON.stringify(request.body["messages"] ?? []).includes('"tool_result"'),
  )
  if (turn === undefined) {
    throw new Error(`none of the ${run.turns.length} model requests carried a tool result`)
  }
  return turn
}

// The receipt check: the next model request has the launcher's receipt in it.
const carriesSave = (request: Request): boolean => JSON.stringify(request.body).includes(SAVE_LINE)

// The events on which a hook gave the receipt, as Claude Code's debug log names them.
const savedEvents = (run: WorkerRun): string[] =>
  run.hooks
    .filter(({ answer }) => JSON.stringify(answer).includes(SAVE_LINE))
    .map(({ event }) => event)

// A Lattice pod's role loads the Lattice save hook's plugin, legion/lattice, as the daemon adds it
// (claudelaunch.LatticePluginDir); a pod with no Lattice workspace does not.
async function writeThenFail(
  env: Readonly<Record<string, string>>,
  lattice: boolean,
): Promise<WorkerRun> {
  if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
  return runWorker({
    binary: claude,
    prompts: ["Write the file."],
    replies: [
      [
        {
          type: "tool_use",
          name: "Bash",
          input: { command: WRITE_THEN_FAIL, description: "Write a file, then fail" },
        },
      ],
      [{ type: "text", text: "The command wrote the file and failed." }],
    ],
    env,
    lattice,
  })
}

test.skipIf(skipped)(
  "in a Lattice pod, a Bash call that writes and then fails gives the next model request the launcher's save receipt",
  async () => {
    const launcher = await serveLauncher()
    const run = await writeThenFail(
      {
        LEGION_LATTICE_SERVER: LATTICE,
        LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
        LEGION_LATTICE_SAVE_SOCKET: launcher.socket,
      },
      true,
    )

    expect(await readFile(join(run.workspace, "written.txt"), "utf8")).toBe("saved")
    expect(carriesSave(resultTurn(run))).toBe(true)
    expect(savedEvents(run)).toEqual(["PostToolUseFailure"])
    expect(launcher.saves).toHaveLength(1)
    const [save] = launcher.saves
    expect(save?.path).toBe("/save")
    const cwd = (save?.body as { cwd?: unknown } | undefined)?.cwd
    expect([run.workspace, await realpath(run.workspace)]).toContain(String(cwd))
  },
)

test.skipIf(skipped)(
  "in a Lattice pod, a Read sends no save request and the next model request has no receipt",
  async () => {
    if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
    const launcher = await serveLauncher()
    const input: Record<string, unknown> = {}
    const run = await runWorker({
      binary: claude,
      prompts: ["Read the notes."],
      prepare: async (workspace) => {
        input["file_path"] = join(workspace, "notes.txt")
        await writeFile(join(workspace, "notes.txt"), "the notes of the task\n")
      },
      replies: [
        [{ type: "tool_use", name: "Read", input }],
        [{ type: "text", text: "I have read the notes." }],
      ],
      env: {
        LEGION_LATTICE_SERVER: LATTICE,
        LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
        LEGION_LATTICE_SAVE_SOCKET: launcher.socket,
      },
      lattice: true,
    })

    const next = resultTurn(run)
    expect(JSON.stringify(next.body)).toContain("the notes of the task")
    expect(JSON.stringify(next.body)).not.toContain("Lattice save")
    expect(savedEvents(run)).toEqual([])
    expect(launcher.saves).toEqual([])
  },
)

// The control: the same Bash call with the Lattice plugin loaded and the hook's own guard off (no
// LEGION_LATTICE_SERVER). The tool writes, the launcher gets nothing, and the receipt check fails.
test.skipIf(skipped)(
  "the control: with no Lattice server the same Bash call sends no save request and the receipt check fails",
  async () => {
    const launcher = await serveLauncher()
    const run = await writeThenFail({ LEGION_LATTICE_SAVE_SOCKET: launcher.socket }, true)

    expect(await readFile(join(run.workspace, "written.txt"), "utf8")).toBe("saved")
    expect(carriesSave(resultTurn(run))).toBe(false)
    expect(savedEvents(run)).toEqual([])
    expect(launcher.saves).toEqual([])
  },
)

// A pod whose workspace uses no Lattice loads no Lattice plugin, so no save hook process starts,
// even where the pod's environment names a Lattice server and a save socket. With both set, a save
// hook that starts always asks the launcher and always answers with a `Lattice save` line, so an
// empty launcher record and no such answer show that none started. Other plugins' hooks still run
// on PostToolUseFailure (the role's Legion hooks), so the check reads the answers, not the events.
test.skipIf(skipped)(
  "with Lattice off the role loads no save hook: a Bash call sends no save request even with both Lattice variables set",
  async () => {
    const launcher = await serveLauncher()
    const run = await writeThenFail(
      {
        LEGION_LATTICE_SERVER: LATTICE,
        LEGION_LATTICE_WORKSPACE: LATTICE_WORKSPACE,
        LEGION_LATTICE_SAVE_SOCKET: launcher.socket,
      },
      false,
    )

    expect(await readFile(join(run.workspace, "written.txt"), "utf8")).toBe("saved")
    expect(launcher.saves).toEqual([])
    expect(
      run.hooks.filter(({ answer }) => JSON.stringify(answer).includes("Lattice save")),
    ).toEqual([])
    expect(carriesSave(resultTurn(run))).toBe(false)
  },
)
