/**
 * The background jobs of a Claude Code session and of its subagents, mapped onto the session's
 * work from real Claude Code 2.1.310 sessions (`./fixtures/claude-2.1.310-taskstop`, recorded for
 * these tests), each of whose fixtures holds only user, assistant and queue-operation rows, the
 * `queued_command` attachment of a notice delivered mid-turn and a subagent's meta file. A command
 * run with `run_in_background` and a `Monitor`'s watch start a job with their call's result; a
 * `TaskStop` call that names the job's task ends it, incomplete, once a result that is no error
 * answers the call, since Claude Code writes no notice of such a stop; a `TaskStop` call that
 * stops a background subagent ends nothing itself, since Claude Code's notice of that stop does;
 * and a subagent's end ends the jobs its own calls started. Driven through the session's records,
 * each recorded row of the session's fed in order and each of the subagent's written to its file.
 */
import { expect, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import { AGENT_STREAM_PROTOCOL, type AgentStreamSubagent } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import {
  blocks,
  jsonl,
  PROJECT,
  type Row,
  recordedRows,
} from "./agent-stream-claude-records-harness"
import { waitFor } from "./channel-session-harness"

const temp = temporaryDirectories("claude-background-jobs-")

const TASKSTOP = join(import.meta.dir, "fixtures", "claude-2.1.310-taskstop")

/** Case a: the session runs `sleep 611` with `run_in_background`, then stops it with `TaskStop`. */
const CASE_A = {
  call: "toolu_01YQgcr3dj6gx25dhoNDtP2q",
  session: "26d4b964-22c4-44c5-837d-8c307b525cb3",
}
const STOP_A = "toolu_01W5JDMaf1XNTHDnUKLNvW93"
/** Case b: the session watches `sleep 622` with a `Monitor`, then stops it with `TaskStop`. */
const CASE_B = {
  call: "toolu_01SLSzxinKh5vupWtuq6oyvy",
  session: "7c1e5bd2-8070-444e-948a-1c71e45eb78b",
}
const STOP_B = "toolu_01WHsMkEcX2qde2mxoZpNhx1"
/** Case c: the session starts a subagent in the background, which runs `sleep 633` with
 *  `run_in_background`, stops it with `TaskStop` and replies; the session is told it finished. */
const SESSION_C = "c3f3e415-fbb2-4a71-8dcb-9bc21510d4e4"
const CHILD_C = "a3785c83e2b21c008"
const LAUNCH_C = "toolu_01CAFxM82zCe89PbcnAsKzVR"
const COMMAND_C = "toolu_01UhCDiQR2wqBk7K49aFUVAc"
const STOP_C = "toolu_01Srb8FP1YGx4y7LzFUNzppy"
/** Case d: the session runs `sleep 644` in the background and watches `sleep 655`, then stops the
 *  command and then the watch, each with a `TaskStop` of its own. */
const SESSION_D = "6b47e90a-0120-446c-84c2-a4fe2da18b6c"
const COMMAND_D = "toolu_017DUtyVfxnJfWtk4QGtuc78"
const WATCH_D = "toolu_01KZQ9KwZGsguVUFNEAQT8XR"
const STOP_COMMAND_D = "toolu_013Ne5F4ZVcERkFAAoYFXA1Q"
const STOP_WATCH_D = "toolu_01DnKXr7FGGDFVpsdD6wKizG"
/** Case f: the session starts a subagent in the background, which runs a 30 s command in the
 *  foreground, stops the subagent with `TaskStop` while that command runs, then runs a 20 s
 *  command of its own. */
const SESSION_F = "3f5057ae-4ac0-472d-a6cd-08d6e11efc7d"
const CHILD_F = "a3f3395e55ef4f1f4"
const LAUNCH_F = "toolu_012nSY7cEixtoXJZfMghQek5"
const COMMAND_F = "toolu_017qMAjm23LBKevmjqUBwTfJ"
const STOP_F = "toolu_01CtaXdMYuPXLiptJo3PMbwQ"

const caseFile = (name: string, session: string, child?: string): string =>
  join(
    TASKSTOP,
    name,
    "projects",
    PROJECT,
    child === undefined ? `${session}.jsonl` : join(session, "subagents", `agent-${child}`),
  )

const timeOfRow = (row: Row | undefined): number => Date.parse(String(row?.["timestamp"]))

const resultRow = (id: string) => (row: Row) =>
  blocks(row).some((block) => block["type"] === "tool_result" && block["tool_use_id"] === id)

/**
 * The records of the recorded session `session`, caught up on its empty transcript, so that each
 * row fed to them is one this process watched Claude Code write; each result the publisher is
 * asked to draw again, and each list of subagents it is handed.
 */
async function watched(session: string) {
  const configDir = temp()
  const project = join(configDir, "projects", PROJECT)
  const subagents = join(project, session, "subagents")
  await mkdir(subagents, { recursive: true })
  const redrawn: string[] = []
  const lists: (readonly AgentStreamSubagent[])[] = []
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
      redrawResult: (_subject, toolCallId) => void redrawn.push(toolCallId),
      setPlan: () => {},
      setSubagents: (_subject, list) => {
        lists.push(list)
        return []
      },
    },
    sessionId: session,
    warn: () => {},
  })
  records.transcript(join(project, `${session}.jsonl`))
  records.caughtUp()
  const fed = (...rows: Row[]) => {
    for (const row of rows) records.row(row, { length: 0, start: 0 })
  }
  return { fed, lists, records, redrawn, subagents }
}

// Claude Code answers a command it runs in the background, or a watch, at once with its task
// (`backgroundTaskId`, `taskId`), and writes no notice where a `TaskStop` call stops it: the
// call's result is the only record of that end, which says nothing of how the work went.
test.each([
  ["case-a", "a background command", CASE_A, STOP_A],
  ["case-b", "a Monitor's watch", CASE_B, STOP_B],
] as const)(
  "from a fixture of user, assistant and queue-operation rows (%s), %s of the session's reads in progress until the result of the TaskStop that names its task, and incomplete from then, drawn again",
  async (name, _kind, started, stop) => {
    const rows = await recordedRows(caseFile(name, started.session))
    const stopped = rows.findIndex(resultRow(stop))
    const { fed, records, redrawn } = await watched(started.session)
    try {
      fed(...rows.slice(0, stopped))
      expect(records.resultStatus(started.call)).toEqual({ status: "in_progress" })
      const drawn = redrawn.length
      fed(...rows.slice(stopped))
      expect(records.resultStatus(started.call)).toEqual({
        endedAt: timeOfRow(rows[stopped]),
        status: "incomplete",
      })
      expect(redrawn.slice(drawn)).toEqual([started.call])
    } finally {
      records.stop()
    }
  },
)

// A task another agent or a person stopped is notified with the status `killed` or `stopped`,
// which, like an owner's `TaskStop`, says nothing of how its work went; one that failed says so.
// The notification here stands where case a's session stopped its command itself.
test.each([
  ["killed", "incomplete"],
  ["stopped", "incomplete"],
  ["failed", "failed"],
] as const)(
  "from a fixture of user, assistant and queue-operation rows, a background command of the session's that a notification with the status %s names ends %s at that notification",
  async (status, ended) => {
    const rows = await recordedRows(caseFile("case-a", CASE_A.session))
    const stopCall = rows.findIndex((row) => blocks(row).some((block) => block["id"] === STOP_A))
    const notified: Row = {
      isSidechain: false,
      message: {
        content: [
          "<task-notification>",
          "<task-id>b43tv8byo</task-id>",
          `<tool-use-id>${CASE_A.call}</tool-use-id>`,
          `<status>${status}</status>`,
          '<summary>Background command "sleeper-a" was stopped</summary>',
          "</task-notification>",
        ].join("\n"),
        role: "user",
      },
      origin: { kind: "task-notification", producer: "session-task" },
      parentUuid: rows[stopCall - 1]?.["uuid"] ?? null,
      promptSource: "system",
      sessionId: CASE_A.session,
      timestamp: rows[stopCall]?.["timestamp"],
      turnOrigin: "task_notification",
      type: "user",
      uuid: "notified",
    }
    const { fed, records } = await watched(CASE_A.session)
    try {
      fed(...rows.slice(0, stopCall))
      expect(records.resultStatus(CASE_A.call)).toEqual({ status: "in_progress" })
      fed(notified)
      expect(records.resultStatus(CASE_A.call)).toEqual({
        endedAt: timeOfRow(notified),
        status: ended,
      })
    } finally {
      records.stop()
    }
  },
)

test("from a fixture of user, assistant and queue-operation rows, a TaskStop whose result is an error ends nothing", async () => {
  const rows = await recordedRows(caseFile("case-a", CASE_A.session))
  const stopped = rows.findIndex(resultRow(STOP_A))
  const refused = rows.map((row, index) =>
    index === stopped
      ? {
          ...row,
          message: {
            content: [
              {
                content: "<tool_use_error>No task found with ID: b43tv8byo</tool_use_error>",
                is_error: true,
                tool_use_id: STOP_A,
                type: "tool_result",
              },
            ],
            role: "user",
          },
          toolUseResult: "Error: No task found with ID: b43tv8byo",
        }
      : row,
  )
  const { fed, records } = await watched(CASE_A.session)
  try {
    fed(...refused)
    expect(records.resultStatus(CASE_A.call)).toEqual({ status: "in_progress" })
  } finally {
    records.stop()
  }
})

test("from a fixture of user, assistant and queue-operation rows, two TaskStop calls of one session each end the job their own task_id names, at their own result", async () => {
  const rows = await recordedRows(caseFile("case-d", SESSION_D))
  const firstStop = rows.findIndex(resultRow(STOP_COMMAND_D))
  const secondStop = rows.findIndex(resultRow(STOP_WATCH_D))
  const { fed, records } = await watched(SESSION_D)
  try {
    fed(...rows.slice(0, firstStop))
    expect(records.resultStatus(COMMAND_D)).toEqual({ status: "in_progress" })
    expect(records.resultStatus(WATCH_D)).toEqual({ status: "in_progress" })
    fed(...rows.slice(firstStop, secondStop))
    expect(records.resultStatus(COMMAND_D)).toEqual({
      endedAt: timeOfRow(rows[firstStop]),
      status: "incomplete",
    })
    expect(records.resultStatus(WATCH_D)).toEqual({ status: "in_progress" })
    fed(...rows.slice(secondStop))
    expect(records.resultStatus(WATCH_D)).toEqual({
      endedAt: timeOfRow(rows[secondStop]),
      status: "incomplete",
    })
  } finally {
    records.stop()
  }
})

/**
 * Case c's records, its subagent running in this process: the session's rows of the call that
 * starts the subagent, the subagent's rows `childRows` (case c's own, or a test's change of them)
 * written to its file up to the result of the subagent's `Bash` call, and the subagent's newest
 * entry of each list the records hand on.
 */
async function caseC(childRows: readonly Row[]) {
  const rows = await recordedRows(caseFile("case-c", SESSION_C))
  const launched = rows.findIndex(resultRow(LAUNCH_C))
  const started = childRows.findIndex(resultRow(COMMAND_C))
  const watching = await watched(SESSION_C)
  const childFile = join(watching.subagents, `agent-${CHILD_C}.jsonl`)
  await writeFile(
    join(watching.subagents, `agent-${CHILD_C}.meta.json`),
    await readFile(caseFile("case-c", SESSION_C, `${CHILD_C}.meta.json`)),
  )
  await writeFile(childFile, jsonl(childRows.slice(0, started + 1)))
  watching.fed(...rows.slice(0, launched + 1))
  const child = () => watching.lists.at(-1)?.find(({ id }) => id === CHILD_C)
  return { ...watching, child, childFile, launched, rows }
}

// Case c: a subagent's rows carry no `toolUseResult`, so its command's task is read from the words
// Claude Code writes in that command's result, "Command running in background with ID: <id>.";
// the subagent's `TaskStop` names that task and leaves the command incomplete, which the
// subagent's end does not change. Claude Code then tells the session that the subagent
// "finished", which alone ends it: its final response does not.
test("from a fixture of user, assistant and queue-operation rows, a background subagent's TaskStop ends the command its result's words named as incomplete, and the subagent runs past its final response until Claude Code says it finished", async () => {
  const childRows = await recordedRows(caseFile("case-c", SESSION_C, `${CHILD_C}.jsonl`))
  const stopped = childRows.findIndex(resultRow(STOP_C))
  const { child, childFile, fed, launched, records, rows } = await caseC(childRows)
  try {
    await waitFor(
      async () => child()?.recentCalls?.some(({ toolName }) => toolName === "Bash") === true,
      "the subagent's command",
    )
    expect(records.resultStatus(COMMAND_C)).toEqual({ status: "in_progress" })
    expect(child()).toMatchObject({
      recentCalls: [{ toolName: "ToolSearch" }, { status: "in_progress", toolName: "Bash" }],
      state: "running",
    })

    await appendFile(
      childFile,
      jsonl(childRows.slice(childRows.findIndex(resultRow(COMMAND_C)) + 1, stopped + 1)),
    )
    await waitFor(
      async () => records.resultStatus(COMMAND_C)?.status === "incomplete",
      "the command the subagent's TaskStop ends",
    )
    const stop = { endedAt: timeOfRow(childRows[stopped]), status: "incomplete" } as const
    expect(records.resultStatus(COMMAND_C)).toEqual(stop)

    await appendFile(childFile, jsonl(childRows.slice(stopped + 1)))
    await waitFor(async () => child()?.activity === "CHILD-DONE", "the subagent's final response")
    expect(child()?.state).toBe("running")
    expect(records.resultStatus(LAUNCH_C)).toEqual({ status: "in_progress" })

    fed(...rows.slice(launched + 1))
    const notified = rows.find(
      (row) => (row["origin"] as Row | undefined)?.["kind"] === "task-notification",
    )
    await waitFor(
      async () => child()?.state === "completed",
      "the subagent Claude Code says finished",
    )
    expect(child()).toMatchObject({ endedAt: timeOfRow(notified), outcome: "CHILD-DONE" })
    expect(records.resultStatus(LAUNCH_C)).toEqual({
      endedAt: timeOfRow(notified),
      status: "completed",
    })
    expect(records.resultStatus(COMMAND_C)).toEqual(stop)
  } finally {
    records.stop()
  }
})

// Where a subagent's command's result names its task in no words Claude Code is known to write,
// the `TaskStop` that names the task finds no command: the command stays tied to the subagent, and
// ends as Claude Code's notification ends the subagent.
test("from a fixture of user, assistant and queue-operation rows whose start words are changed, a background subagent's command stays in progress past its TaskStop and ends with the subagent", async () => {
  const recorded = await recordedRows(caseFile("case-c", SESSION_C, `${CHILD_C}.jsonl`))
  const childRows = recorded.map((row) =>
    resultRow(COMMAND_C)(row)
      ? {
          ...row,
          message: {
            content: [
              {
                content: "Command started in the background as task bx4sqlv33.",
                is_error: false,
                tool_use_id: COMMAND_C,
                type: "tool_result",
              },
            ],
            role: "user",
          },
        }
      : row,
  )
  const { child, childFile, fed, launched, records, rows } = await caseC(childRows)
  try {
    await waitFor(
      async () => child()?.recentCalls?.some(({ toolName }) => toolName === "Bash") === true,
      "the subagent's command",
    )
    await appendFile(
      childFile,
      jsonl(childRows.slice(childRows.findIndex(resultRow(COMMAND_C)) + 1)),
    )
    await waitFor(async () => child()?.activity === "CHILD-DONE", "the subagent's final response")
    expect(records.resultStatus(COMMAND_C)).toEqual({ status: "in_progress" })
    const card = () => child()?.recentCalls?.find(({ toolName }) => toolName === "Bash")?.status
    expect(card()).toBe("in_progress")

    fed(...rows.slice(launched + 1))
    const notified = rows.find(
      (row) => (row["origin"] as Row | undefined)?.["kind"] === "task-notification",
    )
    await waitFor(
      async () => child()?.state === "completed",
      "the subagent Claude Code says finished",
    )
    expect(records.resultStatus(COMMAND_C)).toEqual({
      endedAt: timeOfRow(notified),
      status: "completed",
    })
    expect(card()).toBe("completed")
  } finally {
    records.stop()
  }
})

// Case f: Claude Code answers the session's `TaskStop` of its background subagent at once, writes
// the subagent's own rows of that stop after that answer, and queues its notice of the stop
// (`killed`) after those; it hands the notice to the session only after the session's next call
// returns, as a `queued_command` attachment dated when it was queued. The notice alone ends the
// subagent, at its own time, and the call that started it with it.
test("from a fixture of user, assistant, queue-operation and queued-notice rows, a background subagent the session's TaskStop stops reads running past that call's result and its own rows of the stop, and incomplete at Claude Code's notice of the stop, and so does its call", async () => {
  const rows = await recordedRows(caseFile("case-f", SESSION_F))
  const childRows = await recordedRows(caseFile("case-f", SESSION_F, `${CHILD_F}.jsonl`))
  const launched = rows.findIndex(resultRow(LAUNCH_F))
  const stopped = rows.findIndex(resultRow(STOP_F))
  const noticed = rows.findIndex((row) => row["type"] === "attachment")
  const commanded = childRows.findIndex((row) =>
    blocks(row).some((block) => block["id"] === COMMAND_F),
  )
  const { fed, lists, records, subagents } = await watched(SESSION_F)
  const childFile = join(subagents, `agent-${CHILD_F}.jsonl`)
  const child = () => lists.at(-1)?.find(({ id }) => id === CHILD_F)
  const command = () => child()?.recentCalls?.find(({ toolName }) => toolName === "Bash")?.status
  try {
    await writeFile(
      join(subagents, `agent-${CHILD_F}.meta.json`),
      await readFile(caseFile("case-f", SESSION_F, `${CHILD_F}.meta.json`)),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, commanded + 1)))
    fed(...rows.slice(0, launched + 1))
    await waitFor(async () => command() === "in_progress", "the subagent's command")

    fed(...rows.slice(launched + 1, stopped + 1))
    expect(records.resultStatus(LAUNCH_F)).toEqual({ status: "in_progress" })
    await appendFile(childFile, jsonl(childRows.slice(commanded + 1)))
    await waitFor(async () => command() === "failed", "the subagent's command Claude Code rejected")
    expect(child()?.state).toBe("running")
    fed(...rows.slice(stopped + 1, noticed))
    expect(records.resultStatus(LAUNCH_F)).toEqual({ status: "in_progress" })

    fed(...rows.slice(noticed))
    const notice = { endedAt: timeOfRow(rows[noticed]), status: "incomplete" } as const
    expect(records.resultStatus(LAUNCH_F)).toEqual(notice)
    await waitFor(async () => child()?.state === "incomplete", "the notice of the stop")
    expect(child()).toMatchObject({ endedAt: notice.endedAt, state: "incomplete" })
  } finally {
    records.stop()
  }
})

/** The words Claude Code 2.1.310 answers an `Agent` call it launched in the background with,
 *  naming the subagent `agentId` (a real session's, the id changed). */
const launchedWords = (agentId: string): string =>
  [
    "Async agent launched successfully. (This tool result is internal metadata — never quote or paste any part of it, including the agentId below, into a user-facing reply.)",
    `agentId: ${agentId} (internal ID - do not mention to user. Use SendMessage with to: '${agentId}', summary: '<5-10 word recap>' to continue this agent.)`,
    "The agent is working in the background. You will be notified automatically when it completes.",
  ].join("\n")

// A subagent's own `Agent` call with `run_in_background` starts a job of the subagent's, named by
// the words of its result (`agentId: <id>`). Claude Code hands the subagent a notice of that task
// at each of its stops: one that says it waits on background work of its own runs it on, and the
// one that says it finished ends it. Case c's command is changed into such a call, its `TaskStop`
// call into the first notice, and a second notice follows the subagent's reply.
test("a background subagent's own Agent call run in the background reads in progress through the notice among the subagent's rows that says its task waits, until the one that says it finished", async () => {
  const recorded = await recordedRows(caseFile("case-c", SESSION_C, `${CHILD_C}.jsonl`))
  const grandchild = "a0123456789abcdef"
  /** `row` made the notice Claude Code hands the subagent of its own subagent's stop. */
  const notice = (row: Row, summary: string): Row => ({
    ...row,
    isMeta: true,
    message: {
      content: [
        "<task-notification>",
        `<task-id>${grandchild}</task-id>`,
        `<tool-use-id>${COMMAND_C}</tool-use-id>`,
        "<status>completed</status>",
        `<summary>${summary}</summary>`,
        "</task-notification>",
      ].join("\n"),
      role: "user",
    },
    origin: { kind: "task-notification", producer: "session-task" },
    type: "user",
  })
  const childRows = recorded.flatMap((row): Row[] => {
    const message = row["message"] as Row
    if (blocks(row).some((block) => block["id"] === COMMAND_C)) {
      return [
        {
          ...row,
          message: {
            ...message,
            content: [
              {
                id: COMMAND_C,
                input: {
                  description: "grandchild",
                  prompt: "Reply with the single word DONE.",
                  run_in_background: true,
                  subagent_type: "general-purpose",
                },
                name: "Agent",
                type: "tool_use",
              },
            ],
          },
        },
      ]
    }
    if (resultRow(COMMAND_C)(row)) {
      return [
        {
          ...row,
          message: {
            content: [
              { content: launchedWords(grandchild), tool_use_id: COMMAND_C, type: "tool_result" },
            ],
            role: "user",
          },
        },
      ]
    }
    if (blocks(row).some((block) => block["id"] === STOP_C)) {
      return [notice(row, 'Agent "grandchild" is waiting on its own background work')]
    }
    return resultRow(STOP_C)(row) ? [] : [row]
  })
  const last = childRows.at(-1) ?? {}
  childRows.push(
    notice(
      {
        ...last,
        timestamp: new Date(timeOfRow(last) + 1_000).toISOString(),
        uuid: "grandchild-finished",
      },
      'Agent "grandchild" finished',
    ),
  )
  const finished = childRows.length - 1
  const { child, childFile, records } = await caseC(childRows)
  try {
    await waitFor(
      async () => child()?.recentCalls?.some(({ toolName }) => toolName === "Agent") === true,
      "the subagent's own subagent call",
    )
    expect(records.resultStatus(COMMAND_C)).toEqual({ status: "in_progress" })
    await appendFile(
      childFile,
      jsonl(childRows.slice(childRows.findIndex(resultRow(COMMAND_C)) + 1, finished)),
    )
    await waitFor(async () => child()?.activity === "CHILD-DONE", "the subagent's reply")
    expect(records.resultStatus(COMMAND_C)).toEqual({ status: "in_progress" })
    await appendFile(childFile, jsonl(childRows.slice(finished)))
    await waitFor(
      async () => records.resultStatus(COMMAND_C)?.status === "completed",
      "the notice that the subagent's own subagent finished",
    )
    expect(records.resultStatus(COMMAND_C)).toEqual({
      endedAt: timeOfRow(childRows[finished]),
      status: "completed",
    })
    expect(child()?.state).toBe("running")

    // A message can resume a finished subagent, and Claude Code then says again that it waits.
    const finishedRow = childRows[finished] ?? {}
    await appendFile(
      childFile,
      jsonl([
        notice(
          {
            ...finishedRow,
            timestamp: new Date(timeOfRow(finishedRow) + 1_000).toISOString(),
            uuid: "grandchild-waiting-again",
          },
          'Agent "grandchild" is waiting on its own background work',
        ),
      ]),
    )
    await waitFor(
      async () => records.resultStatus(COMMAND_C)?.status === "in_progress",
      "the later notice that the subagent's own subagent waits",
    )
  } finally {
    records.stop()
  }
})

/** The recorded subagent whose foreground command Claude Code moved to the background
 *  (`./fixtures/claude-2.1.310-moved`): the command's result, and the notice of its task that
 *  Claude Code hands the subagent, which names the call (`<tool-use-id>`) and the task. */
const MOVED = join(import.meta.dir, "fixtures", "claude-2.1.310-moved", "projects", PROJECT)
const MOVED_SESSION = "7be9d13e-5192-4638-a508-e3bcb2a09f7a"
const MOVED_AGENT = "ad2f70b3ff1cb8a40"
const MOVED_CALL = "toolu_01Tda9VfhAiMsu7fqzbjXbMG"
const MOVED_COMMAND = "toolu_01UpUWKnwvfMKApX6fdFWJLh"
/** The subagent's second command, which ran in the foreground to its end. */
const FOREGROUND_COMMAND = "toolu_01LPVyWCi7ScrfNAySzmps2i"
const MOVED_OUTPUT = `/tmp/claude/claude-1000/-work-project/${MOVED_SESSION}/tasks/budl434u7.output`

/** `rows` with the result of the call `id` changed to the words `words`. */
const withResult = (rows: readonly Row[], id: string, words: string): Row[] =>
  rows.map((row) =>
    resultRow(id)(row)
      ? {
          ...row,
          message: {
            content: [{ content: words, is_error: false, tool_use_id: id, type: "tool_result" }],
            role: "user",
          },
        }
      : row,
  )

/** The recorded subagent's files, but for their suffix. */
const MOVED_CHILD = join(MOVED, MOVED_SESSION, "subagents", `agent-${MOVED_AGENT}`)

/** The records of the recorded subagent, running in this process: the session's rows of the call
 *  that starts it, its rows `childRows` (the recorded ones, or a test's change of them) written to
 *  its file through the row at `last`, and its newest entry of each list the records hand on. */
async function movedRecords(childRows: readonly Row[], last: number) {
  const rows = await recordedRows(join(MOVED, `${MOVED_SESSION}.jsonl`))
  const watching = await watched(MOVED_SESSION)
  const childFile = join(watching.subagents, `agent-${MOVED_AGENT}.jsonl`)
  await writeFile(
    join(watching.subagents, `agent-${MOVED_AGENT}.meta.json`),
    await readFile(`${MOVED_CHILD}.meta.json`),
  )
  await writeFile(childFile, jsonl(childRows.slice(0, last + 1)))
  watching.fed(...rows.slice(0, rows.findIndex(resultRow(MOVED_CALL)) + 1))
  const child = () => watching.lists.at(-1)?.find(({ id }) => id === MOVED_AGENT)
  return { ...watching, child, childFile }
}

/** The records of the recorded subagent with its moved command's result changed to `words`: the
 *  command reads in progress once its result is read, and ends at the notice of its task. */
async function movedCommand(words: string): Promise<void> {
  const childRows = withResult(await recordedRows(`${MOVED_CHILD}.jsonl`), MOVED_COMMAND, words)
  const moved = childRows.findIndex(resultRow(MOVED_COMMAND))
  const noticed = childRows.findIndex(
    (row) => (row["origin"] as Row | undefined)?.["kind"] === "task-notification",
  )
  const { childFile, records } = await movedRecords(childRows, moved)
  try {
    await waitFor(
      async () => records.resultStatus(MOVED_COMMAND)?.status === "in_progress",
      "the command Claude Code runs on in the background",
    )
    await appendFile(childFile, jsonl(childRows.slice(moved + 1, noticed + 1)))
    await waitFor(
      async () => records.resultStatus(MOVED_COMMAND)?.status === "completed",
      "the notice of the command's task",
    )
    expect(records.resultStatus(MOVED_COMMAND)).toEqual({
      endedAt: timeOfRow(childRows[noticed]),
      status: "completed",
    })
    expect(records.resultStatus(FOREGROUND_COMMAND)).toBeUndefined()
  } finally {
    records.stop()
  }
}

// A subagent's rows carry no `toolUseResult`, and its foreground command has no
// `run_in_background`: only the words Claude Code 2.1.310 writes in the command's result say it
// runs on in the background. Each form is pinned by the offset of its template in the 2.1.310
// binary (`pIr`, sha256 b73676430af12f97316a798b8371f81d640f90a58bdcb8f3ce56a835bb47df56).
test.each([
  [
    "moved at its timeout",
    249_971_361,
    `Command did not complete within its 600s timeout and was moved to the background (ID: budl434u7). Output is being written to: ${MOVED_OUTPUT}.`,
  ],
  [
    "moved at the person's hand",
    249_971_081,
    `Command was manually backgrounded by user with ID: budl434u7. Output is being written to: ${MOVED_OUTPUT}.`,
  ],
  [
    "moved to hand the subagent a message",
    249_971_176,
    `Command was moved to the background (ID: budl434u7) so that a message that arrived while it was running can reach you; it was not interrupted. Output is being written to: ${MOVED_OUTPUT}.`,
  ],
  [
    "runs in the background, as at a turn's abort or the subagent's final response",
    249_971_520,
    `Command running in background with ID: budl434u7. Output is being written to: ${MOVED_OUTPUT}.`,
  ],
] as const)(
  "from a fixture of user, assistant and queue-operation rows, a subagent's foreground command whose result says Claude Code %s (binary offset %d) reads in progress until the notice of its task",
  async (_form, _offset, words) => {
    await movedCommand(words)
  },
)

// Where the opening of a form matches and the words that name the task do not, the command is
// still background work, with no task of its own: the notice that names its call ends it.
test("from a fixture of user, assistant and queue-operation rows, a subagent's foreground command whose result opens as Claude Code's words of a command the person moved, with the task's words changed, reads in progress until the notice that names its call", async () => {
  await movedCommand(
    `Command was manually backgrounded by user; its task is budl434u7. Output is being written to: ${MOVED_OUTPUT}.`,
  )
})

// Claude Code's words of a command that runs on in the background open that command's result, so
// the same words on a later line of a foreground command's own output, as a printed file of
// recorded rows holds them, start no work: the command ends with its result.
test("from a fixture of user, assistant and queue-operation rows, a subagent's foreground command whose output holds Claude Code's words of a background command on a later line starts no work and reads completed at its result", async () => {
  const childRows = withResult(
    await recordedRows(`${MOVED_CHILD}.jsonl`),
    FOREGROUND_COMMAND,
    ["rows of an earlier run:", "Command running in background with ID: x1.", "ready"].join("\n"),
  )
  const reply = childRows.findIndex((row) => blocks(row).some(({ text }) => text === "ready"))
  const { child, records } = await movedRecords(childRows, reply)
  try {
    await waitFor(async () => child()?.activity === "ready", "the subagent's reply")
    expect(records.resultStatus(FOREGROUND_COMMAND)).toBeUndefined()
    expect(records.resultStatus(MOVED_COMMAND)).toEqual({ status: "in_progress" })
    expect(child()?.recentCalls?.map(({ status }) => status)).toEqual(["in_progress", "completed"])
  } finally {
    records.stop()
  }
})
