import { afterEach, beforeAll, describe, expect, test } from "bun:test"
import { randomUUID } from "node:crypto"
import { mkdirSync, readFileSync } from "node:fs"
import { join, resolve } from "node:path"
import type { OpenAsk, OpenAsksResponse } from "@legion/contracts"
import { sessionDirectory } from "@legion/envoy-client/dispatch-session-directory"
import { STALE_ASK_LEDGER_FILE } from "@legion/envoy-client/stale-asks"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { loopbackHost } from "@legion/test-fixtures/loopback-host"
import { readStandinBody } from "@legion/test-fixtures/standin-body"
import {
  temporaryDirectories,
  temporaryDirectory,
} from "@legion/test-fixtures/temporary-directories"
import { settled } from "@legion/test-fixtures/wait"
import { collected } from "./row-deadline"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

// The turn-end stale-ask check (`hooks/session-hook.ts stop-open-asks`) on the real Claude Code
// binary: Claude Code loads a fresh `scripts/build.ts --out` build of this tree (`--plugin-dir`),
// with an isolated HOME, CLAUDE_CONFIG_DIR and DISPATCH_STATE_DIR, against one stand-in serving
// both the Messages API (`ANTHROPIC_BASE_URL`) and Dispatch (`DISPATCH_URL`). LEGION_TEST_CLAUDE
// names the pinned binary; without it the file skips, except on GitHub Actions, where a skip
// would hide the only run of the check (`GITHUB_ACTIONS`, not `CI`: agent harnesses export
// `CI=true`).
const claude = process.env["LEGION_TEST_CLAUDE"]
const onActions = process.env["GITHUB_ACTIONS"] === "true"
const skipped = claude === undefined && !onActions
const binary = (): string => {
  if (claude === undefined) throw new Error("LEGION_TEST_CLAUDE is unset on GitHub Actions")
  return claude
}

const packageRoot = resolve(import.meta.dir, "..")
const DISPATCH_TOKEN = fixtureSecret("dsp")

/** The Messages API's server-sent events for one plain `end_turn` text reply. */
function messageStream(text: string, id: string): string {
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
    { type: "content_block_start", index: 0, content_block: { type: "text", text: "" } },
    { type: "content_block_delta", index: 0, delta: { type: "text_delta", text } },
    { type: "content_block_stop", index: 0 },
    {
      type: "message_delta",
      delta: { stop_reason: "end_turn", stop_sequence: null },
      usage: { output_tokens: 1 },
    },
    { type: "message_stop" },
  ]
  return events
    .map((event) => `event: ${String(event["type"])}\ndata: ${JSON.stringify(event)}\n\n`)
    .join("")
}

/** One Messages request the stand-in served, with its sequence index among all requests. */
interface Seen {
  readonly index: number
  readonly body: Record<string, unknown>
}

/** Every text a Messages request's messages hold, in order. */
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

/** One open ask authored by the session, aged `ageSeconds` at `asOf`. */
function openAsk(id: string, ageSeconds: number, asOf: string): OpenAsk {
  return {
    id,
    ref: `/issues/LEGION-42#ask-${id}`,
    question: "Does the stop hook remind on this ask?",
    kind: "decision",
    urgency: "med",
    created_at: new Date(Date.parse(asOf) - ageSeconds * 1000).toISOString(),
    age_seconds: ageSeconds,
    priority: 1,
    priority_from: null,
    resolved_priority: 1,
    owner: { issue: { key: "LEGION-42", title: "Turn-end stale-ask check", assignee: null } },
    human_replied: false,
    last_reply: null,
    waiting_on: "human",
    waiting_on_person: "alex@example.com",
  }
}

/** One `/api/v1/asks/open` snapshot as Dispatch answers it. */
function snapshotOf(session: string, asOf: string, asks: readonly OpenAsk[]): OpenAsksResponse {
  return {
    session_id: session,
    as_of: asOf,
    opened_since: false,
    count: asks.length,
    waiting_on_human: asks.filter((ask) => ask.waiting_on === "human").length,
    waiting_on_agent: asks.filter((ask) => ask.waiting_on === "agent").length,
    asks: [...asks],
  }
}

interface Standin {
  base: string
  readonly messages: Seen[]
  /** Every `/api/v1/asks/open` request, with its sequence index among all requests served. */
  readonly openAsks: { readonly index: number; readonly path: string }[]
  snapshot: OpenAsksResponse
}

describe.skipIf(skipped)("stop-open-asks on the real Claude Code binary", () => {
  const buildRoot = temporaryDirectory("claude-envoy-stop-claude-build-")
  const pluginDir = join(buildRoot, "plugin")
  const makeScratch = temporaryDirectories("claude-envoy-stop-claude-")

  const cleanup: (() => Promise<void>)[] = []
  afterEach(async () => {
    for (const step of cleanup.splice(0).reverse()) await step()
  })

  beforeAll(async () => {
    const build = Bun.spawn(
      [process.execPath, join(packageRoot, "scripts", "build.ts"), "--out", pluginDir],
      { cwd: buildRoot, stdout: "ignore", stderr: "pipe" },
    )
    const stderr = collected(build.stderr)
    const exitCode = await settled("scripts/build.ts --out", build.exited)
    const err = await settled("scripts/build.ts stderr", stderr.ended)
    if (exitCode !== 0) {
      throw new Error(`scripts/build.ts --out exited ${exitCode}: ${err}`)
    }
  })

  function serveStandin(session: string, initial: OpenAsksResponse): Standin {
    let served = 0
    const standin: Standin = { base: "", messages: [], openAsks: [], snapshot: initial }
    const server = Bun.serve({
      port: 0,
      hostname: loopbackHost(),
      async fetch(request) {
        const index = served++
        const url = new URL(request.url)
        if (url.pathname === "/v1/messages") {
          const parsed = await readStandinBody(request)
          if (parsed.refusal !== undefined) return parsed.refusal
          const seen: Seen = { index, body: parsed.body }
          standin.messages.push(seen)
          if (seen.body["stream"] !== true) {
            return Response.json({
              id: `msg_${index}`,
              type: "message",
              role: "assistant",
              model: seen.body["model"],
              content: [{ type: "text", text: "Noted." }],
              stop_reason: "end_turn",
              stop_sequence: null,
              usage: { input_tokens: 5, output_tokens: 1 },
            })
          }
          return new Response(messageStream("Noted.", `msg_${index}`), {
            headers: { "content-type": "text/event-stream" },
          })
        }
        if (url.pathname === "/api/v1/asks/open") {
          standin.openAsks.push({ index, path: `${url.pathname}${url.search}` })
          return Response.json(standin.snapshot)
        }
        if (url.pathname.endsWith("/answers")) {
          return Response.json({
            session_id: session,
            since: new Date(Date.now() - 72 * 3_600_000).toISOString(),
            total: 0,
            items: [],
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

  function setUp(initial: (session: string) => OpenAsksResponse) {
    const root = makeScratch("run")
    const home = join(root, "home")
    const config = join(root, "claude")
    const work = join(root, "work")
    const state = join(root, "state")
    for (const directory of [home, config, work, state]) mkdirSync(directory, { recursive: true })
    const session = randomUUID()
    const standin = serveStandin(session, initial(session))
    return {
      session,
      standin,
      work,
      env: {
        PATH: process.env["PATH"] ?? "",
        ...NO_TRANSPILER_CACHE,
        HOME: home,
        CLAUDE_CONFIG_DIR: config,
        ANTHROPIC_BASE_URL: standin.base,
        ANTHROPIC_API_KEY: `sk-ant-${fixtureSecret("api")}`,
        ANTHROPIC_MODEL: "standin-model",
        CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC: "1",
        DISABLE_AUTOUPDATER: "1",
        DISABLE_TELEMETRY: "1",
        DISABLE_ERROR_REPORTING: "1",
        DISABLE_NON_ESSENTIAL_MODEL_CALLS: "1",
        DISPATCH_URL: standin.base,
        DISPATCH_TOKEN,
        DISPATCH_STATE_DIR: state,
      },
    }
  }

  async function runPrint(
    setup: { readonly work: string; readonly env: Record<string, string> },
    args: readonly string[],
  ): Promise<void> {
    const run = Bun.spawn(
      [
        binary(),
        "--plugin-dir",
        pluginDir,
        "--permission-mode",
        "bypassPermissions",
        "-p",
        "--output-format",
        "json",
        ...args,
      ],
      {
        cwd: setup.work,
        env: setup.env,
        stdin: "ignore",
        stdout: "pipe",
        stderr: "pipe",
      },
    )
    const stdout = collected(run.stdout)
    const stderr = collected(run.stderr)
    let exitCode: number
    try {
      exitCode = await settled(`claude ${args.join(" ")}`, run.exited)
    } catch (error) {
      run.kill("SIGKILL")
      throw new Error(
        `${error instanceof Error ? error.message : String(error)}\nstdout: ${stdout.text()}\nstderr: ${stderr.text()}`,
        { cause: error },
      )
    }
    const [out, err] = await settled(
      "claude stdout and stderr",
      Promise.all([stdout.ended, stderr.ended]),
    )
    if (exitCode !== 0) {
      throw new Error(`claude ${args.join(" ")} exited ${exitCode}\nstdout: ${out}\nstderr: ${err}`)
    }
  }

  test("a 25-hour ask continues the turn once with its age, makes no read on stop_hook_active, stays quiet at T+24h-1s and prompts again at T+24h", async () => {
    const hour = 3600
    const t0 = "2026-12-01T12:00:00.000Z"
    const tBefore = "2026-12-02T11:59:59.000Z"
    const tAgain = "2026-12-02T12:00:00.000Z"
    const setup = setUp((session) => snapshotOf(session, t0, [openAsk("ask-old", 25 * hour, t0)]))

    // 1. At T: the 25 h ask causes the Stop hook to block once, so Claude Code sends a second
    // Messages request carrying the reminder, and the continuation's own stop (stop_hook_active)
    // makes no /api/v1/asks/open read and ends the session.
    await runPrint(setup, ["--session-id", setup.session, "Turn one."])
    const run1Turns = setup.standin.messages.filter((request) => carries(request, "Turn one."))
    expect(run1Turns).toHaveLength(2)
    const firstTurn = run1Turns[0]
    const firstContinuation = run1Turns[1]
    if (firstTurn === undefined || firstContinuation === undefined) {
      throw new Error("expected initial turn and continuation")
    }
    expect(carries(firstContinuation, "Before you end this turn, check the old asks")).toBe(true)
    expect(carries(firstContinuation, "1d 1h")).toBe(true)
    expect(carries(firstContinuation, "ask-old")).toBe(true)
    const stopReadsBetween = setup.standin.openAsks.filter(
      (read) => read.index > firstTurn.index && read.index < firstContinuation.index,
    )
    const stopReadsAfterContinuation = setup.standin.openAsks.filter(
      (read) => read.index > firstContinuation.index,
    )
    expect(stopReadsBetween).toHaveLength(1)
    expect(stopReadsBetween[0]?.path).toBe(`/api/v1/asks/open?author_session=${setup.session}`)
    expect(stopReadsAfterContinuation).toEqual([])
    const ledgerFile = join(sessionDirectory(setup.env, setup.session), STALE_ASK_LEDGER_FILE)
    expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
      prompted: { "ask-old": t0 },
    })

    // 2. At T+24h-1s (49 h - 1 s age): inside the cooldown -> one Messages request, no
    // continuation, even though the Stop hook ran and read /api/v1/asks/open.
    setup.standin.snapshot = snapshotOf(setup.session, tBefore, [
      openAsk("ask-old", 49 * hour - 1, tBefore),
    ])
    const messagesBeforeRun2 = setup.standin.messages.length
    await runPrint(setup, ["--resume", setup.session, "Turn two."])
    const run2Turns = setup.standin.messages
      .slice(messagesBeforeRun2)
      .filter((request) => carries(request, "Turn two."))
    expect(run2Turns).toHaveLength(1)
    const secondTurn = run2Turns[0]
    if (secondTurn === undefined) throw new Error("expected Turn two.")
    const run2StopReads = setup.standin.openAsks.filter((read) => read.index > secondTurn.index)
    expect(run2StopReads).toHaveLength(1)

    // 3. At T+24h (49 h age): cooldown elapsed -> Stop hook blocks again, carrying `2d 1h`, and
    // the continuation's stop makes no /api/v1/asks/open read.
    setup.standin.snapshot = snapshotOf(setup.session, tAgain, [
      openAsk("ask-old", 49 * hour, tAgain),
    ])
    const messagesBeforeRun3 = setup.standin.messages.length
    await runPrint(setup, ["--resume", setup.session, "Turn three."])
    const run3Turns = setup.standin.messages
      .slice(messagesBeforeRun3)
      .filter((request) => carries(request, "Turn three."))
    expect(run3Turns).toHaveLength(2)
    const thirdContinuation = run3Turns[1]
    if (thirdContinuation === undefined) throw new Error("expected Turn three. continuation")
    expect(carries(thirdContinuation, "2d 1h")).toBe(true)
    expect(carries(thirdContinuation, "ask-old")).toBe(true)
    expect(setup.standin.openAsks.filter((read) => read.index > thirdContinuation.index)).toEqual(
      [],
    )
    expect(JSON.parse(readFileSync(ledgerFile, "utf8"))).toEqual({
      prompted: { "ask-old": tAgain },
    })
  })

  test("a young ask earns no continuation", async () => {
    const t0 = "2026-12-01T12:00:00.000Z"
    const setup = setUp((session) => snapshotOf(session, t0, [openAsk("ask-young", 2 * 3600, t0)]))

    await runPrint(setup, ["--session-id", setup.session, "Young turn."])
    const turns = setup.standin.messages.filter((request) => carries(request, "Young turn."))
    expect(turns).toHaveLength(1)
    const onlyTurn = turns[0]
    if (onlyTurn === undefined) throw new Error("expected Young turn.")
    // Proves the Stop hook ran after the turn and read Dispatch rather than failing silently.
    const stopReads = setup.standin.openAsks.filter((read) => read.index > onlyTurn.index)
    expect(stopReads).toHaveLength(1)
    expect(stopReads[0]?.path).toBe(`/api/v1/asks/open?author_session=${setup.session}`)
  })
})
