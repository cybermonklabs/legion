/**
 * What a Claude Code session's task tools and `TodoWrite` add to its live view: the to-do list a
 * result draws and what it changed, read from the session's own rows, with the mod's report of a
 * result drawn before the follower read its row, and the list a taken-up session pins.
 */
import { expect, jest, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import { AGENT_STREAM_PROTOCOL, type AgentStreamFrame } from "@legion/contracts"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModEvent } from "../hooks/mod-protocol"
import { AGENT_STREAM_HELD_ROW_MS } from "../src/claude-placement"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import { claudeToolDescriber } from "../src/claude-tool-kinds"
import {
  chainRow,
  jsonl,
  PROJECT,
  type Row,
  replayNaming,
  toolCalls,
  toolResults,
} from "./agent-stream-claude-records-harness"
import { running, SESSION, watchRequest } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-todo-")

/** The rows of the session's call `id` of the task tool `name` with `input`, and of its result,
 *  whose record is `record`, at `offset` and after it. */
function taskRows(id: string, name: string, input: Row, record: Row, offset: number): Row[] {
  return [
    chainRow(`call-${id}`, null, offset, {
      message: {
        content: [{ id, input, name, type: "tool_use" }],
        id: `msg_${id}`,
        role: "assistant",
      },
      type: "assistant",
    }),
    chainRow(`result-${id}`, `call-${id}`, offset + 10, {
      message: {
        content: [{ content: "Done.", tool_use_id: id, type: "tool_result" }],
        role: "user",
      },
      toolUseResult: record,
      type: "user",
    }),
  ]
}

/** The session's records with no publisher behind them, caught up, and the table of kinds over
 *  them: `fed` hands them a row, and `drawn` draws the call `id` of the task tool `name` with
 *  `input` as the step's snapshot does, then gives the view of its result each time it is drawn. */
function drawnTaskCalls() {
  const records = new ClaudeSessionRecords({
    configDir: temp(),
    framesSubject: () => "frames",
    publisher: {
      adapterPage: (sessionID, messages) => ({
        page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
        start: messages.length,
      }),
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: () => {},
      reviseEvent: () => {},
      setPlan: () => {},
      setSubagents: () => [],
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const describer = claudeToolDescriber({
    callStartedAt: () => undefined,
    planView: (toolCallId, call) => records.planView(toolCallId, call),
    result: (_toolCallId, own) => own,
    resultEndedAt: () => undefined,
    resultView: () => undefined,
    startedChild: () => undefined,
  })
  records.caughtUp()
  return {
    drawn: (id: string, name: string, input: Row) => {
      describer.call({ arguments: input, id, name, part: undefined }, undefined, false, false)
      return () =>
        describer.result(
          { isError: false, timestamp: 1_000, toolCallId: id, toolName: name },
          undefined,
        )?.view
    },
    fed: (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 }),
    records,
  }
}

// The mod reports a result as Claude Code handles it, and the follower can read its row only
// later. A task tool's result drawn in between draws no list, since only its row records whether
// Claude Code refused it, and says what it changed once that row is read; a `TodoWrite`'s, whose
// call is the whole new list, says it from its call.
test("a task tool's result drawn before the records read its row draws no list until its row is read, and a TodoWrite's draws its call's list", () => {
  const { drawn, fed, records } = drawnTaskCalls()
  try {
    const create = { activeForm: "Reading the notes", subject: "Read the notes" }
    const created = drawn("toolu_create", "TaskCreate", create)
    expect(created()).toBeUndefined()
    for (const row of taskRows("toolu_create", "TaskCreate", create, { task: { id: "1" } }, 0)) {
      fed(row)
    }
    expect(created()).toMatchObject({
      changes: [{ content: "Read the notes", to: "pending" }],
      kind: "plan",
    })
    const update = { status: "in_progress", taskId: "1" }
    const updated = drawn("toolu_update", "TaskUpdate", update)
    expect(updated()).toBeUndefined()
    for (const row of taskRows("toolu_update", "TaskUpdate", update, { success: true }, 500)) {
      fed(row)
    }
    expect(updated()).toMatchObject({
      changes: [{ content: "Read the notes", from: "pending", to: "in_progress" }],
      kind: "plan",
    })
    const todos = [
      { activeForm: "Writing the summary", content: "Write the summary", status: "in_progress" },
    ]
    const written = drawn("toolu_write", "TodoWrite", { todos })
    expect(written()).toMatchObject({
      kind: "plan",
      plan: { entries: [{ content: "Write the summary", status: "in_progress" }] },
    })
  } finally {
    records.stop()
  }
})

// Claude Code records an update it refused as `success: false`, with no `is_error`, which the
// mod's report of the result does not carry: the update's result draws no list before its row is
// read, and once its row is read it draws the list as it stood, with no change, as a read of the
// list does; a later update says what it changed without the refused change.
test("a refused to-do update's result draws no list before its row is read, the list as it stood with no change after, and a later update leaves the refused change out", () => {
  const { drawn, fed, records } = drawnTaskCalls()
  try {
    const create = { activeForm: "Reading the notes", subject: "Read the notes" }
    for (const row of taskRows("toolu_create", "TaskCreate", create, { task: { id: "1" } }, 0)) {
      fed(row)
    }
    const refusal = { status: "completed", taskId: "1" }
    const refused = drawn("toolu_refused", "TaskUpdate", refusal)
    expect(refused()).toBeUndefined()
    const record = { success: false, taskId: "1", updatedFields: [] }
    for (const row of taskRows("toolu_refused", "TaskUpdate", refusal, record, 500)) fed(row)
    const pending = { activeForm: "Reading the notes", content: "Read the notes", id: "1" }
    expect(refused()).toEqual({
      kind: "plan",
      plan: { entries: [{ ...pending, status: "pending" }] },
    })
    const update = { status: "in_progress", taskId: "1" }
    const later = drawn("toolu_later", "TaskUpdate", update)
    expect(later()).toBeUndefined()
    for (const row of taskRows("toolu_later", "TaskUpdate", update, { success: true }, 1_000)) {
      fed(row)
    }
    expect(later()).toMatchObject({
      changes: [{ content: "Read the notes", from: "pending", to: "in_progress" }],
      kind: "plan",
    })
    expect(refused()).toEqual({
      kind: "plan",
      plan: { entries: [{ ...pending, status: "pending" }] },
    })
  } finally {
    records.stop()
  }
})

// A read of the list where the records hold no task change before it, as the session's first task
// call, draws the empty list with no change, before its row is read and after: never the call's
// status where change words go.
test.each([
  ["TaskList", {}, { tasks: [] }],
  ["TaskGet", { taskId: "1" }, { task: null }],
] as const)(
  "a %s before any task change draws the empty list with no change, before and after its row is read",
  (name, input, record) => {
    const { drawn, fed, records } = drawnTaskCalls()
    try {
      const read = drawn("toolu_read", name, input)
      expect(read()).toEqual({ kind: "plan", plan: { entries: [] } })
      for (const row of taskRows("toolu_read", name, input, record, 0)) fed(row)
      expect(read()).toEqual({ kind: "plan", plan: { entries: [] } })
    } finally {
      records.stop()
    }
  },
)

/** A step of the turn `turn` whose one part is the call `id` of the tool `name` with `args`, as the
 *  mod reports it once the step is done. */
function callStep(
  index: number,
  id: string,
  name: string,
  args: Row,
  at: number,
): Extract<ModEvent, { kind: "step" }> {
  return {
    at,
    done: true,
    index,
    kind: "step",
    model: "claude-sonnet-5",
    parts: [{ args: JSON.stringify(args), id, name, type: "tool-call" }],
    turnId: "turn",
  }
}

/** The row of the result `words` of the call `id` of the tool `tool`, as the mod reports it. */
function resultReport(
  id: string,
  tool: string,
  words: string,
  at: number,
): Extract<ModEvent, { kind: "append" }> {
  return {
    at,
    door: "tool-result",
    kind: "append",
    message: {
      content: [{ content: words, tool_use_id: id, type: "tool_result" }],
      role: "user",
      type: "user",
    },
    origin: { kind: "tool", tool },
    uuid: `result-${id}`,
  }
}

/** The view of each frame of `frames` that drew the result of the call `id`, in the order they
 *  went out. */
function resultViews(frames: readonly AgentStreamFrame[], id: string): unknown[] {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === id ? [frame.result.view] : [],
  )
}

// Live, the follower can read a row later than a reported row waits for its place
// (`AGENT_STREAM_HELD_ROW_MS`), and the result then goes out first. Only a task tool's row records
// whether Claude Code applied the update, so its first frame draws no list and the row shows its
// call's status; once the follower reads the rows, each result goes out again saying what it
// changed.
test("live, a task tool's result the follower has not read the row of draws no list in its first frame, and says what it changed once the row is read", async () => {
  const configDir = temp()
  const transcript = join(configDir, "projects", PROJECT, `${SESSION}.jsonl`)
  await mkdir(dirname(transcript), { recursive: true })
  const prompt = chainRow("prompt", null, 0, {
    message: { content: "Keep a list.", role: "user" },
    promptSource: "sdk",
    type: "user",
  })
  await writeFile(transcript, jsonl([prompt]))
  const live = running(undefined, SESSION, {
    heldRowMs: AGENT_STREAM_HELD_ROW_MS,
    transcript: { configDir, sessionId: SESSION },
  })
  const at = Date.parse(String(prompt["timestamp"]))
  const create = { activeForm: "Reading the notes", subject: "Read the notes" }
  const update = { status: "in_progress", taskId: "1" }
  const created = { activeForm: "Reading the notes", content: "Read the notes", id: "1" }
  try {
    await live.control(SESSION, watchRequest)
    await waitFor(
      async () => live.frames(SESSION).some((frame) => frame.kind === "subagents"),
      "the transcript read through",
    )
    jest.useFakeTimers()
    try {
      live.mod.push(
        callStep(0, "toolu_create", "TaskCreate", create, at + 1_000),
        resultReport(
          "toolu_create",
          "TaskCreate",
          "Task #1 created successfully: Read the notes",
          at + 1_100,
        ),
      )
      await turnsUntil("the create's call", () =>
        toolCalls(live.frames(SESSION)).has("toolu_create"),
      )
      jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
      await turnsUntil(
        "the create's result",
        () => resultViews(live.frames(SESSION), "toolu_create").length > 0,
      )
      live.mod.push(
        callStep(1, "toolu_update", "TaskUpdate", update, at + 2_000),
        resultReport("toolu_update", "TaskUpdate", "Updated task #1 status", at + 2_100),
      )
      await turnsUntil("the update's call", () =>
        toolCalls(live.frames(SESSION)).has("toolu_update"),
      )
      jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
      await turnsUntil(
        "the update's result",
        () => resultViews(live.frames(SESSION), "toolu_update").length > 0,
      )
    } finally {
      jest.useRealTimers()
    }
    expect(resultViews(live.frames(SESSION), "toolu_create")).toEqual([undefined])
    expect(resultViews(live.frames(SESSION), "toolu_update")).toEqual([undefined])
    await appendFile(
      transcript,
      jsonl([
        ...taskRows("toolu_create", "TaskCreate", create, { task: { id: "1" } }, 1_000),
        ...taskRows("toolu_update", "TaskUpdate", update, { success: true }, 2_000),
      ]),
    )
    await waitFor(
      async () => resultViews(live.frames(SESSION), "toolu_update").at(-1) !== undefined,
      "the update's result drawn again once its row is read",
    )
    expect(resultViews(live.frames(SESSION), "toolu_update").at(-1)).toEqual({
      changes: [{ content: "Read the notes", from: "pending", to: "in_progress" }],
      kind: "plan",
      plan: { entries: [{ ...created, status: "in_progress" }] },
    })
    expect(resultViews(live.frames(SESSION), "toolu_create").at(-1)).toEqual({
      changes: [{ content: "Read the notes", to: "pending" }],
      kind: "plan",
      plan: { entries: [{ ...created, status: "pending" }] },
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** A call of a Claude Code 2.1.311 session's task tool and its result, as the tester's recorded
 *  session holds them (trimmed): the call `id` of `name` with `input`, at `offset`, and its result
 *  row of the words `words` and the record `record`, 10 ms later. */
interface RecordedCall {
  readonly id: string
  readonly name: string
  readonly input: Row
  readonly record: Row
  readonly words: string
  readonly offset: number
}

/** The transcript rows of `calls`, as Claude Code 2.1.311 writes them, each call's row after the
 *  row before it, the first after the row `parent`: a reload reads the chain back from its last
 *  row. */
function recordedRows(calls: readonly RecordedCall[], parent: string): Row[] {
  let before = parent
  return calls.flatMap(({ id, input, name, offset, record, words }) => {
    const rows = [
      chainRow(`call-${id}`, before, offset, {
        message: {
          content: [{ caller: { type: "direct" }, id, input, name, type: "tool_use" }],
          id: `msg_${id}`,
          model: "claude-haiku-4-5",
          role: "assistant",
          type: "message",
        },
        type: "assistant",
      }),
      chainRow(`result-${id}`, `call-${id}`, offset + 10, {
        message: {
          content: [{ content: words, tool_use_id: id, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: record,
        type: "user",
      }),
    ]
    before = `result-${id}`
    return rows
  })
}

/** A task done earlier in the turn, then the two creates the tester's session made before its
 *  `TaskList` (`toolu_01Fwo1LeRJ5FfSxVzBUfyqtA`), each with its recorded input and record. */
const BEFORE_READ: readonly RecordedCall[] = [
  {
    id: "toolu_notes",
    input: { description: "Read the notes", subject: "Read the notes" },
    name: "TaskCreate",
    offset: 1_000,
    record: { task: { id: "1", subject: "Read the notes" } },
    words: "Task #1 created successfully: Read the notes",
  },
  {
    id: "toolu_notes_done",
    input: { status: "completed", taskId: "1" },
    name: "TaskUpdate",
    offset: 2_000,
    record: {
      statusChange: { from: "pending", to: "completed" },
      success: true,
      taskId: "1",
      updatedFields: ["status"],
    },
    words: "Updated task #1 status",
  },
  {
    id: "toolu_alpha",
    input: { description: "Alpha check", subject: "Alpha check" },
    name: "TaskCreate",
    offset: 3_000,
    record: { task: { id: "2", subject: "Alpha check" } },
    words: "Task #2 created successfully: Alpha check",
  },
  {
    id: "toolu_beta",
    input: { description: "Beta check", subject: "Beta check" },
    name: "TaskCreate",
    offset: 3_300,
    record: { task: { id: "3", subject: "Beta check" } },
    words: "Task #3 created successfully: Beta check",
  },
]

/** A `TaskList`, whose record lists the store's tasks, and a `TaskGet`, whose record is the one
 *  task it names (Claude Code 2.1.311's `TaskGet`: `{task: {id, subject, description, status,
 *  blocks, blockedBy}}`, its words `Task #<id>: <subject>`, `Status:` and `Description:`). */
const READS: readonly (readonly [string, RecordedCall])[] = [
  [
    "TaskList",
    {
      id: "toolu_list",
      input: {},
      name: "TaskList",
      offset: 4_000,
      record: {
        tasks: [
          { blockedBy: [], id: "1", status: "completed", subject: "Read the notes" },
          { blockedBy: [], id: "2", status: "pending", subject: "Alpha check" },
          { blockedBy: [], id: "3", status: "pending", subject: "Beta check" },
        ],
      },
      words: "#1 [completed] Read the notes\n#2 [pending] Alpha check\n#3 [pending] Beta check",
    },
  ],
  [
    "TaskGet",
    {
      id: "toolu_get",
      input: { taskId: "3" },
      name: "TaskGet",
      offset: 4_000,
      record: {
        task: {
          blockedBy: [],
          blocks: [],
          description: "Beta check",
          id: "3",
          status: "pending",
          subject: "Beta check",
        },
      },
      words: "Task #3: Beta check\nStatus: pending\nDescription: Beta check",
    },
  ],
]

/** The list every call of `BEFORE_READ` makes, as a read after them draws it. */
const READ_VIEW = {
  kind: "plan",
  plan: {
    entries: [
      { content: "Read the notes", id: "1", status: "completed" },
      { content: "Alpha check", id: "2", status: "pending" },
      { content: "Beta check", id: "3", status: "pending" },
    ],
  },
}

/** A create the session makes after its read, which the list the read drew does not hold. */
const AFTER_READ: RecordedCall = {
  id: "toolu_gamma",
  input: { description: "Gamma check", subject: "Gamma check" },
  name: "TaskCreate",
  offset: 5_000,
  record: { task: { id: "4", subject: "Gamma check" } },
  words: "Task #4 created successfully: Gamma check",
}

// A `TaskList` or `TaskGet` reads the list and changes nothing: its result draws the list as it
// stood when the call read it, from the session's own task records, with no change, live, also
// where the mod's report of the result goes out before the follower reads its row, and after a
// reload, where a create read after it is no part of that list.
test.each(READS)(
  "a %s after two creates draws the list as it read it with no change, live and after a reload",
  async (_name, read) => {
    const configDir = temp()
    const transcript = join(configDir, "projects", PROJECT, `${SESSION}.jsonl`)
    await mkdir(dirname(transcript), { recursive: true })
    const prompt = chainRow("prompt", null, 0, {
      message: { content: "Create two tasks, then list them.", role: "user" },
      promptSource: "sdk",
      type: "user",
    })
    await writeFile(transcript, jsonl([prompt]))
    const options = {
      heldRowMs: AGENT_STREAM_HELD_ROW_MS,
      transcript: { configDir, sessionId: SESSION },
    }
    const at = Date.parse(String(prompt["timestamp"]))
    const reported = (call: RecordedCall, index: number): ModEvent[] => [
      callStep(index, call.id, call.name, call.input, at + call.offset),
      resultReport(call.id, call.name, call.words, at + call.offset + 10),
    ]
    const live = running(undefined, SESSION, options)
    try {
      await live.control(SESSION, watchRequest)
      await waitFor(
        async () => live.frames(SESSION).some((frame) => frame.kind === "subagents"),
        "the transcript read through",
      )
      live.mod.push(...BEFORE_READ.flatMap(reported))
      await appendFile(transcript, jsonl(recordedRows(BEFORE_READ, "prompt")))
      await waitFor(
        async () => resultViews(live.frames(SESSION), "toolu_beta").at(-1) !== undefined,
        "the creates' rows read",
      )
      jest.useFakeTimers()
      try {
        live.mod.push(...reported(read, BEFORE_READ.length))
        await turnsUntil("the read's call", () => toolCalls(live.frames(SESSION)).has(read.id))
        jest.advanceTimersByTime(AGENT_STREAM_HELD_ROW_MS)
        await turnsUntil(
          "the read's result",
          () => resultViews(live.frames(SESSION), read.id).length > 0,
        )
      } finally {
        jest.useRealTimers()
      }
      expect(resultViews(live.frames(SESSION), read.id)).toEqual([READ_VIEW])
      await appendFile(transcript, jsonl(recordedRows([read, AFTER_READ], "result-toolu_beta")))
      await waitFor(
        async () => resultViews(live.frames(SESSION), read.id).length > 1,
        "the read's result drawn again once its row is read",
      )
      expect(resultViews(live.frames(SESSION), read.id)).toEqual(
        resultViews(live.frames(SESSION), read.id).map(() => READ_VIEW),
      )
    } finally {
      live.runner.stop()
      live.mod.close()
    }

    const reloaded = running(undefined, SESSION, options)
    try {
      await reloaded.control(SESSION, watchRequest)
      let attempt = 0
      let view: unknown
      let shown = ""
      await waitFor(
        async () => {
          const replay = await replayNaming(reloaded, `_INBOX.reloaded-${attempt++}`, SESSION)
          shown = JSON.stringify(
            replay.frames.flatMap((frame) =>
              frame.kind === "tool-result" ? [[frame.result.toolCallId, frame.result.view]] : [],
            ),
          )
          view = toolResults(replay.frames).get(read.id)?.view
          return view !== undefined
        },
        "the read's result after a reload",
        () => shown,
      )
      expect(view).toEqual(READ_VIEW)
    } finally {
      reloaded.runner.stop()
      reloaded.mod.close()
    }
  },
)

// A taken-up session pins Claude Code's task store, which can differ from the fold of the
// transcript's updates; a turn's start pins that same list again, never the fold's, so an open
// stored list stays where the fold reads done.
test("a taken-up session's next turn keeps the open list its task store pinned, though the transcript's updates fold to a done one", async () => {
  const configDir = temp()
  const store = join(configDir, "tasks", SESSION)
  await mkdir(store, { recursive: true })
  for (const [id, status] of [
    ["1", "completed"],
    ["2", "pending"],
  ] as const) {
    await writeFile(
      join(store, `${id}.json`),
      JSON.stringify({ id, status, subject: `Task ${id}` }),
    )
  }
  const plans: unknown[] = []
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    publisher: {
      adapterPage: (sessionID, messages) => ({
        page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
        start: messages.length,
      }),
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: () => {},
      reviseEvent: () => {},
      setPlan: (_subject, plan) => void plans.push(plan),
      setSubagents: () => [],
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
  try {
    const create = { subject: "Task 1" }
    for (const row of [
      ...taskRows("toolu_create", "TaskCreate", create, { task: { id: "1" } }, 0),
      ...taskRows("toolu_done", "TaskUpdate", { status: "completed", taskId: "1" }, {}, 100),
    ]) {
      fed(row)
    }
    records.caughtUp()
    const open = {
      entries: [
        { content: "Task 1", id: "1", status: "completed" },
        { content: "Task 2", id: "2", status: "pending" },
      ],
    }
    const pinned = () => plans.at(-1) as { readonly entries?: readonly unknown[] } | undefined
    await waitFor(async () => pinned()?.entries?.length === 2, "the store's list pinned")
    expect(plans.at(-1)).toEqual(open)
    fed(
      chainRow("next", null, 10_000, {
        message: { content: "Go on.", role: "user" },
        promptSource: "sdk",
        type: "user",
      }),
    )
    await Promise.resolve()
    expect(plans.at(-1)).toEqual(open)
  } finally {
    records.stop()
  }
})

// A list leaves the frame at a turn's start only once every entry is done: one with an open entry
// that an earlier turn updated stays, as a session taken up after that turn began pins it.
test("a taken-up session pins a list with an open entry that a turn before the newest one updated", async () => {
  const plans: unknown[] = []
  const records = new ClaudeSessionRecords({
    configDir: temp(),
    framesSubject: () => "frames",
    publisher: {
      adapterPage: (sessionID, messages) => ({
        page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
        start: messages.length,
      }),
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: () => {},
      reviseEvent: () => {},
      setPlan: (_subject, plan) => void plans.push(plan),
      setSubagents: () => [],
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
  try {
    for (const row of [
      ...taskRows("toolu_open", "TaskCreate", { subject: "Task 1" }, { task: { id: "1" } }, 0),
      chainRow("next", null, 10_000, {
        message: { content: "Go on.", role: "user" },
        promptSource: "sdk",
        type: "user",
      }),
    ]) {
      fed(row)
    }
    records.caughtUp()
    await waitFor(async () => plans.length > 0, "the pinned list")
    expect(plans.at(-1)).toEqual({ entries: [{ content: "Task 1", id: "1", status: "pending" }] })
  } finally {
    records.stop()
  }
})
