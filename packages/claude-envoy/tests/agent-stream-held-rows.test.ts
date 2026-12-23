/**
 * The live view of a terminal session draws a user row the router holds, while a Send of the row's
 * words writes, only once the router has decided which Send's the row is (`heldRow`): at the
 * write's answer naming it, or at that write's end. The row is drawn once, in order, with the
 * message the router decided, and every frame behind it waits for it, never lost.
 */
import { afterEach, expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  type AgentStreamFrame,
  agentStreamFramesSubject,
  legacyAgentSubject,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import type { DispatchClient } from "@legion/envoy-client/dispatch-http"
import { resetUserTurnAcceptsForTests } from "@legion/pi-shared/accept-user-turn"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModCallArguments, ModCallName, ModCallResults, ModEvent } from "../hooks/mod-protocol"
import type { AgentStreamOptions } from "../src/agent-stream-runner"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { readUserTurnState, type UserTurnState, userTurnState } from "../src/user-turn-state"
import {
  CLEARED,
  conversationFrames,
  journalLine,
  type Running,
  replayOf,
  running,
  SESSION,
  settle,
  transcriptPath,
  watchRequest,
  watchThenWrite,
} from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"
import { personSendFrame } from "./dispatch-frames"
import { withHandoffRoutes } from "./dispatch-handoffs"
import { type PendingAnswer, pendingAnswer } from "./fake-mod"

// The accept step's records of open accepts are this process's, and every row runs in one process.
afterEach(resetUserTurnAcceptsForTests)

const temp = temporaryDirectories("claude-held-rows-")
const WORDS = "ship it"
const MESSAGE = "33333333-3333-4333-8333-333333333333"
const SECOND = "44444444-4444-4444-8444-444444444444"

type Answer = () => ModCallResults["session.message"] | Promise<ModCallResults["session.message"]>

/** What the live view drew on a session's subject: each message frame's id and tag, in order. */
type Drawn = readonly (readonly [id: string, dispatchMessageId: string | undefined])[]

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

/** The first step of the turn `turnId`, done, saying `text`, stamped `at` where given. */
function step(turnId: string, text: string, at?: number): Extract<ModEvent, { kind: "step" }> {
  return {
    done: true,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ text, type: "text" }],
    turnId,
    ...(at === undefined ? {} : { at }),
  }
}

interface TerminalView {
  readonly live: Running
  readonly send: (messageId: string) => Promise<unknown>
  readonly writes: () => number
  readonly drawn: (session?: string) => Drawn
  readonly state: UserTurnState
  readonly stateFile: string
  readonly close: () => Promise<void>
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
): TerminalView {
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
  const stateFile = join(temp(), "turns.json")
  const state = userTurnState(stateFile, { commands: [], handled: [], rows: [] })
  const stored = (id: string) => ({ body: WORDS, delivery: "steer", message_id: id })
  const router = createUserTurnRouter({
    dispatch: async () =>
      withHandoffRoutes({
        acceptMessageDelivery: async (id: string) => ({ ...stored(id), write_receipt: "pending" }),
        confirmMessageDeliveryWritten: async (id: string) => ({
          ...stored(id),
          write_receipt: "written",
        }),
      } as unknown as DispatchClient),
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
    state,
    stateFile,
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

/** A terminal view (`terminalView`) whose Send of `MESSAGE` the mod is writing: `write` settles
 *  the mod's answer to it, and `sending` settles with the hand-over's outcome once the write has
 *  ended, "rejected" where the hand-over failed. */
interface Writing {
  readonly view: TerminalView
  readonly write: PendingAnswer
  readonly sending: Promise<unknown>
}

/** Runs `rows` on a view while its Send writes (`Writing`), and closes the view after. */
async function whileWriting(
  rows: (writing: Writing) => Promise<void>,
  transcript?: AgentStreamOptions["transcript"],
): Promise<void> {
  const write = pendingAnswer()
  const view = terminalView([write.answer], transcript)
  try {
    const sending = view.send(MESSAGE).catch(() => "rejected")
    await waitFor(async () => view.writes() === 1, "the Send's write")
    await rows({ sending, view, write })
  } finally {
    await view.close()
  }
}

/** Runs `rows` as `whileWriting` does, on a view whose transcript's follower is live and watched:
 *  its frame `e:row-ready` of a row written after the watch's restore is out (`watchThenWrite`). */
async function whileWritingFollowed(rows: (writing: Writing) => Promise<void>): Promise<void> {
  const configDir = temp()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  await whileWriting(
    async (writing) => {
      await watchThenWrite(
        writing.view.live,
        path,
        journalLine(SESSION, "row-ready", 1_000, {
          attachment: { type: "date" },
          type: "attachment",
        }),
        "e:row-ready",
      )
      await rows(writing)
    },
    { configDir, sessionId: SESSION },
  )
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

// A Send's write whose answer comes after rows of its words: nothing of them is drawn until the
// answer, and then each is drawn once. In a running turn the mod appends the Send's row and
// reports it before the answer that names it, which draws it as the person's row tagged with the
// Send's message, never as the untagged card the mod's own row is drawn as without it. A write
// the session rejects leaves a row of its words no Send's: drawn untagged, never as that Send.
test.each([
  [
    "a Send's row appended in a running turn, reported before the answer that names it, is drawn once with its tag",
    [appendedRow("row-send"), step("turn-1", "Read it.")],
    { as: "row", uuid: "row-send" },
    "taken",
    [
      ["u:row-send", MESSAGE],
      ["a:turn-1:0", undefined],
    ],
  ],
  [
    "a row held while a Send wrote is drawn untagged when the session refuses the Send's row",
    [sdkRow("row-typed")],
    { as: "row", deny: "the session is busy", wrote: "nothing" },
    "rejected",
    [["u:row-typed", undefined]],
  ],
  [
    "a row held while a Send wrote is drawn untagged when the session drops the Send's prompt",
    [sdkRow("row-typed")],
    { as: "prompt", deny: "a hook blocked it", wrote: "nothing" },
    "taken",
    [["u:row-typed", undefined]],
  ],
] as const)("in a terminal session, %s", (_name, rows, end, handedOver, drawn) =>
  whileWriting(async ({ sending, view, write }) => {
    await view.live.control(SESSION, watchRequest)
    view.live.mod.push(...rows)
    await settle()
    expect(view.drawn()).toEqual([])
    write.settle(end)
    expect(await sending).toBe(handedOver)
    await settle()
    expect(view.drawn()).toEqual(drawn)
  }),
)

// The router's hold of a row promises only that it settles (`heldRow`): a hold that rejects ends
// it too, so the row and every frame behind it are still drawn, once and in order, and nothing of
// them is drawn while the hold stands.
test("in a terminal session, a held row and the frames behind it are drawn once, in order, when its hold rejects", async () => {
  const hold = Promise.withResolvers<void>()
  const live = running(undefined, SESSION, {
    heldRow: (row) => (row === "row-held" ? hold.promise : undefined),
  })
  const drawn = () =>
    conversationFrames(live.frames(SESSION)).map(({ message }) => [
      message.id,
      message.dispatchMessageId,
    ])
  try {
    await live.control(SESSION, watchRequest)
    live.mod.push(sdkRow("row-held"), step("turn-1", "Read it."), sdkRow("row-after"))
    await settle()
    expect(drawn()).toEqual([])
    hold.reject(new Error("the hold failed"))
    await settle()
    expect(drawn()).toEqual([
      ["u:row-held", undefined],
      ["a:turn-1:0", undefined],
      ["u:row-after", undefined],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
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

/** The ends of a view's conversation while a row is held, after which nothing draws what waits
 *  behind that row later: the mod's events end, the view stops, the session ends, or the session
 *  moves to a new id. */
const ENDS = [
  ["the mod's events end", (live: Running) => live.mod.close()],
  ["the view stops", (live: Running) => live.runner.stop()],
  [
    "the session ends",
    (live: Running) => live.mod.push({ kind: "session-end", reason: "prompt_input_exit" }),
  ],
  ["the session moves to a new id", (live: Running) => live.mod.moveSession(CLEARED)],
] as const

// Nothing that waits behind a held row is lost: at each end (`ENDS`), the held row and the frame
// behind it are drawn then, in order, with the tag the router has then, which is none while the
// write is still unanswered. The write's later answer draws nothing more.
test.each(ENDS)(
  "in a terminal session, a held row and the frames behind it are drawn when %s",
  (_name, end) =>
    whileWriting(async ({ sending, view, write }) => {
      await view.live.control(SESSION, watchRequest)
      view.live.mod.push(promptRow("row-send"), step("turn-1", "Shipped."))
      await settle()
      expect(view.drawn()).toEqual([])
      end(view.live)
      await settle()
      const drawn = [
        ["u:row-send", undefined],
        ["a:turn-1:0", undefined],
      ] as const
      expect(view.drawn()).toEqual(drawn)
      write.settle({ as: "prompt" })
      expect(await sending).toBe("taken")
      await settle()
      expect(view.drawn()).toEqual(drawn)
    }),
)

// The turn file keeps a held row as a words link of the writing Send, which says nothing of the
// row's message: a stop of the view while the row is held draws it untagged, since the router has
// decided nothing of it yet. Control: a link that names the row's message (`messageOf`).
test("in a terminal session, a held row the turn file links to the writing Send by its words is drawn untagged when the view stops", () =>
  whileWriting(async ({ sending, view, write }) => {
    await view.live.control(SESSION, watchRequest)
    view.live.mod.push(promptRow("row-send"))
    await settle()
    await view.state.idle()
    expect((await readUserTurnState(view.stateFile)).held_links).toEqual([
      [`${MESSAGE}#1`, "row-send"],
    ])
    expect(view.drawn()).toEqual([])
    view.live.runner.stop()
    await settle()
    expect(view.drawn()).toEqual([["u:row-send", undefined]])
    write.settle({ as: "prompt" })
    expect(await sending).toBe("taken")
  }))

/** What a followed view draws of a held row and the turn's first step behind it, after the row the
 *  follower read first (`whileWritingFollowed`). */
const STEP_DRAWN = [
  ["e:row-ready", undefined],
  ["u:row-send", undefined],
  ["a:turn-1:0", undefined],
] as const

// A followed transcript: a turn's first step stamped with its time is drawn after a read through
// the journal head, which holds the step's frame until that read ends. At each end while a row is
// held (`ENDS`), the held row and that step are drawn, and the step's frame is published, not
// dropped with the read the end stops.
test.each(ENDS)(
  "in a terminal session, a held turn's first step that waited on a read of the journal head is published when %s",
  (_name, end) =>
    whileWritingFollowed(async ({ sending, view, write }) => {
      view.live.mod.push(promptRow("row-send"), step("turn-1", "Shipped.", 2_000))
      await settle()
      expect(view.drawn()).toEqual([["e:row-ready", undefined]])
      end(view.live)
      await waitFor(
        async () => view.drawn().length === STEP_DRAWN.length,
        "the held turn's first step",
        () => JSON.stringify(view.drawn()),
      )
      expect(view.drawn()).toEqual(STEP_DRAWN)
      write.settle({ as: "prompt" })
      expect(await sending).toBe("taken")
    }),
)

// The session ends while a row is held: its end draws the held row and the step behind it, whose
// read through the journal head is still under way when the view stops, as Claude Code's exit
// after a `prompt_input_exit` ends the server's input, which stops the view. The stop comes as the
// held row goes out, with nothing left behind a held row, and still publishes the step's frame.
test("in a terminal session, a step the session's end drew from behind a held row is published when the view stops during its read of the journal head", () =>
  whileWritingFollowed(async ({ sending, view, write }) => {
    const nats = view.live.nats
    const publish = nats.publish.bind(nats)
    nats.publish = (subject, data) => {
      publish(subject, data)
      if (subject !== agentStreamFramesSubject(SESSION)) return
      const frame = JSON.parse(new TextDecoder().decode(data)) as AgentStreamFrame
      if (frame.kind === "message" && frame.message.id === "u:row-send") {
        queueMicrotask(() => view.live.runner.stop())
      }
    }
    view.live.mod.push(promptRow("row-send"), step("turn-1", "Shipped.", 2_000))
    await settle()
    expect(view.drawn()).toEqual([["e:row-ready", undefined]])
    view.live.mod.push({ kind: "session-end", reason: "prompt_input_exit" })
    await waitFor(
      async () => view.drawn().length === STEP_DRAWN.length,
      "the held turn's first step",
      () => JSON.stringify(view.drawn()),
    )
    expect(view.drawn()).toEqual(STEP_DRAWN)
    write.settle({ as: "prompt" })
    expect(await sending).toBe("taken")
  }))

// A read of the transcript during the hold, here the restore a viewer's first watch makes before
// the transcript's follower has caught up, draws neither the held row nor the response after it:
// it would draw the row untagged beside Dispatch's copy, and the response under the transcript's
// own id beside the step the view draws. Both are drawn live once the router decides the row.
test("in a terminal session, a read of the transcript while a row is held draws neither it nor the rows after it", async () => {
  const configDir = temp()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await whileWriting(
    async ({ sending, view, write }) => {
      await writeFile(
        path,
        journalLine(SESSION, "row-earlier", 1_000, {
          message: { content: "earlier words", role: "user" },
          promptSource: "user",
          type: "user",
        }) +
          journalLine(SESSION, "row-send", 2_000, {
            message: { content: WORDS, role: "user" },
            parentUuid: "row-earlier",
            promptSource: "user",
            type: "user",
          }) +
          journalLine(SESSION, "row-answer", 3_000, {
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
      const replayed = async (reply: string) =>
        conversationFrames((await replayOf(view.live, reply)).frames).map(({ message }) => [
          message.id,
          message.dispatchMessageId,
        ])
      expect(await replayed("_INBOX.held")).toEqual([["u:row-earlier", undefined]])
      write.settle({ as: "prompt" })
      expect(await sending).toBe("taken")
      await settle()
      expect(view.drawn()).toEqual([
        ["u:row-send", MESSAGE],
        ["a:turn-1:0", undefined],
      ])
      expect(await replayed("_INBOX.decided")).toEqual([
        ["u:row-earlier", undefined],
        ["u:row-send", MESSAGE],
        ["a:turn-1:0", undefined],
      ])
    },
    { configDir, discover: () => new Promise(() => undefined), sessionId: SESSION },
  )
})
