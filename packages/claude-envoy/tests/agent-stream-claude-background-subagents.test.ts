/**
 * A Claude Code session's subagents that run in the background (`run_in_background`): each runs
 * on past its call's result, which reads as the child, and ends as its own rows and its task
 * notification say, also where it stops with background work of its own still running. Driven
 * through the stream's runner over constructed sessions and a real Claude Code 2.1.310 session
 * (`./fixtures/claude-2.1.310-waiting`).
 */
import { expect, test } from "bun:test"
import { appendFile, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import type {
  AgentStreamFrame,
  AgentStreamHistoryPage,
  AgentStreamSubagent,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModContentBlock } from "../hooks/mod-protocol"
import {
  BACKGROUND_AGENT,
  BACKGROUND_CALL,
  backgroundChildRow,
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

const temp = temporaryDirectories("claude-background-")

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
