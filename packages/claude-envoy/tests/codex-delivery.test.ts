import { afterEach, describe, expect, mock, spyOn, test } from "bun:test"
import { mkdirSync, readdirSync, rmSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import { fixtureSecret } from "@legion/test-fixtures/fixture-secret"
import { temporaryDirectory } from "@legion/test-fixtures/temporary-directories"
import { type CodexDelivery, createCodexDelivery } from "../src/codex/codex-delivery"
import * as codexInbox from "../src/codex/codex-inbox"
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
import { settled } from "./channel-session-harness"
import { NO_TRANSPILER_CACHE } from "./transpiler-cache"

/** The inbox module's own functions, taken before any test spies on them, so a spy calls these
 *  and never another spy left in place. */
const { putInbox: realPutInbox, takeInbox: realTakeInbox, takenBy: realTakenBy } = codexInbox

const root = temporaryDirectory("codex-delivery")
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

/**
 * Waits until a line waits in `directory`'s inbox, the point a write made during a turn reaches
 * once its file is in place. A fixed sleep stood here, and under load the file was not in place by
 * its end. Polled on the real clock: the file is the write's own filesystem work, which no fake
 * clock advances. Fails after 10 s, well inside the test's own timeout, naming what it waited for.
 */
async function untilWaiting(directory: string): Promise<void> {
  const deadline = performance.now() + 10_000
  while (waitingLines(directory) === 0) {
    if (performance.now() > deadline) throw new Error(`no line waited in ${directory} within 10 s`)
    await Bun.sleep(5)
  }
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

describe("createCodexDelivery", () => {
  function harness(
    directory: string,
    failQueue = false,
    pollMs = 10,
    synchronize?: () => Promise<() => boolean>,
  ) {
    const queued: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      sessionId: () => "session/1",
      pollMs,
      ...(synchronize === undefined ? {} : { synchronize }),
      queue: async ({ content }) => {
        if (failQueue) throw new Error("codex queue exited 1")
        queued.push(content)
      },
      warn: () => undefined,
    })
    return { delivery, queued }
  }

  // Every spy on the inbox module ends with its test, one that timed out included: a `finally`
  // does not run after a timeout, and a spy left in place would wrap the next test's writes.
  afterEach(() => mock.restore())

  /**
   * Runs `between` once inside the next inbox write a delivery makes, before that write returns:
   * once its line is in place (`landed`), the moment a sweep or stop() can first see the line, or
   * before the line is written at all. A write puts its line with the inbox module's `putInbox`, so
   * the spy wraps that. Answers once the line is in place and `between` has run.
   */
  function duringPut(landed: boolean, between: () => unknown): Promise<void> {
    const ran = Promise.withResolvers<void>()
    spyOn(codexInbox, "putInbox").mockImplementation(async (...args) => {
      if (!landed) await between()
      const name = await realPutInbox(...args)
      if (landed) await between()
      ran.resolve()
      return name
    })
    return ran.promise
  }

  /**
   * Writes two frames the way the session's listener does, the second once the first settled, and
   * records how each settled in `outcomes` as it settles: a handler is on each write from the
   * start, so a refusal is never an unhandled error. Answers once both settled.
   */
  function twoFrames(delivery: CodexDelivery, outcomes: string[]): Promise<void> {
    const record = (name: string, write: Promise<void>) =>
      write.then(
        () => void outcomes.push(`${name} resolved`),
        (error: unknown) => void outcomes.push(`${name} refused: ${String(error)}`),
      )
    return record("first", delivery.deliver({ content: "first" })).then(() =>
      record("next", delivery.deliver({ content: "next" })),
    )
  }

  test("an idle session takes a line through codex queue at once", async () => {
    const { delivery, queued } = harness(inbox())
    await delivery.deliver({ content: "hello" })
    expect(queued).toEqual(["hello"])
    delivery.stop()
  })

  test("during a turn the line waits until the hook takes it, and is never queued as well", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    let done = false
    const written = delivery.deliver({ content: "mid-turn", dispatchMessageId: "m1" }).then(() => {
      done = true
    })
    await untilWaiting(directory)
    expect(done).toBe(false)
    expect((await takeInbox(directory, "hook")).map(({ item }) => item)).toEqual([
      { content: "mid-turn", dispatchMessageId: "m1" },
    ])
    await written
    await delivery.turnEnded()
    expect(queued).toEqual([])
    delivery.stop()
  })

  test("a line no tool call took goes to codex queue when the turn ends", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const written = delivery.deliver({ content: "late" })
    await untilWaiting(directory)
    expect(queued).toEqual([])
    await delivery.turnEnded()
    await written
    expect(queued).toEqual(["late"])
    delivery.stop()
  })

  test("a replayed turn end leaves a newer running turn's card for the hook", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    const landed = Promise.withResolvers<void>()
    const put = duringPut(true, landed.resolve)
    // If the old end tries to sweep, make it look only once the newer turn's card is in place.
    // A correct sweep skips that newer running turn instead of taking its card.
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server") await landed.promise
      return realTakeInbox(...args)
    })
    const ended = delivery.turnEnded()
    delivery.turnStarted()
    const written = delivery.deliver({ content: "new turn's card", dispatchMessageId: "new" })
    written.catch(() => undefined)
    try {
      await put
      await ended
      expect(queued).toEqual([])
      expect((await realTakeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
        "new turn's card",
      ])
      await delivery.turnEnded()
      await written
      expect(queued).toEqual([])
    } finally {
      await delivery.stop()
    }
  })

  test("a delivery waits behind an older sweep already taking the inbox before writing its card", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory, false, 3_600_000)
    const landed = Promise.withResolvers<void>()
    let landing: Promise<string> | undefined
    spyOn(codexInbox, "putInbox").mockImplementation((...args) => {
      landing = realPutInbox(...args).then((name) => {
        landed.resolve()
        return name
      })
      return landing
    })
    let written: Promise<void> | undefined
    let interleaved = false
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server" && !interleaved) {
        interleaved = true
        // This sweep passed its idle check already. Start the new turn and request its card
        // inside the take, before it lists the waiting files. If the write starts inside this
        // old sweep, finish that filesystem write first so the wrong take is deterministic.
        delivery.turnStarted()
        written = delivery.deliver({ content: "after the old sweep" })
        written.catch(() => undefined)
        await landing
      }
      return realTakeInbox(...args)
    })
    try {
      await delivery.turnEnded()
      await landed.promise
      expect(queued).toEqual([])
      expect((await realTakeInbox(directory, "hook")).map(({ item }) => item.content)).toEqual([
        "after the old sweep",
      ])
      await delivery.turnEnded()
      await written
      expect(queued).toEqual([])
    } finally {
      await delivery.stop()
    }
  })

  test("a codex queue failure rejects the write, so the frame is sent again", async () => {
    const idle = harness(inbox(), true)
    await expect(idle.delivery.deliver({ content: "x" })).rejects.toThrow("codex queue exited 1")
    await idle.delivery.stop()
    const directory = inbox()
    const busy = harness(directory, true)
    busy.delivery.turnStarted()
    const written = busy.delivery.deliver({ content: "y" })
    // A handler is on the write from the start: its rejection lands while turnEnded's sweep runs,
    // and one with no handler by then is an unhandled error under Bun. (`expect(written).rejects`
    // here would not do: Bun runs it at once and spins until the promise settles.)
    const outcome = written.then(
      () => new Error("the write resolved"),
      (error: unknown) => error,
    )
    await untilWaiting(directory)
    await busy.delivery.turnEnded()
    expect(String(await outcome)).toContain("codex queue exited 1")
    await busy.delivery.stop()
  })

  test("after /new a line waiting for the old session is queued for the new one", async () => {
    const base = join(root, String(count++))
    let session = "old"
    const queued: string[] = []
    const delivery = createCodexDelivery({
      inboxDirectory: (id) => codexInboxDirectory(base, id),
      pollMs: 10,
      queue: async ({ content }) => {
        queued.push(`${session}:${content}`)
      },
      sessionId: () => session,
      warn: () => undefined,
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "waiting" })
    await untilWaiting(codexInboxDirectory(base, "old"))
    session = "new"
    await delivery.rebind()
    await written
    expect(queued).toEqual(["new:waiting"])
    delivery.stop()
  })

  test("a sweep that fails is tried again, and the write still settles", async () => {
    const directory = inbox()
    const queued: string[] = []
    const warnings: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 10,
      queue: async ({ content }) => {
        queued.push(content)
      },
      sessionId: () => "session/1",
      warn: (text) => warnings.push(text),
    })
    delivery.turnStarted()
    const written = delivery.deliver({ content: "late" })
    await untilWaiting(directory)
    const blocker = join(directory, "queued")
    await Bun.write(blocker, "not a directory")
    await delivery.turnEnded()
    expect(warnings.some((text) => text.includes("could not be swept"))).toBe(true)
    expect(queued).toEqual([])
    failures -= 1
    await Bun.file(blocker).delete()
    await written
    expect(queued).toEqual(["late"])
    expect(failures).toBe(0)
    delivery.stop()
  })

  // A line that no write waits on, such as the rest of a SessionStart context, has no frame that
  // brings it again. The lines after it wait with it: queued now, they would reach the session
  // before it.
  test("a waiting line no write waits on whose queue fails waits again for the next sweep, with every line after it", async () => {
    const directory = inbox()
    const names = [
      await putInbox(directory, { content: "the rest", start: true }, "0-rest.start.json"),
      await putInbox(
        directory,
        { content: "the rest, continued", start: true },
        "1-rest.start.json",
      ),
    ]
    const queued: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 3_600_000,
      queue: async ({ content }) => {
        if (failures-- > 0) throw new Error("codex queue exited 1")
        queued.push(content)
      },
      sessionId: () => SESSION,
      warn: () => undefined,
    })
    try {
      await delivery.turnEnded()
      expect(queued).toEqual([])
      for (const name of names) expect(await takenBy(directory, name)).toBeUndefined()
      await delivery.turnEnded()
      expect(queued).toEqual(["the rest", "the rest, continued"])
    } finally {
      await delivery.stop()
    }
  })

  /** A delivery of the inbox `directory` that holds two lines no write waits on, the rest of a
   *  SessionStart context, whose first queue fails and then puts a file where the waiting lines'
   *  directory was, so neither line can go back to wait. */
  async function strandedLines(directory: string) {
    await putInbox(directory, { content: "the rest", start: true }, "0-rest.start.json")
    await putInbox(directory, { content: "the rest, continued", start: true }, "1-rest.start.json")
    const waiting = join(directory, "waiting")
    const queued: string[] = []
    const warnings: string[] = []
    let failures = 1
    const delivery = createCodexDelivery({
      inboxDirectory: () => directory,
      pollMs: 3_600_000,
      queue: async ({ content }) => {
        if (failures-- > 0) {
          rmSync(waiting, { recursive: true })
          writeFileSync(waiting, "not a directory")
          throw new Error("codex queue exited 1")
        }
        queued.push(content)
      },
      sessionId: () => SESSION,
      warn: (text) => warnings.push(text),
    })
    await delivery.turnEnded()
    return { delivery, queued, unblock: () => rmSync(waiting), warnings }
  }

  // No frame brings such a line again, so a put-back that fails keeps it, and the lines after it
  // wait behind it.
  test("a waiting line no write waits on whose queue and put-back both fail is kept, and the next sweep queues it before every line after it", async () => {
    const directory = inbox()
    const { delivery, queued, unblock, warnings } = await strandedLines(directory)
    try {
      expect(queued).toEqual([])
      expect(warnings.filter((text) => text.includes("kept to wait again"))).toHaveLength(2)
      await delivery.turnEnded()
      expect(queued).toEqual([])
      unblock()
      await delivery.turnEnded()
      expect(queued).toEqual(["the rest", "the rest, continued"])
    } finally {
      await delivery.stop()
    }
  })

  test("a stop puts a kept line back to wait for the session's next server, and says it is lost where it cannot", async () => {
    const back = inbox()
    const kept = await strandedLines(back)
    kept.unblock()
    await kept.delivery.stop()
    expect(waitingLines(back)).toBe(2)
    expect(kept.warnings.some((text) => text.includes("are lost"))).toBe(false)

    const lost = await strandedLines(inbox())
    await lost.delivery.stop()
    expect(lost.warnings.filter((text) => text.includes("are lost"))).toEqual([
      expect.stringContaining("2 waiting message(s)"),
    ])
  })

  test("closed sessions refuse delivery before reading an unavailable transcript", async () => {
    const unavailable = async (): Promise<never> => {
      throw new Error("the transcript is unavailable")
    }
    const stopped = harness(inbox(), false, 10, unavailable)
    await stopped.delivery.stop()
    await expect(stopped.delivery.deliver({ content: "after stop" })).rejects.toThrow(
      "delivery has stopped",
    )
    expect(stopped.queued).toEqual([])

    const ended = harness(inbox(), false, 10, unavailable)
    try {
      ended.delivery.sessionEnded()
      await expect(ended.delivery.deliver({ content: "after SessionEnd" })).rejects.toThrow(
        "session ended",
      )
      expect(ended.queued).toEqual([])
    } finally {
      await ended.delivery.stop()
    }
  })

  test("after SessionEnd every write is refused until the next session binds", async () => {
    const { delivery, queued } = harness(inbox())
    delivery.sessionEnded()
    await expect(delivery.deliver({ content: "to nobody" })).rejects.toThrow("session ended")
    expect(queued).toEqual([])
    await delivery.rebind()
    await delivery.deliver({ content: "to the next session" })
    expect(queued).toEqual(["to the next session"])
    await delivery.rebind(true)
    await expect(delivery.deliver({ content: "into an ended session" })).rejects.toThrow("ended")
    await delivery.sessionResumed()
    await delivery.deliver({ content: "after /resume" })
    expect(queued).toEqual(["to the next session", "after /resume"])
    await delivery.stop()
  })

  test("stopping rejects a line still waiting and removes it, so Envoy's resend is its one copy", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    const written = delivery.deliver({ content: "never" })
    await untilWaiting(directory)
    expect(readdirSync(join(directory, "waiting"))).toHaveLength(1)
    delivery.stop()
    await expect(written).rejects.toThrow("stopped before the message was taken")
    for (let i = 0; i < 50 && readdirSync(join(directory, "waiting")).length > 0; i++) {
      await Bun.sleep(10)
    }
    expect(readdirSync(join(directory, "waiting"))).toEqual([])
    expect(await takeInbox(directory, "hook")).toEqual([])
  })

  test("a turn that ends while a line lands settles its write, so the next frame goes out", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const ran = duringPut(true, () => delivery.turnEnded())
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await ran
    await settled()
    expect(outcomes[0]).toBe("first resolved")
    await frames
    expect(outcomes).toEqual(["first resolved", "next resolved"])
    expect(queued).toEqual(["first", "next"])
    await delivery.stop()
  })

  test("a turn that ends while a line lands refuses its write when codex queue fails, and no error goes unhandled", async () => {
    const directory = inbox()
    const { delivery } = harness(directory, true)
    delivery.turnStarted()
    // The turn's sweep refuses the write before the write has returned, and the return is held past
    // one turn of the event loop. The write then has not yet waited on its own outcome when the
    // refusal comes, and the handler it put on that outcome first is what keeps Bun from failing
    // the run with the refusal as an unhandled error.
    const ran = duringPut(true, async () => {
      await delivery.turnEnded()
      await settled()
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await ran
    await settled()
    expect(outcomes[0]).toBe("first refused: Error: codex queue exited 1")
    await frames
    expect(outcomes).toEqual([
      "first refused: Error: codex queue exited 1",
      "next refused: Error: codex queue exited 1",
    ])
    await delivery.stop()
  })

  for (const landed of [true, false]) {
    test(`a stop ${landed ? "while a line lands" : "before a line lands"} withdraws it and refuses its write, so the next one is not held`, async () => {
      const directory = inbox()
      const { delivery } = harness(directory)
      delivery.turnStarted()
      let stopping: Promise<void> | undefined
      const ran = duringPut(landed, () => {
        stopping = delivery.stop()
      })
      const outcomes: string[] = []
      const frames = twoFrames(delivery, outcomes)
      await ran
      await stopping
      await settled()
      expect(outcomes).toEqual([
        "first refused: Error: the Codex session's delivery stopped before the message was taken",
        "next refused: Error: the Codex session's delivery has stopped",
      ])
      expect(waitingLines(directory)).toBe(0)
      await frames
    })
  }

  test("a stop while a sweep queues a line leaves its write to the sweep, which refuses it when codex queue fails", async () => {
    const directory = inbox()
    const { delivery } = harness(directory, true)
    delivery.turnStarted()
    let stopping: Promise<void> | undefined
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      const taken = await realTakeInbox(...args)
      if (args[1] === "server" && taken.length > 0) stopping ??= delivery.stop()
      return taken
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await untilWaiting(directory)
    await delivery.turnEnded()
    await stopping
    await settled()
    expect(outcomes).toEqual([
      "first refused: Error: codex queue exited 1",
      "next refused: Error: the Codex session's delivery has stopped",
    ])
    await frames
  })

  test("a line that lands once the turn ended and stop() ran is withdrawn, and no sweep takes it", async () => {
    const directory = inbox()
    // No poll: the only sweeps are the turn's end, done before stop(), and the write's own once its
    // line lands. A poll's sweep asked for before stop() may still run after it, and rightly
    // settles any line it takes, so with one this test could not tell that sweep from a new one.
    const { delivery, queued } = harness(directory, false, 3_600_000)
    delivery.turnStarted()
    let stopping: Promise<void> | undefined
    // A sweep that starts after stop() is one stop() cannot see: it would queue a line stop() then
    // finds taken, and answer its write by a codex queue stop() never waited for.
    const sweptAfterStop: string[] = []
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (stopping !== undefined && args[1] === "server") sweptAfterStop.push(args[0])
      return realTakeInbox(...args)
    })
    const ran = duringPut(false, async () => {
      await delivery.turnEnded()
      stopping = delivery.stop()
    })
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await ran
    await stopping
    await settled()
    expect(sweptAfterStop).toEqual([])
    expect(outcomes).toEqual([
      "first refused: Error: the Codex session's delivery stopped before the message was taken",
      "next refused: Error: the Codex session's delivery has stopped",
    ])
    expect(queued).toEqual([])
    expect(waitingLines(directory)).toBe(0)
    await frames
  })

  test("a stop while a write's line cannot be written leaves the write its own failure, and stop() ends", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    await Bun.write(join(directory, "waiting"), "not a directory")
    let stopping: Promise<void> | undefined
    duringPut(false, () => {
      stopping = delivery.stop()
    })
    const failure = await delivery.deliver({ content: "lost" }).then(
      () => undefined,
      (error: unknown) => error,
    )
    expect((failure as NodeJS.ErrnoException).code).toBe("EEXIST")
    await stopping
  })

  test("a session that ends while a line lands keeps the line until the session runs again", async () => {
    const directory = inbox()
    const { delivery, queued } = harness(directory)
    delivery.turnStarted()
    const swept: string[] = []
    spyOn(codexInbox, "takeInbox").mockImplementation(async (...args) => {
      if (args[1] === "server") swept.push(args[0])
      return realTakeInbox(...args)
    })
    const ran = duringPut(true, () => delivery.sessionEnded())
    const outcomes: string[] = []
    const frames = twoFrames(delivery, outcomes)
    await ran
    await settled()
    expect(swept).toEqual([])
    expect(outcomes).toEqual([])
    await delivery.sessionResumed()
    await frames
    expect(outcomes).toEqual(["first resolved", "next resolved"])
    expect(queued).toEqual(["first", "next"])
    await delivery.stop()
  })

  test("a write whose line cannot be written rejects with that failure, and leaves no waiter", async () => {
    const directory = inbox()
    const { delivery } = harness(directory)
    delivery.turnStarted()
    const blocker = join(directory, "waiting")
    await Bun.write(blocker, "not a directory")
    const failure = await delivery.deliver({ content: "lost" }).then(
      () => undefined,
      (error: unknown) => error,
    )
    expect((failure as NodeJS.ErrnoException).code).toBe("EEXIST")
    await Bun.file(blocker).delete()
    // A waiter left behind would be looked up by every check, the one that settles the next
    // write included.
    const looked: string[] = []
    spyOn(codexInbox, "takenBy").mockImplementation(async (...args) => {
      if (args[0] === directory) looked.push(args[1])
      return realTakenBy(...args)
    })
    const written = delivery.deliver({ content: "kept" })
    await untilWaiting(directory)
    const [line] = await realTakeInbox(directory, "hook")
    if (line === undefined) throw new Error("the hook found no line to take")
    await written
    expect(line.item).toEqual({ content: "kept" })
    expect(new Set(looked)).toEqual(new Set([line.name]))
    await delivery.stop()
  })
})
