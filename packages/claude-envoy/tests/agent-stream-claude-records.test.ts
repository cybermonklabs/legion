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
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamPart,
  type AgentStreamPlanEntry,
  type AgentStreamReplay,
  type AgentStreamSubagent,
  type AgentStreamToolResult,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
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

async function replayNaming(live: Running, reply: string): Promise<AgentStreamReplay> {
  await live.control(
    SESSION_ID,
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
    expect(calls.get(TOOL_SEARCH)?.title).toBeUndefined()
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

test("a background subagent runs once its rows grow and ends with its task notification", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const call = "toolu_background"
  const agentId = "a0123456789abcdef"
  const rows = [
    chainRow("prompt", null, 0, { message: { content: "start one", role: "user" }, type: "user" }),
    chainRow("call", "prompt", 10, {
      message: {
        content: [
          {
            id: call,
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
        content: [{ content: "launched", tool_use_id: call, type: "tool_result" }],
        role: "user",
      },
      toolUseResult: { agentId, status: "async_launched" },
      type: "user",
    }),
  ]
  const child = (offset: number, uuid: string, fields: Row): Row => ({
    agentId,
    isSidechain: true,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  })
  const answer = (offset: number, uuid: string, text: string): Row =>
    child(offset, uuid, {
      message: {
        content: [{ text, type: "text" }],
        id: `msg_${uuid}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    })
  const childFile = join(project, SESSION, "subagents", `agent-${agentId}.jsonl`)
  await mkdir(dirname(childFile), { recursive: true })
  await writeFile(join(project, `${SESSION}.jsonl`), jsonl(rows))
  await writeFile(
    childFile,
    jsonl([
      child(30, "child-prompt", { message: { content: "watch", role: "user" }, type: "user" }),
      answer(40, "child-reading", "Reading the build log."),
    ]),
  )
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  const subagents = () =>
    live
      .frames(SESSION)
      .filter((frame) => frame.kind === "subagents")
      .at(-1)?.subagents ?? []
  try {
    await live.control(SESSION, watchRequest)
    // Read as the session is taken up, the child has no end record: until a row of its own
    // reaches this process, it is no child this process saw run.
    await waitFor(
      async () => subagents()[0]?.activity === "Reading the build log.",
      "the taken-up background subagent",
    )
    expect(subagents()).toMatchObject([
      { id: agentId, state: "incomplete", title: "Watch the build", toolCallId: call },
    ])
    await appendFile(childFile, jsonl([answer(45, "child-answer", "The build passed.")]))
    await waitFor(
      async () => subagents()[0]?.activity === "The build passed.",
      "the running background subagent",
    )
    expect(subagents()[0]?.state).toBe("running")
    await appendFile(
      join(project, `${SESSION}.jsonl`),
      jsonl([
        chainRow("notified", "launched", 50, {
          message: {
            content: [
              "<task-notification>",
              `<task-id>${agentId}</task-id>`,
              `<tool-use-id>${call}</tool-use-id>`,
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
