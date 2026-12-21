/**
 * The tasks a Claude Code session's subagent creates in the session's one to-do list: a
 * subagent's rows carry no record of the task a create made, so the session's records look it up
 * in Claude Code's task store, one create after another. Driven through the records over a
 * constructed session and task store.
 */
import { expect, test } from "bun:test"
import { mkdir, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_PROTOCOL,
  type AgentStreamPlan,
  type AgentStreamSubagent,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import {
  BACKGROUND_AGENT,
  BACKGROUND_CALL,
  backgroundChildRow,
  chainRow,
  jsonl,
  type Row,
} from "./agent-stream-claude-records-harness"
import { SESSION } from "./agent-stream-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-subagent-tasks-")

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
      adapterPage: (sessionID, messages) => ({
        page: { frames: [], kind: "history", session_id: sessionID, v: AGENT_STREAM_PROTOCOL },
        start: messages.length,
      }),
      mintCursor: () => undefined,
      redrawCall: () => {},
      redrawResult: () => {},
      reviseEvent: () => {},
      setPlan: (_subject, plan) => void plans.push(plan),
      setSubagents: (_subject, subagents) => {
        lists.push(subagents)
        return []
      },
    },
    readThrough,
    sessionId: SESSION,
    warn: (text) => void warnings.push(text),
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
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
  // The child's file is written whole before it is followed, and one read hands over all its rows,
  // so a list that counts `count` calls of the child comes after their results too.
  const created = (count: number) => lists.at(-1)?.[0]?.toolCount === count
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
