/**
 * The live view of a terminal session draws a user row the router holds, while a Send of the row's
 * words writes, only once the router has decided which Send's the row is (`heldRow`): at the
 * write's answer naming it, or at that write's end. The row is drawn once, in order, with the
 * message the router decided, and every frame behind it waits for it, never lost.
 */
import { afterEach, expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { legacyAgentSubject } from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import type { AgentStreamOptions } from "../src/agent-stream-runner"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import {
  CLEARED,
  conversationFrames,
  type Running,
  replayRequest,
  running,
  SESSION,
  settle,
  watchRequest,
} from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"

// The accept step's records of open accepts are this process's, and every row runs in one process.
afterEach(resetUserTurnAcceptsForTests)

const temp = temporaryDirectories("claude-held-rows-")
const WORDS = "ship it"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"

type Answer = () => ModCallResults["session.message"] | Promise<ModCallResults["session.message"]>

/** A Send's write the mod answers once the test settles it. */
function pendingAnswer(): {
  readonly answer: Answer
  readonly settle: (result: ModCallResults["session.message"]) => void
} {
  const answered = Promise.withResolvers<ModCallResults["session.message"]>()
  return { answer: () => answered.promise, settle: answered.resolve }
}

/** The prompt row Claude Code writes for a Send the mod submitted in the person's name. */
function promptRow(uuid: string, text = WORDS): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "prompt",
    kind: "append",
    message: { content: [{ text, type: "text" }], type: "user" },
    origin: { asUser: true, kind: "plugin", name: "claude-envoy" },
    uuid,
    wrote: "message",
  }
}

/** The row the mod appends for a Send that arrives while a turn runs, as the mod reports it. */
function appendedRow(uuid: string): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "note",
    kind: "append",
    message: { content: [{ text: WORDS, type: "text" }], isMeta: true, role: "user", type: "user" },
    origin: { kind: "plugin", name: "claude-envoy" },
    uuid,
    wrote: "message",
  }
}

/** A prompt of the same words that an SDK client submitted. */
function sdkRow(uuid: string): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "prompt",
    kind: "append",
    message: { content: [{ text: WORDS, type: "text" }], type: "user" },
    origin: { kind: "sdk" },
    uuid,
  }
}

function step(turnId: string, text: string): ModEvent {
  return {
    done: true,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ text, type: "text" }],
    turnId,
  }
}

/**
 * A terminal session's live view beside the router of its person's Sends, wired as the channel
 * server wires them: the mod's session and the router see each event first, a row is tagged with
 * the message the router recorded it as, and its draw waits on the router's hold. The mod answers
 * each Send's write as `answers` gives, in order, and as a prompt past them; each message is
 * accepted with the words `WORDS`.
 */
function terminalView(
  answers: readonly Answer[],
  transcript?: AgentStreamOptions["transcript"],
): {
  readonly live: Running
  readonly send: (messageId: string) => Promise<unknown>
  readonly writes: () => number
  readonly drawn: (session?: string) => [id: string, dispatchMessageId: string | undefined][]
  readonly close: () => Promise<void>
} {
  let writes = 0
  const session = modSession({
    link: {
      connected: () => true,
      request: <N extends ModCallName>(
        call: N,
        _args: ModCallArguments[N],
      ): Promise<ModCallResults[N]> => {
        if (call !== "session.message") return Promise.reject(new Error(`no answer for ${call}`))
        const answer = answers[writes++] ?? (() => ({ as: "prompt" }))
        return Promise.resolve(answer()) as Promise<ModCallResults[N]>
      },
    },
    warn: () => undefined,
  })
  const state = userTurnState(join(temp(), "turns.json"), { commands: [], handled: [], rows: [] })
  const stored = (id: string) => ({ body: WORDS, delivery: "steer", message_id: id })
  const router = createUserTurnRouter({
    dispatch: async () =>
      ({
        acceptMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
        confirmMessageDeliveryWritten: async (id: string) => ({
          ...stored(id),
          write_receipt: "written",
        }),
      }) as unknown as DispatchClient,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session,
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: () => undefined,
  })
  const live = running(undefined, SESSION, {
    appendedRow: (row) => session.appendedRow(row),
    heldRow: (row) => router.heldRow?.(row),
    observe: (event) => {
      session.observe(event)
      router.observe(event)
    },
    tagFor: (row) => state.messageOf(row),
    ...(transcript === undefined ? {} : { transcript }),
  })
  return {
    close: async () => {
      live.runner.stop()
      live.mod.close()
      await router.idle()
    },
    drawn: (at = SESSION) =>
      conversationFrames(live.frames(at)).map(({ message }) => [
        message.id,
        message.dispatchMessageId,
      ]),
    live,
    send: async (messageId) => {
      const rendered = renderInbound(
        personSendFrame({ body: WORDS, eventId: `evt-${messageId}`, messageId, session: SESSION }),
        SESSION,
        legacyAgentSubject(SESSION),
      )
      const write = await router.prepare(
        rendered,
        () => undefined,
        () => undefined,
      )
      return write?.handoff()
    },
    writes: () => writes,
  }
}

// An idle session: the mod submits the Send as a prompt, and the prompt's row lands before the
// mod answers the write "prompt". The row is drawn once that answer gives it to the Send, tagged
// with the Send's message, and the response behind it after it. Rows the router does not hold are
// drawn at their events: one of the Send's words before any Send writes, and one of other words
// while the Send writes.
test("in a terminal session, a Send's prompt row that lands before the mod answers its write is drawn once, tagged, when the answer comes", async () => {
  const write = pendingAnswer()
  const view = terminalView([write.answer])
  try {
    await view.live.control(SESSION, watchRequest)
    view.live.mod.push(sdkRow("row-before"))
    await settle()
    expect(view.drawn()).toEqual([["u:row-before", undefined]])
    const sending = view.send(MESSAGE)
    await waitFor(async () => view.writes() === 1, "the Send's write")
    view.live.mod.push(promptRow("row-other", "other words"), promptRow("row-send"))
    view.live.mod.push(step("turn-1", "Shipped."))
    await settle()
    expect(view.drawn()).toEqual([
      ["u:row-before", undefined],
      ["u:row-other", undefined],
    ])
    write.settle({ as: "prompt" })
    await sending
    await settle()
    expect(view.drawn()).toEqual([
      ["u:row-before", undefined],
      ["u:row-other", undefined],
      ["u:row-send", MESSAGE],
      ["a:turn-1:0", undefined],
    ])
  } finally {
    await view.close()
  }
})

// A running turn: the mod appends the Send's row and reports it before it answers the write with
// that row. The row is drawn once, as the person's row tagged with the Send's message, never as
// the untagged card the mod's own row is drawn as without it.
test("in a terminal session, a Send's row appended in a running turn, reported before the answer that names it, is drawn once with its tag", async () => {
  const write = pendingAnswer()
  const view = terminalView([write.answer])
  try {
    await view.live.control(SESSION, watchRequest)
    const sending = view.send(MESSAGE)
    await waitFor(async () => view.writes() === 1, "the Send's write")
    view.live.mod.push(appendedRow("row-send"), step("turn-1", "Read it."))
    await settle()
    expect(view.drawn()).toEqual([])
    write.settle({ as: "row", uuid: "row-send" })
    await sending
    await settle()
    expect(view.drawn()).toEqual([
      ["u:row-send", MESSAGE],
      ["a:turn-1:0", undefined],
    ])
  } finally {
    await view.close()
  }
})

// Schedule A: the mod takes the first Send as a prompt, which waits for a row of its words, and a
// second Send of the same words writes when two rows of those words come: the second Send's own
// appended row, then the first Send's prompt row. The second write's answer names its own row,
// which is drawn as the second Send's message, never the waiting Send's, and the row after it as
// the waiting Send's, each once and in order.
test("in a terminal session, rows that come while a second Send of the same words writes are drawn as the message the answer decides, in order", async () => {
  const write = pendingAnswer()
  const view = terminalView([() => ({ as: "prompt" }), write.answer])
  try {
    await view.live.control(SESSION, watchRequest)
    await view.send(MESSAGE)
    const sending = view.send(SECOND)
    await waitFor(async () => view.writes() === 2, "the second Send's write")
    view.live.mod.push(appendedRow("row-second"), promptRow("row-first"))
    await settle()
    expect(view.drawn()).toEqual([])
    write.settle({ as: "row", uuid: "row-second" })
    await sending
    await settle()
    expect(view.drawn()).toEqual([
      ["u:row-second", SECOND],
      ["u:row-first", MESSAGE],
    ])
  } finally {
    await view.close()
  }
})

// A write the session rejects: a row of the Send's words that came while it wrote is no Send's,
// so it is drawn untagged, once, when the write ends, and never as the rejected Send.
test.each([
  ["the session refuses the Send's row", { as: "row", deny: "the session is busy" }],
  ["the session drops the Send's prompt", { as: "prompt", deny: "a hook blocked it" }],
] as const)(
  "in a terminal session, a row held while a Send wrote is drawn untagged when %s",
  async (_name, end) => {
    const write = pendingAnswer()
    const view = terminalView([write.answer])
    try {
      await view.live.control(SESSION, watchRequest)
      const sending = view.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => view.writes() === 1, "the Send's write")
      view.live.mod.push(sdkRow("row-typed"))
      await settle()
      expect(view.drawn()).toEqual([])
      write.settle(end)
      await sending
      await settle()
      expect(view.drawn()).toEqual([["u:row-typed", undefined]])
    } finally {
      await view.close()
    }
  },
)

// Nothing that waits behind a held row is lost: where the mod's events end, the view stops, the
// session ends or the session moves to a new id while a row is held, the held row and the frame
// behind it are drawn then, in order, with the tag the router has then, which is none while the
// write is still unanswered. The write's later answer draws nothing more.
test.each([
  ["the mod's events end", (live: Running) => live.mod.close()],
  ["the view stops", (live: Running) => live.runner.stop()],
  [
    "the session ends",
    (live: Running) => live.mod.push({ kind: "session-end", reason: "prompt_input_exit" }),
  ],
  ["the session moves to a new id", (live: Running) => live.mod.moveSession(CLEARED)],
] as const)(
  "in a terminal session, a held row and the frames behind it are drawn when %s",
  async (_name, end) => {
    const write = pendingAnswer()
    const view = terminalView([write.answer])
    try {
      await view.live.control(SESSION, watchRequest)
      const sending = view.send(MESSAGE).catch(() => "rejected")
      await waitFor(async () => view.writes() === 1, "the Send's write")
      view.live.mod.push(promptRow("row-send"), step("turn-1", "Shipped."))
      await settle()
      expect(view.drawn()).toEqual([])
      end(view.live)
      await settle()
      const drawn: [string, string | undefined][] = [
        ["u:row-send", undefined],
        ["a:turn-1:0", undefined],
      ]
      expect(view.drawn()).toEqual(drawn)
      write.settle({ as: "prompt" })
      await sending
      await settle()
      expect(view.drawn()).toEqual(drawn)
    } finally {
      await view.close()
    }
  },
)

/** A line of Claude Code's transcript of `SESSION`. */
function journalLine(uuid: string, at: number, row: Record<string, unknown>): string {
  return `${JSON.stringify({
    isSidechain: false,
    sessionId: SESSION,
    timestamp: new Date(at).toISOString(),
    uuid,
    ...row,
  })}\n`
}

// A read of the transcript during the hold, here the restore a viewer's first watch makes before
// the transcript's follower has caught up, draws neither the held row nor the response after it:
// it would draw the row untagged beside Dispatch's copy, and the response under the transcript's
// own id beside the step the view draws. Both are drawn live once the router decides the row.
test("in a terminal session, a read of the transcript while a row is held draws neither it nor the rows after it", async () => {
  const configDir = temp()
  const path = join(configDir, "projects", "-sample", `${SESSION}.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  const write = pendingAnswer()
  const view = terminalView([write.answer], {
    configDir,
    discover: () => new Promise(() => undefined),
    sessionId: SESSION,
  })
  try {
    const sending = view.send(MESSAGE)
    await waitFor(async () => view.writes() === 1, "the Send's write")
    await writeFile(
      path,
      journalLine("row-earlier", 1_000, {
        message: { content: "earlier words", role: "user" },
        promptSource: "user",
        type: "user",
      }) +
        journalLine("row-send", 2_000, {
          message: { content: WORDS, role: "user" },
          parentUuid: "row-earlier",
          promptSource: "user",
          type: "user",
        }) +
        journalLine("row-answer", 3_000, {
          message: {
            content: [{ text: "Shipped.", type: "text" }],
            id: "msg_answer",
            model: "claude-sonnet-5",
            role: "assistant",
            type: "message",
          },
          parentUuid: "row-send",
          type: "assistant",
        }),
    )
    view.live.mod.push(promptRow("row-send"), step("turn-1", "Shipped."))
    await settle()
    await view.live.control(SESSION, watchRequest)
    await view.live.control(SESSION, replayRequest, "_INBOX.held")
    await waitFor(
      async () => view.live.answered("_INBOX.held") !== undefined,
      "the replay after the restore",
    )
    const replayed = (reply: string) =>
      conversationFrames(view.live.answered(reply)?.frames ?? []).map(({ message }) => [
        message.id,
        message.dispatchMessageId,
      ])
    expect(replayed("_INBOX.held")).toEqual([["u:row-earlier", undefined]])
    write.settle({ as: "prompt" })
    await sending
    await settle()
    expect(view.drawn()).toEqual([
      ["u:row-send", MESSAGE],
      ["a:turn-1:0", undefined],
    ])
    await view.live.control(SESSION, replayRequest, "_INBOX.decided")
    await waitFor(
      async () => view.live.answered("_INBOX.decided") !== undefined,
      "the replay after the decision",
    )
    expect(replayed("_INBOX.decided")).toEqual([
      ["u:row-earlier", undefined],
      ["u:row-send", MESSAGE],
      ["a:turn-1:0", undefined],
    ])
  } finally {
    await view.close()
  }
})
