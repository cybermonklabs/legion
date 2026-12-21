import { afterEach, describe, expect, jest, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  type AgentStreamFrame,
  type AgentStreamMessage,
  type AgentStreamReplay,
  agentStreamControlSubject,
  agentStreamFramesSubject,
  compareAgentStreamHistoryPosition,
  isAgentStreamTurnFrame,
  parseAgentStreamInterruptAnswer,
} from "@legion/contracts"
import { gapNoticeText } from "@legion/envoy-client/consumer-delivery"
import { envoyNoticeText, failureNoticeFields } from "@legion/envoy-client/delivery-ledger"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { socketPathRefusal, socketRoot } from "@legion/test-fixtures/socket-root"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { sessionAdmission } from "../src/channel-connection"
import {
  AGENT_STREAM_HELD_ROW_MS,
  AGENT_STREAM_HELD_ROWS_MAX,
  AGENT_STREAM_SEEN_ROWS_MAX,
  ClaudePlacement,
} from "../src/claude-placement"
import type { ClaudeStop, ClaudeStopOutcome } from "../src/claude-stop"
import { readClaudeTranscriptEvent, SLOTS_PER_MS } from "../src/claude-transcript-events"
import { waitForTranscript } from "../src/legion-claim"
import type { BridgeTurn } from "../src/legion-inbox"
import { modSession } from "../src/mod-session"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import { toolCalls } from "./agent-stream-claude-records-harness"
import {
  CLEARED,
  conversationFrames,
  historyRequest,
  PANE_SENDER_NOT_RECORDED,
  prompt,
  type Running,
  replayRequest,
  running,
  SESSION,
  settle,
  taskNotificationText,
  watchRequest,
} from "./agent-stream-harness"
import { FakeNats, useScratchState, waitFor } from "./channel-session-harness"
import { AUTHOR, ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "./dispatch-frames"
import { paneInbox } from "./pane-bridge"

const transcriptState = useScratchState()
const temp = temporaryDirectories("claude-live-control-")
const TURN = "bridge-turn"
const WITHDRAWN = "33000000-0000-4000-8000-000000000001"

afterEach(() => {
  jest.useRealTimers()
})

const interruptRequest = (turnId = TURN) =>
  ({ type: "interrupt", turnId, v: AGENT_STREAM_PROTOCOL }) as const

function wireAnswer(nats: FakeNats, reply: string) {
  return parseAgentStreamInterruptAnswer(JSON.parse(nats.repliesOn(reply).at(-1) ?? "null"))
}

function stopController(
  stop: (turn: string) => Promise<ClaudeStopOutcome>,
  path: "bridge" | "tmux" = "bridge",
) {
  let report: ((turn: BridgeTurn | undefined) => void) | undefined
  const calls: string[] = []
  const controller: ClaudeStop = {
    capability: { stoppable: true, path },
    stopTurn(turn) {
      calls.push(turn)
      return stop(turn)
    },
    watchTurns(watcher) {
      report = watcher
      return () => {
        report = undefined
      }
    },
  }
  return { calls, controller, report: (turn: BridgeTurn | undefined) => report?.(turn) }
}

// The pane's inbox socket stands in for the bridge's (`./pane-bridge`), which Go binds and so holds
// to the 107 bytes a socket path holds on Linux: it goes where its path fits (`socketRoot`).
const bridgeDirectory = temporaryDirectories("claude-pane-bridge", {
  root: socketRoot("agent-stream-control.test.ts's pane bridge", (root) =>
    socketPathRefusal(join(root, "claude-pane-bridge-XXXXXX", "inbox.sock")),
  ),
})

function paneDeliveries(routing?: Parameters<typeof paneInbox>[1]) {
  return paneInbox(bridgeDirectory(), routing)
}

function panePrompt(
  uuid: string,
  at: number,
  content: readonly ModContentBlock[],
): Extract<ModEvent, { kind: "append" }> {
  return {
    at,
    door: "prompt",
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin: { kind: "unclassified" },
    uuid,
  }
}

function transcriptPath(configDir: string, sessionId: string): string {
  return join(configDir, "projects", "-sample", `${sessionId}.jsonl`)
}

function journalLine(
  sessionId: string,
  uuid: string,
  at: number,
  row: Record<string, unknown>,
): string {
  return `${JSON.stringify({
    isSidechain: false,
    sessionId,
    timestamp: new Date(at).toISOString(),
    uuid,
    ...row,
  })}\n`
}

function conversation(frames: readonly AgentStreamFrame[]): AgentStreamMessage[] {
  return frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

function answer(turnId: string, text: string): Extract<ModEvent, { kind: "step" }> {
  return {
    done: true,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ text, type: "text" }],
    turnId,
  }
}

// A pane card's row is the card the record of its line names, by the bridge's report of the
// line's input, whether the row comes before the line's ACK or after it. A row of a card's shape
// that no record names, as a line any client of the inbox writes, is no card and no person's row:
// it takes the stated unknown.
test("pane Envoy card echoes become one native event before or after ACK, and a row no record names takes the stated unknown", async () => {
  const pane = await paneDeliveries()
  const live = running(undefined, SESSION, {
    isPane: true,
    paneCards: pane.paneCards,
    tagFor: (row) => {
      if (row === "person") return "dispatch-person-message"
      return row === "dispatch-match" ? "dispatch-message" : undefined
    },
  })
  try {
    await live.control(SESSION, watchRequest)
    const firstWords = "Keep the words as sent.\nEven the second line."
    const first = await pane.send("envoy-early", firstWords)
    expect(first.text).toContain("reply_with:")
    await pane.stranger("person")
    await pane.stranger("other")
    await first.wentIn("early-native")
    const early = panePrompt("early-native", 1_001, first.blocks)
    const other = [
      { text: "envoy:\n  from: other-sender", type: "text" },
      { text: "  message: Different words.", type: "text" },
    ]
    live.mod.push(
      panePrompt("person", 998, [{ text: first.text, type: "text" }]),
      panePrompt("other", 999, other),
      early,
      early,
    )
    await settle()
    const shown = () => conversation(live.frames(SESSION))
    expect(shown().map(({ id }) => id)).toEqual(["u:person", "e:other", "e:early-native"])
    expect(shown()[0]?.parts).toEqual([{ text: first.text, type: "text" }])
    expect(shown()[0]?.dispatchMessageId).toBe("dispatch-person-message")
    expect(shown()[1]?.parts).toEqual([
      { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
      { text: other.map(({ text }) => text).join("\n"), type: "text" },
    ])
    first.ack()
    expect(await first.accepted).toBe(true)

    const lateWords = "These words came through the queue."
    const late = await pane.send("envoy-late", lateWords)
    late.ack()
    expect(await late.accepted).toBe(true)
    await late.wentIn("late-native")
    const lateRow = panePrompt("late-native", 1_002, late.blocks)
    live.mod.push(lateRow, lateRow)
    await settle()

    // A tag the router recorded makes no card the person's own: a card of another sender that
    // holds no body of a Dispatch message is that sender's card event.
    const tagged = await pane.send("envoy-tagged", "A card the router tagged.")
    await tagged.wentIn("dispatch-match")
    live.mod.push(panePrompt("dispatch-match", 1_003, tagged.blocks))
    tagged.ack()
    expect(await tagged.accepted).toBe(true)
    await settle()

    const messages = shown()
    expect(messages.map(({ id }) => id)).toEqual([
      "u:person",
      "e:other",
      "e:early-native",
      "e:late-native",
      "e:dispatch-match",
    ])
    expect(messages[4]?.dispatchMessageId).toBeUndefined()
    for (const [index, words] of [
      [2, firstWords],
      [3, lateWords],
      [4, "A card the router tagged."],
    ] as const) {
      expect(messages[index]?.parts).toEqual([
        { text: "Envoy message from sample-sender:", type: "text" },
        { text: words, type: "text" },
      ])
    }
    await live.control(SESSION, replayRequest, "_INBOX.pane-cards")
    expect(conversation(live.answered("_INBOX.pane-cards")?.frames ?? [])).toEqual(messages)
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

// A person's Send this pane takes as a card: the Send was accepted, its relay closed before
// Claude Code took it, and the moved reply left the frame for Envoy to send again
// (`./envoy-channel-server.test.ts`), so the attempt is spent and the copy keeps its card
// (`acceptUserTurn`). The card's delivery names the message, the pane's inbox keeps that id in
// its record of the card's line, and the row the bridge reports that line went in as is drawn as
// the person's own, in the words they sent, tagged with that message, live and on replay. A
// person's issue message, whose card carries the same words and whose delivery names no message,
// stays the card it is, and a row of the Send's card's very shape that no record names takes the
// stated unknown, with no tag.
test("a person's Send a pane takes as a card is drawn as their tagged row, in the words they sent", async () => {
  const send = {
    body: "Ship the release.\n\n  Keep **this** line, and [that] one.",
    eventId: "envoy-send",
    messageId: "55555555-5555-4555-8555-555555555555",
  }
  const state = userTurnState(join(temp(), "turns.json"), {
    commands: [],
    handled: [handledAttemptKey(send.messageId, 1)],
    rows: [],
  })
  const warned: string[] = []
  const router = createUserTurnRouter({
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    inbox: async () => "taken",
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: modSession({
      link: { connected: () => false, request: () => Promise.reject(new Error("no mod")) },
      warn: () => undefined,
    }),
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: (text) => void warned.push(text),
  })
  const pane = await paneDeliveries(() => ({ router, state }))
  const live = running(undefined, SESSION, {
    isPane: true,
    observe: (event) => router.observe(event),
    paneCards: pane.paneCards,
    tagFor: (row) => state.messageOf(row),
  })
  try {
    await live.control(SESSION, watchRequest)
    const card = await pane.frame(personSendFrame({ ...send, session: SESSION }))
    card.ack()
    expect(await card.accepted).toBe(true)
    const issue = await pane.frame(
      issueMessageFrame({
        body: send.body,
        eventId: "envoy-issue",
        messageId: "77777777-7777-4777-8777-777777777777",
      }),
      ISSUE_MESSAGE_TOPIC,
    )
    issue.ack()
    expect(await issue.accepted).toBe(true)
    await card.wentIn("send-native")
    await issue.wentIn("issue-native")
    await pane.stranger("copy-native")
    live.mod.push(
      panePrompt("send-native", 1_001, card.blocks),
      panePrompt("issue-native", 1_002, issue.blocks),
      panePrompt("copy-native", 1_003, card.blocks),
    )
    await settle()

    const messages = conversation(live.frames(SESSION))
    expect(
      messages.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts]),
    ).toEqual([
      [
        "u:send-native",
        send.messageId,
        [
          { text: `Envoy message from ${AUTHOR}:`, type: "text" },
          { text: send.body, type: "text" },
        ],
      ],
      [
        "e:issue-native",
        undefined,
        [
          { text: "Envoy message from dispatch:", type: "text" },
          { text: issue.text, type: "text" },
        ],
      ],
      [
        "e:copy-native",
        undefined,
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: card.text, type: "text" },
        ],
      ],
    ])
    expect(messages[0]?.sender).toBe(AUTHOR)
    expect(warned).toEqual([
      `a frame names the Dispatch attempt 1 of message ${send.messageId}, which this session has already delivered; it arrives as a card`,
    ])
    await live.control(SESSION, replayRequest, "_INBOX.pane-send-card")
    expect(conversation(live.answered("_INBOX.pane-send-card")?.frames ?? [])).toEqual(messages)
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
    // The router records the Send's row in a write this row does not await, and that write makes
    // the row's directory again where it is gone (`writeAtomicStateFile`): it settles before the
    // directory's `afterEach` removes it.
    await router.idle()
  }
})

test.each([
  [
    "gap",
    gapNoticeText({
      kind: "stream_recreated",
      message: "The Envoy stream was recreated while this session was away.",
    }),
  ],
  [
    "delivery failure",
    envoyNoticeText(
      failureNoticeFields({
        eventId: "envoy-missed",
        sender: "sample-sender",
        summary: "The words in the failed delivery.",
        publishedAt: "2025-10-09T08:53:20.000Z",
        error: "The session did not take the message.",
        readWith: "envoy_inbox",
        envelope: { source: "agent", source_session: "sample-sender" },
      }),
    ),
  ],
] as const)(
  "a pane Envoy %s notice becomes one native event live and on replay",
  async (_kind, text) => {
    const pane = await paneDeliveries()
    const live = running(undefined, SESSION, { isPane: true, paneCards: pane.paneCards })
    try {
      await live.control(SESSION, watchRequest)
      const written = await pane.notice(text)
      expect(written.text).toBe(text)
      written.ack()
      await written.accepted
      await written.wentIn("notice-native")

      const row = panePrompt("notice-native", 1_001, written.blocks)
      live.mod.push(row, row)
      await settle()

      const messages = conversation(live.frames(SESSION))
      expect(messages).toEqual([
        expect.objectContaining({
          at: 1_001,
          id: "e:notice-native",
          parts: [
            { text: "Envoy message:", type: "text" },
            { text, type: "text" },
          ],
        }),
      ])
      expect(messages[0]?.dispatchMessageId).toBeUndefined()
      await live.control(SESSION, replayRequest, "_INBOX.pane-notice")
      expect(conversation(live.answered("_INBOX.pane-notice")?.frames ?? [])).toEqual(messages)
    } finally {
      live.runner.stop()
      live.mod.close()
      await pane.close()
    }
  },
)

// A claim by a card's words lapsed 30 s after its ACK, once more than 64 cards waited and at a
// session move, and a card whose claim had lapsed was drawn as the viewer's own words. The record
// of the card's line names its row by the bridge's report, which no time, count or move ends; the
// clock is the test's, since nothing can hold a real row back that long on demand. A row of the
// card's words that no record names takes the stated unknown, never the viewer's words.
test("a pane card's row is drawn from its record after 30 s, behind 64 more cards and across a session move", async () => {
  const pane = await paneDeliveries()
  const live = running(undefined, SESSION, {
    followsSessionId: false,
    isPane: true,
    paneCards: pane.paneCards,
  })
  try {
    await live.control(SESSION, watchRequest)
    const words = "A card whose row comes late."
    const late = await pane.send("envoy-late", words)
    jest.useFakeTimers()
    try {
      late.ack()
      expect(await late.accepted).toBe(true)
      jest.advanceTimersByTime(30_001)
    } finally {
      jest.useRealTimers()
    }
    for (let index = 0; index < 65; index += 1) {
      const queued = await pane.send(`envoy-queued-${index}`, `Queued card ${index}.`)
      queued.ack()
      expect(await queued.accepted).toBe(true)
    }
    live.mod.moveSession(CLEARED)
    await settle()
    await late.wentIn("late-native")
    await pane.stranger("copy-native")
    live.mod.push(
      panePrompt("late-native", 1_000, late.blocks),
      panePrompt("copy-native", 1_001, late.blocks),
    )
    await settle()

    const messages = conversation(live.frames(SESSION))
    expect(messages.map(({ id, parts }) => [id, parts])).toEqual([
      [
        "e:late-native",
        [
          { text: "Envoy message from sample-sender:", type: "text" },
          { text: words, type: "text" },
        ],
      ],
      [
        "e:copy-native",
        [
          { text: `${PANE_SENDER_NOT_RECORDED}:`, type: "text" },
          { text: late.text, type: "text" },
        ],
      ],
    ])
    await live.control(SESSION, replayRequest, "_INBOX.pane-lapsed")
    expect(conversation(live.answered("_INBOX.pane-lapsed")?.frames ?? [])).toEqual(messages)
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }
})

test("Claude transcript rows follow host time and task UUIDs on live and replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  // A mod that reports no time of its own leaves a row at the receiver's clock: the prompt is
  // received at 9 500, before the task rows Claude Code stamps at 10 000.
  let clock = 9_500
  const live = running(undefined, SESSION, {
    now: () => clock,
    transcript: { configDir, sessionId: SESSION },
  })
  const summary = "The sample job finished.\r\n  It kept both lines."
  const text = [
    "<task-notification>",
    "<task-id>private-task-id</task-id>",
    "<output-file>private-fixture-path</output-file>",
    `<summary>${summary}</summary>`,
    "<status>completed</status>",
    "</task-notification>",
  ].join("\n")
  const task = {
    message: { content: text, role: "user" },
    origin: { kind: "task-notification", producer: "session-task" },
    promptSource: "system",
    turnOrigin: "task_notification",
    type: "user",
  }
  try {
    await watchThenWrite(
      live,
      path,
      journalLine(SESSION, "ready", 9_000, { attachment: { type: "date" }, type: "attachment" }),
      "e:ready",
    )
    live.mod.push(prompt("typed", text))
    await settle()
    clock = 10_000
    await appendFile(
      path,
      journalLine(SESSION, "task-first", clock, task) +
        journalLine(SESSION, "task-duplicate-text", clock, task) +
        journalLine(SESSION, "task-first", clock, task) +
        journalLine(SESSION, "queue-copy", clock, { ...task, type: "queue-operation" }) +
        journalLine(SESSION, "sdk-copy", clock, {
          ...task,
          subtype: "task_notification",
          type: "system",
        }) +
        journalLine(SESSION, "typed", clock, {
          message: task.message,
          promptSource: "user",
          type: "user",
        }),
    )
    live.mod.push(
      {
        door: "delivery",
        kind: "append",
        message: { content: [{ text, type: "text" }], role: "user", type: "user" },
        origin: { kind: "task-notification" },
        uuid: "task-first",
      },
      {
        door: "delivery",
        kind: "append",
        message: { content: [{ text, type: "text" }], role: "user", type: "user" },
        origin: { kind: "engine" },
        uuid: "task-duplicate-text",
      },
      answer("first", "I saw both task notifications."),
    )
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some((message) => message.role === "assistant"),
      "the response after the task notifications",
    )
    const ids = () => conversation(live.frames(SESSION)).map((message) => message.id)
    expect(ids()).toEqual([
      "e:ready",
      "u:typed",
      "e:task-first",
      "e:task-duplicate-text",
      "a:first:0",
    ])

    clock = 12_000
    live.mod.push(answer("second", "The other sample job finished too."))
    await waitFor(async () => ids().includes("a:second:0"), "the second live response")
    await appendFile(path, journalLine(SESSION, "late-task", 11_500, task))
    await waitFor(async () => ids().includes("e:late-task"), "the late transcript row")
    const late = conversation(live.frames(SESSION)).find((message) => message.id === "e:late-task")
    expect(late?.at).toBe(11_500)
    expect(late?.parts).toEqual([
      { text: "Claude Code task notification:", type: "text" },
      { text: summary, type: "text" },
    ])
    expect(live.frames(SESSION).every((frame) => frame.v === 1)).toBe(true)
    await live.control(SESSION, replayRequest, "_INBOX.transcript")
    await waitFor(
      async () => live.answered("_INBOX.transcript") !== undefined,
      "the transcript replay",
    )
    const replay = conversation(live.answered("_INBOX.transcript")?.frames ?? [])
    expect(replay.map((message) => message.id)).toEqual([
      "e:ready",
      "u:typed",
      "e:task-first",
      "e:task-duplicate-text",
      "a:first:0",
      "e:late-task",
      "a:second:0",
    ])
    // The late live frame and both same-time rows carry the same display keys as replay.
    expect(conversation(live.frames(SESSION)).sort((left, right) => left.at - right.at)).toEqual(
      replay,
    )
    expect(
      live.observed.filter((event) => event.kind === "append").map((event) => event.uuid),
    ).toEqual(["typed", "task-first", "task-duplicate-text"])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** The row Claude Code writes of a task notification it hands the model as the next turn's
 *  input, holding `content` (`readClaudeTranscriptEvent`). */
function taskNotificationRow(content: string): Record<string, unknown> {
  return {
    message: { content, role: "user" },
    origin: { kind: "task-notification" },
    promptSource: "system",
    turnOrigin: "task_notification",
    type: "user",
  }
}

// A task notification's row shows its summary alone: the words after the first line that starts
// with `<summary>`, up to the first `</summary>` after them that ends a line or the text, across
// lines. The rest of the wrapper is task bookkeeping, including a local output path.
test.each([
  [
    "the task notification Claude Code writes",
    "<task-notification>\n<task-id>task-1</task-id>\n<output-file>private-task-path</output-file>\n<summary>The sample job finished.</summary>\n<status>completed</status>\n</task-notification>",
    "The sample job finished.",
  ],
  [
    "a summary of two lines, each line ended by a carriage return and a line feed",
    "<task-notification>\r\n<summary>The sample job finished.\r\n  It kept both lines.</summary>\r\n<status>completed</status>\r\n</task-notification>",
    "The sample job finished.\r\n  It kept both lines.",
  ],
  ["a summary that ends the text", "<task-notification>\n<summary>Done.</summary>", "Done."],
  [
    "a summary between a line a carriage return ends and one a line separator ends",
    "<status>completed</status>\r<summary>Done.</summary>\u2028<status>completed</status>",
    "Done.",
  ],
  [
    "a summary after a `<summary>` that starts no line",
    "<task-id>a <summary>quoted</summary></task-id>\n<summary>Done.</summary>\n",
    "Done.",
  ],
  [
    "a summary that holds its close tag before other words",
    "<summary>Wrote </summary> in the log.\nDone.</summary>\n",
    "Wrote </summary> in the log.\nDone.",
  ],
  ["an empty summary", "<task-notification>\n<summary></summary>\n</task-notification>", ""],
] as const)("a task notification shows the words of %s", (_label, content, summary) => {
  expect(readClaudeTranscriptEvent(taskNotificationRow(content), "task", 1_000)).toEqual({
    content: summary,
    id: "task",
    origin: "Claude Code task notification",
    role: "event",
    timestamp: 1_000,
  })
})

const wordlessTask = {
  id: "task",
  origin: "Claude Code task notification",
  role: "event",
  timestamp: 1_000,
} as const

test.each([
  ["no summary", "<task-notification>\n<status>completed</status>\n</task-notification>"],
  [
    "a summary that never closes",
    "<task-notification>\n<summary>Still running.\n</task-notification>",
  ],
  ["a summary whose close tag ends no line", "<summary>Done.</summary> and more"],
] as const)("a task notification that holds %s shows no words", (_label, content) => {
  expect(readClaudeTranscriptEvent(taskNotificationRow(content), "task", 1_000)).toEqual(
    wordlessTask,
  )
})

// The reader runs over each task notification of the journal, live and again at each replay, so
// it reads a row in time that grows with the row's length and no faster: a pattern that tries
// each line that starts with `<summary>` scans to the text's end again from each one.
test.each([
  ["10,000 summary lines that never close", `<summary>${"x".repeat(90)}\n`.repeat(10_000)],
  [
    "10,000 summary lines whose close tags end no line",
    `<summary>${"x".repeat(79)}</summary>y\n`.repeat(10_000),
  ],
] as const)(
  "a task notification of 1,000,000 characters in %s is read within 1,000 ms",
  (_label, content) => {
    expect(content).toHaveLength(1_000_000)
    const started = performance.now()
    const event = readClaudeTranscriptEvent(taskNotificationRow(content), "task", 1_000)
    const took = performance.now() - started

    expect(event).toEqual(wordlessTask)
    expect(took).toBeLessThan(1_000)
  },
)

test("Claude renders native context and one compaction summary in live and replay order", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const attachment = (
    kind: string,
    payload: Record<string, unknown>,
    words?: string | readonly string[],
    renderedRole = "system",
  ) =>
    journalLine(SESSION, kind, 1_000, {
      attachment: { type: kind, ...payload },
      ...(words === undefined
        ? {}
        : {
            rendered: (typeof words === "string" ? [words] : words).map((content) => ({ content })),
            renderedRole,
          }),
      type: "attachment",
    })
  const excluded = {
    attachment: "raw-attachment-fields",
    compactMetadata: "raw-compaction-metadata",
    hookCommand: "raw-hook-command",
    hookStdio: "raw-hook-stdio",
    ignoredHookStatus: "non-conversation-hook-status",
    permissions: "command-permission-snapshot",
    prompt: "private-system-prompt",
    sidechain: "sidechain-context-words",
    sidechainSummary: "sidechain-summary-words",
    wrongParent: "unrelated-summary-words",
    wrongSession: "other-session-context-words",
  }
  const summary =
    "Before compaction the sample job finished.\n" +
    "A line of retained context.\n".repeat(1_000) +
    "The next step is to report it."
  const compactSummary = (content: string, parentUuid = "compact") => ({
    isCompactSummary: true,
    isVisibleInTranscriptOnly: true,
    message: { content, role: "user" },
    parentUuid,
    type: "user",
  })
  const raw = excluded.attachment
  const initial =
    attachment("model", { identity: raw, text: raw }, "Native model") +
    attachment("total_tokens_reminder", { text: "Legacy token count" }) +
    attachment("date", { date: raw }, ["Today is March 24.", "Use UTC."]) +
    attachment("environment", { snapshot: raw }, "The shell is Bash.") +
    attachment("remote_session_change", { url: raw }, "Connected to remote.", "user") +
    attachment("deferred_tools_delta", { addedLines: [raw] }, "Search is now available.") +
    attachment("agent_listing_delta", { addedTypes: [raw] }, "A reviewer is now available.") +
    attachment("skill_listing", { content: raw }, "The skill list changed.") +
    attachment("mcp_instructions_delta", { addedBlocks: [raw] }, "Check the MCP guide.") +
    attachment("task_reminder", { content: raw, itemCount: 3 }, "Review the open tasks.") +
    attachment("invoked_skills", { skills: [raw] }, "Use the selected skill.") +
    attachment("session_context", { context: {} }) +
    attachment(
      "hook_additional_context",
      {
        command: excluded.hookCommand,
        content: [excluded.attachment],
        hookEvent: "SessionStart",
        hookName: excluded.hookCommand,
        stdout: excluded.hookStdio,
        toolUseID: excluded.attachment,
      },
      "The SessionStart hook added context.",
    ) +
    attachment("prompt_snapshot", { systemPrompt: excluded.prompt }, excluded.prompt) +
    attachment("hook_success", { stdout: excluded.hookStdio }, excluded.ignoredHookStatus) +
    attachment("hook_non_blocking_error", { stderr: excluded.hookStdio }) +
    attachment("deferred_tools_record", { entries: [excluded.attachment] }) +
    attachment("command_permissions", {}, excluded.permissions) +
    journalLine(SESSION, "stop-summary", 1_000, {
      subtype: "stop_hook_summary",
      text: excluded.ignoredHookStatus,
      type: "system",
    }) +
    journalLine(SESSION, "wrong-session", 1_000, {
      attachment: { text: excluded.wrongSession, type: "model" },
      sessionId: CLEARED,
      type: "attachment",
    }) +
    journalLine(SESSION, "subagent", 1_000, {
      attachment: { type: "task_reminder" },
      isSidechain: true,
      rendered: [{ content: excluded.sidechain }],
      renderedRole: "system",
      type: "attachment",
    }) +
    journalLine(SESSION, "compact", 1_000, {
      compactMetadata: { summary: excluded.compactMetadata },
      subtype: "compact_boundary",
      type: "system",
    })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 1_001,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(live, path, initial, "e:hook_additional_context")
    expect(conversation(live.frames(SESSION)).some((message) => message.id === "e:compact")).toBe(
      false,
    )
    await appendFile(
      path,
      journalLine(
        SESSION,
        "wrong-summary",
        998,
        compactSummary(excluded.wrongParent, "unrelated"),
      ) +
        journalLine(SESSION, "sidechain-summary", 998, {
          ...compactSummary(excluded.sidechainSummary),
          isSidechain: true,
        }) +
        journalLine(SESSION, "compact-summary", 999, compactSummary(summary)) +
        journalLine(SESSION, "legacy-model", 1_000, {
          attachment: { type: "model", text: "Legacy model identity" },
          parentUuid: "compact-summary",
          type: "attachment",
        }),
    )
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some((message) => message.id === "e:legacy-model"),
      "the live compaction summary and following context",
    )
    live.mod.push(answer("next", "The next answer."))
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some((message) => message.role === "assistant"),
      "the answer after context",
    )
    await live.control(SESSION, replayRequest, "_INBOX.context")
    await waitFor(async () => live.answered("_INBOX.context") !== undefined, "the context replay")
    const replay = conversation(live.answered("_INBOX.context")?.frames ?? [])
    expect(conversation(live.frames(SESSION))).toEqual(replay)
    // The 13 rows of this session's main chain before the boundary that the view draws, all
    // stamped 1 000, each take a millisecond of their own, and the 6 it draws nothing of take
    // none, so the boundary stands at the 14th.
    const compactions = replay.filter((message) => message.id === "e:compact")
    expect(compactions.map((message) => message.at)).toEqual([1_013])
    // The compaction alone is a compaction; every other event stays a notice.
    expect(
      replay.flatMap((message) =>
        message.eventKind === undefined ? [] : [[message.id, message.eventKind]],
      ),
    ).toEqual([["e:compact", "compaction"]])
    expect(replay.map((message) => message.parts)).toEqual(
      [
        ["Claude Code model identity:", "Native model"],
        ["Claude Code token count:", "Legacy token count"],
        ["Claude Code date context:", "Today is March 24.\nUse UTC."],
        ["Claude Code environment context:", "The shell is Bash."],
        ["Claude Code remote session change:", "Connected to remote."],
        ["Claude Code tool list change:", "Search is now available."],
        ["Claude Code agent list change:", "A reviewer is now available."],
        ["Claude Code skill list change:", "The skill list changed."],
        ["Claude Code MCP instructions change:", "Check the MCP guide."],
        ["Claude Code task reminder:", "Review the open tasks."],
        ["Claude Code invoked skills:", "Use the selected skill."],
        ["Claude Code session context:"],
        ["Claude Code SessionStart hook context:", "The SessionStart hook added context."],
        ["Claude Code compaction:", summary],
        ["Claude Code model identity:", "Legacy model identity"],
        ["The next answer."],
      ].map((parts) => parts.map((text) => ({ text, type: "text" }))),
    )
    const wire = JSON.stringify(live.frames(SESSION))
    for (const text of Object.values(excluded)) expect(wire).not.toContain(text)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude projects public attachment text once in live and replay order", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const rendered = (...bodies: readonly unknown[]) => bodies.map((content) => ({ content }))
  const native = (
    id: string,
    type: string,
    payload: Record<string, unknown>,
    words?: readonly { content: unknown }[],
  ) =>
    journalLine(SESSION, id, 1_000, {
      attachment: { ...payload, type },
      rendered: words,
      renderedRole: "system",
      type: "attachment",
    })
  const raw = "private-raw-attachment-sentinel"
  const pollEnvelope = "private-poll-envelope-sentinel"
  const pollMetadata = "private-poll-metadata-sentinel"
  const pollRendered = "forged-poll-rendered-sentinel"
  const pollMod = "private-poll-mod-sentinel"
  const envelopes = [{ text: pollEnvelope }]
  const poll = native("poll", "poll_events", { envelopes })
  const memoryPath = "/private/nested-memory/CLAUDE.md"
  const planPath = "/private/plans/plan.md"
  const workDir = "/private/workdir"
  const extraDir = `${workDir}/private-extra`
  const oldDir = "/private/previous-workdir"
  const rootExtra = "/private/root-extra"
  const dataDir = "/data/"
  const longDir = "/home/agent"
  const userDir = "~bob"
  const hostDir = "\\\\server"
  const hookName = "PostToolUse:Bash"
  const hookCommand = "/private/blocking-hook-command --quiet"
  const bareCommand = "npm test"
  const local = "[local path]"
  const hook = "[hook metadata]"
  const rootMentions = ["/", "~", "\\", "C:/", "file:", "~/", "file:///"]
  const localMentions = [
    "/private/mentioned.md",
    "~/private-home.md",
    "C:\\private\\mentioned.md",
    "file:///private/reference.md",
  ]
  const publicUrl = "https://example.test/guide/~author"
  const mentionSuffix =
    ". File contents are not attached automatically in this session: if these are files or directories in your working directory, read them with your file tools before responding."
  const mentions = [...rootMentions, publicUrl, ...localMentions]
  const publicMentions = [...rootMentions, publicUrl, ...localMentions.map(() => local)]
  const { partChars } = AGENT_STREAM_LIMITS
  const marker = AGENT_STREAM_TRUNCATION_SUFFIX
  const exact = `${"x".repeat(partChars - 2)}🚀`
  const beforePair = "z".repeat(partChars - 1)
  const overflow = `${beforePair}🚀This tail does not fit.`
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 1_001,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(
      live,
      path,
      native("initial", "model", { text: "Legacy model" }),
      "e:initial",
    )
    const notice = (
      id: string,
      name: string,
      type: "attachment" | "system",
      text: string,
    ): Extract<ModEvent, { kind: "append" }> => ({
      ...prompt(id, text),
      at: 1_001,
      door: "delivery",
      message: { content: [{ text, type: "text" }], name, type },
      origin: { kind: "engine" },
    })
    const reports: ModEvent[] = [
      notice("mcp", "mcp_resource", "attachment", raw),
      notice("private-mod", "prefix_delta", "attachment", raw),
      notice("poll", "poll_events", "attachment", pollMod),
      notice("poll-mod-only", "poll_events", "attachment", pollMod),
      {
        ...prompt("queued", "My queued input."),
        at: 1_001,
        door: "delivery",
        message: {
          content: [{ text: "My queued input.", type: "text" }],
          name: "queued_command",
          role: "user",
          type: "attachment",
        },
        origin: { kind: "composer" },
      },
      notice("note", "prefix_delta", "system", "Unrelated note."),
    ]
    live.mod.push(...reports)
    // Claude Code writes a delivery row after the mod reports it (`hooks/mod.ts`): the journal
    // holds these rows only once the stream has taken every report, so the queued input is
    // anchored before the follower reads its line and takes a whole place, not the slot kept for a
    // row the follower reads first.
    await waitFor(
      async () => reports.every((report) => live.observed.includes(report)),
      "the stream to take the mod's reports",
    )
    await appendFile(
      path,
      [
        native("new", "future_context", { text: raw }, rendered("New context.")),
        native(
          "mcp",
          "mcp_resource",
          { content: { contents: [{ blob: raw }] } },
          rendered([
            { type: "text", text: "Full contents of resource:" },
            { type: "text", text: "Read the public guide." },
          ]),
        ),
        native(
          "env",
          "environment",
          {
            changes: [{ field: "workingDirectory", from: oldDir }],
            snapshot: { additionalWorkingDirectories: [extraDir], workingDirectory: workDir },
          },
          rendered(`Working directory: ${workDir} (was ${oldDir})\nAdditional: ${extraDir}`),
        ),
        native(
          "env-root",
          "environment",
          { snapshot: { additionalWorkingDirectories: [rootExtra], workingDirectory: "/" } },
          rendered(
            `Working directory: /\nAdditional: ${rootExtra}\nRead https://example.test/a/b and docs/guide.md.`,
          ),
        ),
        native(
          "env-short",
          "environment",
          { snapshot: { workingDirectory: "/app" } },
          rendered(
            'Working directory: /app\nEdit src/app/main.ts, see https://example.test/application, read /app/README.md and "/app", keep /app.old, run ./app/x, end at /app. Last: /app',
          ),
        ),
        native(
          "env-sep",
          "environment",
          { snapshot: { workingDirectory: dataDir } },
          rendered(`Working directory: ${dataDir}\nRead ${dataDir}x and src/data/x.`),
        ),
        native(
          "env-long",
          "environment",
          { snapshot: { workingDirectory: longDir } },
          rendered(
            `Working directory: ${longDir}\nOld copy ${longDir}-old, build with -I${longDir}/include, clone ${longDir}.git.`,
          ),
        ),
        native(
          "env-home",
          "environment",
          { snapshot: { workingDirectory: "~/app" } },
          rendered('Working directory: ~/app\nOpen "~/app", keep ~/app-old.'),
        ),
        native(
          "env-account",
          "environment",
          { snapshot: { additionalWorkingDirectories: [hostDir], workingDirectory: userDir } },
          rendered(
            `Working directory: ${userDir}\nAdditional: ${hostDir}\nOld ${userDir}-old, share x${hostDir}2.`,
          ),
        ),
        native(
          "memory",
          "nested_memory",
          { content: { content: raw, path: memoryPath } },
          rendered(`Contents of ${memoryPath}:\n\nKeep the public instruction.`),
        ),
        native(
          "plan",
          "plan_mode",
          { planFilePath: planPath },
          rendered(`A plan exists at ${planPath}. Read it before making edits.`),
        ),
        native(
          "blocked",
          "hook_blocking_error",
          {
            blockingError: {
              blockingError: `[${hookCommand}]: The hook declined.\n`,
              command: hookCommand,
            },
            hookEvent: "PostToolUse",
            hookName,
          },
          rendered(
            `<system-reminder>\n${hookName} hook blocking error from command: "${hookCommand}": [${hookCommand}]: The hook declined.\n\n</system-reminder>`,
          ),
        ),
        native(
          "blocked-bare",
          "hook_blocking_error",
          {
            blockingError: {
              blockingError: `[${bareCommand}]: Fix the ${bareCommand}s.\n`,
              command: bareCommand,
            },
            hookEvent: "PostToolUse",
            hookName,
          },
          rendered(
            `<system-reminder>\n${hookName} hook blocking error from command: "${bareCommand}": [${bareCommand}]: Fix the ${bareCommand}s.\n\n</system-reminder>`,
          ),
        ),
        native(
          "success",
          "hook_success",
          {
            content: "UserPromptExpansion set the context.",
            hookEvent: "UserPromptExpansion",
            hookName: "UserPromptExpansion",
          },
          rendered(
            "<system-reminder>UserPromptExpansion hook success: UserPromptExpansion set the context.</system-reminder>",
          ),
        ),
        native(
          "hook-context",
          "hook_additional_context",
          {
            content: ["Use the UserPromptSubmit hook example."],
            hookEvent: "UserPromptSubmit",
            hookName: "UserPromptSubmit",
          },
          rendered(
            "<system-reminder>\nUserPromptSubmit hook additional context: Use the UserPromptSubmit hook example.\n</system-reminder>",
          ),
        ),
        native(
          "stopped",
          "hook_stopped_continuation",
          { hookEvent: "Stop", hookName: "Stop:fixture", message: "Stop:fixture ended the turn." },
          rendered("Stop:fixture hook stopped continuation: Stop:fixture ended the turn."),
        ),
        native("hook-no-words", "hook_additional_context", { hookEvent: raw, hookName }),
        native(
          "mentions",
          "at_mention_reference",
          { mentions },
          rendered(`The user @-mentioned ${mentions.join(", ")}${mentionSuffix}`),
        ),
        native("reminder", "batching_reminder_sent", {
          clearAt: "next_user_message",
          text: "Send a batching reminder.",
        }),
        native("clear", "batching_reminder_sent", { clearAt: "next_user_message", text: "" }),
        native("wrong-clear", "secondary_reminder_sent", { clearAt: "later", text: raw }),
        native("status", "hook_success", { hookEvent: "PostToolUse" }, rendered(raw)),
        native("raw", "raw_only", { content: [{ type: "text", text: raw }], text: raw }),
        native("prefix", "prefix_delta", {}, rendered(raw)),
        native("image-paths", "inlined_image_paths", {}, rendered(raw)),
        native("tool-snapshot", "file", { content: { text: raw } }, rendered(raw)),
        poll,
        // A defined deliveredVia marks transport even when the value is falsy.
        native("poll-marker", "poll_events", { deliveredVia: "", envelopes }),
        native("image", "unknown_kind", {}, rendered([{ type: "image", source: { data: raw } }])),
        native("invalid", "unknown_kind", {}, rendered([{ type: "tool_result", text: raw }])),
        native("unsafe", "/private/unsafe-kind", {}, rendered(raw)),
        journalLine(SESSION, "system", 1_000, {
          attachment: { type: "future_context" },
          rendered: rendered(raw),
          subtype: "system_prompt",
          type: "system",
        }),
        native("exact", "exact_context", {}, rendered(exact)),
        native(
          "poll-forged",
          "poll_events",
          { envelopes, metadata: pollMetadata },
          rendered(pollRendered),
        ),
        poll,
        native("overflow", "large_context", {}, rendered(overflow)),
        native("queued", "queued_command", { prompt: "My queued input." }, rendered(raw)),
      ].join(""),
    )
    const liveMessages = () => conversation(live.frames(SESSION))
    await waitFor(
      async () =>
        liveMessages().some(({ id }) => id === "e:overflow") &&
        liveMessages().some(({ id }) => id === "u:queued"),
      "the last journal row and the queued input",
    )
    await live.control(SESSION, replayRequest, "_INBOX.attachments")
    await waitFor(
      async () => live.answered("_INBOX.attachments") !== undefined,
      "the attachment replay",
    )
    const replay = conversation(live.answered("_INBOX.attachments")?.frames ?? [])
    expect(liveMessages()).toEqual(replay)
    // Each journal row the view draws, all stamped 1 000, takes the millisecond after the row
    // before it, a row it draws nothing of takes none, and the second copy of `poll`'s row keeps
    // the first's place. The queued input stands at its own journal row, which takes a place as
    // the live view drew it. The unrelated note names no row the transcript holds, so it waits for
    // a place while the follower runs.
    expect(
      replay.map(({ at, id, parts }) => [
        at,
        id,
        ...parts.map((part) => part.type === "text" && part.text),
      ]),
    ).toEqual([
      [1_000, "e:initial", "Claude Code model identity:", "Legacy model"],
      [1_001, "e:new", "Claude Code future_context:", "New context."],
      [
        1_002,
        "e:mcp",
        "Claude Code mcp_resource:",
        "Full contents of resource:\nRead the public guide.",
      ],
      [
        1_003,
        "e:env",
        "Claude Code environment context:",
        `Working directory: ${local} (was ${local})\nAdditional: ${local}`,
      ],
      [
        1_004,
        "e:env-root",
        "Claude Code environment context:",
        `Working directory: /\nAdditional: ${local}\nRead https://example.test/a/b and docs/guide.md.`,
      ],
      [
        1_005,
        "e:env-short",
        "Claude Code environment context:",
        `Working directory: ${local}\nEdit src/app/main.ts, see https://example.test/application, read ${local}/README.md and "${local}", keep /app.old, run ./app/x, end at ${local}. Last: ${local}`,
      ],
      [
        1_006,
        "e:env-sep",
        "Claude Code environment context:",
        `Working directory: ${local}\nRead ${local}x and src/data/x.`,
      ],
      [
        1_007,
        "e:env-long",
        "Claude Code environment context:",
        `Working directory: ${local}\nOld copy ${local}-old, build with -I${local}/include, clone ${local}.git.`,
      ],
      [
        1_008,
        "e:env-home",
        "Claude Code environment context:",
        `Working directory: ${local}\nOpen "${local}", keep ~/app-old.`,
      ],
      [
        1_009,
        "e:env-account",
        "Claude Code environment context:",
        `Working directory: ${local}\nAdditional: ${local}\nOld ${local}-old, share x${local}2.`,
      ],
      [
        1_010,
        "e:memory",
        "Claude Code nested_memory:",
        `Contents of ${local}:\n\nKeep the public instruction.`,
      ],
      [
        1_011,
        "e:plan",
        "Claude Code plan_mode:",
        `A plan exists at ${local}. Read it before making edits.`,
      ],
      [
        1_012,
        "e:blocked",
        "Claude Code PostToolUse hook blocking error:",
        `<system-reminder>\nblocking error from command: "${hook}": [${hook}]: The hook declined.\n\n</system-reminder>`,
      ],
      [
        1_013,
        "e:blocked-bare",
        "Claude Code PostToolUse hook blocking error:",
        `<system-reminder>\nblocking error from command: "${hook}": [${hook}]: Fix the ${hook}s.\n\n</system-reminder>`,
      ],
      [
        1_014,
        "e:success",
        "Claude Code UserPromptExpansion hook success:",
        "<system-reminder>success: UserPromptExpansion set the context.</system-reminder>",
      ],
      [
        1_015,
        "e:hook-context",
        "Claude Code UserPromptSubmit hook context:",
        "<system-reminder>\nadditional context: Use the UserPromptSubmit hook example.\n</system-reminder>",
      ],
      [
        1_016,
        "e:stopped",
        "Claude Code Stop hook stopped continuation:",
        "stopped continuation: Stop:fixture ended the turn.",
      ],
      [1_017, "e:hook-no-words", "Claude Code hook context:"],
      [
        1_018,
        "e:mentions",
        "Claude Code at_mention_reference:",
        `The user @-mentioned ${publicMentions.join(", ")}${mentionSuffix}`,
      ],
      [1_019, "e:reminder", "Claude Code batching_reminder_sent:", "Send a batching reminder."],
      [
        1_020,
        "e:prefix",
        "Claude Code prefix_delta:",
        "The request prefix or system prompt changed.",
      ],
      [1_021, "e:tool-snapshot", "Claude Code file context:", "[file]"],
      [1_022, "e:poll", "Claude Code poll_events:", "Claude Code saved no words for this event."],
      [1_023, "e:exact", "Claude Code exact_context:", exact],
      [
        1_024,
        "e:poll-forged",
        "Claude Code poll_events:",
        "Claude Code saved no words for this event.",
      ],
      [1_025, "e:overflow", "Claude Code large_context:", beforePair + marker],
      [1_026, "u:queued", "My queued input."],
    ])
    // Once the session's events end, no follower place can come for the note: it goes out after
    // the newest row.
    live.mod.close()
    await waitFor(async () => liveMessages().some(({ id }) => id === "e:note"), "the note")
    const note = liveMessages().at(-1)
    expect([
      note?.at,
      note?.id,
      ...(note?.parts ?? []).map((part) => part.type === "text" && part.text),
    ]).toEqual([1_027, "e:note", "Claude Code:", "Unrelated note."])
    const wire = JSON.stringify(live.frames(SESSION))
    for (const secret of [
      raw,
      pollEnvelope,
      pollMetadata,
      pollRendered,
      pollMod,
      memoryPath,
      planPath,
      workDir,
      extraDir,
      oldDir,
      rootExtra,
      longDir,
      userDir,
      hostDir,
      ...localMentions,
      hookName,
      hookCommand,
      bareCommand,
    ]) {
      expect(wire).not.toContain(JSON.stringify(secret).slice(1, -1))
    }
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** Words a mod's copy of a delivery holds that the transcript's projection of its row leaves out:
 *  an attachment's raw content, a task notification's local output path. */
const PRIVATE_WORDS = "private-mod-delivery-sentinel"

/** A delivery as the mod reports it, its row as Claude Code writes it, and the frame of that row
 *  the live view may show: the transcript's projection, or the row without the mod's words. */
interface Delivery {
  readonly report: Extract<ModEvent, { kind: "append" }>
  readonly line: string
  readonly shown: readonly unknown[]
}

const DELIVERIES: Readonly<
  Record<
    | "an engine attachment"
    | "an engine task notification with words after it"
    | "a queued task notification",
    (id: string, at: number) => Delivery
  >
> = {
  "an engine attachment": (id, at) => ({
    report: {
      ...prompt(id, PRIVATE_WORDS),
      at,
      door: "delivery",
      message: {
        content: [{ text: PRIVATE_WORDS, type: "text" }],
        name: "mcp_resource",
        type: "attachment",
      },
      origin: { kind: "engine" },
    },
    line: journalLine(SESSION, id, at, {
      attachment: { content: { contents: [{ blob: PRIVATE_WORDS }] }, type: "mcp_resource" },
      rendered: [{ content: [{ text: `The public words of ${id}.`, type: "text" }] }],
      renderedRole: "system",
      type: "attachment",
    }),
    shown: [`e:${id}`, "Claude Code mcp_resource:", `The public words of ${id}.`],
  }),
  "an engine task notification with words after it": (id, at) => {
    // Claude Code puts some notices' words after the wrapper, as a stalled shell's "Last output:".
    // A bare wrapper's mod copy is not drawn at all.
    const text = taskNotificationText(
      id,
      PRIVATE_WORDS,
      `The summary of ${id}.`,
      `\nLast output:\n${PRIVATE_WORDS}`,
    )
    return {
      report: { ...prompt(id, text), at, door: "delivery", origin: { kind: "engine" } },
      line: journalLine(SESSION, id, at, taskNotificationRow(text)),
      shown: [`e:${id}`, "Claude Code task notification:", `The summary of ${id}.`],
    }
  },
  // A task notification Claude Code enqueues with no origin, as for a task a person stopped, comes
  // mid-turn as a queued command whose origin names no source, inside a system reminder and its
  // header. The transcript's projection of its row shows the summary alone.
  "a queued task notification": (id, at) => {
    const text = [
      "<system-reminder>",
      "[SYSTEM NOTIFICATION - NOT USER INPUT]",
      "This is an automated background-task event, NOT a message from the user.",
      "",
      taskNotificationText(id, PRIVATE_WORDS, `The summary of ${id}.`),
      "</system-reminder>",
    ].join("\n")
    return {
      report: {
        ...prompt(id, text),
        at,
        door: "delivery",
        message: {
          content: [{ text, type: "text" }],
          name: "queued_command",
          type: "attachment",
        },
        origin: { kind: "unclassified" },
      },
      line: journalLine(SESSION, id, at, {
        attachment: { commandMode: "task-notification", prompt: text, type: "queued_command" },
        type: "attachment",
      }),
      shown: [`e:${id}`, "Claude Code task notification:", `The summary of ${id}.`],
    }
  },
}

/** The latest frame of the message `id` in `frames`, as its id and the text of each part. */
function lastShown(frames: readonly AgentStreamFrame[], id: string): unknown[] | undefined {
  const message = conversation(frames).findLast((row) => row.id === id)
  return message === undefined
    ? undefined
    : [message.id, ...message.parts.map((part) => part.type === "text" && part.text)]
}

// The mod can report a delivery before Claude Code writes its row. The row waits for the follower,
// and on every path that sends it no frame holds a word the transcript's projection of the row
// leaves out.
for (const [kind, delivery] of Object.entries(DELIVERIES)) {
  describe(`${kind} reported before its row is written`, () => {
    test("shows only what the transcript shows of it, as the follower catches up and once it is live", async () => {
      const configDir = await transcriptState()
      const path = transcriptPath(configDir, SESSION)
      await mkdir(dirname(path), { recursive: true })
      const discovered = Promise.withResolvers<string>()
      const live = running(undefined, SESSION, {
        now: () => 9_000,
        transcript: { configDir, discover: () => discovered.promise, sessionId: SESSION },
      })
      const early = delivery("before-discovery", 1_001)
      const late = delivery("after-discovery", 1_003)
      try {
        await live.control(SESSION, watchRequest)
        await replayOf(live, "_INBOX.restored")
        live.mod.push(early.report)
        await settle()
        await writeFile(path, early.line)
        discovered.resolve(path)
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("e:before-discovery"),
          "the row the follower caught up on",
        )
        // The step goes out once the read-through the delivery asks for has ended, and the
        // delivery's row is not written yet.
        live.mod.push(late.report, stepAt("turn", "A step.", 1_004, true))
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("a:turn:0"),
          "the read-through",
        )
        await appendFile(path, late.line)
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("e:after-discovery"),
          "the live row",
        )
        const replay = (await replayOf(live, "_INBOX.after")).frames
        for (const frames of [live.frames(SESSION), replay]) {
          expect(lastShown(frames, "e:before-discovery")).toEqual([...early.shown])
          expect(lastShown(frames, "e:after-discovery")).toEqual([...late.shown])
          expect(JSON.stringify(frames)).not.toContain(PRIVATE_WORDS)
        }
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })

    test("shows only what the transcript shows of it when Claude Code writes a row reported after it first", async () => {
      const { options, path } = await followedSession()
      const live = running(undefined, SESSION, options)
      const held = delivery("held", 1_001)
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        live.mod.push(
          held.report,
          reportedPrompt("later", 1_002),
          stepAt("turn", "A step.", 1_003, true),
        )
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("a:turn:0"),
          "the read-through",
        )
        await appendFile(
          path,
          journalLine(SESSION, "later", 1_002, {
            message: { content: "The prompt later.", role: "user" },
            type: "user",
          }),
        )
        await waitFor(async () => placesById(live.frames(SESSION)).has("u:later"), "the later row")
        await appendFile(path, held.line + contextLine("after", null, 1_005))
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("e:after"),
          "the row after the delivery",
        )
        expect(lastShown(live.frames(SESSION), "e:held")).toEqual([...held.shown])
        expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })

    // More deliveries than the cap wait, each one a row the transcript projects itself.
    test("goes out without the mod's words when more rows wait than the cap", async () => {
      const { options, path } = await followedSession()
      const live = running(undefined, SESSION, options)
      const oldest = delivery("oldest", 1_001)
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        live.mod.push(
          oldest.report,
          ...Array.from(
            { length: AGENT_STREAM_HELD_ROWS_MAX },
            (_, index) => delivery(`waiting-${index}`, 60_000 + index).report,
          ),
        )
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("e:oldest"),
          "the oldest held row",
        )
        expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })

    test("keeps the mod's words off the wire while more deliveries than the cap come and go", async () => {
      const { options, path } = await followedSession()
      const live = running(undefined, SESSION, options)
      const batches = 6
      const perBatch = Math.ceil(AGENT_STREAM_HELD_ROWS_MAX / (batches - 1))
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        live.mod.push(
          delivery("never-written", 1_001).report,
          stepAt("turn-0", "A step.", 1_002, true),
        )
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("a:turn-0:0"),
          "the first read-through",
        )
        // Each batch's rows are written, and the follower reads them, before the next batch, so
        // no more rows wait at once than the cap.
        for (let batch = 1; batch <= batches; batch += 1) {
          const at = 2_000 + batch * perBatch
          const rows = Array.from({ length: perBatch }, (_, index) =>
            delivery(`batch-${batch}-${index}`, at + index),
          )
          live.mod.push(
            ...rows.map(({ report }) => report),
            stepAt(`turn-${batch}`, "A step.", at + perBatch, true),
          )
          await waitFor(
            async () => placesById(live.frames(SESSION)).has(`a:turn-${batch}:0`),
            `batch ${batch}'s read-through`,
          )
          await appendFile(path, rows.map(({ line }) => line).join(""))
          await waitFor(
            async () => placesById(live.frames(SESSION)).has(`e:batch-${batch}-${perBatch - 1}`),
            `batch ${batch}'s last row`,
          )
        }
        expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })

    test("goes out without the mod's words when the bound passes before its row is written", async () => {
      const { options, path } = await followedSession()
      const live = running(undefined, SESSION, {
        ...options,
        heldRowMs: AGENT_STREAM_HELD_ROW_MS,
      })
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        jest.useFakeTimers()
        try {
          live.mod.push(delivery("bounded", 1_001).report, stepAt("turn", "A step.", 1_002, true))
          await turnsUntil("the read-through", () =>
            placesById(live.frames(SESSION)).has("a:turn:0"),
          )
          jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
          await settle()
        } finally {
          jest.useRealTimers()
        }
        expect(placesById(live.frames(SESSION)).has("e:bounded")).toBe(true)
        expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })

    test("goes out without the mod's words when the session moves before its row is written", async () => {
      const { options, path } = await followedSession()
      const live = running(undefined, SESSION, options)
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        live.mod.push(delivery("moved", 1_001).report)
        await settle()
        live.mod.moveSession(CLEARED)
        await waitFor(
          async () => placesById(live.frames(SESSION)).has("e:moved"),
          "the held row the move sends",
        )
        expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
      } finally {
        live.runner.stop()
        live.mod.close()
      }
    })
  })
}

// The mod's copy of an attachment the engine delivers goes out on its own when no follower reads
// the transcript, and then it is the only copy a viewer sees: it carries no words of the
// attachment (`isEngineAttachment`), so the raw attachment reaches no frame.
test("the mod's copy of an engine attachment goes out without its words when no follower reads the transcript", async () => {
  const live = running(undefined, SESSION, { now: () => 1_001 })
  try {
    await live.control(SESSION, watchRequest)
    live.mod.push(DELIVERIES["an engine attachment"]("mcp", 1_001).report)
    await waitFor(
      async () => placesById(live.frames(SESSION)).has("e:mcp"),
      "the mod's copy of the attachment",
    )
    expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude projects native mention content once in live and JSON replay order", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const privatePath = "/private/native-mention/absolute-metadata"
  const privateFields = "private-native-mention-fields"
  const imageBytes = "private-native-image-base64"
  const pdfBytes = "private-native-pdf-base64"
  const notebookBytes = "private-native-notebook-image-data"
  const prefixWords = "private-native-prefix-system-prompt-words"
  const unconfirmed = "unconfirmed-over-token-limit-file-contents"
  const narrated = `Called the Read tool: ${privatePath}\n${privateFields}`
  // Each row links to the row before it, as Claude Code writes them, so a read of the transcript
  // walks them all; the second `file` is its first line written again.
  const parents: Record<string, string> = {
    after: "image-paths",
    directory: "file",
    image: "directory",
    "image-paths": "prefix",
    notebook: "image",
    "over-limit": "pdf",
    pdf: "notebook",
    prefix: "over-limit",
  }
  const native = (id: string, attachment: Record<string, unknown>, rendered = narrated) =>
    journalLine(SESSION, id, 1_000, {
      attachment,
      parentUuid: parents[id] ?? null,
      rendered: [{ content: rendered }],
      renderedRole: "system",
      type: "attachment",
    })
  const file = native("file", {
    content: {
      file: {
        content: "Public file words.\nSecond line.",
        filePath: privatePath,
        numLines: 2,
        startLine: 1,
        totalLines: 2,
        extra: privateFields,
      },
      type: "text",
    },
    displayPath: "docs/notes.md",
    filename: privatePath,
    type: "file",
  })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 1_001,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(live, path, file, "e:file")
    await appendFile(
      path,
      [
        native("directory", {
          content: "alpha.ts\nbeta.ts",
          displayPath: "../shared",
          path: privatePath,
          type: "directory",
        }),
        native("image", {
          content: {
            file: { base64: imageBytes, filePath: privatePath, type: "image/png" },
            type: "image",
          },
          displayPath: "pictures/chart.png",
          filename: privatePath,
          type: "file",
        }),
        native("notebook", {
          content: {
            file: {
              cells: [
                { cellType: "markdown", cell_id: privateFields, source: "# Results" },
                {
                  cellType: "code",
                  cell_id: privateFields,
                  language: "python",
                  outputs: [
                    { output_type: "stream", text: "2" },
                    { image: { image_data: notebookBytes, media_type: "image/png" } },
                    { extra: privateFields },
                  ],
                  source: "print(2)",
                },
              ],
              filePath: privatePath,
              extra: privateFields,
            },
            type: "notebook",
          },
          displayPath: "../notebooks/results.ipynb",
          filename: privatePath,
          type: "file",
        }),
        native("pdf", {
          content: {
            file: { base64: pdfBytes, filePath: privatePath, originalSize: 123 },
            type: "pdf",
          },
          displayPath: "docs/report.pdf",
          filename: privatePath,
          type: "file",
        }),
        // zHe's token guard precedes its saved-rendering branch, so even this rendering proves nothing.
        native(
          "over-limit",
          {
            content: { file: { content: unconfirmed, filePath: privatePath }, type: "text" },
            displayPath: "../large.txt",
            filename: privatePath,
            overTokenLimit: true,
            type: "file",
          },
          unconfirmed,
        ),
        // Claude Code 2.1.311 producer: bytes [251104250, 251106300), I5t -> prefix_delta.
        native("prefix", { text: prefixWords, type: "prefix_delta" }, prefixWords),
        native("image-paths", { paths: [privatePath], type: "inlined_image_paths" }),
        file,
        native("after", { text: "Following context.", type: "model" }, "Following context."),
      ].join(""),
    )
    for (const name of ["file", "directory", "prefix_delta", "inlined_image_paths"]) {
      live.mod.push({
        ...prompt(`mod-${name}`, privateFields),
        at: 1_000,
        door: "delivery",
        message: { content: [{ text: privateFields, type: "text" }], name, type: "attachment" },
        origin: { kind: "engine" },
      })
    }
    await waitFor(
      async () => conversation(live.frames(SESSION)).some(({ id }) => id === "e:after"),
      "the native mention context and following row",
    )
    await live.control(SESSION, replayRequest, "_INBOX.native-mentions")
    await waitFor(
      async () => live.answered("_INBOX.native-mentions") !== undefined,
      "the native mention replay",
    )
    const replay = live.answered("_INBOX.native-mentions")?.frames ?? []
    const messages = conversation(replay)
    expect(conversation(live.frames(SESSION))).toEqual(messages)
    expect(
      messages.map(({ id, parts }) => [id, ...parts.map((part) => "text" in part && part.text)]),
    ).toEqual([
      ["e:file", "Claude Code file context:", "docs/notes.md\nPublic file words.\nSecond line."],
      ["e:directory", "Claude Code directory context:", "../shared\nalpha.ts\nbeta.ts"],
      ["e:image", "Claude Code file context:", "pictures/chart.png\n[image]"],
      [
        "e:notebook",
        "Claude Code file context:",
        "../notebooks/results.ipynb\n[notebook]\n# Results\nprint(2)\n2\n[image]",
      ],
      ["e:pdf", "Claude Code file context:", "docs/report.pdf\n[pdf]"],
      [
        "e:over-limit",
        "Claude Code file context:",
        "../large.txt\nFile contents omitted. The record does not confirm whether they reached the model.",
      ],
      ["e:prefix", "Claude Code prefix_delta:", "The request prefix or system prompt changed."],
      ["e:after", "Claude Code model identity:", "Following context."],
    ])
    const reloaded = running(undefined, SESSION, {
      now: () => 1_001,
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await reloaded.control(SESSION, watchRequest)
      await reloaded.control(SESSION, replayRequest, "_INBOX.reloaded-mentions")
      await waitFor(
        async () => reloaded.answered("_INBOX.reloaded-mentions") !== undefined,
        "the reloaded native mention replay",
      )
      const restored = reloaded.answered("_INBOX.reloaded-mentions")?.frames ?? []
      expect(conversation(restored)).toEqual(messages)
      const wire = JSON.stringify([live.frames(SESSION), replay, restored])
      for (const secret of [
        privatePath,
        privateFields,
        imageBytes,
        pdfBytes,
        notebookBytes,
        prefixWords,
        unconfirmed,
        narrated,
      ]) {
        expect(wire).not.toContain(secret)
      }
    } finally {
      reloaded.runner.stop()
      reloaded.mod.close()
    }
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude projects native mention names with basename fallbacks and capped bodies", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const privatePath = "/private/native-fallback/metadata"
  const names = [
    [undefined, "metadata"],
    ["", "metadata"],
    [privatePath, "metadata"],
    ["/", ""],
    ["~", ""],
    ["~/private", ""],
    ["\\", ""],
    ["\\private\\file", "file"],
    ["\\\\server\\private\\file", "file"],
    ["C:\\private\\file", "file"],
    ["C:/private/file", "file"],
    ["C:private", ""],
    ["C:/", ""],
    ["file:", ""],
    ["file:///private/file", ""],
    ["https://private.example/file", ""],
    ["/private/fallback-file", "fallback-file"],
    ["/private/fallback-directory", "fallback-directory"],
  ] as const
  const native = (id: string, attachment: Record<string, unknown>) =>
    journalLine(SESSION, id, 1_000, {
      attachment: { filename: privatePath, path: privatePath, ...attachment },
      rendered: [{ content: `Private narration of ${privatePath}` }],
      type: "attachment",
    })
  const { partChars } = AGENT_STREAM_LIMITS
  const prefix = "../large.txt\n"
  const beforePair = "x".repeat(partChars - prefix.length - 1)
  const cappedText = `${prefix}${beforePair}${AGENT_STREAM_TRUNCATION_SUFFIX}`
  const directoryPrefix = "../listing\n"
  const listing = "entry\n".repeat(partChars)
  const notebookPrefix = "large.ipynb\n[notebook]\n"
  const cell = "a".repeat(partChars - notebookPrefix.length)
  const lines =
    names
      .map(([displayPath], index) =>
        native(`name-${index}`, {
          content:
            index % 2 === 0
              ? { file: { content: "Public words.", filePath: privatePath }, type: "text" }
              : "Public words.",
          displayPath,
          type: index % 2 === 0 ? "file" : "directory",
        }),
      )
      .join("") +
    native("large-text", {
      content: { file: { content: `${beforePair}🚀cut-file-tail` }, type: "text" },
      displayPath: "../large.txt",
      type: "file",
    }) +
    native("large-directory", {
      content: listing,
      displayPath: "../listing",
      type: "directory",
    }) +
    native("large-notebook", {
      content: {
        file: { cells: [{ source: cell }, { source: "cut-notebook-tail" }] },
        type: "notebook",
      },
      displayPath: "large.ipynb",
      type: "file",
    }) +
    native("empty-file", {
      content: { file: { content: "" }, type: "text" },
      displayPath: "empty.txt",
      type: "file",
    }) +
    native("empty-directory", { content: "", displayPath: "empty", type: "directory" })
  await writeFile(path, "")
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  try {
    await watchThenWrite(live, path, lines, "e:empty-directory")
    await live.control(SESSION, replayRequest, "_INBOX.mention-bounds")
    await waitFor(
      async () => live.answered("_INBOX.mention-bounds") !== undefined,
      "the bounded mention replay",
    )
    const replay = live.answered("_INBOX.mention-bounds")?.frames ?? []
    const messages = conversation(replay)
    expect(conversation(live.frames(SESSION))).toEqual(messages)
    const bodies = messages.map(({ parts }) =>
      parts
        .slice(1)
        .map((part) => "text" in part && part.text)
        .join("\n"),
    )
    expect(bodies).toEqual([
      ...names.map(([, name]) => `${name === "" ? "" : `${name}\n`}Public words.`),
      cappedText,
      directoryPrefix +
        listing.slice(0, partChars - directoryPrefix.length) +
        AGENT_STREAM_TRUNCATION_SUFFIX,
      notebookPrefix + cell + AGENT_STREAM_TRUNCATION_SUFFIX,
      "empty.txt\n[empty file]",
      "empty\n[empty directory]",
    ])
    for (const body of bodies) {
      expect(body.length).toBeLessThanOrEqual(partChars + AGENT_STREAM_TRUNCATION_SUFFIX.length)
    }
    const wire = JSON.stringify([live.frames(SESSION), replay])
    for (const secret of [privatePath, "Private narration", "cut-file-tail", "cut-notebook-tail"]) {
      expect(wire).not.toContain(secret)
    }
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a task delivery before discovery stays private and delayed mod snapshots keep source order", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const discovered = Promise.withResolvers<string>()
  const live = running(undefined, SESSION, {
    now: () => 9_000,
    transcript: { configDir, discover: () => discovered.promise, sessionId: SESSION },
  })
  const summary = "Background work finished."
  const wrapper = taskNotificationText("task-record", "private-task-path", summary)
  try {
    await watchRestored(live)
    live.mod.push(
      {
        ...prompt("task", wrapper),
        door: "delivery",
        origin: { kind: "engine" },
      },
      { ...prompt("prompt", "The user's input."), at: 1_001 },
      { ...answer("turn", "First step."), at: 1_003 },
      { ...answer("turn", "Second step."), at: 1_003, index: 1 },
    )
    await settle()
    expect(live.observed).toHaveLength(4)
    // The prompt waits for the place the follower gives its row; each step goes out at its own
    // time or a millisecond after the frame before it.
    expect(conversation(live.frames(SESSION)).map((row) => row.at)).toEqual([1_003, 1_004])
    expect(JSON.stringify(live.frames(SESSION))).not.toContain("private-task-path")
    await writeFile(
      path,
      journalLine(SESSION, "prompt", 1_001, {
        message: { content: "The user's input.", role: "user" },
        type: "user",
      }) +
        journalLine(SESSION, "task", 1_002, taskNotificationRow(wrapper)) +
        journalLine(SESSION, "after-steps", 1_005, {
          attachment: { type: "date" },
          rendered: [{ content: "Today is March 24." }],
          renderedRole: "system",
          type: "attachment",
        }),
    )
    discovered.resolve(path)
    await waitFor(
      async () => conversation(live.frames(SESSION)).length === 5,
      "the bounded journal catch-up",
    )
    await live.control(SESSION, replayRequest, "_INBOX.delayed")
    await waitFor(async () => live.answered("_INBOX.delayed") !== undefined, "the delayed replay")
    const replay = conversation(live.answered("_INBOX.delayed")?.frames ?? [])
    expect(
      replay.map((row) => [row.at, ...row.parts.map((part) => "text" in part && part.text)]),
    ).toEqual([
      [1_001, "The user's input."],
      [1_002, "Claude Code task notification:", summary],
      [1_003, "First step."],
      [1_004, "Second step."],
      [1_005, "Claude Code date context:", "Today is March 24."],
    ])
    expect(new Set(replay.map((row) => row.id)).size).toBe(5)
    expect(conversation(live.frames(SESSION)).sort((left, right) => left.at - right.at)).toEqual(
      replay,
    )
    expect(JSON.stringify(replay)).not.toContain("private-task-path")
    expect(JSON.stringify(replay)).not.toContain("task-record")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude journal positions reconcile late file and socket rows in live view and replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const discovered = Promise.withResolvers<string>()
  const live = running(undefined, SESSION, {
    now: () => 9_000,
    transcript: { configDir, discover: () => discovered.promise, sessionId: SESSION },
  })
  const privateText = "private-journal-only-text"
  const nativeMessage = (uuid: string, at: number, role: "user" | "assistant") =>
    journalLine(SESSION, uuid, at, { message: { content: privateText, role }, type: role })
  const context = (uuid: string, at: number, type: string, words: string) =>
    journalLine(SESSION, uuid, at, {
      attachment: { snapshot: privateText, type },
      rendered: [{ content: words }],
      renderedRole: "system",
      type: "attachment",
    })
  const response = (uuid: string): Extract<ModEvent, { kind: "append" }> => ({
    at: 1_004,
    door: "response",
    kind: "append",
    message: {
      content: [{ text: privateText, type: "text" }],
      role: "assistant",
      type: "assistant",
    },
    origin: { kind: "unclassified" },
    uuid,
  })
  const settled = () => {
    const latest = new Map<string, Extract<AgentStreamFrame, { kind: "message" }>>()
    for (const frame of live.frames(SESSION)) {
      if (frame.kind === "message" && frame.seq > (latest.get(frame.message.id)?.seq ?? 0)) {
        latest.set(frame.message.id, frame)
      }
    }
    return [...latest.values()].sort(
      ({ message: left }, { message: right }) =>
        left.at - right.at || left.id.localeCompare(right.id),
    )
  }
  const shown = (frames: readonly AgentStreamFrame[]) =>
    conversation(frames).map((row) => [
      row.at,
      ...row.parts.map((part) => "text" in part && part.text),
    ])
  try {
    await live.control(SESSION, watchRequest)
    // The replay after the watch answers once the watch's restore has read the transcript, which
    // does not exist yet, so the follower's catch-up alone draws the rows written below.
    await replayOf(live, "_INBOX.restored")
    live.mod.push(
      { ...prompt("socket-first", "First input."), at: 1_001 },
      { ...answer("turn", "Draft."), at: 1_004, done: false },
      response("response-first"),
      response("response-second"),
      { ...answer("turn", "One assistant step."), at: 1_004 },
    )
    await settle()
    const before = settled()
    // The prompt waits for the place the follower gives its row.
    expect(shown(before)).toEqual([[1_004, "One assistant step."]])
    await writeFile(
      path,
      nativeMessage("socket-first", 1_001, "user") +
        context("same-time", 1_001, "date", "Today is March 24.") +
        nativeMessage("response-first", 1_003, "assistant") +
        context("backwards-time", 1_000, "environment", "The shell is Bash.") +
        nativeMessage("response-second", 1_002, "assistant"),
    )
    discovered.resolve(path)
    await waitFor(async () => settled().length === 4, "late discovery to place existing rows")
    // Each row takes its place on the journal's timeline: its own time, or a millisecond after the
    // row before it. The step's first response row takes the place the step went out at, which no
    // row placed before it reaches, so the step keeps it.
    expect(shown(settled())).toEqual([
      [1_001, "First input."],
      [1_002, "Claude Code date context:", "Today is March 24."],
      [1_004, "One assistant step."],
      [1_005, "Claude Code environment context:", "The shell is Bash."],
    ])
    const ids = settled()
      .filter((frame) => before.some((old) => old.message.id === frame.message.id))
      .map((frame) => frame.message.id)
    expect(ids).toEqual(before.map((frame) => frame.message.id))

    await appendFile(
      path,
      nativeMessage("file-first", 1_005, "user") +
        context("late-socket-context", 1_005, "date", "Today is March 25."),
    )
    await waitFor(
      async () => settled().some((frame) => frame.message.id === "e:late-socket-context"),
      "the journal row to arrive before its matching prompt",
    )
    live.mod.push({ ...prompt("file-first", "Second input."), at: 1_005 })
    await settle()
    await live.control(SESSION, replayRequest, "_INBOX.journal-position")
    await waitFor(
      async () => live.answered("_INBOX.journal-position") !== undefined,
      "the positioned replay",
    )
    const replay = live.answered("_INBOX.journal-position")?.frames ?? []
    expect(shown(replay)).toEqual([
      [1_001, "First input."],
      [1_002, "Claude Code date context:", "Today is March 24."],
      [1_004, "One assistant step."],
      [1_005, "Claude Code environment context:", "The shell is Bash."],
      [1_007, "Second input."],
      [1_008, "Claude Code date context:", "Today is March 25."],
    ])
    // Only a live send carries `publishedAt`.
    expect(replay.filter((frame) => frame.kind === "message")).toEqual(
      settled().map(({ publishedAt: _publishedAt, ...frame }) => frame),
    )
    expect(settled().every((frame) => !frame.message.streaming)).toBe(true)
    expect(JSON.stringify(live.frames(SESSION))).not.toContain(privateText)
    expect(JSON.stringify(replay)).not.toContain(privateText)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude transcript replay keeps only the latest events inside the history limit", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const count = AGENT_STREAM_LIMITS.historyMessages + 10
  await writeFile(
    path,
    Array.from({ length: count }, (_, index) =>
      journalLine(SESSION, `context-${index}`, index, {
        attachment: { type: "date" },
        parentUuid: index === 0 ? null : `context-${index - 1}`,
        type: "attachment",
      }),
    ).join(""),
  )
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.bounded")
    await waitFor(async () => live.answered("_INBOX.bounded") !== undefined, "the bounded replay")
    const frames = live.answered("_INBOX.bounded")?.frames ?? []
    const kept = conversation(frames)
    expect(kept).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    expect(kept[0]?.id).toBe("e:context-10")
    expect(kept.at(-1)?.id).toBe(`e:context-${count - 1}`)
    expect(Buffer.byteLength(JSON.stringify(frames))).toBeLessThanOrEqual(
      AGENT_STREAM_LIMITS.historyBytes,
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a fixed Envoy id follows only the active Claude transcript across clear reconnect and stop", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const nextPath = transcriptPath(configDir, CLEARED)
  await mkdir(dirname(path), { recursive: true })
  const notice = (session: string, id: string, text: string) =>
    journalLine(session, id, 1_000, { attachment: { text, type: "model" }, type: "attachment" })
  await writeFile(path, "")
  await writeFile(nextPath, notice(CLEARED, "same-row-id", "New Claude source"))
  const id = "fixed-envoy-id"
  const readers: AbortSignal[] = []
  const live = running(undefined, id, {
    followsSessionId: false,
    transcript: {
      configDir,
      sessionId: SESSION,
      discover: (dir, sessionId, signal) => {
        readers.push(signal)
        return waitForTranscript(dir, sessionId, signal)
      },
    },
  })
  try {
    await watchThenWrite(
      live,
      path,
      notice(SESSION, "same-row-id", "Old Claude source"),
      "e:same-row-id",
      id,
    )
    live.mod.push(prompt("old-mod", "Old queued mod frame"))
    live.mod.moveSession(CLEARED)
    await appendFile(path, notice(SESSION, "late-old", "Late old Claude source"))
    await waitFor(
      async () => conversation(live.frames(id)).length === 2,
      "the adopted Claude transcript under the fixed Envoy id",
    )
    expect(readers.map((signal) => signal.aborted)).toEqual([true, false])
    const liveFrames = live.frames(id)
    const clear = liveFrames.find((frame) => frame.kind === "conversation-cleared")
    const published = liveFrames.filter((frame) => frame.kind === "message")
    expect(clear?.seq).toBeGreaterThan(published[0]?.seq ?? 0)
    expect(published[1]?.seq).toBeGreaterThan(clear?.seq ?? 0)
    expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(id)])
    await live.control(id, replayRequest, "_INBOX.fixed")
    await waitFor(async () => live.answered("_INBOX.fixed") !== undefined, "the fixed route replay")
    expect(live.answered("_INBOX.fixed")?.frames[0]).toEqual(clear)
    const replay = conversation(live.answered("_INBOX.fixed")?.frames ?? [])
    expect(replay.map((row) => row.parts)).toEqual([
      [
        { text: "Claude Code model identity:", type: "text" },
        { text: "New Claude source", type: "text" },
      ],
    ])
    const swapped = new FakeNats()
    live.runner.useConnection(swapped)
    await appendFile(nextPath, notice(CLEARED, "after-reconnect", "Current Claude source"))
    const swappedMessageIds = () =>
      conversation(
        swapped.published
          .filter((frame) => frame.subject === agentStreamFramesSubject(id))
          .map((frame) => JSON.parse(new TextDecoder().decode(frame.data)) as AgentStreamFrame),
      ).map((message) => message.id)
    await waitFor(
      async () => swappedMessageIds().includes("e:after-reconnect"),
      "the active Claude transcript on the replacement connection",
    )
    expect(swappedMessageIds()).toEqual(["e:after-reconnect"])
    live.runner.stop()
    expect(readers.map((signal) => signal.aborted)).toEqual([true, true])
    await appendFile(nextPath, notice(CLEARED, "after-stop", "Stopped Claude source"))
    expect(swappedMessageIds()).toEqual(["e:after-reconnect"])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("the session takes its control subject as it starts", () => {
  const live = running()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a replay before any viewer attached answers an empty history that says the host streams Dispatch messages' cards", async () => {
  const live = running()
  live.mod.push(prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, replayRequest, "_INBOX.first")
  expect(live.answered("_INBOX.first")).toEqual({
    dispatchCards: true,
    frames: [],
    session_id: SESSION,
    v: AGENT_STREAM_PROTOCOL,
  })
  live.runner.stop()
})

test("a watch arms the session, and the replay after it holds the conversation", async () => {
  const live = running()
  live.mod.push(prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, watchRequest)
  await live.control(SESSION, replayRequest, "_INBOX.second")

  const replay = live.answered("_INBOX.second")
  expect(replay?.session_id).toBe(SESSION)
  const conversation = (replay?.frames ?? []).flatMap((frame) =>
    frame.kind === "message" ? [frame.message] : [],
  )
  expect(conversation).toHaveLength(1)
  expect(conversation[0]?.parts).toEqual([{ text: "what is 391?", type: "text" }])
  live.runner.stop()
})

// A Claude Code session streams the card that delivers a person's Dispatch message as a frame
// naming that message, and its replay says so, so a viewer waits for that card
// (`AgentStreamReplay.dispatchCards`).
test("a Claude Code session's replay says it streams the card of a Dispatch message", async () => {
  const live = running()
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.cards")
    expect(live.answered("_INBOX.cards")).toMatchObject({ dispatchCards: true })
  } finally {
    live.runner.stop()
  }
})

test("an armed session publishes the model it runs and the commands it takes", async () => {
  const live = running()
  live.mod.push({ claudeVersion: "2.1.310", interactive: true, kind: "hello", sessionId: SESSION })
  await settle()
  await live.control(SESSION, watchRequest)

  const published = live.frames(SESSION)
  const settings = published.findLast((frame) => frame.kind === "settings")
  expect(settings?.kind === "settings" && settings.reported ? settings.model : undefined).toBe(
    "anthropic/claude-sonnet-5",
  )
  expect(settings?.kind === "settings" && settings.reported ? settings.models : undefined).toEqual([
    "anthropic/default",
    "anthropic/sonnet",
    "anthropic/opus",
  ])
  const commands = published.findLast((frame) => frame.kind === "commands")
  expect(commands?.kind === "commands" ? commands.commands : undefined).toEqual([
    { description: "Compact the conversation", name: "compact", source: "builtin" },
    { description: "What Envoy knows", name: "claude-envoy:envoy", source: "extension" },
  ])
  expect(live.warnings).toEqual([])
  live.runner.stop()
})

test("a control message that is neither a replay nor a watch is ignored", async () => {
  const live = running()
  await live.control(SESSION, { type: "poke", v: AGENT_STREAM_PROTOCOL }, "_INBOX.poke")
  await live.control(SESSION, null, "_INBOX.null")
  live.nats.emit(agentStreamControlSubject(SESSION), "not json at all", "_INBOX.broken")
  await settle()

  expect(live.answered("_INBOX.poke")).toBeUndefined()
  expect(live.answered("_INBOX.null")).toBeUndefined()
  expect(live.answered("_INBOX.broken")).toBeUndefined()
  await live.control(SESSION, replayRequest, "_INBOX.after")
  expect(live.answered("_INBOX.after")?.session_id).toBe(SESSION)
  live.runner.stop()
})

test("an unsupported Claude session explains why it cannot stop and still answers the next replay", async () => {
  const live = running()
  try {
    live.mod.push(prompt("row-1", "keep this conversation"))
    live.mod.push({ kind: "turn-start", turnId: "running-turn" })
    await settle()
    await live.control(SESSION, watchRequest)
    await live.control(
      SESSION,
      { type: "interrupt", turnId: "running-turn", v: AGENT_STREAM_PROTOCOL },
      "_INBOX.interrupt",
    )
    await live.control(SESSION, replayRequest, "_INBOX.after-interrupt")

    const answer = wireAnswer(live.nats, "_INBOX.interrupt")
    expect(answer).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringContaining("pane"),
    })
    const replay = live.answered("_INBOX.after-interrupt")
    expect(replay?.session_id).toBe(SESSION)
    expect(replay?.frames.find(isAgentStreamTurnFrame)).toMatchObject({
      running: true,
      turnId: "running-turn",
      stoppable: false,
      reason: answer?.reason,
    })
    expect(replay?.frames).toContainEqual(
      expect.objectContaining({
        kind: "message",
        message: expect.objectContaining({
          parts: [{ text: "keep this conversation", type: "text" }],
        }),
      }),
    )
  } finally {
    live.runner.stop()
  }
})

test("a bridge without Stop support reports its refusal and never uses the mod's turn id", async () => {
  const reason = "this Legion bridge does not advertise Stop for its inbox socket"
  const live = running(undefined, SESSION, {
    isPane: true,
    turnStop: {
      capability: { stoppable: false, reason },
      stopTurn: async () => {
        throw new Error("an unsupported bridge must not receive a Stop")
      },
    },
  })
  try {
    live.mod.push({ kind: "turn-start", turnId: "mod-turn" })
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, interruptRequest("mod-turn"), "_INBOX.unsupported-bridge")
    expect(live.frames(SESSION).filter(isAgentStreamTurnFrame)).toMatchObject([
      { running: false, stoppable: false, reason },
    ])
    expect(wireAnswer(live.nats, "_INBOX.unsupported-bridge")).toEqual({
      v: AGENT_STREAM_PROTOCOL,
      outcome: "cannot_stop",
      reason,
    })
  } finally {
    live.runner.stop()
  }
})

test("a press answered without a stop writes its stop line, naming no stop path or the one in use", async () => {
  const pathless = running()
  const stop = stopController(async () => {
    throw new Error("a stale turn must not reach the bridge")
  })
  const bridged = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  const stopLine = (warnings: readonly string[]) => {
    const lines = warnings.filter((line) => line.startsWith("stop "))
    expect(lines).toHaveLength(1)
    return JSON.parse(lines[0]?.slice("stop ".length) ?? "null")
  }
  try {
    pathless.mod.push({ kind: "turn-start", turnId: "running-turn" })
    await settle()
    await pathless.control(SESSION, interruptRequest("running-turn"), "_INBOX.no-path")
    expect(wireAnswer(pathless.nats, "_INBOX.no-path")?.outcome).toBe("cannot_stop")
    expect(stopLine(pathless.warnings)).toEqual({
      session: SESSION,
      path: "none",
      turn: "running-turn",
      outcome: "cannot_stop",
      withdrawn: [],
      ms: expect.any(Number),
    })

    stop.report({ running: true, turn: TURN })
    await bridged.control(SESSION, interruptRequest("an-earlier-turn"), "_INBOX.stale")
    expect(wireAnswer(bridged.nats, "_INBOX.stale")?.outcome).toBe("nothing_to_stop")
    expect(stop.calls).toEqual([])
    expect(stopLine(bridged.warnings)).toEqual({
      session: SESSION,
      path: "bridge",
      turn: "an-earlier-turn",
      outcome: "nothing",
      withdrawn: [],
      ms: expect.any(Number),
    })
  } finally {
    pathless.runner.stop()
    bridged.runner.stop()
  }
})

test("a valid interrupt answers with Dispatch message ids without arming a viewer", async () => {
  const stop = stopController(async () => ({ outcome: "stopped", withdrawn: [WITHDRAWN] }))
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: TURN })
    live.mod.push({ kind: "turn-start", turnId: "not-the-bridge-turn" })
    await live.control(SESSION, interruptRequest(), "_INBOX.stop")
    expect(stop.calls).toEqual([TURN])
    expect(wireAnswer(live.nats, "_INBOX.stop")).toEqual({
      v: AGENT_STREAM_PROTOCOL,
      outcome: "stopped",
      withdrawn: [WITHDRAWN],
    })
    expect(live.frames(SESSION)).toEqual([])
    await live.control(SESSION, replayRequest, "_INBOX.first")
    expect(live.answered("_INBOX.first")?.frames).toEqual([])
  } finally {
    live.runner.stop()
  }
})

test("interrupts without a reply or with invalid versions or turn ids neither act nor arm a viewer", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }))
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: TURN })
    await live.control(SESSION, interruptRequest())
    await live.control(SESSION, interruptRequest(), "")
    await live.control(SESSION, { ...interruptRequest(), v: 2 }, "_INBOX.invalid")
    await live.control(SESSION, interruptRequest(""), "_INBOX.invalid")
    const longId = "\u{1f989}".repeat(AGENT_STREAM_LIMITS.turnIdChars + 1)
    await live.control(SESSION, interruptRequest(longId), "_INBOX.invalid")
    expect(stop.calls).toEqual([])
    expect(live.nats.published).toEqual([])
    await live.control(SESSION, replayRequest, "_INBOX.unarmed")
    expect(live.answered("_INBOX.unarmed")?.frames).toEqual([])
  } finally {
    live.runner.stop()
  }
})

test("a pending Stop does not hold watch or replay and answers on the replacement connection", async () => {
  const pending = Promise.withResolvers<ClaudeStopOutcome>()
  const stop = stopController(() => pending.promise)
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: TURN })
    await live.control(SESSION, interruptRequest(), "_INBOX.stop")
    expect(stop.calls).toEqual([TURN])
    expect(live.nats.repliesOn("_INBOX.stop")).toEqual([])
    await live.control(SESSION, watchRequest)
    expect(live.frames(SESSION).find(isAgentStreamTurnFrame)).toMatchObject({ turnId: TURN })
    await live.control(SESSION, replayRequest, "_INBOX.replay")
    expect(live.answered("_INBOX.replay")?.frames.find(isAgentStreamTurnFrame)).toMatchObject({
      turnId: TURN,
    })
    await live.nats.closeForGood()
    const swapped = new FakeNats()
    live.runner.useConnection(swapped)
    pending.resolve({ outcome: "nothing" })
    await settle()
    expect(live.nats.repliesOn("_INBOX.stop")).toEqual([])
    expect(wireAnswer(swapped, "_INBOX.stop")).toEqual({
      v: AGENT_STREAM_PROTOCOL,
      outcome: "nothing_to_stop",
    })
  } finally {
    live.runner.stop()
  }
})

test("queued controls from a replaced connection or a cleared session cannot stop or arm a viewer", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }))
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  const swapped = new FakeNats()
  try {
    stop.report({ running: true, turn: TURN })
    const queued = live.control(SESSION, interruptRequest(), "_INBOX.old-connection")
    live.runner.useConnection(swapped)
    await queued
    expect(stop.calls).toEqual([])
    expect(swapped.repliesOn("_INBOX.old-connection")).toEqual([])
    const old = agentStreamControlSubject(SESSION)
    const cleared = agentStreamControlSubject(CLEARED)
    swapped.emit(old, JSON.stringify(watchRequest))
    swapped.emit(old, JSON.stringify(interruptRequest()), "_INBOX.old-session")
    live.mod.moveSession(CLEARED)
    await settle()
    expect(swapped.repliesOn("_INBOX.old-session")).toEqual([])
    swapped.emit(cleared, JSON.stringify(replayRequest), "_INBOX.unarmed")
    await settle()
    expect(swapped.repliesOn("_INBOX.unarmed").map((answer) => JSON.parse(answer))).toEqual([
      { dispatchCards: true, frames: [], session_id: CLEARED, v: AGENT_STREAM_PROTOCOL },
    ])
    stop.report({ running: true, turn: TURN })
    swapped.emit(cleared, JSON.stringify(replayRequest), "_INBOX.reset")
    await settle()
    const replay = JSON.parse(swapped.repliesOn("_INBOX.reset")[0] ?? "null") as AgentStreamReplay
    expect(replay.frames.find(isAgentStreamTurnFrame)).toMatchObject({ running: false })
    stop.report({ running: true, turn: "next-turn" })
    swapped.emit(cleared, JSON.stringify(interruptRequest()), "_INBOX.late")
    await settle()
    expect(wireAnswer(swapped, "_INBOX.late")?.outcome).toBe("nothing_to_stop")
    expect(stop.calls).toEqual([])
  } finally {
    live.runner.stop()
  }
})

test("a Stop settling after clear cannot answer under either the old or new session", async () => {
  const pending = Promise.withResolvers<ClaudeStopOutcome>()
  const stop = stopController(() => pending.promise)
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: TURN })
    await live.control(SESSION, interruptRequest(), "_INBOX.before-clear")
    live.mod.moveSession(CLEARED)
    stop.report({ running: true, turn: "new-session-turn" })
    pending.resolve({ outcome: "stopped", withdrawn: [WITHDRAWN] })
    await settle()
    expect(live.nats.repliesOn("_INBOX.before-clear")).toEqual([])
    await live.control(CLEARED, interruptRequest(), "_INBOX.stale-turn")
    expect(wireAnswer(live.nats, "_INBOX.stale-turn")?.outcome).toBe("nothing_to_stop")
    expect(stop.calls).toEqual([TURN])
  } finally {
    live.runner.stop()
  }
})

test("a cleared terminal stream ignores queued turn events even if tmux verification repeats them", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }), "tmux")
  const live = running(undefined, SESSION, { turnStop: stop.controller })
  try {
    live.mod.push({ kind: "turn-start", turnId: "old-mod-turn" })
    live.mod.moveSession(CLEARED)
    await settle()
    stop.report({ running: true, turn: "old-mod-turn" })
    await live.control(CLEARED, watchRequest)
    expect(live.frames(CLEARED).filter(isAgentStreamTurnFrame)).toMatchObject([{ running: false }])
    live.mod.push({ kind: "turn-start", turnId: "new-mod-turn" })
    await settle()
    expect(live.frames(CLEARED).filter(isAgentStreamTurnFrame)).toMatchObject([{ running: false }])
    stop.report({ running: true, turn: "verified-main-loop-turn" })
    expect(live.frames(CLEARED).filter(isAgentStreamTurnFrame).at(-1)).toMatchObject({
      running: true,
      turnId: "verified-main-loop-turn",
      stoppable: true,
    })
  } finally {
    live.runner.stop()
  }
})

test("turn frames report bridge watch loss and reconnect, and lead the replay tail", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }))
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    await live.control(SESSION, watchRequest)
    stop.report({ running: false })
    live.mod.push(prompt("row-1", "start the turn"))
    stop.report({ running: true, turn: TURN })
    await settle()
    await live.control(SESSION, replayRequest, "_INBOX.running")
    const replay = live.answered("_INBOX.running")?.frames
    expect(replay?.map((frame) => frame.kind)).toEqual(["message", "turn", "settings", "commands"])
    expect(replay?.find(isAgentStreamTurnFrame)).toMatchObject({
      running: true,
      stoppable: true,
      turnId: TURN,
    })
    stop.report(undefined)
    stop.report({ running: true, turn: TURN })
    stop.report({ running: false })
    const frames = live.frames(SESSION).filter(isAgentStreamTurnFrame)
    expect(frames).toMatchObject([
      { running: false, stoppable: false, reason: expect.stringContaining("bridge") },
      { running: false, stoppable: true },
      { running: true, stoppable: true, turnId: TURN },
      { running: false, stoppable: false, reason: expect.stringContaining("bridge") },
      { running: true, stoppable: true, turnId: TURN },
      { running: false, stoppable: true },
    ])
    expect(frames.map((frame) => frame.seq)).toEqual(
      [...new Set(frames.map((frame) => frame.seq))].sort((a, b) => a - b),
    )
  } finally {
    live.runner.stop()
  }
})

test("the tmux stream clears a lost mod's turn and waits for verified state on reconnect", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }), "tmux")
  const live = running(undefined, SESSION, { turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: "main-loop-id" })
    await live.control(SESSION, watchRequest)
    expect(live.frames(SESSION).find(isAgentStreamTurnFrame)).toMatchObject({
      stoppable: true,
      turnId: "main-loop-id",
    })
    live.mod.setConnected(false)
    await live.control(SESSION, watchRequest)
    expect(live.frames(SESSION).filter(isAgentStreamTurnFrame).at(-1)).toMatchObject({
      running: false,
      stoppable: false,
    })
    live.mod.setConnected(true)
    await live.control(SESSION, interruptRequest("main-loop-id"), "_INBOX.unverified")
    expect(wireAnswer(live.nats, "_INBOX.unverified")?.outcome).toBe("cannot_stop")
    expect(stop.calls).toEqual([])
    stop.report({ running: true, turn: "main-loop-id" })
    await live.control(SESSION, interruptRequest("main-loop-id"), "_INBOX.verified")
    expect(wireAnswer(live.nats, "_INBOX.verified")?.outcome).toBe("nothing_to_stop")
    expect(stop.calls).toEqual(["main-loop-id"])
  } finally {
    live.runner.stop()
  }
})

test("wire refusals keep a known turn stoppable and cap reasons by code point", async () => {
  const prefix = `${"\u{1f989}".repeat(AGENT_STREAM_LIMITS.stopReasonChars - 1)}\u{10437}`
  const turnId = "\u{1f98b}".repeat(AGENT_STREAM_LIMITS.turnIdChars)
  const withdrawn = Array.from(
    { length: AGENT_STREAM_LIMITS.withdrawnMessages },
    (_, i) => `33000000-0000-4000-8000-${String(i).padStart(12, "0")}`,
  )
  const outcomes: ClaudeStopOutcome[] = [
    { outcome: "cannot_stop", reason: `${prefix}extra` },
    { outcome: "cannot_stop", reason: "" },
    { outcome: "stopped", withdrawn },
    { outcome: "stopped", withdrawn: [...withdrawn, "33000000-0000-4000-8000-000000000999"] },
  ]
  const stop = stopController(async () => {
    const outcome = outcomes.shift()
    if (outcome === undefined) throw new Error("the bridge returned an invalid answer")
    return outcome
  })
  const live = running(undefined, SESSION, { isPane: true, turnStop: stop.controller })
  try {
    stop.report({ running: true, turn: turnId })
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, interruptRequest(turnId), "_INBOX.long")
    expect(wireAnswer(live.nats, "_INBOX.long")).toMatchObject({
      outcome: "cannot_stop",
      reason: prefix,
    })
    await live.control(SESSION, interruptRequest(turnId), "_INBOX.empty")
    expect(wireAnswer(live.nats, "_INBOX.empty")).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringMatching(/\S/),
    })
    await live.control(SESSION, interruptRequest(turnId), "_INBOX.full")
    expect(wireAnswer(live.nats, "_INBOX.full")).toEqual({
      outcome: "stopped",
      withdrawn,
      v: AGENT_STREAM_PROTOCOL,
    })
    await live.control(SESSION, interruptRequest(turnId), "_INBOX.overflow")
    expect(wireAnswer(live.nats, "_INBOX.overflow")).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringMatching(/\S/),
    })
    await live.control(SESSION, interruptRequest(turnId), "_INBOX.invalid-answer")
    expect(wireAnswer(live.nats, "_INBOX.invalid-answer")).toMatchObject({
      outcome: "cannot_stop",
      reason: "the bridge returned an invalid answer",
    })
    expect(live.frames(SESSION).filter(isAgentStreamTurnFrame).at(-1)).toMatchObject({
      stoppable: true,
      turnId,
    })
  } finally {
    live.runner.stop()
  }
})

test("relay mode takes no control subject and opens no turn watch", async () => {
  const stop = stopController(async () => ({ outcome: "nothing" }))
  const live = running(undefined, SESSION, {
    isPane: true,
    liveView: false,
    turnStop: {
      ...stop.controller,
      watchTurns: () => {
        throw new Error("relay mode cannot open a live view")
      },
    },
  })
  try {
    await settle()
    expect(live.nats.subscriptions.size).toBe(0)
    expect(live.nats.published).toEqual([])
    expect(stop.calls).toEqual([])
  } finally {
    live.runner.stop()
  }
})

test("a clear moves the control subject, and the new id replays nothing from before it", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "before the clear"))
  await settle()

  live.mod.moveSession(CLEARED)
  await settle()

  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])

  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.cleared")
  const replay = live.answered("_INBOX.cleared")
  expect(replay?.session_id).toBe(CLEARED)
  expect(
    (replay?.frames ?? []).filter(
      (frame) => frame.kind === "message" || frame.kind === "tool-result",
    ),
  ).toEqual([])

  live.mod.push(prompt("row-2", "after the clear"))
  await settle()
  const conversation = live
    .frames(CLEARED)
    .flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(conversation.map((message) => message.parts)).toEqual([
    [{ text: "after the clear", type: "text" }],
  ])
  live.runner.stop()
})

test("a native clear announces an empty chain on a fixed route without waiting for a turn", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const at = Date.parse("2026-01-01T00:00:00.000Z")
  await mkdir(project, { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) =>
      JSON.stringify({
        isSidechain: false,
        message: { content: [{ text: `turn ${index}`, type: "text" }], role: "user" },
        parentUuid: index === 0 ? null : `row-${index - 1}`,
        sessionId: SESSION,
        timestamp: new Date(at + index).toISOString(),
        type: "user",
        uuid: `row-${index}`,
      }),
    ).join("\n")}\n`,
  )
  let now = at + 1_000
  const route = "0c3b6f6e-0000-4000-8000-000000000003"
  const options = {
    followsSessionId: false,
    now: () => now,
    transcript: { configDir, sessionId: SESSION },
  }
  const attachedReplay = async (live: Running, reply: string) => {
    await live.control(route, watchRequest)
    await live.control(route, replayRequest, reply)
    await waitFor(async () => live.answered(reply) !== undefined, "the fixed route's replay")
    const replay = live.answered(reply)
    if (replay === undefined || !("conversation" in replay) || replay.conversation === undefined) {
      throw new Error("Expected a conversation on the fixed route")
    }
    return { ...replay, conversation: replay.conversation }
  }
  const prior = running(undefined, route, options)
  let id: string
  try {
    const replay = await attachedReplay(prior, "_INBOX.fixed-prior")
    id = replay.conversation.id
    expect(conversationFrames(replay.frames)).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
  } finally {
    prior.runner.stop()
    prior.mod.close()
  }

  now += 1_000
  const live = running(undefined, route, options)
  try {
    const resumed = await attachedReplay(live, "_INBOX.fixed-resumed")
    expect(resumed.conversation.id).toBe(id)
    if (typeof resumed.earlier !== "string") throw new Error("Expected the resumed cursor")
    const subscriptions = live.nats.subscribes
    live.mod.moveSession(CLEARED)
    const notice = live
      .frames(route)
      .find((frame) => frame.kind === "conversation" && frame.changed)
    if (notice?.kind !== "conversation") throw new Error("Expected the native clear notice")
    expect(notice.id).not.toBe(id)
    expect(live.nats.subscribes).toBe(subscriptions)
    await live.control(route, historyRequest(resumed.earlier), "_INBOX.fixed-old")
    const cleared = await attachedReplay(live, "_INBOX.fixed-cleared")
    expect(cleared.conversation).toEqual(notice)
    expect(cleared.earlier).toBeNull()
    expect(conversationFrames(cleared.frames)).toEqual([])
    expect(live.answered("_INBOX.fixed-old")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The link reports a `/clear` once, to the listeners it has then, and the live view starts only
// once the session has: a `/clear` the mod reported before then reaches the view from the server's
// own adoption of it (`ChannelSessionOptions.adopted`), and from no replay of the link's id, which
// can be older than the id the view started on.
test("an adoption of a /clear moves a live view still on the id it left, and the new id replays nothing from before it", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "before the clear"))
  await settle()

  live.runner.sessionAdopted(SESSION, CLEARED)
  await settle()
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])

  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.adopted")
  const replay = live.answered("_INBOX.adopted")
  expect(replay?.session_id).toBe(CLEARED)
  expect(
    (replay?.frames ?? []).filter(
      (frame) => frame.kind === "message" || frame.kind === "tool-result",
    ),
  ).toEqual([])
  live.runner.stop()
})

test("an adoption moves no live view the mod already moved on, and adopting the id it is on changes nothing", async () => {
  const live = running()
  live.mod.moveSession(CLEARED)
  live.mod.moveSession("ses_cleared_again")
  await settle()
  live.runner.sessionAdopted(SESSION, CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  const subscribes = live.nats.subscribes
  live.runner.sessionAdopted(CLEARED, "ses_cleared_again")
  await settle()
  expect(live.nats.subscribes).toBe(subscribes)
  live.runner.stop()
})

test("a live view started on the id the server adopted stays on it, whatever id the link last reported", async () => {
  const live = running(undefined, CLEARED)
  await settle()
  expect(live.mod.link.sessionId()).toBe(SESSION)
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  live.runner.stop()
})

// Under a broker token the connection is admitted as one session at a time, and the server refuses
// and closes a subscribe to a subject the session it is admitted as may not take. These run the
// channel server's own `sessionAdmission`, which `admit`s each id when its move lands.
// The live view starts once the mod's link binds, which can be after a `/clear` whose move has not
// landed: the session's id is then one the connection is not admitted as yet, and its first
// control subject waits for the admission as every later one does.
test("a live view started for an id the connection is not admitted as yet takes its control subject once it is", async () => {
  const admission = sessionAdmission("ses_before_the_clear")
  const live = running(admission.admitted)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  expect(live.nats.calls.filter((call) => call.startsWith("nats.subscribe"))).toEqual([])
  admission.admit(SESSION)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a clear takes the new id's control subject only once the connection is admitted as it", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])

  live.mod.moveSession(CLEARED)
  await settle()
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect([...live.nats.subscriptions.keys()]).toEqual([])

  admission.admit(CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.admitted")
  expect(live.answered("_INBOX.admitted")?.session_id).toBe(CLEARED)
  live.runner.stop()
})

test("a second clear before the first id is admitted takes only the latest id's subject", async () => {
  // The live view hears of both `/clear`s at once; the server adopts the second only after the
  // first one's move has landed, so the first id is admitted after the live view asked about the
  // second (the deep review of dfa2ea1f59, M1).
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  live.mod.moveSession(CLEARED)
  await settle()
  live.mod.moveSession("ses_cleared_again")
  await settle()
  admission.admit(CLEARED)
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  admission.admit("ses_cleared_again")
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  live.runner.stop()
})

test("an admission that lands for an id the session has left takes nothing", async () => {
  const waits = new Map<string, PromiseWithResolvers<void>>()
  const live = running((session) => {
    const wait = Promise.withResolvers<void>()
    waits.set(session, wait)
    return wait.promise
  })
  live.mod.moveSession(CLEARED)
  await settle()
  live.mod.moveSession("ses_cleared_again")
  await settle()
  waits.get(CLEARED)?.resolve()
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  waits.get("ses_cleared_again")?.resolve()
  await settle()
  expect([...live.nats.subscriptions.keys()]).toEqual([
    agentStreamControlSubject("ses_cleared_again"),
  ])
  live.runner.stop()
})

// A connection that closes for good while a `/clear`'s move is still to land is replaced by one
// that presents the token of the id the move was for, or of the id before it, so the connection
// the server swaps in may still not take the new id's subjects: the server refuses a subscribe it
// may not take and closes the subscription, and a live view that took it at once was refused and
// took it again every second until the move landed.
test("on a connection swapped in while a clear's move is pending, the new id's control subject waits for the admission", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  live.mod.moveSession(CLEARED)
  await settle()
  await live.nats.closeForGood()
  const swapped = new FakeNats()
  live.runner.useConnection(swapped)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([])

  admission.admit(CLEARED)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([agentStreamControlSubject(CLEARED)])
  expect(swapped.calls.filter((call) => call.startsWith("nats.subscribe"))).toHaveLength(1)
  expect([...live.nats.subscriptions.keys()]).toEqual([])
  live.runner.stop()
})

test("on a connection swapped in for an admitted id, the control subject is taken at once", async () => {
  const admission = sessionAdmission(SESSION)
  const live = running(admission.admitted)
  await live.nats.closeForGood()
  const swapped = new FakeNats()
  live.runner.useConnection(swapped)
  await settle()
  expect([...swapped.subscriptions.keys()]).toEqual([agentStreamControlSubject(SESSION)])
  live.runner.stop()
})

test("a stopped runner answers nothing more", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.runner.stop()
  expect(live.nats.unsubscribed).toContain(agentStreamControlSubject(SESSION))
  expect(live.nats.subscriptions.size).toBe(0)
})

// The mod reports every row it appends itself, because Claude Code does not re-enter a mod's
// own `session.append` hook for one (`../hooks/mod.ts`). A host that did fire that hook as well
// would send the row twice: drawn twice it is one message the viewer reads as two, and read
// twice by the session behind this stream it is one command row claimed twice
// (`../src/mod-session`). The guard sits where every event passes, so both readers are behind
// it.
test("a row that arrives twice is read once", async () => {
  const live = running()
  await live.control(SESSION, watchRequest)
  live.mod.push(prompt("row-1", "what is 391?"), prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, replayRequest, "_INBOX.twice")
  const conversation = (live.answered("_INBOX.twice")?.frames ?? []).filter(
    (frame) => frame.kind === "message",
  )
  expect(conversation).toHaveLength(1)
  expect(live.observed.filter((event) => event.kind === "append")).toHaveLength(1)

  live.mod.push(prompt("row-2", "and 392?"))
  await settle()
  expect(live.observed.filter((event) => event.kind === "append")).toHaveLength(2)
  live.runner.stop()
})

// A control subscription can end while the connection stays up (the server refused it): the view
// takes the subject again a second later (`../src/control-subscription`), and takes nothing for an
// id it moved off, or once it stopped, while that retake waits. The retake's wait is a timer, so
// the row holds it on the fake clock and moves the clock across it itself; the file's afterEach
// puts the real clock back.
test("a control subscription that ends on a live connection is taken again a second later, and not after a clear or a stop", async () => {
  jest.useFakeTimers()
  const live = running()
  const subject = agentStreamControlSubject(SESSION)
  const cleared = agentStreamControlSubject(CLEARED)
  const takes = (taken: string): number =>
    live.nats.calls.filter((call) => call === `nats.subscribe ${taken}`).length
  const refusal = Object.assign(new Error("Permissions Violation for Subscription"), {
    name: "NatsError",
    code: "PERMISSIONS_VIOLATION",
  })
  await settle()
  expect(takes(subject)).toBe(1)

  live.nats.failSubscription(subject, refusal)
  await settle()
  jest.advanceTimersByTime(999)
  await settle()
  expect(takes(subject)).toBe(1)
  jest.advanceTimersByTime(1)
  await settle()
  expect(takes(subject)).toBe(2)
  expect(live.nats.liveSubscriptions(subject)).toBe(1)

  live.nats.failSubscription(subject, refusal)
  await settle()
  live.mod.moveSession(CLEARED)
  await settle()
  expect(takes(cleared)).toBe(1)
  jest.advanceTimersByTime(1_500)
  await settle()
  expect(takes(subject)).toBe(2)
  expect(takes(cleared)).toBe(1)

  live.nats.failSubscription(cleared, refusal)
  await settle()
  live.runner.stop()
  jest.advanceTimersByTime(1_500)
  await settle()
  expect(takes(cleared)).toBe(1)
  expect(live.nats.liveSubscriptions(cleared)).toBe(0)
})

test("Claude native event rows remain pageable after the bounded replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const count = AGENT_STREAM_LIMITS.historyMessages + 5
  await writeFile(
    path,
    Array.from({ length: count }, (_, index) =>
      journalLine(SESSION, `page-event-${index}`, 1_000 + index, {
        parentUuid: index === 0 ? null : `page-event-${index - 1}`,
        type: "attachment",
        attachment: { type: "model", text: `Native event ${index}` },
      }),
    ).join(""),
  )
  const live = running(undefined, SESSION, {
    now: () => 10_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.event-tail")
    await waitFor(async () => live.answered("_INBOX.event-tail") !== undefined, "the event replay")
    const replay = live.answered("_INBOX.event-tail")
    expect(conversation(replay?.frames ?? [])).toHaveLength(AGENT_STREAM_LIMITS.historyMessages)
    if (typeof replay?.earlier !== "string") throw new Error("Expected an earlier event cursor")
    await live.control(SESSION, historyRequest(replay.earlier), "_INBOX.event-page")
    await waitFor(
      async () => live.answered("_INBOX.event-page") !== undefined,
      "the earlier event page",
    )
    const earlier = conversation(live.answered("_INBOX.event-page")?.frames ?? [])
    expect(earlier.map(({ id, parts }) => [id, parts])).toEqual(
      Array.from({ length: 5 }, (_, index) => [
        `e:page-event-${index}`,
        [
          { type: "text", text: "Claude Code model identity:" },
          { type: "text", text: `Native event ${index}` },
        ],
      ]),
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("rows Claude Code writes in one millisecond take places in file order in a replay and in an earlier page, also after a restart", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const context = (uuid: string, parentUuid: string | null, at: number, kind: string) =>
    journalLine(SESSION, uuid, at, {
      attachment: { type: kind },
      parentUuid,
      rendered: [{ content: `The ${kind} of ${uuid}.` }],
      renderedRole: "system",
      type: "attachment",
    })
  // The opening context Claude Code writes in one millisecond, in the order it writes it.
  const opening = [
    "date",
    "environment",
    "deferred_tools_delta",
    "agent_listing_delta",
    "skill_listing",
    "mcp_instructions_delta",
  ]
  const lines = opening.map((kind, index) =>
    context(`open-${index}`, index === 0 ? null : `open-${index - 1}`, 1_000, kind),
  )
  await writeFile(path, lines.join(""))
  const expected = opening.map((_kind, index) => ({ at: 1_000 + index, id: `e:open-${index}` }))
  const placed = (frames: readonly AgentStreamFrame[]) =>
    conversation(frames).map(({ at, id }) => ({ at, id }))
  const { historyMessages } = AGENT_STREAM_LIMITS
  const live = running(undefined, SESSION, {
    now: () => 5_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    await live.control(SESSION, replayRequest, "_INBOX.opening")
    await waitFor(async () => live.answered("_INBOX.opening") !== undefined, "the opening replay")
    const replayed = live.answered("_INBOX.opening")?.frames ?? []
    expect(placed(replayed)).toEqual(expected)
    const opened = conversation(replayed)
    // A viewer that orders rows by `at` and its tie alone draws them in the order Claude Code
    // wrote them.
    expect(opened.toSorted(compareAgentStreamHistoryPosition).map(({ id }) => id)).toEqual(
      expected.map(({ id }) => id),
    )

    // Newer rows take the ring, and the opening context is read back from the transcript.
    await appendFile(
      path,
      Array.from({ length: historyMessages }, (_, index) =>
        context(
          `later-${index}`,
          index === 0 ? `open-${opening.length - 1}` : `later-${index - 1}`,
          2_000 + index,
          "date",
        ),
      ).join(""),
    )
    const last = `e:later-${historyMessages - 1}`
    await waitFor(
      async () => conversation(live.frames(SESSION)).some(({ id }) => id === last),
      "the newer rows",
    )
    await live.control(SESSION, replayRequest, "_INBOX.newer")
    await waitFor(async () => live.answered("_INBOX.newer") !== undefined, "the newer replay")
    const newer = live.answered("_INBOX.newer")
    expect(conversation(newer?.frames ?? []).map(({ id }) => id)).toEqual(
      Array.from({ length: historyMessages }, (_, index) => `e:later-${index}`),
    )
    if (typeof newer?.earlier !== "string") throw new Error("Expected the opening context earlier")
    await live.control(SESSION, historyRequest(newer.earlier), "_INBOX.opening-page")
    await waitFor(
      async () => live.answered("_INBOX.opening-page") !== undefined,
      "the opening context's page",
    )
    expect(placed(live.answered("_INBOX.opening-page")?.frames ?? [])).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  const restarted = running(undefined, SESSION, {
    now: () => 6_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await restarted.control(SESSION, watchRequest)
    await restarted.control(SESSION, replayRequest, "_INBOX.restarted")
    await waitFor(
      async () => restarted.answered("_INBOX.restarted") !== undefined,
      "the restarted replay",
    )
    const replay = restarted.answered("_INBOX.restarted")
    if (typeof replay?.earlier !== "string") throw new Error("Expected the restarted cursor")
    await restarted.control(SESSION, historyRequest(replay.earlier), "_INBOX.restarted-page")
    await waitFor(
      async () => restarted.answered("_INBOX.restarted-page") !== undefined,
      "the restarted page",
    )
    expect(placed(restarted.answered("_INBOX.restarted-page")?.frames ?? [])).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

/** A date context row of the session's main chain, stamped `at`, as Claude Code writes one. */
function contextLine(
  uuid: string,
  parentUuid: unknown,
  at: number,
  extra: Record<string, unknown> = {},
): string {
  return journalLine(SESSION, uuid, at, {
    attachment: { type: "date" },
    parentUuid,
    rendered: [{ content: `The date context of ${uuid}.` }],
    renderedRole: "system",
    type: "attachment",
    ...extra,
  })
}

/** Every place the frames gave each message, by its id, in the order they went out. */
function placesById(frames: readonly AgentStreamFrame[]): Map<string, number[]> {
  const places = new Map<string, number[]>()
  for (const { at, id } of conversation(frames)) {
    const seen = places.get(id)
    if (seen === undefined) places.set(id, [at])
    else if (seen.at(-1) !== at) seen.push(at)
  }
  return places
}

/** Each message's id and place, in the order the frames hold them. */
function idsAndPlaces(frames: readonly AgentStreamFrame[]): { at: number; id: string }[] {
  return conversation(frames).map(({ at, id }) => ({ at, id }))
}

/** Whether each message the frames hold stands above the one before it. */
function rising(frames: readonly AgentStreamFrame[]): boolean {
  return conversation(frames).every(
    (message, index, all) => index === 0 || message.at > (all[index - 1]?.at ?? message.at),
  )
}

/** The replay `live` answers on `reply` for `route`. After a watch, the answer comes only once the
 *  restore the watch began has read the transcript (`answerControl`). */
async function replayOf(live: Running, reply: string, route = SESSION) {
  await live.control(route, replayRequest, reply)
  return await until(`the replay on ${reply}`, () => live.answered(reply))
}

/**
 * Watches `route`, and waits for the replay after the watch, which answers once the watch's
 * restore has read the transcript. A row the transcript holds before a watch reaches a viewer by
 * that replay: a frame carries it only when the follower reads it before the restore does. A row
 * written after the restore has its frame from the follower alone.
 */
async function watchRestored(live: Running, route = SESSION): Promise<void> {
  await live.control(route, watchRequest)
  await replayOf(live, "_INBOX.watched", route)
}

/** Watches `route` on a transcript that holds nothing yet (`watchRestored`), writes `lines`, and
 *  waits for the frame of `id`, the last row they hold: once that frame is out the follower is
 *  live. */
async function watchThenWrite(
  live: Running,
  path: string,
  lines: string,
  id: string,
  route = SESSION,
): Promise<void> {
  await watchRestored(live, route)
  await appendFile(path, lines)
  await waitFor(
    async () => conversation(live.frames(route)).some((message) => message.id === id),
    `the frame of ${id}`,
  )
}

/** The history page `live` answers on `reply` for the rows before `before`. */
async function pageOf(live: Running, before: string | null | undefined, reply: string) {
  if (typeof before !== "string") throw new Error(`Expected a cursor to read ${reply} with`)
  await live.control(SESSION, historyRequest(before), reply)
  await waitFor(async () => live.answered(reply) !== undefined, reply)
  const answer = live.answered(reply)
  if (answer === undefined) throw new Error(`Expected a page on ${reply}`)
  return answer
}

/** A session the live view follows: its configuration directory, its transcript, written empty,
 *  the file of its rows' identities, and the options of a live view on it whose clock reads
 *  90 000. */
async function followedSession() {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  return {
    configDir,
    identities: join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`),
    options: { now: () => 90_000, transcript: { configDir, sessionId: SESSION } },
    path,
  }
}

/**
 * Expects later processes to draw the rows of the transcript at `path` where `expected` says: a
 * restart's replay, and, where `last` names the transcript's last row, a later process's earlier
 * page once a replay's worth of rows written after `last`, stamped from `from` on, push them out
 * of its replay.
 */
async function expectDrawnAfterRestart(
  path: string,
  options: Parameters<typeof running>[2],
  expected: { at: number; id: string }[],
  last?: string,
  from = 2_000,
): Promise<void> {
  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(rowPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
  if (last === undefined) return
  await appendFile(
    path,
    Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? last : `later-${index - 1}`, from + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(rowPlaces(tail.frames)[0]).toEqual({ at: from, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(rowPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
}

// A row the mod appends goes out once the follower places its row, at that place, and never at
// the mod's clock or the receiver's: a pane's Envoy card and another prompt the pane took among
// them. A read of the transcript, in an earlier page and in the replay and page of the next
// process, gives each row that same place, and every row stands above the row before it.
test("a row keeps one place live, in an earlier page and in a restart's replay and page, each above the row before it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  const old =
    journalLine(SESSION, "old-prompt", 1_000, {
      message: { content: "A prompt before this process.", role: "user" },
      parentUuid: null,
      type: "user",
    }) + contextLine("old-context", "old-prompt", 1_000)
  await writeFile(path, "")
  const { historyMessages } = AGENT_STREAM_LIMITS
  const later = Array.from({ length: historyMessages }, (_, index) =>
    contextLine(`later-${index}`, index === 0 ? "typed" : `later-${index - 1}`, 2_000 + index),
  ).join("")
  // Claude Code writes the first four rows in one millisecond.
  const earliest = [
    { at: 1_000, id: "e:old-prompt" },
    { at: 1_001, id: "e:old-context" },
    { at: 1_002, id: "e:card-row" },
    { at: 1_003, id: "e:typed" },
  ]
  const newest = Array.from({ length: historyMessages }, (_, index) => ({
    at: 2_000 + index,
    id: `e:later-${index}`,
  }))
  const typed = [{ text: "A typed prompt.", type: "text" }] as const
  const pane = await paneDeliveries()
  const live = running(undefined, SESSION, {
    isPane: true,
    now: () => 90_000,
    paneCards: pane.paneCards,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(live, path, old, "e:old-context")
    const card = await pane.send("envoy-card", "The words of a card.")
    card.ack()
    expect(await card.accepted).toBe(true)
    await card.wentIn("card-row")
    await pane.stranger("typed")
    live.mod.push(panePrompt("card-row", 60_000, card.blocks), panePrompt("typed", 60_001, typed))
    await settle()
    expect(placesById(live.frames(SESSION)).has("e:card-row")).toBe(false)
    expect(placesById(live.frames(SESSION)).has("e:typed")).toBe(false)
    await appendFile(
      path,
      journalLine(SESSION, "card-row", 1_000, {
        message: { content: card.blocks, role: "user" },
        parentUuid: "old-context",
        type: "user",
      }) +
        journalLine(SESSION, "typed", 1_000, {
          message: { content: typed, role: "user" },
          parentUuid: "card-row",
          type: "user",
        }) +
        later,
    )
    await waitFor(
      async () => placesById(live.frames(SESSION)).has(`e:later-${historyMessages - 1}`),
      "the newer rows",
    )
    const places = placesById(live.frames(SESSION))
    expect(places.get("e:card-row")).toEqual([1_002])
    expect(places.get("e:typed")).toEqual([1_003])
    expect([...places].filter(([, seen]) => seen.length !== 1)).toEqual([])
    const tail = await replayOf(live, "_INBOX.live-tail")
    expect(idsAndPlaces(tail.frames)).toEqual(newest)
    const page = await pageOf(live, tail.earlier, "_INBOX.live-page")
    expect(idsAndPlaces(page.frames)).toEqual(earliest)
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"place":1003'),
      "the typed prompt's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
    await pane.close()
  }

  const restartedPane = await paneDeliveries()
  const restarted = running(undefined, SESSION, {
    isPane: true,
    now: () => 95_000,
    paneCards: restartedPane.paneCards,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await restarted.control(SESSION, watchRequest)
    const tail = await replayOf(restarted, "_INBOX.restarted-tail")
    expect(idsAndPlaces(tail.frames)).toEqual(newest)
    const page = await pageOf(restarted, tail.earlier, "_INBOX.restarted-page")
    expect(idsAndPlaces(page.frames)).toEqual(earliest)
    expect(rising([...page.frames, ...tail.frames])).toBe(true)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
    await restartedPane.close()
  }
})

/** A streamed step of `turn` as the mod reports it, stamped `at` by the mod's clock. */
function stepAt(turnId: string, text: string, at: number, done: boolean) {
  return { ...answer(turnId, text), at, done }
}

/** The response row Claude Code writes for a step, as the mod reports it. */
function responseRow(uuid: string, text: string): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "response",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "assistant", type: "assistant" },
    origin: { kind: "model" },
    uuid,
  }
}

/** The same response row as Claude Code writes it to the transcript. */
function responseLine(uuid: string, parentUuid: string, at: number, text: string): string {
  return journalLine(SESSION, uuid, at, {
    apiBlockIndex: 0,
    message: {
      content: [{ text, type: "text" }],
      id: `msg_${uuid}`,
      model: "claude-sonnet-5",
      role: "assistant",
    },
    parentUuid,
    requestId: `req_${uuid}`,
    type: "assistant",
  })
}

// A step goes out at its first snapshot's time, above every row placed before it. Its first
// response row, which Claude Code writes once the block ends and stamps later, takes that place,
// so every snapshot, the placed step and a restart's replay give the step one place.
test("a streamed step keeps one place from its first snapshot through its placement and a restart's replay", async () => {
  const { identities, options, path } = await followedSession()
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 5_000, id: "a:turn:0" },
    { at: 5_200, id: "e:after" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(stepAt("turn", "A draft.", 5_000, false), responseRow("answer-row", "An answer."))
    // The step waits only for the follower to read through the transcript's head.
    await waitFor(async () => placesById(live.frames(SESSION)).has("a:turn:0"), "the step")
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000])
    await appendFile(
      path,
      responseLine("answer-row", "ready", 5_100, "An answer.") +
        contextLine("after", "answer-row", 5_200),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(stepAt("turn", "An answer.", 5_000, true))
    await settle()
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"place":5000'),
      "the step's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected)
})

/** One response of `turn` as Claude Code 2.1.310 writes it (the recorded
 *  `claude-2.1.310-tasks` session's `msg_011Ci8uFCUpJsFQyVChz5qih`): a thinking row, then one row
 *  for each call's `tool_use` block as that block is whole, each followed by its result once the
 *  call ran, every row stamped at its own time. `calls` names each call's id and the time of its
 *  row; each result comes 50 ms after its call's row. The mod's reports: the step's snapshots, from
 *  `stepAt`, and each row as `session.append` hands it. */
function respondedCalls(
  thinkingAt: number,
  calls: readonly (readonly [string, number])[],
  after = "ready",
) {
  const parts = calls.map(([id]) => ({
    args: JSON.stringify({ command: `echo ${id}` }),
    id,
    name: "Bash",
    type: "tool-call" as const,
  }))
  const step = (done: boolean, stepAt: number): Extract<ModEvent, { kind: "step" }> => ({
    at: stepAt,
    done,
    index: 0,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ text: "", type: "reasoning" }, ...parts],
    turnId: "turn",
  })
  const block = (id: string) => ({
    id,
    input: { command: `echo ${id}` },
    name: "Bash",
    type: "tool_use",
  })
  const result = (id: string) => [{ content: `${id} ran`, tool_use_id: id, type: "tool_result" }]
  const response = (uuid: string, content: unknown[]): Extract<ModEvent, { kind: "append" }> => ({
    door: "response",
    kind: "append",
    message: { content: content as ModContentBlock[], role: "assistant", type: "assistant" },
    origin: { kind: "model" },
    uuid,
  })
  const reports: ModEvent[] = [response("thinking", [{ thinking: "", type: "thinking" }])]
  let lines = journalLine(SESSION, "thinking", thinkingAt, {
    message: {
      content: [{ signature: "s", thinking: "", type: "thinking" }],
      id: "msg_calls",
      model: "claude-sonnet-5",
      role: "assistant",
    },
    parentUuid: after,
    type: "assistant",
  })
  let parent = "thinking"
  for (const [id, at] of calls) {
    reports.push(response(`${id}-row`, [block(id)]), {
      at: 60_000,
      door: "tool-result",
      kind: "append",
      message: { content: result(id), role: "user", type: "user" },
      origin: { kind: "tool", tool: "Bash" },
      uuid: `${id}-result`,
    })
    lines +=
      journalLine(SESSION, `${id}-row`, at, {
        message: {
          content: [block(id)],
          id: "msg_calls",
          model: "claude-sonnet-5",
          role: "assistant",
        },
        parentUuid: parent,
        type: "assistant",
      }) +
      journalLine(SESSION, `${id}-result`, at + 50, {
        message: { content: result(id), role: "user" },
        parentUuid: `${id}-row`,
        toolUseResult: { interrupted: false, stderr: "", stdout: `${id} ran` },
        type: "user",
      })
    parent = `${id}-result`
  }
  return { last: parent, lines, reports, step }
}

/** The start each frame of `frames` gave each call, by the call's id, in the order they went out,
 *  a frame with no start as `undefined`. */
function callStarts(frames: readonly AgentStreamFrame[]): Map<string, (number | undefined)[]> {
  const starts = new Map<string, (number | undefined)[]>()
  for (const { parts } of conversation(frames)) {
    for (const part of parts) {
      if (part.type !== "tool-call") continue
      const seen = starts.get(part.toolCallId) ?? []
      if (seen.length === 0 || seen.at(-1) !== part.startedAt) seen.push(part.startedAt)
      starts.set(part.toolCallId, seen)
    }
  }
  return starts
}

/** The end each frame of `frames` gave each result, by its call's id, in the order they went out,
 *  a frame with no end as `undefined`. */
function resultEnds(frames: readonly AgentStreamFrame[]): Map<string, (number | undefined)[]> {
  const ends = new Map<string, (number | undefined)[]>()
  for (const frame of frames) {
    if (frame.kind !== "tool-result") continue
    const { endedAt, toolCallId } = frame.result
    const seen = ends.get(toolCallId) ?? []
    if (seen.length === 0 || seen.at(-1) !== endedAt) seen.push(endedAt)
    ends.set(toolCallId, seen)
  }
  return ends
}

// One response of Claude Code's holds a thinking row and a row for each call, written as each block
// is whole, and Claude Code runs each call once its row is written: the response's first call ran
// and returned before its second was written. So each call starts at the time of its own
// `tool_use` row, never at the step's first snapshot or at the response's thinking row, and each
// result ends at the time of its own row, never at the time the mod reported it: live, in a replay,
// in a restart's replay of the transcript read whole, and in its earlier page.
test("a call starts at its own tool_use row, after its response's thinking row and an earlier call's row, and its result ends at its own row, live, in a replay, after a restart and on an earlier page", async () => {
  const { identities, options, path } = await followedSession()
  const { last, lines, reports, step } = respondedCalls(5_100, [
    ["call-a", 5_300],
    ["call-b", 5_600],
  ])
  const expected = new Map([
    ["call-a", 5_300],
    ["call-b", 5_600],
  ])
  const expectedEnds = new Map([
    ["call-a", 5_350],
    ["call-b", 5_650],
  ])
  const startsIn = (frames: readonly AgentStreamFrame[]) =>
    new Map([...callStarts(frames)].map(([id, seen]) => [id, seen.at(-1)]))
  const endsIn = (frames: readonly AgentStreamFrame[]) =>
    new Map([...resultEnds(frames)].map(([id, seen]) => [id, seen.at(-1)]))
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    // The step goes out whole, as Claude Code streams it, before the follower reads any of its
    // rows, and each result waits for the follower to place its row.
    live.mod.push(step(false, 5_000), ...reports, step(true, 5_000))
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some(
          (message) => message.id === "a:turn:0" && message.streaming === false,
        ),
      "the settled step",
    )
    expect([...callStarts(live.frames(SESSION))]).toEqual([
      ["call-a", [undefined]],
      ["call-b", [undefined]],
    ])
    await appendFile(path, lines)
    await waitFor(
      async () =>
        startsIn(live.frames(SESSION)).get("call-b") === 5_600 &&
        endsIn(live.frames(SESSION)).has("call-b"),
      "the second call's start and its result",
      () => JSON.stringify([...callStarts(live.frames(SESSION))]),
    )
    expect([...callStarts(live.frames(SESSION))]).toEqual([
      ["call-a", [undefined, 5_300]],
      ["call-b", [undefined, 5_600]],
    ])
    expect([...resultEnds(live.frames(SESSION))]).toEqual([
      ["call-a", [5_350]],
      ["call-b", [5_650]],
    ])
    const replay = await replayOf(live, "_INBOX.live")
    expect(startsIn(replay.frames)).toEqual(expected)
    expect(endsIn(replay.frames)).toEqual(expectedEnds)
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"stepId"'),
      "the step's identity to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    const replay = await replayOf(restarted, "_INBOX.restarted")
    expect(startsIn(replay.frames)).toEqual(expected)
    expect(endsIn(replay.frames)).toEqual(expectedEnds)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
  await appendFile(
    path,
    Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? last : `later-${index - 1}`, 6_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(callStarts(tail.frames).size).toBe(0)
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(startsIn(page.frames)).toEqual(expected)
    expect(endsIn(page.frames)).toEqual(expectedEnds)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

/** Every row a replay and the earlier pages it leads to draw, by id, oldest first, a page asked on
 *  replies named after `name`. */
async function everyRow(live: Running, name: string): Promise<string[]> {
  const tail = await replayOf(live, `_INBOX.${name}`)
  let ids = rowPlaces(tail.frames).map(({ id }) => id)
  let cursor = tail.earlier
  for (let page = 0; typeof cursor === "string"; page += 1) {
    const earlier = await pageOf(live, cursor, `_INBOX.${name}-page-${page}`)
    ids = [...rowPlaces(earlier.frames).map(({ id }) => id), ...ids]
    cursor = earlier.earlier
  }
  return ids
}

// A session longer than one replay, whose calls the follower reads live once it has caught up: a
// replay asked after those calls, as a page reloaded then asks it, and the earlier pages it leads
// to draw every row of the session once, down to its start, as the replay before them did.
test("after calls read live once caught up, a later replay and its earlier pages reach the session's start with every row once", async () => {
  const { options, path } = await followedSession()
  const old = AGENT_STREAM_LIMITS.historyMessages * 3 + 20
  await writeFile(
    path,
    Array.from({ length: old }, (_, index) =>
      contextLine(`old-${index}`, index === 0 ? null : `old-${index - 1}`, 1_000 + index),
    ).join(""),
  )
  const { lines, reports, step } = respondedCalls(
    5_100,
    [
      ["call-a", 5_300],
      ["call-b", 5_600],
    ],
    `old-${old - 1}`,
  )
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    const before = await everyRow(live, "before")
    expect(before).toEqual(Array.from({ length: old }, (_, index) => `e:old-${index}`))
    live.mod.push(step(false, 5_000), ...reports, step(true, 5_000))
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some(
          (message) => message.id === "a:turn:0" && message.streaming === false,
        ),
      "the settled step",
    )
    await appendFile(path, lines)
    await waitFor(
      async () => resultEnds(live.frames(SESSION)).has("call-b"),
      "the second call's result",
    )
    const after = await everyRow(live, "after")
    expect(after).toEqual([...before, "a:turn:0", "t:call-a", "t:call-b"])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A row Claude Code writes after a step began and before the step's first row, stamped no earlier
// than the step, stands at or above the place the step went out at, so the step's first row
// stands after it: the step moves once, to stand after that row, and keeps that place.
test("a row written between a step's start and its first row moves the step once to stand after it", async () => {
  const { identities, options, path } = await followedSession()
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 5_000, id: "e:between" },
    { at: 5_001, id: "a:turn:0" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(stepAt("turn", "A draft.", 5_000, false), responseRow("answer-row", "An answer."))
    await waitFor(async () => placesById(live.frames(SESSION)).has("a:turn:0"), "the step")
    await appendFile(
      path,
      contextLine("between", "ready", 5_000) +
        responseLine("answer-row", "between", 5_100, "An answer."),
    )
    await waitFor(
      async () =>
        /"uuid":"answer-row".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the step's first row to be placed",
    )
    live.mod.push(stepAt("turn", "An answer.", 5_000, true))
    await settle()
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000, 5_001])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected)
})

/** Rows Claude Code writes that no frame draws, stamped `at`, the first linked to `parentUuid` and
 *  each later one to the row before it: a `todo` attachment, which projects no event, a meta row,
 *  a system row, an assistant row with no words and one whose words belong to no response (no
 *  `message.id`). `last` is the last row's uuid. */
function hiddenLines(
  parentUuid: string,
  at: number,
): { readonly last: string; readonly lines: string } {
  const rows: [uuid: string, row: Record<string, unknown>][] = [
    ["hidden-todo", { attachment: { content: [], type: "todo" }, type: "attachment" }],
    [
      "hidden-meta",
      {
        isMeta: true,
        message: { content: "A reminder Claude Code writes for the model.", role: "user" },
        type: "user",
      },
    ],
    ["hidden-system", { durationMs: 1_200, subtype: "turn_duration", type: "system" }],
    [
      "hidden-empty",
      {
        message: {
          content: [{ text: "", type: "text" }],
          id: "msg_hidden-empty",
          model: "claude-sonnet-5",
          role: "assistant",
        },
        type: "assistant",
      },
    ],
    [
      "hidden-no-id",
      {
        message: {
          content: [{ text: "Words no response holds.", type: "text" }],
          model: "claude-sonnet-5",
          role: "assistant",
        },
        type: "assistant",
      },
    ],
  ]
  let parent = parentUuid
  let lines = ""
  for (const [uuid, row] of rows) {
    lines += journalLine(SESSION, uuid, at, { ...row, parentUuid: parent })
    parent = uuid
  }
  return { last: parent, lines }
}

// A row Claude Code writes after a step began and before the step's first row that no frame
// draws takes no place: the step keeps the place it went out at, live, in a restart's replay and
// in a later process's earlier page.
test("a hidden row written between a step's start and its first row leaves the step's `at` unchanged live, in a restart's replay and in a page", async () => {
  const { identities, options, path } = await followedSession()
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 5_000, id: "a:turn:0" },
  ]
  const hidden = hiddenLines("ready", 5_050)
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(stepAt("turn", "A draft.", 5_000, false), responseRow("answer-row", "An answer."))
    await waitFor(async () => placesById(live.frames(SESSION)).has("a:turn:0"), "the step")
    await appendFile(
      path,
      hidden.lines + responseLine("answer-row", hidden.last, 5_100, "An answer."),
    )
    await waitFor(
      async () =>
        /"uuid":"answer-row".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the step's first row to be placed",
    )
    live.mod.push(stepAt("turn", "An answer.", 5_000, true))
    await settle()
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "answer-row", 6_000)
})

// Rows no frame draws, written in the millisecond of the drawn rows around them, take no place:
// the next drawn row stands a millisecond after the drawn row before them, live, in a restart's
// replay and in a later process's earlier page.
test("a hidden row does not shift the places of later drawn rows live or in history", async () => {
  const { options, path } = await followedSession()
  const hidden = hiddenLines("ready", 1_000)
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_001, id: "e:after" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    await appendFile(path, hidden.lines + contextLine("after", hidden.last, 1_000))
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the drawn row")
    expect(idsAndPlaces(live.frames(SESSION))).toEqual(expected)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "after")
})

/** A slash command's output as the mod reports it, stamped `at` by the mod's clock: a system row,
 *  which the view draws as Claude Code's command output, and which takes a place only as the live
 *  view draws it. */
function outputReport(uuid: string, words: string, at: number) {
  const text = `<local-command-stdout>${words}</local-command-stdout>`
  return {
    at,
    door: "command",
    kind: "append",
    message: {
      content: [{ text, type: "text" }],
      name: "local_command",
      role: "user",
      type: "system",
    },
    origin: { kind: "engine" },
    uuid,
  } satisfies Extract<ModEvent, { kind: "append" }>
}

/** The same output row as Claude Code writes it to the transcript. */
function outputLine(uuid: string, parentUuid: string | null, at: number, words: string): string {
  return journalLine(SESSION, uuid, at, {
    content: `<local-command-stdout>${words}</local-command-stdout>`,
    level: "info",
    parentUuid,
    subtype: "local_command",
    type: "system",
  })
}

// A row that takes a place only because the live view drew it - a command's output, which
// Claude Code writes as a system row - keeps that place in its identity. A restarted follower
// reads it there before its first line, as the transcript reader does, so the row after it
// stands at one place live and after a restart.
test("a row only the live view placed keeps its place and the next row's after a restart", async () => {
  const { identities, options, path } = await followedSession()
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_001, id: "e:output" },
    { at: 1_002, id: "e:after" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await appendFile(
      path,
      outputLine("output", "ready", 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the next row")
    expect(idsAndPlaces(live.frames(SESSION))).toEqual(expected)
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"place":1001'),
      "the output row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected)
})

/** Whether no two messages stand at one place at any moment as `frames` go out in order: each
 *  frame moves its message to the frame's place, and the others stay where their last frame put
 *  them. */
function neverShared(frames: readonly AgentStreamFrame[]): boolean {
  const standing = new Map<string, number>()
  for (const { at, id } of conversation(frames)) {
    standing.set(id, at)
    if (new Set(standing.values()).size !== standing.size) return false
  }
  return true
}

// A row that takes a place only as the live view draws it, written to the transcript before the
// mod reports it, takes a place within the millisecond after the row before it as the follower
// reads it. The report finds that place and the row goes out there at once; its identity keeps it,
// so a restart's replay and a later process's earlier page give it the same place, above the row
// before it and below the row after it, which keeps its own.
test("a row the follower reads before its report keeps one place live, in a restart's replay and in a page, between the rows around it", async () => {
  const { identities, options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  let expected: { at: number; id: string }[] = []
  try {
    // The restore reads the empty transcript, so the rows written after it reach the view by the
    // follower alone.
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    await appendFile(
      path,
      outputLine("output", "ready", 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await settle()
    const places = placesById(live.frames(SESSION))
    expect(places.get("e:after")).toEqual([1_001])
    const output = places.get("e:output") ?? []
    expect(output).toHaveLength(1)
    const at = output[0] ?? Number.NaN
    expect(at).toBeGreaterThan(1_000)
    expect(at).toBeLessThan(1_001)
    expected = [
      { at: 1_000, id: "e:ready" },
      { at, id: "e:output" },
      { at: 1_001, id: "e:after" },
    ]
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
    await waitFor(
      async () =>
        /"uuid":"output".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the output row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "after")
})

// Two such rows, with a row nobody draws between them, each take a place of their own within the
// millisecond after the row before them, in the order the transcript holds them, live and after a
// restart; the row after them keeps its own place.
test("two rows the follower reads before their reports keep distinct rising places live and after a restart", async () => {
  const { identities, options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  let replayed: { at: number; id: string }[] = []
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    const hidden = hiddenLines("first", 1_000)
    await appendFile(
      path,
      outputLine("first", "ready", 1_000, "Set model to sonnet") +
        hidden.lines +
        outputLine("second", hidden.last, 1_000, "Set effort to low") +
        contextLine("after", "second", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(
      outputReport("first", "Set model to sonnet", 60_000),
      outputReport("second", "Set effort to low", 60_001),
    )
    await settle()
    const places = placesById(live.frames(SESSION))
    const first = places.get("e:first") ?? []
    const second = places.get("e:second") ?? []
    expect([first.length, second.length]).toEqual([1, 1])
    expect(places.get("e:after")).toEqual([1_001])
    expect(1_000 < (first[0] ?? 0) && (first[0] ?? 0) < (second[0] ?? 0)).toBe(true)
    expect(second[0] ?? 0).toBeLessThan(1_001)
    replayed = idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)
    expect(replayed.map(({ id }) => id)).toEqual(["e:ready", "e:first", "e:second", "e:after"])
    expect(rising((await replayOf(live, "_INBOX.live-again")).frames)).toBe(true)
    await waitFor(
      async () =>
        /"uuid":"second".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the second row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, replayed)
})

// A row that takes a place only as the live view draws it, read before any row of the transcript
// has taken a place, takes a place within the millisecond before its own time. Reported after, it
// goes out there; a restart's replay and a later process's earlier page give it that place, and
// the row after it keeps its own time.
test("a row the follower reads before the transcript's first placed row and the mod reports after keeps one place live, in a restart's replay and in a page", async () => {
  const { identities, options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  let expected: { at: number; id: string }[] = []
  try {
    await live.control(SESSION, watchRequest)
    // The restore reads the empty transcript, so the rows written after it reach the view by the
    // follower alone.
    await replayOf(live, "_INBOX.restored")
    await appendFile(
      path,
      outputLine("output", null, 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await settle()
    const places = placesById(live.frames(SESSION))
    expect(places.get("e:after")).toEqual([1_000])
    const output = places.get("e:output") ?? []
    expect(output).toHaveLength(1)
    const at = output[0] ?? Number.NaN
    expect(at).toBeGreaterThan(999)
    expect(at).toBeLessThan(1_000)
    expected = [
      { at, id: "e:output" },
      { at: 1_000, id: "e:after" },
    ]
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
    await waitFor(
      async () =>
        /"uuid":"output".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the output row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "after")
})

// A restart's restore draws every row that stands below the follower's cut. When the transcript
// holds only a row read before its report, which stands at its slot below its own time, the cut
// stands above that slot, so the restore draws the row there; nothing else draws it. The row after
// it, which the live view draws, tells when the follower has read the row; the restart then reads
// a transcript that holds the row alone.
test("a restart whose transcript holds only a row read before its report draws that row at its slot", async () => {
  const { identities, options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  let at = Number.NaN
  try {
    await watchThenWrite(
      live,
      path,
      outputLine("output", null, 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
      "e:after",
    )
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await settle()
    at = placesById(live.frames(SESSION)).get("e:output")?.[0] ?? Number.NaN
    expect(at).toBeGreaterThan(999)
    expect(at).toBeLessThan(1_000)
    await waitFor(
      async () =>
        /"uuid":"output".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the output row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
  await writeFile(path, outputLine("output", null, 1_000, "Set model to sonnet"))

  await expectDrawnAfterRestart(path, options, [{ at, id: "e:output" }])
})

/** A note a plugin appends during a turn, as the mod reports it, stamped `at` by the mod's clock:
 *  a meta row by the `note` door, under the plugin's own origin. */
function pluginNote(uuid: string, words: string, at: number) {
  return {
    at,
    door: "note",
    kind: "append",
    message: { content: [{ text: words, type: "text" }], isMeta: true, role: "user", type: "user" },
    origin: { kind: "plugin", name: "live-conversation" },
    uuid,
  } satisfies Extract<ModEvent, { kind: "append" }>
}

/** The same note as Claude Code writes it to the transcript, stamped `at` by its own clock. */
function pluginNoteLine(uuid: string, parentUuid: string, at: number, words: string): string {
  return journalLine(SESSION, uuid, at, {
    isMeta: true,
    message: { content: [{ text: words, type: "text" }], role: "user" },
    origin: { kind: "plugin", name: "live-conversation" },
    parentUuid,
    type: "user",
  })
}

/** Each identity line the plugin wrote for `uuids`, in file order, as the row and its place. */
async function identityPlaces(
  identities: string,
  uuids: readonly string[],
): Promise<[string, number | null][]> {
  const lines = (await readFile(identities, "utf8").catch(() => "")).split("\n")
  return lines.flatMap((line) => {
    if (line === "") return []
    const { place, uuid } = JSON.parse(line) as { place?: number; uuid: string }
    return uuids.includes(uuid) ? [[uuid, place ?? null] as [string, number | null]] : []
  })
}

// Claude Code writes a note a plugin appends during a request only with that request's response,
// seconds after the mod reports it: the note's line follows a line stamped after it, and comes in
// one write with the response's rows. Past the bound the note goes out where it arrived; once the
// follower reads its line, the note moves once, to the place that line takes, below the step that
// answers it, where a restart's replay and a later process's earlier page draw it too. The note's
// identity is noted without a place, then the step's rows', then each again with the place the
// follower gives it.
test("a reported row whose transcript line comes long after the report goes out at the bound and moves once to the follower's place, below the step that answers it", async () => {
  const { identities, options, path } = await followedSession()
  const words = "A plugin's note."
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_101, id: "e:note" },
    { at: 1_500, id: "a:turn:0" },
  ]
  const live = running(undefined, SESSION, { ...options, heldRowMs: AGENT_STREAM_HELD_ROW_MS })
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    jest.useFakeTimers()
    try {
      live.mod.push(
        pluginNote("note", words, 1_099),
        stepAt("turn", "A draft.", 1_500, false),
        responseRow("answer-row", "OK"),
      )
      await turnsUntil("the step that answers the note", () =>
        placesById(live.frames(SESSION)).has("a:turn:0"),
      )
      jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
      await settle()
    } finally {
      jest.useRealTimers()
    }
    // It went out where it arrived: below the step that answers it, reported after it.
    expect(placesById(live.frames(SESSION)).get("e:note")).toEqual([1_099])
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the step's row noted without a place",
    )
    await appendFile(
      path,
      pluginNoteLine("note", "ready", 1_101, words) +
        responseLine("answer-row", "note", 1_600, "OK"),
    )
    live.mod.push(stepAt("turn", "OK", 1_500, true), {
      kind: "turn-complete",
      stopReason: "answer",
      turnId: "turn",
    })
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the step's row noted with its place",
    )
    await settle()
    expect(await identityPlaces(identities, ["note", "answer-row"])).toEqual([
      ["note", null],
      ["answer-row", null],
      ["note", 1_101],
      ["answer-row", 1_500],
    ])
    const places = placesById(live.frames(SESSION))
    expect(places.get("e:note")).toEqual([1_099, 1_101])
    expect(places.get("a:turn:0")).toEqual([1_500])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "answer-row")
})

/** A prompt the mod reports at `at`, which waits for the place the follower gives its row. */
function reportedPrompt(uuid: string, at: number): Extract<ModEvent, { kind: "append" }> {
  return { ...prompt(uuid, `The prompt ${uuid}.`), at }
}

// The rows that wait for the follower's place are bounded: past the cap, the oldest goes out where
// it arrived, and the rest wait.
test("more than the cap of rows waiting for their place sends the oldest where it arrived", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(
      ...Array.from({ length: AGENT_STREAM_HELD_ROWS_MAX + 1 }, (_, index) =>
        reportedPrompt(`waiting-${index}`, 60_000 + index),
      ),
    )
    await waitFor(
      async () => placesById(live.frames(SESSION)).has("u:waiting-0"),
      "the row pushed out of the bound",
    )
    await settle()
    expect(
      idsAndPlaces(live.frames(SESSION)).filter(({ id }) => id.startsWith("u:waiting-")),
    ).toEqual([{ at: 60_000, id: "u:waiting-0" }])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// No follower places a row once the session moves to a new id: a row still waiting for its place
// goes out where it arrived, under the id it was reported under.
test("a row waiting for its place when the session moves goes out under the id it was reported under", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(reportedPrompt("waiting", 60_000))
    await settle()
    expect(placesById(live.frames(SESSION)).has("u:waiting")).toBe(false)
    live.mod.moveSession(CLEARED)
    await waitFor(async () => placesById(live.frames(SESSION)).has("u:waiting"), "the waiting row")
    expect(placesById(live.frames(SESSION)).get("u:waiting")).toEqual([60_000])
    expect(placesById(live.frames(CLEARED)).has("u:waiting")).toBe(false)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A follower whose search for the transcript fails places no row: what waits for a place goes out
// where it arrived, and a row reported after waits for none.
test("a follower that cannot find the transcript sends the rows waiting for it and holds no more", async () => {
  const configDir = await transcriptState()
  const discovery = Promise.withResolvers<string>()
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, discover: () => discovery.promise, sessionId: SESSION },
  })
  try {
    await live.control(SESSION, watchRequest)
    live.mod.push(reportedPrompt("waiting", 60_000))
    await settle()
    expect(placesById(live.frames(SESSION)).has("u:waiting")).toBe(false)
    discovery.reject(new Error("The transcript cannot be found."))
    await waitFor(async () => placesById(live.frames(SESSION)).has("u:waiting"), "the waiting row")
    live.mod.push(reportedPrompt("later", 60_100))
    await waitFor(async () => placesById(live.frames(SESSION)).has("u:later"), "the later row")
    expect(idsAndPlaces(live.frames(SESSION))).toEqual([
      { at: 60_000, id: "u:waiting" },
      { at: 60_100, id: "u:later" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A plugin appends its note as the turn starts, a Stop cuts the answer while it streams and ends
// the turn, and only then does Claude Code write the note, with the cut answer's rows. The note
// waits for its line however the turn ended, and goes out once, at the follower's place.
test("a note reported as its turn starts and written only at the turn's Stop goes out once, at the follower's place", async () => {
  const { identities, options, path } = await followedSession()
  const words = "A plugin's note."
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(
      { kind: "turn-start", turnId: "turn" },
      pluginNote("note", words, 1_099),
      stepAt("turn", "A cut answer.", 1_500, false),
      responseRow("answer-row", "A cut answer."),
      { kind: "turn-complete", stopReason: "aborted", turnId: "turn" },
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the cut answer's row noted without a place",
    )
    await replayOf(live, "_INBOX.stopped")
    await appendFile(
      path,
      pluginNoteLine("note", "ready", 1_101, words) +
        responseLine("answer-row", "note", 1_600, "A cut answer."),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the cut answer's row noted with its place",
    )
    await settle()
    expect(placesById(live.frames(SESSION)).get("e:note")).toEqual([1_101])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.after-stop")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_101, id: "e:note" },
      { at: 1_500, id: "a:turn:0" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A row the mod reports that Claude Code never writes - a note its turn's Stop cut, with no row of
// that turn written after it - waits past the turn's end until the follower reads a row reported
// after it, which Claude Code writes after it: here the next turn's. It goes out then, once, where
// it arrived, below that row.
test("a reported row the transcript never holds goes out where it arrived once the follower reads a row reported after it", async () => {
  const { options, path } = await followedSession()
  const next = "A note of the next turn."
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(
      { kind: "turn-start", turnId: "cut" },
      pluginNote("cut", "A note the cut response never wrote.", 1_100),
      { kind: "turn-complete", stopReason: "aborted", turnId: "cut" },
      { kind: "turn-start", turnId: "next" },
      pluginNote("next", next, 1_300),
    )
    await settle()
    expect(placesById(live.frames(SESSION)).has("e:cut")).toBe(false)
    await appendFile(path, pluginNoteLine("next", "ready", 1_301, next))
    await waitFor(
      async () => placesById(live.frames(SESSION)).has("e:next"),
      "the next turn's note",
    )
    expect(idsAndPlaces(live.frames(SESSION))).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_100, id: "e:cut" },
      { at: 1_301, id: "e:next" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// No row waits for its place past the bound (`AGENT_STREAM_HELD_ROW_MS`), whether Claude Code
// writes it late or never: once the bound passes, a held prompt and a held engine attachment go
// out where they arrived, below the step the mod reported after them, live and in a replay, the
// attachment with its sender and none of the mod's words. When the attachment's line comes after
// all, the row moves once, to the place that line takes, with the public words of the
// transcript's own event.
test("a held row goes out where it arrived once the bound passes, without the mod's words, and moves once when its line comes", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, { ...options, heldRowMs: AGENT_STREAM_HELD_ROW_MS })
  const attachment = DELIVERIES["an engine attachment"]
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    jest.useFakeTimers()
    try {
      // The step goes out once the read-through the delivery asks for has ended, which is when the
      // reported rows start to wait for their places.
      live.mod.push(
        attachment("held", 1_001).report,
        reportedPrompt("prompt", 1_002),
        stepAt("turn", "A step.", 1_003, true),
      )
      await turnsUntil("the read-through", () => placesById(live.frames(SESSION)).has("a:turn:0"))
      jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS - 1)
      await settle()
      expect(idsAndPlaces(live.frames(SESSION)).map(({ id }) => id)).toEqual([
        "e:ready",
        "a:turn:0",
      ])
      jest.advanceTimersByTime(1)
      await settle()
    } finally {
      jest.useRealTimers()
    }
    // Each goes out where it arrived: below the step, which went out first.
    expect(idsAndPlaces(live.frames(SESSION))).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_003, id: "a:turn:0" },
      { at: 1_001, id: "e:held" },
      { at: 1_002, id: "u:prompt" },
    ])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.bound")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_001, id: "e:held" },
      { at: 1_002, id: "u:prompt" },
      { at: 1_003, id: "a:turn:0" },
    ])
    expect(lastShown(live.frames(SESSION), "e:held")).toEqual(["e:held", "Claude Code:"])
    await appendFile(path, attachment("held", 1_002).line)
    await waitFor(
      async () => placesById(live.frames(SESSION)).get("e:held")?.length === 2,
      "the held row at the place its line takes",
    )
    expect(placesById(live.frames(SESSION)).get("e:held")).toEqual([1_001, 1_002])
    expect(lastShown(live.frames(SESSION), "e:held")).toEqual([...attachment("held", 1_002).shown])
    expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// Once the session's events end, no follower will place a held row: it goes out where it
// arrived.
test("a held row goes out where it arrived once the session's events end", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(reportedPrompt("held", 1_002))
    await settle()
    expect(placesById(live.frames(SESSION)).has("u:held")).toBe(false)
    live.mod.close()
    await waitFor(async () => placesById(live.frames(SESSION)).has("u:held"), "the held row")
    expect(idsAndPlaces(live.frames(SESSION))).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_002, id: "u:held" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A stop closes the publisher before it stops the follower, which sends each row held for its place
// where it arrived, so a row held when the stream stops goes out nowhere, and a later process's
// replay draws each row Claude Code wrote at its place. Nothing goes out once the publisher is
// closed, so the frames to read are those the stop itself sends.
test("no held row goes out after a stop, and a restart's replay draws each written row at its place", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(reportedPrompt("held", 1_002))
    await settle()
    expect(placesById(live.frames(SESSION)).has("u:held")).toBe(false)
    const sent = live.frames(SESSION).length
    live.runner.stop()
    expect(live.frames(SESSION).slice(sent)).toEqual([])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
  await appendFile(
    path,
    journalLine(SESSION, "held", 1_002, {
      message: { content: "The prompt held.", role: "user" },
      parentUuid: "ready",
      type: "user",
    }),
  )
  await expectDrawnAfterRestart(path, options, [
    { at: 1_000, id: "e:ready" },
    { at: 1_002, id: "u:held" },
  ])
})

// Where no follower runs - its search for the transcript failed - nothing public holds an engine
// attachment's words: its row shows its sender alone, and no word of the mod's copy.
test("with no follower, an engine attachment shows its sender and no word of the mod's copy", async () => {
  const configDir = await transcriptState()
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: {
      configDir,
      discover: () => Promise.reject(new Error("The transcript cannot be found.")),
      sessionId: SESSION,
    },
  })
  try {
    await live.control(SESSION, watchRequest)
    await waitFor(
      async () => live.warnings.some((warning) => warning.includes("could not find")),
      "the failed search",
    )
    live.mod.push(DELIVERIES["an engine attachment"]("attachment", 1_001).report)
    await waitFor(
      async () => placesById(live.frames(SESSION)).has("e:attachment"),
      "the attachment's row",
    )
    expect(lastShown(live.frames(SESSION), "e:attachment")).toEqual([
      "e:attachment",
      "Claude Code:",
    ])
    expect(JSON.stringify(live.frames(SESSION))).not.toContain(PRIVATE_WORDS)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// Two rows in flight at once can be reported in one order and written in the other: the mod
// reports another plugin's note as it enters the hook, and a composer prompt only once it is
// stored.
// The note, reported first, goes out where it arrived when the follower reads the prompt written
// before it; when the follower then reads the note's own line, the note moves to the place that
// line takes, so live it ends where a restart's replay and a later process's page draw it.
test("a row reported before a row written ahead of it ends at its transcript place live, in a restart's replay and in a page", async () => {
  const { identities, options, path } = await followedSession()
  const words = "A plugin's note."
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_100, id: "u:prompt" },
    { at: 1_101, id: "e:note" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(pluginNote("note", words, 1_050), reportedPrompt("prompt", 1_100))
    await settle()
    await appendFile(
      path,
      journalLine(SESSION, "prompt", 1_100, {
        message: { content: [{ text: "The prompt prompt.", type: "text" }], role: "user" },
        parentUuid: "ready",
        type: "user",
      }) + pluginNoteLine("note", "prompt", 1_101, words),
    )
    await waitFor(
      async () => placesById(live.frames(SESSION)).get("e:note")?.at(-1) === 1_101,
      "the note at the place its line takes",
    )
    expect(placesById(live.frames(SESSION)).get("e:note")).toEqual([1_050, 1_101])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(expected)
    await waitFor(
      async () => (await identityPlaces(identities, ["note"])).some(([, place]) => place === 1_101),
      "the note's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "note")
})

// Past the last slot of a millisecond, a row that takes no place of its own takes the next whole
// place, and the transcript reader gives it that place too, so a row read there before its report
// still keeps one place live and after a restart, between the rows around it.
test("a row read before its report past the last slot of a millisecond keeps one place live and after a restart", async () => {
  const { identities, options, path } = await followedSession()
  const hidden = Array.from({ length: SLOTS_PER_MS - 1 }, (_, index) =>
    journalLine(SESSION, `todo-${index}`, 1_000, {
      attachment: { content: [], type: "todo" },
      parentUuid: index === 0 ? "ready" : `todo-${index - 1}`,
      type: "attachment",
    }),
  ).join("")
  const live = running(undefined, SESSION, options)
  let replayed: { at: number; id: string }[] = []
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000) + hidden, "e:ready")
    await appendFile(
      path,
      outputLine("output", `todo-${SLOTS_PER_MS - 2}`, 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await settle()
    const places = placesById(live.frames(SESSION))
    const output = places.get("e:output") ?? []
    const after = places.get("e:after") ?? []
    expect([output.length, after.length]).toEqual([1, 1])
    expect(1_000 < (output[0] ?? 0) && (output[0] ?? 0) < (after[0] ?? 0)).toBe(true)
    replayed = idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)
    expect(replayed).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: output[0] ?? Number.NaN, id: "e:output" },
      { at: after[0] ?? Number.NaN, id: "e:after" },
    ])
    await waitFor(
      async () =>
        /"uuid":"output".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the output row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, replayed)
})

// The row a replay holds oldest is where its earlier page starts. When that row is one the
// follower read before its report, and newer rows have since moved it out of the ring, the page
// finds it where the replay put it, as the transcript places it, and answers the rows before it.
test("a page from a cursor at a row the follower read before its report answers the rows before it", async () => {
  const { options, path } = await followedSession()
  const { historyMessages } = AGENT_STREAM_LIMITS
  const later = (index: number) =>
    contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index)
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    await appendFile(
      path,
      outputLine("output", "ready", 1_000, "Set model to sonnet") +
        contextLine("after", "output", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after")
    live.mod.push(outputReport("output", "Set model to sonnet", 60_000))
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:output"), "the output row")
    // With the output row and the row after it, these fill the replay.
    const filling = historyMessages - 2
    await appendFile(path, Array.from({ length: filling }, (_, index) => later(index)).join(""))
    await waitFor(
      async () => placesById(live.frames(SESSION)).has(`e:later-${filling - 1}`),
      "the rows that fill the replay",
    )
    const tail = await replayOf(live, "_INBOX.tail")
    expect(idsAndPlaces(tail.frames)[0]?.id).toBe("e:output")
    await appendFile(path, later(filling))
    await waitFor(
      async () => placesById(live.frames(SESSION)).has(`e:later-${filling}`),
      "the row that moves the output row out of the ring",
    )
    const page = await pageOf(live, tail.earlier, "_INBOX.page")
    expect(idsAndPlaces(page.frames)).toEqual([{ at: 1_000, id: "e:ready" }])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A row the follower places at or above the place a streamed step went out at, before the step's
// first row, moves the step to just above it before the row goes out, and the arrival of a row
// reported after the step to just above the step; a row reported after that move arrives above
// both. So no two rows stand at one place at any moment; the step's first row then keeps the step
// there.
test("a row placed at a streamed step's place moves the step above it first, so no two rows share an `at` at any moment live", async () => {
  const { identities, options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(
      stepAt("turn", "A draft.", 5_000, false),
      reportedPrompt("held", 5_000),
      responseRow("answer-row", "An answer."),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("a:turn:0"), "the step")
    await appendFile(path, contextLine("between", "ready", 5_000))
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:between"), "the row between")
    live.mod.push(reportedPrompt("later", 5_000))
    await appendFile(path, responseLine("answer-row", "between", 5_100, "An answer."))
    await waitFor(
      async () =>
        /"uuid":"answer-row".*"place"/.test(await readFile(identities, "utf8").catch(() => "")),
      "the step's first row to be placed",
    )
    live.mod.push(stepAt("turn", "An answer.", 5_000, true))
    await settle()
    live.mod.close()
    await waitFor(async () => placesById(live.frames(SESSION)).has("u:later"), "the later row")
    expect(neverShared(live.frames(SESSION))).toBe(true)
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000, 5_001])
    expect(placesById(live.frames(SESSION)).get("u:held")).toEqual([5_002])
    expect(placesById(live.frames(SESSION)).get("u:later")).toEqual([5_003])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 5_000, id: "e:between" },
      { at: 5_001, id: "a:turn:0" },
      { at: 5_002, id: "u:held" },
      { at: 5_003, id: "u:later" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The follower and the transcript reader take the same rows onto the timeline, whatever a row
// links to: a row whose `parentUuid` is neither a row's id nor null takes its place in both, and
// the row after it stands at the same place live and in an earlier page, which reads it back from
// the transcript once the replay no longer holds it.
test("a row with an odd parentUuid places live and in history alike", async () => {
  const { options, path } = await followedSession()
  const { historyMessages } = AGENT_STREAM_LIMITS
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(
      live,
      path,
      contextLine("ready", null, 1_000) +
        contextLine("odd", 42, 1_000) +
        contextLine("after", "odd", 1_000),
      "e:after",
    )
    await appendFile(
      path,
      Array.from({ length: historyMessages }, (_, index) =>
        contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index),
      ).join(""),
    )
    await waitFor(
      async () => placesById(live.frames(SESSION)).has(`e:later-${historyMessages - 1}`),
      "the newest row",
    )
    const places = placesById(live.frames(SESSION))
    expect(places.get("e:odd")).toEqual([1_001])
    expect(places.get("e:after")).toEqual([1_002])
    const tail = await replayOf(live, "_INBOX.tail")
    const page = await pageOf(live, tail.earlier, "_INBOX.page")
    expect(idsAndPlaces(page.frames)).toEqual([
      { at: 1_001, id: "e:odd" },
      { at: 1_002, id: "e:after" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A row Claude Code wrote with no timestamp takes a place all the same, a millisecond after the
// row before it, and its event shows there.
test("a row with no timestamp is shown a millisecond after the row before it", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(
      live,
      path,
      contextLine("ready", null, 1_000) +
        contextLine("untimed", "ready", 1_000, { timestamp: undefined }) +
        contextLine("after", "untimed", 1_000),
      "e:after",
    )
    expect(idsAndPlaces((await replayOf(live, "_INBOX.untimed")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 1_001, id: "e:untimed" },
      { at: 1_002, id: "e:after" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The restore takes the rows the transcript follower read before it went live, and leaves every
// later row to the live stream, which the mod reports: a row stamped after the receiver's clock is
// restored when the follower read it first, and a row written after the follower went live is
// not restored though it is stamped before that clock. No viewer watches until that row is
// written, so the restore comes after it.
test("the restore cut is the follower's place in the transcript, not the clock", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  const signal = [{ text: "A prompt the mod reports.", type: "text" }] as const
  await writeFile(
    path,
    journalLine(SESSION, "stamped-later", 50_000, {
      message: { content: "A prompt stamped after the receiver's clock.", role: "user" },
      parentUuid: null,
      type: "user",
    }) +
      journalLine(SESSION, "signal", 50_000, {
        message: { content: signal, role: "user" },
        parentUuid: "stamped-later",
        type: "user",
      }),
  )
  // The follower goes live when its first read of the transcript ends and hands its rows over
  // (`backfill`), which can come after it has placed them: a line written before then is one it
  // reads first, and a restore before then cuts at no place. So the test writes the live row only
  // after that call.
  const wentLive = spyOn(ClaudePlacement.prototype, "backfill")
  const live = running(undefined, SESSION, {
    now: () => 10_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    live.mod.push(panePrompt("signal", 50_000, signal))
    // The row's identity keeps its place once the follower has read the transcript's rows.
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"place":50001'),
      "the signal row's identity to keep its place, 50001",
    )
    await waitFor(async () => wentLive.mock.calls.length > 0, "the follower to go live")
    await appendFile(path, responseLine("written-live", "signal", 1_000, "A response."))
    await live.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.cut")).frames)).toEqual([
      { at: 50_000, id: "u:stamped-later" },
      { at: 50_001, id: "u:signal" },
    ])
  } finally {
    wentLive.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

/** A transcript holding one row, `ready`, and the file the live view notes row identities in. */
async function readyTranscript() {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, contextLine("ready", null, 1_000))
  return {
    configDir,
    identities: join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`),
    path,
  }
}

/** A live view whose follower finds the transcript only once `found` is called. */
function liveWithHeldDiscovery(configDir: string) {
  const { promise: finding, resolve: found } = Promise.withResolvers<void>()
  const discover = async (...args: Parameters<typeof waitForTranscript>) => {
    await finding
    return waitForTranscript(...args)
  }
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, discover, sessionId: SESSION },
  })
  return { found, live }
}

/** Holds each restore's read of the response bodies until `release`. A restore opens the transcript
 *  twice (`claude-transcript.ts`): to index it, then to read the bodies it draws
 *  (`withMessageBodies`), which it reads whatever rows the transcript holds, so the hold needs no
 *  response row. While the transcript does not change, every second open of `path` is a restore's
 *  read of the bodies, and it waits. `held` counts the restores waiting; `restore` lets them on and
 *  puts `open` back. */
function holdRestoreBodies(path: string) {
  let opens = 0
  let held = 0
  const bodies = Promise.withResolvers<void>()
  const realOpen = fs.open
  const spy = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === path && typeof args[1] === "number" && ++opens % 2 === 0) {
      held += 1
      await bodies.promise
    }
    return realOpen(...args)
  })
  return {
    held: () => held,
    release: () => bodies.resolve(),
    restore: () => {
      bodies.resolve()
      spy.mockRestore()
    },
  }
}

/** `count` response rows of the step open at the time, `<prefix>-0` onward, as the mod reports them. */
function stepRows(prefix: string, count: number) {
  return Array.from({ length: count }, (_, row) => responseRow(`${prefix}-${row}`, "An answer."))
}

/** Waits until the plugin has written the identity of the row `uuid` to `identities`. */
function identityNoted(identities: string, uuid: string) {
  return waitFor(
    async () => (await identityPlaces(identities, [uuid])).length > 0,
    `${uuid}'s identity`,
  )
}

/** The warning of the live view's bound dropping its note of the row `uuid` of step `turn:0`. */
function droppedNoteWarning(uuid: string): string {
  return `the live view noted more than ${AGENT_STREAM_SEEN_ROWS_MAX} rows while the restore of the transcript applies and dropped its note that row ${uuid} is step turn:0: if the restore drew that row under its transcript key, that copy stays beside the step`
}

/** The restored copy of the step's row, drawn under its transcript key before the step was known. */
const RESTORED_COPY = "a:native:msg_answer-row"

/** Asserts the replay's `frames` hold `want`. A replay that holds the restored copy beside the
 *  live step fails as the defect it is: the response shows under its transcript identity beside
 *  the live one, once as the copy and once as the step. */
function expectTheStepOnce(
  frames: readonly AgentStreamFrame[],
  want: { at: number; id: string }[],
): void {
  const shown = idsAndPlaces(frames)
  const ids = new Set(shown.map(({ id }) => id))
  if (ids.has(RESTORED_COPY) && ids.has("a:turn:0")) {
    throw new Error(
      `the response shows under its transcript identity beside the live one: ${RESTORED_COPY} beside a:turn:0 in ${JSON.stringify(shown)}`,
    )
  }
  expect(shown).toEqual(want)
}

/** The conversation once a step's row is in the transcript: the step shows once, as itself. */
const STEP_ONCE = [
  { at: 1_000, id: "e:ready" },
  { at: 5_000, id: "a:turn:0" },
]

// Claude Code writes a step's row only after the mod reports it, and the mod reports each such row
// between the step's first snapshot and its last (`fixtures/claude-2.1.310-turn.json`). A viewer
// that watches and asks for a replay before the follower goes live reads the row with the identity
// this process noted for it, which names the step: the step shows once.
test("a watch before the follower goes live, once a step's reported row is in the transcript, shows the step once", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  try {
    live.mod.push(
      stepAt("turn", "A draft.", 5_000, false),
      responseRow("answer-row", "An answer."),
      stepAt("turn", "An answer.", 5_000, true),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the row's identity",
    )
    await appendFile(path, responseLine("answer-row", "ready", 5_100, "An answer."))
    await live.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.early")).frames)).toEqual(STEP_ONCE)
    found()
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the follower's place for the row",
    )
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(STEP_ONCE)
  } finally {
    found()
    live.runner.stop()
    live.mod.close()
  }
})

// The mod only queues a row's report for its event worker (`hooks/mod.ts`, `send`), and Claude Code
// writes the row as the hook returns: the row's line can reach the transcript before its report
// reaches this process. A viewer can watch and ask for a replay then, before the follower goes live.
test("a watch before the follower goes live, between a step's row reaching the transcript and its report, shows the step once", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  try {
    live.mod.push(stepAt("turn", "A draft.", 5_000, false))
    await settle()
    await appendFile(path, responseLine("answer-row", "ready", 5_100, "An answer."))
    await live.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.early")).frames)).toEqual(STEP_ONCE)
    live.mod.push(
      responseRow("answer-row", "An answer."),
      stepAt("turn", "An answer.", 5_000, true),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the row's identity",
    )
    found()
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the follower's place for the row",
    )
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(STEP_ONCE)
  } finally {
    found()
    live.runner.stop()
    live.mod.close()
  }
})

// The report of a step's row can reach this process after the follower has found the transcript,
// while it first reads it. A viewer that watches and asks for a replay then, before the follower
// goes live, reads the row with the identity this process noted for it: the step shows once.
test("a watch while the follower first reads the transcript, after a step's row is reported, shows the step once", async () => {
  const { configDir, identities, path } = await readyTranscript()
  // The follower's first read waits, once it has found the transcript, until the test lets it on:
  // the spy holds followTranscript's open of the file (`open(path, "r")`,
  // `../src/codex/codex-transcript.ts`).
  let opened = false
  const reads = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === path && args[1] === "r") {
      opened = true
      await reads.promise
    }
    return realOpen(...args)
  })
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    live.mod.push(stepAt("turn", "A draft.", 5_000, false))
    await settle()
    await appendFile(path, responseLine("answer-row", "ready", 5_100, "An answer."))
    await waitFor(async () => opened, "the follower's first open of the transcript")
    live.mod.push(
      responseRow("answer-row", "An answer."),
      stepAt("turn", "An answer.", 5_000, true),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the row's identity",
    )
    await live.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.early")).frames)).toEqual(STEP_ONCE)
    reads.resolve()
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the follower's place for the row",
    )
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual(STEP_ONCE)
  } finally {
    reads.resolve()
    opens.mockRestore()
    live.runner.stop()
    live.mod.close()
  }
})

// The step's first snapshot can reach this process after a restore drew the step's row as well: no
// step was known yet, so the restore drew the row under its own transcript key. Once the row's
// report names the step, the step's frame supersedes that copy (`supersedes`), and the ring keeps
// the step alone. A response the restore drew that is no step of this process's, an earlier
// process's row, keeps its place.
test("a restore that drew a step's row before the step was reported keeps the step once its row names it", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  const earlier = { at: 2_000, id: "a:native:msg_old-row" }
  try {
    await appendFile(
      path,
      responseLine("old-row", "ready", 2_000, "An earlier answer.") +
        responseLine("answer-row", "old-row", 5_100, "An answer."),
    )
    await live.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(live, "_INBOX.early")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      earlier,
      { at: 5_100, id: RESTORED_COPY },
    ])
    live.mod.push(
      stepAt("turn", "A draft.", 5_000, false),
      responseRow("answer-row", "An answer."),
      stepAt("turn", "An answer.", 5_000, true),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the row's identity",
    )
    // The row's identity is noted as the mod's report of the row is handled, and the step's frame
    // supersedes the copy in that same handling, so the replay after it shows the step once.
    expectTheStepOnce((await replayOf(live, "_INBOX.named")).frames, [
      { at: 1_000, id: "e:ready" },
      earlier,
      { at: 5_000, id: "a:turn:0" },
    ])
    found()
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 2,
      "the follower's place for the row",
    )
    expectTheStepOnce((await replayOf(live, "_INBOX.live")).frames, [
      { at: 1_000, id: "e:ready" },
      earlier,
      { at: 5_000, id: "a:turn:0" },
    ])
  } finally {
    found()
    live.runner.stop()
    live.mod.close()
  }
})

// The step's report can come while the restore that read its row is still applying: the restore
// reads the transcript, then reads the response bodies again before it draws them. A step named
// in that window is superseded once the restore has drawn the copy.
test("a step reported while a restore of its row is applying keeps the step once the restore has applied", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  const hold = holdRestoreBodies(path)
  try {
    await appendFile(path, responseLine("answer-row", "ready", 5_100, "An answer."))
    await live.control(SESSION, watchRequest)
    await waitFor(async () => hold.held() === 1, "the restore's read of the response bodies")
    live.mod.push(
      stepAt("turn", "A draft.", 5_000, false),
      responseRow("answer-row", "An answer."),
      stepAt("turn", "An answer.", 5_000, true),
    )
    await waitFor(
      async () => (await identityPlaces(identities, ["answer-row"])).length === 1,
      "the row's identity",
    )
    hold.release()
    // The replay is answered once the restore the watch began has applied, which supersedes the
    // copy for the step noted while it was applying.
    expectTheStepOnce((await replayOf(live, "_INBOX.applied")).frames, [
      { at: 1_000, id: "e:ready" },
      { at: 5_000, id: "a:turn:0" },
    ])
  } finally {
    hold.restore()
    found()
    live.runner.stop()
    live.mod.close()
  }
})

// Set-up: one more step row than the bound is noted before any restore, then one more than the
// bound while a held restore applies. Why only the rows noted while it applies are kept:
// `RestoreAttempt.notedSteps` in agent-stream-runner.ts.
test("a step noted while a restore applies is warned of when the bound drops it, and steps noted before the restore are not kept", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  const hold = holdRestoreBodies(path)
  try {
    live.mod.push(
      stepAt("turn", "A draft.", 5_000, false),
      ...stepRows("before", AGENT_STREAM_SEEN_ROWS_MAX + 1),
    )
    await identityNoted(identities, `before-${AGENT_STREAM_SEEN_ROWS_MAX}`)
    expect(live.warnings).toEqual([])
    await live.control(SESSION, watchRequest)
    await waitFor(async () => hold.held() === 1, "the restore's read of the response bodies")
    live.mod.push(...stepRows("during", AGENT_STREAM_SEEN_ROWS_MAX + 1))
    await identityNoted(identities, `during-${AGENT_STREAM_SEEN_ROWS_MAX}`)
    expect(live.warnings).toEqual([droppedNoteWarning("during-0")])
  } finally {
    hold.restore()
    found()
    live.runner.stop()
    live.mod.close()
  }
})

// Set-up: a held restore notes 10 step rows; a swap of the connection gives that restore up; a
// watch on the new connection begins another restore, held the same way, which notes one more step
// row than the bound. Why the second restore keeps none of the first one's notes:
// `RestoreAttempt.notedSteps` in agent-stream-runner.ts.
test("a restore begun after one that was given up starts with none of its notes", async () => {
  const { configDir, identities, path } = await readyTranscript()
  const { found, live } = liveWithHeldDiscovery(configDir)
  const hold = holdRestoreBodies(path)
  try {
    live.mod.push(stepAt("turn", "A draft.", 5_000, false))
    await live.control(SESSION, watchRequest)
    await waitFor(async () => hold.held() === 1, "the first restore's read of the response bodies")
    live.mod.push(...stepRows("given-up", 10))
    await identityNoted(identities, "given-up-9")
    const swapped = new FakeNats()
    live.runner.useConnection(swapped)
    await settle()
    swapped.emit(agentStreamControlSubject(SESSION), JSON.stringify(watchRequest))
    await waitFor(async () => hold.held() === 2, "the second restore's read of the response bodies")
    live.mod.push(...stepRows("second", AGENT_STREAM_SEEN_ROWS_MAX + 1))
    await identityNoted(identities, `second-${AGENT_STREAM_SEEN_ROWS_MAX}`)
    expect(live.warnings).toEqual([droppedNoteWarning("second-0")])
  } finally {
    hold.restore()
    found()
    live.runner.stop()
    live.mod.close()
  }
})

/** Each row's id and place the frames hold, a tool result's by its call, in the frames' order. */
function rowPlaces(frames: readonly AgentStreamFrame[]): { at: number; id: string }[] {
  return frames.flatMap((frame) => {
    if (frame.kind === "message") return [{ at: frame.message.at, id: frame.message.id }]
    if (frame.kind === "tool-result") {
      return [{ at: frame.result.at, id: `t:${frame.result.toolCallId}` }]
    }
    return []
  })
}

// One row Claude Code writes can carry two tool results. Both stand at the row's one place, live,
// in a restart's replay and in its earlier page, and the next row stands a millisecond after it.
test("a row with two tool results keeps one place for both and for the next row, live and after a restart's replay and page", async () => {
  const { identities, options, path } = await followedSession()
  const results = [
    { content: "The first output.", tool_use_id: "call-1", type: "tool_result" },
    { content: "The second output.", tool_use_id: "call-2", type: "tool_result" },
  ]
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_001, id: "t:call-1" },
    { at: 1_001, id: "t:call-2" },
    { at: 1_002, id: "e:after" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push({
      at: 60_000,
      door: "tool-result",
      kind: "append",
      message: { content: results, role: "user", type: "user" },
      origin: { kind: "tool" },
      uuid: "results",
    })
    await appendFile(
      path,
      journalLine(SESSION, "results", 1_000, {
        message: { content: results, role: "user" },
        parentUuid: "ready",
        type: "user",
      }) + contextLine("after", "results", 1_000),
    )
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the next row")
    expect(rowPlaces(live.frames(SESSION))).toEqual(expected)
    await waitFor(
      async () => (await readFile(identities, "utf8").catch(() => "")).includes('"place":1001'),
      "the results row's place to reach disk",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  await expectDrawnAfterRestart(path, options, expected, "after")
})

/** Every frame `frames` holds of the result of the call `toolCallId`, in the order they went out. */
function resultFrames(frames: readonly AgentStreamFrame[], toolCallId: string) {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === toolCallId ? [frame.result] : [],
  )
}

/** A `Bash` call Claude Code ran in the background as the task `task`, after the row `parent`: the
 *  mod's report of its result's row, and the transcript's rows of the call and of that result. */
function backgroundCommand(call: string, task: string, parent: string) {
  const launched = [
    {
      content: `Command running in background with ID: ${task}.`,
      tool_use_id: call,
      type: "tool_result",
    },
  ]
  const report: Extract<ModEvent, { kind: "append" }> = {
    at: 60_000,
    door: "tool-result",
    kind: "append",
    message: { content: launched, role: "user", type: "user" },
    origin: { kind: "tool", tool: "Bash" },
    uuid: `${call}-launched`,
  }
  const lines =
    journalLine(SESSION, `${call}-call`, 1_000, {
      message: {
        content: [
          {
            id: call,
            input: { command: "make all", run_in_background: true },
            name: "Bash",
            type: "tool_use",
          },
        ],
        id: `msg_${call}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      parentUuid: parent,
      type: "assistant",
    }) +
    journalLine(SESSION, `${call}-launched`, 1_000, {
      message: { content: launched, role: "user" },
      parentUuid: `${call}-call`,
      toolUseResult: { backgroundTaskId: task, interrupted: false, stderr: "", stdout: "" },
      type: "user",
    })
  return { lines, report }
}

// A command Claude Code runs in the background answers at once with its task's id
// (`toolUseResult.backgroundTaskId`), and the command runs on until Claude Code's task notification
// of that task. Its result reads in progress until then, and then as the notification ends it, at
// the notification's time: live, and in a replay.
test("a command run in the background reads in progress until its task notification, then as that notification ends it", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  const call = "toolu_background"
  const { lines, report } = backgroundCommand(call, "b7", "ready")
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(report)
    await appendFile(path, lines)
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).length > 0,
      "the background command's result",
    )
    expect(resultFrames(live.frames(SESSION), call)).toEqual([
      expect.objectContaining({ status: "in_progress" }),
    ])
    expect(resultFrames(live.frames(SESSION), call)[0]?.endedAt).toBeUndefined()

    await appendFile(
      path,
      journalLine(
        SESSION,
        "notified",
        5_000,
        taskNotificationRow(taskNotificationText("b7", "task-output-path", "The build passed.")),
      ),
    )
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === "completed",
      "the result the task notification ends",
    )
    expect(resultFrames(live.frames(SESSION), call).at(-1)).toMatchObject({
      endedAt: 5_000,
      status: "completed",
    })
    expect(
      resultFrames((await replayOf(live, "_INBOX.notified")).frames, call).at(-1),
    ).toMatchObject({ endedAt: 5_000, status: "completed" })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A command Claude Code runs on in the background can outlive its result's place in the ring: a
// viewer holds that result from a page, and the notice that ends the command sends the result
// again, read alone from the transcript as the page read it, with the notice's end.
test("a background command whose result only a page holds goes out again as its task notification ends it", async () => {
  const { options, path } = await followedSession()
  const call = "toolu_background"
  const { lines } = backgroundCommand(call, "b7", "ready")
  const { historyMessages } = AGENT_STREAM_LIMITS
  const later = Array.from({ length: historyMessages }, (_, index) =>
    contextLine(
      `later-${index}`,
      index === 0 ? `${call}-launched` : `later-${index - 1}`,
      2_000 + index,
    ),
  ).join("")
  await appendFile(path, contextLine("ready", null, 1_000) + lines + later)
  const live = running(undefined, SESSION, options)
  try {
    await live.control(SESSION, watchRequest)
    const tail = await replayOf(live, "_INBOX.tail")
    expect(resultFrames(tail.frames, call)).toEqual([])
    const [paged] = resultFrames((await pageOf(live, tail.earlier, "_INBOX.page")).frames, call)
    if (paged === undefined) throw new Error("Expected the command's result on the page")
    expect(paged.status).toBe("in_progress")
    await appendFile(
      path,
      journalLine(SESSION, "notified", 5_000, {
        ...taskNotificationRow(taskNotificationText("b7", "task-output-path", "The build passed.")),
        parentUuid: `later-${historyMessages - 1}`,
      }),
    )
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === "completed",
      "the result the notification ends, sent again",
    )
    expect(resultFrames(live.frames(SESSION), call).at(-1)).toEqual({
      ...paged,
      endedAt: 5_000,
      status: "completed",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The session's process can end while a command runs in the background, which no notification then
// ends: its result reads incomplete.
test("a command still running in the background when the session's events end reads incomplete", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  const call = "toolu_background_cut"
  const { lines, report } = backgroundCommand(call, "b8", "ready")
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(report)
    await appendFile(path, lines)
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === "in_progress",
      "the background command's result",
    )
    live.mod.close()
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === "incomplete",
      "the result once the session's events end",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** The row of a foreground `Bash` call of the session's main chain, stamped `at`, after the row
 *  `parent`, as Claude Code writes the response that holds it, which stopped for `stopReason`. */
function bashCallLine(
  call: string,
  parent: string | null,
  at: number,
  stopReason = "tool_use",
): string {
  return journalLine(SESSION, `${call}-call`, at, {
    message: {
      content: [{ id: call, input: { command: "make all" }, name: "Bash", type: "tool_use" }],
      id: `msg_${call}`,
      model: "claude-haiku-4-5",
      role: "assistant",
      stop_reason: stopReason,
    },
    parentUuid: parent,
    type: "assistant",
  })
}

/**
 * The status a later process draws the call `call` of the transcript at `path` with, once it took
 * the session up, `processStarted` its own start where given: its replay after its follower read
 * a row written after the take-up, so every row before it is read.
 */
async function takenUpCallStatus(
  path: string,
  options: {
    readonly now: () => number
    readonly transcript: { readonly configDir: string; readonly sessionId: string }
  },
  call: string,
  processStarted?: number,
) {
  const live = running(undefined, SESSION, {
    ...options,
    transcript: {
      ...options.transcript,
      ...(processStarted === undefined ? {} : { processStarted }),
    },
  })
  try {
    await watchRestored(live)
    await appendFile(path, contextLine("read-through", null, 80_000))
    await waitFor(
      async () =>
        conversation(live.frames(SESSION)).some((message) => message.id === "e:read-through"),
      "the row written after the take-up",
    )
    return toolCalls((await replayOf(live, "_INBOX.taken-up")).frames).get(call)?.status
  } finally {
    live.runner.stop()
    live.mod.close()
  }
}

// A Legion worker's session has no prompt of a person's, so no prompt ends its turns: Claude
// Code's own record does, the row it writes where a stop interrupts the turn, a response whose stop
// reason ends it, or the message it writes in place of a response it refused. A later process
// draws a call before such a row that has no result as incomplete.
test.each([
  [
    "the row a stop that interrupts a call writes",
    {
      message: {
        content: [{ text: "[Request interrupted by user for tool use]", type: "text" }],
        role: "user",
      },
      type: "user",
    },
  ],
  [
    "the row a stop that interrupts the turn writes",
    {
      message: { content: [{ text: "[Request interrupted by user]", type: "text" }], role: "user" },
      type: "user",
    },
  ],
  [
    "a response that ends the turn",
    {
      message: {
        content: [{ text: "Done.", type: "text" }],
        id: "msg_done",
        model: "claude-haiku-4-5",
        role: "assistant",
        stop_reason: "end_turn",
      },
      type: "assistant",
    },
  ],
  [
    "the message Claude Code writes for a refused response",
    {
      isApiErrorMessage: true,
      message: {
        content: [{ text: "API Error: refused", type: "text" }],
        id: "msg_refused",
        model: "<synthetic>",
        role: "assistant",
        stop_reason: "refusal",
      },
      type: "assistant",
    },
  ],
] as const)(
  "a session with no prompt of a person's, taken up after %s, draws a Bash call before it that has no result incomplete",
  async (_record, row) => {
    const { options, path } = await followedSession()
    const call = "toolu_cut"
    await writeFile(
      path,
      bashCallLine(call, null, 1_000) +
        journalLine(SESSION, "turn-ended", 2_000, { ...row, parentUuid: `${call}-call` }),
    )
    expect(await takenUpCallStatus(path, options, call)).toBe("incomplete")
  },
)

// A Claude Code process killed while a call runs writes no row of the call's end: the process that
// takes the session up started after every row of the earlier one, whose end ends the turn it ran.
test("a session taken up after its process was killed during a Bash call, with no turn running, draws the call incomplete at the earlier process's end", async () => {
  const { options, path } = await followedSession()
  const call = "toolu_killed"
  await writeFile(path, bashCallLine(call, null, 1_000))
  expect(await takenUpCallStatus(path, options, call, 1_500)).toBe("incomplete")
})

// Claude Code runs the calls a response holds whatever stopped it, so a response cut at its token
// limit runs the call it holds, and the turn goes on.
test("a Bash call held by a response cut at its token limit stays in progress", async () => {
  const { options, path } = await followedSession()
  const call = "toolu_cut_short"
  await writeFile(path, bashCallLine(call, null, 1_000, "max_tokens"))
  expect(await takenUpCallStatus(path, options, call)).toBe("in_progress")
})

// A task notification, or any other row a delivery puts in, can come while a call runs, before its
// result: it ends no turn, so the call it follows stays in progress.
test("a task notification and a delivery's row written while a Bash call runs leave the call in progress", async () => {
  const { options, path } = await followedSession()
  const call = "toolu_running"
  await writeFile(
    path,
    bashCallLine(call, null, 1_000) +
      journalLine(SESSION, "notified", 2_000, {
        ...taskNotificationRow(taskNotificationText("b9", "task-output-path", "The build passed.")),
        parentUuid: `${call}-call`,
      }) +
      journalLine(SESSION, "delivered", 3_000, {
        message: { content: "A message delivered while the command runs.", role: "user" },
        parentUuid: "notified",
        type: "user",
      }),
  )
  expect(await takenUpCallStatus(path, options, call)).toBe("in_progress")
})

// A prompt a person types, or one the bridge puts in, whose whole text is the words of Claude Code's
// interrupt row, carries the source Claude Code took it from, which its own interrupt row never
// does: it ends no turn.
test.each(["typed", "sdk"])(
  "a prompt with the source %s whose whole text is the interrupt row's words, written while a Bash call runs, leaves the call in progress",
  async (promptSource) => {
    const { options, path } = await followedSession()
    const call = "toolu_still_running"
    await writeFile(
      path,
      bashCallLine(call, null, 1_000) +
        journalLine(SESSION, "typed-marker", 2_000, {
          message: { content: "[Request interrupted by user]", role: "user" },
          parentUuid: `${call}-call`,
          promptSource,
          type: "user",
        }),
    )
    expect(await takenUpCallStatus(path, options, call)).toBe("in_progress")
  },
)

// The runner sends the turn idle when the mod's link connects again, since it knows no turn then;
// that is no record of a turn's end, and a call that runs across it stays in progress, until a
// record Claude Code writes where the turn ends, here a response that ends it.
test("a Bash call running across a reconnect of the mod's link stays in progress, and reads incomplete only from a record that ends its turn", async () => {
  const { options, path } = await followedSession()
  const call = "toolu_across_reconnect"
  await writeFile(path, bashCallLine(call, null, 1_000))
  const live = running(undefined, SESSION, options)
  const status = async (reply: string) =>
    toolCalls((await replayOf(live, reply)).frames).get(call)?.status
  try {
    live.mod.push({ kind: "turn-start", turnId: "across" })
    await watchRestored(live)
    expect(await status("_INBOX.running")).toBe("in_progress")
    expect(live.frames(SESSION).filter(isAgentStreamTurnFrame).at(-1)?.running).toBe(true)

    live.mod.setConnected(false)
    live.mod.setConnected(true)
    await settle()
    expect(live.frames(SESSION).filter(isAgentStreamTurnFrame).at(-1)?.running).toBe(false)
    expect(await status("_INBOX.reconnected")).toBe("in_progress")

    await appendFile(
      path,
      journalLine(SESSION, "turn-ended", 2_000, {
        message: {
          content: [{ text: "Done.", type: "text" }],
          id: "msg_done",
          model: "claude-haiku-4-5",
          role: "assistant",
          stop_reason: "end_turn",
        },
        parentUuid: `${call}-call`,
        type: "assistant",
      }),
    )
    await waitFor(
      async () => toolCalls(live.frames(SESSION)).get(call)?.status === "incomplete",
      "the call once a record ends its turn",
    )
    expect(await status("_INBOX.ended")).toBe("incomplete")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** A `Monitor` call Claude Code answered at once with its watch's task `task`, after the row
 *  `parent`: the mod's report of its result's row, and the transcript's rows of the call and of that
 *  result, whose record names the task (`MonitorOutput.taskId`). */
function monitorCall(call: string, task: string, parent: string) {
  const started = [
    {
      content: `Monitor started (task ${task}, expires in 30m unless the source ends first).`,
      tool_use_id: call,
      type: "tool_result",
    },
  ]
  const report: Extract<ModEvent, { kind: "append" }> = {
    at: 60_000,
    door: "tool-result",
    kind: "append",
    message: { content: started, role: "user", type: "user" },
    origin: { kind: "tool", tool: "Monitor" },
    uuid: `${call}-started`,
  }
  const lines =
    journalLine(SESSION, `${call}-call`, 1_000, {
      message: {
        content: [
          {
            id: call,
            input: { command: "make watch", description: "Watch the build", timeout_ms: 1_800_000 },
            name: "Monitor",
            type: "tool_use",
          },
        ],
        id: `msg_${call}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      parentUuid: parent,
      type: "assistant",
    }) +
    journalLine(SESSION, `${call}-started`, 1_000, {
      message: { content: started, role: "user" },
      parentUuid: `${call}-call`,
      toolUseResult: { persistent: false, taskId: task, timeoutMs: 1_800_000 },
      type: "user",
    })
  return { lines, report }
}

/** The row of a notice of the watch `task` Claude Code hands the model, with no status: `event`
 *  is what the watch reported, or Claude Code's own words where it ended the watch. */
function watchNotice(task: string, event: string): Record<string, unknown> {
  return taskNotificationRow(
    [
      "<task-notification>",
      `<task-id>${task}</task-id>`,
      '<summary>Monitor event: "Watch the build"</summary>',
      `<event>${event}</event>`,
      "</task-notification>",
    ].join("\n"),
  )
}

// A `Monitor` call answers at once with its watch's task (`toolUseResult.taskId`), and the watch
// runs on: an event it reports is no end, and Claude Code's notice at the watch's deadline, which
// holds no status, ends it. Its result reads in progress until then, and then completed at that
// notice's time.
test("a Monitor's watch reads in progress through the events it reports until the notice at its deadline ends it", async () => {
  const { options, path } = await followedSession()
  const live = running(undefined, SESSION, options)
  const call = "toolu_watch"
  const { lines, report } = monitorCall(call, "bw1", "ready")
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(report)
    await appendFile(path, lines)
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).length > 0,
      "the watch's result",
    )
    expect(resultFrames(live.frames(SESSION), call)).toEqual([
      expect.objectContaining({ status: "in_progress" }),
    ])

    await appendFile(
      path,
      journalLine(SESSION, "reported", 3_000, watchNotice("bw1", "step 1 passed")),
    )
    await waitFor(
      async () =>
        live
          .frames(SESSION)
          .some((frame) => frame.kind === "message" && frame.message.id === "e:reported"),
      "the watch's event",
    )
    await appendFile(
      path,
      journalLine(
        SESSION,
        "expired",
        5_000,
        watchNotice(
          "bw1",
          "[Monitor expired after 30m with 1 event delivered. Re-arm it if you still need the watch.]",
        ),
      ),
    )
    await waitFor(
      async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === "completed",
      "the result the watch's deadline ends",
    )
    expect(
      resultFrames(live.frames(SESSION), call).map(({ endedAt, status }) => [status, endedAt]),
    ).toEqual([
      ["in_progress", undefined],
      ["completed", 5_000],
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// Claude Code 2.1.310 ends a watch itself with two more notices that hold no status: `[Monitor
// timed out — re-arm if needed.]` at the watch's deadline, and `[Monitor stopped]` where it kills
// the watch. Each ends the watch's result at the notice's time, completed or failed.
test.each([
  ["[Monitor timed out \u2014 re-arm if needed.]", "completed"],
  ["[Monitor stopped]", "failed"],
] as const)(
  "a Monitor's watch reads in progress until Claude Code's notice %s ends it as %s",
  async (event, status) => {
    const { options, path } = await followedSession()
    const live = running(undefined, SESSION, options)
    const call = "toolu_watch_end"
    const { lines, report } = monitorCall(call, "bw2", "ready")
    try {
      await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
      live.mod.push(report)
      await appendFile(path, lines)
      await waitFor(
        async () => resultFrames(live.frames(SESSION), call).length > 0,
        "the watch's result",
      )
      await appendFile(path, journalLine(SESSION, "ended", 5_000, watchNotice("bw2", event)))
      await waitFor(
        async () => resultFrames(live.frames(SESSION), call).at(-1)?.status === status,
        "the result Claude Code's notice ends",
      )
      expect(
        resultFrames(live.frames(SESSION), call).map(({ endedAt, status }) => [status, endedAt]),
      ).toEqual([
        ["in_progress", undefined],
        [status, 5_000],
      ])
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)
