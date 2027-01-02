import { afterAll, afterEach, beforeAll, describe, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdir, readFile, rm, writeFile } from "node:fs/promises"
import { dirname, join, relative } from "node:path"
import type { SessionAnswer } from "@legion/contracts"
import { messageFor } from "@legion/envoy-client/errors"
import type { PersonRowAttribution } from "@legion/envoy-client/host/records"
import { renderSessionAnswers } from "@legion/envoy-client/session-answers"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { socketRoot } from "@legion/test-fixtures/socket-root"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import { resolveModSocketPath } from "../hooks/mod-protocol"
import { awaitsRow } from "../src/claude-host-records"
import { claudeHostRecordsFile } from "../src/claude-session"
import { MOD_POLL_HOLD_VARIABLE } from "../src/mod-link"
import { readRecordedTakes } from "../src/recorded-takes"
import { COMMAND_WAITING_VARIABLE } from "../src/user-turn-router"
import { printToExit } from "./claude-print"
import { processesOf } from "./directory-processes"
import { modSocketScratch } from "./mod-socket-scratch"
import { buildPlugin } from "./plugin-build"
import {
  exerciseRealTakeRetention,
  expectReference,
  HELD_ROLE,
  heldRelay,
  ISSUE,
  messageItem,
  newestReference,
  pathPresent,
  personMessage,
  preservedItems,
  providerTexts,
  type ReferenceRoutes,
  recordedReferenceScenario,
  recordReferenceEvidence,
  referenceNats,
  referenceRoutes,
} from "./real-answers-harness"
import { collected } from "./row-deadline"

const claude = process.env["LEGION_TEST_CLAUDE"]
function legionBridge(): string | undefined {
  const path = process.env["LEGION_TEST_LEGION"]
  if (path === undefined) return undefined
  const executable = Bun.which(path)
  if (executable === null) {
    throw new Error(`LEGION_TEST_LEGION names ${path}, which resolves to no executable`)
  }
  return executable
}
const bridgeBinary = legionBridge()
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = claude === undefined && !onActions
const binary = (): string => {
  if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
  return claude
}

const releasedPlugin = process.env["LEGION_TEST_CLAUDE_PLUGIN_DIR"]
const plugin = temporaryDirectory("claude-reference-plugin")
const cleanup: (() => Promise<void>)[] = []
const cleanupFailures: unknown[] = []
const skippedCleanupFailures: unknown[] = []
afterEach(async () => {
  skippedCleanupFailures.push(...cleanupFailures.splice(0))
  const failures: unknown[] = []
  for (const step of cleanup.splice(0).reverse()) {
    try {
      await step()
    } catch (error) {
      failures.push(error)
    }
  }
  if (failures.length === 1) cleanupFailures.push(failures[0])
  if (failures.length > 1) {
    cleanupFailures.push(
      new AggregateError(failures, `${failures.length} of the row's releases failed`),
    )
  }
}, 150_000)
const ROOT_PREFIX = "claude-reference"
const makeRoot = temporaryDirectories(ROOT_PREFIX, {
  root: socketRoot(
    "answers-claude.test.ts's mod sockets",
    (root) =>
      resolveModSocketPath("scratch", {
        CLAUDE_CONFIG_DIR: join(root, `${ROOT_PREFIX}-XXXXXX`, "claude"),
      }).refusal,
  ),
})
afterEach(() => {
  const failures = cleanupFailures.splice(0)
  if (failures.length > 0) throw failures[0]
})
afterAll(() => {
  const lost = [...skippedCleanupFailures.splice(0), ...cleanupFailures.splice(0)]
  if (lost.length > 0) {
    throw new AggregateError(lost, "release failures whose report a failed afterEach skipped")
  }
})
beforeAll(() => {
  if (skipped || releasedPlugin !== undefined) return
  buildPlugin(plugin)
}, 150_000)
const WAIT_MS = 60_000
const ASSIGNMENT = "SUBAGENT-ASSIGNMENT: report that you are done."
const SUBAGENT_PROMPT = "Run a subagent."
const DISPATCH_TOKEN = fixtureSecret("dsp")

type Block =
  | { readonly type: "text"; readonly text: string }
  | { readonly type: "tool_use"; readonly name: string; readonly input: Record<string, unknown> }

function messageStream(blocks: readonly Block[], id: string): string {
  const events: Record<string, unknown>[] = [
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
  ]
  blocks.forEach((block, index) => {
    if (block.type === "text") {
      events.push(
        { type: "content_block_start", index, content_block: { type: "text", text: "" } },
        { type: "content_block_delta", index, delta: { type: "text_delta", text: block.text } },
      )
    } else {
      const toolUse = { type: "tool_use", id: `toolu_${id}_${index}`, name: block.name, input: {} }
      events.push(
        { type: "content_block_start", index, content_block: toolUse },
        {
          type: "content_block_delta",
          index,
          delta: { type: "input_json_delta", partial_json: JSON.stringify(block.input) },
        },
      )
    }
    events.push({ type: "content_block_stop", index })
  })
  const stopReason = blocks.some((block) => block.type === "tool_use") ? "tool_use" : "end_turn"
  events.push(
    {
      type: "message_delta",
      delta: { stop_reason: stopReason, stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  )
  return events
    .map((event) => `event: ${String(event["type"])}\ndata: ${JSON.stringify(event)}\n\n`)
    .join("")
}

interface Seen {
  readonly index: number
  readonly path: string
  readonly body: Record<string, unknown>
}

function answer(id: string, text: string, minutesAgo: number): SessionAnswer {
  return {
    kind: "answer",
    relation: "answered_your_ask",
    id,
    at: new Date(Date.now() - minutesAgo * 60_000).toISOString(),
    author: { kind: "user", id: "alice@example.com" },
    text,
    selected: ["The second way"],
    ask: { id, question: "Which way should the fix go?" },
    owner: { issue: { key: "LEGION-1", title: "The work" } },
    ref: `dispatch://LEGION-1/ask/${id}`,
    href: `/issues/LEGION-1#ask-${id}`,
  }
}

function rendered(items: readonly SessionAnswer[]): string {
  const { text } = renderSessionAnswers(items, { now: Date.now(), total: items.length })
  if (text === undefined) throw new Error("an empty list renders nothing")
  return text
}

function textsOf(request: Seen): string[] {
  const messages = Array.isArray(request.body["messages"]) ? request.body["messages"] : []
  return messages.flatMap((message: unknown): string[] => {
    if (typeof message !== "object" || message === null || !("content" in message)) return []
    const { content } = message
    if (typeof content === "string") return [content]
    return (Array.isArray(content) ? content : []).flatMap((block: unknown) =>
      typeof block === "object" &&
      block !== null &&
      "text" in block &&
      typeof block.text === "string"
        ? [block.text]
        : [],
    )
  })
}

function carries(request: Seen, text: string): boolean {
  return textsOf(request).some((each) => each.includes(text))
}

function isCompaction(request: Seen): boolean {
  return textsOf(request).some((text) => text.includes("Respond with TEXT ONLY"))
}

function isSubagent(request: Seen): boolean {
  return carries(request, ASSIGNMENT) && !carries(request, SUBAGENT_PROMPT)
}

function turnOf(seen: readonly Seen[], prompt: string): Seen {
  const turn = seen.find(
    (request) => !isCompaction(request) && textsOf(request).some((text) => text === prompt),
  )
  if (turn === undefined) {
    throw new Error(`no Messages request carries ${JSON.stringify(prompt)}: ${seen.length} seen`)
  }
  return turn
}

interface Standin {
  base: string
  readonly messages: Seen[]
  readonly answers: { readonly index: number; readonly path: string }[]
  list: readonly SessionAnswer[]
  onAgentCall: (() => void) | undefined
  reference: ReferenceRoutes | undefined
  respond: ((request: Seen) => readonly Block[] | Promise<readonly Block[]>) | undefined
}

function serveStandin(session: string): Standin {
  let served = 0
  const standin: Standin = {
    base: "",
    messages: [],
    answers: [],
    list: [],
    onAgentCall: undefined,
    reference: undefined,
    respond: undefined,
  }
  const reply = (request: Seen): readonly Block[] => {
    if (isCompaction(request)) {
      return [
        {
          type: "text",
          text: "<analysis>Short.</analysis>\n<summary>SUMMARY-OF-THE-TURNS</summary>",
        },
      ]
    }
    if (isSubagent(request)) return [{ type: "text", text: "Done." }]
    const agentCalled = JSON.stringify(request.body["messages"]).includes('"tool_use"')
    if (carries(request, SUBAGENT_PROMPT) && !agentCalled) {
      standin.onAgentCall?.()
      return [
        {
          type: "tool_use",
          name: "Agent",
          input: {
            description: "Report done",
            prompt: ASSIGNMENT,
            subagent_type: "general-purpose",
          },
        },
      ]
    }
    return [{ type: "text", text: "Noted." }]
  }
  const server = Bun.serve({
    port: 0,
    hostname: loopbackHost(),
    async fetch(request) {
      const index = served++
      const url = new URL(request.url)
      if (url.pathname === "/v1/messages") {
        const { body, refusal } = await readStandinBody(request)
        if (refusal !== undefined) return refusal
        const seen: Seen = {
          index,
          path: url.pathname,
          body,
        }
        standin.messages.push(seen)
        recordReferenceEvidence("claude", { kind: "provider-request", ...seen })
        const blocks = await (standin.respond?.(seen) ?? reply(seen))
        if (seen.body["stream"] !== true) {
          return Response.json({
            id: `msg_${index}`,
            type: "message",
            role: "assistant",
            model: seen.body["model"],
            content: blocks,
            stop_reason: "end_turn",
            stop_sequence: null,
            usage: { input_tokens: 5, output_tokens: 1 },
          })
        }
        return new Response(messageStream(blocks, `msg_${index}`), {
          headers: { "content-type": "text/event-stream" },
        })
      }
      if (standin.reference !== undefined) return standin.reference.respond(request)
      if (url.pathname.endsWith("/answers")) {
        standin.answers.push({ index, path: url.pathname })
        const items = url.pathname === `/api/v1/agents/${session}/answers` ? standin.list : []
        return Response.json({
          session_id: session,
          since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
          total: items.length,
          items,
        })
      }
      if (url.pathname === "/api/v1/asks/open") {
        return Response.json({
          session_id: session,
          as_of: new Date().toISOString(),
          opened_since: false,
          count: 0,
          waiting_on_human: 0,
          waiting_on_agent: 0,
          asks: [],
        })
      }
      return new Response("not found", { status: 404 })
    },
  })
  cleanup.push(async () => {
    await server.stop(true)
  })
  standin.base = server.url.origin
  return standin
}

interface ClaudeSetup {
  readonly session: string
  readonly standin: Standin
  readonly work: string
  readonly env: Record<string, string>
  readonly root: string
  readonly pluginData: string
}

async function setUp(): Promise<ClaudeSetup> {
  const root = makeRoot()
  const [home, config, work, state] = ["home", "claude", "work", "state"].map((name) =>
    join(root, name),
  )
  for (const directory of [home, config, work, state])
    await mkdir(directory as string, { recursive: true })
  const session = randomUUID()
  const standin = serveStandin(session)
  return {
    session,
    standin,
    root,
    pluginData: join(config as string, "plugins", "data", "claude-envoy-inline"),
    work: work as string,
    env: {
      PATH: process.env["PATH"] ?? "",
      HOME: home as string,
      CLAUDE_CONFIG_DIR: config as string,
      ANTHROPIC_BASE_URL: standin.base,
      ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
      CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
      DISPATCH_URL: standin.base,
      DISPATCH_TOKEN,
      DISPATCH_STATE_DIR: state as string,
      BUN_RUNTIME_TRANSPILER_CACHE_PATH: "0",
    },
  }
}

const CLAUDE_FLAGS = [
  "--plugin-dir",
  releasedPlugin ?? plugin,
  "--permission-mode",
  "bypassPermissions",
]

function print(
  setup: { readonly work: string; readonly env: Record<string, string> },
  args: readonly string[],
): Promise<void> {
  return printToExit([binary(), ...CLAUDE_FLAGS], setup, args)
}

function streamSession(
  setup: { readonly work: string; readonly env: Record<string, string> },
  args: readonly string[],
  bridge = false,
  loadsFirst: readonly string[] = [],
): {
  readonly turn: (text: string) => Promise<void>
  readonly end: () => Promise<void>
  readonly idle: () => Promise<void>
  readonly resultCount: () => number
  readonly completedAfter: (before: number) => Promise<void>
  readonly control: (subtype: string, args: Readonly<Record<string, string>>) => Promise<void>
} {
  const bridgeArgv: string[] = []
  if (bridge) {
    if (bridgeBinary === undefined)
      throw new Error(
        "a bridge run requires LEGION_TEST_LEGION to name a legion built from this checkout",
      )
    bridgeArgv.push(bridgeBinary, "claude-bridge", "--")
  }
  const run = Bun.spawn(
    [
      ...bridgeArgv,
      binary(),
      ...loadsFirst,
      ...CLAUDE_FLAGS,
      "-p",
      "--input-format",
      "stream-json",
      "--output-format",
      "stream-json",
      "--verbose",
      "--replay-user-messages",
      ...args,
    ],
    {
      cwd: setup.work,
      env: { ...setup.env, ...(bridge ? { LEGION_ROLE: "tester", LEGION_ISSUE: "REF-1" } : {}) },
      stdin: "pipe",
      stdout: "pipe",
      stderr: "pipe",
    },
  )
  cleanup.push(async () => {
    run.kill()
    await run.exited
  })
  const lines: string[] = []
  const results: Record<string, unknown>[] = []
  const controlled = new Map<string, Record<string, unknown>>()
  const waiting = new Set<() => void>()
  let bridgeBusy = false
  const reading = (async () => {
    const decoder = new TextDecoder()
    let buffered = ""
    for await (const chunk of run.stdout) {
      buffered += decoder.decode(chunk, { stream: true })
      for (let end = buffered.indexOf("\n"); end >= 0; end = buffered.indexOf("\n")) {
        const line = buffered.slice(0, end)
        buffered = buffered.slice(end + 1)
        lines.push(line)
        let parsed: unknown
        try {
          parsed = JSON.parse(line)
        } catch {
          continue
        }
        if (typeof parsed === "object" && parsed !== null && "type" in parsed) {
          if (parsed.type === "agent_start") bridgeBusy = true
          if (parsed.type === "agent_end") bridgeBusy = false
          if (parsed.type === "control_response" && "response" in parsed) {
            const response = parsed.response as Record<string, unknown>
            controlled.set(String(response["request_id"]), response)
          }
          if (parsed.type === (bridge ? "prompt_result" : "result")) {
            results.push(parsed as Record<string, unknown>)
            for (const check of waiting) check()
          }
        }
      }
    }
  })()
  const stderr = collected(run.stderr)
  const output = () => `stdout:\n${lines.join("\n")}\nstderr: ${stderr.text()}`
  const idle = async () => {
    if (!bridge) throw new Error("idle reads the bridge's agent_start/agent_end frames")
    await until("the bridge's current turn to end", () => {
      if (run.exitCode !== null)
        throw new Error(`the bridge exited ${run.exitCode} before becoming idle`)
      return bridgeBusy ? undefined : true
    })
  }
  return {
    idle,
    resultCount: () => results.length,
    async completedAfter(before) {
      await until("Claude's result after the unsolicited Send turn", () =>
        results.length > before ? true : undefined,
      )
    },
    async control(subtype, args) {
      const id = randomUUID()
      const input = { type: "control_request", request_id: id, request: { subtype, ...args } }
      run.stdin.write(`${JSON.stringify(input)}\n`)
      run.stdin.flush()
      const response = await until(`Claude's answer to ${subtype}`, () => controlled.get(id))
      if (response["subtype"] !== "success") {
        throw new Error(`Claude refused ${subtype}: ${JSON.stringify(response)}`)
      }
    },
    async turn(text) {
      if (bridge) await idle()
      const id = randomUUID()
      const ownResult = () =>
        results.find((result) =>
          bridge
            ? result["id"] === id
            : result["user_message_uuid"] === id ||
              (Array.isArray(result["user_message_uuids"]) &&
                result["user_message_uuids"].includes(id)),
        )
      const input = bridge
        ? { type: "prompt", id, message: text }
        : { type: "user", uuid: id, message: { role: "user", content: [{ type: "text", text }] } }
      run.stdin.write(`${JSON.stringify(input)}\n`)
      run.stdin.flush()
      const done = new Promise<void>((settle) => {
        waiting.add(() => {
          if (ownResult() !== undefined) settle()
        })
      })
      let outcome: "done" | "exited"
      try {
        outcome = await settled(
          `Claude's turn for ${JSON.stringify(text)}`,
          Promise.race([
            done.then(() => "done" as const),
            run.exited.then(() => "exited" as const),
          ]),
        )
      } catch (error) {
        throw new Error(`${error instanceof Error ? error.message : String(error)}\n${output()}`, {
          cause: error,
        })
      }
      if (outcome !== "done" && ownResult() === undefined) {
        throw new Error(
          `claude ended no turn for ${JSON.stringify(text)} (${outcome})\n${output()}`,
        )
      }
      if (bridge ? ownResult()?.["error"] !== undefined : ownResult()?.["is_error"] !== false) {
        throw new Error(`the turn for ${JSON.stringify(text)} failed\n${output()}`)
      }
    },
    async end() {
      run.stdin.end()
      let exitCode: number
      let err: string
      try {
        exitCode = await settled("claude's exit after its input ended", run.exited)
        ;[, err] = await settled("claude stdout and stderr", Promise.all([reading, stderr.ended]))
      } catch (error) {
        throw new Error(`${error instanceof Error ? error.message : String(error)}\n${output()}`, {
          cause: error,
        })
      }
      if (
        bridge &&
        !bridgeBusy &&
        exitCode === 143 &&
        err.includes(
          "Claude Code is still running 3s after its input ended: sending SIGTERM to Claude Code",
        )
      )
        return
      if (exitCode !== 0) throw new Error(`claude exited ${exitCode}\n${output()}`)
    },
  }
}

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "startup: the first Messages request of `claude -p` carries the list",
  async () => {
    useRowGuard(WAIT_MS * 2)
    const setup = await setUp()
    const items = [answer("ask-1", "STARTUP-ANSWER: take the second way.", 5)]
    setup.standin.list = items

    await print(setup, ["--session-id", setup.session, "Turn one."])

    const turn = turnOf(setup.standin.messages, "Turn one.")
    expect(carries(turn, rendered(items))).toBe(true)
    expect(setup.standin.answers.map((read) => read.path)).toEqual([
      `/api/v1/agents/${setup.session}/answers`,
    ])
  },
  WAIT_MS * 2,
)

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "resume: `claude -p --resume <id>` carries the list as it reads at the resume",
  async () => {
    useRowGuard(WAIT_MS * 3)
    const setup = await setUp()
    const first = answer("ask-1", "FIRST-ANSWER: before the resume.", 30)
    setup.standin.list = [first]
    await print(setup, ["--session-id", setup.session, "Turn one."])

    const items = [answer("ask-2", "RESUME-ANSWER: written after turn one.", 1), first]
    setup.standin.list = items
    await print(setup, ["--resume", setup.session, "Turn two."])

    expect(carries(turnOf(setup.standin.messages, "Turn one."), "RESUME-ANSWER")).toBe(false)
    expect(carries(turnOf(setup.standin.messages, "Turn two."), rendered(items))).toBe(true)
  },
  WAIT_MS * 3,
)

// If this test fails because it is brittle, delete it.
test.skipIf(skipped)(
  "compaction: after `/compact` in stream-json, the next Messages request carries the list",
  async () => {
    useRowGuard(WAIT_MS * 4)
    const setup = await setUp()
    const first = answer("ask-1", "FIRST-ANSWER: before the compaction.", 30)
    setup.standin.list = [first]
    const session = streamSession(setup, ["--session-id", setup.session])
    await session.turn("Turn one.")

    const items = [answer("ask-3", "COMPACT-ANSWER: written before the compaction.", 1), first]
    setup.standin.list = items
    await session.turn("/compact")
    await session.turn("Turn two.")
    await session.end()

    expect(setup.standin.messages.some(isCompaction)).toBe(true)
    expect(carries(turnOf(setup.standin.messages, "Turn one."), "COMPACT-ANSWER")).toBe(false)
    const after = turnOf(setup.standin.messages, "Turn two.")
    expect(carries(after, "SUMMARY-OF-THE-TURNS")).toBe(true)
    expect(carries(after, rendered(items))).toBe(true)
  },
  WAIT_MS * 4,
)

test.skipIf(skipped)(
  "subagent: the subagent's first Messages request carries the list, read for the parent's session",
  async () => {
    useRowGuard(WAIT_MS * 2)
    const setup = await setUp()
    const first = answer("ask-1", "FIRST-ANSWER: before the subagent.", 30)
    setup.standin.list = [first]
    const items = [answer("ask-4", "SUBAGENT-ANSWER: written as the subagent starts.", 1), first]
    let switchedAt = -1
    setup.standin.onAgentCall = () => {
      switchedAt = setup.standin.answers.length
      setup.standin.list = items
    }

    await print(setup, ["--session-id", setup.session, SUBAGENT_PROMPT])

    const subagent = setup.standin.messages.find(isSubagent)
    if (subagent === undefined) throw new Error("the subagent sent no Messages request")
    expect(carries(subagent, rendered(items))).toBe(true)
    expect(
      setup.standin.messages
        .filter((request) => !isSubagent(request))
        .some((request) => carries(request, "SUBAGENT-ANSWER")),
    ).toBe(false)
    expect(switchedAt).toBeGreaterThan(0)
    const subagentReads = setup.standin.answers.slice(switchedAt)
    expect(subagentReads.map((read) => read.path)).toEqual([
      `/api/v1/agents/${setup.session}/answers`,
    ])
    expect(subagentReads[0]?.index ?? Number.POSITIVE_INFINITY).toBeLessThan(subagent.index)
  },
  WAIT_MS * 2,
)

interface RealClaudeSetup extends ClaudeSetup {
  readonly routes: ReferenceRoutes
}

describe("over NATS", () => {
  const natsUrl = referenceNats(skipped)

  async function realSetUp(): Promise<RealClaudeSetup> {
    const setup = await setUp()
    const routes = referenceRoutes(() => setup.session, setup.work, cleanup)
    setup.standin.reference = routes
    setup.env["ENVOY_URL"] = setup.standin.base
    setup.env["ENVOY_NATS_URL"] = natsUrl()
    setup.env[MOD_POLL_HOLD_VARIABLE] = "250"
    return { ...setup, routes }
  }

  async function deepConfigSetUp(): Promise<RealClaudeSetup> {
    const setup = await realSetUp()
    const home = await modSocketScratch("claude-home-", "HOME")
    cleanup.push(() => rm(home, { recursive: true, force: true }))
    const config = join(setup.root, "c".repeat(64))
    await mkdir(config, { recursive: true })
    setup.env["CLAUDE_CONFIG_DIR"] = config
    setup.env["HOME"] = home
    return { ...setup, pluginData: join(config, "plugins", "data", "claude-envoy-inline") }
  }

  async function transcriptOf(setup: ClaudeSetup): Promise<string> {
    return until("Claude's real transcript", async () => {
      for await (const file of new Bun.Glob("projects/**/*.jsonl").scan(
        setup.env["CLAUDE_CONFIG_DIR"],
      )) {
        if (file.endsWith(`/${setup.session}.jsonl`))
          return join(setup.env["CLAUDE_CONFIG_DIR"] as string, file)
      }
      return undefined
    })
  }

  /**
   * Holds the turn's first answer until `sent`, then answers with a tool call until one request
   * carries every message: from Claude Code 2.1.333 on, a person's message during a turn has no row
   * before the turn's next request takes it, so an answer held for that row would never come.
   */
  function workUntilRead(
    barrier: string,
    sent: Promise<void>,
    bodies: readonly string[],
  ): (request: Seen) => Promise<readonly Block[]> {
    return async (request) => {
      if (!carries(request, barrier)) return [{ type: "text", text: "Noted." }]
      await sent
      return bodies.every((body) => carries(request, body))
        ? [{ type: "text", text: "Read." }]
        : [{ type: "tool_use", name: "Bash", input: { command: "true", description: "Go on" } }]
    }
  }

  /**
   * The transcript row that took a message: a `user` row, or from Claude Code 2.1.326 on an
   * `attachment` row, which holds a plugin's note or a prompt that entered a running turn.
   */
  async function claudeUserTake(transcript: string, marker: string) {
    return until(
      `an actual Claude user row for ${marker}, not a reference-list mention`,
      async () => {
        const complete = (await readFile(transcript, "utf8")).split("\n").slice(0, -1)
        return complete
          .map((line) => JSON.parse(line) as Record<string, unknown>)
          .find((row) => {
            const held =
              row["type"] === "user"
                ? row["message"]
                : row["type"] === "attachment"
                  ? row["attachment"]
                  : undefined
            const content = JSON.stringify(held ?? null)
            return content.includes(marker) && !content.includes("[Dispatch: what people wrote")
          })
      },
    )
  }

  function takenRowId(row: Record<string, unknown>): unknown {
    const attachment = row["attachment"]
    return typeof attachment === "object" && attachment !== null && "rowUuid" in attachment
      ? attachment.rowUuid
      : row["uuid"]
  }

  async function attributedRow(setup: ClaudeSetup, messageId: string): Promise<string> {
    const file = claudeHostRecordsFile(setup.env["CLAUDE_CONFIG_DIR"] as string, setup.session)
    return until(`the row that the host records name for ${messageId}`, async () => {
      let raw: string
      try {
        raw = await readFile(file, "utf8")
      } catch (error) {
        if ((error as NodeJS.ErrnoException).code === "ENOENT") return undefined
        throw error
      }
      const complete = raw.split("\n").slice(0, -1)
      return complete
        .map(
          (line) =>
            JSON.parse(line) as {
              readonly kind: string
              readonly payload: { readonly attribution?: PersonRowAttribution }
            },
        )
        .find(
          ({ kind, payload: { attribution } }) =>
            kind === "person-row" && attribution?.id === messageId && !awaitsRow(attribution),
        )?.payload.attribution?.uuid
    })
  }

  async function takesRecorded(
    setup: ClaudeSetup,
    ...messages: readonly { readonly id: string }[]
  ): Promise<void> {
    const ids = messages.map(({ id }) => id)
    await until(`the host records to hold the takes of ${ids.join(", ")}`, async () => {
      const config = setup.env["CLAUDE_CONFIG_DIR"] as string
      const taken = await readRecordedTakes(config, setup.session)
      return ids.every((id) => taken.has(id))
    })
  }

  async function modConnected(setup: RealClaudeSetup, from = 0) {
    await until("the actual mod's delivery-capability registration", () =>
      setup.routes.requests.find(
        (request) =>
          request.index > from &&
          request.path === "/v1/interests/subscribe" &&
          Array.isArray(request.body["capabilities"]) &&
          request.body["capabilities"].includes("btw"),
      ),
    )
  }

  function agentCall(label: string): Block[] {
    return [
      {
        type: "tool_use",
        name: "Agent",
        input: {
          description: label,
          prompt: `${ASSIGNMENT} ${label}`,
          subagent_type: "general-purpose",
        },
      },
    ]
  }

  async function startSubagent(
    setup: RealClaudeSetup,
    host: { turn(text: string): Promise<void> },
    label: string,
  ) {
    const from = setup.standin.messages.length
    let called = false
    setup.standin.respond = (request) => {
      if (!called && carries(request, `${SUBAGENT_PROMPT} ${label}`)) {
        called = true
        return agentCall(label)
      }
      return [{ type: "text", text: "Done." }]
    }
    await host.turn(`${SUBAGENT_PROMPT} ${label}`)
    return until(`the real Agent tool's SubagentStart provider payload for ${label}`, () =>
      setup.standin.messages
        .slice(from)
        .find(
          (seen) =>
            carries(seen, `${ASSIGNMENT} ${label}`) &&
            !carries(seen, `${SUBAGENT_PROMPT} ${label}`),
        ),
    )
  }

  test.skipIf(skipped)(
    "real references: same-id resume holds NATS Send and issue card until the first list, then terminal rows reach a later SubagentStart list",
    async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      await print(setup, ["--session-id", setup.session, "Establish the session."])
      const recorded = recordedReferenceScenario(setup.session)
      const send = recorded?.send ?? personMessage("RESUME-SEND")
      const card = recorded?.card ?? personMessage("RESUME-ISSUE-CARD")
      const items = recorded?.items ?? [
        messageItem(setup.session, send, { targeted: true }),
        messageItem(setup.session, card, { targeted: true, issue: true }),
        ...keep,
      ]
      setup.routes.items = items
      setup.routes.total = recorded?.total
      setup.routes.since = recorded?.since
      const beforeExcluded = recorded?.pending ?? new Set([send.id, card.id])
      const afterExcluded = new Set(beforeExcluded)
      afterExcluded.delete(send.id)
      afterExcluded.delete(card.id)
      setup.routes.register(send)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const sendFrame = relay.hold(send)
      const cardFrame = relay.hold(card, "steer", recorded?.cardIssue ?? true)
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = workUntilRead("Resume reference barrier.", sent.promise, [
        send.body,
        card.body,
      ])
      const registered = setup.routes.requests.length
      const host = streamSession(setup, ["--resume", setup.session])
      const turn = host.turn("Resume reference barrier.")
      const reference = await until("the first resumed provider payload", () =>
        setup.standin.messages.find((request) => carries(request, "Resume reference barrier.")),
      )
      expect(relay.released).toEqual([])
      await modConnected(setup, registered)
      await sendFrame.release()
      await cardFrame.release()
      sent.resolve()
      const written = await attributedRow(setup, send.id)
      const transcript = await transcriptOf(setup)
      expect(takenRowId(await claudeUserTake(transcript, send.body))).toBe(written)
      await claudeUserTake(transcript, card.body)
      await turn
      await takesRecorded(setup, send, card)
      setup.standin.respond = undefined
      const after = await startSubagent(setup, host, "AFTER-TERMINAL-ROWS")
      expect(providerTexts(after.body).join("\n")).toContain(card.body)
      expectReference(
        after.body,
        items,
        afterExcluded,
        `SubagentStart provider request ${after.index}`,
        { total: setup.routes.total ?? items.length },
      )
      await host.end()
      console.log(
        `Claude same-id ${setup.session}: SessionStart request ${reference.index}; actual terminal rows ${send.id}, ${card.id}; later SubagentStart ${after.index}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      expectReference(
        reference.body,
        items,
        beforeExcluded,
        `SessionStart resume provider request ${reference.index}, before either relay frame`,
        { total: setup.routes.total ?? items.length },
      )
    },
  )

  test.skipIf(skipped)(
    "real references: a NATS Send held in the accept queue stays out of the first SubagentStart list until the parent actually takes it",
    async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      const host = streamSession(setup, ["--session-id", setup.session])
      await host.turn("Establish the parent.")
      await modConnected(setup)
      const send = personMessage("QUEUED-PARENT-SEND")
      const items = [messageItem(setup.session, send, { targeted: true }), ...keep]
      setup.routes.items = items
      setup.routes.register(send)
      const releaseAccept = setup.routes.holdAccept(send.id)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      await until("the actual Dispatch accept waiting before host handoff", () =>
        setup.routes.requests.find((request) =>
          request.path.includes(`/messages/${send.id}/deliveries/1/accept`),
        ),
      )
      const before = await startSubagent(setup, host, "BEFORE-PARENT-TAKE")
      const transcript = await transcriptOf(setup)
      const untaken = await readFile(transcript, "utf8")
      const userRows = untaken.split("\n").filter((line) => line.includes('"type":"user"'))
      expect(userRows.filter((line) => line.includes(send.body))).toEqual([])
      const resultsBeforeTake = host.resultCount()
      releaseAccept()
      await until("the parent provider payload after the held Send was taken", () =>
        setup.standin.messages.find(
          (request) =>
            request.index > before.index &&
            providerTexts(request.body).some(
              (text) => text.includes(send.body) && !text.includes("[Dispatch: what people wrote"),
            ),
        ),
      )
      await host.completedAfter(resultsBeforeTake)
      await claudeUserTake(transcript, send.body)
      await takesRecorded(setup, send)
      const after = await startSubagent(setup, host, "AFTER-PARENT-TAKE")
      expectReference(
        after.body,
        items,
        new Set(),
        `second SubagentStart provider request ${after.index}`,
      )
      await host.end()
      console.log(
        `Claude queued Send ${send.id}: received over NATS; held accept -> first SubagentStart ${before.index}; actual parent take -> second SubagentStart ${after.index}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      expectReference(
        before.body,
        items,
        new Set([send.id]),
        `first SubagentStart provider request ${before.index}, while Send waits in accept/handoff queue`,
      )
    },
  )

  test.skipIf(skipped)(
    "real references: a NATS Send to the session's role, taken as a card, stays out of a SubagentStart list until its take and reaches a later one",
    async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      const host = streamSession(setup, ["--session-id", setup.session])
      await host.turn("Establish the role's holder.")
      await modConnected(setup)
      const recorded = recordedReferenceScenario(setup.session)
      const role = recorded?.roleSend ?? personMessage("ROLE-SEND")
      const items = recorded?.items ?? [
        messageItem(setup.session, role, { targeted: true, issue: true }),
        ...keep,
      ]
      setup.routes.items = items
      setup.routes.total = recorded?.total
      setup.routes.since = recorded?.since
      const beforeExcluded = recorded?.pending ?? new Set([role.id])
      const afterExcluded = new Set(beforeExcluded)
      afterExcluded.delete(role.id)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const roleFrame = relay.hold(
        role,
        "steer",
        recorded?.roleIssue ?? ISSUE.key,
        `role:${HELD_ROLE}`,
      )
      const before = await startSubagent(setup, host, "BEFORE-ROLE-CARD")
      expect(relay.released).toEqual([])
      const held = Promise.withResolvers<readonly Block[]>()
      cleanup.push(async () => {
        held.resolve([{ type: "text", text: "Case ended." }])
      })
      setup.standin.respond = (request) =>
        carries(request, "Role card barrier.") ? held.promise : [{ type: "text", text: "Noted." }]
      const turn = host.turn("Role card barrier.")
      await until("the role card barrier's provider payload", () =>
        setup.standin.messages.find((request) => carries(request, "Role card barrier.")),
      )
      await roleFrame.release()
      held.resolve([{ type: "text", text: "Read the role's card." }])
      const transcript = await transcriptOf(setup)
      await claudeUserTake(transcript, role.body)
      await turn
      await takesRecorded(setup, role)
      setup.standin.respond = undefined
      const after = await startSubagent(setup, host, "AFTER-ROLE-CARD")
      expect(providerTexts(after.body).join("\n")).toContain(role.body)
      expectReference(
        after.body,
        items,
        afterExcluded,
        `SubagentStart provider request ${after.index}, after the role card's take`,
        { total: setup.routes.total ?? items.length },
      )
      expect(
        setup.routes.requests.filter((request) =>
          request.path.startsWith(`/api/v1/messages/${role.id}/deliveries/`),
        ),
        "an accept of the role's Send as the user's own turn",
      ).toEqual([])
      await host.end()
      console.log(
        `Claude role Send ${role.id} to role:${HELD_ROLE}: SubagentStart ${before.index} with its frame held; card take recorded; later SubagentStart ${after.index}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      expectReference(
        before.body,
        items,
        beforeExcluded,
        `SubagentStart provider request ${before.index}, the role's frame held`,
        { total: setup.routes.total ?? items.length },
      )
    },
  )

  test.skipIf(skipped || bridgeBinary === undefined)(
    `real references: Legion bridge inbox, Aside, slash command and BTW each become eligible in a later real hook list${bridgeBinary === undefined ? " [requires LEGION_TEST_LEGION]" : ""}`,
    async () => {
      const began = performance.now()
      const setup = await realSetUp()
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      const host = streamSession(setup, ["--session-id", setup.session], true)
      await host.turn("Establish the bridge parent.")
      await modConnected(setup)
      const send = personMessage("BRIDGE-INBOX-SEND")
      const aside = personMessage("ASIDE-IS-A-USER-TURN")
      const card = personMessage("BRIDGE-ISSUE-CARD")
      const command = personMessage("COMMAND", "/effort low")
      const btw = personMessage("BTW-SIDE-QUESTION")
      const pending = [send, aside, card, command, btw]
      const items = [
        ...pending.map((message) =>
          messageItem(setup.session, message, { targeted: true, issue: message === card }),
        ),
        ...keep,
      ]
      setup.routes.items = items
      setup.routes.register(send)
      setup.routes.register(aside, "aside")
      setup.routes.register(command)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      const transcript = await transcriptOf(setup)
      await claudeUserTake(transcript, send.body)
      await relay.hold(aside, "aside").release()
      await claudeUserTake(transcript, aside.body)
      await relay.hold(card, "steer", true).release()
      await claudeUserTake(transcript, card.body)
      await relay.hold(command).release()
      await until("the slash command's final Dispatch reply", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${command.id}/reply`) &&
            request.body["command_outcome"] === "ran",
        ),
      )
      await host.idle()
      const beforeBtw = await readFile(transcript, "utf8")
      await relay.hold(btw, "btw").release()
      await until("the BTW side answer posted to Dispatch", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${btw.id}/reply`) &&
            typeof request.body["body"] === "string",
        ),
      )
      expect(await readFile(transcript, "utf8")).toBe(beforeBtw)
      await takesRecorded(setup, ...pending)
      const after = await startSubagent(setup, host, "AFTER-BRIDGE-TAKES")
      expectReference(
        after.body,
        items,
        new Set(),
        `SubagentStart after real bridge/Aside/command/BTW takes, request ${after.index}`,
      )
      await host.end()
      console.log(
        `Claude ${setup.session}: real bridge inbox ${send.id}; Aside user take ${aside.id}; issue card ${card.id}; command final reply ${command.id}; BTW side reply ${btw.id}; later SubagentStart ${after.index}; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
    },
  )

  // If this test fails because it is brittle, delete it.
  test.skipIf(skipped)(
    "real references: rollout keeps legacy rows not handled attempts, final command marks, old-server items and capped asOf lists",
    async () => {
      const setup = await realSetUp()
      const handled = personMessage("HANDLED-ONLY-NO-TAKE")
      const row = personMessage("LEGACY-ROW-TAKEN")
      const unknown = personMessage("UNKNOWN-COMMAND", "/unknown-reference-command")
      const keep = preservedItems(setup.session)
      const items = [
        messageItem(setup.session, handled, { targeted: true }),
        messageItem(setup.session, row, { targeted: true }),
        messageItem(setup.session, unknown, { targeted: true, command: "not_known" }),
        ...(["refused", "not_sent"] as const).map((command) =>
          messageItem(setup.session, personMessage(command, `/${command}`), {
            targeted: true,
            command,
          }),
        ),
        ...keep,
      ]
      await mkdir(join(setup.pluginData, "turns"), { recursive: true })
      await writeFile(
        join(setup.pluginData, "turns", `${setup.session}.json`),
        JSON.stringify({
          handled: [`${handled.id}#1`],
          rows: [{ row: "old-host-row", message_id: row.id }],
        }),
      )
      setup.routes.items = items
      await print(setup, ["--session-id", setup.session, "Rollout reference."])
      const rollout = turnOf(setup.standin.messages, "Rollout reference.")
      setup.routes.items = items.map(({ targeted: _targeted, ...item }) => item)
      await print(setup, ["--resume", setup.session, "Old server reference."])
      expectReference(
        turnOf(setup.standin.messages, "Old server reference.").body,
        setup.routes.items,
        new Set(),
        "old response without targeted",
      )
      const cut = new Date().toISOString()
      const cutItems = [
        {
          ...answer("cut-question", "CUT-ANSWER-WORDS", 1),
          ask: { id: "cut-question", question: "Which cut?" },
        },
        ...items,
        ...Array.from({ length: 30 }, (_, index) => ({
          ...(keep[0] as SessionAnswer),
          id: `cap-${index}`,
          text: `CAP-${index} ${"unchanged words ".repeat(40)}`,
        })),
      ]
      setup.routes.asOf = cut
      setup.routes.items = cutItems
      setup.routes.total = cutItems.length + 3
      await print(setup, ["--resume", setup.session, "Cut reference."])
      const cutRequest = turnOf(setup.standin.messages, "Cut reference.")
      expectReference(
        cutRequest.body,
        cutItems,
        new Set([handled.id, unknown.id]),
        `asOf/cap provider request ${cutRequest.index}`,
        { now: Date.parse(cut), asOf: cut, total: setup.routes.total },
      )
      expectReference(
        rollout.body,
        items,
        new Set([handled.id, unknown.id]),
        `rollout SessionStart provider request ${rollout.index}`,
      )
    },
  )

  test.skipIf(skipped)(
    "real references: a still-running slash command remains excluded until its final reply, even when the fixed-cut item still reads not_known",
    async () => {
      const began = performance.now()
      const setup = await realSetUp()
      setup.env[COMMAND_WAITING_VARIABLE] = "500"
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      const host = streamSession(setup, ["--session-id", setup.session])
      await host.turn("Establish the command parent.")
      await modConnected(setup)
      const command = personMessage("COMPACT-COMMAND", "/compact")
      const items = [
        messageItem(setup.session, command, { targeted: true, command: "not_known" }),
        ...keep,
      ]
      const cut = new Date().toISOString()
      setup.routes.items = items
      setup.routes.asOf = cut
      setup.routes.register(command)
      const compact = Promise.withResolvers<readonly Block[]>()
      cleanup.push(async () => {
        compact.resolve([{ type: "text", text: "<summary>Command completed.</summary>" }])
      })
      setup.standin.respond = (request) =>
        isCompaction(request) ? compact.promise : [{ type: "text", text: "Noted." }]
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(command).release()
      const summary = await until("the real slash command's compaction provider request", () =>
        setup.standin.messages.find(isCompaction),
      )
      const waiting = await until("the command's actual still-running notice", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${command.id}/reply`) &&
            JSON.stringify(request.body).includes("still running"),
        ),
      )
      expect(waiting.body["command_outcome"]).toBeUndefined()
      await print(setup, ["--resume", setup.session, "Read the still-running command reference."])
      const before = turnOf(setup.standin.messages, "Read the still-running command reference.")
      compact.resolve([
        { type: "text", text: "<analysis>Short.</analysis><summary>Command completed.</summary>" },
      ])
      await until("the real command's final follow-up reply", () =>
        setup.routes.requests.find(
          (request) =>
            request.path.endsWith(`/messages/${command.id}/reply`) &&
            request.query.includes("follow_up=true") &&
            request.body["command_outcome"] === "ran",
        ),
      )
      await takesRecorded(setup, command)
      const after = await startSubagent(setup, host, "AFTER-FINAL-COMMAND-REPLY")
      expectReference(
        after.body,
        items,
        new Set(),
        `SubagentStart after final reply, request ${after.index}`,
        { now: Date.parse(cut), asOf: cut },
      )
      await host.end()
      console.log(
        `Claude ${setup.session}: /compact provider ${summary.index}; still-running reply ${waiting.index}; pending SessionStart ${before.index}; final reply -> SubagentStart ${after.index}; fixed-cut not_known retained; ${((performance.now() - began) / 1000).toFixed(2)}s`,
      )
      expectReference(
        before.body,
        items,
        new Set([command.id]),
        `SessionStart ${before.index} after still-running notice but before final reply`,
        { now: Date.parse(cut), asOf: cut },
      )
    },
  )

  test.skipIf(skipped)(
    "a person's Send reaches a running turn as their own words, and another agent's message does not",
    async () => {
      const setup = await realSetUp()
      const send = personMessage("PERSON-DURING-A-TURN")
      const card = "AGENT-DURING-A-TURN"
      const asThePerson = /^$|The user sent a new message|the user wrote/
      const labelOf = (request: Seen, words: string): string => {
        const text = textsOf(request).find((each) => each.includes(words))
        if (text === undefined) throw new Error(`no text of the request carries ${words}`)
        return text.slice(0, text.indexOf(words)).trimEnd().split("\n").at(-1) ?? ""
      }
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = async (request) => {
        await sent.promise
        return carries(request, send.body) && carries(request, card)
          ? [{ type: "text", text: "Both read." }]
          : [{ type: "tool_use", name: "Bash", input: { command: "true", description: "Go on" } }]
      }
      setup.routes.register(send)
      const host = streamSession(setup, ["--session-id", setup.session])
      const turn = host.turn("Work until both messages are here.")
      await modConnected(setup)
      await until("the turn's first request", () =>
        setup.standin.messages.find((request) =>
          carries(request, "Work until both messages are here."),
        ),
      )
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      await relay.send(card)
      sent.resolve()
      await turn

      const last = setup.standin.messages.at(-1)
      if (last === undefined) throw new Error("the turn sent no request")
      expect(labelOf(last, send.body)).toMatch(asThePerson)
      expect(labelOf(last, card)).not.toMatch(asThePerson)
      expect(providerTexts(last.body).join("\n").split(send.body)).toHaveLength(2)
      await takesRecorded(setup, send)
      await host.end()
    },
  )

  const HELD_TURN = "Go on with this turn once both messages are here."

  async function otherPlugin(setup: RealClaudeSetup, name: string, source: string) {
    const path = `/${name}`
    const directory = join(setup.root, name)
    const files = {
      ".claude-plugin/plugin.json": JSON.stringify({
        name,
        description: "Another plugin of the same session",
        version: "1.0.0",
      }),
      "hooks/hooks.json": JSON.stringify({ hooks: {}, modules: ["./mod.ts"] }),
      "hooks/mod.ts": `
        const say = ($, said) =>
          $.http.fetch(${JSON.stringify(setup.standin.base + path)}, {
            method: "POST",
            body: JSON.stringify(said),
          })
        ${source}
      `,
    }
    for (const [file, content] of Object.entries(files)) {
      await mkdir(dirname(join(directory, file)), { recursive: true })
      await writeFile(join(directory, file), content)
    }
    cleanup.push(async () => {
      for (const request of setup.routes.requests)
        if (request.path === "/trace") console.log(`EV ${JSON.stringify(request.body).slice(0, 1500)}`)
    })
    const said = (key: string): readonly unknown[] =>
      setup.routes.requests.flatMap((request) =>
        request.path === path && key in request.body ? [request.body[key]] : [],
      )
    return { flags: ["--plugin-dir", directory], said }
  }

  async function turnHolder(
    setup: RealClaudeSetup,
    words: readonly string[],
    holds: "the start" | "the second step" | "nothing",
  ) {
    return await otherPlugin(
      setup,
      "turn-holder",
      `
        const awaited = new Set(${JSON.stringify(words)})
        const arrived = Promise.withResolvers()
        const holds = ${JSON.stringify(holds)}
        let held
        const hold = async ($, turnId) => {
          await say($, { held: turnId })
          await arrived.promise
        }
        export function register(on) {
          on("turn.start", async ($, e, next) => {
            await say($, { started: e.text })
            if (e.text === ${JSON.stringify(HELD_TURN)}) held = e.turnId
            if (e.turnId === held && holds === "the start") await hold($, held)
            return await next(e)
          })
          on("turn.step", async function* ($, e, next) {
            const isSecond = e.turnId === held && e.index === 1
            if (isSecond && holds === "the second step") await hold($, held)
            return yield* next(e)
          })
          on("prompt.submit", async ($, e, next) => {
            await say($, { submitted: e.text })
            return await next(e)
          })
          on("session.append", { door: "note" }, async ($, e, next) => {
            const stored = await next(e)
            const text = e.message.content.map((part) => part.text ?? "").join(" ")
            for (const each of awaited) if (text.includes(each)) awaited.delete(each)
            if (awaited.size === 0) {
              arrived.resolve()
              await say($, { noted: text })
            }
            return stored
          })
          on("turn.complete", async ($, e, next) => {
            const ended = await next(e)
            await say($, { ended: e.turnId })
            return ended
          })
        }
      `,
    )
  }

  test.skipIf(skipped).each([
    ["the start", 0],
    ["the second step", 1],
  ] as const)(
    "two agents' messages that come while another plugin holds %s of a turn are quoted in one prompt after that turn",
    async (holds, at) => {
      const setup = await realSetUp()
      const cards = ["FIRST-IN-A-HELD-TURN", "SECOND-IN-A-HELD-TURN"]
      const holder = await turnHolder(setup, cards, holds)
      setup.standin.respond = async (request) =>
        at === 1 &&
        carries(request, HELD_TURN) &&
        !JSON.stringify(request.body["messages"]).includes('"tool_use"')
          ? [{ type: "tool_use", name: "Bash", input: { command: "true", description: "Go on" } }]
          : [{ type: "text", text: "Noted." }]
      const session = ["--session-id", setup.session]
      const host =
        holds === "the start"
          ? streamSession(setup, [...session, ...holder.flags])
          : streamSession(setup, session, false, holder.flags)
      await host.turn("Establish the session.")
      await modConnected(setup)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const held = host.turn(HELD_TURN)
      await until("the other plugin to hold the turn", () => holder.said("held").length > 0)
      for (const card of cards) await relay.send(card)
      await held
      await until("the end of the held turn", () => holder.said("ended").length >= 2)
      await host.turn("Go on with your own work.")
      await host.end()

      const request = setup.standin.messages.filter((seen) => carries(seen, HELD_TURN))[at]
      if (request === undefined) throw new Error("the held turn sent no such request")
      expect(cards.filter((card) => carries(request, card))).toEqual([])
      const quotes = holder
        .said("started")
        .map((text) => cards.filter((card) => String(text).includes(card)))
        .filter(({ length }) => length > 0)
      expect(quotes).toEqual([cards])
    },
  )

  test.skipIf(skipped)(
    "an agent's message that comes during a turn's last answer, while a typed prompt waits, is quoted once and never stands there twice",
    async () => {
      const setup = await realSetUp()
      const card = "CARD-DURING-THE-LAST-ANSWER"
      const running = "Answer this once the message is here."
      const waiting = "This prompt waits for the end of that turn."
      const holder = await turnHolder(setup, [card], "nothing")
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = async (request) => {
        if (carries(request, running) && !carries(request, waiting)) await sent.promise
        return [{ type: "text", text: "Noted." }]
      }
      const host = streamSession(setup, ["--session-id", setup.session, ...holder.flags])
      await host.turn("Establish the session.")
      await modConnected(setup)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const first = host.turn(running)
      await until("the request of the running turn", () =>
        setup.standin.messages.find((request) => carries(request, running)),
      )
      const second = host.turn(waiting)
      await relay.send(card)
      await until("the message's note", () => holder.said("noted").length > 0)
      sent.resolve()
      await Promise.all([first, second])
      await host.turn("Go on with your own work.")
      await host.end()

      const quotes = holder.said("submitted").filter((text) => String(text).includes(card))
      const times = setup.standin.messages
        .map((request) => providerTexts(request.body).join("\n").split(card).length - 1)
        .filter((each) => each > 0)
      expect({ quotes: quotes.length, last: times.at(-1) }).toEqual({ quotes: 1, last: times[0] })
      expect(times.length).toBeGreaterThan(0)
    },
  )

  test.skipIf(skipped).each(["before", "after"] as const)(
    "a person's messages stand in the conversation once each where another plugin, loaded %s this one, refuses their lines",
    async (order) => {
      const setup = await realSetUp()
      const idle = personMessage("REFUSED-AT-AN-IDLE-PROMPT")
      const during = personMessage("REFUSED-DURING-A-TURN")
      const running = "Work until the message is here."
      const findsWords = `
        const words = ${JSON.stringify([idle.body, during.body])}
        const wordsOf = (message) => {
          const text = (message?.content ?? []).map((part) => part.text ?? "").join(" ")
          return words.find((each) => text.includes(each))
        }
      `
      const refuser = await otherPlugin(
        setup,
        "refuser",
        `${findsWords}
        const refuse = async ($, e, next) => {
          if (wordsOf(e.message) === undefined) return await next(e)
          await say($, { refused: { door: e.door, words: wordsOf(e.message) } })
          return { deny: "another plugin does not want this line" }
        }
        export function register(on) {
          on("session.append", { door: "prompt" }, refuse)
          on("session.append", { door: "delivery" }, refuse)
        }
      `,
      )
      const between = await otherPlugin(
        setup,
        "between",
        `${findsWords}
        const watch = async ($, e, next) => {
          const stored = await next(e)
          if (wordsOf(e.message) === undefined) return stored
          const answer = { deny: stored.deny ?? null, words: wordsOf(stored.message) ?? null }
          await say($, { answered: { door: e.door, ...answer } })
          return stored
        }
        export function register(on) {
          on("session.append", { door: "prompt" }, watch)
          on("session.append", { door: "delivery" }, watch)
        }
      `,
      )
      const session = ["--session-id", setup.session]
      const host =
        order === "before"
          ? streamSession(setup, session, false, [...refuser.flags, ...between.flags])
          : streamSession(setup, [...session, ...between.flags, ...refuser.flags])
      await host.turn("Establish the session.")
      await modConnected(setup)
      setup.routes.register(idle)
      setup.routes.register(during)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const results = host.resultCount()
      await relay.hold(idle).release()
      await host.completedAfter(results)
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = workUntilRead(running, sent.promise, [during.body])
      const turn = host.turn(running)
      await until("the request of the running turn", () =>
        setup.standin.messages.find((request) => carries(request, running)),
      )
      await relay.hold(during).release()
      sent.resolve()
      await turn
      await host.turn("Go on with your own work.")

      const last = setup.standin.messages.at(-1)
      if (last === undefined) throw new Error("the last turn sent no request")
      const texts = providerTexts(last.body).join("\n")
      expect({
        refused: refuser.said("refused"),
        answered: between.said("answered"),
        times: [idle, during].map(({ body }) => texts.split(body).length - 1),
      }).toEqual({
        refused: [
          { door: "prompt", words: idle.body },
          { door: "delivery", words: during.body },
        ],
        answered: [
          { door: "prompt", deny: null, words: idle.body },
          { door: "delivery", deny: null, words: during.body },
        ],
        times: [1, 1],
      })
      await takesRecorded(setup, idle, during)
      await host.end()
    },
  )

  async function isQueued(setup: ClaudeSetup): Promise<boolean> {
    const lines = (await readFile(await transcriptOf(setup), "utf8")).split("\n").slice(0, -1)
    const operations = lines
      .map((line) => JSON.parse(line) as Record<string, unknown>)
      .filter((row) => row["type"] === "queue-operation")
    return operations.at(-1)?.["operation"] === "enqueue"
  }

  const TOLD_LINES = 20
  const TOLD_CHARS = 400

  async function stateOf(setup: RealClaudeSetup): Promise<string> {
    const config = setup.env["CLAUDE_CONFIG_DIR"] as string
    const home = setup.env["HOME"] as string
    const tails = async (
      what: string,
      directory: string,
      pattern: string,
      part = "",
    ): Promise<readonly string[]> => {
      const files = [...new Bun.Glob(pattern).scanSync({ cwd: directory, dot: true })]
      const tail = async (file: string): Promise<readonly string[]> => {
        const lines = (await readFile(join(directory, file), "utf8")).trimEnd().split("\n")
        const told = lines.filter((line) => line.includes(part)).slice(-TOLD_LINES)
        return [`${what} ${file}:`, ...told]
      }
      return (await Promise.all(files.map(tail))).flat()
    }
    const records = relative(config, claudeHostRecordsFile(config, setup.session))
    const told = [
      "processes:",
      ...processesOf([setup.root]).map(({ pid, command }) => `${pid} ${command}`),
      "requests to Dispatch and Envoy, and what the other plugin said:",
      ...setup.routes.requests
        .slice(-TOLD_LINES)
        .map(({ index, path, body }) => `${index} ${path} ${JSON.stringify(body)}`),
      ...(await tails("queue in", config, "projects/**/*.jsonl", '"queue-operation"')),
      ...(await tails("records in", config, records, '"identity"')),
      ...(await tails("server's log", home, ".cache/**/mcp-logs-*/*")),
    ]
    return told.map((line) => line.slice(0, TOLD_CHARS)).join("\n")
  }

  async function overANewServer(setup: RealClaudeSetup, isOpen: boolean): Promise<void> {
    const send = personMessage("OVER-A-NEW-SERVER")
    const running = "Work until the tool ends."
    const watcher = await otherPlugin(
      setup,
      "watcher",
      `
      const textOf = (message) =>
        (message?.content ?? []).map((part) => part.text ?? "").join(" ")
      const isOurs = (text) => text.includes(${JSON.stringify(send.body)})
      export function register(on) {
        on("prompt.submit", async ($, e, next) => {
          if (isOurs(e.text)) await say($, { written: "prompt" })
          return await next(e)
        })
        on("session.append", { door: "note" }, async ($, e, next) => {
          if (isOurs(textOf(e.message))) await say($, { written: "note" })
          return await next(e)
        })
        on("session.append", { door: "delivery" }, async ($, e, next) => {
          if (!isOurs(textOf(e.message))) return await next(e)
          await say($, { enters: true })
          const stored = await next(e)
          await say($, { stands: textOf(stored.message) })
          return stored
        })
      }
    `,
    )
    const { respond } = setup.routes
    setup.standin.reference = {
      ...setup.routes,
      respond: async (request) => {
        if (new URL(request.url).pathname !== `/api/v1/messages/${send.id}`) {
          return await respond(request)
        }
        const accepted = { attempt: 1, session_id: setup.session, state: "sent" }
        const deliveries = [{ ...accepted, accepted_at: new Date().toISOString() }]
        return Response.json({ message: { id: send.id, body: send.body, deliveries } })
      },
    }
    setup.routes.register(send)
    const host = streamSession(setup, ["--session-id", setup.session], false, watcher.flags)
    await host.turn("Establish the session.")
    await modConnected(setup)

    const toolEnds = join(setup.work, "the-tool-ends")
    const answered = Promise.withResolvers<void>()
    cleanup.push(async () => {
      answered.resolve()
      await writeFile(toolEnds, "").catch(() => undefined)
    })
    const hasTool = (request: Seen): boolean =>
      carries(request, running) && JSON.stringify(request.body["messages"]).includes('"tool_use"')
    setup.standin.respond = async (request) => {
      if (carries(request, running) && !hasTool(request)) {
        const command = `while [ ! -e ${JSON.stringify(toolEnds)} ]; do sleep 0.1; done`
        return [{ type: "tool_use", name: "Bash", input: { command, description: "Work" } }]
      }
      if (isOpen && hasTool(request)) await answered.promise
      return [{ type: "text", text: "Noted." }]
    }
    const turn = host.turn(running)
    void turn.catch(() => undefined)
    await until("the request of the running turn", () =>
      setup.standin.messages.find((request) => carries(request, running)),
    )
    const relay = await heldRelay(setup.session, cleanup, natsUrl())
    const frame = relay.hold(send)
    const sends = async (what: string): Promise<void> => {
      await until("Claude Code's queue to be empty", async () => !(await isQueued(setup)))
      const before = watcher.said("written").length
      let refusals = relay.refusals()
      await frame.release()
      await until(what, async () => {
        if (watcher.said("written").length > before || (await isQueued(setup))) return true
        if (relay.refusals() > refusals) {
          refusals += 1
          await frame.release()
        }
        return false
      })
    }
    await sends("the message to wait for the turn")

    const servers = () =>
      processesOf([setup.root]).filter(({ command }) => command.includes("envoy-channel.js"))
    const old = servers()
    expect(old).not.toEqual([])
    for (const { pid } of old) process.kill(pid, "SIGKILL")
    await until("the end of the plugin's server", () => servers().length === 0)
    await writeFile(toolEnds, "")
    await until("the message's line", () => watcher.said("enters").length > 0)
    const registered = setup.routes.requests.length
    await host.control("mcp_reconnect", { serverName: "plugin:claude-envoy:envoy" })
    await modConnected(setup, registered)
    await until("the end of the line's wait", () => watcher.said("stands").length > 0)
    await until("the request after the tool", () => setup.standin.messages.find(hasTool))
    if (!isOpen) await turn

    await sends("the message to be written again")
    answered.resolve()
    await turn
    await until("a request with the message", () =>
      setup.standin.messages.find((request) => carries(request, send.body)),
    )
    await host.turn("Go on with your own work.")

    const last = setup.standin.messages.at(-1)
    if (last === undefined) throw new Error("the last turn sent no request")
    const stands = watcher.said("stands").map(String)
    expect({
      copies: providerTexts(last.body).join("\n").split(send.body).length - 1,
      inTheLine: stands[0]?.includes(send.body),
    }).toEqual({ copies: 1, inTheLine: false })
    await takesRecorded(setup, send)
    await host.end()
  }

  test
    .skipIf(skipped)
    .each(["once the turn has ended", "while the model's next request is open"] as const)(
    "a person's message whose line comes while the plugin's server is dead, and that comes again to a new server %s, stands in the conversation once",
    async (when) => {
      const setup = await realSetUp()
      try {
        await overANewServer(setup, when === "while the model's next request is open")
      } catch (error) {
        throw new Error(`${messageFor(error)}\n${await stateOf(setup)}`, { cause: error })
      }
    },
  )

  test.skipIf(skipped)(
    "real references: Claude real terminal take survives 74h in fresh and cached old-cut hook lists, and its recorded take survives cleanup after 32 untouched days",
    async () => {
      const setup = await realSetUp()
      const keep = preservedItems(setup.session)
      setup.routes.items = keep
      const send = personMessage("CLAUDE-RETENTION-REAL-TAKE")
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = workUntilRead(
        "Hold the real retention terminal turn.",
        sent.promise,
        [send.body],
      )
      const host = streamSession(setup, ["--session-id", setup.session])
      const turn = host.turn("Hold the real retention terminal turn.")
      await until("the actual retention parent request", () =>
        setup.standin.messages.find((request) =>
          carries(request, "Hold the real retention terminal turn."),
        ),
      )
      await modConnected(setup)
      const items = [messageItem(setup.session, send, { targeted: true }), ...keep]
      setup.routes.items = items
      setup.routes.register(send)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      await relay.hold(send).release()
      sent.resolve()
      const written = await attributedRow(setup, send.id)
      await turn
      const transcript = await transcriptOf(setup)
      expect(takenRowId(await claudeUserTake(transcript, send.body))).toBe(written)
      await takesRecorded(setup, send)
      await host.end()
      setup.standin.respond = undefined
      await exerciseRealTakeRetention({
        host: "claude",
        session: setup.session,
        pluginData: setup.pluginData,
        env: setup.env,
        routes: setup.routes,
        items,
        takenId: send.id,
        async read(label) {
          await print(setup, ["--resume", setup.session, label])
          return turnOf(setup.standin.messages, label).body
        },
        async sweep(label, gone) {
          const gate = Promise.withResolvers<readonly Block[]>()
          cleanup.push(async () => {
            gate.resolve([{ type: "text", text: "Case ended." }])
          })
          setup.standin.respond = () => gate.promise
          const from = setup.standin.messages.length
          const done = print(setup, ["--session-id", randomUUID(), label])
          await until("the separate Claude cleanup session's provider request", () =>
            setup.standin.messages.slice(from).find((request) => carries(request, label)),
          )
          await until(`production cleanup to remove ${gone}`, async () =>
            (await pathPresent(gone)) ? undefined : true,
          )
          gate.resolve([{ type: "text", text: "The actual cleanup finished." }])
          await done
          setup.standin.respond = undefined
        },
      })
    },
  )

  // If this test fails because it is brittle, delete it.
  test.skipIf(skipped || releasedPlugin === undefined)(
    "real references: a released Claude reader ignores targeted metadata and preserves the same field-absent response",
    async () => {
      const setup = await realSetUp()
      const recorded = recordedReferenceScenario(setup.session)
      const send = personMessage("RELEASED-READER-SEND")
      const card = personMessage("RELEASED-READER-ISSUE")
      const items = recorded?.items ?? [
        messageItem(setup.session, send, { targeted: true }),
        messageItem(setup.session, card, { targeted: true, issue: true }),
        ...preservedItems(setup.session),
      ]
      setup.routes.items = items
      setup.routes.total = recorded?.total
      setup.routes.since = recorded?.since
      await print(setup, [
        "--session-id",
        setup.session,
        "Read the new metadata with the released reader.",
      ])
      const flagged = turnOf(
        setup.standin.messages,
        "Read the new metadata with the released reader.",
      )
      expectReference(
        flagged.body,
        items,
        new Set(),
        `released Claude metadata-present request ${flagged.index}`,
        { total: setup.routes.total ?? items.length },
      )
      setup.routes.items =
        recorded?.mainItems ?? items.map(({ targeted: _targeted, ...item }) => item)
      await print(setup, [
        "--resume",
        setup.session,
        "Read the field-absent response with the released reader.",
      ])
      const absent = turnOf(
        setup.standin.messages,
        "Read the field-absent response with the released reader.",
      )
      expectReference(
        absent.body,
        setup.routes.items,
        new Set(),
        `released Claude metadata-absent request ${absent.index}`,
        { total: setup.routes.total ?? items.length },
      )
      expect(newestReference(absent.body), "released Claude: the response at main's list").toBe(
        newestReference(flagged.body),
      )
    },
  )

  test.skipIf(skipped)(
    "real mod link: a configuration directory too deep for the socket links under the home, and a NATS Send's row reaches the router",
    async () => {
      const setup = await deepConfigSetUp()
      expect(setup.env["XDG_RUNTIME_DIR"]).toBeUndefined()
      expect(
        resolveModSocketPath(setup.session, {
          CLAUDE_CONFIG_DIR: setup.env["CLAUDE_CONFIG_DIR"],
        }).refusal,
      ).toContain("100 bytes")
      const host = streamSession(setup, ["--session-id", setup.session])
      await host.turn("Establish the deep configuration's session.")
      await modConnected(setup)
      const send = personMessage("DEEP-CONFIG-SEND")
      setup.routes.register(send)
      const relay = await heldRelay(setup.session, cleanup, natsUrl())
      const frame = relay.hold(send)
      const sent = Promise.withResolvers<void>()
      cleanup.push(async () => sent.resolve())
      setup.standin.respond = workUntilRead("Deep configuration barrier.", sent.promise, [
        send.body,
      ])
      const turn = host.turn("Deep configuration barrier.")
      await until("the deep configuration barrier's provider payload", () =>
        setup.standin.messages.find((request) => carries(request, "Deep configuration barrier.")),
      )
      await frame.release()
      sent.resolve()
      const written = await attributedRow(setup, send.id)
      const transcript = await transcriptOf(setup)
      expect(takenRowId(await claudeUserTake(transcript, send.body))).toBe(written)
      await turn
      await takesRecorded(setup, send)
      await host.end()
    },
  )
})
