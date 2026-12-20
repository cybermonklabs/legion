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
import { queuedTakesDirectory } from "../src/taken-messages"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

const root = temporaryDirectory("codex-inbox")
let count = 0
/** The session every inbox here belongs to. */
const SESSION = "session/1"
/** A plugin state directory of a test's own. */
function pluginState(): string {
  return join(root, String(count++))
}
/** The inbox of `SESSION` under the plugin state directory `state`. */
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

/** The rollout a test's hook is handed for the session of the inbox `directory`
 *  (`transcript_path`): none is written, so a record binds to its first byte. */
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

  // The transcript reader names the rows of a hook context from what the hook's take kept, by the
  // context's very text, and nothing else is kept as one.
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

  // The plugin gives each line it queues a version-7 client id of its own and keeps the line's
  // record under that id before the queue starts, so a line is named by its very id and by
  // nothing else: not by its words, and not by when its id was made. A program in the session
  // can read the id from the rollout and queue the same words under it, so the record names the
  // first line it fits and no later one.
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
    // A hand-run `codex queue` of the same words, its id made in the very same millisecond.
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
    // A program that queues its own words under an id the plugin gave a line reused the id, and
    // so did one that queues the line's very words under it again.
    expect(deliveries.queued("no", first, 400)).toBe(QUEUED_UNDER_REUSED_ID)
    expect(deliveries.queued("yes", first, 500)).toBe(QUEUED_UNDER_REUSED_ID)
    // Asked of again, as a page of earlier turns does, each row gets the answer it got first.
    expect(deliveries.queued("yes", first, 0)).toEqual({ dispatchMessageId: "first" })
    expect(deliveries.queued("yes", first, 500)).toBe(QUEUED_UNDER_REUSED_ID)
  })

  // An earlier release kept each line it handed `codex queue` under the digest of its words and
  // the time the run started, and named a row by those: a guess from the text. Such a line has
  // no record that names it now.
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

  // `main`'s plugin kept, for each line it handed `codex queue` with a take, the argument, the
  // rollout's size before the run and the record's place, and named rows by its own rule: each
  // user row in the rollout's order takes the first record by place, not yet taken, kept no later
  // than the row's first byte, whose argument has the row's comparable lines.
  test("the records of main's plugin name a row by their position and order, never by words alone", () => {
    const state = pluginState()
    const queued = queuedTakesDirectory(state, "thread/1")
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
    // The hand-run line of the same words, written before either record was kept.
    const handRun = v7()
    expect(deliveries.queued("Words W", handRun, 100)).toBeUndefined()
    expect(deliveries.queued("Other words", v7(), 260)).toBeUndefined()
    const take = (messageId: string) => ({
      dispatchMessageId: messageId,
      take: { messageId, sessionId: "thread/1" },
    })
    const sendOne = v7()
    expect(deliveries.queued("Words W", sendOne, 300)).toEqual(take("send-1"))
    expect(deliveries.queued("  Words W  ", v7(), 400)).toEqual(take("send-2"))
    expect(deliveries.queued("Words W", v7(), 500)).toBeUndefined()
    // Asked of again, as a page of earlier turns does, each row gets the answer it got first.
    expect(deliveries.queued("Words W", handRun, 100)).toBeUndefined()
    expect(deliveries.queued("Words W", sendOne, 300)).toEqual(take("send-1"))
    // A typed row takes a record by that rule too, and stays the person's own: no record names a
    // line with a version-4 id.
    const typed = inboxDeliveries(state, "thread/1")
    expect(typed.queued("Words W", "8b73ada1-99dd-4315-9f41-a8da79cae2a5", 300)).toBeUndefined()
    expect(typed.queued("Words W", v7(), 400)).toEqual(take("send-2"))
    // A malformed record leaves every record of the thread unread, as main's plugin did.
    writeFileSync(join(queued, "malformed.json"), JSON.stringify({ argument: "Words W" }))
    expect(inboxDeliveries(state, "thread/1").queued("Words W", v7(), 300)).toBeUndefined()
  })

  // The plugin keeps when it followed a session with the session's delivery records: from its
  // start to the end it records, or, while it has recorded none, for as long as its process runs.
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

  // A run of the hook of `main`'s plugin left the files it took in `taken/` and kept no record
  // of the context: the context the plugin would write for a run of those files, in their order,
  // is the rollout's, and that run names its messages.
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

  // The plugin follows only a rollout it found, so a record of following says the rollout was
  // there: missing from its path now, it has moved away, and where it ends is unknown. Bound to
  // byte 0, the record would name an earlier context of the same words that another writer put
  // in, and leave the plugin's own context with none.
  test("one written while the followed rollout is away from its path keeps no record, so no earlier context of its words takes the plugin's sender", async () => {
    const state = pluginState()
    const directory = inbox(state)
    recordFollowing(directory, "started-1", 1_000)
    const text = "Dispatch notes for this session."
    expect(await startContext(directory, text, rolloutOf(directory))).toBe(text)
    expect(inboxDeliveries(state, SESSION).context(text, 0)).toBeUndefined()
  })

  // Past the cap Codex would hand the model a preview and a file path in place of the text, so the
  // hook hands it the start that fits and the rest reaches the session as a later line.
  test("one past Codex's cap hands the start that fits, and the rest reaches the session as a later line, whole", async () => {
    const state = pluginState()
    const directory = inbox(state)
    const lines = Array.from({ length: 400 }, (_, index) => `- ask ${index}: Ship it? ✓ «done»`)
    const text = lines.join("\n")
    expect(Buffer.byteLength(text)).toBeGreaterThan(HOOK_CONTEXT_MAX_BYTES)
    const context = await startContext(directory, text, rolloutOf(directory))
    expect(Buffer.byteLength(context)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
    expect(inboxDeliveries(state, SESSION).context(context, 0)).toBe("start")
    // A server that binds keeps the line: no Envoy frame sends it again.
    expect(await discardWaiting(directory)).toBe(0)
    const [rest, ...more] = await takeInbox(directory, "server")
    expect(more).toEqual([])
    expect(rest?.item.start).toBe(true)
    const shown = context.slice(0, context.lastIndexOf("\n\n"))
    expect(`${shown}\n${rest?.item.content}`).toBe(text)
  })

  // The context goes out cut with its rest waiting though its record is not kept: handing Codex
  // the whole text as well would give the session the rest twice.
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

  // A rest longer than one hook's context goes in as lines that each fit one.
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

  // The session gets the rest at its next prompt at the latest, through the UserPromptSubmit hook,
  // with no server to queue it (Envoy off) and no tool call for PostToolUse to follow.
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
          session_id: "s-1",
          waiting_on_agent: 0,
          waiting_on_human: questions.length,
        }),
    })
    const run = async (hook: string, args: string[], input: object): Promise<string> => {
      const child = Bun.spawn(
        [process.execPath, join(import.meta.dir, "..", "hooks", hook), ...args],
        {
          env: {
            ...NO_TRANSPILER_CACHE,
            DISPATCH_TOKEN: fixtureSecret("dsp"),
            DISPATCH_URL: `http://127.0.0.1:${dispatch.port}`,
            HOME: home,
            PATH: process.env["PATH"] ?? "",
            PLUGIN_DATA: pluginData,
          },
          stderr: "pipe",
          stdin: new TextEncoder().encode(JSON.stringify(input)),
          stdout: "pipe",
        },
      )
      const [output] = await Promise.all([
        new Response(child.stdout).text(),
        new Response(child.stderr).text(),
        child.exited,
      ])
      return output
    }
    try {
      // The rollout the session has written before its start context, which binds its record.
      const rollout = rolloutOf(home)
      writeFileSync(rollout, `${"x".repeat(99)}\n`)
      const start = (
        await run("codex-hook.ts", ["session-start"], {
          cwd: home,
          session_id: "s-1",
          transcript_path: rollout,
        })
      ).trim()
      expect(Buffer.byteLength(start)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
      const session = codexInboxDirectory(pluginData, "s-1")
      expect(inboxDeliveries(pluginData, "s-1").context(start, 0)).toBeUndefined()
      expect(inboxDeliveries(pluginData, "s-1").context(start, 100)).toBe("start")
      const prompt = JSON.parse(
        await run("codex-tool-hook.ts", [], {
          hook_event_name: "UserPromptSubmit",
          prompt: "next",
          session_id: "s-1",
          transcript_path: rollout,
        }),
      )
      expect(prompt.hookSpecificOutput.hookEventName).toBe("UserPromptSubmit")
      const rest: string = prompt.hookSpecificOutput.additionalContext
      expect(Buffer.byteLength(rest)).toBeLessThanOrEqual(HOOK_CONTEXT_MAX_BYTES)
      expect(inboxDeliveries(pluginData, "s-1").context(rest, 100)).toMatchObject([{ start: true }])
      for (const question of questions) expect(`${start}\n${rest}`).toContain(question)
      expect(waitingLines(session)).toBe(0)
    } finally {
      dispatch.stop(true)
    }
  })
})
