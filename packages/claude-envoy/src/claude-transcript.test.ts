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
} from "@legion/contracts"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { CLAUDE_THINKING_HIDDEN, createClaudeAgentStream } from "./agent-stream-claude"
import * as transcript from "./claude-transcript"
import {
  createClaudeTranscript,
  pruneClaudeTranscriptAnnotations,
  TRANSCRIPT_READ_FAILED,
  type TranscriptClock,
} from "./claude-transcript"

const { appendFile, mkdir, writeFile } = fs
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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

// A Send folded into a running turn is a queued_command attachment whose shown words Claude Code
// renders into the row. The Legion bridge writes such a row back after a lost write with the fold's
// own content as its prompt and no rendered entry, labelled as Legion's. The view shows the
// person's words once, after reload and in history.
test("a fold the Legion bridge wrote back shows its words once, after reload and in history", async () => {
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
        prompt: [text("words typed mid-turn")],
        source_uuid: "line",
        type: "queued_command",
      },
      legion: { parent: "observed", repair: "lost_row", row: "fold" },
      type: "attachment",
    }),
    assistant("after", "fold", "msg_2", 0, text("the next step")),
  ]
  await writeFile(path, `${rows.map((row) => JSON.stringify(row)).join("\n")}\n`)
  const people = (frames: readonly AgentStreamFrame[]) =>
    frames.flatMap((frame) =>
      frame.kind === "message" && frame.message.role === "user" ? [frame.message] : [],
    )
  const shown = people((await restoredView(configDir)).replay(SESSION).frames)
  expect(shown.map(({ id, parts }) => ({ id, parts }))).toEqual([
    { id: "u:question", parts: [text("the question")] },
    { id: "u:fold", parts: [text("words typed mid-turn")] },
  ])
  expect(people((await restoredView(configDir)).replay(SESSION).frames)).toEqual(shown)

  let parent = "after"
  const later = Array.from({ length: AGENT_STREAM_LIMITS.historyMessages + 1 }, (_, index) => {
    const row = user(`later-${index}`, parent, `later ${index}`)
    parent = row.uuid
    return JSON.stringify(row)
  })
  await appendFile(path, `${later.join("\n")}\n`)
  const reloaded = await restoredView(configDir)
  const tail = reloaded.replay(SESSION)
  expect(people(tail.frames).some(({ id }) => id === "u:fold")).toBe(false)
  if (typeof tail.earlier !== "string") throw new Error("Expected a cursor to earlier turns")
  const page = await reloaded.history(SESSION, tail.earlier)
  const fold = shown.filter(({ id }) => id === "u:fold")
  expect(people(page?.frames ?? []).filter(({ id }) => id === "u:fold")).toEqual(fold)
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
    `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing and stayed changed past the read's 1500 ms wait`,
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
  expect(warnings[0]).toStartWith(
    `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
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
  expect(warnings[0]).toStartWith(
    `${TRANSCRIPT_READ_FAILED} — the transcript changed during indexing`,
  )
  const next = await source.read()
  if (next === undefined) throw new Error("Expected the truncated transcript")
  expect([...next.messages]).toEqual([])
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
  await writeFile(identities, `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect([...read.messages]).toMatchObject([{ tag: "u1", timestamp: AT + 42 }, { tag: "u2" }])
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
  await writeFile(identities, `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect([...read.messages]).toMatchObject([{ tag: "u1", timestamp: AT + 42 }, { tag: "u2" }])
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
  const identity = `${JSON.stringify({ at: AT + 42, uuid: "u1", visible: true })}\n`
  await writeFile(identities, identity)
  const read = await source.read()
  if (read === undefined) throw new Error("Expected the native transcript")
  expect([...read.messages]).toMatchObject([{ tag: "u1", timestamp: AT + 42 }, { tag: "u2" }])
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
    expect(warnings[0]).toStartWith(
      `${TRANSCRIPT_READ_FAILED} — the row-identity index changed during indexing`,
    )
    expect(time.elapsed()).toBeGreaterThanOrEqual(transcript.CHANGE_WAIT_MS)
    expect(time.elapsed()).toBeLessThan(AGENT_STREAM_REPLAY_TIMEOUT_MS)
  } finally {
    opens.mockRestore()
  }
})

// One wait covers a read's two index refreshes. A transcript that changes for a second on the
// reader's clock before it settles leaves the row-identity index the rest of that wait, not a
// fresh one, so a read whose index then keeps changing is refused at the read's bound, inside the
// 2 s a replay waits (AGENT_STREAM_REPLAY_TIMEOUT_MS).
test("a read whose transcript changes for a second before it settles and whose row-identity index then keeps changing is refused at the read's one bound, inside the replay's deadline", async () => {
  const time = steppedClock()
  let changing = true
  let passes = 0
  // A hundred of the reader's 10 ms pauses: a second on its clock.
  time.afterPauses(100, () => {
    changing = false
  })
  const { configDir, source, warnings } = await twoRowTranscript((path) => {
    passes += 1
    if (changing) moveTimes(path)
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
      moveTimes(identities)
      return read(buffer, offset, length, position)
    }) as typeof opened.read
    return opened
  })
  try {
    const read = await source.read()
    expect(read).toBeUndefined()
    // A hundred passes found the transcript changing, and the next found it settled.
    expect(passes).toBe(101)
    expect(warnings).toEqual([
      `${TRANSCRIPT_READ_FAILED} — the row-identity index changed during indexing and stayed changed past the read's ${transcript.CHANGE_WAIT_MS} ms wait`,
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
  const stream = createClaudeAgentStream({ isPane: false, now: () => AT, publisher })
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
