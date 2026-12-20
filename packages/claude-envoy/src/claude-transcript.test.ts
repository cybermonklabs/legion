import { expect, spyOn, test } from "bun:test"
import {
  appendFileSync,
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
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import resumeFixture from "../../contracts/fixtures/claude-resume-leaf.json"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "../tests/dispatch-frames"
import {
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStreamDeps,
  createClaudeAgentStream,
} from "./agent-stream-claude"
import * as transcript from "./claude-transcript"
import {
  createClaudeTranscript,
  pruneClaudeTranscriptAnnotations,
  TRANSCRIPT_READ_FAILED,
  type TranscriptClock,
} from "./claude-transcript"
import { claudeTimelineRow, SLOTS_PER_MS, timelineStep } from "./claude-transcript-events"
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

function assistant(
  uuid: string,
  parentUuid: string,
  id: string | undefined,
  index: number,
  block: object,
) {
  return native(uuid, parentUuid, {
    apiBlockIndex: index,
    message: { content: [block], id, model: MODEL, role: "assistant", type: "message" },
    ...(id === undefined ? {} : { requestId: `req_${id}` }),
    type: "assistant",
  })
}

/** A view restored from the transcript as a restarted session restores it, watched by a viewer. */
async function restoredView(configDir: string): Promise<AgentStreamPublisher> {
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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
  return publisher
}

function answersOf(frames: readonly AgentStreamFrame[]) {
  return frames.flatMap((frame) =>
    frame.kind === "message" && frame.message.role === "assistant" ? [frame.message] : [],
  )
}

type AppendEvent = Extract<ModEvent, { kind: "append" }>

/** A row of the `prompt` door as the mod reports it, stamped `offset` ms after `AT`. */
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

/** The same prompt row as Claude Code writes it to the transcript, as one line, with `extra`
 *  fields such as its `origin`. */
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

/** The echo row Claude Code writes of a slash command (`commandEcho` in
 *  `../tests/agent-stream-claude.test.ts`). */
function echoText(name: string, args: string): string {
  return [
    `<command-name>/${name}</command-name>`,
    `            <command-message>${name}</command-message>`,
    `            <command-args>${args}</command-args>`,
  ].join("\n")
}

/** `count` prompts a person sent, after the row `parent`, from `offset` ms after `AT`: the
 *  transcript's lines, and the rows as the mod reports them. */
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

/** The messages `frames` draw. */
function messagesOf(frames: readonly AgentStreamFrame[]) {
  return frames.flatMap((frame) => (frame.kind === "message" ? [frame.message] : []))
}

/** Each message's tag, where it has one, and the place the read gives it (`positionOf`). */
function placesOf(read: transcript.ClaudeTranscriptRead | undefined) {
  return [...(read?.messages ?? [])].map((message) => ({
    at: read?.positionOf?.(message)?.at,
    tag: "tag" in message ? message.tag : undefined,
  }))
}

/** One process's live view of the session: the stream, its publisher with a viewer watching,
 *  and the transcript reader the publisher pages and restores from, which keeps each row's
 *  identity beside the transcript. `tagFor` is the session's record of which Dispatch message a
 *  row is, which both the stream and the reader read. */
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
    /** The message the last frame published under `id` drew. */
    drawn(id: string) {
      const message = messagesOf(published).findLast((drawn) => drawn.id === id)
      if (message === undefined) throw new Error(`Expected a frame of ${id}`)
      return message
    },
    /** How many frames went out under `id`. */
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

/** Waits until the identity of each row of `uuids` is in the annotation file. */
function identitiesSaved(configDir: string, uuids: readonly string[]) {
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  return until(`the identities of ${uuids.join(", ")} on disk`, async () => {
    const saved = await readFile(index, "utf8").catch(() => "")
    return uuids.every((uuid) => saved.includes(`"uuid":"${uuid}"`))
  })
}

/** A pane card as the card writer splits it (`trackPaneCards` in `./legion-inbox`), and a
 *  person's row of the same shape, which no inbox claimed. */
const PANE_CARD = [text("envoy:\n  from: Alice"), text("  message: The rollback is done.")]
const PERSON_CARD = [text("envoy:\n  from: Mallory"), text("  message: I wrote this one myself.")]
const CARD_PARTS = [text("Envoy message from Alice:"), text("The rollback is done.")]
/** The words of a `!` command's output row, as Claude Code 2.1.311 wrote one for
 *  `!printf PROBE-BASH-OUT`. */
const BASH_WORDS = "<bash-stdout>PROBE-BASH-OUT</bash-stdout><bash-stderr></bash-stderr>"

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
      // Claude Code's origin for a message the person typed mid-turn (`claude-rows.ts`).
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

test("an assistant answer without message.id remains visible after reload and in history", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const rows = [
    user("question", null, "the question"),
    assistant("answer", "question", undefined, 0, text("the id-less answer")),
  ]
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const shown = answersOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(shown).toHaveLength(1)
  expect(shown[0]).toMatchObject({ id: "a:native-row:answer", parts: [text("the id-less answer")] })
  expect(answersOf((await restoredView(configDir)).replay(SESSION).frames)).toEqual(shown)

  // Enough later turns that the replay's tail no longer holds the answer: only a page reaches it.
  let parent = "answer"
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => {
    const row = user(`later-${index}`, parent, `later ${index}`)
    parent = row.uuid
    return JSON.stringify(row)
  })
  await appendFile(path, `${later.join("\n")}\n`)
  const reloaded = await restoredView(configDir)
  const tail = reloaded.replay(SESSION)
  expect(answersOf(tail.frames)).toEqual([])
  if (typeof tail.earlier !== "string") throw new Error("Expected a cursor to earlier turns")
  const page = await reloaded.history(SESSION, tail.earlier)
  expect(answersOf(page?.frames ?? [])).toEqual(shown)
})

// The Legion bridge writes a row a lost transcript write took back at the next start, with the
// time its line carried, at the file's end, labelled as Legion's. An answer it wrote back that names
// no message.id carries a stable display identity in its label. A row Claude Code wrote after the
// lost one, on it, stays the end of the active chain, and the view shows each row once by that
// identity, after reload and in history.
test("an answer the Legion bridge wrote back shows once by its display identity, under the rows on it", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const at = (seconds: number) => ({ timestamp: new Date(AT + seconds * 1000).toISOString() })
  const rows = [
    user("question", null, "the question"),
    { ...user("next", "answer", "the next question"), ...at(2) },
    {
      ...assistant("answer", "question", undefined, 0, text("the answer written back")),
      ...at(1),
      legion: { display_id: "display-1", parent: "observed", repair: "lost_row", row: "assistant" },
    },
  ]
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const replay = (await restoredView(configDir)).replay(SESSION).frames
  const shown = answersOf(replay)
  expect(shown).toHaveLength(1)
  expect(shown[0]).toMatchObject({
    id: "a:legion:display-1",
    parts: [text("the answer written back")],
  })
  const people = replay.flatMap((frame) =>
    frame.kind === "message" && frame.message.role === "user" ? [frame.message.parts] : [],
  )
  expect(people).toEqual([[text("the question")], [text("the next question")]])
  expect(answersOf((await restoredView(configDir)).replay(SESSION).frames)).toEqual(shown)

  let parent = "next"
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => {
    const row = { ...user(`later-${index}`, parent, `later ${index}`), ...at(3 + index) }
    parent = row.uuid
    return JSON.stringify(row)
  })
  await appendFile(path, `${later.join("\n")}\n`)
  const reloaded = await restoredView(configDir)
  const tail = reloaded.replay(SESSION)
  expect(answersOf(tail.frames)).toEqual([])
  if (typeof tail.earlier !== "string") throw new Error("Expected a cursor to earlier turns")
  const page = await reloaded.history(SESSION, tail.earlier)
  expect(answersOf(page?.frames ?? [])).toEqual(shown)
})

/**
 * The rows of a transcript a lost write left: the write took a turn's rows and its closing
 * `stop_hook_summary`, which Claude Code never printed, so the Legion bridge wrote back the lost
 * Send and its answer, with their own times and labelled as Legion's, after the later Send Claude
 * Code wrote, which names that missing row as its parent. The later Send comes `laterAfterMs` after
 * the repaired answer. `checkpoint` is a `last-prompt` row naming `leafUuid`, with `extra` fields,
 * and `gap` the row the bridge writes where a row Claude Code never printed is missing: on the
 * row Claude Code's step would take with no time limit, a millisecond before the later Send, with
 * `shape`'s type and fields.
 */
function lostTurnRows(laterAfterMs: number) {
  const at = (ms: number) => ({ timestamp: new Date(AT + ms).toISOString() })
  const lostRow = (row: string) => ({ legion: { parent: "observed", repair: "lost_row", row } })
  const laterAt = 5_100 + laterAfterMs
  return {
    answer: { ...assistant("answer", "question", "msg_1", 0, text("the answer")), ...at(100) },
    checkpoint: (leafUuid: string, extra: object = {}) => ({
      lastPrompt: "a prompt",
      leafUuid,
      sessionId: SESSION,
      type: "last-prompt",
      ...extra,
    }),
    gap: (shape: object) =>
      native("gap", "repaired-answer", {
        legion: { missing: "closing-row", repair: "gap_row" },
        ...at(laterAt - 1),
        ...shape,
      }),
    later: { ...user("later-send", "closing-row", "the later Send"), ...at(laterAt) },
    lost: { ...user("lost-send", "answer", "the lost Send"), ...at(5_000), ...lostRow("echo") },
    question: user("question", null, "the question"),
    repaired: {
      ...assistant("repaired-answer", "lost-send", "msg_2", 0, text("the repaired answer")),
      ...at(5_100),
      ...lostRow("assistant"),
    },
  }
}

/** `rows` as a transcript's lines. */
function linesOf(rows: readonly object[]): string {
  return `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`
}

/** The transcript of `lostTurnRows`, with Claude Code's `last-prompt` row naming the later Send as
 *  where it resumes, written before the bridge's rows; `extra` rows follow at the file's end. */
function lostTurnTranscript(laterAfterMs: number, extra: readonly object[] = []): string {
  const { answer, checkpoint, later, lost, question, repaired } = lostTurnRows(laterAfterMs)
  return linesOf([question, answer, later, checkpoint("later-send"), lost, repaired, ...extra])
}

/** The ids of what `lostTurnTranscript` draws, in the order of the conversation Claude Code
 *  resumes: the rows the bridge wrote back stand at their own times, before the later Send the
 *  file holds before them (`timelineStep`). */
const LOST_TURN = ["u:question", "a:native:msg_1", "u:lost-send", "a:native:msg_2", "u:later-send"]

// Claude Code 2.1.310 and 2.1.311 resume the later Send past the parent the file lacks from the
// row closest before it in time, here the repaired answer, so the resumed request holds all five
// once, in the order of their chain. The view draws those five once, in that order, after reload
// and in history.
test("a later Send whose parent a lost write took draws every row the resumed request holds once, the rows the Legion bridge wrote back among them, in the request's order, after reload and in history", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  await writeFile(path, lostTurnTranscript(4_800))
  const drawn = messagesOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(drawn.map(({ id }) => id)).toEqual(LOST_TURN)
  expect(messagesOf((await restoredView(configDir)).replay(SESSION).frames)).toEqual(drawn)

  let parent = "later-send"
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => {
    const row = {
      ...user(`later-${index}`, parent, `later ${index}`),
      timestamp: new Date(AT + 20_000 + index * 1_000).toISOString(),
    }
    parent = row.uuid
    return JSON.stringify(row)
  })
  await appendFile(path, `${later.join("\n")}\n`)
  const reloaded = await restoredView(configDir)
  const tail = reloaded.replay(SESSION)
  expect(messagesOf(tail.frames).map(({ id }) => id)).not.toContain("u:question")
  if (typeof tail.earlier !== "string") throw new Error("Expected a cursor to earlier turns")
  const page = messagesOf((await reloaded.history(SESSION, tail.earlier))?.frames ?? [])
  expect(page.slice(0, LOST_TURN.length)).toEqual(drawn)
})

// Claude Code looks for that row at most 5 s before the row whose parent is missing. With none
// there, the chain is the later Send alone, and Claude Code resumes it alone too.
for (const [laterAfterMs, ids] of [
  [5_000, LOST_TURN],
  [5_001, ["u:later-send"]],
  [30_000, ["u:later-send"]],
] as const) {
  test(`a row whose parent the transcript lacks goes on from the row closest before it only within 5 s, as Claude Code resumes: ${laterAfterMs} ms`, async () => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    await writeFile(join(project, `${SESSION}.jsonl`), lostTurnTranscript(laterAfterMs))
    const drawn = messagesOf((await restoredView(configDir)).replay(SESSION).frames)
    expect(drawn.map(({ id }) => id)).toEqual([...ids])
  })
}

// Of rows Claude Code's step could take, it passes over one of another chain than the row's (a
// side chain's row is not in the index at all) and one with no time, and of two of one time it
// takes the earlier in the file. Each extra row here would be the closest otherwise, so the
// chain still goes on from the repaired answer.
for (const [what, extra] of [
  [
    "a side chain's row 1 ms before it",
    {
      ...user("side", "answer", "a side chain's row"),
      isSidechain: true,
      timestamp: new Date(AT + 9_899).toISOString(),
    },
  ],
  [
    "a row with no time, later in the file",
    { ...user("timeless", "answer", "a row with no time"), timestamp: "not a time" },
  ],
  [
    "a row of the repaired answer's time, later in the file",
    {
      ...user("tied", "answer", "a row of one time"),
      timestamp: new Date(AT + 5_100).toISOString(),
    },
  ],
] as const) {
  test(`a row whose parent the transcript lacks goes on from the row Claude Code's step takes, past ${what}`, async () => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    await writeFile(join(project, `${SESSION}.jsonl`), lostTurnTranscript(4_800, [extra]))
    const drawn = messagesOf((await restoredView(configDir)).replay(SESSION).frames)
    expect(drawn.map(({ id }) => id)).toEqual(LOST_TURN)
  })
}

// Claude Code takes the same step where a row's parent is one the walk already took, as in a
// loop of parents: the chain goes on from the closest row before it in time, here the answer.
test("a row whose parent the chain already walked goes on from the closest row before it in time, as Claude Code resumes", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const at = (ms: number) => ({ timestamp: new Date(AT + ms).toISOString() })
  const rows = [
    user("question", null, "the question"),
    { ...assistant("answer", "question", "msg_1", 0, text("the answer")), ...at(100) },
    { ...user("loop-first", "loop-second", "the first row of a loop"), ...at(5_000) },
    { ...user("loop-second", "loop-first", "the second row of a loop"), ...at(5_100) },
    { ...user("after-loop", "loop-second", "the row after the loop"), ...at(9_900) },
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const drawn = messagesOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(drawn.map(({ id }) => id)).toEqual([
    "u:question",
    "a:native:msg_1",
    "u:loop-first",
    "u:loop-second",
    "u:after-loop",
  ])
})

/** The ids of what a view restored from the transcript `lines` draws, in order. */
async function drawnIds(lines: string): Promise<string[]> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), lines)
  return messagesOf((await restoredView(configDir)).replay(SESSION).frames).map(({ id }) => id)
}

const GAP_WORDS =
  "A row Claude Code never printed is missing here; Legion's repair restored the rows before it."

// Where the later Send comes more than 5 s after the repaired answer, Claude Code's step finds no
// row, so the Legion bridge writes a gap row on the repaired answer a millisecond before the later
// Send. Claude Code 2.1.310 and 2.1.311 walk through such a row, of type system and subtype
// informational, and leave it out of the request they resume. The view goes on through it and
// draws nothing for it, by its label alone: a gap row of a type the view would otherwise draw is
// drawn neither.
for (const [shape, fields] of [
  [
    "the system row the bridge writes",
    { content: GAP_WORDS, level: "info", subtype: "informational", type: "system" },
  ],
  [
    "a local command's output row",
    { content: GAP_WORDS, subtype: "local_command", type: "system" },
  ],
  [
    "an attachment with words Claude Code rendered",
    {
      attachment: { type: "date" },
      rendered: [{ content: GAP_WORDS }],
      renderedRole: "system",
      type: "attachment",
    },
  ],
] as const) {
  test(`a gap row the Legion bridge wrote draws nothing, and the chain goes on through it to every row the resumed request holds: ${shape}`, async () => {
    const { gap } = lostTurnRows(30_000)
    expect(await drawnIds(lostTurnTranscript(30_000, [gap(fields)]))).toEqual(LOST_TURN)
  })
}

/** A Send folded into the running turn after the answer, as Claude Code writes one. */
function foldAfterAnswer() {
  const words = "words typed mid-turn"
  const reminder = [
    "<system-reminder>",
    "The user sent a new message while you were working:",
    words,
    "",
    "This is how Claude Code surfaces messages the user sends mid-turn, within the running turn.",
    "</system-reminder>",
  ].join("\n")
  return native("fold", "answer", {
    attachment: {
      commandMode: "prompt",
      delivery_id: "delivery",
      prompt: [text(words)],
      source_uuid: "line",
      type: "queued_command",
    },
    rendered: [{ content: [text(reminder)] }],
    timestamp: new Date(AT + 200).toISOString(),
    type: "attachment",
  })
}

// Claude Code 2.1.310 and 2.1.311 resume from the leaf their loader chooses: the row the last
// `last-prompt` row names, the Legion bridge's own among them, or the file's last row where that
// row descends from it and it is not explicit; with no such row, the file's last row, or the
// newest row that descends from it; then the nearest user or assistant row above. They add each
// row after that leaf that is no user or assistant row. Rows of the lost turn's transcript in other
// orders, the first four as both versions resumed them, and rows of a rewind and of a fold.
{
  const { answer, checkpoint, later, lost, question, repaired } = lostTurnRows(4_800)
  const far = lostTurnRows(30_000)
  const withoutLater = LOST_TURN.slice(0, 4)
  const at = (ms: number) => ({ timestamp: new Date(AT + ms).toISOString() })
  const first = user("first-question", null, "the first question")
  const firstAnswer = {
    ...assistant("first-answer", "first-question", "msg_1", 0, text("the first answer")),
    ...at(100),
  }
  const second = { ...user("second-question", "first-answer", "the second question"), ...at(200) }
  const secondAnswer = {
    ...assistant("second-answer", "second-question", "msg_2", 0, text("the second answer")),
    ...at(300),
  }
  const rewind = checkpoint("first-answer", { explicit: true })
  const firstTurn = ["u:first-question", "a:native:msg_1"]
  for (const [what, rows, ids] of [
    [
      "no last-prompt row: from the repaired answer, the file's last row, without the later Send",
      [question, answer, later, lost, repaired],
      withoutLater,
    ],
    [
      "a stale checkpoint the repaired rows descend from: from the repaired answer",
      [question, answer, checkpoint("answer"), lost, repaired],
      withoutLater,
    ],
    [
      "a stale checkpoint and a later Send whose parent is missing: from the repaired answer, without the later Send",
      [question, answer, checkpoint("answer"), later, lost, repaired],
      withoutLater,
    ],
    [
      "the Legion bridge's last-prompt row naming the later Send after a stale checkpoint: from the later Send",
      [
        question,
        answer,
        checkpoint("answer"),
        later,
        lost,
        repaired,
        checkpoint("later-send", { legion: { repair: "leaf" } }),
      ],
      LOST_TURN,
    ],
    [
      "a gap row as the file's last row and no last-prompt row: from the repaired answer it rests on",
      [
        far.question,
        far.answer,
        far.later,
        far.lost,
        far.repaired,
        far.gap({ content: GAP_WORDS, level: "info", subtype: "informational", type: "system" }),
      ],
      withoutLater,
    ],
    [
      "no last-prompt row and a newer row that descends from the file's last row: from that row",
      [question, answer, { ...later, parentUuid: "repaired-answer" }, lost, repaired],
      LOST_TURN,
    ],
    [
      "an explicit checkpoint before rows of a later turn: from its row",
      [first, firstAnswer, second, secondAnswer, rewind],
      firstTurn,
    ],
    [
      "an explicit checkpoint and a row after it that descends from it: from that row",
      [
        first,
        firstAnswer,
        second,
        secondAnswer,
        rewind,
        { ...user("after-rewind", "first-answer", "a question after the rewind"), ...at(400) },
      ],
      [...firstTurn, "u:after-rewind"],
    ],
    [
      "a checkpoint naming a fold after the answer: from the answer, then the fold",
      [question, answer, foldAfterAnswer(), checkpoint("fold")],
      ["u:question", "a:native:msg_1", "e:fold"],
    ],
    [
      "a fold after the answer and no last-prompt row: from the answer, then the fold",
      [question, answer, foldAfterAnswer()],
      ["u:question", "a:native:msg_1", "e:fold"],
    ],
    [
      "a checkpoint naming one of two rows after the answer: from the answer, then both",
      [
        question,
        answer,
        foldAfterAnswer(),
        { ...dateRow("date-context", "answer"), ...at(300) },
        checkpoint("fold"),
      ],
      ["u:question", "a:native:msg_1", "e:fold", "e:date-context"],
    ],
  ] as const) {
    test(`the view draws the conversation from the leaf Claude Code resumes: ${what}`, async () => {
      expect(await drawnIds(linesOf(rows))).toEqual([...ids])
    })
  }
}

/** The uuids of the rows a read of the transcript of `rows` draws, in the order of the
 *  conversation Claude Code resumes: each line takes the session's id, and a user or assistant row
 *  a message of its own uuid, which the reader needs to draw it. */
async function resumedRows(rows: readonly Record<string, unknown>[]): Promise<string[]> {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const lines = rows.map((row) => {
    const words = [text(String(row["uuid"]))]
    const message =
      row["type"] === "user"
        ? { content: words, role: "user" }
        : row["type"] === "assistant"
          ? { content: words, model: MODEL, role: "assistant", type: "message" }
          : undefined
    return { ...row, sessionId: SESSION, ...(message !== undefined && { message }) }
  })
  await writeFile(join(project, `${SESSION}.jsonl`), linesOf(lines))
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
  return [...(read?.messages ?? [])].flatMap((message) =>
    message.role === "assistant"
      ? message.group.rows.map(({ row }) => row.uuid)
      : [message.row.uuid],
  )
}

// The daemon's Claude Code bridge copies the leaf rule, the chain walk and the step past a missing
// parent into Go (claudeResume in packages/daemon/internal/claudebridge/repair.go), and its
// TestClaudeResumeReadsTheContractsFixture reads the same transcripts: a change to either copy's
// rules that the other does not follow is red on the side that did not move. The view draws the
// chain's user and assistant rows, and nothing for a gap row, so what it draws ends at the leaf.
// It draws nothing where Claude Code resumes no earlier row or exits: only the bridge's repair
// tells those two apart.
for (const { chain, leaf, name, outcome, rows } of resumeFixture.cases) {
  test(`the view draws the conversation Claude Code resumes from contracts' fixtures/claude-resume-leaf.json: ${name}`, async () => {
    const types = new Map(rows.map((row) => [row.uuid, row.type]))
    const drawn =
      outcome === "resumes"
        ? chain.filter((uuid) => ["user", "assistant"].includes(types.get(uuid) ?? ""))
        : []
    expect(drawn.at(-1)).toBe(leaf ?? undefined)
    expect(await resumedRows(rows)).toEqual(drawn)
  })
}

// This module keeps its step past a missing parent (MISSING_PARENT_WINDOW_MS) to itself, so the
// fixture's step_ms is held to what the view draws: a row whose parent the transcript lacks goes on
// from a row step_ms before it, and from none a millisecond further.
test("a row whose parent the transcript lacks goes on from a row at most contracts' fixtures/claude-resume-leaf.json's step_ms before it", async () => {
  for (const [after, drawn] of [
    [resumeFixture.step_ms, ["question", "later-send"]],
    [resumeFixture.step_ms + 1, ["later-send"]],
  ] as const) {
    const rows = [
      { parentUuid: null, timestamp: new Date(AT).toISOString(), type: "user", uuid: "question" },
      {
        parentUuid: "closing-row",
        timestamp: new Date(AT + after).toISOString(),
        type: "user",
        uuid: "later-send",
      },
    ]
    expect(await resumedRows(rows)).toEqual([...drawn])
  }
})

// The rows the bridge wrote back stand at their own times, and move no row after them: the next
// row that takes none of its own stands just after the later Send, as it would with no repair.
test("the rows the Legion bridge wrote back stand at their own times and move no later row", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), lostTurnTranscript(4_800))
  const view = await restoredView(configDir)
  expect(messagesOf(view.replay(SESSION).frames).map(({ at, id }) => ({ at, id }))).toEqual([
    { at: AT, id: "u:question" },
    { at: AT + 100, id: "a:native:msg_1" },
    { at: AT + 5_000, id: "u:lost-send" },
    { at: AT + 5_100, id: "a:native:msg_2" },
    { at: AT + 9_900, id: "u:later-send" },
  ])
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
  expect(read?.liveFrom(Number.POSITIVE_INFINITY)).toBe(AT + 9_900 + 1 / SLOTS_PER_MS)
})

// The bridge writes a stopped turn's rows back after their parent, the file's last row, which
// stands past its own time where the row before it has the same millisecond. Each row stands after
// the row it rests on, though its own time is earlier.
test("rows the Legion bridge wrote back stand after the row they rest on, where that row stands past their own time", async () => {
  const stopped = (row: string) => ({ legion: { repair: "stopped_turn", row } })
  const rows = [
    user("question", null, "the question"),
    assistant("answer", "question", "msg_1", 0, text("the answer")),
    { ...user("frame", "answer", "the stopped Send"), ...stopped("frame") },
    {
      ...user("interrupt", "frame", "[Request interrupted by user]"),
      timestamp: new Date(AT + 1).toISOString(),
      ...stopped("interrupt"),
    },
  ]
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), linesOf(rows))
  const drawn = messagesOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(drawn.map(({ at, id }) => ({ at, id }))).toEqual([
    { at: AT, id: "u:question" },
    { at: AT + 1, id: "a:native:msg_1" },
    { at: AT + 2, id: "u:frame" },
    { at: AT + 3, id: "u:interrupt" },
  ])
})

// A lost turn can hold a Send folded into it and a batch of parallel tool calls, whose first
// result is on no parent chain, so the view draws the chain in file order, where the bridge's rows
// come after the later Send. The fold, a row that takes no place of its own, still stands at its
// own time with the rest of its turn, before the later Send.
test("a fold the Legion bridge wrote back stands at its own time, in a turn of parallel tool calls drawn in file order", async () => {
  const at = (ms: number) => ({ timestamp: new Date(AT + ms).toISOString() })
  const lostRow = (row: string) => ({ legion: { parent: "observed", repair: "lost_row", row } })
  const call = (uuid: string, parentUuid: string, index: number, id: string, ms: number) => ({
    ...assistant(uuid, parentUuid, "msg_2", index, {
      id,
      input: {},
      name: "Read",
      type: "tool_use",
    }),
    ...at(ms),
    ...lostRow("assistant"),
  })
  const result = (uuid: string, parentUuid: string, toolUseId: string, ms: number) => ({
    ...native(uuid, parentUuid, {
      message: {
        content: [{ content: "read", tool_use_id: toolUseId, type: "tool_result" }],
        role: "user",
      },
      sourceToolAssistantUUID: parentUuid,
      type: "user",
    }),
    ...at(ms),
    ...lostRow("tool_result"),
  })
  const { answer, checkpoint, later, question } = lostTurnRows(4_800)
  const rows = [
    question,
    answer,
    later,
    checkpoint("later-send"),
    {
      ...native("lost-fold", "answer", {
        attachment: { prompt: [text("words typed mid-turn")], type: "queued_command" },
        type: "attachment",
      }),
      ...at(5_000),
      ...lostRow("fold"),
    },
    call("call-a", "lost-fold", 0, "toolu_A", 5_010),
    call("call-b", "call-a", 1, "toolu_B", 5_020),
    result("result-a", "call-a", "toolu_A", 5_030),
    result("result-b", "call-b", "toolu_B", 5_040),
    {
      ...assistant("repaired-answer", "result-b", "msg_3", 0, text("the repaired answer")),
      ...at(5_100),
      ...lostRow("assistant"),
    },
  ]
  expect(await drawnIds(linesOf(rows))).toEqual([
    "u:question",
    "a:native:msg_1",
    "e:lost-fold",
    "a:native:msg_2",
    "a:native:msg_3",
    "u:later-send",
  ])
})

// A Send folded into a running turn is a queued_command attachment, as Claude Code 2.1.310 writes
// one (`packages/daemon/internal/claudebridge/testdata/fold-attachment.jsonl`): its prompt, source
// and delivery, the reminder it rendered, and no origin. The Legion bridge writes such a row back
// after a lost write with the fold's prompt and no rendered entry, labelled as Legion's, and copies
// an origin only where Claude Code's stdout row had one (`lostrows.go`, observedFold). The view
// reads the repaired fold as it reads Claude Code's own fold row: one message, of the same id and
// heading, holding the words, after reload and in history.
test("a fold the Legion bridge wrote back shows its words once, as Claude Code's own fold row reads, after reload and in history", async () => {
  const words = "words typed mid-turn"
  const reminder = [
    "<system-reminder>",
    "The user sent a new message while you were working:",
    words,
    "",
    "This is how Claude Code surfaces messages the user sends mid-turn, within the running turn.",
    "</system-reminder>",
  ].join("\n")
  const transcriptOf = async (repaired: boolean) => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    const path = join(project, `${SESSION}.jsonl`)
    await mkdir(project, { recursive: true })
    const rows = [
      user("question", null, "the question"),
      assistant("answer", "question", "msg_1", 0, text("the first step")),
      native("fold", "answer", {
        attachment: {
          commandMode: "prompt",
          delivery_id: "delivery",
          prompt: [text(words)],
          source_uuid: "line",
          type: "queued_command",
        },
        ...(repaired
          ? { legion: { parent: "observed", repair: "lost_row", row: "fold" } }
          : { rendered: [{ content: [text(reminder)] }] }),
        type: "attachment",
      }),
      assistant("after", "fold", "msg_2", 0, text("the next step")),
    ]
    await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
    return { configDir, path }
  }
  const folds = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "message" && frame.message.id.endsWith(":fold") ? [frame.message] : [],
    )
  const ownTranscript = await transcriptOf(false)
  const own = folds((await restoredView(ownTranscript.configDir)).replay(SESSION).frames)
  const { configDir, path } = await transcriptOf(true)
  const shown = folds((await restoredView(configDir)).replay(SESSION).frames)
  expect(own).toHaveLength(1)
  expect(shown).toHaveLength(1)
  expect(shown.map(({ id, parts }) => ({ heading: parts[0], id }))).toEqual(
    own.map(({ id, parts }) => ({ heading: parts[0], id })),
  )
  expect(shown[0]?.parts.at(-1)).toEqual(text(words))
  expect(folds((await restoredView(configDir)).replay(SESSION).frames)).toEqual(shown)

  let parent = "after"
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => {
    const row = user(`later-${index}`, parent, `later ${index}`)
    parent = row.uuid
    return JSON.stringify(row)
  })
  await appendFile(path, `${later.join("\n")}\n`)
  const reloaded = await restoredView(configDir)
  const tail = reloaded.replay(SESSION)
  expect(folds(tail.frames)).toEqual([])
  if (typeof tail.earlier !== "string") throw new Error("Expected a cursor to earlier turns")
  const page = await reloaded.history(SESSION, tail.earlier)
  expect(folds(page?.frames ?? [])).toEqual(shown)
})

test.each([
  ["no", undefined],
  ["an empty", ""],
])("two consecutive assistant rows with %s message.id each show once", async (_, id) => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const rows = [
    user("question", null, "the question"),
    assistant("first", "question", id, 0, text("the first id-less answer")),
    assistant("second", "first", id, 0, text("the second id-less answer")),
    native("synthetic", "second", {
      message: {
        content: [text("Claude Code's own answer")],
        id,
        model: "<synthetic>",
        role: "assistant",
        type: "message",
      },
      type: "assistant",
    }),
    { ...assistant("meta", "synthetic", id, 0, text("context, not an answer")), isMeta: true },
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const answers = answersOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(answers.map(({ id, parts }) => ({ id, parts }))).toEqual([
    { id: "a:native-row:first", parts: [text("the first id-less answer")] },
    { id: "a:native-row:second", parts: [text("the second id-less answer")] },
  ])
})

// The mod reports each row of a live step's answer on the response door, here under an origin it
// could not classify, and the live view draws the step from the socket. A row whose uuid that door
// carried is part of what the live view drew (`claudeResponseRow`), so after a reload the answer's
// row, which names no message.id, draws once, as that step, and never as a message of its own.
test("an id-less answer row a live step's response append carried draws once, as that step, after a reload", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  await writeFile(path, `${JSON.stringify(user("question", null, "the question"))}\n`)
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
  const stream = createClaudeAgentStream({
    isPane: false,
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
    warn: (warning) => {
      throw new Error(warning)
    },
  })
  publisher.attachHistory(SESSION, source)
  publisher.noteViewer()
  const subject = agentStreamFramesSubject(SESSION)
  const turnId = "unclassified-turn"
  const answer = text("the streamed id-less answer")
  const step = { index: 0, kind: "step", model: MODEL, turnId } as const
  stream.record(subject, { kind: "turn-start", turnId })
  stream.record(subject, { ...step, done: false, parts: [answer] })
  stream.record(subject, {
    door: "response",
    kind: "append",
    message: { content: [answer], role: "assistant", type: "assistant" },
    origin: { kind: "unclassified" },
    uuid: "answer",
  })
  stream.record(subject, { ...step, done: true, parts: [answer] })
  stream.record(subject, { kind: "turn-complete", stopReason: "answer", turnId })
  const row = assistant("answer", "question", undefined, 0, answer)
  await appendFile(path, `${JSON.stringify(row)}\n`)
  // A prompt after the turn, whose identity is written after any the turn's rows took.
  stream.record(subject, prompt("after", 10, [text("a later prompt")], { kind: "user" }))
  await identitiesSaved(configDir, ["after"])
  const answers = answersOf((await restoredView(configDir)).replay(SESSION).frames)
  expect(answers.map(({ id, parts }) => ({ id, parts }))).toEqual([
    { id: `a:${turnId}:0`, parts: [answer] },
  ])
})

// A restore of the transcript that runs after a viewer started watching keeps the transcript's
// rows for replays and puts none on the wire. When the follower finds the transcript later and its
// catch-up reads a transcript-only row the restore already keeps, that catch-up is how the watching
// viewer sees the row: one frame, at the place the restore gave it. The test hands the publisher
// the follower's catch-up itself; the runner and the follower do not run.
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

// A row that a frame already put on the wire does not go out again when a catch-up reads it: the
// viewer has it. The frame can be a reannounce of the replacement after a /clear
// (`publishReplacement`), or an earlier `backfill` of the same row; the second carrier checks
// `backfill` itself, since the runner hands one conversation's catch-up over once.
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

// A read gives each row the place the transcript follower gives it live: its own time, or a
// millisecond after the row before it, whether that row shows or not. A row whose identity keeps
// the place the follower gave it (`place`), such as a streamed step's first row, which stands where
// the step went out, is read at that place, and the rows after it rise from it. An older identity,
// whether it says the live view drew the row at its place (`placed`) or names only the time the
// live view first drew it at, holds no place, and its row is placed by the rule.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

// A row Claude Code wrote with no timestamp, or one that does not parse, takes the place the
// follower gives it live: a millisecond after the row before it. The rows after it rise from it.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

/** A row Claude Code writes that no frame draws: a `todo` attachment, stamped `AT`. */
function hiddenRow(uuid: string, parentUuid: string | null) {
  return native(uuid, parentUuid, { attachment: { content: [], type: "todo" }, type: "attachment" })
}

/** A date context row, stamped `AT`, which the view draws. */
function dateRow(uuid: string, parentUuid: string | null) {
  return native(uuid, parentUuid, {
    attachment: { type: "date" },
    rendered: [{ content: `The date context of ${uuid}.` }],
    renderedRole: "system",
    type: "attachment",
  })
}

const slot = 1 / SLOTS_PER_MS

/** Enough rows nothing draws to take every slot of a millisecond, each linked to the one before,
 *  the first to `parentUuid`. */
function slotsOfAMillisecond(parentUuid: string | null) {
  return Array.from({ length: SLOTS_PER_MS - 1 }, (_, index) =>
    hiddenRow(`hidden-${index}`, index === 0 ? parentUuid : `hidden-${index - 1}`),
  )
}

// The restore draws only the rows below the cut, so the cut is the smallest place a later row can
// take. `through` is the start of row `throughRow`, or the transcript's end; `kept` are the places
// the rows' identities keep.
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
)

// Claude Code 2.1.310 writes a batch of parallel tool calls as one call row on another, and each
// result's parent is its own call row; the next response hangs off the result written last. So
// the first call's result is on no parent chain from the newest row (real rows 27 to 31 of a
// --serve run's transcript: calls 213e6f0c and 999f5033, results d89fe28e and e054e79b). A turn
// read back from the transcript must show both results, as the live view showed them.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

// While a turn runs, Claude Code appends a row every few tens of milliseconds. A read of a
// transcript that keeps growing by appends must still answer: it is the restore a restarted
// session's first replay waits on, and the page a reader asks for.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

/** Moves the file's times forward and leaves its size, as another process's append does between
 * the time update at the start of its write and the size update as it copies its bytes. */
function moveTimes(path: string): void {
  const later = new Date(statSync(path).mtimeMs + 1_000)
  utimesSync(path, later, later)
}

/** A clock for a read's wait that moves only when the reader pauses: each pause adds its length,
 * counts itself, runs the action set for that count, and then yields a turn so file I/O goes on. */
function steppedClock() {
  let elapsed = 0
  let pauses = 0
  const actions = new Map<number, () => void>()
  const clock: TranscriptClock = {
    now: () => elapsed,
    async sleep(ms) {
      elapsed += ms
      pauses += 1
      actions.get(pauses)?.()
      await nextTurn()
    },
  }
  return {
    clock,
    elapsed: () => elapsed,
    /** Runs `action` at the `count`th pause from now. */
    afterPauses(count: number, action: () => void): void {
      actions.set(pauses + count, action)
    },
  }
}

/** A transcript of two rows, and a source whose index passes call `atFirstRow` at the first row
 * and whose reads wait on `clock` when one is given. */
async function twoRowTranscript(atFirstRow: (path: string) => void, clock?: TranscriptClock) {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const rows = [user("u1", null, "first"), user("u2", "u1", "second")]
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

// The first index pass sees the times move with no growth, as a stat inside another process's
// append does; the append completes during the next pass, which must answer.
test("a read whose transcript's times move without growth while it indexes reads again and answers", async () => {
  let passes = 0
  const { source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes === 1) moveTimes(path)
    if (passes === 2) appendFileSync(path, appendedRow)
  })
  const read = await source.read()
  expect(read).toBeDefined()
  expect([...(read?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  expect(passes).toBe(2)
  expect(warnings).toEqual([])
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }, { tag: "u3" }])
  expect(warnings).toEqual([])
})

// An index pass whose transcript grew since its stamp ends on two stats of its path, one before its
// anchor check and one after it. A second stat that finds the times moved at the size the first
// found lands inside the next append, which has started and not yet grown the file, so the pass
// is not current; the read indexes again, and answers once that append completes.
test("a read whose transcript grew since its stamp and is still in an append at the end check reads again and answers once the append completes", async () => {
  const time = steppedClock()
  let passes = 0
  // Armed at the first pass's first row with the transcript's path and the stats of it that pass
  // has left to make through the end check's second: the end check's first stat, then that one.
  let armed: { path: string; stats: number } | undefined
  const { source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes !== 1) return
    appendFileSync(path, appendedRow)
    armed = { path, stats: 2 }
    // The next append completes at the reader's first pause, 10 ms on by its clock.
    time.afterPauses(1, () =>
      appendFileSync(path, `${JSON.stringify(user("u4", "u3", "completed"))}\n`),
    )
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
    const read = await source.read()
    expect([...(read?.messages ?? [])]).toMatchObject([
      { tag: "u1" },
      { tag: "u2" },
      { tag: "u3" },
      { tag: "u4" },
    ])
    expect(warnings).toEqual([])
    expect(time.elapsed()).toBeGreaterThan(0)
  } finally {
    stats.mockRestore()
  }
})

test("a read whose transcript's times keep moving without growth is refused at the bound, with a warning", async () => {
  let passes = 0
  const time = steppedClock()
  const { source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    moveTimes(path)
  }, time.clock)
  const read = await source.read()
  expect(read).toBeUndefined()
  expect(passes).toBeGreaterThan(1)
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toStartWith(`${TRANSCRIPT_READ_FAILED} — `)
  expect(warnings[0]).toBe(
    `${TRANSCRIPT_READ_FAILED} — the transcript's times kept moving during indexing while its size did not grow, past the read's 1500 ms wait`,
  )
  expect(time.elapsed()).toBeGreaterThanOrEqual(transcript.CHANGE_WAIT_MS)
  expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
})

// An index pass that proves its transcript replaced or truncated fails the read at once with its
// warning, rather than reading again: a pass from the same index could join rows of two versions.
// The read after it indexes the new file from its start.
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
  expect(warnings[0]).toBe(
    `${TRANSCRIPT_READ_FAILED} — the transcript was replaced during indexing: its path names another file`,
  )
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "r1" }, { tag: "r2" }])
  expect(warnings).toHaveLength(1)
})

// A read whose opened transcript has the cached index's file, size and times takes that index
// once it finds the path still names that file. A path that names another file by then was
// replaced after the open, so the read fails at once with its warning, and the next read indexes
// the new file.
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
    // The rename waits for the handle's stat: unlinking the cached file can move its change time,
    // and the handle must still match the cached index's stamp.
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
    expect(warnings[0]).toBe(
      `${TRANSCRIPT_READ_FAILED} — the transcript was replaced during indexing: its path names another file`,
    )
    expect(opens).toBe(1)
  } finally {
    spy.mockRestore()
  }
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "r1" }, { tag: "r2" }])
  expect(warnings).toHaveLength(1)
})

// A read whose opened transcript has the cached index's file, size and times asks whether the path
// still stands at that version. Times moved since with no growth are what a stat inside another
// process's append finds, so the read looks again rather than failing, and answers once the append
// completes.
test("a read whose cached transcript's times move without growth after it is opened reads again and answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const cached = await source.read()
  expect([...(cached?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  // The second read finds the transcript's path already, so its first stat of it is the cached
  // fast path's, after the open: the handle still has the cached stamp's size and times.
  let armed = true
  const realStat = fs.stat
  const stats = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    if (armed && args[0] === path) {
      armed = false
      moveTimes(path)
      // The append completes at the reader's first pause, 10 ms on by its clock.
      time.afterPauses(1, () => appendFileSync(path, appendedRow))
    }
    return realStat(...args)
  }) as typeof fs.stat)
  try {
    const read = await source.read()
    expect([...(read?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }, { tag: "u3" }])
    expect(warnings).toEqual([])
    expect(time.elapsed()).toBeGreaterThan(0)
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
  expect(warnings[0]).toBe(
    `${TRANSCRIPT_READ_FAILED} — the transcript was truncated during indexing: it is shorter than at the last look`,
  )
  const next = await source.read()
  if (next === undefined) throw new Error("Expected the truncated transcript")
  expect([...next.messages]).toEqual([])
  expect(warnings).toHaveLength(1)
})

// A rewrite in place that keeps the file's size moves its times and changes its anchored bytes,
// which no later look can clear, so the read fails at once with a warning that says so, and the
// next read indexes the rewritten file from its start.
test("a read whose transcript is rewritten in place while it indexes is refused at once with a warning, and the next read indexes the rewritten file", async () => {
  const rows = [user("u1", null, "FIRST"), user("u2", "u1", "SECOND")]
  let calls = 0
  const { source, warnings } = await twoRowTranscript((path) => {
    calls += 1
    if (calls !== 1) return
    writeFileSync(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
    moveTimes(path)
  })
  expect(await source.read()).toBeUndefined()
  expect(calls).toBe(1)
  expect(warnings).toEqual([
    `${TRANSCRIPT_READ_FAILED} — the transcript was rewritten in place during indexing: its anchored bytes changed`,
  ])
  const next = await source.read()
  expect([...(next?.messages ?? [])]).toMatchObject([{ tag: "u1" }, { tag: "u2" }])
  expect(warnings).toHaveLength(1)
})

// An index pass's end check stats its path before its anchor check and again after it. A path that
// shrinks between the two was truncated, which no later look can clear, so the read fails at once
// with its warning rather than reading again: a pass from the same index could join rows of two
// versions. The read after it indexes the shorter file from its start.
test("a read whose transcript shrinks between the end check's two stats is refused at once with a warning, and the next read indexes the shorter file", async () => {
  const firstRow = `${JSON.stringify(user("u1", null, "first"))}\n`
  let passes = 0
  // Armed at the first pass's first row with the transcript's path and the stats of it that pass
  // has left to make through the end check's second: the end check's first stat, then that one.
  let armed: { path: string; stats: number } | undefined
  const { path, source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (passes !== 1) return
    // The times move with no growth since the pass's stamp, so the end check's first stat finds
    // the file at its size and changed, and the check goes on to its second stat.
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
    expect(warnings[0]).toBe(
      `${TRANSCRIPT_READ_FAILED} — the transcript was truncated during indexing: it is shorter than at the last look`,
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

// An index pass reads its transcript in 256 KiB chunks. A pass whose reads end before the size it
// began with found the file truncated, so it fails the read at once with its warning, and the next
// read indexes the whole file from its start.
test("a read whose index pass ends short of the size it began with is refused at once with a warning, and the next read indexes the whole file", async () => {
  const { path, source, warnings } = await twoRowTranscript(() => undefined)
  const chunk = 256 * 1024
  const filler = `${JSON.stringify({ type: "api-request", synthetic: "x".repeat(1_000) })}\n`
  // 300 rows of about 1 KiB carry the file past its first chunk, and the second chunk holds u3.
  await appendFile(path, `${filler.repeat(300)}${appendedRow}`)
  const realOpen = fs.open
  let opens = 0
  let shortened = false
  const spy = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== path) return opened
    opens += 1
    const read = opened.read.bind(opened)
    // The pass's second chunk read starts at 256 KiB; no anchor or row read of this file does.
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
    expect(warnings[0]).toBe(
      `${TRANSCRIPT_READ_FAILED} — the transcript's reads ended during indexing short of the size the pass began with`,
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
    // The writer completes its append 30 ms on by the reader's clock (three of its 10 ms
    // pauses), well inside the read's wait.
    time.afterPauses(3, () => appendFileSync(path, appendedRow))
    return "bodies"
  })
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
})

// A body read checks its snapshot before the bodies too. A check that lands inside an append, after
// its time update and before its size update, waits the append out instead of refusing the read.
test("a body read that starts while an append is in progress answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  moveTimes(path)
  // The writer completes its append 30 ms on by the reader's clock (three of its 10 ms pauses),
  // while the check before the bodies waits.
  time.afterPauses(3, () => appendFileSync(path, appendedRow))
  const answer = await read.withMessageBodies(async () => "bodies")
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
  expect(time.elapsed()).toBeGreaterThan(0)
})

// A body read refuses a snapshot whose times stay moved without growth through every re-check,
// as an index read does: with the read's warning, so a restore that waits on it never comes back
// empty with nothing said. The times move with no byte changed, so the anchors still match.
test("a body read whose snapshot's times stay moved without growth through every re-check is refused with a warning", async () => {
  const { path, source, warnings } = await twoRowTranscript(() => undefined)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toHaveLength(1)
  expect(warnings).toEqual([
    `${TRANSCRIPT_READ_FAILED} — the transcript stayed changed in place, without growing, past the read's ${transcript.CHANGE_WAIT_MS} ms wait`,
  ])
})

// An append's moment between its time update and its size update can last far longer than a
// scheduling slice. On Linux 6.18.55, with one process appending 4096-byte rows 1 ms apart and
// another seeing each moment through stats at most 5 ms apart, six runs of 20,000 appends each held
// moments of up to 65, 130, 236, 390, 1,002 and 1,231 ms. A body read across one must answer once
// the append completes, inside the 2 s a replay waits (AGENT_STREAM_REPLAY_TIMEOUT_MS). The append
// here completes a second on by the reader's clock, which moves only when the reader pauses between
// looks, so how busy the machine is does not change what the row sees.
test("a body read whose snapshot's append stays in progress for a second answers once the append completes", async () => {
  const time = steppedClock()
  const { path, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    // A hundred of the reader's 10 ms pauses: a second on its clock.
    time.afterPauses(100, () => appendFileSync(path, appendedRow))
    return "bodies"
  })
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
})

// After its bodies, a body read checks the row-identity index beside the snapshot. An index whose
// times stay moved without growth past the read's wait is refused with the read's warning too.
test("a body read whose row-identity index's times stay moved without growth is refused with a warning", async () => {
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined)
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
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toStartWith(`${TRANSCRIPT_READ_FAILED} — the row-identity index `)
})

// The body read's check of the row-identity index after its bodies waits out an append in
// progress, as the transcript's checks do, and answers once the append completes.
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
  const answer = await read.withMessageBodies(async () => {
    moveTimes(identities)
    // The writer completes its append 30 ms on by the reader's clock (three of its 10 ms
    // pauses), while the check after the bodies waits.
    time.afterPauses(3, () => appendFileSync(identities, appendedIdentity))
    return "bodies"
  })
  expect(answer).toBe("bodies")
  expect(warnings).toEqual([])
  expect(time.elapsed()).toBeGreaterThan(0)
})

// An index replaced during the bodies is proven stale, so the body read is refused in silence, as
// one whose snapshot is proven stale is.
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
    // The new file holds the same row: only its replacement tells the two apart.
    const replacement = `${identities}.replacement`
    writeFileSync(replacement, identity)
    renameSync(replacement, identities)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toEqual([])
})

// The row-identity index is read again while it is changing, as the transcript is, and the
// warning at the read's bound names the file that stayed changed.
test("a read whose row-identity index's times keep moving without growth while it indexes is refused at the bound, with a warning that names the index", async () => {
  const time = steppedClock()
  const { configDir, source, warnings } = await twoRowTranscript(() => undefined, time.clock)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await writeFile(identities, `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`)
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== identities) return opened
    const read = opened.read.bind(opened)
    // Every look an index pass takes reads the file, so each one finds its times moved.
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      moveTimes(identities)
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const read = await source.read()
    expect(read).toBeUndefined()
    expect(warnings).toHaveLength(1)
    expect(warnings[0]).toBe(
      `${TRANSCRIPT_READ_FAILED} — the row-identity index's times kept moving during indexing while its size did not grow, past the read's ${transcript.CHANGE_WAIT_MS} ms wait`,
    )
    expect(time.elapsed()).toBeGreaterThanOrEqual(transcript.CHANGE_WAIT_MS)
    expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
  }
})

// One wait covers a read's two index refreshes. The row-identity index is refreshed first, since
// the transcript's rows are indexed under the Dispatch messages their identities name. An index
// that changes for a second on the reader's clock before it settles leaves the transcript the rest
// of that wait, not a fresh one, so a read whose transcript then keeps changing is refused at the
// read's bound, inside the 2 s a replay waits (AGENT_STREAM_REPLAY_TIMEOUT_MS).
test("a read whose row-identity index changes for a second before it settles and whose transcript then keeps changing is refused at the read's one bound, inside the replay's deadline", async () => {
  const time = steppedClock()
  let changing = true
  let passes = 0
  let firstPassAt: number | undefined
  // A hundred of the reader's 10 ms pauses: a second on its clock.
  time.afterPauses(100, () => {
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
    // Every look an index pass takes reads the file, so each one finds its times moved.
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      if (changing) moveTimes(identities)
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const read = await source.read()
    expect(read).toBeUndefined()
    // The transcript's first pass came once the index settled, a second on, and its passes ran
    // from there to the bound, 10 ms apart: fifty-one of them, the rest of the one wait.
    expect(firstPassAt).toBe(1_000)
    expect(passes).toBe(51)
    expect(warnings).toEqual([
      `${TRANSCRIPT_READ_FAILED} — the transcript's times kept moving during indexing while its size did not grow, past the read's ${transcript.CHANGE_WAIT_MS} ms wait`,
    ])
    expect(time.elapsed()).toBeGreaterThanOrEqual(transcript.CHANGE_WAIT_MS)
    expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
  }
})

// The read's one wait covers the body reads of the snapshot it returns too. A body read made after
// an index read that waited a second for its transcript to settle has the rest of that wait, so a
// snapshot whose times then stay moved without growth is refused at the read's bound, inside the
// 2 s a replay waits.
test("a body read after an index read that waited a second for its transcript is refused at the read's one bound, inside the replay's deadline", async () => {
  const time = steppedClock()
  let changing = true
  // A hundred of the reader's 10 ms pauses: a second on its clock.
  time.afterPauses(100, () => {
    changing = false
  })
  const { path, source, warnings } = await twoRowTranscript((path) => {
    if (changing) moveTimes(path)
  }, time.clock)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect(time.elapsed()).toBe(1_000)
  const answer = await read.withMessageBodies(async () => {
    moveTimes(path)
    return "bodies"
  })
  expect(answer).toBeUndefined()
  expect(warnings).toHaveLength(1)
  expect(warnings[0]).toStartWith(`${TRANSCRIPT_READ_FAILED} — `)
  expect(warnings[0]).toEndWith(
    `stayed changed in place, without growing, past the read's ${transcript.CHANGE_WAIT_MS} ms wait`,
  )
  expect(time.elapsed()).toBeGreaterThanOrEqual(transcript.CHANGE_WAIT_MS)
  expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
})

test("indexes a split UTF-8 row only once complete and drops offsets after a rewrite", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  const identities = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  await mkdir(project, { recursive: true })
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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

  // Rewrite the middle without changing the first or last bytes of the indexed prefix, then
  // grow the same inode. This is not an append and cannot serve the old snapshot.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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
  // Make the version look like an append to the bounded old-byte checks.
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
    // An exact transcript path that is not a regular file is a read failure, not absence.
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
  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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
  // The wrapper forwards every overload unchanged.
  const stats = spyOn(fs, "stat").mockImplementation(observeMissing as typeof realStat)
  try {
    source.noteRow({ at: AT, place: AT + 42, uuid: "first", visible: true })
    await missing.promise
    // Let the rejected lookup finish before the host writes the first row.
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
    await stored.promise
    const resumed = await createClaudeTranscript(options).read()
    expect(placesOf(resumed)).toEqual([{ at: AT + 42, tag: "first" }])
  } finally {
    opens.mockRestore()
  }
})

// A pane's Envoy card reaches Claude Code as two text blocks, and so can a person's own row: only
// the pane inbox's claim, which the row's identity keeps, tells the two apart. A restore reads the
// transcript, and draws each row as the live view drew it.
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

/** Two Sends a person sent this session, each taken as a card once its Dispatch attempt was
 *  spent (`../tests/mod.test.ts`), and a person's issue message of the first Send's words, whose
 *  frame names no delivery: the cards the session was handed, by the real renderer. */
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

/** The row Claude Code writes for a card this plugin submitted without `asUser`: one text block,
 *  under Claude Code's framing (`writtenCardText` in `./agent-stream-claude`). */
function framed(card: string) {
  return [text(`The claude-envoy plugin sent a message:\n${card}`)]
}

/** A card as the pane's card writer splits it (`trackPaneCards`): at its last newline. */
function splitCard(card: string) {
  const at = card.lastIndexOf("\n")
  return [text(card.slice(0, at)), text(card.slice(at + 1))]
}

/** One process's live view (`liveView`) with the session behind it: its claims on the rows the mod
 *  wrote (`./mod-session`), its record of which Dispatch message a row is, kept in the file
 *  `turns` (`./user-turn-state`), and the router that records a row its writer names as one
 *  (`./user-turn-router`). A restart builds it again from that file alone. */
async function cardTakeView(configDir: string, turns: string, isPane: boolean) {
  const state = userTurnState(turns, await readUserTurnState(turns))
  const claude = modSession({
    link: { connected: () => false, request: () => Promise.reject(new Error("no mod")) },
    warn: () => undefined,
  })
  const router = createUserTurnRouter({
    dispatch: async () => undefined,
    effortPicked: () => undefined,
    refreshSettings: () => undefined,
    reply: async () => undefined,
    session: claude,
    sessionId: () => SESSION,
    state,
    taken: async () => undefined,
    warn: () => undefined,
    ...(isPane
      ? { inbox: { notification: async () => "taken" as const, rows: "message" as const } }
      : {}),
  })
  /** The rows the session's records no longer hold (`age`). */
  const aged = new Set<string>()
  const live = liveView(configDir, {
    appendedRow: (row) => !aged.has(row) && claude.appendedRow(row),
    isPane,
    tagFor: (row) => (aged.has(row) ? undefined : state.messageOf(row)),
  })
  return {
    ...live,
    state,
    /** The rows `uuids` leave the session's records, as a row of a long session does once enough
     *  newer rows arrive: the router keeps which Dispatch message a row is for its newest rows
     *  only (`DELIVERED_ROWS_MAX` in `./user-turn-state`), and the session its claims on fewer
     *  still (`CLAIMED_ROWS_MAX` in `./mod-session`). */
    age(uuids: readonly string[]): void {
      for (const uuid of uuids) aged.add(uuid)
    },
    /** One of the mod's events, handed to the session and the router before the view records
     *  it, as the server hands each one (`./envoy-channel-server`). */
    draw(event: AppendEvent, paneCard?: string): void {
      claude.observe(event)
      router.observe(event)
      live.record(event, paneCard)
    },
  }
}

/**
 * The rows a live view drew from the lines `lines` of a transcript, each of the mod's events handed
 * to it as the server hands it (`draw`), read once the session's records of them are gone (`age`);
 * and what the live view drew. Each read must draw them as the live view did: in the same process,
 * from the index a read built while the records still held each row, and in the next process, from
 * an index built afresh; by a restore, and by a history page once newer turns have moved them out
 * of the ring.
 */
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
  // What the session keeps beside the transcript names each row, and holds none of its words.
  const index = join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`)
  const saved = await readFile(index, "utf8")
  for (const { parts } of drawn) {
    for (const part of parts) {
      if (part.type === "text") expect(saved).not.toContain(JSON.stringify(part.text).slice(1, -1))
    }
  }
  // The first read indexes the rows while the session's records still hold each one.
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

// A person's Send a terminal session took as a card is drawn live as the person's row, tagged with
// its Dispatch message, in the words they sent: the mod stamped the message the card delivers on
// the card's row (`../tests/mod.test.ts`). After a restart the session's own claims are gone, and a
// restore reads the transcript, the card claim each row's identity keeps and the record of which
// Dispatch message a row is, so it draws each row as the live view drew it: the prompt an idle
// session took, under Claude Code's framing, and the `isMeta` row the mod wrote into a running
// turn, which shows nothing of its own. The card of a person's issue message, whose words are the
// first Send's and whose delivery named no message, is the card it was.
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

// The same Send taken as a card in a Legion pane: the pane's inbox claimed the row Claude Code
// echoed by the digest of the card it wrote, and named the Send's Dispatch message beside it, which
// the stream's runner puts on the row's event (`./agent-stream-runner`,
// `../tests/agent-stream-control.test.ts`). A restore draws it as the person's tagged row, as it
// was live; the card of the person's issue message stays the card it was, and a row of the Send's
// card's very shape that no inbox wrote stays the person's row, with no tag.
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

// The router keeps which Dispatch message a row is for its newest rows only, and the session its
// claims on the rows the mod wrote for fewer still, so in a long session the rows a history page or
// the next process reads have left both. Each row's identity beside the transcript keeps the
// message the live view drew the row as (`ClaudeRowIdentity`, `dispatchMessageId`), so every read
// draws a person's Send a terminal session took as a card as the person's tagged row it was live,
// idle and in a running turn alike, and the card of a person's issue message, which no message
// names, stays the card it was.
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

// The same in a Legion pane: a person's Send the pane's inbox took as a card reads as the person's
// tagged row it was live, the card of a person's issue message stays the card it was, and a row of
// the Send's card's very shape that no inbox wrote stays the person's row, with no tag.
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

// A person's Send the session took as their own prompt is their row whatever its tag says, and the
// tag is what pairs the row with the copy of the message Dispatch stored: without it the page shows
// the person's message twice. The row's identity keeps it for every read.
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

// A person's Send the session takes while a turn runs is the `isMeta` row the mod writes under
// the plugin's origin, which shows nothing of its own: the live view draws it as the person's
// tagged row because this session wrote it. Once the session's claim on the row is gone, a read
// has the row's identity, which keeps the sender the live view drew the row from.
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

// A person's Send in a pane whose words hold a line of the shape a Dispatch item's header has is
// the person's row, by its delivery's tag: every read draws it from the sender its identity keeps.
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

/** Writes the identity lines `identities` beside the transcript of `configDir`, as a process
 *  that drew those rows left them. */
async function writeIdentities(configDir: string, identities: readonly object[]): Promise<void> {
  await writeFile(
    join(configDir, "projects", `.${SESSION}.envoy-stream.jsonl`),
    identities.map((identity) => `${JSON.stringify(identity)}\n`).join(""),
  )
}

// A read takes a row's sender from its identity, never from the rules its delivery's claims
// decide: here the identity names a sender those rules would not give the card.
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

// A row noted before identities kept a sender is read by its delivery's rules, as it was then:
// the pane's card by the claim its identity keeps, and a person's row of a card's shape as theirs.
// So is a row whose identity holds a sender of no shape a sender has.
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

// The 2.1.311 binary's `hs` (byte 257666393) writes all the notes `T5` (byte 248159044) formats
// for a prompt's pictures as one row, a text block each, with `isMeta` and `turnCompanion`; `uvr`
// (byte 260368404) forwards only `isMeta` live, where the row, which names no `promptId`,
// `promptSource` or `origin`, arrives by the `note` door under the engine's origin. Restore uses
// the same flag and verified Dispatch tag, not a stronger check that only the saved row could
// satisfy: it leaves out each note of where Claude Code put a picture's bytes and shows the notes
// of sizes alone as Claude Code's row, as the live view did.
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
)

// Measured on 2.1.311: Claude Code's own row of a `!` command's output and an SDK client's prompt
// of the very same words both reach the mod by the `command` door, `unclassified`, and only the
// prompt runs `prompt.submit` first, which the mod stamps on its row (`submitted`). The transcript
// keeps the same fact: the prompt's row names its `promptSource`, `sdk`, and the output's names
// none. A restore draws each row as the live view drew it, the prompt in a pane as Legion's.
test.each([
  ["a terminal session", false, ["u:sdk-prompt", [text(BASH_WORDS)]]],
  ["a pane", true, ["e:sdk-prompt", [text("Legion:"), text(BASH_WORDS)]]],
] as const)(
  "in %s, an SDK prompt of a `!` command's output's words restores as the prompt it was live, and Claude Code's own output row of them as its output",
  async (_label, isPane, prompted) => {
    const configDir = temp()
    const project = join(configDir, "projects", "-workspace")
    await mkdir(project, { recursive: true })
    /** A user row of `BASH_WORDS` as Claude Code 2.1.311 wrote it, with its own `fields`. */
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
)

// The ring holds the newest messages, and a page of earlier turns reads the rest from the
// transcript, which a long Legion pane reaches soon.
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

// A person's `/` message from Dispatch runs as `$.command.run`, and Claude Code echoes the
// command it ran - `/model anthropic/haiku` as `/model haiku` - in a row the live view does not
// draw (`runsCommandRow`). Nor does it draw the prompt this session submits at messages a turn
// never read (`runsUnreadPrompt`), which quotes rows already drawn. The session remembers a
// bounded number of claimed rows, and none after a restart, so each claim is kept with the row's
// identity for a restore and a history page.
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
  // The bounded claim set has forgotten both claimed rows.
  claimed.clear()

  const restarted = liveView(configDir, claims)
  await restarted.restore()
  expect(restarted.replayed().map(({ parts }) => parts)).toEqual(typed)

  const turns = personTurns("unread", 10, AGENT_STREAM_LIMITS.historyMessages)
  await appendFile(path, turns.lines)
  for (const event of turns.events) live.record(event)
  expect((await live.earlierPage()).map(({ parts }) => parts)).toEqual(typed)
})

test("a warm history page from a 512 MiB Claude transcript meets the replay deadline during an append", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  const first = `${JSON.stringify(user("first", null, "older turn, before the native tail"))}\n`
  const request = `${JSON.stringify({ type: "api-request", synthetic: "x".repeat(8_192) })}\n`
  const batch = Buffer.from(request.repeat(128))
  const fixtureBytes = 512 * 1024 * 1024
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

  const publisher = new AgentStreamPublisher({ now: () => AT, publish: () => undefined })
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
  // The timed refresh must extend the index, not take the unchanged-file fast path.
  await appendFile(path, request)

  const atBodyRead = Promise.withResolvers<boolean>()
  let overlapped = false
  const writer = atBodyRead.promise.then(async (isReading) => {
    if (!isReading) return
    await appendFile(path, request)
    overlapped = true
  })
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    const opened = await realOpen(...args)
    if (args[0] !== path) return opened
    const read = opened.read.bind(opened)
    // The selected row starts at zero. Only its exact body read uses this length;
    // neither the file anchors nor index extension issue that read.
    opened.read = (async (buffer: Buffer, offset: number, length: number, position: number) => {
      if (position === 0 && length === first.length - 1) {
        atBodyRead.resolve(true)
        await writer
      }
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const start = performance.now()
    const page = await publisher.history(SESSION, earlier)
    const elapsed = performance.now() - start
    expect(overlapped).toBe(true)
    expect(page?.frames).toMatchObject([
      {
        kind: "message",
        message: { id: "u:first", parts: [text("older turn, before the native tail")] },
      },
    ])
    expect(elapsed).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
    atBodyRead.resolve(false)
    await writer
  }
}, 120_000)

// A Send written between turns is a user row; one written while a turn ran is a queued_command
// attachment, its words in its prompt and in the reminder that wraps them. Each comes with the
// time Claude Code wrote it, which the router weighs against Dispatch's time of the message.
test("a session's person words are its user rows' text and each input taken mid-turn, with each row's time", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const wrapped = [
    "<system-reminder>",
    "The user sent a new message while you were working:",
    "wrapped words",
    "",
    "This is how Claude Code surfaces messages the user sends mid-turn, within the running turn.",
    "</system-reminder>",
  ].join("\n")
  const rows = [
    user("u1", null, "between turns"),
    native("u2", "u1", {
      message: { content: [text("with a picture"), { source: {}, type: "image" }], role: "user" },
      type: "user",
    }),
    assistant("a1", "u2", "msg_1", 0, text("an answer")),
    native("q1", "a1", {
      attachment: { prompt: [text("mid-turn words")], source_uuid: "line", type: "queued_command" },
      rendered: [{ content: [text(wrapped)] }],
      type: "attachment",
    }),
    { ...user("u3", "q1", "undated"), timestamp: undefined },
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    rows.map((row) => `${JSON.stringify(row)}\n`).join(""),
  )

  expect(await transcript.readClaudeNativeSendTexts(configDir, SESSION)).toEqual([
    { at: AT, text: "between turns" },
    { at: AT, text: "with a picture" },
    { at: AT, text: "mid-turn words" },
    { at: AT, text: "wrapped words" },
    { at: undefined, text: "undated" },
  ])
  await expect(
    transcript.readClaudeNativeSendTexts(configDir, "0c3b6f6e-0000-4000-8000-000000000002"),
  ).rejects.toThrow("could not be found")
})

/** A transcript of one user row, "before the append", for a read of the person's words. */
async function oneRowTranscript() {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  const path = join(project, `${SESSION}.jsonl`)
  await mkdir(project, { recursive: true })
  await writeFile(path, `${JSON.stringify(user("u1", null, "before the append"))}\n`)
  return { configDir, path }
}

const appendedWords = `${JSON.stringify(user("u2", "u1", "the appended row"))}\n`

// Claude Code appends its rows while the plugin reads a Send's words. A stat inside an append
// finds the file's times moved at the size the pass began with, which the pass cannot tell from a
// rewrite in place; the read indexes the file once more, and that pass finds the append done.
test("a read of the person's words whose end check lands inside an append reads the transcript once more and answers the appended row too", async () => {
  const { configDir, path } = await oneRowTranscript()
  const realStat = fs.stat
  let stats = 0
  const spy = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    if (args[0] === path) {
      stats += 1
      // The first pass's end check stats the file as the append starts, and again once it is done.
      if (stats === 1) moveTimes(path)
      if (stats === 2) appendFileSync(path, appendedWords)
    }
    return realStat(...args)
  }) as typeof fs.stat)
  try {
    expect(await transcript.readClaudeNativeSendTexts(configDir, SESSION)).toEqual([
      { at: AT, text: "before the append" },
      { at: AT, text: "the appended row" },
    ])
  } finally {
    spy.mockRestore()
  }
})

// A file whose times move without growth at each pass's end check may be rewritten in place, which
// no look clears: the read fails after its one re-read, and never looks a third time.
test("a read of the person's words whose transcript keeps changing in place fails after one re-read", async () => {
  const { configDir, path } = await oneRowTranscript()
  const realStat = fs.stat
  const realOpen = fs.open
  let stats = 0
  let opens = 0
  const stated = spyOn(fs, "stat").mockImplementation((async (
    ...args: Parameters<typeof realStat>
  ) => {
    // Each pass's end check stats the file twice, and finds its times moved at the first.
    if (args[0] === path && ++stats % 2 === 1) moveTimes(path)
    return realStat(...args)
  }) as typeof fs.stat)
  const opened = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (args[0] === path) opens += 1
    return realOpen(...args)
  })
  try {
    await expect(transcript.readClaudeNativeSendTexts(configDir, SESSION)).rejects.toThrow(
      "the transcript's times moved during indexing while its size did not grow",
    )
    expect(opens).toBe(2)
  } finally {
    stated.mockRestore()
    opened.mockRestore()
  }
})

// The one rule the transcript follower and the reader both place a row by, given the chain's last
// whole place and last slot, the place the row's identity keeps, whether the row takes a place of
// its own, and its time.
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
] as const)("%s", (_label, chain, kept, takesPlace, time, expected) => {
  expect(timelineStep(chain, kept, takesPlace, time)).toEqual(expected)
})
