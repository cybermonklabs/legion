import { describe, expect, test } from "bun:test"
import { mkdirSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import {
  codexInboxDirectory,
  discardWaiting,
  HOOK_CONTEXT_MAX_BYTES,
  inboxContext,
  inboxDeliveries,
  putInbox,
  QUEUED_UNDER_REUSED_ID,
  recordFollowing,
  recordQueued,
  startContext,
  takeInbox,
  takenBy,
} from "../src/codex/codex-inbox"
import { codexFixtureCommand, FIXTURE_CODEX_THREAD } from "./codex-launch-fixture"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const root = temporaryDirectory("codex-inbox")
let count = 0
const SESSION = "session/1"
function pluginState(): string {
  return join(root, String(count++))
}
function inbox(state: string = pluginState()): string {
  const directory = codexInboxDirectory(state, SESSION)
  mkdirSync(directory, { recursive: true })
  return directory
}

function waitingLines(directory: string): number {
  try {
    return readdirSync(join(directory, "waiting")).length
  } catch {
    return 0
  }
}

function rolloutOf(directory: string): string {
  return join(directory, "rollout.jsonl")
}

describe("the Codex inbox", () => {
  test("a message is taken once, by whichever taker renames it first, oldest first", async () => {
    const directory = inbox()
    const first = await putInbox(directory, { content: "one" })
    const second = await putInbox(directory, { content: "two", eventId: "ev-2" })
    expect(await takenBy(directory, first)).toBeUndefined()
    const hook = await takeInbox(directory, "hook")
    expect(hook.map(({ item }) => item)).toEqual([
      { content: "one" },
      { content: "two", eventId: "ev-2" },
    ])
    expect(await takeInbox(directory, "server")).toEqual([])
    expect(await takenBy(directory, first)).toBe("hook")
    expect(await takenBy(directory, second)).toBe("hook")
  })

  test("a hook takes only what fits under Codex's cap, and leaves the rest waiting in order", async () => {
    const directory = inbox()
    await putInbox(directory, { content: "short one" })
    const long = await putInbox(directory, { content: "x".repeat(HOOK_CONTEXT_MAX_BYTES) })
    const after = await putInbox(directory, { content: "short two" })
    const hook = await takeInbox(directory, "hook", HOOK_CONTEXT_MAX_BYTES)
    expect(hook.map(({ item }) => item.content)).toEqual(["short one"])
    expect(Buffer.byteLength(inboxContext(hook.map(({ item }) => item)))).toBeLessThanOrEqual(
      HOOK_CONTEXT_MAX_BYTES,
    )
    expect(await takenBy(directory, long)).toBeUndefined()
    expect(await takenBy(directory, after)).toBeUndefined()
    const server = await takeInbox(directory, "server")
    expect(server.map(({ item }) => item.content)).toEqual([
      "x".repeat(HOOK_CONTEXT_MAX_BYTES),
      "short two",
    ])
  })

  test("a server that binds drops the lines an earlier one left, except those it waits on", async () => {
    const directory = inbox()
    const left = await putInbox(directory, { content: "left behind" })
    const mine = await putInbox(directory, { content: "this process's" })
    expect(await discardWaiting(directory, (name) => name === mine)).toBe(1)
    expect((await takeInbox(directory, "hook")).map(({ name }) => name)).toEqual([mine])
    expect(await takenBy(directory, left)).toBeUndefined()
    expect(await discardWaiting(join(root, "missing"))).toBe(0)
  })

  test("the session id is one path segment, whatever it holds", () => {
    expect(codexInboxDirectory("/state", "a/../b")).toBe("/state/codex-inbox/a%2F..%2Fb")
  })

  test("an empty or missing inbox yields nothing", async () => {
    expect(await takeInbox(join(root, "missing"), "hook")).toEqual([])
  })

  test("the hook's context quotes every message whole, in order", () => {
    expect(inboxContext([{ content: "one" }, { content: "two\nlines" }])).toBe(
      "Messages delivered to this session while it worked (Envoy, through the Envoy plugin):\n\none\n\ntwo\nlines",
    )
  })

  test("the hook's take keeps the messages of the context it hands Codex, and the server's take keeps none", async () => {
    const state = pluginState()
    const directory = inbox(state)
    await putInbox(directory, { content: "one", dispatchMessageId: "m1" })
    await putInbox(directory, { content: "envoy:\n  message: two", eventId: "ev-2" })
    const taken = (await takeInbox(directory, "hook")).map(({ item }) => item)
    const context = inboxContext(taken)
    const deliveries = inboxDeliveries(state, SESSION)
    expect(deliveries.context(context, 0)).toEqual([
      { content: "one", dispatchMessageId: "m1" },
      { content: "envoy:\n  message: two", eventId: "ev-2" },
    ])
    expect(deliveries.context(`${context} `, 0)).toBeUndefined()
    await putInbox(directory, { content: "three" })
    const swept = (await takeInbox(directory, "server")).map(({ item }) => item)
    expect(deliveries.context(inboxContext(swept), 0)).toBeUndefined()
    expect(inboxDeliveries(pluginState(), SESSION).context(context, 0)).toBeUndefined()
  })

  test("a line the plugin queued is named by its record under the line's very client id, and no other line of the same words, nor a later one under that id", () => {
    const state = pluginState()
    const directory = inbox(state)
    const first = Bun.randomUUIDv7()
    const second = Bun.randomUUIDv7()
    recordQueued(directory, first, "yes", { content: "yes", dispatchMessageId: "first" })
    recordQueued(directory, second, "yes", { content: "yes", dispatchMessageId: "second" })
    const deliveries = inboxDeliveries(state, SESSION)
    expect(deliveries.queued("yes", first, 0)).toEqual({ dispatchMessageId: "first" })
    expect(deliveries.queued("yes", second, 100)).toEqual({ dispatchMessageId: "second" })
    const handRun = `${first.slice(0, 15)}000-8000-000000000000`
    for (const [index, clientId] of [
      handRun,
      "8b73ada1-99dd-4315-9f41-a8da79cae2a5",
      undefined,
    ].entries()) {
      expect(deliveries.queued("yes", clientId, 200 + index)).toBeUndefined()
    }
    const cut = Bun.randomUUIDv7()
    recordQueued(directory, cut, "cut start", { content: "the whole text", eventId: "ev" })
    expect(deliveries.queued("cut start", cut, 300)).toEqual({ cut: true, eventId: "ev" })
    expect(deliveries.queued("no", first, 400)).toBe(QUEUED_UNDER_REUSED_ID)
    expect(deliveries.queued("yes", first, 500)).toBe(QUEUED_UNDER_REUSED_ID)
    expect(deliveries.queued("yes", first, 0)).toEqual({ dispatchMessageId: "first" })
    expect(deliveries.queued("yes", first, 500)).toBe(QUEUED_UNDER_REUSED_ID)
  })

  test("a record by the digest of a line's words and a window of time names nothing", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const at = Date.now()
    const digest = new Bun.CryptoHasher("sha256").update("yes").digest("hex")
    mkdirSync(join(directory, "sent"), { recursive: true })
    await Bun.write(
      join(directory, "sent", `${digest}.json`),
      JSON.stringify({ sent: [{ at, dispatchMessageId: "guessed" }] }),
    )
    const time = (at + 40).toString(16).padStart(12, "0")
    const madeInTheRun = `${time.slice(0, 8)}-${time.slice(8)}-7d5e-9a41-6c0e3b2f8a17`
    expect(inboxDeliveries(state, SESSION).queued("yes", madeInTheRun, 0)).toBeUndefined()
  })

  test("a digest-indexed receipt identifies only the original client ID, even after restart", () => {
    const state = pluginState()
    const directory = join(inbox(state), "sent")
    const digest = new Bun.CryptoHasher("sha256").update("yes").digest("hex")
    const clientId = Bun.randomUUIDv7()
    const take = { sessionId: SESSION, messageId: "original" }
    mkdirSync(directory, { recursive: true })
    writeFileSync(join(directory, `${digest}.json`), JSON.stringify({
      sent: [{ dispatchMessageId: "guessed" }, { clientId, dispatchMessageId: "original", take }],
    }))
    const reader = inboxDeliveries(state, SESSION)
    expect(reader.queued("yes", Bun.randomUUIDv7(), 10)).toBeUndefined()
    expect(reader.queued("yes", clientId, 20)).toEqual({ dispatchMessageId: "original", take })
    expect(reader.queued("yes", clientId, 30)).toBe(QUEUED_UNDER_REUSED_ID)
    expect(inboxDeliveries(state, SESSION).queued("yes", clientId, 20)).toEqual({
      dispatchMessageId: "original", take,
    })
  })

  test("old records without client IDs never credit a later hand-run queue with identical text", () => {
    const state = pluginState()
    const queued = join(state, "turns", "thread%2F1.queued")
    mkdirSync(queued, { recursive: true })
    for (const [order, afterByte, messageId] of [
      [0, 200, "send-1"],
      [1, 250, "send-2"],
    ] as const) {
      writeFileSync(
        join(queued, `${crypto.randomUUID()}.json`),
        JSON.stringify({
          argument: "Words W",
          afterByte,
          order,
          take: { sessionId: "thread/1", messageId },
        }),
      )
    }
    const v7 = (): string => Bun.randomUUIDv7()
    const deliveries = inboxDeliveries(state, "thread/1")
    const handRun = v7()
    expect(deliveries.queued("Words W", handRun, 100)).toBeUndefined()
    expect(deliveries.queued("Other words", v7(), 260)).toBeUndefined()
    expect(deliveries.queued("Words W", v7(), 300)).toBeUndefined()
    expect(deliveries.queued("  Words W  ", v7(), 400)).toBeUndefined()
    expect(deliveries.queued("Words W", v7(), 500)).toBeUndefined()
    expect(deliveries.queued("Words W", handRun, 100)).toBeUndefined()
    const typed = inboxDeliveries(state, "thread/1")
    expect(typed.queued("Words W", "8b73ada1-99dd-4315-9f41-a8da79cae2a5", 300)).toBeUndefined()
    expect(typed.queued("Words W", v7(), 400)).toBeUndefined()
    writeFileSync(join(queued, "malformed.json"), JSON.stringify({ argument: "Words W" }))
    expect(inboxDeliveries(state, "thread/1").queued("Words W", v7(), 300)).toBeUndefined()
  })

  test("the record of following covers the times the plugin followed the session", () => {
    const state = pluginState()
    const end = recordFollowing(inbox(state), "started-1", 1_000)
    const open = inboxDeliveries(
      state,
      SESSION,
      (pid, started) => pid === process.pid && started === "started-1",
    )
    expect(open.followed(999)).toBe(false)
    expect(open.followed(1_000)).toBe(true)
    expect(open.followed(Date.now())).toBe(true)
    expect(inboxDeliveries(state, SESSION).followed(Date.now())).toBe(false)
    end()
    const ended = Date.now()
    const closed = inboxDeliveries(state, SESSION, () => true)
    expect(closed.followed(1_000)).toBe(true)
    expect(closed.followed(ended + 60_000)).toBe(false)
    expect(inboxDeliveries(pluginState(), SESSION, () => true).followed(1_000)).toBe(false)
  })

  test("a hook context is named from its record, else from the run of taken files whose context it is", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const first = { content: "first", eventId: "ev-1" }
    const second = { content: "second", dispatchMessageId: "m-2" }
    const third = { content: "third", eventId: "ev-3" }
    for (const item of [first, second, third]) await putInbox(directory, item)
    expect(
      (await takeInbox(directory, "hook", undefined, false, rolloutOf(directory))).map(
        ({ item }) => item,
      ),
    ).toEqual([first, second, third])
    const context = inboxContext([first, second, third])
    expect(inboxDeliveries(state, SESSION).context(context, 0)).toEqual([first, second, third])
    rmSync(join(directory, "contexts"), { recursive: true })
    const unrecorded = inboxDeliveries(state, SESSION)
    expect(unrecorded.context(context, 0)).toEqual([first, second, third])
    expect(unrecorded.context(inboxContext([second, third]), 100)).toEqual([second, third])
    expect(unrecorded.context(inboxContext([first, third]), 200)).toBeUndefined()
    expect(unrecorded.context(inboxContext([{ content: "never taken" }]), 300)).toBeUndefined()
  })
})

describe("a SessionStart context", () => {
  test("one under Codex's cap is handed whole and recorded as the plugin's own", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const text = "Dispatch notes for this session."
    expect(await startContext(directory, text, rolloutOf(directory))).toBe(text)
    expect(inboxDeliveries(state, SESSION).context(text, 0)).toBe("start")
    expect(waitingLines(directory)).toBe(0)
  })

  test("one written while the followed rollout is away from its path keeps no record, so no earlier context of its words takes the plugin's sender", async () => {
    const state = pluginState()
    const directory = inbox(state)
    recordFollowing(directory, "started-1", 1_000)
    const text = "Dispatch notes for this session."
    expect(await startContext(directory, text, rolloutOf(directory))).toBe(text)
    expect(inboxDeliveries(state, SESSION).context(text, 0)).toBeUndefined()
  })

  test("one past Codex's cap hands the start that fits, and the rest reaches the session as a later line, whole", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const lines = Array.from({ length: 400 }, (_, index) => `- ask ${index}: Ship it? ✓ «done»`)
    const text = lines.join("\n")
    expect(Buffer.byteLength(text)).toBeGreaterThan(HOOK_CONTEXT_MAX_BYTES)
    const context = await startContext(directory, text, rolloutOf(directory))
    expect(Buffer.byteLength(context)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
    expect(inboxDeliveries(state, SESSION).context(context, 0)).toBe("start")
    expect(await discardWaiting(directory)).toBe(0)
    const [rest, ...more] = await takeInbox(directory, "server")
    expect(more).toEqual([])
    expect(rest?.item.start).toBe(true)
    const shown = context.slice(0, context.lastIndexOf("\n\n"))
    expect(`${shown}\n${rest?.item.content}`).toBe(text)
  })

  test("one past Codex's cap whose record cannot be kept still hands the start that fits, with the rest waiting", async () => {
    const directory = inbox()
    writeFileSync(join(directory, "contexts"), "not a directory")
    const text = Array.from({ length: 2_000 }, (_, index) => `- ask ${index}`).join("\n")
    expect(Buffer.byteLength(text)).toBeGreaterThan(HOOK_CONTEXT_MAX_BYTES)
    const context = await startContext(directory, text, rolloutOf(directory))
    expect(Buffer.byteLength(context)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
    const rest = await takeInbox(directory, "server")
    expect(
      [context.slice(0, context.lastIndexOf("\n\n")), ...rest.map(({ item }) => item.content)].join(
        "\n",
      ),
    ).toBe(text)
  })

  test("one far past Codex's cap leaves the rest as lines that each fit one hook's context", async () => {
    const directory = inbox()
    const text = Array.from({ length: 4_000 }, (_, index) => `- ask ${index}`).join("\n")
    const context = await startContext(directory, text)
    const lines = (await takeInbox(directory, "server")).map(({ item }) => item)
    expect(lines.length).toBeGreaterThan(1)
    for (const line of lines) {
      expect(Buffer.byteLength(inboxContext([line]))).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
    }
    const shown = context.slice(0, context.lastIndexOf("\n\n"))
    expect([shown, ...lines.map((line) => line.content)].join("\n")).toBe(text)
  })

  test("the SessionStart hook's open-asks summary past Codex's cap reaches the session whole by its next prompt, with Envoy off and no tool call", async () => {
    const home = inbox()
    const pluginData = join(home, "plugin-data")
    const questions = Array.from({ length: 120 }, (_, index) => `Ship bundle number ${index}?`)
    const dispatch = Bun.serve({
      port: 0,
      fetch: () =>
        Response.json({
          as_of: "2026-12-18T00:00:00Z",
          asks: questions.map((question, index) => ({
            age_seconds: 86_400,
            created_at: "2026-12-17T00:00:00Z",
            human_replied: false,
            id: `ask-${index}`,
            kind: "decision",
            last_reply: null,
            owner: { issue: { key: `LEGION-${index}`, title: "Bundle" } },
            priority: 1,
            question,
            ref: `/issues/LEGION-${index}#ask-${index}`,
            urgency: "med",
            waiting_on: "human",
          })),
          count: questions.length,
          opened_since: false,
          session_id: FIXTURE_CODEX_THREAD,
          waiting_on_agent: 0,
          waiting_on_human: questions.length,
        }),
    })
    const run = async (hook: string, args: string[], input: object): Promise<string> => {
      const launch = codexFixtureCommand(
        home,
        [process.execPath, join(import.meta.dir, "..", "hooks", hook), ...args],
        {
          ...NO_TRANSPILER_CACHE,
          DISPATCH_TOKEN: fixtureSecret("dsp"),
          DISPATCH_URL: `http://127.0.0.1:${dispatch.port}`,
          HOME: home,
          PATH: process.env["PATH"] ?? "",
          PLUGIN_DATA: pluginData,
        },
      )
      const child = Bun.spawn([launch.command, ...launch.args], {
          env: launch.env,
          stderr: "pipe",
          stdin: new TextEncoder().encode(JSON.stringify(input)),
          stdout: "pipe",
      })
      const [output] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
      return output
    }
    try {
      const rollout = rolloutOf(home)
      writeFileSync(rollout, `${"x".repeat(99)}\n`)
      const start = (
        await run("codex-hook.ts", ["session-start"], {
          cwd: home,
          session_id: FIXTURE_CODEX_THREAD,
          transcript_path: rollout,
        })
      ).trim()
      expect(Buffer.byteLength(start)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
      const session = codexInboxDirectory(pluginData, FIXTURE_CODEX_THREAD)
      expect(inboxDeliveries(pluginData, FIXTURE_CODEX_THREAD).context(start, 0)).toBeUndefined()
      expect(inboxDeliveries(pluginData, FIXTURE_CODEX_THREAD).context(start, 100)).toBe("start")
      const prompt = JSON.parse(
        await run("codex-tool-hook.ts", [], {
          hook_event_name: "UserPromptSubmit",
          prompt: "next",
          session_id: FIXTURE_CODEX_THREAD,
          transcript_path: rollout,
        }),
      )
      expect(prompt.hookSpecificOutput.hookEventName).toBe("UserPromptSubmit")
      const rest: string = prompt.hookSpecificOutput.additionalContext
      expect(Buffer.byteLength(rest)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
      expect(inboxDeliveries(pluginData, FIXTURE_CODEX_THREAD).context(rest, 100)).toMatchObject([{ start: true }])
      for (const question of questions) expect(`${start}\n${rest}`).toContain(question)
      expect(waitingLines(session)).toBe(0)
    } finally {
      dispatch.stop(true)
    }
  })
})
