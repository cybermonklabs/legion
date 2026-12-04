import { expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { setImmediate as nextTurn } from "node:timers/promises"
import { AgentStreamPublisher } from "@legion/pi-shared/agent-stream"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { CLAUDE_THINKING_HIDDEN, createClaudeAgentStream } from "./agent-stream-claude"
import { createClaudeTranscript } from "./claude-transcript"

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
