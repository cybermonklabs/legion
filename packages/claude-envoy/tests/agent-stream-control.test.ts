import { afterEach, describe, expect, jest, onTestFinished, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_HISTORY_PROBE,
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
  type TranscriptSources,
  UNKNOWN_TRANSCRIPT_SOURCES,
} from "@legion/contracts"
import { gapNoticeText } from "@legion/envoy-client/consumer-delivery"
import { envoyNoticeText, failureNoticeFields } from "@legion/envoy-client/delivery-ledger"
import { inboundUnavailableNoticeText } from "@legion/envoy-client/inbound-outage"
import { handledAttemptKey } from "@legion/pi-shared/dispatch-user-turn"
import { useRowGuard } from "@legion/test-fixtures/deadline"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { errors } from "@nats-io/nats-core"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { startAgentStream } from "../src/agent-stream-runner"
import { sessionAdmission } from "../src/channel-connection"
import {
  AGENT_STREAM_HELD_ROW_MS,
  AGENT_STREAM_SEEN_ROWS_MAX,
  ClaudePlacement,
} from "../src/claude-placement"
import { type ClaudeStop, type ClaudeStopOutcome, createClaudeStop } from "../src/claude-stop"
import { readClaudeTranscriptEvent, SLOTS_PER_MS } from "../src/claude-transcript-events"
import { createChannelDelivery } from "../src/envoy-channel-server"
import { waitForTranscript } from "../src/legion-claim"
import { type BridgeTurn, trackPaneCards } from "../src/legion-inbox"
import { startModLink } from "../src/mod-link"
import { modSession } from "../src/mod-session"
import { SessionIdentity, writeSessionHandoff } from "../src/session-identity"
import { createUserTurnRouter } from "../src/user-turn-router"
import { userTurnState } from "../src/user-turn-state"
import {
  CLEARED,
  conversationFrames,
  historyRequest,
  prompt,
  type Running,
  replayRequest,
  running,
  SESSION,
  settle,
  watchRequest,
} from "./agent-stream-harness"
import {
  FakeNats,
  heldNotifier,
  openDelivery,
  useScratchState,
  waitFor,
} from "./channel-session-harness"
import { ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "./dispatch-frames"
import { NO_TRANSCRIPT } from "./no-transcript"
import { A_SECOND_MS, heldClock, STARTED_SESSION, startMod } from "./started-mod"

const transcriptState = useScratchState()
const temp = temporaryDirectories("claude-live-control-")
const TURN = "bridge-turn"
const WITHDRAWN = "33000000-0000-4000-8000-000000000001"

afterEach(() => {
  jest.useRealTimers()
}, 150_000)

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

function paneDeliveries(routing?: Parameters<typeof createChannelDelivery>[0]["routing"]) {
  const { notifier, pending, written } = heldNotifier()
  const paneCards = trackPaneCards(notifier, SESSION)
  const delivery = createChannelDelivery({
    identity: new SessionIdentity(SESSION, "/tmp"),
    notifier: paneCards,
    reply: async () => {},
    ...(routing === undefined ? {} : { routing }),
    stderr: () => {},
  })
  async function writeCard<T>(write: () => Promise<T>) {
    const index = written.length
    const accepted = write()
    await settle()
    await waitFor(async () => written.length > index, "the inbox to receive the card")
    const input = written[index]
    const ack = pending[index]
    if (input?.blocks === undefined || ack === undefined) {
      throw new Error("The inbox did not receive the card's blocks")
    }
    const { blocks } = input
    expect(blocks).toHaveLength(2)
    expect(blocks.map((block) => block["text"]).join("\n")).toBe(input.content)
    return { ack, accepted, blocks, text: input.content }
  }

  return {
    paneCards,
    send(eventId: string, words: string) {
      const subject = `notifications.agent.${SESSION}`
      return writeCard(() =>
        delivery.enqueue(
          {
            subject,
            raw: JSON.stringify({
              event_id: eventId,
              issued_at: 1_760_000_000_000,
              payload_summary: words,
              source: "agent",
              source_session: "sample-sender",
              topic: subject,
            }),
          },
          openDelivery,
        ),
      )
    },
    frame(raw: string, subject = `notifications.agent.${SESSION}`) {
      return writeCard(() => delivery.enqueue({ subject, raw }, openDelivery))
    },
    notice(content: string) {
      return writeCard(() => delivery.notice(content, SESSION))
    },
    status(content: string) {
      return writeCard(() => delivery.status(content))
    },
  }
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

test("pane Envoy card echoes become one native event before or after ACK", async () => {
  const { paneCards, send } = paneDeliveries()
  const live = running(undefined, SESSION, {
    isPane: true,
    paneCards,
    tagFor: (row) => {
      if (row === "person") return "dispatch-person-message"
      return row === "dispatch-match" ? "dispatch-message" : undefined
    },
  })
  try {
    await live.control(SESSION, watchRequest)
    const firstWords = "Keep the words as sent.\nEven the second line."
    const first = await send("envoy-early", firstWords)
    expect(first.text).toContain("reply_with:")
    const early = panePrompt("early-native", 1_001, first.blocks)
    live.mod.push(
      panePrompt("person", 998, [{ text: first.text, type: "text" }]),
      panePrompt("other", 999, [
        { text: "envoy:\n  from: other-sender", type: "text" },
        { text: "  message: Different words.", type: "text" },
      ]),
      early,
      early,
    )
    await settle()
    const shown = () => conversation(live.frames(SESSION))
    expect(shown().map(({ id }) => id)).toEqual(["u:person", "u:other", "e:early-native"])
    expect(shown()[0]?.parts).toEqual([{ text: first.text, type: "text" }])
    expect(shown()[0]?.dispatchMessageId).toBe("dispatch-person-message")
    first.ack.resolve()
    expect(await first.accepted).toBe(true)

    const lateWords = "These words came through the queue."
    const late = await send("envoy-late", lateWords)
    late.ack.resolve()
    expect(await late.accepted).toBe(true)
    const lateRow = panePrompt("late-native", 1_002, late.blocks)
    live.mod.push(lateRow, lateRow)
    await settle()

    const tagged = await send("envoy-tagged", "A card the router tagged.")
    live.mod.push(panePrompt("dispatch-match", 1_003, tagged.blocks))
    tagged.ack.resolve()
    expect(await tagged.accepted).toBe(true)
    await settle()

    const messages = shown()
    expect(messages.map(({ id }) => id)).toEqual([
      "u:person",
      "u:other",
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
  }
})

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
    ...NO_TRANSCRIPT,
    tell: () => undefined,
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
  const { frame, paneCards } = paneDeliveries(() => ({ router, state }))
  const live = running(undefined, SESSION, {
    isPane: true,
    observe: (event) => router.observe(event),
    paneCards,
    tagFor: (row) => state.messageOf(row),
  })
  try {
    await live.control(SESSION, watchRequest)
    const card = await frame(personSendFrame({ ...send, session: SESSION }))
    card.ack.resolve()
    expect(await card.accepted).toBe(true)
    const issue = await frame(
      issueMessageFrame({
        body: send.body,
        eventId: "envoy-issue",
        messageId: "77777777-7777-4777-8777-777777777777",
      }),
      ISSUE_MESSAGE_TOPIC,
    )
    issue.ack.resolve()
    expect(await issue.accepted).toBe(true)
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
          { text: "Envoy message from alice:", type: "text" },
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
        "u:copy-native",
        undefined,
        card.blocks.map((block) => ({ text: String(block["text"]), type: "text" as const })),
      ],
    ])
    expect(messages[0]?.sender).toBe("alice")
    expect(warned).toEqual([
      `a frame names the Dispatch attempt 1 of message ${send.messageId}, which this session has already delivered; it arrives as a card`,
    ])
    await live.control(SESSION, replayRequest, "_INBOX.pane-send-card")
    expect(conversation(live.answered("_INBOX.pane-send-card")?.frames ?? [])).toEqual(messages)
  } finally {
    live.runner.stop()
    live.mod.close()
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
    const { paneCards, notice } = paneDeliveries()
    const live = running(undefined, SESSION, { isPane: true, paneCards })
    try {
      await live.control(SESSION, watchRequest)
      const written = await notice(text)
      expect(written.text).toBe(text)
      written.ack.resolve()
      await written.accepted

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
    }
  },
  150_000,
)

test("a pane Envoy status line becomes one native event, as a notice does", async () => {
  const text = inboundUnavailableNoticeText({ kind: "refused", why: "Authorization Violation" })
  const { paneCards, status } = paneDeliveries()
  const live = running(undefined, SESSION, { isPane: true, paneCards })
  try {
    await live.control(SESSION, watchRequest)
    const written = await status(text)
    expect(written.text).toBe(text)
    written.ack.resolve()
    await written.accepted

    const row = panePrompt("status-native", 1_001, written.blocks)
    live.mod.push(row, row)
    await settle()

    expect(conversation(live.frames(SESSION))).toEqual([
      expect.objectContaining({
        at: 1_001,
        id: "e:status-native",
        parts: [
          { text: "Envoy message:", type: "text" },
          { text, type: "text" },
        ],
      }),
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("pane Envoy card expectations cannot survive handover or refusal", async () => {
  const { paneCards, send } = paneDeliveries()
  const live = running(undefined, SESSION, { followsSessionId: false, isPane: true, paneCards })
  try {
    await live.control(SESSION, watchRequest)
    const previous = await send("envoy-previous", "The first session's acknowledged delivery.")
    previous.ack.resolve()
    expect(await previous.accepted).toBe(true)
    const pending = await send("envoy-pending", "The first session's delivery still waiting.")

    live.mod.moveSession(CLEARED)
    await settle()
    pending.ack.resolve()
    expect(await pending.accepted).toBe(true)

    const refused = await send("envoy-refused", "The bridge never took these words.")
    refused.ack.reject(new Error("not taken"))
    await expect(refused.accepted).rejects.toThrow("not taken")
    live.mod.push(
      panePrompt("old-ack", 1_000, previous.blocks),
      panePrompt("old-pending", 1_001, pending.blocks),
      panePrompt("refused", 1_002, refused.blocks),
    )
    await settle()

    const fresh = await send("envoy-fresh", "The new session's own delivery.")
    live.mod.push(panePrompt("new-native", 1_003, fresh.blocks))
    fresh.ack.resolve()
    expect(await fresh.accepted).toBe(true)
    await settle()

    const expected = ["u:old-ack", "u:old-pending", "u:refused", "e:new-native"]
    expect(conversation(live.frames(SESSION)).map(({ id }) => id)).toEqual(expected)
    await live.control(SESSION, replayRequest, "_INBOX.pane-handover")
    expect(
      conversation(live.answered("_INBOX.pane-handover")?.frames ?? []).map(({ id }) => id),
    ).toEqual(expected)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("Claude transcript rows follow host time and task UUIDs on live and replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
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

function taskNotificationRow(content: string): Record<string, unknown> {
  return {
    message: { content, role: "user" },
    origin: { kind: "task-notification" },
    promptSource: "system",
    turnOrigin: "task_notification",
    type: "user",
  }
}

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
] as const)(
  "a task notification shows the words of %s",
  (_label, content, summary) => {
    expect(readClaudeTranscriptEvent(taskNotificationRow(content), "task", 1_000)).toEqual({
      content: summary,
      eventKind: "notice",
      id: "task",
      origin: "Claude Code task notification",
      role: "event",
      timestamp: 1_000,
    })
  },
  150_000,
)

const wordlessTask = {
  eventKind: "notice",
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
  ["an empty summary", "<task-notification>\n<summary></summary>\n</task-notification>"],
  [
    "a summary of only spaces",
    "<task-notification>\n<summary> \t\n  </summary>\n</task-notification>",
  ],
] as const)(
  "a task notification that holds %s shows no words",
  (_label, content) => {
    expect(readClaudeTranscriptEvent(taskNotificationRow(content), "task", 1_000)).toEqual(
      wordlessTask,
    )
  },
  150_000,
)

// If this test fails because it is brittle, delete it.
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
  150_000,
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
    const compactions = replay.filter((message) => message.id === "e:compact")
    expect(compactions.map((message) => message.at)).toEqual([1_013])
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
    expect(replay.map((message): string | null => message.eventKind ?? null)).toEqual([
      ...Array.from({ length: 13 }, () => "notice"),
      "compaction",
      "notice",
      null,
    ])
    const wire = JSON.stringify(live.frames(SESSION))
    for (const text of Object.values(excluded)) expect(wire).not.toContain(text)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a Claude Code teammate's message shows live under the teammate's name with its words, as a card, and the same after a replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 1_001,
    transcript: { configDir, sessionId: SESSION },
  })
  const shown = [
    { text: "Claude Code teammate researcher:", type: "text" as const },
    { text: "The survey is done.", type: "text" as const },
  ]
  const drawn = (frames: readonly AgentStreamFrame[]) =>
    conversation(frames).findLast((message) => message.id === "e:mailbox")
  try {
    live.mod.push({
      at: 1_000,
      door: "delivery",
      kind: "append",
      message: {
        content: [
          {
            text: '<teammate-message teammate_id="researcher">The survey is done.',
            type: "text",
          },
        ],
        name: "teammate_mailbox",
        type: "attachment",
      },
      origin: { kind: "engine" },
      uuid: "mailbox",
    })
    await watchThenWrite(
      live,
      path,
      journalLine(SESSION, "mailbox", 1_000, {
        attachment: {
          messages: [{ from: "researcher", text: "The survey is done." }],
          type: "teammate_mailbox",
        },
        type: "attachment",
      }),
      "e:mailbox",
    )
    await waitFor(
      async () => JSON.stringify(drawn(live.frames(SESSION))?.parts) === JSON.stringify(shown),
      "the teammate's name and words",
    )
    expect(drawn(live.frames(SESSION))).not.toHaveProperty("eventKind")
    await live.control(SESSION, replayRequest, "_INBOX.teammate")
    await waitFor(async () => live.answered("_INBOX.teammate") !== undefined, "the replay")
    const replayed = drawn(live.answered("_INBOX.teammate")?.frames ?? [])
    expect(replayed?.parts).toEqual(shown)
    expect(replayed).not.toHaveProperty("eventKind")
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

const PRIVATE_WORDS = "private-mod-delivery-sentinel"

interface Delivery {
  readonly report: Extract<ModEvent, { kind: "append" }>
  readonly line: string
  readonly shown: readonly unknown[]
}

function taskNotification(id: string, after = ""): string {
  return [
    "<task-notification>",
    `<task-id>${id}</task-id>`,
    `<output-file>${PRIVATE_WORDS}</output-file>`,
    "<status>completed</status>",
    `<summary>The summary of ${id}.</summary>`,
    `</task-notification>${after}`,
  ].join("\n")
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
    const text = taskNotification(id, `\nLast output:\n${PRIVATE_WORDS}`)
    return {
      report: { ...prompt(id, text), at, door: "delivery", origin: { kind: "engine" } },
      line: journalLine(SESSION, id, at, {
        message: { content: text, role: "user" },
        origin: { kind: "task-notification" },
        promptSource: "system",
        turnOrigin: "task_notification",
        type: "user",
      }),
      shown: [`e:${id}`, "Claude Code task notification:", `The summary of ${id}.`],
    }
  },
  "a queued task notification": (id, at) => {
    const text = [
      "<system-reminder>",
      "[SYSTEM NOTIFICATION - NOT USER INPUT]",
      "This is an automated background-task event, NOT a message from the user.",
      "",
      taskNotification(id),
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

function lastShown(frames: readonly AgentStreamFrame[], id: string): unknown[] | undefined {
  const message = conversation(frames).findLast((row) => row.id === id)
  return message === undefined
    ? undefined
    : [message.id, ...message.parts.map((part) => part.type === "text" && part.text)]
}

for (const [kind, delivery] of Object.entries(DELIVERIES)) {
  describe(`${kind} reported before its row is written`, () => {
    // If this test fails because it is brittle, delete it.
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

    // If this test fails because it is brittle, delete it.
    test("shows only what the transcript shows of it when Claude Code writes a row reported after it first", async () => {
      const configDir = await transcriptState()
      const path = transcriptPath(configDir, SESSION)
      await mkdir(dirname(path), { recursive: true })
      await writeFile(path, "")
      const live = running(undefined, SESSION, {
        now: () => 90_000,
        transcript: { configDir, sessionId: SESSION },
      })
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

    test("goes out without the mod's words when more rows wait than the bound", async () => {
      const configDir = await transcriptState()
      const path = transcriptPath(configDir, SESSION)
      await mkdir(dirname(path), { recursive: true })
      await writeFile(path, "")
      const live = running(undefined, SESSION, {
        now: () => 90_000,
        transcript: { configDir, sessionId: SESSION },
      })
      const oldest = delivery("oldest", 1_001)
      try {
        await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
        live.mod.push(
          oldest.report,
          ...Array.from(
            { length: AGENT_STREAM_SEEN_ROWS_MAX },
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

    test("keeps the mod's words off the wire while more deliveries than the bound come and go", async () => {
      const configDir = await transcriptState()
      const path = transcriptPath(configDir, SESSION)
      await mkdir(dirname(path), { recursive: true })
      await writeFile(path, "")
      const live = running(undefined, SESSION, {
        now: () => 90_000,
        transcript: { configDir, sessionId: SESSION },
      })
      const batches = 6
      const perBatch = Math.ceil(AGENT_STREAM_SEEN_ROWS_MAX / (batches - 1))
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

    test("goes out without the mod's words when the session moves before its row is written", async () => {
      const configDir = await transcriptState()
      const path = transcriptPath(configDir, SESSION)
      await mkdir(dirname(path), { recursive: true })
      await writeFile(path, "")
      const live = running(undefined, SESSION, {
        now: () => 90_000,
        transcript: { configDir, sessionId: SESSION },
      })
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

const HELD_PROMPT_LINES = {
  "Claude Code writes its line late": {
    lines: journalLine(SESSION, "late", 1_001, {
      message: { content: "The prompt late.", role: "user" },
      parentUuid: "ready",
      type: "user",
    }),
    parent: "late",
    prompt: [1_003, 1_001],
    shown: [
      { at: 1_000, id: "e:ready" },
      { at: 1_001, id: "u:late" },
    ],
  },
  "a compaction drops its line": {
    lines:
      journalLine(SESSION, "compact", 1_200, {
        compactMetadata: { trigger: "auto" },
        parentUuid: "ready",
        subtype: "compact_boundary",
        type: "system",
      }) +
      journalLine(SESSION, "compact-summary", 1_200, {
        isCompactSummary: true,
        isVisibleInTranscriptOnly: true,
        message: { content: "The summary.", role: "user" },
        parentUuid: "compact",
        type: "user",
      }),
    parent: "compact-summary",
    prompt: [1_003],
    shown: [
      { at: 1_000, id: "e:ready" },
      { at: 1_003, id: "u:late" },
      { at: 1_200, id: "e:compact" },
    ],
  },
} as const

for (const [how, { lines, parent, prompt, shown }] of Object.entries(HELD_PROMPT_LINES)) {
  test(`a reported prompt shows after a short wait, above the reply that came meanwhile, when ${how}`, async () => {
    const configDir = await transcriptState()
    const path = transcriptPath(configDir, SESSION)
    await mkdir(dirname(path), { recursive: true })
    await writeFile(path, "")
    const live = running(undefined, SESSION, {
      now: () => 90_000,
      transcript: { configDir, sessionId: SESSION },
    })
    try {
      await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
      jest.useFakeTimers()
      try {
        live.mod.push(
          reportedPrompt("late", 1_003),
          stepAt("turn", "The answer.", 1_500, true),
          responseRow("answer-row", "The answer."),
        )
        await turnsUntil("the reply", () => placesById(live.frames(SESSION)).has("a:turn:0"))
        expect(placesById(live.frames(SESSION)).has("u:late")).toBe(false)
        jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
        await settle()
        expect(placesById(live.frames(SESSION)).get("u:late")).toEqual([1_003])
      } finally {
        jest.useRealTimers()
      }
      await appendFile(
        path,
        lines +
          responseLine("answer-row", parent, 1_500, "The answer.") +
          contextLine("after", "answer-row", 1_600),
      )
      await waitFor(
        async () => placesById(live.frames(SESSION)).has("e:after"),
        "the row after the reply",
      )
      const expected = [...shown, { at: 1_500, id: "a:turn:0" }, { at: 1_600, id: "e:after" }]
      const places = placesById(live.frames(SESSION))
      expect(places.get("u:late")).toEqual([...prompt])
      expect(expected.map(({ id }) => places.get(id)?.at(-1))).toEqual(expected.map(({ at }) => at))
      expect(idsAndPlaces((await replayOf(live, "_INBOX.after")).frames)).toEqual(expected)
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  })
}

type HeldOrderStep =
  | { readonly kind: "report"; readonly event: ModEvent; readonly name: string }
  | {
      readonly kind: "line"
      readonly lines: string
      readonly name: string
      readonly placed: string
    }
  | { readonly kind: "wait" }

interface HeldOrder {
  readonly prompts: readonly {
    readonly line: "after its report" | "before its report" | "never"
    readonly uuid: string
  }[]
  readonly steps: readonly HeldOrderStep[]
}

function seededDraw(seed: number): (count: number) => number {
  let state = seed >>> 0
  return (count) => {
    state = (state + 0x6d2b79f5) >>> 0
    let mixed = Math.imul(state ^ (state >>> 15), state | 1)
    mixed ^= mixed + Math.imul(mixed ^ (mixed >>> 7), mixed | 61)
    return ((mixed ^ (mixed >>> 14)) >>> 0) % count
  }
}

function heldOrder(seed: number): HeldOrder {
  const draw = seededDraw(seed)
  const pick = <T>(items: readonly T[]): T => items[draw(items.length)] as T
  let reportAt = 1_003
  const reports = Array.from({ length: 2 + draw(2) }, (_, index) => {
    const at = reportAt
    reportAt += pick([0, 1, 2])
    return { at, uuid: `p${index + 1}` }
  })
  const lastReport = reports.at(-1)?.at ?? reportAt
  const near = (): number => pick(reports).at + pick([-1, 0, 1])
  const answerAt = lastReport + pick([0, 1, 497])
  const dropFrom = draw(reports.length + 1)
  const dropTo = dropFrom === reports.length ? dropFrom : dropFrom + draw(reports.length - dropFrom)
  const written: {
    after: number
    at: number
    kind: "answer" | "compaction" | "context" | "prompt"
    uuid: string
  }[] = []
  let promptLineAt = 1_000
  for (const [index, { at, uuid }] of reports.entries()) {
    if (index >= dropFrom && index <= dropTo) continue
    promptLineAt = Math.max(promptLineAt, at - pick([0, 2]))
    written.push({ after: index, at: promptLineAt, kind: "prompt", uuid })
  }
  written.splice(
    dropFrom === reports.length
      ? draw(written.length + 1)
      : written.filter(({ after }) => after < dropFrom).length,
    0,
    {
      after: dropFrom === reports.length ? 0 : dropTo + 1,
      at: near(),
      kind: "compaction",
      uuid: "compact",
    },
  )
  written.push({ after: reports.length + 2, at: answerAt, kind: "answer", uuid: "answer-row" })
  for (let index = 1 + draw(2); index > 0; index -= 1) {
    written.splice(draw(written.length + 1), 0, {
      after: 0,
      at: near(),
      kind: "context",
      uuid: `x${index}`,
    })
  }
  let parent = "ready"
  const lines = written.map(({ at, kind, uuid }): HeldOrderStep => {
    const parentUuid = parent
    parent = kind === "compaction" ? "compact-summary" : uuid
    const text =
      kind === "prompt"
        ? journalLine(SESSION, uuid, at, {
            message: { content: `The prompt ${uuid}.`, role: "user" },
            parentUuid,
            type: "user",
          })
        : kind === "context"
          ? contextLine(uuid, parentUuid, at)
          : kind === "answer"
            ? responseLine(uuid, parentUuid, at, "The answer.")
            : journalLine(SESSION, uuid, at, {
                compactMetadata: { trigger: "auto" },
                parentUuid,
                subtype: "compact_boundary",
                type: "system",
              }) +
              journalLine(SESSION, "compact-summary", at, {
                isCompactSummary: true,
                isVisibleInTranscriptOnly: true,
                message: { content: "The summary.", role: "user" },
                parentUuid: uuid,
                type: "user",
              })
    return { kind: "line", lines: text, name: `${uuid}@${at}`, placed: parent }
  })
  const mod: HeldOrderStep[] = [
    ...reports.map(
      ({ at, uuid }): HeldOrderStep => ({
        event: reportedPrompt(uuid, at),
        kind: "report",
        name: `${uuid}@${at}`,
      }),
    ),
    {
      event: stepAt("turn", "The answer.", answerAt, true),
      kind: "report",
      name: `step@${answerAt}`,
    },
    { event: responseRow("answer-row", "The answer."), kind: "report", name: "reply" },
  ]
  const steps: HeldOrderStep[] = []
  let reported = 0
  let read = 0
  const readFirst = new Set<string>()
  while (reported < mod.length || read < lines.length) {
    const line = written[read]
    const lineMayCome = reported >= (line?.after ?? Number.POSITIVE_INFINITY)
    if (lineMayCome && (reported === mod.length || draw(2) === 0)) {
      if (line?.kind === "prompt" && reported === line.after) readFirst.add(line.uuid)
      const next = lines[read++]
      if (next !== undefined) steps.push(next)
    } else {
      const next = mod[reported++]
      if (next !== undefined) steps.push(next)
    }
  }
  steps.splice(draw(steps.length + 1), 0, { kind: "wait" })
  steps.push({ kind: "wait" })
  return {
    prompts: reports.map(({ uuid }) => ({
      line: readFirst.has(uuid)
        ? "before its report"
        : written.some((line) => line.uuid === uuid)
          ? "after its report"
          : "never",
      uuid,
    })),
    steps,
  }
}

function heldOrderText({ steps }: HeldOrder): string {
  return steps
    .map((step) =>
      step.kind === "wait" ? "750 ms" : step.kind === "line" ? `line ${step.name}` : step.name,
    )
    .join(", ")
}

async function heldOrderFaults(order: HeldOrder): Promise<string[]> {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const placed = spyOn(ClaudePlacement.prototype, "place")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
  const state = () => `${heldOrderText(order)}; ${live.warnings.join(" | ")}`
  const read = async (lines: string, uuid: string, name: string) => {
    await appendFile(path, lines)
    await turnsUntil(
      `the line of ${name}`,
      () => placed.mock.calls.some(([placedUuid]) => placedUuid === uuid),
      { state, turn: () => fs.utimes(path, new Date(), new Date()) },
    )
  }
  const replayed = async (reply: string) => {
    await live.control(SESSION, replayRequest, reply)
    await turnsUntil(`the replay on ${reply}`, () => live.answered(reply) !== undefined, { state })
    return idsAndPlaces(live.answered(reply)?.frames ?? [])
  }
  try {
    await live.control(SESSION, watchRequest)
    await replayed("_INBOX.watched")
    await read(contextLine("ready", null, 1_000), "ready", "ready@1000")
    jest.useFakeTimers()
    try {
      for (const step of order.steps) {
        if (step.kind === "wait") {
          jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
        } else if (step.kind === "line") {
          await read(step.lines, step.placed, step.name)
        } else {
          const seen = live.observed.length
          live.mod.push(step.event)
          await turnsUntil(
            `the report of ${step.name}`,
            () =>
              step.event.kind === "step"
                ? placesById(live.frames(SESSION)).has("a:turn:0")
                : live.observed.length > seen,
            { state },
          )
        }
        await settle()
      }
    } finally {
      jest.useRealTimers()
    }
    const places = new Map(
      [...placesById(live.frames(SESSION))].map(([id, seen]) => [id, seen.at(-1) ?? Number.NaN]),
    )
    const shown = [...places]
      .map(([id, at]) => ({ at, id }))
      .sort((one, other) => one.at - other.at)
    const replay = await replayed("_INBOX.orders")
    const listed = (rows: readonly { at: number; id: string }[]) =>
      rows.map(({ at, id }) => `${id}@${at}`).join(" ")
    const faults: string[] = []
    if (listed(replay) !== listed(shown)) {
      faults.push(`live ${listed(shown)} but a replay ${listed(replay)}`)
    }
    for (const [index, { at, id }] of shown.entries()) {
      const above = shown[index - 1]
      if (above?.at === at) faults.push(`${above.id} and ${id} share ${at}`)
    }
    const reply = places.get("a:turn:0")
    if (reply === undefined) faults.push("the reply never shows")
    for (const [index, { line, uuid }] of order.prompts.entries()) {
      const at = places.get(`u:${uuid}`)
      if (at === undefined) {
        faults.push(`${uuid} never shows`)
        continue
      }
      const earlier = order.prompts[index - 1]
      const earlierAt = earlier === undefined ? undefined : places.get(`u:${earlier.uuid}`)
      const lineOutranksReport = line === "before its report" && earlier?.line === "never"
      if (earlierAt !== undefined && earlierAt >= at && !lineOutranksReport) {
        faults.push(`${uuid} at ${at} stands above ${earlier?.uuid} at ${earlierAt}`)
      }
      if (reply !== undefined && at >= reply) faults.push(`${uuid} at ${at} stands below its reply`)
    }
    return faults
  } finally {
    live.runner.stop()
    live.mod.close()
    placed.mockRestore()
  }
}

const HELD_ORDERS_PER_TEST = 250

for (const first of [7_001, 7_251]) {
  const last = first + HELD_ORDERS_PER_TEST - 1
  test(`reported rows keep a place of their own, the order of their reports and a place above their reply, live and in a replay, in the orders of seeds ${first} to ${last}`, async () => {
    const failed: string[] = []
    for (let seed = first; seed <= last; seed += 1) {
      const order = heldOrder(seed)
      const faults = await heldOrderFaults(order)
      if (faults.length > 0)
        failed.push(`seed ${seed}: ${heldOrderText(order)}: ${faults.join("; ")}`)
    }
    expect(failed).toEqual([])
  })
}

test("an engine task notification that Claude Code stores with no origin shows once as one, live and in a replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
  const text = taskNotification("bare")
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push({
      ...prompt("bare", text),
      at: 1_001,
      door: "delivery",
      origin: { kind: "engine" },
    })
    await settle()
    const line = { message: { content: text, role: "user" }, promptSource: "system", type: "user" }
    await appendFile(path, journalLine(SESSION, "bare", 1_001, line))
    await waitFor(async () => placesById(live.frames(SESSION)).has("e:bare"), "the notice's row")
    const replay = (await replayOf(live, "_INBOX.bare")).frames
    for (const frames of [live.frames(SESSION), replay]) {
      const rows = conversation(frames).filter((row) => row.id.endsWith(":bare"))
      expect(rows.map((row) => row.id)).toEqual(["e:bare"])
      expect(lastShown(frames, "e:bare")).toEqual([
        "e:bare",
        "Claude Code task notification:",
        "The summary of bare.",
      ])
      expect(JSON.stringify(frames)).not.toContain(PRIVATE_WORDS)
    }
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

const summarised = (words?: string) => (text: string) =>
  text.replace(/<summary>.*<\/summary>/, words === undefined ? "" : `<summary>${words}</summary>`)

test.each([
  ["a queued task notification", "a list of blocks", (text: string) => [{ text, type: "text" }]],
  ["a queued task notification", "no prompt", () => undefined],
  ["a queued task notification", "an empty prompt", () => ""],
  ["a queued task notification", "a prompt without its summary", summarised()],
  ["a queued task notification", "a prompt with an empty summary", summarised("")],
  ["a queued task notification", "a prompt whose summary is only spaces", summarised(" \t\n  ")],
  ["an engine task notification with words after it", "no origin and no summary", summarised()],
  [
    "an engine task notification with words after it",
    "no origin and an empty summary",
    summarised(""),
  ],
  [
    "an engine task notification with words after it",
    "no origin and a summary of only spaces",
    summarised(" \t\n  "),
  ],
] as const)(
  "%s that Claude Code stores with %s keeps the summary that its mod reported",
  async (kind, _stored, stored) => {
    const configDir = await transcriptState()
    const path = transcriptPath(configDir, SESSION)
    await mkdir(dirname(path), { recursive: true })
    await writeFile(path, "")
    const live = running(undefined, SESSION, {
      now: () => 90_000,
      transcript: { configDir, sessionId: SESSION },
    })
    const delivery = DELIVERIES[kind]("unread", 1_001)
    const row = JSON.parse(delivery.line)
    if (row.type === "attachment") row.attachment.prompt = stored(row.attachment.prompt)
    else {
      row.message.content = stored(row.message.content)
      row.origin = undefined
    }
    try {
      await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
      live.mod.push(delivery.report)
      await settle()
      await appendFile(path, `${JSON.stringify(row)}\n`)
      await appendFile(path, contextLine("after", "unread", 1_002))
      await waitFor(async () => placesById(live.frames(SESSION)).has("e:after"), "the row after it")
      expect(lastShown(live.frames(SESSION), "e:unread")).toEqual([...delivery.shown])
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)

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

// If this test fails because it is brittle, delete it.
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
  const wrapper = [
    "<task-notification>",
    "<task-id>task-record</task-id>",
    "<output-file>private-task-path</output-file>",
    `<summary>${summary}</summary>`,
    "</task-notification>",
  ].join("\n")
  try {
    await live.control(SESSION, watchRequest)
    await replayOf(live, "_INBOX.restored")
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
    expect(conversation(live.frames(SESSION)).map((row) => row.at)).toEqual([1_003, 1_004])
    expect(JSON.stringify(live.frames(SESSION))).not.toContain("private-task-path")
    await writeFile(
      path,
      journalLine(SESSION, "prompt", 1_001, {
        message: { content: "The user's input.", role: "user" },
        type: "user",
      }) +
        journalLine(SESSION, "task", 1_002, {
          message: { content: wrapper, role: "user" },
          origin: { kind: "task-notification" },
          promptSource: "system",
          turnOrigin: "task_notification",
          type: "user",
        }) +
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

test("a replay before any viewer attached answers an empty history", async () => {
  const live = running()
  live.mod.push(prompt("row-1", "what is 391?"))
  await settle()

  await live.control(SESSION, replayRequest, "_INBOX.first")
  expect(live.answered("_INBOX.first")).toEqual({
    frames: [],
    session_id: SESSION,
    transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
    v: AGENT_STREAM_PROTOCOL,
  })
  live.runner.stop()
})

test("a watch sends the state again only once the sources of the transcript changed", async () => {
  let sources: TranscriptSources = UNKNOWN_TRANSCRIPT_SOURCES
  const live = running(undefined, SESSION, { transcriptSources: () => sources })
  const stated = () =>
    live
      .frames(SESSION)
      .map((frame) => ("transcriptSources" in frame ? frame.transcriptSources : undefined))
  await live.control(SESSION, watchRequest)
  const armed = stated().length
  expect(armed).toBeGreaterThan(0)
  await live.control(SESSION, watchRequest)
  expect(stated()).toHaveLength(armed)

  sources = { kind: "none" }
  await live.control(SESSION, watchRequest)
  expect(stated().slice(armed)).toEqual(Array(armed).fill({ kind: "none" }))
  await live.control(SESSION, watchRequest)
  expect(stated()).toHaveLength(2 * armed)
  live.runner.stop()
})

interface RowPath {
  readonly shown: string
  readonly write: (live: Running, path: string, found: () => void) => Promise<void>
  readonly ready?: (live: Running, path: string, found: () => void) => Promise<void>
}

const readyFirst = async (live: Running, path: string, found: () => void): Promise<void> => {
  found()
  await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
}

const ROW_PATHS: Readonly<Record<string, RowPath>> = {
  "the first rows of the transcript": {
    shown: "e:first",
    write: async (_live, path, found) => {
      await appendFile(path, contextLine("first", null, 1_000))
      found()
    },
  },
  "the next row of the transcript": {
    ready: readyFirst,
    shown: "e:next",
    write: async (_live, path) => appendFile(path, contextLine("next", null, 1_001)),
  },
  "a message that waited for its row": {
    ready: async (live, path, found) => {
      await readyFirst(live, path, found)
      live.mod.push(reportedPrompt("waited", 1_001))
      await settle()
    },
    shown: "u:waited",
    write: async (_live, path) =>
      appendFile(
        path,
        journalLine(SESSION, "waited", 1_001, {
          message: { content: "The prompt waited.", role: "user" },
          type: "user",
        }),
      ),
  },
  "a message that more messages than the bound push out": {
    ready: readyFirst,
    shown: "u:waiting-0",
    write: async (live) =>
      live.mod.push(
        ...Array.from({ length: AGENT_STREAM_SEEN_ROWS_MAX + 1 }, (_, index) =>
          reportedPrompt(`waiting-${index}`, 60_000 + index),
        ),
      ),
  },
}

test.each(Object.entries(ROW_PATHS))(
  "a viewer who keeps watching learns that the sources changed before %s",
  async (_path, { ready, shown, write }) => {
    const configDir = await transcriptState()
    const path = transcriptPath(configDir, SESSION)
    await mkdir(dirname(path), { recursive: true })
    await writeFile(path, "")
    const discovered = Promise.withResolvers<string>()
    const found = () => discovered.resolve(path)
    let sources: TranscriptSources = { kind: "none" }
    const live = running(undefined, SESSION, {
      now: () => 90_000,
      transcript: { configDir, discover: () => discovered.promise, sessionId: SESSION },
      transcriptSources: () => sources,
    })
    const at = () =>
      live
        .frames(SESSION)
        .findIndex((frame) => frame.kind === "message" && frame.message.id === shown)
    try {
      await live.control(SESSION, watchRequest)
      await replayOf(live, "_INBOX.watching")
      await ready?.(live, path, found)
      expect(at()).toBe(-1)
      sources = UNKNOWN_TRANSCRIPT_SOURCES
      await write(live, path, found)
      await waitFor(async () => at() >= 0, `the frame of ${shown}`)
      expect(
        live
          .frames(SESSION)
          .slice(0, at())
          .flatMap((frame) => ("transcriptSources" in frame ? [frame.transcriptSources] : []))
          .at(-1),
      ).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)

test("a message that is let go as its session moves goes out under the statement of its own transcript", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  let sources: TranscriptSources = UNKNOWN_TRANSCRIPT_SOURCES
  let heldSources: TranscriptSources = UNKNOWN_TRANSCRIPT_SOURCES
  const live = running(undefined, SESSION, {
    followsSessionId: false,
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
    transcriptSources: (_session: string, runtime?: string) =>
      runtime === SESSION ? heldSources : sources,
  })
  const at = () =>
    live
      .frames(SESSION)
      .findIndex((frame) => frame.kind === "message" && frame.message.id === "u:waited")
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(reportedPrompt("waited", 1_001))
    await settle()
    expect(at()).toBe(-1)
    sources = { kind: "none" }
    heldSources = { kind: "incomplete", sessions: ["late-held-source"] }
    live.mod.moveSession(CLEARED)
    await waitFor(async () => at() >= 0, "the message that the move lets go")
    const stated = live
      .frames(SESSION)
      .slice(0, at())
      .flatMap((frame) => ("transcriptSources" in frame ? [frame.transcriptSources] : []))
    expect(stated.at(-1)).toEqual(heldSources)
    expect(stated).not.toContainEqual({ kind: "none" })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("an answer to one viewer tells the others nothing, so the sources that it states are sent to all as well", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(
    path,
    journalLine(SESSION, "row-1", 1_000, {
      attachment: { text: "one row", type: "model" },
      parentUuid: null,
      type: "attachment",
    }),
  )
  let sources: TranscriptSources = UNKNOWN_TRANSCRIPT_SOURCES
  const live = running(undefined, SESSION, {
    transcript: { configDir, sessionId: SESSION },
    transcriptSources: () => sources,
  })
  const stated = () =>
    live
      .frames(SESSION)
      .flatMap((frame) => ("transcriptSources" in frame ? [frame.transcriptSources] : []))
  const answer = async (reply: string) => {
    await waitFor(async () => {
      await live.control(SESSION, historyRequest(AGENT_STREAM_HISTORY_PROBE), reply)
      return live.answered(reply) !== undefined
    }, `the history on ${reply}`)
    return live.answered(reply)?.transcriptSources
  }
  try {
    await live.control(SESSION, watchRequest)
    expect(await answer("_INBOX.first")).toEqual(UNKNOWN_TRANSCRIPT_SOURCES)

    sources = { kind: "none" }
    expect(await answer("_INBOX.second")).toEqual({ kind: "none" })
    expect(stated()).not.toContainEqual({ kind: "none" })
    await live.control(SESSION, watchRequest)
    expect(stated()).toContainEqual({ kind: "none" })
  } finally {
    live.runner.stop()
  }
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

test("a live view that starts after the server heard of a /clear shows no line of the session before it", async () => {
  const live = running()
  live.mod.push(
    { kind: "session-id", sessionId: "the-session-before" },
    prompt("before", "Before the /clear."),
    { kind: "session-id", sessionId: SESSION },
    prompt("after", "After the /clear."),
  )
  await settle()
  await live.control(SESSION, watchRequest)
  await live.control(SESSION, replayRequest, "_INBOX.cleared")
  const replay = live.answered("_INBOX.cleared")
  const parts = conversationFrames(replay?.frames ?? []).map(({ message }) => message.parts)
  expect(parts).toEqual([[{ text: "After the /clear.", type: "text" }]])
  live.runner.stop()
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
      {
        frames: [],
        session_id: CLEARED,
        transcriptSources: UNKNOWN_TRANSCRIPT_SOURCES,
        v: AGENT_STREAM_PROTOCOL,
      },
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
      { running: false, idle: true, stoppable: true },
      { running: true, stoppable: true, turnId: TURN },
      { running: false, stoppable: false, reason: expect.stringContaining("bridge") },
      { running: true, stoppable: true, turnId: TURN },
      { running: false, idle: true, stoppable: true },
    ])
    expect(frames.map((frame) => frame.idle)).toEqual([
      undefined,
      true,
      undefined,
      undefined,
      undefined,
      true,
    ])
    expect(frames.map((frame) => frame.seq)).toEqual(
      [...new Set(frames.map((frame) => frame.seq))].sort((a, b) => a - b),
    )
  } finally {
    live.runner.stop()
  }
})

test("a session with no stop path says that it is idle once its turn ends", async () => {
  const live = running(undefined, SESSION)
  try {
    await live.control(SESSION, watchRequest)
    live.mod.push({ kind: "turn-start", turnId: TURN })
    live.mod.push({ kind: "turn-complete", stopReason: "answer", turnId: TURN })
    await settle()
    const frames = live.frames(SESSION).filter(isAgentStreamTurnFrame)
    expect(frames.map(({ idle, running, stoppable }) => ({ idle, running, stoppable }))).toEqual([
      { idle: undefined, running: false, stoppable: false },
      { idle: undefined, running: true, stoppable: false },
      { idle: true, running: false, stoppable: false },
    ])
  } finally {
    live.runner.stop()
  }
})

test("a turn that a session change resets is not said to be idle", async () => {
  const live = running(undefined, SESSION, { followsSessionId: false })
  try {
    await live.control(SESSION, watchRequest)
    live.mod.push({ kind: "turn-start", turnId: TURN })
    await settle()
    live.mod.push({ kind: "session-id", sessionId: SESSION })
    await settle()
    const states = live
      .frames(SESSION)
      .filter(isAgentStreamTurnFrame)
      .map(({ idle, running }) => ({ idle, running }))
    expect(states.slice(-2)).toEqual([
      { idle: undefined, running: true },
      { idle: undefined, running: false },
    ])
  } finally {
    live.runner.stop()
  }
})

test.each([true, false])(
  "a session that another one replaces after its turn ended (stream follows the session: %p) does not make the new one idle",
  async (followsSessionId) => {
    const live = running(undefined, SESSION, { followsSessionId })
    const states = (session: string) =>
      live
        .frames(session)
        .filter(isAgentStreamTurnFrame)
        .map(({ idle, running }) => ({ idle, running }))
    try {
      await live.control(SESSION, watchRequest)
      live.mod.push({ kind: "turn-start", turnId: TURN })
      live.mod.push({ kind: "turn-complete", stopReason: "answer", turnId: TURN })
      await settle()
      expect(states(SESSION).at(-1)).toEqual({ idle: true, running: false })
      live.mod.moveSession(CLEARED)
      await settle()
      const replacement = followsSessionId ? CLEARED : SESSION
      await live.control(replacement, watchRequest)
      await settle()
      expect(states(replacement).at(-1)).toEqual({ idle: undefined, running: false })
    } finally {
      live.runner.stop()
    }
  },
)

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
    const lost = live.frames(SESSION).filter(isAgentStreamTurnFrame).at(-1)
    expect(lost).toMatchObject({ running: false, stoppable: false })
    expect(lost?.idle).toBeUndefined()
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
    const { transcriptSources, ...chain } = notice
    expect(cleared.conversation).toEqual(chain)
    expect(cleared.transcriptSources).toEqual(transcriptSources)
    expect(cleared.earlier).toBeNull()
    expect(conversationFrames(cleared.frames)).toEqual([])
    expect(live.answered("_INBOX.fixed-old")).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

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

test("a view that an adoption moved shows nothing more of the session that the mod still reports", async () => {
  const live = running()
  live.mod.push(
    { claudeVersion: "2.1.355", interactive: true, kind: "hello", sessionId: SESSION },
    prompt("row-1", "first"),
  )
  await settle()
  live.runner.sessionAdopted(SESSION, CLEARED)
  live.mod.push(prompt("row-2", "late words of the old session"))
  live.mod.moveSession(CLEARED)
  live.mod.push(prompt("row-3", "words of the new session"))
  await settle()

  await live.control(CLEARED, watchRequest)
  await live.control(CLEARED, replayRequest, "_INBOX.moved")
  const shown = JSON.stringify(conversation(live.answered("_INBOX.moved")?.frames ?? []))
  expect({
    hasNew: shown.includes("words of the new session"),
    hasOld: shown.includes("late words of the old session"),
  }).toEqual({ hasNew: true, hasOld: false })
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

// If this test fails because it is brittle, delete it.
test("a control subscription that ends on a live connection is taken again a second later, and not after a clear or a stop", async () => {
  useRowGuard(15_000)
  jest.useFakeTimers()
  const live = running()
  const subject = agentStreamControlSubject(SESSION)
  const cleared = agentStreamControlSubject(CLEARED)
  const takes = (taken: string): number =>
    live.nats.calls.filter((call) => call === `nats.subscribe ${taken}`).length
  const refusal = new errors.PermissionViolationError(
    "Permissions Violation for Subscription",
    "subscription",
    subject,
  )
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
}, 15_000)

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
    expect(opened.toSorted(compareAgentStreamHistoryPosition).map(({ id }) => id)).toEqual(
      expected.map(({ id }) => id),
    )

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

function placesById(frames: readonly AgentStreamFrame[]): Map<string, number[]> {
  const places = new Map<string, number[]>()
  for (const { at, id } of conversation(frames)) {
    const seen = places.get(id)
    if (seen === undefined) places.set(id, [at])
    else if (seen.at(-1) !== at) seen.push(at)
  }
  return places
}

function idsAndPlaces(frames: readonly AgentStreamFrame[]): { at: number; id: string }[] {
  return conversation(frames).map(({ at, id }) => ({ at, id }))
}

function rising(frames: readonly AgentStreamFrame[]): boolean {
  return conversation(frames).every(
    (message, index, all) => index === 0 || message.at > (all[index - 1]?.at ?? message.at),
  )
}

async function replayOf(live: Running, reply: string, route = SESSION) {
  await live.control(route, replayRequest, reply)
  return await until(`the replay on ${reply}`, () => live.answered(reply))
}

async function watchThenWrite(
  live: Running,
  path: string,
  lines: string,
  id: string,
  route = SESSION,
): Promise<void> {
  await live.control(route, watchRequest)
  await replayOf(live, "_INBOX.watched", route)
  await appendFile(path, lines)
  await waitFor(
    async () => conversation(live.frames(route)).some((message) => message.id === id),
    `the frame of ${id}`,
  )
}

async function pageOf(live: Running, before: string | null | undefined, reply: string) {
  if (typeof before !== "string") throw new Error(`Expected a cursor to read ${reply} with`)
  await live.control(SESSION, historyRequest(before), reply)
  await waitFor(async () => live.answered(reply) !== undefined, reply)
  const answer = live.answered(reply)
  if (answer === undefined) throw new Error(`Expected a page on ${reply}`)
  return answer
}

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
  const pane = paneDeliveries()
  const live = running(undefined, SESSION, {
    isPane: true,
    now: () => 90_000,
    paneCards: pane.paneCards,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(live, path, old, "e:old-context")
    const card = await pane.send("envoy-card", "The words of a card.")
    card.ack.resolve()
    expect(await card.accepted).toBe(true)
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
  }

  const restarted = running(undefined, SESSION, {
    isPane: true,
    now: () => 95_000,
    paneCards: paneDeliveries().paneCards,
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
  }
})

function stepAt(turnId: string, text: string, at: number, done: boolean) {
  return { ...answer(turnId, text), at, done }
}

function responseRow(uuid: string, text: string): Extract<ModEvent, { kind: "append" }> {
  return {
    door: "response",
    kind: "append",
    message: { content: [{ text, type: "text" }], role: "assistant", type: "assistant" },
    origin: { kind: "model" },
    uuid,
  }
}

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

test("a streamed step keeps one place from its first snapshot through its placement and a restart's replay", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 5_000, id: "a:turn:0" },
    { at: 5_200, id: "e:after" },
  ]
  const live = running(undefined, SESSION, options)
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(stepAt("turn", "A draft.", 5_000, false), responseRow("answer-row", "An answer."))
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

test("a row written between a step's start and its first row moves the step once to stand after it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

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

test("a hidden row written between a step's start and its first row leaves the step's `at` unchanged live, in a restart's replay and in a page", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(
        `later-${index}`,
        index === 0 ? "answer-row" : `later-${index - 1}`,
        6_000 + index,
      ),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 6_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

test("a hidden row does not shift the places of later drawn rows live or in history", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const hidden = hiddenLines("ready", 1_000)
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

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

function outputLine(uuid: string, parentUuid: string | null, at: number, words: string): string {
  return journalLine(SESSION, uuid, at, {
    content: `<local-command-stdout>${words}</local-command-stdout>`,
    level: "info",
    parentUuid,
    subtype: "local_command",
    type: "system",
  })
}

test("a row only the live view placed keeps its place and the next row's after a restart", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

function neverShared(frames: readonly AgentStreamFrame[]): boolean {
  const standing = new Map<string, number>()
  for (const { at, id } of conversation(frames)) {
    standing.set(id, at)
    if (new Set(standing.values()).size !== standing.size) return false
  }
  return true
}

test("a row the follower reads before its report keeps one place live, in a restart's replay and in a page, between the rows around it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
  const live = running(undefined, SESSION, options)
  let expected: { at: number; id: string }[] = []
  try {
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

test("two rows the follower reads before their reports keep distinct rising places live and after a restart", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(replayed)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

test("a row the follower reads before the transcript's first placed row and the mod reports after keeps one place live, in a restart's replay and in a page", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
  const live = running(undefined, SESSION, options)
  let expected: { at: number; id: string }[] = []
  try {
    await live.control(SESSION, watchRequest)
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

test("a restart whose transcript holds only a row read before its report draws that row at its slot", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual([
      { at, id: "e:output" },
    ])
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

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

function pluginNoteLine(uuid: string, parentUuid: string, at: number, words: string): string {
  return journalLine(SESSION, uuid, at, {
    isMeta: true,
    message: { content: [{ text: words, type: "text" }], role: "user" },
    origin: { kind: "plugin", name: "live-conversation" },
    parentUuid,
    type: "user",
  })
}

async function identityPlaces(
  identities: string,
  uuids: readonly string[],
): Promise<[string, number | null][]> {
  const text = await readFile(identities, "utf8").catch(() => "")
  const written = text.slice(0, text.lastIndexOf("\n") + 1)
  return written.split("\n").flatMap((line) => {
    if (line === "") return []
    const { place, uuid } = JSON.parse(line) as { place?: number; uuid: string }
    return uuids.includes(uuid) ? [[uuid, place ?? null] as [string, number | null]] : []
  })
}

test("a reported row whose transcript line the follower reads long after the report goes out after a short wait and moves once to the follower's place, below the step that answers it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
  const words = "A plugin's note."
  const expected = [
    { at: 1_000, id: "e:ready" },
    { at: 1_101, id: "e:note" },
    { at: 1_500, id: "a:turn:0" },
  ]
  const live = running(undefined, SESSION, options)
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
      jest.advanceTimersByTime(10_000)
      await settle()
    } finally {
      jest.useRealTimers()
    }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(
        `later-${index}`,
        index === 0 ? "answer-row" : `later-${index - 1}`,
        2_000 + index,
      ),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

function reportedPrompt(uuid: string, at: number): Extract<ModEvent, { kind: "append" }> {
  return { ...prompt(uuid, `The prompt ${uuid}.`), at }
}

test("more than the bound of rows waiting for their place sends the oldest at the publisher's place", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    await watchThenWrite(live, path, contextLine("ready", null, 1_000), "e:ready")
    live.mod.push(
      ...Array.from({ length: AGENT_STREAM_SEEN_ROWS_MAX + 1 }, (_, index) =>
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

test("a row waiting for its place when the session moves goes out under the id it was reported under", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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

test("a note reported as its turn starts and written only at the turn's Stop goes out once, at the follower's place", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const words = "A plugin's note."
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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

test("a reported row the transcript never holds goes out at the publisher's place once the follower reads a row reported after it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const next = "A note of the next turn."
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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

test("a row reported before a row written ahead of it ends at its transcript place live, in a restart's replay and in a page", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const words = "A plugin's note."
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  const { historyMessages } = AGENT_STREAM_LIMITS
  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? "note" : `later-${index - 1}`, 2_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(idsAndPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(idsAndPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

test("a row read before its report past the last slot of a millisecond keeps one place live and after a restart", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  const hidden = Array.from({ length: SLOTS_PER_MS - 1 }, (_, index) =>
    journalLine(SESSION, `todo-${index}`, 1_000, {
      attachment: { content: [], type: "todo" },
      parentUuid: index === 0 ? "ready" : `todo-${index - 1}`,
      type: "attachment",
    }),
  ).join("")
  await writeFile(path, "")
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(idsAndPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(replayed)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }
})

test("a page from a cursor at a row the follower read before its report answers the rows before it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const { historyMessages } = AGENT_STREAM_LIMITS
  const later = (index: number) =>
    contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index)
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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

test("a row placed at a streamed step's place moves the step above it first, so no two rows share an `at` at any moment live", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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
    expect(neverShared(live.frames(SESSION))).toBe(true)
    expect(placesById(live.frames(SESSION)).get("a:turn:0")).toEqual([5_000, 5_001])
    expect(idsAndPlaces((await replayOf(live, "_INBOX.live")).frames)).toEqual([
      { at: 1_000, id: "e:ready" },
      { at: 5_000, id: "e:between" },
      { at: 5_001, id: "a:turn:0" },
    ])
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a row with an odd parentUuid places live and in history alike", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  const { historyMessages } = AGENT_STREAM_LIMITS
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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

test("a row with no timestamp is shown a millisecond after the row before it", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const live = running(undefined, SESSION, {
    now: () => 90_000,
    transcript: { configDir, sessionId: SESSION },
  })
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
  const wentLive = spyOn(ClaudePlacement.prototype, "backfill")
  const live = running(undefined, SESSION, {
    now: () => 10_000,
    transcript: { configDir, sessionId: SESSION },
  })
  try {
    live.mod.push(panePrompt("signal", 50_000, signal))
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

function stepRows(prefix: string, count: number) {
  return Array.from({ length: count }, (_, row) => responseRow(`${prefix}-${row}`, "An answer."))
}

function identityNoted(identities: string, uuid: string) {
  return waitFor(
    async () => (await identityPlaces(identities, [uuid])).length > 0,
    `${uuid}'s identity`,
  )
}

function droppedNoteWarning(uuid: string): string {
  return `the live view noted more than ${AGENT_STREAM_SEEN_ROWS_MAX} rows while the restore of the transcript applies and dropped its note that row ${uuid} is step turn:0: if the restore drew that row under its transcript key, that copy stays beside the step`
}

const RESTORED_COPY = "a:native:msg_answer-row"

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

const STEP_ONCE = [
  { at: 1_000, id: "e:ready" },
  { at: 5_000, id: "a:turn:0" },
]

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

test("a watch while the follower first reads the transcript, after a step's row is reported, shows the step once", async () => {
  const { configDir, identities, path } = await readyTranscript()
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

// If this test fails because it is brittle, delete it.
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

// If this test fails because it is brittle, delete it.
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

function rowPlaces(frames: readonly AgentStreamFrame[]): { at: number; id: string }[] {
  return frames.flatMap((frame) => {
    if (frame.kind === "message") return [{ at: frame.message.at, id: frame.message.id }]
    if (frame.kind === "tool-result") {
      return [{ at: frame.result.at, id: `t:${frame.result.toolCallId}` }]
    }
    return []
  })
}

test("a row with two tool results keeps one place for both and for the next row, live and after a restart's replay and page", async () => {
  const configDir = await transcriptState()
  const path = transcriptPath(configDir, SESSION)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(dirname(path), { recursive: true })
  await writeFile(path, "")
  const results = [
    { content: "The first output.", tool_use_id: "call-1", type: "tool_result" },
    { content: "The second output.", tool_use_id: "call-2", type: "tool_result" },
  ]
  const { historyMessages } = AGENT_STREAM_LIMITS
  const options = { now: () => 90_000, transcript: { configDir, sessionId: SESSION } }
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

  const restarted = running(undefined, SESSION, options)
  try {
    await restarted.control(SESSION, watchRequest)
    expect(rowPlaces((await replayOf(restarted, "_INBOX.restarted")).frames)).toEqual(expected)
  } finally {
    restarted.runner.stop()
    restarted.mod.close()
  }

  await appendFile(
    path,
    Array.from({ length: historyMessages }, (_, index) =>
      contextLine(`later-${index}`, index === 0 ? "after" : `later-${index - 1}`, 2_000 + index),
    ).join(""),
  )
  const paged = running(undefined, SESSION, options)
  try {
    await paged.control(SESSION, watchRequest)
    const tail = await replayOf(paged, "_INBOX.paged")
    expect(rowPlaces(tail.frames)[0]).toEqual({ at: 2_000, id: "e:later-0" })
    const page = await pageOf(paged, tail.earlier, "_INBOX.paged-page")
    expect(rowPlaces(page.frames)).toEqual(expected)
  } finally {
    paged.runner.stop()
    paged.mod.close()
  }
})

const A_LONG_LINE = "word ".repeat(20_000)

test.each([3, 60])(
  "a Stop of the running turn reaches it at a server that was away, after a /clear and %p long typed lines",
  async (lines) => {
    const { clock, passes } = heldClock()
    let session = STARTED_SESSION
    let read = ""
    const { directory, enters, events, handoffFile, run, server } = await startMod({
      clock,
      sessionId: () => {
        read = session
        return session
      },
    })
    await run("session.start", { cwd: directory, isInteractive: true })
    await until("the start of the session", () => events.some(({ kind }) => kind === "hello"))
    await server.close()
    for (let line = 0; line < lines; line += 1) {
      await enters({ origin: { kind: "composer" }, text: A_LONG_LINE, uuid: `line-${line}` })
    }
    session = CLEARED
    await writeSessionHandoff(handoffFile, CLEARED)
    await run("session.end", { reason: "clear" })
    await until("the mod to read its next session", () => read === CLEARED)
    await settle()
    await run("turn.start", { text: "go", turnId: TURN })

    const link = await startModLink({
      sessionId: CLEARED,
      env: { XDG_RUNTIME_DIR: directory },
      handoffFile,
    })
    onTestFinished(() => link.close())
    const claude = modSession({ link, sessionId: () => CLEARED, warn: () => undefined })
    const heard = new Set<string>()
    claude.watchStopEvents(({ kind }) => heard.add(kind))
    const turnStop = createClaudeStop({
      inboxSocket: undefined,
      stopSocket: undefined,
      sessionId: () => CLEARED,
      markWaiting: () => ({ finish: () => [] }),
      log: () => undefined,
      tmux: {
        mod: claude,
        pane: {
          verify: async () => undefined,
          key: () => Promise.reject(new Error("the Stop reached the terminal")),
        },
      },
    })
    const nats = new FakeNats()
    const runner = startAgentStream({
      connection: nats,
      followsSessionId: true,
      link,
      observe: (event) => claude.observe(event),
      sessionId: CLEARED,
      transcriptSources: () => UNKNOWN_TRANSCRIPT_SOURCES,
      turnStop,
      warn: () => undefined,
    })
    onTestFinished(() => runner.stop())
    let isConnected = false
    link.onConnected(() => {
      isConnected = true
      claude.refreshStopState()
    })
    const control = agentStreamControlSubject(CLEARED)
    await until("the server to hear of the turn and to offer its Stop", () => {
      if (!isConnected) passes(A_SECOND_MS)
      const isHeard = heard.has("turn-start") && heard.has("state")
      return isHeard && turnStop.capability.stoppable && nats.subscriptions.has(control)
    })
    nats.emit(control, JSON.stringify(interruptRequest()), "_INBOX.stop")
    await until("the answer to the Stop", () => nats.repliesOn("_INBOX.stop").length > 0)
    expect(wireAnswer(nats, "_INBOX.stop")).toMatchObject({
      outcome: "cannot_stop",
      reason: expect.stringContaining("reached the terminal"),
    })
  },
)
