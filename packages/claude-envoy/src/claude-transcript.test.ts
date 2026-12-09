import { expect, spyOn, test } from "bun:test"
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
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { ISSUE_MESSAGE_TOPIC, issueMessageFrame, personSendFrame } from "../tests/dispatch-frames"
import {
  CLAUDE_THINKING_HIDDEN,
  type ClaudeAgentStreamDeps,
  createClaudeAgentStream,
} from "./agent-stream-claude"
import { createClaudeTranscript, pruneClaudeTranscriptAnnotations } from "./claude-transcript"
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

/** The messages `frames` draw, without `order`: a publisher with no `nextOrder`, as here, gives a
 *  live message its own sequence number and a message read from the transcript the read's index
 *  (the runner places both on one counter). */
function messagesOf(frames: readonly AgentStreamFrame[]) {
  return frames.flatMap((frame) => {
    if (frame.kind !== "message") return []
    const { order: _order, ...message } = frame.message
    return [message]
  })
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

// A read gives each row the place the transcript follower gives it live: its own time, or a
// millisecond after the row before it, whether that row shows or not. A row the live view drew at
// that place, which its identity says (`placed`), is read at it; a row an older live view drew at
// its own time is read at that time.
test("a read places rows stamped in one millisecond a millisecond apart, as the live view drew them", async () => {
  const configDir = temp()
  const projects = join(configDir, "projects")
  const project = join(projects, "-workspace")
  await mkdir(project, { recursive: true })
  const context = (uuid: string, parentUuid: string) =>
    native(uuid, parentUuid, {
      attachment: { type: "date" },
      rendered: [{ content: `The date context of ${uuid}.` }],
      renderedRole: "system",
      type: "attachment",
    })
  const rows = [
    user("first", null, "The first prompt."),
    context("context-1", "first"),
    context("context-2", "context-1"),
    user("placed", "context-2", "A prompt the live view drew at its place."),
    context("context-3", "placed"),
    user("drawn", "context-3", "A prompt an older live view drew at its own time."),
  ]
  await writeFile(
    join(project, `${SESSION}.jsonl`),
    `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`,
  )
  const identities = [
    { at: AT, placed: true, uuid: "placed", visible: true },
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
    "e:context-3": AT + 4,
    "u:drawn": AT + 40,
    "u:first": AT,
    "u:placed": AT + 3,
  })
})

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

  await writeFile(identities, `${JSON.stringify({ at: AT + 17, uuid: "plugin", visible: true })}\n`)
  expect(Array.from((await source.read())?.messages ?? [])).toMatchObject([
    { tag: "first" },
    { tag: "large" },
    { tag: "plugin", timestamp: AT + 17 },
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
    source.noteRow({ at: AT + 42, uuid: "first", visible: true })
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
    expect(Array.from(firstRead?.messages ?? [])).toMatchObject([
      { tag: "first", timestamp: AT + 42 },
    ])
    await stored.promise
    const resumed = await createClaudeTranscript(options).read()
    expect(Array.from(resumed?.messages ?? [])).toMatchObject([
      { tag: "first", timestamp: AT + 42 },
    ])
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
    warn: () => undefined,
    ...(isPane ? { inbox: async () => "taken" as const } : {}),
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
    ["u:idle-card", TAKEN.messageId, [text(TAKEN.body)]],
    ["u:turn-card", TAKEN_IN_TURN.messageId, [text(TAKEN_IN_TURN.body)]],
    ["e:issue-card", undefined, [text("Envoy message from dispatch:"), text(issue)]],
  ])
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
    ["u:pane-card", TAKEN.messageId, [text(TAKEN.body)]],
    ["e:pane-issue", undefined, [text("Envoy message from dispatch:"), text(issueCard())]],
    ["u:pane-copy", undefined, sent],
  ])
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
    ["u:idle-card", TAKEN.messageId, [text(TAKEN.body)]],
    ["u:turn-card", TAKEN_IN_TURN.messageId, [text(TAKEN_IN_TURN.body)]],
    ["e:issue-card", undefined, [text("Envoy message from dispatch:"), text(issue)]],
  ])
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
    ["u:pane-card", TAKEN.messageId, [text(TAKEN.body)]],
    ["e:pane-issue", undefined, [text("Envoy message from dispatch:"), text(issueCard())]],
    ["u:pane-copy", undefined, sent],
  ])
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
  ["notes of where it put two pictures' bytes", [BARE_PATH_NOTE, SIZED_PATH_NOTE], undefined],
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
