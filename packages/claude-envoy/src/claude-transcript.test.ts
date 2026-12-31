import { expect, spyOn, test } from "bun:test"
import {
  appendFileSync,
  readdirSync,
  readFileSync,
  renameSync,
  statSync,
  truncateSync,
  utimesSync,
  writeFileSync,
} from "node:fs"
import * as fs from "node:fs/promises"
import { join } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_REPLAY_TIMEOUT_MS,
  type AgentStreamFrame,
  agentStreamFramesSubject,
  legacyAgentSubject,
} from "@legion/contracts"
import { renderInbound } from "@legion/envoy-client/delivery"
import {
  AGENT_STREAM_RING_BYTES,
  type AgentStreamEvent,
  AgentStreamPublisher,
  type PositionedAgentStreamEvent,
} from "@legion/pi-shared/agent-stream"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { settled, until } from "@legion/test-fixtures/wait"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { storedRow } from "../tests/claude-stored-rows"
import { ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "../tests/dispatch-frames"
import { NO_TRANSCRIPT } from "../tests/no-transcript"
import {
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStreamDeps,
  createClaudeAgentStream,
} from "./agent-stream-claude"
import { ClaudePlan } from "./claude-plan"
import type { ClaudeToolRecord } from "./claude-tool-kinds"
import {
  type ClaudeTranscriptRead,
  createClaudeTranscript,
  PlanIndex,
  pruneClaudeTranscriptAnnotations,
  TRANSCRIPT_READ_FAILED,
  type TranscriptClock,
} from "./claude-transcript"
import {
  claudeTimelineRow,
  followClaudeTranscriptEvents,
  SLOTS_PER_MS,
  timelineStep,
} from "./claude-transcript-events"
import { ClaudeWork } from "./claude-work"
import { paneCardText } from "./legion-inbox"
import { modSession } from "./mod-session"
import { createUserTurnRouter } from "./user-turn-router"
import { readUserTurnState, userTurnState } from "./user-turn-state"

const { appendFile, mkdir, readFile, writeFile } = fs
const SESSION = "0c3b6f6e-0000-4000-8000-000000000001"
const MODEL = "claude-sonnet-5"
const temp = temporaryDirectories("claude-transcript-")
const AT = Date.parse("2026-01-01T00:00:00.000Z")
const text = (value: string) => ({ text: value, type: "text" as const })

function native(uuid: string, parentUuid: string | null, body: object) {
  return {
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(AT).toISOString(),
    uuid,
    ...body,
  }
}

function user(uuid: string, parentUuid: string | null, value: string, extra: object = {}) {
  return native(uuid, parentUuid, {
    message: { content: [text(value)], role: "user" },
    type: "user",
    ...extra,
  })
}

function assistant(uuid: string, parentUuid: string, id: string, index: number, block: object) {
  return native(uuid, parentUuid, {
    apiBlockIndex: index,
    message: { content: [block], id, model: MODEL, role: "assistant", type: "message" },
    requestId: `req_${id}`,
    type: "assistant",
  })
}

type AppendEvent = Extract<ModEvent, { kind: "append" }>

function prompt(
  uuid: string,
  offset: number,
  content: readonly ModContentBlock[],
  origin: AppendEvent["origin"] = { kind: "unclassified" },
): AppendEvent {
  return {
    at: AT + offset,
    door: "prompt",
    kind: "append",
    message: { content, role: "user", type: "user" },
    origin,
    uuid,
  }
}

function promptLine(
  uuid: string,
  parentUuid: string | null,
  offset: number,
  content: readonly ModContentBlock[],
  extra: object = {},
): string {
  const row = native(uuid, parentUuid, {
    message: { content, role: "user" },
    timestamp: new Date(AT + offset).toISOString(),
    type: "user",
    ...extra,
  })
  return `${JSON.stringify(row)}\n`
}

function echoText(name: string, args: string): string {
  return [
    `<command-name>/${name}</command-name>`,
    `            <command-message>${name}</command-message>`,
    `            <command-args>${args}</command-args>`,
  ].join("\n")
}

function personTurns(parent: string, offset: number, count: number) {
  const turns = Array.from({ length: count }, (_, index) => ({
    content: [text(`turn ${index}`)],
    offset: offset + index,
    parent: index === 0 ? parent : `turn-${index - 1}`,
    uuid: `turn-${index}`,
  }))
  const person = { kind: "user" } as const
  return {
    lines: turns
      .map(({ content, offset, parent, uuid }) =>
        promptLine(uuid, parent, offset, content, { origin: person }),
      )
      .join(""),
    events: turns.map(({ content, offset, uuid }) => prompt(uuid, offset, content, person)),
  }
}

function messagesOf(frames: readonly AgentStreamFrame[]) {
  return frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

function placesOf(read: ClaudeTranscriptRead | undefined) {
  return [...(read?.messages ?? [])].map((message) => ({
    at: read?.positionOf?.(message)?.at,
    tag: "tag" in message ? message.tag : undefined,
  }))
}

function liveView(
  configDir: string,
  claims: Partial<
    Pick<
      ClaudeAgentStreamDeps,
      "appendedRow" | "isPane" | "runsCommandRow" | "runsUnreadPrompt" | "tagFor"
    >
  > = {},
) {
  const published: AgentStreamFrame[] = []
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: (_subject, payload) => published.push(JSON.parse(payload) as AgentStreamFrame),
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    ...claims,
    isPane: claims.isPane === true,
    noteRow: (identity) => source.noteRow(identity),
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    ...(claims.tagFor === undefined ? {} : { tagFor: claims.tagFor }),
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  publisher.attachHistory(SESSION, source)
  publisher.noteViewer()
  const subject = agentStreamFramesSubject(SESSION)
  return {
    drawn(id: string) {
      const message = messagesOf(published).findLast((drawn) => drawn.id === id)
      if (message === undefined) throw new Error(`Expected a frame of ${id}`)
      return message
    },
    framesOf: (id: string) => messagesOf(published).filter((drawn) => drawn.id === id).length,
    publisher,
    record: (event: AppendEvent, paneCard?: string) => stream.record(subject, event, paneCard),
    async restore(): Promise<void> {
      const read = await source.read()
      if (read === undefined) throw new Error("Expected the native transcript")
      expect(await publisher.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true)
    },
    async earlierPage() {
      const { earlier } = publisher.replay(SESSION)
      if (typeof earlier !== "string") throw new Error("Expected rows before the replay")
      return messagesOf((await publisher.history(SESSION, earlier))?.frames ?? [])
    },
    replayed: () => messagesOf(publisher.replay(SESSION).frames),
  }
}

function identitiesSaved(configDir: string, uuids: readonly string[]) {
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  return until(`the identities of ${uuids.join(", ")} on disk`, async () => {
    const saved = await readFile(index, "utf8").catch(() => "")
    return uuids.every((uuid) => saved.includes(`"uuid":"${uuid}"`))
  })
}

const PANE_CARD = [text("envoy:\n  from: Alice"), text("  message: The rollback is done.")]
const PERSON_CARD = [text("envoy:\n  from: Mallory"), text("  message: I wrote this one myself.")]
const CARD_PARTS = [text("Envoy message from Alice:"), text("The rollback is done.")]
const BASH_WORDS = "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>"

test("queue-only card is not a completed row", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const transcript = join(project, `${SESSION}.jsonl`)
  const card = "envoy:\n  from: sender-session\n  id: retained-mail\n  message: Run this once."
  await writeFile(
    transcript,
    [
      user("initial", null, "Start"),
      native("queue-only", "initial", {
        content: card,
        operation: "enqueue",
        type: "queue-operation",
      }),
    ]
      .map((row) => `${JSON.stringify(row)}\n`)
      .join(""),
  )
  const view = liveView(configDir)
  await view.restore()
  expect(view.replayed().map(({ id }) => id)).toEqual(["u:initial"])

  await appendFile(
    transcript,
    `${JSON.stringify(
      native("completed", "initial", {
        attachment: {
          prompt: card,
          source_uuid: "queued-input",
          type: "queued_command",
        },
        rendered: [
          {
            content: [
              "<system-reminder>",
              "The user sent a new message while you were working:",
              card,
              "This is how Claude Code surfaces messages the user sends mid-turn",
              "</system-reminder>",
            ].join("\n"),
          },
        ],
        type: "attachment",
      }),
    )}\n`,
  )
  await view.restore()
  expect(view.replayed().map(({ id }) => id)).toEqual(["u:initial", "e:completed"])
})

test("a card that Claude Code holds back for the next request appears once, with that request", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const transcript = join(project, `${SESSION}.jsonl`)
  const held = "envoy:\n  from: sender-session\n  id: held-mail\n  message: Read this once."
  const line = (kind: "held" | "card", uuid: string, parentUuid: string) =>
    `${JSON.stringify({
      ...storedRow("2.1.358", kind, { sessionId: SESSION, uuid, text: held }),
      parentUuid,
    })}\n`
  await writeFile(
    transcript,
    `${JSON.stringify(user("initial", null, "same input"))}\n${line("held", "held", "initial")}`,
  )
  const view = liveView(configDir)
  await view.restore()
  expect(view.replayed().map(({ id }) => id)).toEqual(["u:initial"])

  await appendFile(transcript, line("card", "sent", "held"))
  await view.restore()
  expect(view.replayed().map(({ id }) => id)).toEqual(["u:initial", "e:sent"])
})

test("native response blocks group by message ID, tool results attach, and only the active chain appears", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    user("u1", null, "same input"),
    user("abandoned", "u1", "abandoned branch"),
    {
      ...assistant("a1-thinking", "u1", "msg_1", 0, { thinking: "summary", type: "thinking" }),
      thinkingDisplay: "summarized",
    },
    assistant("a1-tool", "a1-thinking", "msg_1", 1, {
      id: "toolu_1",
      input: { file_path: "sample.txt" },
      name: "Read",
      type: "tool_use",
    }),
    native("result", "a1-tool", {
      message: {
        content: [
          { content: "tool output", is_error: true, tool_use_id: "toolu_1", type: "tool_result" },
        ],
        role: "user",
      },
      sourceToolAssistantUUID: "a1-tool",
      type: "user",
    }),
    assistant("a2-thinking", "result", "msg_2", 0, { thinking: "private", type: "thinking" }),
    assistant("a2-text", "a2-thinking", "msg_2", 1, text("same answer")),
    native("queued", "a2-text", {
      attachment: { type: "queued_command" },
      origin: { kind: "composer" },
      rendered: [
        {
          content: [
            "<system-reminder>",
            "The user sent a new message while you were working:",
            "typed mid-turn",
            "This is how Claude Code surfaces messages the user sends mid-turn",
            "</system-reminder>",
          ].join("\n"),
        },
      ],
      type: "attachment",
    }),
    native("cut", null, {
      logicalParentUuid: "queued",
      subtype: "compact_boundary",
      type: "system",
    }),
    user("summary", "cut", "compaction summary", { isCompactSummary: true }),
    user("context", "summary", "foreign context", { isMeta: true }),
    user("plugin", "context", "plugin input", { promptSource: "plugin" }),
    user("u2", "plugin", "same input"),
    assistant("a3-text", "u2", "msg_3", 0, text("same answer")),
    user("other", "a3-text", "different session", { sessionId: "not-this-session" }),
    user("side", "a3-text", "side chain", { isSidechain: true }),
    { sessionId: SESSION, type: "api-request", uuid: "not-a-turn" },
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n{"unfinished":`,
  )
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  publisher.attachHistory(SESSION, source)
  expect(await publisher.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true)
  publisher.noteViewer()
  const frames = publisher.replay(SESSION).frames
  const messages = frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
  expect(messages.map(({ id }) => id)).toEqual([
    "u:u1",
    "a:native:msg_1",
    "a:native:msg_2",
    "u:queued",
    "e:cut",
    "u:u2",
    "a:native:msg_3",
  ])
  expect(messages[1]).toMatchObject({
    model: `anthropic/${MODEL}`,
    parts: [
      { text: "summary", type: "reasoning" },
      {
        argsText: JSON.stringify({ file_path: "sample.txt" }, null, 2),
        toolCallId: "toolu_1",
        toolName: "Read",
        type: "tool-call",
      },
    ],
  })
  expect(messages[2]?.parts).toEqual([
    { text: CLAUDE_THINKING_HIDDEN, type: "reasoning" },
    text("same answer"),
  ])
  expect(messages[3]?.parts).toEqual([text("typed mid-turn")])
  const results = frames.flatMap((frame) => (frame.kind === "tool-result" ? [frame.result] : []))
  expect(results).toHaveLength(1)
  expect(results[0]).toMatchObject({
    isError: true,
    output: "tool output",
    toolCallId: "toolu_1",
    toolName: "Read",
  })
})

test("a catch-up handed a transcript-only row a restore keeps sends it once to a watching viewer", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const dated = native("dated", null, {
    attachment: { type: "date" },
    rendered: [{ content: "Today is March 24." }],
    renderedRole: "system",
    type: "attachment",
  })
  await writeFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(dated)}\n`)
  const view = liveView(configDir)
  await view.restore()
  expect(() => view.drawn("e:dated")).toThrow("Expected a frame of e:dated")
  const row = claudeTimelineRow(dated, SESSION)
  if (row?.event === undefined) throw new Error("Expected the row's own event")
  view.publisher.backfill(agentStreamFramesSubject(SESSION), [
    { event: row.event, position: { at: AT } },
  ])
  expect(view.framesOf("e:dated")).toBe(1)
  expect(view.drawn("e:dated")).toMatchObject({
    at: AT,
    id: "e:dated",
    parts: [
      { text: "Claude Code date context:", type: "text" },
      { text: "Today is March 24.", type: "text" },
    ],
  })
})

function apiErrorRow(uuid: string, parentUuid: string, words: string) {
  return native(uuid, parentUuid, {
    isApiErrorMessage: true,
    message: {
      content: [text(words)],
      id: `${uuid}-message`,
      model: "<synthetic>",
      role: "assistant",
      stop_reason: "stop_sequence",
      type: "message",
    },
    type: "assistant",
  })
}

test("a turn whose reply failed shows a Claude Code notice with Claude Code's own error words, once, after a reload and live from the transcript", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const words = "API Error: 401 OAuth token has expired. Please run /login"
  const rows = [
    user("asked", null, "Summarize the log.", { origin: { kind: "user" } }),
    apiErrorRow("failed", "asked", words),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const failure = {
    content: words,
    eventKind: "notice",
    id: "failed",
    origin: "Claude Code reply failed",
    role: "event",
    timestamp: AT,
  } satisfies AgentStreamEvent
  const view = liveView(configDir)
  await view.restore()
  expect(view.replayed().map(({ eventKind, id, parts }) => [id, eventKind ?? null, parts])).toEqual(
    [
      ["u:asked", null, [text("Summarize the log.")]],
      ["e:failed", "notice", [text("Claude Code reply failed:"), text(words)]],
    ],
  )
  expect(claudeTimelineRow(rows[1] as Record<string, unknown>, SESSION)?.event).toEqual(failure)
  view.publisher.backfill(agentStreamFramesSubject(SESSION), [
    { event: failure, position: { at: AT } },
  ])
  expect(view.replayed().filter(({ id }) => id === "e:failed")).toHaveLength(1)
})

test("a reply Claude Code tried again and that then succeeded leaves no failure notice", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    user("asked", null, "Summarize the log.", { origin: { kind: "user" } }),
    native("retrying", "asked", {
      error: { status: 529 },
      level: "error",
      retryAttempt: 1,
      retryInMs: 500,
      subtype: "api_error",
      type: "system",
    }),
    assistant("answered", "retrying", "msg_ok", 0, text("The log is clean.")),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const view = liveView(configDir)
  await view.restore()
  expect(view.replayed().map(({ id }) => id)).toEqual(["u:asked", "a:native:msg_ok"])
  expect(rows.map((row) => claudeTimelineRow(row, SESSION)?.event)).toEqual([
    undefined,
    undefined,
    undefined,
  ])
})

test("a teammate's message shows its words under the teammate who sent it, as a card, after a reload, with no rendering saved, and the mod's own copy of it claims no kind", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const mailbox = native("mailbox", null, {
    attachment: {
      messages: [{ from: "researcher", text: "The survey is done." }],
      type: "teammate_mailbox",
    },
    type: "attachment",
  })
  await writeFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(mailbox)}\n`)
  const shown = [text("Claude Code teammate researcher:"), text("The survey is done.")]

  const live = liveView(configDir)
  live.record({
    at: AT,
    door: "delivery",
    kind: "append",
    message: {
      content: [text('<teammate-message teammate_id="researcher">The survey is done.')],
      name: "teammate_mailbox",
      type: "attachment",
    },
    origin: { kind: "engine" },
    uuid: "mailbox",
  })
  expect(live.drawn("e:mailbox")).not.toHaveProperty("eventKind")

  const reloaded = liveView(configDir)
  await reloaded.restore()
  expect(reloaded.replayed().map(({ eventKind, id, parts }) => [id, parts, eventKind])).toEqual([
    ["e:mailbox", shown, undefined],
  ])
})

test("a teammate mailbox of several senders names each, and each message keeps its sender's name before its words", () => {
  const row = claudeTimelineRow(
    native("mailbox", null, {
      attachment: {
        messages: [
          { from: "researcher", text: "The survey is done." },
          { from: "tester", text: "The tests pass." },
          { from: "not a name\nat all", text: "Unnamed words." },
          { from: "tester", text: "" },
        ],
        type: "teammate_mailbox",
      },
      type: "attachment",
    }),
    SESSION,
  )
  expect(row?.event).toEqual({
    content:
      "researcher: The survey is done.\n\ntester: The tests pass.\n\n(sender not recorded): Unnamed words.",
    id: "mailbox",
    origin: "Claude Code teammate researcher, tester, (sender not recorded)",
    role: "event",
    timestamp: AT,
  })
})

test("a teammate mailbox puts no message without a usable sender under the one teammate it names", () => {
  const drawn = (...messages: readonly Record<string, unknown>[]) => {
    const row = claudeTimelineRow(
      native("mailbox", null, {
        attachment: { messages, type: "teammate_mailbox" },
        type: "attachment",
      }),
      SESSION,
    )
    return [row?.event?.origin, row?.event?.content]
  }
  const known = { from: "researcher", text: "The survey is done." }
  for (const from of [undefined, 7, "", "not a name\nat all", "(sender not recorded)"]) {
    expect(drawn(known, { from, text: "Unnamed words." })).toEqual([
      "Claude Code teammate researcher, (sender not recorded)",
      "researcher: The survey is done.\n\n(sender not recorded): Unnamed words.",
    ])
    expect(drawn({ from, text: "Unnamed words." })).toEqual([
      "Claude Code teammate",
      "Unnamed words.",
    ])
  }
  expect(drawn(known, { ...known, text: "It is long." })).toEqual([
    "Claude Code teammate researcher",
    "The survey is done.\n\nIt is long.",
  ])
})

for (const carrier of ["a reannounce after a /clear", "an earlier catch-up"] as const) {
  test(`a transcript-only row ${carrier} sent does not go out again on a catch-up`, async () => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    const dated = native("dated", null, {
      attachment: { type: "date" },
      rendered: [{ content: "Today is March 24." }],
      renderedRole: "system",
      type: "attachment",
    })
    await writeFile(join(project, `${SESSION}.jsonl`), `${JSON.stringify(dated)}\n`)
    const view = liveView(configDir)
    const subject = agentStreamFramesSubject(SESSION)
    const row = claudeTimelineRow(dated, SESSION)
    if (row?.event === undefined) throw new Error("Expected the row's own event")
    const { event } = row
    const catchUp = () => view.publisher.backfill(subject, [{ event, position: { at: AT } }])
    if (carrier === "a reannounce after a /clear") {
      view.publisher.replaceConversation(subject, undefined, undefined, false)
      await view.restore()
      view.publisher.publishReplacement(subject)
    } else {
      await view.restore()
      catchUp()
    }
    expect(view.framesOf("e:dated")).toBe(1)
    catchUp()
    expect(view.framesOf("e:dated")).toBe(1)
  })
}

test("a read places a row at the place its identity keeps and every other row by the follower's rule", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    user("first", null, "The first prompt."),
    dateRow("context-1", "first"),
    dateRow("context-2", "context-1"),
    user("placed", "context-2", "A prompt whose identity keeps the place the follower gave it."),
    dateRow("context-3", "placed"),
    user("legacy", "context-3", "A prompt an older live view drew at its place."),
    user("drawn", "legacy", "A prompt an older live view drew at its own time."),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const identities = [
    { at: AT, place: AT + 10, uuid: "placed", visible: true },
    { at: AT, placed: true, uuid: "legacy", visible: true },
    { at: AT + 40, uuid: "drawn", visible: true },
  ]
  await writeFile(
    join(projects, `.${SESSION}.envoy-stream.jsonl`),
    identities.map((identity) => `${JSON.stringify(identity)}\n`).join(""),
  )
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  publisher.attachHistory(SESSION, source)
  expect(await publisher.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true)
  publisher.noteViewer()
  const messages = messagesOf(publisher.replay(SESSION).frames)
  expect(Object.fromEntries(messages.map(({ at, id }) => [id, at]))).toEqual({
    "e:context-1": AT + 1,
    "e:context-2": AT + 2,
    "e:context-3": AT + 11,
    "u:drawn": AT + 13,
    "u:first": AT,
    "u:legacy": AT + 12,
    "u:placed": AT + 10,
  })
})

test("a read places a row with no timestamp a millisecond after the row before it", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    user("first", null, "The first prompt."),
    { ...dateRow("untimed", "first"), timestamp: undefined },
    { ...dateRow("unreadable", "untimed"), timestamp: "not a time" },
    user("after", "unreadable", "A prompt after them."),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  publisher.attachHistory(SESSION, source)
  expect(await publisher.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true)
  publisher.noteViewer()
  expect(messagesOf(publisher.replay(SESSION).frames).map(({ at, id }) => ({ at, id }))).toEqual([
    { at: AT, id: "u:first" },
    { at: AT + 1, id: "e:untimed" },
    { at: AT + 2, id: "e:unreadable" },
    { at: AT + 3, id: "u:after" },
  ])
})

function hiddenRow(uuid: string, parentUuid: string | null) {
  return native(uuid, parentUuid, { attachment: { content: [], type: "todo" }, type: "attachment" })
}

function dateRow(uuid: string, parentUuid: string | null) {
  return native(uuid, parentUuid, {
    attachment: { type: "date" },
    rendered: [{ content: `The date context of ${uuid}.` }],
    renderedRole: "system",
    type: "attachment",
  })
}

const slot = 1 / SLOTS_PER_MS

function slotsOfAMillisecond(parentUuid: string | null) {
  return Array.from({ length: SLOTS_PER_MS - 1 }, (_, index) =>
    hiddenRow(`hidden-${index}`, index === 0 ? parentUuid : `hidden-${index - 1}`),
  )
}

test.each([
  ["a whole place", [dateRow("ready", null)], undefined, [], AT + slot],
  [
    "a whole place, before the row after it",
    [dateRow("ready", null), dateRow("after", "ready")],
    1,
    [],
    AT + slot,
  ],
  [
    "a slot after a whole place",
    [dateRow("ready", null), hiddenRow("hidden", "ready")],
    undefined,
    [],
    AT + 2 * slot,
  ],
  [
    "a slot the row's identity keeps",
    [dateRow("ready", null), hiddenRow("hidden", "ready")],
    undefined,
    [{ at: AT, place: AT + 5 * slot, uuid: "hidden", visible: true }],
    AT + 6 * slot,
  ],
  ["a slot before any whole place", [hiddenRow("hidden", null)], undefined, [], AT - 1 + 2 * slot],
  [
    "the last slot of a millisecond",
    [dateRow("ready", null), ...slotsOfAMillisecond("ready")],
    undefined,
    [],
    AT + 1,
  ],
  ["the last slot before any whole place", slotsOfAMillisecond(null), undefined, [], AT],
] as const)(
  "the restore cut after %s is the smallest place a later row can take",
  async (_label, rows, throughRow, kept, cut) => {
    const configDir = temp()
    const projects = join(configDir, "projects")
    const project = join(projects, "-workspace")
    await mkdir(project, { recursive: true })
    const lines = rows.map((row) => `${JSON.stringify(row)}\n`)
    await writeFile(join(project, `${SESSION}.jsonl`), lines.join(""))
    if (kept.length > 0) {
      await writeFile(
        join(projects, `.${SESSION}.envoy-stream.jsonl`),
        kept.map((identity) => `${JSON.stringify(identity)}\n`).join(""),
      )
    }
    const through =
      throughRow === undefined
        ? Number.POSITIVE_INFINITY
        : Buffer.byteLength(lines.slice(0, throughRow).join(""))
    const stream = createClaudeAgentStream({ isPane: false, now: () => AT, record: () => true })
    const read = await createClaudeTranscript({
      appendMessages: stream.appendMessages,
      canShowNativeAppend: stream.canShowNativeAppend,
      configDir,
      sessionId: SESSION,
      warn: (warning) => {
        throw new Error(warning)
      },
    }).read()
    expect(read?.liveFrom(through)).toBe(cut)
  },
  150_000,
)

test("a batch of parallel tool calls comes back with every call and every result", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const result = (uuid: string, parentUuid: string, toolUseId: string, output: string) =>
    native(uuid, parentUuid, {
      message: {
        content: [{ content: output, tool_use_id: toolUseId, type: "tool_result" }],
        role: "user",
      },
      sourceToolAssistantUUID: parentUuid,
      type: "user",
    })
  const rows = [
    user("u1", null, "read both files"),
    assistant("call-a", "u1", "msg_1", 0, {
      id: "toolu_A",
      input: { file_path: "a.txt" },
      name: "Read",
      type: "tool_use",
    }),
    assistant("call-b", "call-a", "msg_1", 1, {
      id: "toolu_B",
      input: { file_path: "b.txt" },
      name: "Read",
      type: "tool_use",
    }),
    result("result-a", "call-a", "toolu_A", "contents of a"),
    result("result-b", "call-b", "toolu_B", "contents of b"),
    assistant("a2", "result-b", "msg_2", 0, text("both read")),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  publisher.attachHistory(SESSION, source)
  expect(await publisher.restoreHistory(read, Number.POSITIVE_INFINITY, () => true)).toBe(true)
  publisher.noteViewer()
  const frames = publisher.replay(SESSION).frames
  const calls = frames.flatMap((frame) =>
    frame.kind === "message"
      ? frame.message.parts.flatMap((part) => (part.type === "tool-call" ? [part.toolCallId] : []))
      : [],
  )
  const results = frames.flatMap((frame) =>
    frame.kind === "tool-result" ? [[frame.result.toolCallId, frame.result.output]] : [],
  )
  expect(calls).toEqual(["toolu_A", "toolu_B"])
  expect(results).toEqual([
    ["toolu_A", "contents of a"],
    ["toolu_B", "contents of b"],
  ])
})

function at(offset: number) {
  return { timestamp: new Date(AT + offset).toISOString() }
}

async function reloadedTexts(rows: readonly object[]) {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    rows.map((row) => `${JSON.stringify(row)}\n`).join(""),
  )
  const view = liveView(configDir)
  await view.restore()
  return view
    .replayed()
    .flatMap(({ parts }) => parts.flatMap((part) => (part.type === "text" ? [part.text] : [])))
}

test.each([
  [5_000, ["the first question", "the first answer", "the second question", "the second answer"]],
  [5_001, ["the second question", "the second answer"]],
])(
  "a row whose parent the transcript lacks goes on from a row %i ms before it as Claude Code resumes it",
  async (gap, shown) => {
    const rows = [
      { ...user("q1", null, "the first question"), ...at(0) },
      { ...assistant("a1", "q1", "msg_1", 0, text("the first answer")), ...at(1_000) },
      { ...user("q2", "lost", "the second question"), ...at(1_000 + gap) },
      { ...assistant("a2", "q2", "msg_2", 0, text("the second answer")), ...at(2_000 + gap) },
    ]
    expect(await reloadedTexts(rows)).toEqual(shown)
  },
)

test("an answer Claude Code wrote above the prompt it answers shows once after a reload", async () => {
  const rows = [
    { ...user("q1", null, "the first question"), ...at(0) },
    { ...assistant("a2", "q2", "msg_2", 0, text("the second answer")), ...at(11_000) },
    { ...assistant("a1", "q1", "msg_1", 0, text("the first answer")), ...at(1_000) },
    { ...user("q2", "a1", "the second question"), ...at(10_000) },
  ]
  const shown = [
    "the first question",
    "the first answer",
    "the second question",
    "the second answer",
  ]
  expect((await reloadedTexts(rows)).toSorted()).toEqual(shown.toSorted())
})

test("a row whose parent the walk already took goes on from the row before it in time as Claude Code resumes it", async () => {
  const rows = [
    { ...user("q1", null, "the first question"), ...at(0) },
    { ...assistant("a1", "q1", "msg_1", 0, text("the first answer")), ...at(1_000) },
    { ...user("aside", "q2", "a row of the second question"), ...at(3_900) },
    { ...user("q2", "lost", "the second question"), ...at(4_000) },
    { ...assistant("a2", "q2", "msg_2", 0, text("the second answer")), ...at(4_500) },
  ]
  const shown = [
    "the first question",
    "the first answer",
    "a row of the second question",
    "the second question",
    "the second answer",
  ]
  expect(await reloadedTexts(rows)).toEqual(shown)
})

test("a row whose parent the transcript lacks stops when every row near it in time is later", async () => {
  const rows = [
    { ...user("later", null, "a later question"), ...at(2_000) },
    { ...user("q2", "lost", "the second question"), ...at(1_000) },
    { ...assistant("a2", "q2", "msg_2", 0, text("the second answer")), ...at(3_000) },
  ]
  expect(await reloadedTexts(rows)).toEqual(["the second question", "the second answer"])
})

test.each([
  ["a closer time earlier in the file", 1_000],
  ["the same time, the earlier row in the file", 3_000],
])("a row whose parent the transcript lacks goes on from %s", async (_, otherAt) => {
  const rows = [
    { ...user("chosen", null, "the chosen question"), ...at(3_000) },
    { ...user("other", null, "the other question"), ...at(otherAt) },
    { ...user("q2", "lost", "the second question"), ...at(4_000) },
    { ...assistant("a2", "q2", "msg_2", 0, text("the second answer")), ...at(5_000) },
  ]
  const shown = ["the chosen question", "the second question", "the second answer"]
  expect(await reloadedTexts(rows)).toEqual(shown)
})

test("a transcript that keeps growing by appends while it is read is still read", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const filler = "x".repeat(4_000)
  const rows: object[] = [user("u0", null, "start")]
  for (let index = 1; index <= 1_500; index += 1) {
    rows.push(user(`u${index}`, `u${index - 1}`, `${index} ${filler}`))
  }
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: () => undefined,
  })
  let last = 1_500
  let writing = true
  const writer = (async () => {
    while (writing) {
      last += 1
      await appendFile(path, `${JSON.stringify(user(`u${last}`, `u${last - 1}`, `${last}`))}\n`)
      await nextTurn()
    }
  })()
  const answers: boolean[] = []
  try {
    for (let attempt = 0; attempt < 3; attempt += 1)
      answers.push((await source.read()) !== undefined)
  } finally {
    writing = false
    await writer
  }
  expect(answers).toEqual([true, true, true])
})

function moveTimes(path: string): void {
  const later = new Date(statSync(path).mtimeMs + 1_000)
  utimesSync(path, later, later)
}

function steppedClock(resumesAt?: readonly number[]) {
  let elapsed = 0
  let pauses = 0
  const actions = new Map<number, () => void>()
  const clock: TranscriptClock = {
    now: () => elapsed,
    async sleep(ms) {
      const resume = resumesAt?.[pauses]
      if (resumesAt !== undefined && resume === undefined) {
        throw new Error(`unexpected retry after ${elapsed} ms`)
      }
      elapsed = Math.max(elapsed + ms, resume ?? 0)
      pauses += 1
      actions.get(pauses)?.()
      await nextTurn()
    },
  }
  return {
    clock,
    elapsed: () => elapsed,
    pauses: () => pauses,
    afterPauses(count: number, action: () => void): void {
      actions.set(pauses + count, action)
    },
    async finishAppendDuringRetry<T>(
      read: () => Promise<T>,
      append: () => void,
      retryCount = 1,
    ): Promise<T> {
      const paused = Promise.withResolvers<void>()
      const writer = Promise.withResolvers<void>()
      const appendAt = pauses + retryCount
      actions.set(appendAt, paused.resolve)
      const sleep = clock.sleep
      clock.sleep = async (ms) => {
        await sleep(ms)
        if (pauses === appendAt) await writer.promise
      }
      const reading = read()
      try {
        const retried = await Promise.race([
          paused.promise.then(() => true),
          reading.then(() => false),
        ])
        expect(retried).toBe(true)
        append()
      } finally {
        writer.resolve()
        clock.sleep = sleep
        await reading
      }
      expect(elapsed).toBeGreaterThan(0)
      expect(pauses).toBe(appendAt)
      return reading
    },
  }
}

const refusalBoundary = [1_490, 1_500] as const
const sharedReplayWindow = [1_000, ...Array.from({ length: 50 }, (_, i) => 1_010 + i * 10)] as const
const indexingRefusal = (file: string) =>
  `${TRANSCRIPT_READ_FAILED} — the ${file} changed during indexing and stayed changed past the read's 1500 ms wait`
const bodyRefusal = (file: string) =>
  `${TRANSCRIPT_READ_FAILED} — the ${file} stayed changed in place, without growing, past the read's 1500 ms wait`

async function twoRowTranscript(atFirstRow: (path: string) => void, clock?: TranscriptClock) {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const rows = [user("u1", null, "first"), user("u2", "u1", "second")]
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const warnings: string[] = []
  const source = createClaudeTranscript({
    appendMessages: (...args) => {
      if (args[2] === "metadata" && args[0].uuid === "u1") atFirstRow(path)
      return stream.appendMessages(...args)
    },
    canShowNativeAppend: stream.canShowNativeAppend,
    ...(clock === undefined ? {} : { clock }),
    configDir,
    sessionId: SESSION,
    warn: (warning) => warnings.push(warning),
  })
  return { configDir, path, source, warnings }
}

const appendedRow = `${JSON.stringify(user("u3", "u2", "appended"))}\n`

test("a read whose transcript's times move without growth while it indexes reads again and answers", async () => {
  let passes = 0
  const time = steppedClock()
  const { source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes === 1) moveTimes(path)
    if (passes === 2) appendFileSync(path, appendedRow)
  }, time.clock)
  const read = await source.read()
  expect(read).toBeDefined()
  expect([...(read?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  expect(passes).toBe(2)
  expect(warnings).toEqual([])
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }, { tag: "u3" }])
  expect(warnings).toEqual([])
})

test("a read whose transcript grew since its stamp and is still in an append at the end check reads again and answers once the append completes", async () => {
  const time = steppedClock()
  let passes = 0
  let armed: { path: string; stats: number } | undefined
  const { path, source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes !== 1) return
    appendFileSync(path, appendedRow)
    armed = { path, stats: 2 }
  }, time.clock)
  const realStat = fs.stat
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    if (armed !== undefined && args[0] === armed.path) {
      armed.stats -= 1
      if (armed.stats === 0) {
        moveTimes(armed.path)
        armed = undefined
      }
    }
    return realStat(...args)
  }) as typeof fs.stat)
  try {
    const read = await time.finishAppendDuringRetry(
      () => source.read(),
      () => appendFileSync(path, `${JSON.stringify(user("u4", "u3", "completed"))}\n`),
    )
    expect([...(read?.messages ?? [])]).toMatchObject([
      { tag: "u1" },
      { tag: "u2" },
      { tag: "u3" },
      { tag: "u4" },
    ])
    expect(warnings).toEqual([])
    expect(passes).toBe(2)
  } finally {
    stats.mockRestore()
  }
})

test("a read whose transcript's times keep moving without growth is refused at the bound, with a warning", async () => {
  let passes = 0
  const time = steppedClock(refusalBoundary)
  const { source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    moveTimes(path)
  }, time.clock)
  const read = await source.read()
  expect(read).toBeUndefined()
  expect(passes).toBe(3)
  expect(warnings).toEqual([indexingRefusal("transcript")])
  expect(time.pauses()).toBe(2)
  expect(time.elapsed()).toBe(refusalBoundary[1])
  expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
})

test("a read whose transcript is replaced while it indexes is refused at once with a warning, and the next read indexes the new file", async () => {
  const rows = [user("r1", null, "replaced first"), user("r2", "r1", "replaced second")]
  let calls = 0
  const { source, warnings } = await twoRowTranscript((path) => {
    calls += 1
    if (calls !== 1) return
    const replacement = `${path}.replacement`
    writeFileSync(replacement, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
    renameSync(replacement, path)
  })
  expect(await source.read()).toBeUndefined()
  expect(calls).toBe(1)
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toStartWith(
    `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
  )
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "r1" }, { tag: "r2" }])
  expect(warnings).toHaveLength(1)
})

test("a read whose cached transcript is replaced after it is opened is refused at once with a warning, and the next read indexes the new file", async () => {
  const { path, source, warnings } = await twoRowTranscript(() => undefined)
  const cached = await source.read()
  expect([...(cached?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  const rows = [user("r1", null, "replaced first"), user("r2", "r1", "replaced second")]
  const replacement = `${path}.replacement`
  writeFileSync(replacement, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const realOpen = fs.open
  let opens = 0
  const spy = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== path) return opened
    opens += 1
    if (opens !== 1) return opened
    const stat = opened.stat.bind(opened)
    opened.stat = (async (...input: Parameters<typeof stat>) => {
      const stats = await stat(...input)
      renameSync(replacement, path)
      return stats
    }) as typeof opened.stat
    return opened
  })
  try {
    expect(await source.read()).toBeUndefined()
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toStartWith(
      `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
    )
    expect(opens).toBe(1)
  } finally {
    spy.mockRestore()
  }
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "r1" }, { tag: "r2" }])
  expect(warnings).toHaveLength(1)
})

test("a read whose cached transcript's times move without growth after it is opened reads again and answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const cached = await source.read()
  expect([...(cached?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  let armed = true
  const realStat = fs.stat
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    if (armed && args[0] === path) {
      armed = false
      moveTimes(path)
    }
    return realStat(...args)
  }) as typeof fs.stat)
  try {
    const read = await time.finishAppendDuringRetry(
      () => source.read(),
      () => appendFileSync(path, appendedRow),
    )
    expect([...(read?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }, { tag: "u3" }])
    expect(warnings).toEqual([])
  } finally {
    stats.mockRestore()
  }
})

test("a read whose transcript is truncated while it indexes is refused at once with a warning, and the next read indexes the empty file", async () => {
  let calls = 0
  const { source, warnings } = await twoRowTranscript((path) => {
    calls += 1
    if (calls === 1) truncateSync(path, 0)
  })
  expect(await source.read()).toBeUndefined()
  expect(calls).toBe(1)
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toStartWith(
    `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
  )
  const next = await source.read()
  if (next === undefined) throw new Error("Expected the truncated transcript")
  expect([...next.messages]).toEqual([])
  expect(warnings).toHaveLength(1)
})

test("a read whose transcript shrinks between the end check's two stats is refused at once with a warning, and the next read indexes the shorter file", async () => {
  const firstRow = `${JSON.stringify(user("u1", null, "first"))}\n`
  let passes = 0
  let armed: { path: string; stats: number } | undefined
  const { path, source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes !== 1) return
    moveTimes(path)
    armed = { path, stats: 2 }
  })
  const realStat = fs.stat
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    if (armed !== undefined && args[0] === armed.path) {
      armed.stats -= 1
      if (armed.stats === 0) {
        truncateSync(armed.path, firstRow.length)
        armed = undefined
      }
    }
    return realStat(...args)
  }) as typeof fs.stat)
  const realOpen = fs.open
  let opens = 0
  const opened = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === path) opens += 1
    return realOpen(...args)
  })
  try {
    expect(await source.read()).toBeUndefined()
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toStartWith(
      `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
    )
    expect(opens).toBe(1)
  } finally {
    opened.mockRestore()
    stats.mockRestore()
  }
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "u1" }])
  expect(warnings).toHaveLength(1)
})

test("a read whose index pass ends short of the size it began with is refused at once with a warning, and the next read indexes the whole file", async () => {
  const { path, source, warnings } = await twoRowTranscript(() => undefined)
  const chunk = 256 * 1024
  const filler = `${JSON.stringify({ type: "api-request", synthetic: "x".repeat(1_000) })}\n`
  await appendFile(path, `${filler.repeat(300)}${appendedRow}`)
  const realOpen = fs.open
  let opens = 0
  let shortened = false
  const spy = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== path) return opened
    opens += 1
    const read = opened.read.bind(opened)
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      if (shortened || position !== chunk) return read(buffer, offset, length, position)
      shortened = true
      return { buffer, bytesRead: 0 }
    }) as typeof opened.read
    return opened
  })
  try {
    expect(await source.read()).toBeUndefined()
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toStartWith(
      `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
    )
    expect(opens).toBe(1)
  } finally {
    spy.mockRestore()
  }
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }, { tag: "u3" }])
  expect(warnings).toHaveLength(1)
})

test("a body read whose snapshot's times move without growth while it runs answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    time.afterPauses(3, () => appendFileSync(path, appendedRow))
    return "bodies"
  })
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
})

test("a body read that starts while an append is in progress answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  moveTimes(path)
  let appended = false
  const answer = await time.finishAppendDuringRetry(
    () =>
      read.withMessageBodies(async () => {
        expect(appended).toBe(true)
        return "bodies"
      }),
    () => {
      appendFileSync(path, appendedRow)
      appended = true
    },
    3,
  )
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
})

test("a body read whose snapshot's times stay moved without growth through every re-check is refused with a warning", async () => {
  const time = steppedClock(refusalBoundary)
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toEqual([bodyRefusal("transcript")])
  expect(time.pauses()).toBe(2)
  expect(time.elapsed()).toBe(refusalBoundary[1])
})

test("a body read whose snapshot's append stays in progress for a second answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const answer = await time.finishAppendDuringRetry(
    () =>
      read.withMessageBodies(async () => {
        moveTimes(path)
        return "bodies"
      }),
    () => appendFileSync(path, appendedRow),
    100,
  )
  expect(answer).toBe("bodies")
  expect(time.elapsed()).toBe(1_000)
  expect(warnings).toEqual([])
})

test("a body read whose row-identity index's times stay moved without growth is refused with a warning", async () => {
  const time = steppedClock(refusalBoundary)
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await writeFile(
    identities,
    `${JSON.stringify({ at: AT, place: AT + 42, uuid: "u1", visible: true })}\n`,
  )
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect(placesOf(read)).toEqual([
    { at: AT + 42, tag: "u1" },
    { at: AT + 43, tag: "u2" },
  ])
  const answer = await read.withMessageBodies(async () => {
    moveTimes(identities)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toEqual([bodyRefusal("row-identity index")])
  expect(time.pauses()).toBe(2)
  expect(time.elapsed()).toBe(refusalBoundary[1])
})

test("a body read whose row-identity index is in an append during its bodies answers once the append completes", async () => {
  const time = steppedClock()
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await writeFile(
    identities,
    `${JSON.stringify({ at: AT, place: AT + 42, uuid: "u1", visible: true })}\n`,
  )
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect(placesOf(read)).toEqual([
    { at: AT + 42, tag: "u1" },
    { at: AT + 43, tag: "u2" },
  ])
  const appendedIdentity = `${JSON.stringify({ at: AT + 43, uuid: "u2", visible: true })}\n`
  const answer = await time.finishAppendDuringRetry(
    () =>
      read.withMessageBodies(async () => {
        moveTimes(identities)
        return "bodies"
      }),
    () => appendFileSync(identities, appendedIdentity),
    3,
  )
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
})

test("a body read whose row-identity index is replaced during its bodies is refused in silence", async () => {
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  const identity = `${JSON.stringify({ at: AT, place: AT + 42, uuid: "u1", visible: true })}\n`
  await writeFile(identities, identity)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect(placesOf(read)).toEqual([
    { at: AT + 42, tag: "u1" },
    { at: AT + 43, tag: "u2" },
  ])
  const answer = await read.withMessageBodies(async () => {
    const replacement = `${identities}.replacement`
    writeFileSync(replacement, identity)
    renameSync(replacement, identities)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toEqual([])
})

test("a read whose row-identity index's times keep moving without growth while it indexes is refused at the bound, with a warning that names the index", async () => {
  const time = steppedClock(refusalBoundary)
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await writeFile(identities, `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`)
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== identities) return opened
    const read = opened.read.bind(opened)
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      moveTimes(identities)
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const read = await source.read()
    expect(read).toBeUndefined()
    expect(warnings).toEqual([indexingRefusal("row-identity index")])
    expect(time.pauses()).toBe(2)
    expect(time.elapsed()).toBe(refusalBoundary[1])
    expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
  }
})

test("a read whose row-identity index changes for a second before it settles and whose transcript then keeps changing is refused at the read's one bound, inside the replay's deadline", async () => {
  const time = steppedClock(sharedReplayWindow)
  let changing = true
  let passes = 0
  let firstPassAt: number | undefined
  time.afterPauses(1, () => {
    changing = false
  })
  const { configDir, source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    firstPassAt ??= time.elapsed()
    moveTimes(path)
  }, time.clock)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await writeFile(identities, `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`)
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== identities) return opened
    const read = opened.read.bind(opened)
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      if (changing) moveTimes(identities)
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const read = await source.read()
    expect(read).toBeUndefined()
    expect(firstPassAt).toBe(sharedReplayWindow[0])
    expect(passes).toBe(51)
    expect(warnings).toEqual([indexingRefusal("transcript")])
    expect(time.pauses()).toBe(51)
    expect(time.elapsed()).toBe(refusalBoundary[1])
    expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
  }
})

test("a body read after an index read that waited a second for its transcript is refused at the read's one bound, inside the replay's deadline", async () => {
  const time = steppedClock(sharedReplayWindow)
  let changing = true
  time.afterPauses(1, () => {
    changing = false
  })
  const { path, source, warnings } = await twoRowTranscript((path) => {
    if (changing) moveTimes(path)
  }, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect(time.elapsed()).toBe(sharedReplayWindow[0])
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toEqual([bodyRefusal("transcript")])
  expect(time.pauses()).toBe(51)
  expect(time.elapsed()).toBe(refusalBoundary[1])
  expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
})

test("indexes a split UTF-8 row only once complete and drops offsets after a rewrite", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(project, { recursive: true })
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const indexed: string[] = []
  const source = createClaudeTranscript({
    appendMessages: (...args) => {
      if (args[2] === "metadata") indexed.push(args[0].uuid)
      return stream.appendMessages(...args)
    },
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const first = `${JSON.stringify(user("first", null, "début"))}\n`
  const longText = "🦉界é".repeat(68_000)
  const large = Buffer.from(JSON.stringify(user("large", "first", longText)))
  const split = large.indexOf(Buffer.from("🦉")) + 1
  const next = `${JSON.stringify(user("plugin", "large", "未送信", { promptSource: "plugin" }))}\n`
  await writeFile(path, first)
  await appendFile(path, large.subarray(0, split))
  expect(Array.from((await source.read())?.messages ?? [])).toMatchObject([{ tag: "first" }])
  await appendFile(path, large.subarray(split))
  expect(Array.from((await source.read())?.messages ?? [])).toMatchObject([{ tag: "first" }])
  expect(indexed).toEqual(["first"])

  await appendFile(path, `\n${next}`)
  const finished = await source.read()
  if (finished?.withMessageBodies === undefined) throw new Error("Expected an indexed transcript")
  expect([...finished.messages]).toMatchObject([{ tag: "first" }, { tag: "large" }])
  expect(indexed).toEqual(["first", "large", "plugin"])
  const bodies = await finished.withMessageBodies(async (body) => {
    const [, large] = [...finished.messages]
    if (large === undefined) throw new Error("Expected the indexed large row")
    return body(large)
  })
  expect(bodies).toMatchObject({ content: [text(longText)], tag: "large" })

  await writeFile(
    identities,
    `${JSON.stringify({ at: AT, place: AT + 17, uuid: "plugin", visible: true })}\n`,
  )
  expect(placesOf(await source.read())).toEqual([
    { at: AT, tag: "first" },
    { at: AT + 1, tag: "large" },
    { at: AT + 17, tag: "plugin" },
  ])
  expect(indexed).toEqual(["first", "large", "plugin"])

  const middle = "🦉界é".length * 34_000
  const changed = `${longText.slice(0, middle)}🦅${longText.slice(middle + "🦉".length)}`
  const rewritten = `${JSON.stringify(user("large", "first", changed))}\n`
  const appended = `${JSON.stringify(user("after", "plugin", "after the rewrite"))}\n`
  await writeFile(path, `${first}${rewritten}${next}${appended}`)
  expect(await finished.withMessageBodies(async () => "stale snapshot")).toBeUndefined()
  const updated = await source.read()
  if (updated?.withMessageBodies === undefined) throw new Error("Expected the rewritten transcript")
  const messages = [...updated.messages]
  expect(messages).toMatchObject([
    { tag: "first" },
    { tag: "large" },
    { tag: "plugin" },
    { tag: "after" },
  ])
  const largeRow = messages[1]
  if (largeRow === undefined) throw new Error("Expected the rewritten large row")
  expect(await updated.withMessageBodies((body) => body(largeRow))).toMatchObject({
    content: [text(changed)],
    tag: "large",
  })
})

test("same-size rewrites, replacement and truncation invalidate native offsets", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const first = `${JSON.stringify(user("one", null, "first"))}\n`
  const second = `${JSON.stringify(user("two", null, "again"))}\n`
  const third = `${JSON.stringify(user("new", null, "third"))}\n`
  expect(second.length).toBe(first.length)
  expect(third.length).toBe(first.length)
  await writeFile(path, first)
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const beforeRewrite = await source.read()
  expect([...(beforeRewrite?.messages ?? [])]).toMatchObject([{ tag: "one" }])
  await writeFile(path, second)
  await fs.utimes(path, new Date(AT), new Date(AT))
  expect(await beforeRewrite?.withMessageBodies(async () => "stale")).toBeUndefined()

  const beforeReplacement = await source.read()
  expect([...(beforeReplacement?.messages ?? [])]).toMatchObject([{ tag: "two" }])
  const replacement = join(project, "replacement")
  await writeFile(replacement, third)
  await fs.rename(replacement, path)
  expect(await beforeReplacement?.withMessageBodies(async () => "stale")).toBeUndefined()

  const beforeTruncation = await source.read()
  expect([...(beforeTruncation?.messages ?? [])]).toMatchObject([{ tag: "new" }])
  await fs.truncate(path, 0)
  expect(await beforeTruncation?.withMessageBodies(async () => "stale")).toBeUndefined()
  expect(Array.from((await source.read())?.messages ?? [])).toEqual([])
})

test("an indexed body changed between the anchors is rejected and indexed again", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const filler = `${JSON.stringify({ type: "api-request", synthetic: "x".repeat(16_000) })}\n`
  const original = `${JSON.stringify(user("first", null, "original body"))}\n`
  const rewritten = `${JSON.stringify(user("first", null, "rewritten one"))}\n`
  expect(rewritten.length).toBe(original.length)
  await writeFile(path, `${filler}${original}${filler.repeat(4)}`)
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  const snapshot = await source.read()
  const [first] = [...(snapshot?.messages ?? [])]
  if (snapshot === undefined || first === undefined) throw new Error("Expected the original row")
  const file = await fs.open(path, "r+")
  try {
    await file.write(rewritten, filler.length)
  } finally {
    await file.close()
  }
  await appendFile(path, filler)
  expect(await snapshot.withMessageBodies((body) => body(first))).toBeUndefined()
  const updated = await source.read()
  const [row] = [...(updated?.messages ?? [])]
  if (updated === undefined || row === undefined) throw new Error("Expected the rewritten row")
  expect(await updated.withMessageBodies((body) => body(row))).toMatchObject({
    content: [text("rewritten one")],
    tag: "first",
  })
})

test("the annotation sweep removes only indexes with a missing native transcript", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  await mkdir(project, { recursive: true })
  const kept = join(projects, `.${SESSION}.envoy-stream.jsonl`)
  const orphan = join(projects, ".orphan.envoy-stream.jsonl")
  const uncertain = join(projects, ".uncertain.envoy-stream.jsonl")
  const unrelated = join(projects, ".other.jsonl")
  const similar = join(projects, ".directory.envoy-stream.jsonl")
  const nativePath = join(project, `${SESSION}.jsonl`)
  const row = `${JSON.stringify(user("first", null, "native text"))}\n`
  const annotation = `${JSON.stringify({ at: AT + 42, uuid: "first", visible: true })}\n`
  await Promise.all([
    writeFile(nativePath, row),
    writeFile(kept, annotation),
    writeFile(orphan, annotation),
    writeFile(uncertain, annotation),
    writeFile(unrelated, "unrelated"),
    mkdir(similar),
    mkdir(join(project, "uncertain.jsonl")),
  ])

  await pruneClaudeTranscriptAnnotations(configDir)

  await expect(fs.stat(orphan)).rejects.toMatchObject({ code: "ENOENT" })
  expect(await fs.readFile(kept, "utf8")).toBe(annotation)
  expect(await fs.readFile(uncertain, "utf8")).toBe(annotation)
  expect(await fs.readFile(unrelated, "utf8")).toBe("unrelated")
  expect(await fs.readFile(nativePath, "utf8")).toBe(row)
  expect((await fs.stat(similar)).isDirectory()).toBe(true)
})

test("the annotation sweep keeps all orphan indexes when a project directory cannot be read", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  await mkdir(join(projects, "-workspace"), { recursive: true })
  const loop = join(projects, "unreadable")
  const orphans = [
    join(projects, ".first.envoy-stream.jsonl"),
    join(projects, ".second.envoy-stream.jsonl"),
  ]
  const annotation = "annotation\n"
  await Promise.all([fs.symlink(loop, loop), ...orphans.map((path) => writeFile(path, annotation))])

  await pruneClaudeTranscriptAnnotations(configDir)

  for (const orphan of orphans) expect(await fs.readFile(orphan, "utf8")).toBe(annotation)
})

test("the annotation sweep finds owners through directory links and skips file links", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const target = join(configDir, "linked-project")
  await Promise.all([mkdir(projects), mkdir(target)])
  const native = join(target, `${SESSION}.jsonl`)
  const kept = join(projects, `.${SESSION}.envoy-stream.jsonl`)
  const orphan = join(projects, ".orphan.envoy-stream.jsonl")
  const fileLink = join(projects, ".linked-file.envoy-stream.jsonl")
  const annotation = "annotation\n"
  await Promise.all([
    writeFile(native, "native\n"),
    writeFile(kept, annotation),
    writeFile(orphan, annotation),
    fs.symlink(target, join(projects, "-linked-workspace")),
    fs.symlink(native, fileLink),
  ])

  await pruneClaudeTranscriptAnnotations(configDir)

  expect(await fs.readFile(kept, "utf8")).toBe(annotation)
  await expect(fs.stat(orphan)).rejects.toMatchObject({ code: "ENOENT" })
  expect(await fs.readlink(fileLink)).toBe(native)
  expect(await fs.readFile(native, "utf8")).toBe("native\n")
})

test("a row reported before its native transcript exists keeps its live identity", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  const index = join(projects, `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(project, { recursive: true })
  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const options = {
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning: string) => {
      throw new Error(warning)
    },
  }
  const source = createClaudeTranscript(options)
  const missing = Promise.withResolvers<void>()
  const realStat = fs.stat
  const observeMissing = async (...args: Parameters<typeof realStat>) => {
    try {
      return await realStat(...args)
    } catch (error) {
      if (args[0] === path) missing.resolve()
      throw error
    }
  }
  const stats = spyOn(fs, "stat").mockImplementation(observeMissing as typeof realStat)
  try {
    source.noteRow({ at: AT, place: AT + 42, uuid: "first", visible: true })
    await settled("the persistence seeing the native transcript missing", missing.promise)
    await nextTurn()
    await expect(fs.stat(index)).rejects.toMatchObject({ code: "ENOENT" })
  } finally {
    stats.mockRestore()
  }
  await writeFile(path, `${JSON.stringify(user("first", null, "native text"))}\n`)
  const stored = Promise.withResolvers<void>()
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const file = await realOpen(...args)
    if (args[0] === index) {
      const write = file.writeFile.bind(file)
      file.writeFile = async (...input) => {
        await write(...input)
        stored.resolve()
      }
    }
    return file
  })
  try {
    const firstRead = await source.read()
    expect(placesOf(firstRead)).toEqual([{ at: AT + 42, tag: "first" }])
    await settled("the index identity write through the spied writeFile", stored.promise)
    const resumed = await createClaudeTranscript(options).read()
    expect(placesOf(resumed)).toEqual([{ at: AT + 42, tag: "first" }])
  } finally {
    opens.mockRestore()
  }
})

test("a pane's Envoy card restores as the card it was live, and a person's row of a card's shape stays the person's", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${promptLine("card", null, 1, PANE_CARD)}${promptLine("person", "card", 2, PERSON_CARD)}`,
  )
  const live = liveView(configDir, { isPane: true })
  live.record(prompt("card", 1, PANE_CARD), paneCardText(PANE_CARD))
  live.record(prompt("person", 2, PERSON_CARD))
  const drawn = live.replayed()
  expect(drawn.map(({ id, parts }) => [id, parts])).toEqual([
    ["e:card", CARD_PARTS],
    ["u:person", PERSON_CARD],
  ])
  await identitiesSaved(configDir, ["card", "person"])

  const restarted = liveView(configDir, { isPane: true })
  await restarted.restore()
  expect(restarted.replayed()).toEqual(drawn)
})

const TAKEN = {
  body: "Ship the release.\n\n  Keep **this** line, and [that] one.",
  eventId: "evt-taken",
  messageId: "55555555-5555-4555-8555-555555555555",
}
const TAKEN_IN_TURN = {
  body: "Hold the deploy.\nThen tell me why.",
  eventId: "evt-taken-in-turn",
  messageId: "66666666-6666-4666-8666-666666666666",
}

function sendCard(send: typeof TAKEN): string {
  return renderInbound(
    personSendFrame({ ...send, session: SESSION }),
    SESSION,
    legacyAgentSubject(SESSION),
  ).content
}

function issueCard(): string {
  return renderInbound(
    issueMessageFrame({
      body: TAKEN.body,
      eventId: "evt-issue",
      messageId: "77777777-7777-4777-8777-777777777777",
    }),
    SESSION,
    ISSUE_MESSAGE_TOPIC,
  ).content
}

function framed(card: string) {
  return [text(`The claude-envoy plugin sent a message:\n${card}`)]
}

function splitCard(card: string) {
  const at = card.lastIndexOf("\n")
  return [text(card.slice(0, at)), text(card.slice(at + 1))]
}

async function cardTakeView(configDir: string, turns: string, isPane: boolean) {
  const state = userTurnState(turns, await readUserTurnState(turns))
  const claude = modSession({
    link: { connected: () => false, request: () => Promise.reject(new Error("no mod")) },
    warn: () => undefined,
  })
  const router = createUserTurnRouter({
    ...NO_TRANSCRIPT,
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: claude,
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: () => undefined,
    ...(isPane ? { inbox: async () => "taken" as const } : {}),
  })
  const aged = new Set<string>()
  const live = liveView(configDir, {
    appendedRow: (row) => !aged.has(row) && claude.appendedRow(row),
    isPane,
    tagFor: (row) => (aged.has(row) ? undefined : state.messageOf(row)),
  })
  return {
    ...live,
    state,
    age(uuids: readonly string[]): void {
      for (const uuid of uuids) aged.add(uuid)
    },
    draw(event: AppendEvent, paneCard?: string): void {
      claude.observe(event)
      router.observe(event)
      live.record(event, paneCard)
    },
  }
}

async function readAfterTheRecordsAreGone(
  isPane: boolean,
  lines: readonly string[],
  draw: (record: (event: AppendEvent, paneCard?: string) => void) => void,
) {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  await writeFile(path, lines.join(""))
  const turns = join(configDir, "turns.json")
  const live = await cardTakeView(configDir, turns, isPane)
  draw((event, paneCard) => live.draw(event, paneCard))
  const drawn = live.replayed()
  const published = drawn.map(({ id }) => live.drawn(id))
  const rows = drawn.map(({ id }) => id.slice(2))
  const last = rows.at(-1)
  if (last === undefined) throw new Error("Expected the live view to draw the rows")
  await identitiesSaved(configDir, rows)
  await live.state.idle()
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  const saved = await readFile(index, "utf8")
  for (const { parts } of drawn) {
    for (const part of parts) {
      if (part.type === "text") expect(saved).not.toContain(JSON.stringify(part.text).slice(1, -1))
    }
  }
  await live.restore()
  live.age(rows)

  await live.restore()
  expect(live.replayed()).toEqual(drawn)
  const restarted = await cardTakeView(configDir, turns, isPane)
  restarted.age(rows)
  await restarted.restore()
  expect(restarted.replayed()).toEqual(drawn)

  const later = personTurns(last, 10, AGENT_STREAM_LIMITS.historyMessages)
  await appendFile(path, later.lines)
  for (const event of later.events) live.draw(event)
  await identitiesSaved(
    configDir,
    later.events.map(({ uuid }) => uuid),
  )
  expect(await live.earlierPage()).toEqual(published)
  const next = await cardTakeView(configDir, turns, isPane)
  next.age(rows)
  await next.restore()
  expect(await next.earlierPage()).toEqual(published)
  return drawn
}

test("a person's Send a terminal session took as a card restores as the person's tagged row it was live", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const plugin = { kind: "plugin", name: "claude-envoy" } as const
  const idleCard = sendCard(TAKEN)
  const turnCard = sendCard(TAKEN_IN_TURN)
  const issue = issueCard()
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    [
      promptLine("idle-card", null, 1, framed(idleCard), {
        origin: plugin,
        promptSource: "plugin",
      }),
      promptLine("turn-card", "idle-card", 2, [text(turnCard)], { isMeta: true }),
      promptLine("issue-card", "turn-card", 3, framed(issue), {
        origin: plugin,
        promptSource: "plugin",
      }),
    ].join(""),
  )
  const turns = join(configDir, "turns.json")
  const live = await cardTakeView(configDir, turns, false)
  live.draw({
    ...prompt("idle-card", 1, framed(idleCard), plugin),
    dispatchMessageId: TAKEN.messageId,
    wrote: "message",
  })
  live.draw({
    at: AT + 2,
    dispatchMessageId: TAKEN_IN_TURN.messageId,
    door: "note",
    kind: "append",
    message: { content: [text(turnCard)], isMeta: true, role: "user", type: "user" },
    origin: plugin,
    uuid: "turn-card",
    wrote: "message",
  })
  live.draw({ ...prompt("issue-card", 3, framed(issue), plugin), wrote: "message" })
  const drawn = live.replayed()
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:idle-card", TAKEN.messageId, [text("Envoy message from alice:"), text(TAKEN.body)]],
    [
      "u:turn-card",
      TAKEN_IN_TURN.messageId,
      [text("Envoy message from alice:"), text(TAKEN_IN_TURN.body)],
    ],
    ["e:issue-card", undefined, [text("Envoy message from dispatch:"), text(issue)]],
  ])
  expect(drawn.map(({ sender }) => sender)).toEqual(["alice", "alice", undefined])
  await identitiesSaved(configDir, ["idle-card", "turn-card", "issue-card"])
  await live.state.idle()

  const restarted = await cardTakeView(configDir, turns, false)
  await restarted.restore()
  expect(restarted.replayed()).toEqual(drawn)
})

test("a person's Send a pane took as a card restores as the person's tagged row it was live", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const sent = splitCard(sendCard(TAKEN))
  const issue = splitCard(issueCard())
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    [
      promptLine("pane-card", null, 1, sent),
      promptLine("pane-issue", "pane-card", 2, issue),
      promptLine("pane-copy", "pane-issue", 3, sent),
    ].join(""),
  )
  const turns = join(configDir, "turns.json")
  const live = await cardTakeView(configDir, turns, true)
  live.draw(
    { ...prompt("pane-card", 1, sent), dispatchMessageId: TAKEN.messageId },
    paneCardText(sent),
  )
  live.draw(prompt("pane-issue", 2, issue), paneCardText(issue))
  live.draw(prompt("pane-copy", 3, sent))
  const drawn = live.replayed()
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:pane-card", TAKEN.messageId, [text("Envoy message from alice:"), text(TAKEN.body)]],
    ["e:pane-issue", undefined, [text("Envoy message from dispatch:"), text(issueCard())]],
    ["u:pane-copy", undefined, sent],
  ])
  expect(drawn.map(({ sender }) => sender)).toEqual(["alice", undefined, undefined])
  await identitiesSaved(configDir, ["pane-card", "pane-issue", "pane-copy"])
  await live.state.idle()

  const restarted = await cardTakeView(configDir, turns, true)
  await restarted.restore()
  expect(restarted.replayed()).toEqual(drawn)
})

test("a person's Send a terminal session took as a card reads as the person's tagged row once the session's records of it are gone", async () => {
  const plugin = { kind: "plugin", name: "claude-envoy" } as const
  const idleCard = sendCard(TAKEN)
  const turnCard = sendCard(TAKEN_IN_TURN)
  const issue = issueCard()
  const lines = [
    promptLine("idle-card", null, 1, framed(idleCard), {
      origin: plugin,
      promptSource: "plugin",
    }),
    promptLine("turn-card", "idle-card", 2, [text(turnCard)], { isMeta: true }),
    promptLine("issue-card", "turn-card", 3, framed(issue), {
      origin: plugin,
      promptSource: "plugin",
    }),
  ]
  const drawn = await readAfterTheRecordsAreGone(false, lines, (draw) => {
    draw({
      ...prompt("idle-card", 1, framed(idleCard), plugin),
      dispatchMessageId: TAKEN.messageId,
      wrote: "message",
    })
    draw({
      at: AT + 2,
      dispatchMessageId: TAKEN_IN_TURN.messageId,
      door: "note",
      kind: "append",
      message: { content: [text(turnCard)], isMeta: true, role: "user", type: "user" },
      origin: plugin,
      uuid: "turn-card",
      wrote: "message",
    })
    draw({ ...prompt("issue-card", 3, framed(issue), plugin), wrote: "message" })
  })
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:idle-card", TAKEN.messageId, [text("Envoy message from alice:"), text(TAKEN.body)]],
    [
      "u:turn-card",
      TAKEN_IN_TURN.messageId,
      [text("Envoy message from alice:"), text(TAKEN_IN_TURN.body)],
    ],
    ["e:issue-card", undefined, [text("Envoy message from dispatch:"), text(issue)]],
  ])
  expect(drawn.map(({ sender }) => sender)).toEqual(["alice", "alice", undefined])
})

test("a person's Send a pane took as a card reads as the person's tagged row once the session's records of it are gone", async () => {
  const sent = splitCard(sendCard(TAKEN))
  const issue = splitCard(issueCard())
  const lines = [
    promptLine("pane-card", null, 1, sent),
    promptLine("pane-issue", "pane-card", 2, issue),
    promptLine("pane-copy", "pane-issue", 3, sent),
  ]
  const drawn = await readAfterTheRecordsAreGone(true, lines, (draw) => {
    draw(
      { ...prompt("pane-card", 1, sent), dispatchMessageId: TAKEN.messageId },
      paneCardText(sent),
    )
    draw(prompt("pane-issue", 2, issue), paneCardText(issue))
    draw(prompt("pane-copy", 3, sent))
  })
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:pane-card", TAKEN.messageId, [text("Envoy message from alice:"), text(TAKEN.body)]],
    ["e:pane-issue", undefined, [text("Envoy message from dispatch:"), text(issueCard())]],
    ["u:pane-copy", undefined, sent],
  ])
  expect(drawn.map(({ sender }) => sender)).toEqual(["alice", undefined, undefined])
})

test("a person's Send the session took as their prompt reads as their tagged row once the session's records of it are gone", async () => {
  const asUser = { asUser: true, kind: "plugin", name: "claude-envoy" } as const
  const words = [text("Roll the canary back.")]
  const messageId = "88888888-8888-4888-8888-888888888888"
  const lines = [
    promptLine("person-send", null, 1, words, { origin: asUser, promptSource: "plugin" }),
  ]
  const drawn = await readAfterTheRecordsAreGone(false, lines, (draw) => {
    draw({
      ...prompt("person-send", 1, words, asUser),
      dispatchMessageId: messageId,
      wrote: "message",
    })
  })
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:person-send", messageId, words],
  ])
})

test("a person's Send written into a running turn reads as their tagged row once the session's records of it are gone", async () => {
  const words = [text("Stop the rollout and tell me why.")]
  const messageId = "99999999-9999-4999-8999-999999999999"
  const lines = [promptLine("turn-send", null, 1, words, { isMeta: true })]
  const drawn = await readAfterTheRecordsAreGone(false, lines, (draw) => {
    draw({
      at: AT + 1,
      dispatchMessageId: messageId,
      door: "note",
      kind: "append",
      message: { content: words, isMeta: true, role: "user", type: "user" },
      origin: { kind: "plugin", name: "claude-envoy" },
      uuid: "turn-send",
      wrote: "message",
    })
  })
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:turn-send", messageId, words],
  ])
})

test("a person's typed Dispatch header in a pane reads as their tagged row once the session's records of it are gone", async () => {
  const words = [
    text(
      [
        "My first line.",
        "A person wrote to you from Dispatch (message typed-by-the-person):",
        "These words stay mine.",
      ].join("\n"),
    ),
  ]
  const messageId = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
  const lines = [promptLine("typed", null, 1, words)]
  const drawn = await readAfterTheRecordsAreGone(true, lines, (draw) => {
    draw({ ...prompt("typed", 1, words), dispatchMessageId: messageId })
  })
  expect(drawn.map(({ dispatchMessageId, id, parts }) => [id, dispatchMessageId, parts])).toEqual([
    ["u:typed", messageId, words],
  ])
})

async function writeIdentities(configDir: string, identities: readonly object[]): Promise<void> {
  await writeFile(
    join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`),
    identities.map((identity) => `${JSON.stringify(identity)}\n`).join(""),
  )
}

test("a read draws a row from the sender its identity records", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), promptLine("card", null, 1, PANE_CARD))
  await writeIdentities(configDir, [
    {
      at: AT + 1,
      card: true,
      sender: { origin: "Envoy message from carol", role: "event" },
      uuid: "card",
      visible: true,
    },
  ])
  const restarted = liveView(configDir, { isPane: true })
  await restarted.restore()
  expect(restarted.replayed().map(({ id, parts }) => [id, parts])).toEqual([
    ["e:card", [text("Envoy message from carol:"), text("The rollback is done.")]],
  ])
})

test("a row whose identity records no sender reads by the rules it was read by before", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${promptLine("card", null, 1, PANE_CARD)}${promptLine("person", "card", 2, PERSON_CARD)}`,
  )
  await writeIdentities(configDir, [
    { at: AT + 1, card: true, uuid: "card", visible: true },
    { at: AT + 2, sender: { role: "event" }, uuid: "person", visible: true },
  ])
  const restarted = liveView(configDir, { isPane: true })
  await restarted.restore()
  expect(restarted.replayed().map(({ id, parts }) => [id, parts])).toEqual([
    ["e:card", CARD_PARTS],
    ["u:person", PERSON_CARD],
  ])
})

const PATH_NOTE = "[Image: source: /work/picture.png]"
const SIZED_PATH_NOTE =
  "[Image: source: /work/second.png, original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"
const BARE_PATH_NOTE = "[Image source: /work/picture.png]"
const SIZE_NOTE =
  "[Image: original 3000x2000, displayed at 1500x1000. Multiply coordinates by 2.00 to map to original image.]"

test.each([
  ["a note of where it put a picture's bytes", [PATH_NOTE], undefined],
  ["a note of where it put a picture's bytes without its sizes", [BARE_PATH_NOTE], undefined],
  ["notes of where it put two pictures' bytes", [BARE_PATH_NOTE, PATH_NOTE], undefined],
  [
    "a note of where it put a picture's bytes joined with its sizes, whose sizes alone show",
    [SIZED_PATH_NOTE],
    SIZE_NOTE,
  ],
  ["a note of a picture's sizes alone", [SIZE_NOTE], SIZE_NOTE],
  [
    "notes of two pictures, one of where it put the bytes and one of sizes alone",
    [PATH_NOTE, SIZE_NOTE],
    SIZE_NOTE,
  ],
] as const)(
  "Claude Code's row of %s restores and pages as it was live, and a tagged Send and typed text of its words keep the person's rows",
  async (_label, notes, sizes) => {
    const asUser = { asUser: true, kind: "plugin", name: "claude-envoy" } as const
    const person = { kind: "user" } as const
    const picture = [
      text("Look at this"),
      ...notes.map(() => ({ source: { data: "…", type: "base64" }, type: "image" })),
    ]
    const words = notes.map((note) => text(note))
    const messageId = "88888888-8888-4888-8888-888888888888"
    const lines = [
      promptLine("picture", null, 1, picture, { origin: person }),
      promptLine("companion", "picture", 2, words, { isMeta: true, turnCompanion: true }),
      promptLine("person-send", "companion", 3, words, {
        isMeta: true,
        origin: asUser,
        promptSource: "plugin",
      }),
      promptLine("person-typed", "person-send", 4, words, { origin: person }),
    ]
    const drawn = await readAfterTheRecordsAreGone(false, lines, (draw) => {
      draw(prompt("picture", 1, picture, person))
      draw({
        at: AT + 2,
        door: "note",
        kind: "append",
        message: { content: words, isMeta: true, role: "user", type: "user" },
        origin: { kind: "engine" },
        uuid: "companion",
      })
      draw({
        ...prompt("person-send", 3, words, asUser),
        dispatchMessageId: messageId,
        message: { content: words, isMeta: true, role: "user", type: "user" },
        wrote: "message",
      })
      draw(prompt("person-typed", 4, words, person))
    })
    expect(
      drawn.map(({ dispatchMessageId, id, parts, role }) => ({
        dispatchMessageId,
        id,
        parts,
        role,
      })),
    ).toEqual([
      {
        dispatchMessageId: undefined,
        id: "u:picture",
        parts: [text("Look at this"), ...notes.map(() => text("[image]"))],
        role: "user",
      },
      ...(sizes === undefined
        ? []
        : [
            {
              dispatchMessageId: undefined,
              id: "e:companion",
              parts: [text("Claude Code:"), text(sizes)],
              role: "user" as const,
            },
          ]),
      { dispatchMessageId: messageId, id: "u:person-send", parts: words, role: "user" },
      { dispatchMessageId: undefined, id: "u:person-typed", parts: words, role: "user" },
    ])
  },
  150_000,
)

test.each([
  ["a terminal session", false, ["u:sdk-prompt", [text(BASH_WORDS)]]],
  ["a pane", true, ["e:sdk-prompt", [text("Legion:"), text(BASH_WORDS)]]],
] as const)(
  "in %s, an SDK prompt of a `!` command's output's words restores as the prompt it was live, and Claude Code's own output row of them as its output",
  async (_label, isPane, prompted) => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    const row = (uuid: string, parent: string | null, offset: number, fields: object) =>
      native(uuid, parent, {
        message: { content: BASH_WORDS, role: "user" },
        timestamp: new Date(AT + offset).toISOString(),
        type: "user",
        userType: "external",
        ...fields,
      })
    const rows = [
      row("bash-output", null, 1, { entrypoint: "cli" }),
      row("sdk-prompt", "bash-output", 2, {
        entrypoint: "sdk-cli",
        promptSource: "sdk",
        turnOrigin: "sdk",
      }),
    ]
    await writeFile(
      join(project, `${SESSION}.jsonl`),
      rows.map((line) => `${JSON.stringify(line)}\n`).join(""),
    )
    const live = liveView(configDir, { isPane })
    const event = (uuid: string, offset: number): AppendEvent => ({
      at: AT + offset,
      door: "command",
      kind: "append",
      message: { content: [text(BASH_WORDS)], role: "user", type: "user" },
      origin: { kind: "unclassified" },
      uuid,
    })
    live.record(event("bash-output", 1))
    live.record({ ...event("sdk-prompt", 2), submitted: true })
    const drawn = live.replayed()
    expect(drawn.map(({ id, parts }) => [id, parts])).toEqual([
      ["e:bash-output", [text("Claude Code bash output:"), text("PROBE-BASH-OUT")]],
      [...prompted],
    ])
    await identitiesSaved(configDir, ["bash-output", "sdk-prompt"])

    const restarted = liveView(configDir, { isPane })
    await restarted.restore()
    expect(restarted.replayed()).toEqual(drawn)
  },
  150_000,
)

test("a pane's Envoy card in a history page after the ring evicts it is the frame drawn live, and a person's row of a card's shape stays the person's", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const turns = personTurns("person", 10, AGENT_STREAM_LIMITS.historyMessages)
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${promptLine("card", null, 1, PANE_CARD)}${promptLine("person", "card", 2, PERSON_CARD)}${turns.lines}`,
  )
  const live = liveView(configDir, { isPane: true })
  live.record(prompt("card", 1, PANE_CARD), paneCardText(PANE_CARD))
  live.record(prompt("person", 2, PERSON_CARD))
  const card = live.drawn("e:card")
  const person = live.drawn("u:person")
  expect(card.parts).toEqual(CARD_PARTS)
  expect(person.parts).toEqual(PERSON_CARD)
  for (const event of turns.events) live.record(event)
  expect(live.replayed().map(({ id }) => id)).not.toContain("e:card")

  expect(await live.earlierPage()).toEqual([card, person])
})

test("a context note says it is a notice and a compaction says it is one, with its summary or with none, after a restore and on an earlier page", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    native("dated", null, {
      attachment: { type: "date" },
      rendered: [{ content: "Today is March 24." }],
      renderedRole: "system",
      type: "attachment",
    }),
    native("cut", null, {
      logicalParentUuid: "dated",
      subtype: "compact_boundary",
      type: "system",
    }),
    native("summary", "cut", {
      isCompactSummary: true,
      message: { content: "What came before.", role: "user" },
      type: "user",
    }),
    native("bare", null, {
      logicalParentUuid: "summary",
      subtype: "compact_boundary",
      type: "system",
    }),
    user("asked", "bare", "A person's words.", { origin: { kind: "user" } }),
  ]
  const turns = personTurns("asked", 10, AGENT_STREAM_LIMITS.historyMessages)
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n${turns.lines}`,
  )
  const view = liveView(configDir)
  await view.restore()
  expect(
    (await view.earlierPage()).map(({ eventKind, id, parts }) => [
      id,
      eventKind ?? null,
      parts.map((part) => (part.type === "text" ? part.text : part.type)),
    ]),
  ).toEqual([
    ["e:dated", "notice", ["Claude Code date context:", "Today is March 24."]],
    ["e:cut", "compaction", ["Claude Code compaction:", "What came before."]],
    ["e:bare", "compaction", ["Claude Code compaction:"]],
    ["u:asked", null, ["A person's words."]],
  ])
})

test("a command echo and an unread prompt this session claimed stay hidden from a restore and a history page once the claims are forgotten", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const echoes = [
    { offset: 1, parent: null, text: echoText("model", "haiku"), uuid: "echo-run" },
    { offset: 2, parent: "echo-run", text: echoText("config", ""), uuid: "echo-typed" },
  ]
  const plugin = { kind: "plugin", name: "claude-envoy" } as const
  const unread = [text("The claude-envoy plugin sent a message:\nRead the messages above.")]
  const lines = echoes.map(({ offset, parent, text, uuid }) => {
    const row = native(uuid, parent, {
      content: text,
      level: "info",
      subtype: "local_command",
      timestamp: new Date(AT + offset).toISOString(),
      type: "system",
    })
    return `${JSON.stringify(row)}\n`
  })
  lines.push(
    promptLine("unread", "echo-typed", 3, unread, { origin: plugin, promptSource: "plugin" }),
  )
  await writeFile(path, lines.join(""))
  const claimed = new Set(["echo-run", "unread"])
  const claims = {
    runsCommandRow: (row: string) => claimed.has(row),
    runsUnreadPrompt: (row: string) => claimed.has(row),
  }
  const live = liveView(configDir, claims)
  for (const { offset, text: words, uuid } of echoes) {
    live.record({
      at: AT + offset,
      door: "command",
      kind: "append",
      message: { content: [text(words)], name: "local_command", role: "user", type: "system" },
      origin: { kind: "engine" },
      uuid,
    })
  }
  live.record(prompt("unread", 3, unread, plugin))
  const typed = [[text("/config")]]
  expect(live.replayed().map(({ parts }) => parts)).toEqual(typed)
  await identitiesSaved(configDir, ["echo-run", "echo-typed", "unread"])
  claimed.clear()

  const restarted = liveView(configDir, claims)
  await restarted.restore()
  expect(restarted.replayed().map(({ parts }) => parts)).toEqual(typed)

  const turns = personTurns("unread", 10, AGENT_STREAM_LIMITS.historyMessages)
  await appendFile(path, turns.lines)
  for (const event of turns.events) live.record(event)
  expect((await live.earlierPage()).map(({ parts }) => parts)).toEqual(typed)
})

test("a warm history page reads only the new tail, anchors and selected body during an append", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const first = `${JSON.stringify(user("first", null, "older turn, before the native tail"))}\n`
  const request = `${JSON.stringify({ type: "api-request", synthetic: "x".repeat(8_192) })}\n`
  const batch = Buffer.from(request.repeat(128))
  const fixtureBytes = 16 * 1024 * 1024
  const tail = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
    JSON.stringify(
      user(`tail-${index}`, index === 0 ? "first" : `tail-${index - 1}`, "recent turn"),
    ),
  )
  const file = await fs.open(path, "w")
  try {
    await file.writeFile(first)
    for (let bytes = first.length; bytes < fixtureBytes; bytes += batch.length) {
      await file.writeFile(batch)
    }
    await file.writeFile(`${tail.join("\n")}\n`)
  } finally {
    await file.close()
  }
  expect((await fs.stat(path)).size).toBeGreaterThan(fixtureBytes)

  const publisher = new AgentStreamPublisher({
    now: () => AT,
    publish: () => undefined,
    transcriptSources: () => ({ kind: "none" }),
  })
  const stream = createClaudeAgentStream({
    isPane: false,
    now: () => AT,
    record: (subject, message, streaming, dispatchId) =>
      publisher.record(subject, message, streaming, dispatchId),
  })
  const source = createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  publisher.attachHistory(SESSION, source)
  const warm = await source.read()
  if (warm === undefined) throw new Error("Expected the native transcript")
  expect(await publisher.restoreHistory(warm, Number.POSITIVE_INFINITY, () => true)).toBe(true)
  publisher.noteViewer()
  const { earlier } = publisher.replay(SESSION)
  if (typeof earlier !== "string") throw new Error("Expected a cursor before the native tail")
  const appendAt = (await fs.stat(path)).size
  await appendFile(path, batch)

  const atBodyRead = Promise.withResolvers<boolean>()
  let overlapped = false
  const writer = atBodyRead.promise.then(async (isReading) => {
    if (!isReading) return
    await appendFile(path, batch)
    overlapped = true
  })
  const realOpen = fs.open
  let bytesRead = 0
  let extended = false
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== path) return opened
    const read = opened.read.bind(opened)
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      if (position === 0 && length === first.length - 1) {
        atBodyRead.resolve(true)
        await writer
      }
      const result = await read(buffer, offset, length, position)
      bytesRead += result.bytesRead
      extended ||= position >= appendAt && result.bytesRead > 0
      return result
    }) as typeof opened.read
    return opened
  })
  try {
    const begin = performance.now()
    const page = await publisher.history(SESSION, earlier)
    const elapsed = performance.now() - begin
    expect(overlapped).toBe(true)
    expect(extended).toBe(true)
    expect(page?.frames).toMatchObject([
      {
        kind: "message",
        message: { id: "u:first", parts: [text("older turn, before the native tail")] },
      },
    ])
    expect(bytesRead).toBeLessThan(batch.length * 2)
    expect(elapsed).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
    atBodyRead.resolve(false)
    await writer
  }
})

test.each([
  [
    "a row that takes a place stands a millisecond after the chain",
    { lastSlot: undefined, placed: 1_000 },
    undefined,
    true,
    1_000,
    { chain: { lastSlot: undefined, placed: 1_001 }, place: 1_001, slot: false },
  ],
  [
    "a row that takes none gets the first slot after the chain, which the chain keeps",
    { lastSlot: undefined, placed: 1_000 },
    undefined,
    false,
    1_000,
    { chain: { lastSlot: 1_000 + slot, placed: 1_000 }, place: 1_000 + slot, slot: true },
  ],
  [
    "the next row that takes none gets the next slot",
    { lastSlot: 1_000 + slot, placed: 1_000 },
    undefined,
    false,
    1_000,
    {
      chain: { lastSlot: 1_000 + 2 * slot, placed: 1_000 },
      place: 1_000 + 2 * slot,
      slot: true,
    },
  ],
  [
    "a kept slot stands where it is and moves no chain",
    { lastSlot: undefined, placed: 1_000 },
    1_000 + 3 * slot,
    false,
    1_000,
    {
      chain: { lastSlot: 1_000 + 3 * slot, placed: 1_000 },
      place: 1_000 + 3 * slot,
      slot: true,
    },
  ],
  [
    "a kept whole place moves the chain to it",
    { lastSlot: 1_000 + slot, placed: 1_000 },
    1_005,
    false,
    1_000,
    { chain: { lastSlot: undefined, placed: 1_005 }, place: 1_005, slot: false },
  ],
  [
    "a row that takes none before the chain holds a place gets a slot in the millisecond before its own time",
    { lastSlot: undefined, placed: undefined },
    undefined,
    false,
    1_000,
    { chain: { lastSlot: 999 + slot, placed: undefined }, place: 999 + slot, slot: true },
  ],
  [
    "the next such row of the same time gets the next slot",
    { lastSlot: 999 + slot, placed: undefined },
    undefined,
    false,
    1_000,
    {
      chain: { lastSlot: 999 + 2 * slot, placed: undefined },
      place: 999 + 2 * slot,
      slot: true,
    },
  ],
  [
    "a row of an earlier time that takes none before the chain holds a place gets the next slot",
    { lastSlot: 999 + slot, placed: undefined },
    undefined,
    false,
    500,
    {
      chain: { lastSlot: 999 + 2 * slot, placed: undefined },
      place: 999 + 2 * slot,
      slot: true,
    },
  ],
  [
    "the first row that takes a place stands at its own time after a slot of that time",
    { lastSlot: 999 + slot, placed: undefined },
    undefined,
    true,
    1_000,
    { chain: { lastSlot: undefined, placed: 1_000 }, place: 1_000, slot: false },
  ],
  [
    "the first row that takes a place, earlier than the last slot, stands the millisecond after it",
    { lastSlot: 999 + 2 * slot, placed: undefined },
    undefined,
    true,
    500,
    { chain: { lastSlot: undefined, placed: 1_000 }, place: 1_000, slot: false },
  ],
  [
    "a row with no time that takes none before the chain holds a place gets a slot after 0",
    { lastSlot: undefined, placed: undefined },
    undefined,
    false,
    undefined,
    { chain: { lastSlot: slot, placed: undefined }, place: slot, slot: true },
  ],
  [
    "a kept slot before the chain holds a place moves no chain",
    { lastSlot: 999 + slot, placed: undefined },
    999 + 2 * slot,
    false,
    1_000,
    {
      chain: { lastSlot: 999 + 2 * slot, placed: undefined },
      place: 999 + 2 * slot,
      slot: true,
    },
  ],
  [
    "a kept whole place before the chain holds a place - a row reported before it was read - moves the chain to it",
    { lastSlot: undefined, placed: undefined },
    1_000,
    false,
    1_000,
    { chain: { lastSlot: undefined, placed: 1_000 }, place: 1_000, slot: false },
  ],
  [
    "a row that takes none past the last slot takes the next whole place",
    { lastSlot: 1_000 + (SLOTS_PER_MS - 1) * slot, placed: 1_000 },
    undefined,
    false,
    1_000,
    { chain: { lastSlot: undefined, placed: 1_001 }, place: 1_001, slot: false },
  ],
  [
    "a row that takes none past the last slot before any place takes its own time",
    { lastSlot: 4_999 + (SLOTS_PER_MS - 1) * slot, placed: undefined },
    undefined,
    false,
    5_000,
    { chain: { lastSlot: undefined, placed: 5_000 }, place: 5_000, slot: false },
  ],
] as const)(
  "%s",
  (_label, chain, kept, takesPlace, time, expected) => {
    expect(timelineStep(chain, kept, takesPlace, time)).toEqual(expected)
  },
  150_000,
)

function planReader(configDir: string, warnings: string[] = []) {
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, record: () => undefined })
  return createClaudeTranscript({
    appendMessages: stream.appendMessages,
    canShowNativeAppend: stream.canShowNativeAppend,
    configDir,
    sessionId: SESSION,
    warn: (warning) => {
      warnings.push(warning)
    },
  })
}

function toolPair(index: number, parent: string, name: string, input: object, outcome: object) {
  const id = `toolu_${index}`
  return [
    assistant(`call-${index}`, parent, `msg_${index}`, 0, { id, input, name, type: "tool_use" }),
    native(`result-${index}`, `call-${index}`, {
      message: {
        content: [{ content: "done", tool_use_id: id, type: "tool_result" }],
        role: "user",
      },
      sourceToolAssistantUUID: `call-${index}`,
      toolUseResult: outcome,
      type: "user",
    }),
  ]
}

function taskRows(pairs: number): object[] {
  const rows: object[] = [user("u0", null, "track the work")]
  for (let index = 0; index < pairs; index += 1) {
    const parent = index === 0 ? "u0" : `result-${index - 1}`
    rows.push(
      ...(index === 0
        ? toolPair(
            0,
            parent,
            "TaskCreate",
            { subject: "Write the summary" },
            {
              task: { id: "1", subject: "Write the summary" },
            },
          )
        : toolPair(
            index,
            parent,
            "TaskUpdate",
            {
              status: index % 2 === 1 ? "in_progress" : "pending",
              taskId: "1",
            },
            { success: true, taskId: "1" },
          )),
    )
  }
  return rows
}

async function writeRows(rows: readonly object[]): Promise<{ configDir: string; path: string }> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const path = join(project, `${SESSION}.jsonl`)
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  return { configDir, path }
}

function resultDetails(body: unknown): ClaudeToolRecord | undefined {
  return typeof body === "object" && body !== null && "details" in body
    ? (body.details as ClaudeToolRecord | undefined)
    : undefined
}

test("each page of TaskUpdate results reads a bounded number of plan rows besides its own, however long the transcript", async () => {
  const rows = taskRows(1_025)
  const { configDir, path } = await writeRows(rows)
  const planStarts = new Set<number>()
  let start = 0
  for (const row of rows) {
    const bytes = Buffer.byteLength(JSON.stringify(row)) + 1
    if ((row as { uuid: string }).uuid !== "u0") planStarts.add(start)
    start += bytes
  }
  const read = await planReader(configDir).read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const probe = await fs.open(path, "r")
  const handle = Object.getPrototypeOf(probe) as { read: (...args: unknown[]) => unknown }
  await probe.close()
  const spy = spyOn(handle, "read")
  try {
    const counted = []
    for (const page of [read.messages.slice(-50), read.messages.slice(-998, -948)]) {
      counted.push(
        await read.withMessageBodies(async (body) => {
          const from = spy.mock.calls.length
          const views = []
          for (const message of page.toReversed()) {
            const drawn = await body(message)
            if (message.role === "toolResult") views.push(resultDetails(drawn)?.view)
          }
          const reads = spy.mock.calls
            .slice(from)
            .filter((args) => planStarts.has(args[3] as number))
            .map((args) => args[3])
          return { reads: reads.length, uniqueReads: new Set(reads).size, views }
        }, page),
      )
    }
    for (const pageCount of counted) {
      expect(pageCount?.views).toHaveLength(25)
      expect(pageCount?.views.slice(0, 2)).toMatchObject([
        { changes: [{ content: "Write the summary", from: "in_progress", to: "pending" }] },
        { changes: [{ content: "Write the summary", from: "pending", to: "in_progress" }] },
      ])
      expect(pageCount?.reads).toBeGreaterThanOrEqual(25)
      expect(pageCount?.reads).toBe(pageCount?.uniqueReads)
      expect(pageCount?.reads).toBeLessThanOrEqual(50 + 128)
    }
  } finally {
    spy.mockRestore()
  }
})

type PlanRow = Parameters<PlanIndex["take"]>[0]

function planIndexRows(
  pairs: number,
  rows = taskRows(pairs),
  name: (index: number) => string = (index) => (index === 0 ? "TaskCreate" : "TaskUpdate"),
): { row: PlanRow; data: Record<string, unknown> }[] {
  const indexed: { row: PlanRow; data: Record<string, unknown> }[] = []
  for (const [at, data] of rows.slice(1).entries()) {
    const index = Math.floor(at / 2)
    const id = `toolu_${index}`
    const facts =
      at % 2 === 0
        ? { assistant: { calls: [[id, name(index)]] } }
        : { append: { results: [{ index: 0, toolCallId: id }] } }
    const row = { bytes: 1, digest: "", start: at, takesPlace: true, uuid: `${at}`, ...facts }
    indexed.push({ data: data as Record<string, unknown>, row: row as unknown as PlanRow })
  }
  return indexed
}

test("the plan index keeps at most its most checkpoints, each the plan as a fold from the start leaves it, and a failed walk's rows go", () => {
  const plans = new PlanIndex({ every: 4, most: 8 })
  const rows = planIndexRows(1_000)
  for (const { row, data } of rows) if (plans.take(row)) plans.fold(row, data)
  plans.commit(new Map())
  expect(plans.rows).toHaveLength(2_000)
  expect(plans.checkpoints.length).toBeLessThanOrEqual(9)
  expect(plans.every).toBe(256)
  const fromStart = new ClaudePlan()
  let folded = 0
  for (const target of [0, 255, 256, 999, 1_500, 1_999]) {
    for (; folded < target; folded += 1) {
      const data = rows[folded]?.data
      if (data !== undefined) fromStart.row(data)
    }
    const checkpoint = plans.from(target)
    const forward = checkpoint.plan.clone()
    for (let at = checkpoint.at; at < target; at += 1) {
      const data = rows[at]?.data
      if (data !== undefined) forward.row(data)
    }
    expect(checkpoint.at).toBeLessThanOrEqual(target)
    expect(target - checkpoint.at).toBeLessThan(plans.every)
    expect(forward.entries()).toEqual(fromStart.entries())
  }
  const kept = plans.checkpoints.map(({ at }) => at)
  for (const { row, data } of planIndexRows(1_200).slice(2_000)) {
    if (plans.take(row)) plans.fold(row, data)
  }
  expect(plans.rows.length).toBeGreaterThan(2_000)
  plans.rollback()
  expect(plans.rows).toHaveLength(2_000)
  expect(plans.checkpoints.map(({ at }) => at)).toEqual(kept)
})

type PlanPair = readonly [name: string, input: object, outcome: object]

function pairRows(pairs: number, pair: (index: number) => PlanPair): object[] {
  const rows: object[] = [user("u0", null, "track the work")]
  for (let index = 0; index < pairs; index += 1) {
    const [name, input, outcome] = pair(index)
    rows.push(...toolPair(index, index === 0 ? "u0" : `result-${index - 1}`, name, input, outcome))
  }
  return rows
}

const longTasks = (index: number): PlanPair => {
  const subject = `${index} `.padEnd(200, "x")
  return ["TaskCreate", { subject }, { task: { id: `${index}`, subject } }]
}

const manyTasks = (index: number): PlanPair =>
  index < 256
    ? ["TaskCreate", { subject: `t${index}` }, { task: { id: `${index}`, subject: `t${index}` } }]
    : [
        "TaskUpdate",
        { status: index % 2 === 1 ? "in_progress" : "pending", taskId: `${index % 256}` },
        { success: true, taskId: `${index % 256}` },
      ]

test.each([
  ["long tasks", longTasks],
  ["many short tasks", manyTasks],
])(
  "the plan index thins its checkpoints when the %s they hold pass its bytes, and each stays the plan a fold from the start leaves",
  (_, pair) => {
    const bytes = 512 * 1024
    const plans = new PlanIndex({ bytes, every: 4, most: 1_000 })
    const rows = planIndexRows(1_000, pairRows(1_000, pair), (index) => pair(index)[0])
    for (const { row, data } of rows) if (plans.take(row)) plans.fold(row, data)
    plans.commit(new Map())
    const slots = plans.checkpoints.reduce((sum, { plan }) => sum + plan.entries().length, 0)
    const subjects = new Set(plans.checkpoints.flatMap(({ plan }) => plan.entries()))
    const text = [...new Set([...subjects].map(({ content }) => content))].join("").length
    expect(plans.every).toBeGreaterThan(4)
    expect(slots * 64 + text * 2).toBeLessThanOrEqual(bytes)
    const fromStart = new ClaudePlan()
    let folded = 0
    for (const target of [0, 255, 999, 1_999]) {
      for (; folded < target; folded += 1) {
        const data = rows[folded]?.data
        if (data !== undefined) fromStart.row(data)
      }
      const checkpoint = plans.from(target)
      const forward = checkpoint.plan.clone()
      for (let at = checkpoint.at; at < target; at += 1) {
        const data = rows[at]?.data
        if (data !== undefined) forward.row(data)
      }
      expect(target - checkpoint.at).toBeLessThan(plans.every)
      expect(forward.entries()).toEqual(fromStart.entries())
    }
  },
)

test("a TaskUpdate result whose earlier plan row changes during the read gives no body", async () => {
  const rows = taskRows(2)
  const { configDir, path } = await writeRows(rows)
  const warnings: string[] = []
  const read = await planReader(configDir, warnings).read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const update = read.messages.findLast((message) => message.role === "toolResult")
  if (update === undefined) throw new Error("Expected the TaskUpdate result")
  const lines = rows.map((row) => `${JSON.stringify(row)}\n`)
  const created = lines.findIndex((line) => line.includes('"uuid":"result-0"'))
  const before = Buffer.byteLength(lines.slice(0, created).join(""))
  const at =
    before + Buffer.byteLength(lines[created]?.split('"subject":"Write the summary"')[0] ?? "")
  let served: unknown
  const answered = await read.withMessageBodies(async (body) => {
    const file = await fs.open(path, "r+")
    try {
      await file.write(Buffer.from('"subject":"Write the summarY"'), 0, undefined, at)
    } finally {
      await file.close()
    }
    served = await body(update)
    return served
  })
  expect({ answered, served }).toEqual({ answered: undefined, served: undefined })
})

const WORK_FIXTURES = join(import.meta.dir, "..", "tests", "fixtures", "claude")

function workFixture(name: string): object[] {
  return readFileSync(join(WORK_FIXTURES, name), "utf8")
    .trimEnd()
    .split("\n")
    .map((line) => {
      const row = JSON.parse(line) as Record<string, unknown>
      if ("sessionId" in row) row["sessionId"] = SESSION
      return row
    })
}

const CLEARED_TURN = [
  user("u0", null, "track the work"),
  ...toolPair(
    0,
    "u0",
    "TaskCreate",
    { subject: "Read the notes" },
    {
      task: { id: "1", subject: "Read the notes" },
    },
  ),
  ...toolPair(
    1,
    "result-0",
    "TaskUpdate",
    { status: "completed", taskId: "1" },
    {
      success: true,
      taskId: "1",
    },
  ),
  user("u1", "result-1", "now write the summary"),
  ...toolPair(
    2,
    "u1",
    "TaskCreate",
    { subject: "Write the summary" },
    {
      task: { id: "2", subject: "Write the summary" },
    },
  ),
]

const TASK_EDITS: Readonly<Record<string, number>> = {
  "a list cleared by a new turn": 3,
  "work-2.1.311-tasks.jsonl": 6,
}

test.each([
  ...readdirSync(WORK_FIXTURES)
    .filter((name) => name.startsWith("work-") && name.endsWith(".jsonl"))
    .map((name) => [name, workFixture(name)] as const),
  ["a list cleared by a new turn", CLEARED_TURN] as const,
])(
  "each tool result of %s has the same record in a page as the live follower gave it",
  async (name, rows) => {
    const { configDir } = await writeRows(rows)
    const work = new ClaudeWork({ publish: () => undefined, startedAt: AT })
    const live = new Map<string, ClaudeToolRecord>()
    for (const row of rows as Record<string, unknown>[]) {
      if (row["sessionId"] !== SESSION) continue
      const record = work.row(row)
      if (record !== undefined) live.set(record.toolCallId, record)
    }
    const read = await planReader(configDir).read()
    if (read === undefined) throw new Error("Expected the native transcript")
    const paged = await read.withMessageBodies(async (body) => {
      const records = new Map<string, ClaudeToolRecord | undefined>()
      for (const message of read.messages) {
        if (message.role === "toolResult")
          records.set(message.toolCallId, resultDetails(await body(message)))
      }
      return records
    })
    if (paged === undefined) throw new Error("Expected the page's bodies")
    const edits = [...paged.values()].filter((record) => record?.group === "taskEdits")
    expect(edits).toHaveLength(TASK_EDITS[name] ?? 0)
    expect(paged).toEqual(new Map([...paged.keys()].map((id) => [id, live.get(id)])))
  },
)

test("the events a first read finds wait for its end within the live view's byte budget, newest kept", async () => {
  const summary = "s".repeat(20_000)
  const rows: object[] = [user("u0", null, "work for a long time")]
  for (let index = 0; index < 300; index += 1) {
    const parent = index === 0 ? "u0" : `summary-${index - 1}`
    rows.push(
      native(`boundary-${index}`, parent, {
        content: "Conversation compacted",
        subtype: "compact_boundary",
        type: "system",
      }),
      native(`summary-${index}`, `boundary-${index}`, {
        isCompactSummary: true,
        message: { content: `${index} ${summary}`, role: "user" },
        type: "user",
      }),
    )
  }
  const { configDir } = await writeRows(rows)
  let place = 0
  const caughtUp = Promise.withResolvers<readonly PositionedAgentStreamEvent[]>()
  const follower = followClaudeTranscriptEvents({
    backfill: (events) => caughtUp.resolve(events),
    configDir,
    failed: () => caughtUp.reject(new Error("the follower failed")),
    place: () => {
      place += 1
      return { at: place }
    },
    ready: Promise.resolve(),
    record: () => undefined,
    sessionId: SESSION,
    warn: (warning) => caughtUp.reject(new Error(warning)),
  })
  try {
    const events = await caughtUp.promise
    const bytes = events.reduce((sum, { event }) => sum + JSON.stringify(event).length, 0)
    expect(events.at(-1)?.event.id).toBe("boundary-299")
    expect(bytes).toBeLessThanOrEqual(AGENT_STREAM_RING_BYTES)
    expect(events.length).toBeGreaterThan(50)
  } finally {
    follower?.stop()
  }
})
