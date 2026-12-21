/**
 * What a Claude Code session's own records add to its live view: each call's kind, title and
 * views, the one to-do list its task tools and its subagent's keep, its subagent and the
 * subagent's own transcript. Driven through the stream's runner over a real Claude Code 2.1.310
 * session (`./fixtures/claude-2.1.310-tasks`, recorded in the session that step 1 of the live
 * view's design read): the session keeps three tasks, starts one subagent that runs `date`,
 * creates a fourth task and closes it, and closes its own three. The fixture keeps the rows of the
 * session's chain and the subagent's, each attachment row cut to its type, which is all it needs
 * there, Claude Code's task store and the subagent's meta file.
 */
import { expect, jest, test } from "bun:test"
import { appendFile, cp, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamPart,
  type AgentStreamPlanEntry,
  type AgentStreamReplay,
  type AgentStreamSubagent,
} from "@legion/contracts"
import { turnsUntil } from "@legion/test-fixtures/fake-clock"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModEvent } from "../hooks/mod-protocol"
import { AGENT_STREAM_HELD_ROW_MS } from "../src/claude-placement"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import { claudeToolDescriber, firstLine } from "../src/claude-tool-kinds"
import {
  blocks,
  chainRow,
  finalResponse,
  jsonl,
  PROJECT,
  type Row,
  recordedRows,
  replayNaming,
  toolResults,
} from "./agent-stream-claude-records-harness"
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
/** The subagent's create, written in the same response as its Bash call, after it. */
const CHILD_CREATE = "toolu_01Le5sKx3pAt6xYFYQAvbZGa"
const CHILD_UPDATE = "toolu_01RQi35CFoDUrsnXYyGoCivQ"

type ToolCallPart = Extract<AgentStreamPart, { type: "tool-call" }>

const transcriptFile = (configDir: string): string =>
  join(configDir, "projects", PROJECT, `${SESSION_ID}.jsonl`)
const subagentFile = (configDir: string, suffix: string): string =>
  join(configDir, "projects", PROJECT, SESSION_ID, "subagents", `agent-${AGENT}${suffix}`)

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

const callRow = (id: string) => (row: Row) =>
  blocks(row).some((block) => block["type"] === "tool_use" && block["id"] === id)
const resultRow = (id: string) => (row: Row) =>
  blocks(row).some((block) => block["type"] === "tool_result" && block["tool_use_id"] === id)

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

function toolCalls(frames: readonly AgentStreamFrame[]): Map<string, ToolCallPart> {
  const calls = new Map<string, ToolCallPart>()
  for (const frame of frames) {
    if (frame.kind !== "message") continue
    for (const part of frame.message.parts)
      if (part.type === "tool-call") calls.set(part.toolCallId, part)
  }
  return calls
}

test("a taken-up 2.1.310 session draws each call by its kind and pins its task store's list and its subagent", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const rows = await recordedRows(transcriptFile(configDir))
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
    expect(child).toEqual({
      activity: "Done! Here's what I completed:",
      agent: "general-purpose",
      endedAt: rowTime(rows, resultRow(AGENT_CALL)),
      id: AGENT,
      startedAt: rowTime(rows, callRow(AGENT_CALL)),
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
      replay = await replayNaming(live, `_INBOX.replay-${attempt++}`, SESSION_ID)
      return (
        (toolResults(replay.frames).get(LAST_UPDATE)?.view?.kind ?? "") === "plan" &&
        JSON.stringify(toolResults(replay.frames).get(LAST_UPDATE)?.view).includes("check date")
      )
    }, "the last update's whole list")
    const frames = replay?.frames ?? []
    const calls = toolCalls(frames)
    expect(calls.get(TOOL_SEARCH)).toMatchObject({
      kind: "other",
      startedAt: rowTime(rows, callRow(TOOL_SEARCH)),
      status: "in_progress",
    })
    expect(calls.get(TOOL_SEARCH)?.title).toBe("ToolSearch")
    expect(calls.get(FIRST_CREATE)).toMatchObject({
      kind: "plan",
      startedAt: rowTime(rows, callRow(FIRST_CREATE)),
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
        changes: [{ content: "Read a.txt", to: "pending" }],
        kind: "plan",
        plan: {
          entries: [
            { activeForm: "Reading a.txt", content: "Read a.txt", id: "1", status: "pending" },
          ],
        },
      },
    })
    // A replay draws each update with what it changed in the list before it, read from the
    // updates before it, so a page that lacks the earlier list still says what changed.
    expect(results.get(LAST_UPDATE)?.view).toEqual({
      changes: [{ content: "Report the findings", from: "in_progress", to: "completed" }],
      kind: "plan",
      plan: { entries: stored },
    })
    // The call's row keeps its child's title, kind, state and cursor once the child leaves the
    // frame.
    expect<unknown>(results.get(AGENT_CALL)?.view).toEqual({
      children: [AGENT],
      kind: "subagent",
      started: [
        {
          agent: "general-purpose",
          id: AGENT,
          state: "completed",
          title: "Print the date and create a task",
          transcript: child?.transcript,
        },
      ],
    })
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

test("a subagent's transcript cursor pages its own rows, each call from its own row's time, and a forged cursor gets no page", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const childRows = await recordedRows(subagentFile(configDir, ".jsonl"))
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
    // The Bash call and the create share one response, each written in a row of its own.
    expect(toolCalls(page.frames).get(CHILD_BASH)).toMatchObject({
      startedAt: rowTime(childRows, callRow(CHILD_BASH)),
      title: "Print today's date",
      view: { command: "date", kind: "execute" },
    })
    expect(toolCalls(page.frames).get(CHILD_CREATE)?.startedAt).toBe(
      rowTime(childRows, callRow(CHILD_CREATE)),
    )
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

// Claude Code runs this subagent in the foreground: its call's result, which Claude Code writes as
// the subagent returns, is its end, and neither its final response nor its meta file's `finished`
// ends it.
test("a subagent runs from its meta file and its rows, reads running past its final response, and ends with its call's result", async () => {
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
    // The records read again a meta file that names no kind of agent, so the later one that says
    // the subagent finished is read too.
    const { agentType, ...untyped } = meta
    await writeFile(
      subagentFile(configDir, ".meta.json"),
      JSON.stringify({ ...untyped, finished: false }),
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
        id: AGENT,
        state: "running",
        title: "Print the date and create a task",
        toolCallId: AGENT_CALL,
        toolCount: 2,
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

    // The subagent's final response does not end it, nor does its meta file's `finished`, which
    // Claude Code writes before its call's result.
    await appendFile(subagentFile(configDir, ".jsonl"), jsonl(childRows.slice(childFinal)))
    const lastWords = String(
      blocks(childRows.at(-1) ?? {}).find((block) => block["type"] === "text")?.["text"],
    )
    await waitFor(
      async () => lastSubagents(live)[0]?.activity === firstLine(lastWords),
      "the subagent's final response",
    )
    await writeFile(subagentFile(configDir, ".meta.json"), JSON.stringify(meta))
    await waitFor(
      async () => lastSubagents(live)[0]?.agent === agentType,
      "the meta file that says the subagent finished",
    )
    expect(lastSubagents(live)[0]).toMatchObject({ state: "running", toolCount: 4 })
    expect(lastSubagents(live)[0]?.endedAt).toBeUndefined()
    expect(lastSubagents(live)[0]).not.toHaveProperty("outcome")

    const agentResult = rows.find(resultRow(AGENT_CALL))?.["toolUseResult"] as Row | undefined
    expect(agentResult?.["status"]).toBe("completed")
    await appendFile(transcriptFile(configDir), jsonl(rows.slice(agentCall + 1, afterAgent + 1)))
    await waitFor(
      async () => stateFrames(live, "plan").at(-1)?.toolCallId === SECOND_STARTED,
      "the session's update after the call's result",
    )
    await waitFor(async () => lastSubagents(live)[0]?.state === "completed", "the call's result")
    expect(lastSubagents(live)[0]).toMatchObject({
      activity: firstLine(lastWords),
      endedAt: rowTime(rows, resultRow(AGENT_CALL)),
      toolCount: 4,
    })

    await appendFile(transcriptFile(configDir), jsonl(rows.slice(afterAgent + 1)))
    await waitFor(
      async () => stateFrames(live, "plan").at(-1)?.toolCallId === LAST_UPDATE,
      "the session's last update",
    )
    expect(stateFrames(live, "plan").at(-1)?.plan).toEqual({ entries: stored })
    expect(lastSubagents(live)[0]).toMatchObject({
      endedAt: rowTime(rows, resultRow(AGENT_CALL)),
      state: "completed",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A session taken up by a Claude Code process that started after the one that ran it: its
// subagent's call has no result, and its rows, its final response among them, and its meta file
// say nothing of an end Claude Code recorded, so the subagent ended with the earlier process, as
// incomplete, at that process's end, and leaves the frame at the session's next turn.
test("a subagent of an earlier process that no record of Claude Code's ended reads incomplete, whatever its own rows say, ended where that process ended, and leaves at the next turn", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const recorded = await recordedRows(transcriptFile(configDir))
  const rows = recorded.slice(0, recorded.findIndex(resultRow(AGENT_CALL)))
  await writeFile(transcriptFile(configDir), jsonl(rows))
  const meta = JSON.parse(await readFile(subagentFile(configDir, ".meta.json"), "utf8")) as Row
  await writeFile(
    subagentFile(configDir, ".meta.json"),
    JSON.stringify({ ...meta, finished: false }),
  )
  const processStarted = rowTime(recorded, (row) => row === recorded.at(-1)) + 1
  const live = running(undefined, SESSION_ID, {
    transcript: { configDir, processStarted, sessionId: SESSION_ID },
  })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => lastSubagents(live).some((child) => child.toolCount === 4),
      "the subagent's rows",
    )
    expect(lastSubagents(live)).toMatchObject([{ id: AGENT, state: "incomplete" }])
    expect(lastSubagents(live)[0]).not.toHaveProperty("outcome")
    expect(lastSubagents(live)[0]?.endedAt).toBe(processStarted - 1)
    await appendFile(
      transcriptFile(configDir),
      jsonl([
        {
          isSidechain: false,
          message: { content: "Count the files too.", role: "user" },
          parentUuid: rows.at(-1)?.["uuid"],
          promptSource: "sdk",
          sessionId: SESSION_ID,
          timestamp: new Date(processStarted + 1_000).toISOString(),
          type: "user",
          uuid: "later-prompt",
        },
      ]),
    )
    await waitFor(async () => lastSubagents(live).length === 0, "the session's next turn")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A session taken up by a Claude Code process that started while its subagent's foreground `Bash`
// ran: the subagent ended with the earlier process, and so did that call, which has no result. Its
// own page reads the call incomplete, as the session's own call that started it does.
test("a subagent of an earlier process cut during its foreground Bash reads that call incomplete on its page", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const session = await recordedRows(transcriptFile(configDir))
  const rows = session.slice(0, session.findIndex(resultRow(AGENT_CALL)))
  const child = await recordedRows(subagentFile(configDir, ".jsonl"))
  const childRows = child.slice(0, child.findIndex(callRow(CHILD_BASH)) + 1)
  await writeFile(transcriptFile(configDir), jsonl(rows))
  await writeFile(subagentFile(configDir, ".jsonl"), jsonl(childRows))
  const live = running(undefined, SESSION_ID, {
    transcript: {
      configDir,
      processStarted:
        Math.max(
          rowTime(rows, (row) => row === rows.at(-1)),
          rowTime(childRows, (row) => row === childRows.at(-1)),
        ) + 1,
      sessionId: SESSION_ID,
    },
  })
  const calls = childRows.flatMap(blocks).filter((block) => block["type"] === "tool_use").length
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => lastSubagents(live)[0]?.toolCount === calls,
      "the subagent's Bash call",
    )
    expect(lastSubagents(live)[0]?.state).toBe("incomplete")

    await live.control(
      SESSION_ID,
      historyRequest(lastSubagents(live)[0]?.transcript ?? ""),
      "_INBOX.child",
    )
    await waitFor(async () => live.answered("_INBOX.child") !== undefined, "the subagent's page")
    const page = live.answered("_INBOX.child") as AgentStreamHistoryPage
    expect(toolCalls(page.frames).get(CHILD_BASH)?.status).toBe("incomplete")
    const replay = await replayNaming(live, "_INBOX.cut", SESSION_ID)
    expect(toolCalls(replay.frames).get(AGENT_CALL)?.status).toBe("incomplete")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// The recorded session's one turn closes every task and ends its subagent. Both stay pinned through
// that turn; the prompt of the next one takes the done list and the ended subagent off the frames,
// live and for a process that takes the session up after it, and the subagent's call keeps its row.
test("the session's next turn takes its done list and its ended subagent off the frames, live and after a reload, and the subagent's call keeps its last state", async () => {
  const configDir = temp()
  await cp(RECORDED, configDir, { recursive: true })
  const rows = await recordedRows(transcriptFile(configDir))
  const stored = await storedList()
  const last = rows.at(-1)
  const nextTurn = {
    isSidechain: false,
    message: { content: "What did you find?", role: "user" },
    parentUuid: last?.["uuid"],
    promptSource: "sdk",
    sessionId: SESSION_ID,
    timestamp: new Date(Date.parse(String(last?.["timestamp"])) + 1_000).toISOString(),
    turnOrigin: "sdk",
    type: "user",
    uuid: "0b7a3f8e-5d0c-4d1e-9a2b-3c4d5e6f7a8b",
  }
  const live = running(undefined, SESSION_ID, { transcript: { configDir, sessionId: SESSION_ID } })
  try {
    await live.control(SESSION_ID, watchRequest)
    await waitFor(
      async () =>
        stateFrames(live, "plan").at(-1)?.toolCallId === LAST_UPDATE &&
        lastSubagents(live)[0]?.state === "completed",
      "the turn's done list and its ended subagent",
    )
    expect(stateFrames(live, "plan").at(-1)?.plan).toEqual({ entries: stored })

    await appendFile(transcriptFile(configDir), jsonl([nextTurn]))
    await waitFor(
      async () =>
        stateFrames(live, "plan").at(-1)?.plan.entries.length === 0 &&
        stateFrames(live, "subagents").at(-1)?.subagents.length === 0,
      "the next turn's frames",
      () => JSON.stringify([stateFrames(live, "plan").at(-1), lastSubagents(live)]),
    )
    expect(stateFrames(live, "plan").at(-1)).not.toHaveProperty("toolCallId")
    const replay = await replayNaming(live, "_INBOX.next-turn", SESSION_ID)
    expect(toolResults(replay.frames).get(AGENT_CALL)?.view).toMatchObject({
      started: [{ id: AGENT, state: "completed", title: "Print the date and create a task" }],
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  const reloaded = running(undefined, SESSION_ID, {
    transcript: { configDir, sessionId: SESSION_ID },
  })
  try {
    await reloaded.control(SESSION_ID, watchRequest)
    await waitFor(
      async () => stateFrames(reloaded, "plan").length > 0,
      "the taken-up session's list",
    )
    const replay = await replayNaming(reloaded, "_INBOX.reloaded", SESSION_ID)
    expect(replay.frames.find((frame) => frame.kind === "plan")).toMatchObject({
      plan: { entries: [] },
    })
    expect(replay.frames.find((frame) => frame.kind === "subagents")).toMatchObject({
      subagents: [],
    })
  } finally {
    reloaded.runner.stop()
    reloaded.mod.close()
  }
})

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
