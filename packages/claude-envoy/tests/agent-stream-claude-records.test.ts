/**
 * What a Claude Code session's own records add to its live view: each call's kind, title and
 * views, the one to-do list its task tools and its subagents' keep, its subagents, a subagent's own
 * transcript and the bytes of an image. Driven through the stream's runner over a real Claude Code
 * 2.1.310 session (`./fixtures/claude-2.1.310-tasks`, recorded in the session that step 1 of the
 * live view's design read): the session keeps three tasks, starts one subagent that runs `date`,
 * creates a fourth task and closes it, and closes its own three. The fixture keeps the rows of the
 * session's chain and the subagent's, each attachment row cut to its type, which is all it needs
 * there, Claude Code's task store and the subagent's meta file.
 */
import { expect, test } from "bun:test"
import { appendFile, cp, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamPart,
  type AgentStreamPlan,
  type AgentStreamPlanEntry,
  type AgentStreamReplay,
  type AgentStreamSubagent,
  type AgentStreamToolResult,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModContentBlock } from "../hooks/mod-protocol"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import {
  historyRequest,
  type Running,
  running,
  SESSION,
  watchRequest,
} from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-records-")

const RECORDED = join(import.meta.dir, "fixtures", "claude-2.1.310-tasks")
const SESSION_ID = "96eb6822-2a5b-4053-9de8-a8d5b7fae8e6"
const PROJECT = "-work-project"
const AGENT = "a03c15fd2674e562b"
const AGENT_CALL = "toolu_018T7avdkCf24MAtJMKthx41"
const TOOL_SEARCH = "toolu_01Jm8xMHpMxuukR1CC3hDijn"
const FIRST_CREATE = "toolu_01QVWfx8Ju8hfV4XanjKbmc3"
const READ = "toolu_0148bv3iKQYP1Z9K9WiDhntd"
const FIRST_DONE = "toolu_01DtqsdwbQnnubV9bKtXLYCq"
/** The session's first update after the subagent call's result: task #2 started. */
const SECOND_STARTED = "toolu_01AWKRRkb8hJqEqsn78hn9EV"
const LAST_UPDATE = "toolu_01JLfg2r7Jo9tREjapxdmbj7"
const CHILD_BASH = "toolu_01HEFHz4L33CvbwTU94dDUTf"
const CHILD_UPDATE = "toolu_01RQi35CFoDUrsnXYyGoCivQ"

type Row = Record<string, unknown>
type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>

const transcriptFile = (configDir: string): string =>
  join(configDir, "projects", PROJECT, `${SESSION_ID}.jsonl`)
const subagentFile = (configDir: string, suffix: string): string =>
  join(configDir, "projects", PROJECT, SESSION_ID, "subagents", `agent-${AGENT}${suffix}`)

async function recordedRows(path: string): Promise<Row[]> {
  const text = await readFile(path, "utf8")
  return text
    .trim()
    .split("\n")
    .map((line) => JSON.parse(line) as Row)
}

const jsonl = (rows: readonly Row[]): string =>
  rows.map((row) => `${JSON.stringify(row)}\n`).join("")

/** The list Claude Code's own task store holds at the end of the recorded session. */
async function storedList(): Promise<AgentStreamPlanEntry[]> {
  const entries: AgentStreamPlanEntry[] = []
  for (const id of ["1", "2", "3", "4"]) {
    const task = JSON.parse(
      await readFile(join(RECORDED, "tasks", SESSION_ID, `${id}.json`), "utf8"),
    ) as {
      id: string
      subject: string
      status: AgentStreamPlanEntry["status"]
      activeForm?: string
    }
    entries.push({
      content: task.subject,
      id: task.id,
      status: task.status,
      ...(task.activeForm === undefined ? {} : { activeForm: task.activeForm }),
    })
  }
  return entries
}

/** The time of the row of `rows` that `match` names. */
function rowTime(rows: readonly Row[], match: (row: Row) => boolean): number {
  const row = rows.find(match)
  if (row === undefined) throw new Error("Expected the recorded row")
  return Date.parse(String(row["timestamp"]))
}

function blocks(row: Row): Row[] {
  const content = (row["message"] as Row | undefined)?.["content"]
  return Array.isArray(content) ? (content as Row[]) : []
}

const callRow = (id: string) => (row: Row) =>
  blocks(row).some((block) => block["type"] === "tool_use" && block["id"] === id)
const resultRow = (id: string) => (row: Row) =>
  blocks(row).some((block) => block["type"] === "tool_result" && block["tool_use_id"] === id)

/** The time of the first row of the API response holding the call `id`: the step's time. */
function stepTime(rows: readonly Row[], id: string): number {
  const holder = rows.find(callRow(id))
  const response = (holder?.["message"] as Row | undefined)?.["id"]
  return rowTime(rows, (row) => (row["message"] as Row | undefined)?.["id"] === response)
}

/** Whether `row` is a row of a subagent's final response, which ends its turn: its run. */
const finalResponse = (row: Row) =>
  row["type"] === "assistant" && (row["message"] as Row | undefined)?.["stop_reason"] === "end_turn"

/** The time of the last row of a subagent's final response. */
function finalResponseTime(rows: readonly Row[]): number {
  return Date.parse(String(rows.findLast(finalResponse)?.["timestamp"]))
}

function stateFrames<K extends "plan" | "subagents">(
  live: Running,
  kind: K,
): Extract<AgentStreamFrame, { kind: K }>[] {
  return live
    .frames(SESSION_ID)
    .filter((frame): frame is Extract<AgentStreamFrame, { kind: K }> => frame.kind === kind)
}

function lastSubagents(live: Running): readonly AgentStreamSubagent[] {
  return stateFrames(live, "subagents").at(-1)?.subagents ?? []
}

async function replayNaming(
  live: Running,
  reply: string,
  session = SESSION_ID,
): Promise<AgentStreamReplay> {
  await live.control(
    session,
    { frames: ["plan", "subagents"], type: "replay", v: AGENT_STREAM_PROTOCOL },
    reply,
  )
  await waitFor(async () => live.answered(reply) !== undefined, `the replay on ${reply}`)
  return live.answered(reply) as AgentStreamReplay
}

function toolCalls(frames: readonly AgentStreamFrame[]): Map<string, ToolCallPart> {
  const calls = new Map<string, ToolCallPart>()
  for (const frame of frames) {
    if (frame.kind !== "message") continue
    for (const part of frame.message.parts)
      if (part.type === "tool-call") calls.set(part.toolCallId, part)
  }
  return calls
}

function toolResults(frames: readonly AgentStreamFrame[]): Map<string, AgentStreamToolResult> {
  return new Map(
    frames.flatMap((frame) =>
      frame.kind === "tool-result" ? [[frame.result.toolCallId, frame.result] as const] : [],
    ),
  )
}

test("a taken-up 2.1.310 session draws each call by its kind and pins its task store's list and its subagent", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const rows = await recordedRows(transcriptFile(configDir))
  const childRows = await recordedRows(subagentFile(configDir, ".jsonl"))
  const stored = await storedList()
  const live = running(undefined, SESSION_ID, { transcript: { configDir, sessionId: SESSION_ID } })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () =>
        stateFrames(live, "plan").length > 0 &&
        lastSubagents(live).some(
          (child) =>
            child.state === "completed" && child.toolCount === 4 && child.agent !== undefined,
        ),
      "the session's list and its finished subagent",
    )
    expect(stateFrames(live, "plan").map(({ plan, toolCallId }) => ({ plan, toolCallId }))).toEqual(
      [{ plan: { entries: stored }, toolCallId: LAST_UPDATE }],
    )
    const [child] = lastSubagents(live)
    const lastWords = String(
      blocks(childRows.at(-1) ?? {}).find((block) => block["type"] === "text")?.["text"],
    )
    expect(child).toEqual({
      activity: "Done! Here's what I completed:",
      agent: "general-purpose",
      endedAt: finalResponseTime(childRows),
      id: AGENT,
      outcome: lastWords,
      recentCalls: [
        { kind: "execute", status: "completed", title: "Print today's date", toolName: "Bash" },
        { kind: "plan", status: "completed", title: "check date", toolName: "TaskCreate" },
        { kind: "plan", status: "completed", toolName: "TaskUpdate" },
      ],
      startedAt: rowTime(childRows, (row) => row === childRows[0]),
      state: "completed",
      title: "Print the date and create a task",
      toolCallId: AGENT_CALL,
      toolCount: 4,
      transcript: expect.any(String),
    })

    // The subagent's create takes its id from the task store once the subagent's rows are read,
    // and the session's last update then names the whole list.
    let replay: AgentStreamReplay | undefined
    let attempt = 0
    await waitFor(async () => {
      replay = await replayNaming(live, `_INBOX.replay-${attempt++}`)
      return (
        (toolResults(replay.frames).get(LAST_UPDATE)?.view?.kind ?? "") === "plan" &&
        JSON.stringify(toolResults(replay.frames).get(LAST_UPDATE)?.view).includes("check date")
      )
    }, "the last update's whole list")
    const frames = replay?.frames ?? []
    const calls = toolCalls(frames)
    expect(calls.get(TOOL_SEARCH)).toMatchObject({
      kind: "other",
      startedAt: stepTime(rows, TOOL_SEARCH),
      status: "in_progress",
    })
    expect(calls.get(TOOL_SEARCH)?.title).toBe("ToolSearch")
    expect(calls.get(FIRST_CREATE)).toMatchObject({
      kind: "plan",
      startedAt: stepTime(rows, FIRST_CREATE),
      title: "Read a.txt",
      view: { kind: "plan" },
    })
    expect(calls.get(READ)).toMatchObject({
      kind: "read",
      title: "/work/project/a.txt",
      view: { kind: "read", path: "/work/project/a.txt" },
    })
    expect(calls.get(AGENT_CALL)).toMatchObject({
      kind: "subagent",
      title: "Print the date and create a task",
      view: { kind: "subagent", tasks: [{ title: "Print the date and create a task" }] },
    })
    const results = toolResults(frames)
    expect(results.get(FIRST_CREATE)).toMatchObject({
      endedAt: rowTime(rows, resultRow(FIRST_CREATE)),
      status: "completed",
      view: {
        kind: "plan",
        plan: {
          entries: [
            { activeForm: "Reading a.txt", content: "Read a.txt", id: "1", status: "pending" },
          ],
        },
      },
    })
    expect(results.get(LAST_UPDATE)?.view).toEqual({ kind: "plan", plan: { entries: stored } })
    expect(results.get(AGENT_CALL)?.view).toEqual({ children: [AGENT], kind: "subagent" })
    expect(results.get(READ)).toMatchObject({ status: "completed" })
    expect(results.get(READ)?.view).toBeUndefined()
    expect(frames.find((frame) => frame.kind === "plan")).toMatchObject({
      plan: { entries: stored },
      toolCallId: LAST_UPDATE,
    })
    expect(frames.find((frame) => frame.kind === "subagents")).toMatchObject({
      subagents: [{ id: AGENT, state: "completed", toolCallId: AGENT_CALL }],
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a subagent's transcript cursor pages its own rows, and a forged cursor gets no page", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const live = running(undefined, SESSION_ID, { transcript: { configDir, sessionId: SESSION_ID } })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => lastSubagents(live).some((child) => child.toolCount === 4),
      "the subagent's rows",
    )
    const cursor = lastSubagents(live)[0]?.transcript ?? ""
    const forged = cursor.replace(`s:${AGENT}`, "s:a0000000000000000")
    expect(forged).not.toBe(cursor)
    await live.control(SESSION_ID, historyRequest(forged), "_INBOX.forged")
    // The subagent's create takes its id from the task store once its rows are read, so the page
    // is asked again until its update names the list with that task.
    let page: AgentStreamHistoryPage | undefined
    let attempt = 0
    await waitFor(async () => {
      const reply = `_INBOX.child-${attempt++}`
      await live.control(SESSION_ID, historyRequest(cursor), reply)
      await waitFor(async () => live.answered(reply) !== undefined, "the subagent's page")
      page = live.answered(reply) as AgentStreamHistoryPage
      const view = toolResults(page.frames).get(CHILD_UPDATE)?.view
      return view?.kind === "plan" && view.plan.entries.some((entry) => entry.id === "4")
    }, "the subagent's update of the list")
    expect(live.answered("_INBOX.forged")).toBeUndefined()
    if (page === undefined) throw new Error("Expected the subagent's page")
    const shown = page.frames.map((frame) =>
      frame.kind === "tool-result"
        ? ["result", frame.result.toolName, frame.result.output]
        : frame.kind === "message"
          ? [
              frame.message.role,
              ...frame.message.parts.map((part) =>
                part.type === "tool-call" ? `${part.kind}:${part.toolName}` : part.type,
              ),
            ]
          : [frame.kind],
    )
    expect(shown).toEqual([
      ["user", "text"],
      ["assistant", "reasoning", "text", "other:ToolSearch"],
      ["result", "ToolSearch", "[tool_reference]\n[tool_reference]"],
      ["assistant", "reasoning", "text", "execute:Bash", "plan:TaskCreate"],
      ["result", "Bash", "Fri Dec 18 08:48:20 UTC 2026"],
      ["result", "TaskCreate", "Task #4 created successfully: check date"],
      ["assistant", "reasoning", "text", "plan:TaskUpdate"],
      ["result", "TaskUpdate", "Updated task #4 status"],
      ["assistant", "reasoning", "text"],
    ])
    expect(toolCalls(page.frames).get(CHILD_BASH)).toMatchObject({
      title: "Print today's date",
      view: { command: "date", kind: "execute" },
    })
    // The subagent's update names the session's one list, the update applied.
    expect(toolResults(page.frames).get(CHILD_UPDATE)?.view).toMatchObject({
      kind: "plan",
      plan: {
        entries: expect.arrayContaining([{ content: "check date", id: "4", status: "completed" }]),
      },
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a subagent runs from its meta file and its rows, reads running past its call's result, and ends with its final response", async () => {
  const configDir = temp()
  const rows = await recordedRows(join(RECORDED, "projects", PROJECT, `${SESSION_ID}.jsonl`))
  const childRows = await recordedRows(
    join(RECORDED, "projects", PROJECT, SESSION_ID, "subagents", `agent-${AGENT}.jsonl`),
  )
  const meta = JSON.parse(
    await readFile(
      join(RECORDED, "projects", PROJECT, SESSION_ID, "subagents", `agent-${AGENT}.meta.json`),
      "utf8",
    ),
  ) as Row
  const stored = await storedList()
  const firstDone = rows.findIndex(resultRow(FIRST_DONE))
  const agentCall = rows.findIndex(callRow(AGENT_CALL))
  const afterAgent = rows.findIndex(resultRow(SECOND_STARTED))
  const childBash = childRows.findIndex(resultRow(CHILD_BASH))
  const childFinal = childRows.findIndex(finalResponse)
  await mkdir(dirname(subagentFile(configDir, "")), { recursive: true })
  await writeFile(transcriptFile(configDir), jsonl(rows.slice(0, firstDone + 1)))
  const live = running(undefined, SESSION_ID, { transcript: { configDir, sessionId: SESSION_ID } })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => stateFrames(live, "plan").at(-1)?.toolCallId === FIRST_DONE,
      "the list with its first task done",
    )
    expect(
      stateFrames(live, "plan")
        .at(-1)
        ?.plan.entries.map(({ id, status }) => [id, status]),
    ).toEqual([
      ["1", "completed"],
      ["2", "pending"],
      ["3", "pending"],
    ])

    await appendFile(transcriptFile(configDir), jsonl(rows.slice(firstDone + 1, agentCall + 1)))
    await writeFile(
      subagentFile(configDir, ".meta.json"),
      JSON.stringify({ ...meta, finished: false }),
    )
    await writeFile(subagentFile(configDir, ".jsonl"), jsonl(childRows.slice(0, childBash + 1)))
    await waitFor(
      async () => lastSubagents(live).some((child) => child.toolCount === 2),
      "the running subagent's first two calls",
      () => JSON.stringify(lastSubagents(live)),
    )
    expect(lastSubagents(live)).toMatchObject([
      {
        activity: "Print today's date",
        agent: "general-purpose",
        id: AGENT,
        recentCalls: [
          { kind: "other", status: "completed", toolName: "ToolSearch" },
          { kind: "execute", status: "completed", title: "Print today's date", toolName: "Bash" },
        ],
        state: "running",
        title: "Print the date and create a task",
        toolCallId: AGENT_CALL,
      },
    ])
    expect(lastSubagents(live)[0]?.endedAt).toBeUndefined()

    // Claude Code's store holds the task the subagent creates before the row of its result.
    await mkdir(join(configDir, "tasks", SESSION_ID), { recursive: true })
    await cp(
      join(RECORDED, "tasks", SESSION_ID, "4.json"),
      join(configDir, "tasks", SESSION_ID, "4.json"),
    )
    await appendFile(
      subagentFile(configDir, ".jsonl"),
      jsonl(childRows.slice(childBash + 1, childFinal)),
    )
    await waitFor(
      async () =>
        stateFrames(live, "plan")
          .at(-1)
          ?.plan.entries.some((entry) => entry.id === "4" && entry.status === "completed") === true,
      "the subagent's task in the list",
    )
    expect(stateFrames(live, "plan").at(-1)).toMatchObject({
      plan: {
        entries: expect.arrayContaining([{ content: "check date", id: "4", status: "completed" }]),
      },
      toolCallId: CHILD_UPDATE,
    })
    expect(lastSubagents(live)[0]?.state).toBe("running")

    // The call's result says the subagent completed, and the session's next update is read past
    // it, but the subagent's own records hold no end yet: it still runs.
    const agentResult = rows.find(resultRow(AGENT_CALL))?.["toolUseResult"] as Row | undefined
    expect(agentResult?.["status"]).toBe("completed")
    await appendFile(transcriptFile(configDir), jsonl(rows.slice(agentCall + 1, afterAgent + 1)))
    await waitFor(
      async () => stateFrames(live, "plan").at(-1)?.toolCallId === SECOND_STARTED,
      "the session's update after the call's result",
    )
    expect(lastSubagents(live)[0]?.state).toBe("running")
    expect(lastSubagents(live)[0]?.endedAt).toBeUndefined()
    expect(lastSubagents(live)[0]?.outcome).toBeUndefined()

    await appendFile(subagentFile(configDir, ".jsonl"), jsonl(childRows.slice(childFinal)))
    await waitFor(
      async () => lastSubagents(live)[0]?.state === "completed",
      "the subagent's final response",
    )
    expect(lastSubagents(live)[0]).toMatchObject({
      endedAt: finalResponseTime(childRows),
      outcome: String(
        blocks(childRows.at(-1) ?? {}).find((block) => block["type"] === "text")?.["text"],
      ),
      toolCount: 4,
    })
    await writeFile(subagentFile(configDir, ".meta.json"), JSON.stringify(meta))

    await appendFile(transcriptFile(configDir), jsonl(rows.slice(afterAgent + 1)))
    await waitFor(
      async () => stateFrames(live, "plan").at(-1)?.toolCallId === LAST_UPDATE,
      "the session's last update",
    )
    expect(stateFrames(live, "plan").at(-1)?.plan).toEqual({ entries: stored })
    expect(lastSubagents(live)[0]).toMatchObject({
      endedAt: finalResponseTime(childRows),
      state: "completed",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("a subagent of an earlier process whose own records hold no end reads incomplete, whatever its call's result says", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const childRows = await recordedRows(subagentFile(configDir, ".jsonl"))
  await writeFile(
    subagentFile(configDir, ".jsonl"),
    jsonl(childRows.slice(0, childRows.findIndex(finalResponse))),
  )
  const meta = JSON.parse(await readFile(subagentFile(configDir, ".meta.json"), "utf8")) as Row
  await writeFile(
    subagentFile(configDir, ".meta.json"),
    JSON.stringify({ ...meta, finished: false }),
  )
  const live = running(undefined, SESSION_ID, { transcript: { configDir, sessionId: SESSION_ID } })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => lastSubagents(live).some((child) => child.toolCount === 4),
      "the subagent's rows",
    )
    expect(lastSubagents(live)).toMatchObject([{ id: AGENT, state: "incomplete" }])
    expect(lastSubagents(live)[0]?.outcome).toBeUndefined()
    expect(lastSubagents(live)[0]?.endedAt).toBeUndefined()
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** One row of a constructed session's main chain. */
function chainRow(uuid: string, parentUuid: string | null, offset: number, fields: Row): Row {
  return {
    isSidechain: false,
    parentUuid,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  }
}

const BACKGROUND_CALL = "toolu_background"
const BACKGROUND_AGENT = "a0123456789abcdef"

/** One row of the background child's own file (`backgroundSession`). */
function backgroundChildRow(offset: number, uuid: string, fields: Row): Row {
  return {
    agentId: BACKGROUND_AGENT,
    isSidechain: true,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  }
}

/** A response of the background child's that says `text`. */
function backgroundAnswer(offset: number, uuid: string, text: string): Row {
  return backgroundChildRow(offset, uuid, {
    message: {
      content: [{ text, type: "text" }],
      id: `msg_${uuid}`,
      model: "claude-haiku-4-5",
      role: "assistant",
    },
    type: "assistant",
  })
}

/**
 * A session taken up after it started a subagent in the background (`run_in_background`), which
 * Claude Code launched to run on (`status: "async_launched"`) and which has read its prompt and
 * said one thing, followed live: the session's transcript and the child's file, and the latest
 * subagents and result of the call that started it.
 */
async function backgroundSession() {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const transcript = join(project, `${SESSION}.jsonl`)
  const childFile = join(project, SESSION, "subagents", `agent-${BACKGROUND_AGENT}.jsonl`)
  await mkdir(dirname(childFile), { recursive: true })
  await writeFile(
    transcript,
    jsonl([
      chainRow("prompt", null, 0, {
        message: { content: "start one", role: "user" },
        type: "user",
      }),
      chainRow("call", "prompt", 10, {
        message: {
          content: [
            {
              id: BACKGROUND_CALL,
              input: { description: "Watch the build", prompt: "watch", run_in_background: true },
              name: "Agent",
              type: "tool_use",
            },
          ],
          id: "msg_background",
          model: "claude-haiku-4-5",
          role: "assistant",
        },
        type: "assistant",
      }),
      chainRow("launched", "call", 20, {
        message: {
          content: [{ content: "launched", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: BACKGROUND_AGENT, isAsync: true, status: "async_launched" },
        type: "user",
      }),
    ]),
  )
  await writeFile(
    childFile,
    jsonl([
      backgroundChildRow(30, "child-prompt", {
        message: { content: "watch", role: "user" },
        type: "user",
      }),
      backgroundAnswer(40, "child-reading", "Reading the build log."),
    ]),
  )
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  const subagents = () =>
    live
      .frames(SESSION)
      .filter((frame) => frame.kind === "subagents")
      .at(-1)?.subagents ?? []
  const launch = () => toolResults(live.frames(SESSION)).get(BACKGROUND_CALL)
  try {
    await live.control(SESSION, watchRequest)
    await replayNaming(live, "_INBOX.taken-up", SESSION)
    // Read as the session is taken up, the child has no end record: until a row of its own
    // reaches this process, it is no child this process saw run.
    await waitFor(
      async () => subagents()[0]?.activity === "Reading the build log.",
      "the taken-up background subagent",
    )
    expect(subagents()).toMatchObject([
      {
        id: BACKGROUND_AGENT,
        state: "incomplete",
        title: "Watch the build",
        toolCallId: BACKGROUND_CALL,
      },
    ])
    await appendFile(childFile, jsonl([backgroundAnswer(45, "child-answer", "The build passed.")]))
    await waitFor(
      async () => subagents()[0]?.activity === "The build passed.",
      "the running background subagent",
    )
    expect(subagents()[0]?.state).toBe("running")
  } catch (error) {
    live.runner.stop()
    live.mod.close()
    throw error
  }
  return { childFile, launch, live, subagents, transcript }
}

// The call that started a subagent in the background has its result at once, and the child runs
// on: the result reads in progress while the child runs, and then as the child ended, when it did.
test("a background subagent runs once its rows grow and ends with its task notification, and its call's result reads as the child", async () => {
  const { launch, live, subagents, transcript } = await backgroundSession()
  try {
    let attempt = 0
    await waitFor(async () => {
      const replay = await replayNaming(live, `_INBOX.running-${attempt++}`, SESSION)
      return toolResults(replay.frames).get(BACKGROUND_CALL)?.status === "in_progress"
    }, "the launch's result while its child runs")
    await appendFile(
      transcript,
      jsonl([
        chainRow("notified", "launched", 50, {
          message: {
            content: [
              "<task-notification>",
              `<task-id>${BACKGROUND_AGENT}</task-id>`,
              `<tool-use-id>${BACKGROUND_CALL}</tool-use-id>`,
              "<status>completed</status>",
              "<summary>The build passed.</summary>",
              "</task-notification>",
            ].join("\n"),
            role: "user",
          },
          origin: { kind: "task-notification" },
          promptSource: "system",
          turnOrigin: "task_notification",
          type: "user",
        }),
      ]),
    )
    await waitFor(async () => subagents()[0]?.state === "completed", "the notified subagent")
    expect(subagents()[0]).toMatchObject({
      endedAt: Date.parse("2026-12-18T09:00:00.050Z"),
      outcome: "The build passed.",
    })
    await waitFor(async () => launch()?.status === "completed", "the launch's result drawn again")
    expect(launch()?.endedAt).toBe(Date.parse("2026-12-18T09:00:00.050Z"))
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A task a person stops mid-turn is notified as a command Claude Code queues, an attachment of the
// transcript inside its system reminder, with no origin of the notification's own. That record
// ends the child as it ended, and nothing follows the child's file after it.
test("a background subagent stopped mid-turn reads failed from the notification Claude Code queued, and its file is followed no more", async () => {
  const { childFile, launch, live, subagents, transcript } = await backgroundSession()
  const queued = [
    "<system-reminder>",
    "[SYSTEM NOTIFICATION - NOT USER INPUT]",
    "This is an automated background-task event, NOT a message from the user.",
    "",
    "<task-notification>",
    `<task-id>${BACKGROUND_AGENT}</task-id>`,
    `<tool-use-id>${BACKGROUND_CALL}</tool-use-id>`,
    "<status>killed</status>",
    "<summary>The build watch was stopped.</summary>",
    "</task-notification>",
    "</system-reminder>",
  ].join("\n")
  try {
    await appendFile(
      transcript,
      jsonl([
        chainRow("stopped", "launched", 60, {
          attachment: { commandMode: "task-notification", prompt: queued, type: "queued_command" },
          type: "attachment",
        }),
      ]),
    )
    await waitFor(async () => subagents()[0]?.state === "failed", "the stopped subagent")
    expect(subagents()[0]?.endedAt).toBe(Date.parse("2026-12-18T09:00:00.060Z"))
    await waitFor(async () => launch()?.status === "failed", "the launch's result drawn again")

    // A row of the child's written after its end is not read, though the session's own row written
    // after it is.
    await appendFile(childFile, jsonl([backgroundAnswer(70, "child-late", "Still watching.")]))
    await appendFile(
      transcript,
      jsonl([
        chainRow("later", "stopped", 80, {
          attachment: { type: "date" },
          rendered: [{ content: "Today is the date." }],
          renderedRole: "system",
          type: "attachment",
        }),
      ]),
    )
    await waitFor(
      async () =>
        live
          .frames(SESSION)
          .some((frame) => frame.kind === "message" && frame.message.id === "e:later"),
      "the session's row written after the child's",
    )
    expect(subagents()[0]?.activity).toBe("The build passed.")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * A real Claude Code 2.1.310 session (`./fixtures/claude-2.1.310-waiting`, recorded in step 5 of the
 * live view's checks) whose background subagent waits on background work of its own. The subagent
 * starts a `Monitor` watch and stops, and Claude Code notifies the session that it completed and
 * "is waiting on its own background work". Thirty minutes later the watch expires, the subagent
 * starts a second watch and stops, and the same notification comes; the second watch ends, the
 * subagent stops, and the notification says it finished. The fixture keeps the session's rows of
 * the call, its result and the three notifications, and the subagent's rows of its prompt, its two
 * watches, their notices and each response's words, each row cut to the fields the records read and
 * linked to the kept row before it, and the subagent's meta file as Claude Code left it.
 */
const WAITING = join(import.meta.dir, "fixtures", "claude-2.1.310-waiting")
const WAITING_SESSION = "c282d3aa-d11e-4e9e-aba8-55495a1a54f9"
const WAITING_AGENT = "ac3250b334705da93"
const WAITING_CALL = "toolu_018CkoGKjdkYfGJ2YxQAEWYA"
const FIRST_WATCH = "toolu_01SjiyJv9izcvz9Tr5pgsT5V"
const SECOND_WATCH = "toolu_01JXCDFsUB4GbTHE9HhthrXz"

const waitingFile = (root: string, suffix: string): string =>
  join(root, "projects", PROJECT, WAITING_SESSION, "subagents", `agent-${WAITING_AGENT}${suffix}`)

const timeOfRow = (row: Row | undefined): number => Date.parse(String(row?.["timestamp"]))

const wordsOf = (row: Row | undefined): string =>
  String(blocks(row ?? {}).find((block) => block["type"] === "text")?.["text"])

function subagentsOf(frames: readonly AgentStreamFrame[]): readonly AgentStreamSubagent[] {
  return (
    frames.flatMap((frame) => (frame.kind === "subagents" ? [frame.subagents] : [])).at(-1) ?? []
  )
}

/** Every state the published `subagents` frames of `live` have given the child so far. */
function statesSoFar(live: Running): Set<string> {
  return new Set(
    live
      .frames(WAITING_SESSION)
      .flatMap((frame) =>
        frame.kind === "subagents" ? frame.subagents.map((child) => child.state) : [],
      ),
  )
}

/**
 * The view of the recorded session (`WAITING`), watched while its transcript is still empty, so the
 * subagent the test then starts runs in this process: its rows and the session's, each appended as
 * Claude Code wrote them.
 */
async function waitingSession() {
  const configDir = temp()
  const transcript = join(configDir, "projects", PROJECT, `${WAITING_SESSION}.jsonl`)
  await mkdir(dirname(waitingFile(configDir, "")), { recursive: true })
  await writeFile(transcript, "")
  const rows = await recordedRows(join(WAITING, "projects", PROJECT, `${WAITING_SESSION}.jsonl`))
  const childRows = await recordedRows(waitingFile(WAITING, ".jsonl"))
  const live = running(undefined, WAITING_SESSION, {
    transcript: { configDir, sessionId: WAITING_SESSION },
  })
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.waiting-${replies++}`, WAITING_SESSION)
  try {
    await live.control(WAITING_SESSION, watchRequest)
    await waitFor(
      async () => (await replay()).frames.some((frame) => frame.kind === "subagents"),
      "the session's transcript read through",
    )
  } catch (error) {
    live.runner.stop()
    live.mod.close()
    throw error
  }
  /** Appends the session's rows of the subagent call and of its result, and the mod's report of
   *  that result, from which the live view draws it. */
  const launch = async () => {
    const [call, launched] = rows
    const content = (launched?.["message"] as Row | undefined)?.["content"]
    live.mod.push({
      at: timeOfRow(launched),
      door: "tool-result",
      kind: "append",
      message: { content: content as ModContentBlock[], role: "user", type: "user" },
      origin: { kind: "tool", tool: "Agent" },
      uuid: String(launched?.["uuid"]),
    })
    await appendFile(transcript, jsonl([call ?? {}, launched ?? {}]))
  }
  /** Appends the session's notification `row`, and waits for the view to draw it. */
  const notify = async (row: Row | undefined) => {
    await appendFile(transcript, jsonl(row === undefined ? [] : [row]))
    await waitFor(
      async () =>
        live
          .frames(WAITING_SESSION)
          .some(
            (frame) =>
              frame.kind === "message" && frame.message.id === `e:${String(row?.["uuid"])}`,
          ),
      `the notification ${String(row?.["uuid"])}`,
    )
  }
  /** The page of the subagent's own rows its transcript cursor `cursor` names. */
  const page = async (cursor: string): Promise<AgentStreamHistoryPage> => {
    const reply = `_INBOX.waiting-page-${replies++}`
    await live.control(WAITING_SESSION, historyRequest(cursor), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the subagent's page on ${reply}`)
    return live.answered(reply) as AgentStreamHistoryPage
  }
  return { childRows, configDir, launch, live, notify, page, replay, rows }
}

// Claude Code says a subagent it runs in the background completed at each of its stops, also where
// it stopped with a watch of its own still running and runs again once the watch ends, and it
// writes the meta file's `finished` at each such stop. The subagent's own rows hold the watch with
// no end, so the subagent reads running, and its call's result in progress, until it stops with no
// work of its own left; and each watch reads in progress until the notice among those rows that
// ends it: the second one's names its call and status, the first one's, at the watch's deadline,
// names only its task, which the watch's result names in its words.
test("a background subagent waiting on a watch of its own reads running through each stop until it stops with none, and each watch reads in progress until its notice", async () => {
  const { childRows, configDir, launch, live, notify, page, replay, rows } = await waitingSession()
  const [, , waiting, waitingAgain, finished] = rows
  const childFile = waitingFile(configDir, ".jsonl")
  const firstStop = childRows.findIndex(finalResponse)
  const secondStop = childRows.findIndex((row, index) => index > firstStop && finalResponse(row))
  try {
    await writeFile(
      waitingFile(configDir, ".meta.json"),
      await readFile(waitingFile(WAITING, ".meta.json")),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, firstStop + 1)))
    await launch()
    await waitFor(
      async () =>
        subagentsOf(live.frames(WAITING_SESSION))[0]?.activity === wordsOf(childRows[firstStop]),
      "the subagent stopped with its first watch running",
    )
    await notify(waiting)
    let shown = await replay()
    expect(subagentsOf(shown.frames)).toMatchObject([
      {
        id: WAITING_AGENT,
        recentCalls: [{ status: "in_progress", toolName: "Monitor" }],
        state: "running",
        toolCallId: WAITING_CALL,
      },
    ])
    expect(subagentsOf(shown.frames)[0]?.endedAt).toBeUndefined()
    expect(toolResults(shown.frames).get(WAITING_CALL)?.status).toBe("in_progress")
    const cursor = subagentsOf(shown.frames)[0]?.transcript ?? ""
    expect(toolResults((await page(cursor)).frames).get(FIRST_WATCH)?.status).toBe("in_progress")

    await appendFile(childFile, jsonl(childRows.slice(firstStop + 1, secondStop + 1)))
    await waitFor(
      async () =>
        subagentsOf(live.frames(WAITING_SESSION))[0]?.activity === wordsOf(childRows[secondStop]),
      "the subagent stopped again with its second watch running",
    )
    await notify(waitingAgain)
    shown = await replay()
    expect(subagentsOf(shown.frames)).toMatchObject([
      {
        recentCalls: [
          { status: "completed", toolName: "Monitor" },
          { status: "in_progress", toolName: "Monitor" },
        ],
        state: "running",
      },
    ])
    expect(toolResults(shown.frames).get(WAITING_CALL)?.status).toBe("in_progress")
    const watches = toolResults((await page(cursor)).frames)
    expect(watches.get(FIRST_WATCH)).toMatchObject({
      endedAt: timeOfRow(childRows[firstStop + 1]),
      status: "completed",
    })
    expect(watches.get(SECOND_WATCH)?.status).toBe("in_progress")
    expect(statesSoFar(live)).toEqual(new Set(["running"]))

    await appendFile(childFile, jsonl(childRows.slice(secondStop + 1)))
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.state === "completed",
      "the subagent stopped with no work of its own left",
    )
    const ended = timeOfRow(childRows.at(-1))
    expect(subagentsOf(live.frames(WAITING_SESSION))[0]).toMatchObject({
      endedAt: ended,
      outcome: wordsOf(childRows.at(-1)),
      recentCalls: [
        { status: "completed", toolName: "Monitor" },
        { status: "completed", toolName: "Monitor" },
      ],
    })
    await notify(finished)
    shown = await replay()
    expect(subagentsOf(shown.frames)[0]).toMatchObject({ endedAt: ended, state: "completed" })
    expect(toolResults(shown.frames).get(WAITING_CALL)).toMatchObject({
      endedAt: ended,
      status: "completed",
    })
    expect(toolResults((await page(cursor)).frames).get(SECOND_WATCH)).toMatchObject({
      endedAt: timeOfRow(childRows[secondStop + 1]),
      status: "completed",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// Where none of the subagent's own rows is read, here since it has no file, only the words of its
// notification say whether it stopped waiting on work of its own or finished: Claude Code writes
// `completed` for both.
test("a background subagent none of whose rows is read reads running while its notifications say it waits on its own work, and ends with the one that says it finished", async () => {
  const { launch, live, notify, replay, rows } = await waitingSession()
  const [, , waiting, waitingAgain, finished] = rows
  try {
    await launch()
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION)).length === 1,
      "the subagent started",
    )
    for (const row of [waiting, waitingAgain]) {
      await notify(row)
      const shown = await replay()
      expect(subagentsOf(shown.frames)).toMatchObject([{ id: WAITING_AGENT, state: "running" }])
      expect(toolResults(shown.frames).get(WAITING_CALL)?.status).toBe("in_progress")
    }
    expect(statesSoFar(live)).toEqual(new Set(["running"]))
    await notify(finished)
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.state === "completed",
      "the subagent its last notification ends",
    )
    expect(subagentsOf(live.frames(WAITING_SESSION))[0]?.endedAt).toBe(timeOfRow(finished))
    await waitFor(
      async () => toolResults((await replay()).frames).get(WAITING_CALL)?.status === "completed",
      "the launch's result drawn again",
    )
    expect(toolResults((await replay()).frames).get(WAITING_CALL)?.endedAt).toBe(
      timeOfRow(finished),
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("an image of a prompt and of a tool result goes out as its type, size and a cursor of its bytes", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  // Two pieces' worth of base64, and a small one.
  const big = "QUJD".repeat(160_000)
  const small = "iVBORw0KGgo="
  const image = (data: string) => ({
    source: { data, media_type: "image/png", type: "base64" },
    type: "image",
  })
  const rows = [
    chainRow("picture", null, 0, {
      message: { content: [{ text: "look at this", type: "text" }, image(big)], role: "user" },
      type: "user",
    }),
    chainRow("read-call", "picture", 10, {
      message: {
        content: [
          { id: "toolu_png", input: { file_path: "/work/a.png" }, name: "Read", type: "tool_use" },
        ],
        id: "msg_read",
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    }),
    chainRow("read-result", "read-call", 20, {
      message: {
        content: [{ content: [image(small)], tool_use_id: "toolu_png", type: "tool_result" }],
        role: "user",
      },
      type: "user",
    }),
  ]
  await mkdir(project, { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), jsonl(rows))
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  const piece = async (cursor: string, reply: string): Promise<AgentStreamImagePiece> => {
    await live.control(SESSION, historyRequest(cursor), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the piece on ${reply}`)
    return live.answered(reply) as unknown as AgentStreamImagePiece
  }
  try {
    await live.control(SESSION, watchRequest)
    let replay: AgentStreamReplay | undefined
    let attempt = 0
    await waitFor(async () => {
      const reply = `_INBOX.replay-${attempt++}`
      await live.control(SESSION, { type: "replay", v: AGENT_STREAM_PROTOCOL }, reply)
      await waitFor(async () => live.answered(reply) !== undefined, "a replay")
      replay = live.answered(reply) as AgentStreamReplay
      return replay.frames.some((frame) => frame.kind === "tool-result")
    }, "the restored picture and result")
    const prompt = replay?.frames.find(
      (frame) => frame.kind === "message" && frame.message.id === "u:picture",
    )
    if (prompt?.kind !== "message") throw new Error("Expected the prompt's frame")
    expect(prompt.message.parts).toEqual([
      { text: "look at this", type: "text" },
      { text: "[image]", type: "text" },
    ])
    expect(prompt.message.images).toEqual([
      { bytes: (big.length * 3) / 4, cursor: expect.any(String), mimeType: "image/png" },
    ])
    const result = toolResults(replay?.frames ?? []).get("toolu_png")
    expect(result?.images).toEqual([
      { bytes: 8, cursor: expect.any(String), mimeType: "image/png" },
    ])

    const first = await piece(prompt.message.images?.[0]?.cursor ?? "", "_INBOX.piece-1")
    const { image: firstImage, ...firstPage } = first
    expect(firstPage).toEqual({
      frames: [],
      kind: "history",
      session_id: SESSION,
      v: AGENT_STREAM_PROTOCOL,
    })
    expect(typeof firstImage.next).toBe("string")
    const second = await piece(firstImage.next ?? "", "_INBOX.piece-2")
    expect(second.image.next).toBeUndefined()
    expect(firstImage.data + second.image.data).toBe(big)
    expect(new TextEncoder().encode(JSON.stringify(first)).length).toBeLessThanOrEqual(512 * 1024)
    const resultPiece = await piece(result?.images?.[0]?.cursor ?? "", "_INBOX.piece-3")
    expect(resultPiece.image).toEqual({ data: small })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** A subagent's TaskCreate of `subject` that Claude Code ran as the call `id`, at `offset`: the
 *  row of its call and of its result, in the background child's own file. */
function childCreate(id: string, subject: string, offset: number): Row[] {
  return [
    backgroundChildRow(offset, `${id}-call`, {
      message: {
        content: [{ id, input: { subject }, name: "TaskCreate", type: "tool_use" }],
        id: `msg_${id}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    }),
    backgroundChildRow(offset + 1, `${id}-result`, {
      message: {
        content: [{ content: `Task created: ${subject}`, tool_use_id: id, type: "tool_result" }],
        role: "user",
      },
      type: "user",
    }),
  ]
}

/**
 * The records of a session, caught up on an empty transcript, whose publisher keeps each list it is
 * handed; then the session's rows `sessionRows`, and its start of the background child, whose file
 * holds `childRows`, over the store's tasks `stored`, each `[id, subject]`. `readThrough` stands
 * in for the follower's read of the session's transcript through to its end.
 */
async function recordsWithChild(
  stored: readonly (readonly [string, string])[],
  childRows: readonly Row[],
  readThrough: () => Promise<void> | undefined,
  sessionRows: readonly Row[] = [],
) {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const transcript = join(project, `${SESSION}.jsonl`)
  const childFile = join(project, SESSION, "subagents", `agent-${BACKGROUND_AGENT}.jsonl`)
  await mkdir(dirname(childFile), { recursive: true })
  await mkdir(join(configDir, "tasks", SESSION), { recursive: true })
  for (const [id, subject] of stored) {
    await writeFile(
      join(configDir, "tasks", SESSION, `${id}.json`),
      JSON.stringify({ blockedBy: [], blocks: [], id, status: "pending", subject }),
    )
  }
  await writeFile(childFile, jsonl(childRows))
  const plans: AgentStreamPlan[] = []
  const lists: (readonly AgentStreamSubagent[])[] = []
  const warnings: string[] = []
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    publisher: {
      adapterPage: (sessionID) => ({
        frames: [],
        kind: "history",
        session_id: sessionID,
        v: AGENT_STREAM_PROTOCOL,
      }),
      mintCursor: () => undefined,
      redrawResult: () => {},
      setPlan: (_subject, plan) => void plans.push(plan),
      setSubagents: (_subject, subagents) => void lists.push(subagents),
    },
    readThrough,
    sessionId: SESSION,
    warn: (text) => void warnings.push(text),
  })
  const fed = (row: Row) => records.row(row, { length: 0, start: 0 })
  records.transcript(transcript)
  records.caughtUp()
  for (const row of sessionRows) fed(row)
  fed(
    chainRow("call", null, 10, {
      message: {
        content: [
          {
            id: BACKGROUND_CALL,
            input: { description: "Watch the build", prompt: "watch", run_in_background: true },
            name: "Agent",
            type: "tool_use",
          },
        ],
        id: "msg_background",
        role: "assistant",
      },
      type: "assistant",
    }),
  )
  fed(
    chainRow("launched", "call", 20, {
      message: {
        content: [{ content: "launched", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
        role: "user",
      },
      toolUseResult: { agentId: BACKGROUND_AGENT, isAsync: true, status: "async_launched" },
      type: "user",
    }),
  )
  const created = (count: number) =>
    lists
      .at(-1)?.[0]
      ?.recentCalls?.filter((call) => call.toolName === "TaskCreate" && call.status === "completed")
      .length === count
  return { created, fed, plans, records, warnings }
}

/** The session's own TaskCreate of `subject` as the call `id`: its call's row, and the row of its
 *  result, which names the task `task` Claude Code created. */
function sessionCreate(id: string, subject: string, task: string) {
  return {
    call: chainRow(`${id}-call`, null, 5, {
      message: {
        content: [{ id, input: { subject }, name: "TaskCreate", type: "tool_use" }],
        id: `msg_${id}`,
        role: "assistant",
      },
      type: "assistant",
    }),
    result: chainRow(`${id}-result`, `${id}-call`, 100, {
      message: {
        content: [{ content: `Task created: ${subject}`, tool_use_id: id, type: "tool_result" }],
        role: "user",
      },
      toolUseResult: { task: { id: task, subject } },
      type: "user",
    }),
  }
}

// A subagent's TaskCreate names no task of its own, so its task is looked up in the store by its
// subject. The session's own create of that subject holds one of the store's tasks of it, which
// only that create's result names: the subagent's waits for that result, and never takes it.
test("a subagent's TaskCreate never takes the task the session's own create of its subject holds", async () => {
  const own = sessionCreate("toolu_own", "Check the date", "1")
  let readsThrough = 0
  const { created, fed, plans, records } = await recordsWithChild(
    [
      ["1", "Check the date"],
      ["2", "Check the date"],
    ],
    childCreate("toolu_child_create", "Check the date", 50),
    () => {
      readsThrough += 1
      return Promise.resolve()
    },
    [own.call],
  )
  try {
    await waitFor(async () => created(1), "the subagent's create read")
    await waitFor(async () => readsThrough > 0, "the session's transcript read through")
    fed(own.result)
    // The store's own list goes out first, as a taken-up session's does; the fold of the
    // creates, in the order Claude Code applied them, goes out after it.
    const folded = () => plans.at(-1)?.entries.map(({ content, id }) => [id, content])
    await waitFor(async () => folded()?.length === 2 && folded()?.[0]?.[0] === "2", "the fold")
    expect(folded()).toEqual([
      ["2", "Check the date"],
      ["1", "Check the date"],
    ])
  } finally {
    records.stop()
  }
})

// The subagent creates wait on the store one after another. A read that fails loses its own create,
// and says so, and the creates after it are still read.
test("a subagent's create whose read fails is lost alone, and the creates after it are still read", async () => {
  let readsThrough = 0
  const { created, plans, records, warnings } = await recordsWithChild(
    [
      ["1", "Read the log"],
      ["2", "Write the summary"],
    ],
    [
      ...childCreate("toolu_first", "Read the log", 50),
      ...childCreate("toolu_second", "Write the summary", 60),
    ],
    () => {
      readsThrough += 1
      return readsThrough === 1
        ? Promise.reject(new Error("the transcript could not be read"))
        : Promise.resolve()
    },
  )
  try {
    await waitFor(async () => created(2), "both creates read")
    const folded = () => plans.at(-1)?.entries.map(({ content, id }) => [id, content])
    await waitFor(async () => folded()?.length === 1, "the fold of the second create")
    expect(folded()).toEqual([["2", "Write the summary"]])
    expect(warnings).toEqual([
      "a subagent's task could not be read from Claude Code's task store — the transcript could not be read",
    ])
  } finally {
    records.stop()
  }
})

// A meta file is read at each poll while its child's call runs, and the call's result joins the
// call to its child: neither finds again a child the records forgot past the cap.
test("a subagent forgotten past the cap is linked again by neither its meta file nor its call's result, and is counted once", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const subagents = join(project, SESSION, "subagents")
  await mkdir(subagents, { recursive: true })
  const count = AGENT_STREAM_TOOL_LIMITS.subagents + 1
  const agentOf = (index: number) => `a${index.toString(16).padStart(16, "0")}`
  const callOf = (index: number) => `toolu_capped_${index}`
  for (let index = 0; index < count; index += 1) {
    await writeFile(
      join(subagents, `agent-${agentOf(index)}.meta.json`),
      JSON.stringify({ agentType: "general-purpose", toolUseId: callOf(index) }),
    )
  }
  const lists: { readonly ids: readonly string[]; readonly omitted: number | undefined }[] = []
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    pollMs: 20,
    publisher: {
      adapterPage: (sessionID) => ({
        frames: [],
        kind: "history",
        session_id: sessionID,
        v: AGENT_STREAM_PROTOCOL,
      }),
      mintCursor: () => undefined,
      redrawResult: () => {},
      setPlan: () => {},
      setSubagents: (_subject, list, omitted) =>
        void lists.push({ ids: list.map(({ id }) => id), omitted }),
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { length: 0, start: 0 })
  records.transcript(join(project, `${SESSION}.jsonl`))
  records.caughtUp()
  try {
    for (let index = 0; index < count; index += 1) {
      fed(
        chainRow(`call-${index}`, null, index, {
          message: {
            content: [
              {
                id: callOf(index),
                input: { description: `Task ${index}`, prompt: "go" },
                name: "Agent",
                type: "tool_use",
              },
            ],
            id: `msg_capped_${index}`,
            role: "assistant",
          },
          type: "assistant",
        }),
      )
    }
    await waitFor(
      async () => lists.at(-1)?.ids.length === AGENT_STREAM_TOOL_LIMITS.subagents,
      "the list at its cap",
    )
    for (let index = 0; index < count; index += 1) {
      fed(
        chainRow(`result-${index}`, `call-${index}`, count + index, {
          message: {
            content: [{ content: "Done.", tool_use_id: callOf(index), type: "tool_result" }],
            role: "user",
          },
          toolUseResult: { agentId: agentOf(index), status: "completed" },
          type: "user",
        }),
      )
    }
    // The records publish a change they schedule on the next microtask.
    await Promise.resolve()
    const last = lists.at(-1)
    expect(last?.ids).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents)
    expect(last?.omitted).toBe(1)
    expect(lists.map(({ omitted }) => omitted ?? 0).every((omitted) => omitted <= 1)).toBe(true)
  } finally {
    records.stop()
  }
})
