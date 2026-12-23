/**
 * The subagents a Claude Code session starts past the most a `subagents` frame lists: the records
 * let go of a child and count it once, and a child they let go of while it ran counts as running,
 * and holds its call in progress, until a record of its end or the end of the session's process.
 * Driven through the records over constructed sessions.
 */
import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { AGENT_STREAM_PROTOCOL, AGENT_STREAM_TOOL_LIMITS } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import { chainRow, jsonl, type Row } from "./agent-stream-claude-records-harness"
import { SESSION } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-subagent-cap-")

/**
 * The records of a session, caught up on an empty transcript, whose calls start one subagent more
 * than a `subagents` frame lists, each found by its meta file, and whose calls' results then end
 * each of them: so the records let go of the oldest, and count it. Each list the publisher is
 * handed, with its counts.
 */
async function endedPastTheCap() {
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
  const lists: {
    readonly ids: readonly string[]
    readonly omitted: number | undefined
    readonly runningOmitted: number | undefined
  }[] = []
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    pollMs: 20,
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
      setSubagents: (_subject, list, omitted, runningOmitted) => {
        lists.push({ ids: list.map(({ id }) => id), omitted, runningOmitted })
        return []
      },
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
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
  } catch (error) {
    records.stop()
    throw error
  }
  return { fed, lists, records }
}

// A meta file is read at each poll while its child's call runs, and the call's result joins the
// call to its child: neither finds again a child the records forgot past the cap.
test("a subagent forgotten past the cap is linked again by neither its meta file nor its call's result, and is counted once", async () => {
  const { lists, records } = await endedPastTheCap()
  try {
    const last = lists.at(-1)
    expect(last?.ids).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents)
    expect(last?.omitted).toBe(1)
    expect(lists.map(({ omitted }) => omitted ?? 0).every((omitted) => omitted <= 1)).toBe(true)
  } finally {
    records.stop()
  }
})

// A child left out past the cap that has ended leaves the frame's count at the session's next
// turn, as each child the frame lists leaves its list, so no count of ended children stays.
test("once every subagent past the cap has ended, the session's next turn takes each from the frame and the one left out from its count", async () => {
  const { fed, lists, records } = await endedPastTheCap()
  try {
    expect(lists.at(-1)).toMatchObject({ omitted: 1, runningOmitted: 0 })
    fed(
      chainRow("next", null, 10_000, {
        message: { content: "Count the files.", role: "user" },
        promptSource: "sdk",
        type: "user",
      }),
    )
    await waitFor(async () => lists.at(-1)?.ids.length === 0, "the next turn's list")
    expect(lists.at(-1)).toEqual({ ids: [], omitted: 0, runningOmitted: 0 })
  } finally {
    records.stop()
  }
})

const childOf = (index: number) => `a${index.toString(16).padStart(16, "0")}`
const launchOf = (index: number) => `toolu_left_out_${index}`
/** What a result's own row says, which `result` gives back for a call that started no work. */
const OWN = { status: "completed" } as const

/**
 * The records of a session, caught up on an empty transcript, that start one running subagent
 * more than a `subagents` frame lists, in order: so the records let go of the oldest, child 0,
 * while it runs. Each runs in the background where `background`, and the result of its call
 * launches it; else Claude Code runs each in the foreground, where its call's result is its end,
 * so none has a result yet and each is found by its meta file. Where `foundLate`, the records find
 * the session's transcript, and the folder of its subagents' files, only after that. Each list the
 * publisher is handed, with its counts, each result it is asked to draw again after the records
 * let go of child 0, and the messages of each page it is asked to draw.
 */
async function pastTheCap(background: boolean, foundLate = false) {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const subagents = join(project, SESSION, "subagents")
  await mkdir(subagents, { recursive: true })
  const lists: {
    readonly ids: readonly string[]
    readonly omitted: number | undefined
    readonly runningOmitted: number | undefined
  }[] = []
  const redrawn: string[] = []
  const paged: unknown[][] = []
  const records = new ClaudeSessionRecords({
    configDir,
    framesSubject: () => "frames",
    pollMs: 20,
    publisher: {
      adapterPage: (sessionID, messages) => {
        paged.push([...messages])
        return {
          page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
          start: messages.length,
        }
      },
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: (_subject, toolCallId) => void redrawn.push(toolCallId),
      reviseEvent: () => {},
      setPlan: () => {},
      setSubagents: (_subject, list, omitted, runningOmitted) => {
        lists.push({ ids: list.map(({ id }) => id), omitted, runningOmitted })
        return []
      },
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
  if (!foundLate) records.transcript(join(project, `${SESSION}.jsonl`))
  records.caughtUp()
  let atCap = 0
  for (let index = 0; index <= AGENT_STREAM_TOOL_LIMITS.subagents; index += 1) {
    if (index === AGENT_STREAM_TOOL_LIMITS.subagents) atCap = redrawn.length
    fed(
      chainRow(`call-${index}`, null, index, {
        message: {
          content: [
            {
              id: launchOf(index),
              input: {
                description: `Task ${index}`,
                prompt: "go",
                ...(background ? { run_in_background: true } : {}),
              },
              name: "Agent",
              type: "tool_use",
            },
          ],
          id: `msg_left_out_${index}`,
          role: "assistant",
        },
        type: "assistant",
      }),
    )
    if (background) {
      fed(
        chainRow(`result-${index}`, `call-${index}`, index, {
          message: {
            content: [{ content: "Launched.", tool_use_id: launchOf(index), type: "tool_result" }],
            role: "user",
          },
          toolUseResult: { agentId: childOf(index), isAsync: true, status: "async_launched" },
          type: "user",
        }),
      )
    } else {
      await writeFile(
        join(subagents, `agent-${childOf(index)}.meta.json`),
        JSON.stringify({ agentType: "general-purpose", toolUseId: launchOf(index) }),
      )
      // One meta file at a time, so the records find the children in the order of their calls.
      await waitFor(
        async () =>
          lists.at(-1)?.ids.includes(childOf(index)) === true || lists.at(-1)?.omitted === 1,
        `the meta file of child ${index}`,
      )
    }
  }
  await waitFor(async () => lists.at(-1)?.omitted === 1, "the oldest child left out")
  if (foundLate) records.transcript(join(project, `${SESSION}.jsonl`))
  const redrawnAtCap = redrawn.slice(atCap)
  redrawn.length = 0
  return { fed, lists, paged, records, redrawn, redrawnAtCap, subagents }
}

/** The task notification Claude Code hands the session as the background child `index` stops,
 *  at `offset`, with the summary `summary`. */
function stopped(index: number, offset: number, summary: string): Row {
  return chainRow(`notified-${offset}`, null, offset, {
    message: {
      content: [
        "<task-notification>",
        `<task-id>${childOf(index)}</task-id>`,
        "<status>completed</status>",
        `<summary>${summary}</summary>`,
        "</task-notification>",
      ].join("\n"),
      role: "user",
    },
    origin: { kind: "task-notification" },
    promptSource: "system",
    turnOrigin: "task_notification",
    type: "user",
  })
}

// The frame lists no child the records let go of, so no reader can take the end of one from the
// list: the frame counts those that run apart, and the call that started one reads as that count
// does. The child's rows are read no more, so only its notification's words tell a stop that
// waits on work of its own from its end.
test("a background subagent left out while it runs counts as running, and its call reads in progress, until its notification says it finished", async () => {
  const { fed, lists, records, redrawn } = await pastTheCap(true)
  try {
    expect(lists.at(-1)).toEqual({
      ids: Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents }, (_, index) =>
        childOf(index + 1),
      ),
      omitted: 1,
      runningOmitted: 1,
    })
    expect(records.result(launchOf(0), OWN)).toEqual({ status: "in_progress" })

    fed(stopped(0, 1_000, `Agent "Task 0" is waiting on its own background work`))
    // The records publish a change they schedule on the next microtask.
    await Promise.resolve()
    expect(lists.at(-1)?.runningOmitted).toBe(1)
    expect(records.result(launchOf(0), OWN)).toEqual({ status: "in_progress" })
    expect(redrawn).toEqual([])

    fed(stopped(0, 2_000, `Agent "Task 0" finished`))
    await waitFor(async () => lists.at(-1)?.runningOmitted === 0, "the left-out child's end")
    expect(lists.at(-1)?.omitted).toBe(1)
    expect(records.result(launchOf(0), OWN)).toEqual({
      endedAt: Date.parse("2026-12-18T09:00:02.000Z"),
      status: "completed",
    })
    expect(redrawn).toEqual([launchOf(0)])
  } finally {
    records.stop()
  }
})

// Claude Code records no time for its process's end, so the work it ran ends when the session's
// events end, its calls with it.
test("a background subagent left out while it runs, a kept one, and their calls read incomplete, ended when the session's process ended, with no record of their end", async () => {
  const { lists, records } = await pastTheCap(true)
  try {
    expect(lists.at(-1)).toMatchObject({ omitted: 1, runningOmitted: 1 })
    const endedAt = Date.parse("2026-12-18T09:00:05.000Z")
    records.ended(endedAt)
    expect(lists.at(-1)).toMatchObject({ omitted: 1, runningOmitted: 0 })
    expect(records.result(launchOf(0), OWN)).toEqual({ endedAt, status: "incomplete" })
    expect(records.result(launchOf(1), OWN)).toEqual({ endedAt, status: "incomplete" })
  } finally {
    records.stop()
  }
})

// The row of the call that started a child keeps it once the records let go of it past the cap,
// as that row showed it then, in the state the work still gives it: so a replay or a page still
// draws it, and the cap leaves that row as it was drawn.
test("a background subagent left out past the cap keeps its row on the call that started it, which the cap does not draw again", async () => {
  const { records, redrawnAtCap } = await pastTheCap(true)
  try {
    expect(records.startedChild(childOf(0))).toEqual({
      id: childOf(0),
      state: "running",
      title: "Task 0",
    })
    expect(redrawnAtCap).not.toContain(launchOf(0))
  } finally {
    records.stop()
  }
})

// A child the records let go of past the cap keeps its page: a cursor of its own rows still reads
// its file, which the records kept as they let go of it, and no other child's.
test("a background subagent left out past the cap keeps the page of its own rows", async () => {
  const { paged, records, subagents } = await pastTheCap(true)
  const childRow = (uuid: string, offset: number, fields: Row): Row => ({
    agentId: childOf(0),
    isSidechain: true,
    sessionId: SESSION,
    timestamp: new Date(Date.parse("2026-12-18T09:00:00.000Z") + offset).toISOString(),
    uuid,
    ...fields,
  })
  try {
    await writeFile(
      join(subagents, `agent-${childOf(0)}.jsonl`),
      jsonl([
        childRow("child-prompt", 100, { message: { content: "go", role: "user" }, type: "user" }),
        childRow("child-answer", 200, {
          message: {
            content: [{ text: "Working on Task 0.", type: "text" }],
            id: "msg_child_0",
            role: "assistant",
          },
          type: "assistant",
        }),
      ]),
    )
    expect(await records.answerCursor(SESSION, `s:${childOf(0)}`)).toBeDefined()
    expect(paged.at(-1)).toMatchObject([
      { content: [{ text: "go", type: "text" }], role: "user" },
      { content: [{ text: "Working on Task 0.", type: "text" }], role: "assistant" },
    ])
    expect(await records.answerCursor(SESSION, "s:a0000000000000fff")).toBeUndefined()
  } finally {
    records.stop()
  }
})

// The records can let go of a child before they find the folder its file lies in.
test("a background subagent left out past the cap before the records found the session's transcript keeps the page of its own rows once they find it", async () => {
  const { records, subagents } = await pastTheCap(true, true)
  try {
    await writeFile(
      join(subagents, `agent-${childOf(0)}.jsonl`),
      jsonl([
        {
          agentId: childOf(0),
          isSidechain: true,
          message: { content: "go", role: "user" },
          sessionId: SESSION,
          timestamp: "2026-12-18T09:00:00.100Z",
          type: "user",
          uuid: "child-prompt",
        },
      ]),
    )
    expect(await records.answerCursor(SESSION, `s:${childOf(0)}`)).toBeDefined()
  } finally {
    records.stop()
  }
})

// Claude Code writes a foreground child's call's result as the child returns, and the records read
// it as that child's end also for a child they let go of while it ran.
test("a foreground subagent left out while it runs counts as running until its call's result", async () => {
  const { fed, lists, records } = await pastTheCap(false)
  try {
    expect(lists.at(-1)).toMatchObject({ omitted: 1, runningOmitted: 1 })
    expect(lists.at(-1)?.ids).not.toContain(childOf(0))
    expect(records.result(launchOf(0), OWN)).toEqual({ status: "in_progress" })
    fed(
      chainRow("result-0", "call-0", 3_000, {
        message: {
          content: [{ content: "Done.", tool_use_id: launchOf(0), type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: childOf(0), status: "completed" },
        type: "user",
      }),
    )
    await waitFor(async () => lists.at(-1)?.runningOmitted === 0, "the left-out child's end")
    expect(lists.at(-1)?.omitted).toBe(1)
    expect(records.result(launchOf(0), OWN)).toEqual({
      endedAt: Date.parse("2026-12-18T09:00:03.000Z"),
      status: "completed",
    })
  } finally {
    records.stop()
  }
})
