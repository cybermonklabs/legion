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
  toolCalls,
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
// read nor after, and a later update says what it changed without the refused change.
test("a refused to-do update's result draws no list before or after its row is read, and a later update leaves the refused change out", () => {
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
    expect(refused()).toBeUndefined()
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
  } finally {
    records.stop()
  }
})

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
