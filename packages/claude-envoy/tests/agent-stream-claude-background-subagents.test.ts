/**
 * A Claude Code session's subagents that run in the background (`run_in_background`): each runs
 * on past its call's result, which reads as the child, and ends only as Claude Code's task
 * notification says, also where it stops with background work of its own still running, which
 * runs it again. Driven through the stream's runner over constructed sessions and real Claude
 * Code 2.1.310 sessions (`./fixtures/claude-2.1.310-waiting`, `./fixtures/claude-2.1.310-moved`,
 * `./fixtures/claude-2.1.310-taskstop`).
 */
import { expect, test } from "bun:test"
import { appendFile, cp, mkdir, readFile, writeFile } from "node:fs/promises"
import { dirname, join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  AGENT_STREAM_PROTOCOL,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamSubagent,
  type AgentStreamToolResult,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import type { ModContentBlock, ModEvent } from "../hooks/mod-protocol"
import { ClaudeSessionRecords } from "../src/claude-session-records"
import { firstLine } from "../src/claude-tool-kinds"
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
  toolCalls,
  toolResults,
} from "./agent-stream-claude-records-harness"
import {
  historyRequest,
  type Running,
  running,
  SESSION,
  settle,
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
 * said one thing, by a Claude Code process that started after those rows, followed live: the
 * session's transcript and the child's file, and the latest subagents and result of the call that
 * started it.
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
  const live = running(undefined, SESSION, {
    transcript: {
      configDir,
      processStarted: Date.parse("2026-12-18T09:00:00.043Z"),
      sessionId: SESSION,
    },
  })
  const subagents = () =>
    live
      .frames(SESSION)
      .filter((frame) => frame.kind === "subagents")
      .at(-1)?.subagents ?? []
  const launch = () => toolResults(live.frames(SESSION)).get(BACKGROUND_CALL)
  try {
    await live.control(SESSION, watchRequest)
    await replayNaming(live, "_INBOX.taken-up", SESSION)
    // No record ended the child, so it ended with the process that wrote its rows so far; a row of
    // its own written since this process started runs it.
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
// on: the result reads in progress while the child runs, and then as the child ended, when it did,
// and its view names the child in each state. The notice that ends the child names it by its id
// and starts a turn, through which the child stays pinned; the prompt after that turn's reply
// starts the next turn and takes it off.
test("a background subagent runs once its rows grow and ends with its task notification, and its call's result reads as the child", async () => {
  const { launch, live, subagents, transcript } = await backgroundSession()
  try {
    let attempt = 0
    await waitFor(async () => {
      const replay = await replayNaming(live, `_INBOX.running-${attempt++}`, SESSION)
      const result = toolResults(replay.frames).get(BACKGROUND_CALL)
      return (
        result?.status === "in_progress" &&
        result.view?.kind === "subagent" &&
        result.view.started?.[0]?.state === "running"
      )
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
      activity: "The build passed.",
      endedAt: Date.parse("2026-12-18T09:00:00.050Z"),
    })
    expect(subagents()[0]).not.toHaveProperty("outcome")
    await waitFor(async () => launch()?.status === "completed", "the launch's result drawn again")
    expect(launch()?.endedAt).toBe(Date.parse("2026-12-18T09:00:00.050Z"))
    expect<unknown>(launch()?.view).toEqual({
      children: [BACKGROUND_AGENT],
      kind: "subagent",
      started: [
        {
          id: BACKGROUND_AGENT,
          state: "completed",
          title: "Watch the build",
          transcript: subagents()[0]?.transcript,
        },
      ],
    })
    const notice = live
      .frames(SESSION)
      .find((frame) => frame.kind === "message" && frame.message.id === "e:notified")
    expect(notice?.kind === "message" && notice.message.subagentIds).toEqual([BACKGROUND_AGENT])

    await appendFile(
      transcript,
      jsonl([
        chainRow("answered", "notified", 55, {
          message: {
            content: [{ text: "The build passed.", type: "text" }],
            id: "msg_answered",
            model: "claude-haiku-4-5",
            role: "assistant",
          },
          type: "assistant",
        }),
        chainRow("next-turn", "answered", 60, {
          message: { content: "And now?", role: "user" },
          promptSource: "sdk",
          turnOrigin: "sdk",
          type: "user",
        }),
      ]),
    )
    await waitFor(async () => subagents().length === 0, "the next turn's subagents")
    expect(launch()?.view).toMatchObject({ started: [{ state: "completed" }] })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A child's entry can change while the status of the call that started it stays: here its kind of
// agent, which only its meta file names, is read after the call's result went out, while another
// call's child is still to be found. The result is drawn again with the entry as it is now.
test("a subagent call's result is drawn again when its child's entry changes and the call's status does not", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const subagentsDir = join(project, SESSION, "subagents")
  await mkdir(subagentsDir, { recursive: true })
  const redrawn: string[] = []
  const lists: (readonly AgentStreamSubagent[])[] = []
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
      redrawResult: (_subject, toolCallId) => void redrawn.push(toolCallId),
      reviseEvent: () => {},
      setPlan: () => {},
      setSubagents: (_subject, list) => {
        lists.push(list)
        return []
      },
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const call = (uuid: string, parent: string, offset: number, id: string, description: string) =>
    chainRow(uuid, parent, offset, {
      message: {
        content: [
          {
            id,
            input: { description, prompt: "go", run_in_background: true },
            name: "Agent",
            type: "tool_use",
          },
        ],
        id: `msg_${uuid}`,
        role: "assistant",
      },
      type: "assistant",
    })
  const fed = (...rows: Row[]) => {
    for (const row of rows) records.row(row, { body: new Uint8Array(), start: 0 })
  }
  try {
    records.transcript(join(project, `${SESSION}.jsonl`))
    records.caughtUp()
    fed(
      call("call", "prompt", 10, BACKGROUND_CALL, "Watch the build"),
      chainRow("launched", "call", 20, {
        message: {
          content: [{ content: "launched", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: BACKGROUND_AGENT, isAsync: true, status: "async_launched" },
        type: "user",
      }),
      call("second", "launched", 30, "toolu_second", "Watch the tests"),
    )
    await waitFor(async () => lists.at(-1)?.[0]?.state === "running", "the launched child")
    expect(records.startedChild(BACKGROUND_AGENT)).toEqual({
      id: BACKGROUND_AGENT,
      state: "running",
      title: "Watch the build",
    })
    redrawn.length = 0

    await writeFile(
      join(subagentsDir, `agent-${BACKGROUND_AGENT}.meta.json`),
      JSON.stringify({ agentType: "Explore", toolUseId: BACKGROUND_CALL }),
    )
    await waitFor(async () => lists.at(-1)?.[0]?.agent === "Explore", "the child's kind of agent")
    expect(records.result(BACKGROUND_CALL, { status: "completed" })).toEqual({
      status: "in_progress",
    })
    expect(records.startedChild(BACKGROUND_AGENT)?.agent).toBe("Explore")
    expect(redrawn).toEqual([BACKGROUND_CALL])
  } finally {
    records.stop()
  }
})

// A subagent call's input that asks Claude Code to run the child on in the background
// (`run_in_background`) says so where the result's row carries no record of it (`async_launched`):
// the result does not end the child, which runs on until its notification.
test("a subagent whose call asked to run it in the background runs on past a result with no record of its launch, until its notification", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const transcript = join(project, `${SESSION}.jsonl`)
  const subagentsDir = join(project, SESSION, "subagents")
  await mkdir(subagentsDir, { recursive: true })
  await writeFile(transcript, "")
  const live = running(undefined, SESSION, { transcript: { configDir, sessionId: SESSION } })
  const subagents = () => subagentsOf(live.frames(SESSION))
  try {
    await live.control(SESSION, watchRequest)
    await waitFor(
      async () =>
        (await replayNaming(live, "_INBOX.input", SESSION)).frames.some(
          (frame) => frame.kind === "subagents",
        ),
      "the session's transcript read through",
    )
    await writeFile(
      join(subagentsDir, `agent-${BACKGROUND_AGENT}.meta.json`),
      JSON.stringify({ agentType: "general-purpose", toolUseId: BACKGROUND_CALL }),
    )
    await appendFile(
      transcript,
      jsonl([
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
            model: "claude-haiku-4-5",
            role: "assistant",
          },
          type: "assistant",
        }),
      ]),
    )
    await waitFor(async () => subagents()[0]?.id === BACKGROUND_AGENT, "the subagent's meta file")
    await appendFile(
      transcript,
      jsonl([
        chainRow("launched", "call", 20, {
          message: {
            content: [{ content: "launched", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
            role: "user",
          },
          type: "user",
        }),
        chainRow("later", "launched", 30, {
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
      "the session's row after the call's result",
    )
    expect(subagents()[0]?.state).toBe("running")
    await appendFile(
      transcript,
      jsonl([
        childStopped(
          "notified",
          50,
          BACKGROUND_AGENT,
          BACKGROUND_CALL,
          'Agent "Watch the build" finished',
        ),
      ]),
    )
    await waitFor(async () => subagents()[0]?.state === "completed", "the subagent's notification")
    expect(subagents()[0]?.endedAt).toBe(Date.parse("2026-12-18T09:00:00.050Z"))
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// A task a person stops mid-turn is notified as a command Claude Code queues, an attachment of the
// transcript inside its system reminder, with no origin of the notification's own. Its status,
// `killed` or `stopped`, says nothing of how the child's work went: that record ends the child as
// incomplete, and nothing follows the child's file after it.
test.each(["killed", "stopped"])(
  "a background subagent stopped mid-turn reads incomplete from the notification Claude Code queued with the status %s, and its file is followed no more",
  async (status) => {
    const { childFile, launch, live, subagents, transcript } = await backgroundSession()
    const queued = [
      "<system-reminder>",
      "[SYSTEM NOTIFICATION - NOT USER INPUT]",
      "This is an automated background-task event, NOT a message from the user.",
      "",
      "<task-notification>",
      `<task-id>${BACKGROUND_AGENT}</task-id>`,
      `<tool-use-id>${BACKGROUND_CALL}</tool-use-id>`,
      `<status>${status}</status>`,
      "<summary>The build watch was stopped.</summary>",
      "</task-notification>",
      "</system-reminder>",
    ].join("\n")
    try {
      await appendFile(
        transcript,
        jsonl([
          chainRow("stopped", "launched", 60, {
            attachment: {
              commandMode: "task-notification",
              prompt: queued,
              type: "queued_command",
            },
            type: "attachment",
          }),
        ]),
      )
      await waitFor(async () => subagents()[0]?.state === "incomplete", "the stopped subagent")
      expect(subagents()[0]?.endedAt).toBe(Date.parse("2026-12-18T09:00:00.060Z"))
      await waitFor(
        async () => launch()?.status === "incomplete",
        "the launch's result drawn again",
      )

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
  },
)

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

/** The file of the subagent `agent` of the session `session` under the Claude config `root`. */
const childFileOf = (root: string, session: string, agent: string, suffix: string): string =>
  join(root, "projects", PROJECT, session, "subagents", `agent-${agent}${suffix}`)

const waitingFile = (root: string, suffix: string): string =>
  childFileOf(root, WAITING_SESSION, WAITING_AGENT, suffix)

const timeOfRow = (row: Row | undefined): number => Date.parse(String(row?.["timestamp"]))

const wordsOf = (row: Row | undefined): string =>
  String(blocks(row ?? {}).find((block) => block["type"] === "text")?.["text"])

function subagentsOf(frames: readonly AgentStreamFrame[]): readonly AgentStreamSubagent[] {
  return (
    frames.flatMap((frame) => (frame.kind === "subagents" ? [frame.subagents] : [])).at(-1) ?? []
  )
}

/** Every state the published `subagents` frames of `live` have given the child so far. */
function statesSoFar(live: Running, session = WAITING_SESSION): Set<string> {
  return new Set(
    live
      .frames(session)
      .flatMap((frame) =>
        frame.kind === "subagents" ? frame.subagents.map((child) => child.state) : [],
      ),
  )
}

/**
 * The view of the recorded session `session` of the Claude config `root`, whose background
 * subagent is `agent`, watched while its transcript is still empty, so the subagent the test then
 * starts runs in this process: its rows and the session's, each appended as Claude Code wrote
 * them.
 */
async function recordedSession(root: string, session: string, agent: string) {
  const configDir = temp()
  const transcript = join(configDir, "projects", PROJECT, `${session}.jsonl`)
  await mkdir(dirname(childFileOf(configDir, session, agent, "")), { recursive: true })
  await writeFile(transcript, "")
  const rows = await recordedRows(join(root, "projects", PROJECT, `${session}.jsonl`))
  const childRows = await recordedRows(childFileOf(root, session, agent, ".jsonl"))
  const live = running(undefined, session, { transcript: { configDir, sessionId: session } })
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.recorded-${replies++}`, session)
  try {
    await live.control(session, watchRequest)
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
    const started = (row: Row) => blocks(row).find((block) => block["name"] === "Agent")
    const call = rows.find((row) => started(row) !== undefined)
    const id = call === undefined ? undefined : started(call)?.["id"]
    const launched = rows.find((row) =>
      blocks(row).some((block) => block["type"] === "tool_result" && block["tool_use_id"] === id),
    )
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
  /** Appends the session's rows `written`, the last of them a notification, and waits for the
   *  view to draw that one. */
  const notify = async (...written: (Row | undefined)[]) => {
    const kept = written.filter((row): row is Row => row !== undefined)
    const uuid = String(kept.at(-1)?.["uuid"])
    await appendFile(transcript, jsonl(kept))
    await waitFor(
      async () =>
        live
          .frames(session)
          .some((frame) => frame.kind === "message" && frame.message.id === `e:${uuid}`),
      `the notification ${uuid}`,
    )
  }
  /** The page of the subagent's own rows its transcript cursor `cursor` names. */
  const page = async (cursor: string): Promise<AgentStreamHistoryPage> => {
    const reply = `_INBOX.recorded-page-${replies++}`
    await live.control(session, historyRequest(cursor), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the subagent's page on ${reply}`)
    return live.answered(reply) as AgentStreamHistoryPage
  }
  return { childRows, configDir, launch, live, notify, page, replay, rows }
}

const waitingSession = () => recordedSession(WAITING, WAITING_SESSION, WAITING_AGENT)

// Claude Code says a subagent it runs in the background completed at each of its stops, also where
// it stopped with a watch of its own still running and runs again once the watch ends, and it
// writes the meta file's `finished` at each such stop. Only the summary's words tell the two
// apart, so the subagent reads running, and its call's result in progress, through each stop and
// past its last final response, until the notification that says it finished; and each watch
// reads in progress until the notice among the subagent's rows that ends it: the second one's
// names its call and status, the first one's, at the watch's deadline, names only its task, which
// the watch's result names in its words.
test("a background subagent waiting on a watch of its own reads running through each stop until Claude Code says it finished, and each watch reads in progress until its notice", async () => {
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
      { id: WAITING_AGENT, state: "running", toolCallId: WAITING_CALL, toolCount: 1 },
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
    expect(subagentsOf(shown.frames)).toMatchObject([{ state: "running", toolCount: 2 }])
    expect(toolResults(shown.frames).get(WAITING_CALL)?.status).toBe("in_progress")
    const watches = toolResults((await page(cursor)).frames)
    expect(watches.get(FIRST_WATCH)).toMatchObject({
      endedAt: timeOfRow(childRows[firstStop + 1]),
      status: "completed",
    })
    expect(watches.get(SECOND_WATCH)?.status).toBe("in_progress")
    expect(statesSoFar(live)).toEqual(new Set(["running"]))

    await appendFile(childFile, jsonl(childRows.slice(secondStop + 1)))
    const lastWords = wordsOf(childRows.at(-1))
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.activity === firstLine(lastWords),
      "the subagent stopped with no work of its own left",
    )
    expect(subagentsOf(live.frames(WAITING_SESSION))[0]).toMatchObject({
      state: "running",
      toolCount: 2,
    })
    expect(statesSoFar(live)).toEqual(new Set(["running"]))
    await notify(finished)
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.state === "completed",
      "the subagent its notification says finished",
    )
    shown = await replay()
    expect(subagentsOf(shown.frames)[0]).toMatchObject({
      activity: firstLine(lastWords),
      endedAt: timeOfRow(finished),
      state: "completed",
    })
    expect(subagentsOf(shown.frames)[0]).not.toHaveProperty("outcome")
    expect(toolResults(shown.frames).get(WAITING_CALL)).toMatchObject({
      endedAt: timeOfRow(finished),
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

// Only the summary's words of the subagent's notifications say whether it stopped waiting on work
// of its own or finished, since Claude Code writes `completed` for both: they decide also where
// none of the subagent's own rows is read, here since it has no file.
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

// The session's process can end while its subagent waits on work of its own: no record then ends
// the subagent, which reads incomplete, and so does the call that started it.
test("a background subagent still waiting on its own work when the session's events end reads incomplete, and so does its call", async () => {
  const { launch, live, notify, rows } = await waitingSession()
  const [, , waiting] = rows
  try {
    await launch()
    await notify(waiting)
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.state === "running",
      "the subagent waiting on its own work",
    )
    live.mod.close()
    await waitFor(
      async () => subagentsOf(live.frames(WAITING_SESSION))[0]?.state === "incomplete",
      "the subagent once the session's events end",
    )
    await waitFor(
      async () =>
        toolResults(live.frames(WAITING_SESSION)).get(WAITING_CALL)?.status === "incomplete",
      "the launch's result once the session's events end",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** The row of the task notification Claude Code hands the session as its background child
 *  `agent`, started by the call `call`, stops, at `offset`, with the summary `summary`. */
function childStopped(uuid: string, offset: number, agent: string, call: string, summary: string) {
  return chainRow(uuid, null, offset, {
    message: {
      content: [
        "<task-notification>",
        `<task-id>${agent}</task-id>`,
        `<tool-use-id>${call}</tool-use-id>`,
        "<status>completed</status>",
        `<summary>${summary}</summary>`,
        "</task-notification>",
      ].join("\n"),
      role: "user",
    },
    origin: { kind: "task-notification", producer: "session-task" },
    promptSource: "system",
    turnOrigin: "task_notification",
    type: "user",
  })
}

// A Claude Code process wrote every row of this session, then died, and a later process takes it
// up. Of its two background subagents, the first finished, a message (`SendMessage`) resumed it,
// and Claude Code then said it waits on background work of its own, which the process ended
// with: no record says how it ended, so it reads incomplete, and so does its call. The second
// finished and nothing ran it again, so it reads completed, at its notification's time. Each
// notification starts a turn: a child stays listed through the turn that took its end, and the
// rows are read in two parts, so each child's state is read before the turn that takes it off.
test("a taken-up session's background subagent that a message resumed after it finished and its process left waiting reads incomplete, and so does its call, while one that finished reads completed", async () => {
  const configDir = temp()
  const project = join(configDir, "projects", "-work")
  const done = "a1111111111111111"
  const doneCall = "toolu_done"
  const call = (uuid: string, offset: number, id: string, description: string) =>
    chainRow(uuid, null, offset, {
      message: {
        content: [
          {
            id,
            input: { description, prompt: description, run_in_background: true },
            name: "Agent",
            type: "tool_use",
          },
        ],
        id: `msg_${uuid}`,
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    })
  const launched = (uuid: string, offset: number, id: string, agentId: string) =>
    chainRow(uuid, null, offset, {
      message: {
        content: [{ content: "launched", tool_use_id: id, type: "tool_result" }],
        role: "user",
      },
      toolUseResult: { agentId, isAsync: true, status: "async_launched" },
      type: "user",
    })
  const childRow = (agent: string, offset: number, uuid: string, fields: Row): Row => ({
    ...backgroundChildRow(offset, uuid, fields),
    agentId: agent,
  })
  const answer = (agent: string, offset: number, uuid: string, text: string) =>
    childRow(agent, offset, uuid, {
      message: {
        content: [{ text, type: "text" }],
        id: `msg_${uuid}`,
        model: "claude-haiku-4-5",
        role: "assistant",
        stop_reason: "end_turn",
      },
      type: "assistant",
    })
  const prompt = (agent: string, offset: number, uuid: string, text: string) =>
    childRow(agent, offset, uuid, { message: { content: text, role: "user" }, type: "user" })
  const sessionRows: Row[] = [
    call("call", 10, BACKGROUND_CALL, "Watch the build"),
    launched("launched", 20, BACKGROUND_CALL, BACKGROUND_AGENT),
    call("call-done", 30, doneCall, "Read the log"),
    launched("launched-done", 40, doneCall, done),
    childStopped(
      "finished",
      1_000,
      BACKGROUND_AGENT,
      BACKGROUND_CALL,
      'Agent "Watch the build" finished',
    ),
    childStopped("finished-done", 1_100, done, doneCall, 'Agent "Read the log" finished'),
    chainRow("resume", null, 2_000, {
      message: {
        content: [
          {
            id: "toolu_resume",
            input: { message: "Watch it again.", to: BACKGROUND_AGENT },
            name: "SendMessage",
            type: "tool_use",
          },
        ],
        id: "msg_resume",
        model: "claude-haiku-4-5",
        role: "assistant",
      },
      type: "assistant",
    }),
    chainRow("resumed", null, 2_010, {
      message: {
        content: [{ content: "Message sent.", tool_use_id: "toolu_resume", type: "tool_result" }],
        role: "user",
      },
      type: "user",
    }),
    childStopped(
      "waiting",
      3_000,
      BACKGROUND_AGENT,
      BACKGROUND_CALL,
      'Agent "Watch the build" is waiting on its own background work',
    ),
  ].map((row, index, rows) => ({ ...row, parentUuid: rows[index - 1]?.["uuid"] ?? null }))
  const resume = sessionRows.findIndex((row) => row["uuid"] === "resume")
  const transcript = join(project, `${SESSION}.jsonl`)
  await mkdir(join(project, SESSION, "subagents"), { recursive: true })
  await writeFile(transcript, jsonl(sessionRows.slice(0, resume)))
  await writeFile(
    join(project, SESSION, "subagents", `agent-${BACKGROUND_AGENT}.jsonl`),
    jsonl([
      prompt(BACKGROUND_AGENT, 50, "watch", "Watch the build"),
      answer(BACKGROUND_AGENT, 900, "watched", "The build passed."),
      prompt(BACKGROUND_AGENT, 2_020, "again", "Watch it again."),
      answer(BACKGROUND_AGENT, 2_900, "watching", "Still watching."),
    ]),
  )
  await writeFile(
    join(project, SESSION, "subagents", `agent-${done}.jsonl`),
    jsonl([
      prompt(done, 60, "read", "Read the log"),
      answer(done, 1_050, "read-it", "The log is clean."),
    ]),
  )
  const live = running(undefined, SESSION, {
    transcript: {
      configDir,
      processStarted: Date.parse("2026-12-18T09:00:10.000Z"),
      sessionId: SESSION,
    },
  })
  try {
    await live.control(SESSION, watchRequest)
    const shown = async () => replayNaming(live, `_INBOX.resumed-${Date.now()}`, SESSION)
    // Through the turn of the second child's notification, which took its end.
    await waitFor(async () => {
      const children = subagentsOf((await shown()).frames)
      return (
        children.find(({ id }) => id === BACKGROUND_AGENT)?.activity === "Still watching." &&
        children.find(({ id }) => id === done)?.activity === "The log is clean."
      )
    }, "both subagents' rows")
    const first = await shown()
    expect(subagentsOf(first.frames)).toMatchObject([
      { id: BACKGROUND_AGENT, state: "incomplete" },
      { endedAt: Date.parse("2026-12-18T09:00:01.100Z"), id: done, state: "completed" },
    ])
    expect(toolResults(first.frames).get(BACKGROUND_CALL)?.status).toBe("incomplete")

    // The notice that the first child waits starts a later turn: the first child, which ran on
    // until the process ended, stays listed, and the second, which ended a turn before, leaves,
    // its call's row keeping its last state.
    await appendFile(transcript, jsonl(sessionRows.slice(resume)))
    await waitFor(
      async () =>
        live
          .frames(SESSION)
          .some((frame) => frame.kind === "message" && frame.message.id === "e:waiting"),
      "the notice that the first subagent waits",
    )
    await waitFor(
      async () => !subagentsOf((await shown()).frames).some(({ id }) => id === done),
      "the later turn's subagents",
    )
    const { frames } = await shown()
    expect(subagentsOf(frames)).toMatchObject([{ id: BACKGROUND_AGENT, state: "incomplete" }])
    expect(toolResults(frames).get(BACKGROUND_CALL)?.status).toBe("incomplete")
    expect(toolResults(frames).get(doneCall)).toMatchObject({
      endedAt: Date.parse("2026-12-18T09:00:01.100Z"),
      status: "completed",
      view: { started: [{ id: done, state: "completed" }] },
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * A real Claude Code 2.1.310 session (`./fixtures/claude-2.1.310-moved`, recorded in step 5 of the
 * live view's checks), whose fixture holds only user, assistant and queue-operation rows and the
 * subagent's meta file: the session's rows of the subagent call, its result, two notifications
 * and their queue operations, and every user and assistant row of the subagent's own, each user
 * or assistant row linked to the kept row before it. The subagent runs a foreground `Bash` with a
 * 600 s timeout that waits for a file; Claude Code moves the command to the background at its
 * timeout, the subagent runs it again, it prints "ready" and the subagent replies "ready". The
 * moved command's task then ends, and Claude Code hands its notice to the subagent, which runs
 * again, while it tells the session that the subagent "is waiting on its own background work";
 * once the subagent stops again, it tells the session that it "finished".
 */
const MOVED = join(import.meta.dir, "fixtures", "claude-2.1.310-moved")
const MOVED_SESSION = "7be9d13e-5192-4638-a508-e3bcb2a09f7a"
const MOVED_AGENT = "ad2f70b3ff1cb8a40"
const MOVED_CALL = "toolu_01Tda9VfhAiMsu7fqzbjXbMG"
const MOVED_COMMAND = "toolu_01UpUWKnwvfMKApX6fdFWJLh"
const MOVED_WAITING = "6af4c57b-ec6a-424d-b8b1-715064ac0e3f"
const MOVED_FINISHED = "d5fb6d5d-9a05-4ad4-bdfb-b4ac664f94ec"

test("from a fixture of user, assistant and queue-operation rows, a background subagent whose foreground command Claude Code moved to the background reads running through its reply and the notice that it waits, until the one that says it finished, and the command reads in progress until its own notice", async () => {
  const { childRows, configDir, launch, live, notify, page, replay, rows } = await recordedSession(
    MOVED,
    MOVED_SESSION,
    MOVED_AGENT,
  )
  const childFile = childFileOf(configDir, MOVED_SESSION, MOVED_AGENT, ".jsonl")
  const moved = childRows.findIndex((row) =>
    blocks(row).some((block) => block["tool_use_id"] === MOVED_COMMAND),
  )
  const reply = childRows.findIndex((row) => finalResponse(row) && wordsOf(row) === "ready")
  const notice = childRows.findIndex(
    (row) => (row["origin"] as Row | undefined)?.["kind"] === "task-notification",
  )
  const waiting = rows.findIndex((row) => row["uuid"] === MOVED_WAITING)
  const finished = rows.findIndex((row) => row["uuid"] === MOVED_FINISHED)
  const child = () => subagentsOf(live.frames(MOVED_SESSION))[0]
  try {
    await writeFile(
      childFileOf(configDir, MOVED_SESSION, MOVED_AGENT, ".meta.json"),
      await readFile(childFileOf(MOVED, MOVED_SESSION, MOVED_AGENT, ".meta.json")),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, moved + 1)))
    await launch()
    await waitFor(async () => child()?.transcript !== undefined, "the subagent's transcript cursor")
    const cursor = child()?.transcript ?? ""
    const command = async () => toolResults((await page(cursor)).frames).get(MOVED_COMMAND)
    await waitFor(
      async () => (await command())?.status === "in_progress",
      "the command Claude Code moved to the background",
    )
    expect(child()).toMatchObject({
      id: MOVED_AGENT,
      state: "running",
      toolCallId: MOVED_CALL,
      toolCount: 1,
    })

    await appendFile(childFile, jsonl(childRows.slice(moved + 1, reply + 1)))
    await waitFor(async () => child()?.activity === "ready", "the subagent's reply")
    let shown = await replay()
    expect(subagentsOf(shown.frames)[0]?.state).toBe("running")
    expect(subagentsOf(shown.frames)[0]?.endedAt).toBeUndefined()
    expect(toolResults(shown.frames).get(MOVED_CALL)?.status).toBe("in_progress")
    expect((await command())?.status).toBe("in_progress")

    await appendFile(childFile, jsonl(childRows.slice(reply + 1, notice + 1)))
    await waitFor(async () => (await command())?.status === "completed", "the command's notice")
    expect(await command()).toMatchObject({ endedAt: timeOfRow(childRows[notice]) })
    await notify(...rows.slice(2, waiting + 1))
    shown = await replay()
    expect(subagentsOf(shown.frames)[0]?.state).toBe("running")
    expect(toolResults(shown.frames).get(MOVED_CALL)?.status).toBe("in_progress")

    await appendFile(childFile, jsonl(childRows.slice(notice + 1)))
    const lastWords = wordsOf(childRows.at(-1))
    await waitFor(
      async () => child()?.activity === firstLine(lastWords),
      "the subagent's work after the command's notice",
    )
    expect(child()?.state).toBe("running")
    expect(statesSoFar(live, MOVED_SESSION)).toEqual(new Set(["running"]))

    await notify(...rows.slice(waiting + 1, finished + 1))
    await waitFor(
      async () => child()?.state === "completed",
      "the subagent Claude Code says finished",
    )
    shown = await replay()
    expect(subagentsOf(shown.frames)[0]).toMatchObject({
      activity: firstLine(lastWords),
      endedAt: timeOfRow(rows[finished]),
      state: "completed",
    })
    expect(subagentsOf(shown.frames)[0]).not.toHaveProperty("outcome")
    expect(toolResults(shown.frames).get(MOVED_CALL)).toMatchObject({
      endedAt: timeOfRow(rows[finished]),
      status: "completed",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** Case c of the Claude Code 2.1.310 `TaskStop` runs (`./fixtures/claude-2.1.310-taskstop`): the
 *  session starts a subagent in the background, which runs `sleep 633` with `run_in_background`,
 *  stops it with `TaskStop` and replies; Claude Code writes no notice of that stop. */
const STOPPING = join(import.meta.dir, "fixtures", "claude-2.1.310-taskstop", "case-c")
const STOPPING_SESSION = "c3f3e415-fbb2-4a71-8dcb-9bc21510d4e4"
const STOPPING_AGENT = "a3785c83e2b21c008"
const STOPPED_COMMAND = "toolu_01UhCDiQR2wqBk7K49aFUVAc"
const SUBAGENT_STOP = "toolu_01Srb8FP1YGx4y7LzFUNzppy"

// The subagent's own page draws the command's result as the session's work gives it, in progress
// until the result of the subagent's `TaskStop`, and then incomplete at that result.
test("from a fixture of user, assistant and queue-operation rows, a background subagent's command its TaskStop ends reads in progress on the subagent's page until that stop, and incomplete from its result", async () => {
  const { childRows, configDir, launch, live, page } = await recordedSession(
    STOPPING,
    STOPPING_SESSION,
    STOPPING_AGENT,
  )
  const childFile = childFileOf(configDir, STOPPING_SESSION, STOPPING_AGENT, ".jsonl")
  const resultOf = (id: string) => (row: Row) =>
    blocks(row).some((block) => block["type"] === "tool_result" && block["tool_use_id"] === id)
  const started = childRows.findIndex(resultOf(STOPPED_COMMAND))
  const stopped = childRows.findIndex(resultOf(SUBAGENT_STOP))
  const child = () => subagentsOf(live.frames(STOPPING_SESSION))[0]
  const command = () => child()?.activity === "sleeper-c"
  try {
    await writeFile(
      childFileOf(configDir, STOPPING_SESSION, STOPPING_AGENT, ".meta.json"),
      await readFile(childFileOf(STOPPING, STOPPING_SESSION, STOPPING_AGENT, ".meta.json")),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, started + 1)))
    await launch()
    await waitFor(
      async () => child()?.transcript !== undefined && command(),
      "the subagent's command",
    )
    const cursor = child()?.transcript ?? ""
    const onPage = async () => toolResults((await page(cursor)).frames).get(STOPPED_COMMAND)
    await waitFor(
      async () => (await onPage())?.status === "in_progress",
      "the command on the subagent's page",
    )

    await appendFile(childFile, jsonl(childRows.slice(started + 1, stopped + 1)))
    await waitFor(
      async () => (await onPage())?.status === "incomplete",
      "the stopped command on the subagent's page",
    )
    expect(await onPage()).toMatchObject({
      endedAt: timeOfRow(childRows[stopped]),
      status: "incomplete",
    })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * Case e of the Claude Code 2.1.310 runs (`./fixtures/claude-2.1.310-taskstop/case-e`), whose
 * fixture holds only user, assistant and queue-operation rows and the subagent's meta file: the
 * session starts a subagent in the background, Claude Code says it finished, a `SendMessage` call
 * resumes it, it replies again, and Claude Code says it finished again under that call.
 */
const RESUMED = join(import.meta.dir, "fixtures", "claude-2.1.310-taskstop", "case-e")
const RESUMED_SESSION = "96f664a8-8bc1-4d73-a66d-8f7d6559f469"
const CHILD_E = "a3159317870bd0f67"
const STARTED_E = "toolu_01UALcBydfDBQtqx65tAWeDm"
const RESUME_E = "toolu_01PpAE8Z3nszB2Ex9iMXnf1c"

/** The rows of case e's notifications, each as the session wrote it to its own file. */
function noticesOf(rows: readonly Row[]): Row[] {
  return rows.filter((row) => (row["origin"] as Row | undefined)?.["kind"] === "task-notification")
}

/** The time of the row of case e's session that holds the block of `type` naming the call `id`. */
function rowOf(rows: readonly Row[], type: "tool_result" | "tool_use", id: string): number {
  return timeOfRow(
    rows.find((row) =>
      blocks(row).some(
        (block) =>
          block["type"] === type && block[type === "tool_use" ? "id" : "tool_use_id"] === id,
      ),
    ),
  )
}

/** What the frames say of case e's subagent and its two calls once the SendMessage call resumed it
 *  (`ended`: and Claude Code ended it again). The child's entry is the resumed run's, from the
 *  resume's result, under the call that started the child; that run is the SendMessage call's
 *  work, so the call reads as it does; the call that started the child keeps its own run, from its
 *  call's row to the first notification, with its result's words, and still lists the child, as it
 *  is now, since it started it, while the SendMessage call started none and lists none. */
function expectResumed(
  frames: readonly AgentStreamFrame[],
  resumedRows: readonly Row[],
  ended = true,
) {
  const [first, second] = noticesOf(resumedRows).map(timeOfRow)
  expect(subagentsOf(frames)).toMatchObject([
    {
      id: CHILD_E,
      startedAt: rowOf(resumedRows, "tool_result", RESUME_E),
      toolCallId: STARTED_E,
      transcript: expect.any(String),
      ...(ended
        ? { activity: "DONE-2", endedAt: second, state: "completed" }
        : { state: "running" }),
    },
  ])
  const calls = toolCalls(frames)
  const results = toolResults(frames)
  expect(calls.get(STARTED_E)?.startedAt).toBe(rowOf(resumedRows, "tool_use", STARTED_E))
  expect(results.get(STARTED_E)).toMatchObject({
    endedAt: first,
    status: "completed",
    view: {
      children: [CHILD_E],
      kind: "subagent",
      started: [{ id: CHILD_E, state: ended ? "completed" : "running" }],
    },
  })
  expect(results.get(STARTED_E)?.output).toStartWith("Async agent launched successfully.")
  expect(calls.get(RESUME_E)).toMatchObject({
    kind: "subagent",
    startedAt: rowOf(resumedRows, "tool_use", RESUME_E),
    title: "ask child-e for DONE-2",
    toolName: "SendMessage",
  })
  expect(results.get(RESUME_E)).toMatchObject({
    status: ended ? "completed" : "in_progress",
    ...(ended ? { endedAt: second } : {}),
  })
  expect(results.get(RESUME_E)?.view).toBeUndefined()
}

/** The time of the first row of the response of case e's session that holds the call `id`: where
 *  the mod's first snapshot of that step stands at the latest. */
function responseStart(rows: readonly Row[], id: string): number {
  const holder = rows.find((row) =>
    blocks(row).some((block) => block["type"] === "tool_use" && block["id"] === id),
  )
  const response = (holder?.["message"] as Row | undefined)?.["id"]
  return timeOfRow(rows.find((row) => (row["message"] as Row | undefined)?.["id"] === response))
}

/** The mod's report of case e's step that holds only the call `id`, as Claude Code streamed it. */
function callStep(rows: readonly Row[], id: string, turnId: string): ModEvent {
  const block = rows.flatMap(blocks).find((candidate) => candidate["id"] === id)
  return {
    at: responseStart(rows, id),
    done: true,
    index: 0,
    kind: "step",
    model: "claude-haiku-4-5",
    parts: [
      {
        args: JSON.stringify(block?.["input"]),
        id,
        name: String(block?.["name"]),
        type: "tool-call",
      },
    ],
    turnId,
  }
}

/** Case e driven live as Claude Code wrote it, through the result of the SendMessage call, whose
 *  row `change` rewrites: the subagent call as Claude Code streams it, the launch, the first
 *  notification, the SendMessage call as Claude Code streams it, the resumed run's first row and
 *  the call's result. */
async function resumedLive(change: (row: Row) => Row = (row) => row) {
  const session = await recordedSession(RESUMED, RESUMED_SESSION, CHILD_E)
  const { childRows, configDir, launch, live, notify } = session
  const rows = session.rows.map((row) =>
    blocks(row).some((block) => block["tool_use_id"] === RESUME_E) ? change(row) : row,
  )
  const childFile = childFileOf(configDir, RESUMED_SESSION, CHILD_E, ".jsonl")
  const resumedRow = rows.findIndex((row) =>
    blocks(row).some((block) => block["tool_use_id"] === RESUME_E),
  )
  const [firstNotice = -1, secondNotice = -1] = rows.flatMap((row, index) =>
    (row["origin"] as Row | undefined)?.["kind"] === "task-notification" ? [index] : [],
  )
  const secondRun = childRows.findIndex((row) => row["isMeta"] === true)
  const child = () => subagentsOf(live.frames(RESUMED_SESSION))[0]
  try {
    await writeFile(
      childFileOf(configDir, RESUMED_SESSION, CHILD_E, ".meta.json"),
      await readFile(childFileOf(RESUMED, RESUMED_SESSION, CHILD_E, ".meta.json")),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, secondRun)))
    live.mod.push(callStep(rows, STARTED_E, "launch"))
    await launch()
    const launched = rows.findIndex((row) =>
      blocks(row).some((block) => block["tool_use_id"] === STARTED_E),
    )
    await notify(...rows.slice(launched + 1, firstNotice + 1))
    await waitFor(async () => child()?.state === "completed", "the first notification")
    expect(toolResults((await session.replay()).frames).get(STARTED_E)?.status).toBe("completed")

    // Claude Code streams the SendMessage call, then writes the resumed run's first row before the
    // result of that call.
    live.mod.push(callStep(rows, RESUME_E, "resume"))
    await appendFile(childFile, jsonl([childRows[secondRun] ?? {}]))
    const resumed = rows[resumedRow]
    live.mod.push({
      at: Date.parse(String(resumed?.["timestamp"])),
      door: "tool-result",
      kind: "append",
      message: {
        content: (resumed?.["message"] as Row | undefined)?.["content"] as ModContentBlock[],
        role: "user",
        type: "user",
      },
      origin: { kind: "tool", tool: "SendMessage" },
      uuid: String(resumed?.["uuid"]),
    })
    await appendFile(
      join(configDir, "projects", PROJECT, `${RESUMED_SESSION}.jsonl`),
      jsonl(rows.slice(firstNotice + 1, resumedRow + 1)),
    )
    await appendFile(childFile, jsonl(childRows.slice(secondRun + 1)))
  } catch (error) {
    live.runner.stop()
    live.mod.close()
    throw error
  }
  /** Appends the session's rows through its second notification. */
  const notifyAgain = () => notify(...rows.slice(resumedRow + 1, secondNotice + 1))
  return { child, live, notifyAgain, page: session.page, replay: session.replay, rows }
}

test("from a fixture of user, assistant and queue-operation rows, a background subagent a SendMessage call resumed after it finished runs again as that call's work from the resume, and ends again with the notification that names that call, while the call that started it keeps its own run and still lists it, and the SendMessage call lists none", async () => {
  const { child, live, notifyAgain, page, replay, rows } = await resumedLive()
  const startedResults = () =>
    live
      .frames(RESUMED_SESSION)
      .flatMap((frame) =>
        frame.kind === "tool-result" && frame.result.toolCallId === STARTED_E ? [frame.result] : [],
      )
  const listed = (result: AgentStreamToolResult | undefined) =>
    result?.view?.kind === "subagent" ? result.view.started?.[0]?.state : undefined
  try {
    await waitFor(async () => child()?.activity === "DONE-2", "the resumed run's reply")
    // Before the resume the first call's result listed the child ended; the resume draws it again
    // live with the child running.
    expect(startedResults().some((result) => listed(result) === "completed")).toBe(true)
    await waitFor(
      async () => listed(startedResults().at(-1)) === "running",
      "the first call's result drawn again with the child running",
    )
    expectResumed(live.frames(RESUMED_SESSION), rows, false)
    expectResumed((await replay()).frames, rows, false)

    await notifyAgain()
    await waitFor(async () => child()?.state === "completed", "the second notification")
    expectResumed(live.frames(RESUMED_SESSION), rows)
    expectResumed((await replay()).frames, rows)
    // The child's own page is reached from its card.
    const own = await page(child()?.transcript ?? "")
    expect(
      own.frames.some(
        (frame) =>
          frame.kind === "message" &&
          frame.message.parts.some((part) => part.type === "text" && part.text.includes("DONE-2")),
      ),
    ).toBe(true)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/** A recorded session's rows with each row whose parent the fixture dropped (the attachment rows
 *  the session's chain ran through) following the row before it, as the session's whole chain did,
 *  so the transcript reader draws every kept row on the active chain. */
function relinked(recorded: readonly Row[]): Row[] {
  const kept = new Set(recorded.map((row) => row["uuid"]))
  let previous: unknown = null
  return recorded.map((row) => {
    if (typeof row["uuid"] !== "string") return row
    const parent = row["parentUuid"]
    const linked =
      typeof parent === "string" && !kept.has(parent) ? { ...row, parentUuid: previous } : row
    previous = row["uuid"]
    return linked
  })
}

/** The view of case e's files, read whole by a runner started after they were written, with the
 *  resume's record changed by `change`, and `later` user rows written after them, the session's
 *  rows relinked (`relinked`). */
async function resumedTakenUp(change: (row: Row) => Row = (row) => row, later = 0) {
  const configDir = temp()
  await cp(RESUMED, configDir, { recursive: true })
  const transcript = join(configDir, "projects", PROJECT, `${RESUMED_SESSION}.jsonl`)
  const recorded = await recordedRows(transcript)
  const chained = relinked(recorded)
  const last = recorded.at(-1)
  const after = Array.from({ length: later }, (_, index) => ({
    isSidechain: false,
    message: { content: `A later prompt, ${index}.`, role: "user" },
    parentUuid: index === 0 ? last?.["uuid"] : `later-${index - 1}`,
    sessionId: RESUMED_SESSION,
    timestamp: new Date(timeOfRow(last) + 1_000 * (index + 1)).toISOString(),
    type: "user",
    uuid: `later-${index}`,
  }))
  await writeFile(transcript, jsonl([...chained.map(change), ...after]))
  const live = running(undefined, RESUMED_SESSION, {
    transcript: { configDir, sessionId: RESUMED_SESSION },
  })
  await live.control(RESUMED_SESSION, watchRequest)
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.resumed-${replies++}`, RESUMED_SESSION)
  return { live, replay }
}

test("from a fixture of user, assistant and queue-operation rows read whole after they were written, a background subagent a SendMessage call resumed reads as its second run ended, as that call's work, and the call that started it keeps its own run and still lists it", async () => {
  const { live, replay } = await resumedTakenUp()
  try {
    await waitFor(
      async () => subagentsOf((await replay()).frames)[0]?.activity === "DONE-2",
      "the subagent's second run read",
    )
    const rows = await recordedRows(join(RESUMED, "projects", PROJECT, `${RESUMED_SESSION}.jsonl`))
    expectResumed((await replay()).frames, rows)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

test("from a fixture of user, assistant and queue-operation rows read whole with a replay's worth of rows after them, the earlier page draws the call that started a resumed subagent with its own run and the child, and the SendMessage call with the resumed run's status and no child", async () => {
  const { live, replay } = await resumedTakenUp((row) => row, AGENT_STREAM_LIMITS.historyMessages)
  try {
    await waitFor(
      async () => subagentsOf((await replay()).frames)[0]?.activity === "DONE-2",
      "the subagent's second run read",
    )
    const tail = await replay()
    expect(toolCalls(tail.frames).size).toBe(0)
    const reply = "_INBOX.resumed-page"
    await live.control(RESUMED_SESSION, historyRequest(tail.earlier ?? ""), reply)
    await waitFor(async () => live.answered(reply) !== undefined, "the earlier page")
    const page = live.answered(reply) as AgentStreamHistoryPage
    const rows = await recordedRows(join(RESUMED, "projects", PROJECT, `${RESUMED_SESSION}.jsonl`))
    expectResumed([...tail.frames, ...page.frames], rows)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

const foreignAgent = (row: Row): Row => {
  const record = row["toolUseResult"] as Row | undefined
  const other = "a0000000000000000"
  return record?.["resumedAgentId"] === undefined
    ? row
    : { ...row, toolUseResult: { ...record, resumedAgentId: other, revivedAgentId: other } }
}
const failedResume = (row: Row): Row => {
  const content = blocks(row).map((block) =>
    block["tool_use_id"] === RESUME_E ? { ...block, is_error: true } : block,
  )
  return { ...row, message: { ...(row["message"] as Row), content } }
}

test.each([
  ["whose record names an agent this session did not start", foreignAgent],
  ["whose result is an error", failedResume],
])(
  "from a fixture of user, assistant and queue-operation rows, a SendMessage %s resumes nothing",
  async (_case, change) => {
    const { live, replay } = await resumedTakenUp((row) =>
      blocks(row).some((block) => block["tool_use_id"] === RESUME_E) ? change(row) : row,
    )
    try {
      await waitFor(
        async () => subagentsOf((await replay()).frames)[0]?.activity === "DONE-2",
        "the subagent's rows read",
      )
      expect(subagentsOf((await replay()).frames)).toMatchObject([
        { id: CHILD_E, toolCallId: STARTED_E },
      ])
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)

// The second notification starts a turn after the one that took the child's end, so the child is
// read from the frame before it, and from the row of the call that started it after it.
test.each([
  ["whose record names an agent this session did not start", foreignAgent],
  ["whose result is an error", failedResume],
])(
  "from a fixture of user, assistant and queue-operation rows driven live, a SendMessage %s lists no child and leaves the subagent under the call that started it",
  async (_case, change) => {
    const { child, live, notifyAgain, replay } = await resumedLive(change)
    try {
      await waitFor(
        async () => toolResults(live.frames(RESUMED_SESSION)).get(RESUME_E) !== undefined,
        "the SendMessage call's result",
      )
      expect(child()).toMatchObject({
        activity: "DONE-1",
        id: CHILD_E,
        state: "completed",
        toolCallId: STARTED_E,
      })
      await notifyAgain()
      const { frames } = await replay()
      expect(toolResults(frames).get(RESUME_E)).toBeDefined()
      expect(toolResults(frames).get(RESUME_E)?.view).toBeUndefined()
      expect(child()).toBeUndefined()
      expect(toolResults(frames).get(STARTED_E)?.view).toMatchObject({
        children: [CHILD_E],
        started: [{ id: CHILD_E, state: "completed" }],
      })
    } finally {
      live.runner.stop()
      live.mod.close()
    }
  },
)

/**
 * A real Claude Code 2.1.310 session (`./fixtures/claude-2.1.310-nested`), whose fixture holds only
 * user, assistant and queue-operation rows and each subagent's meta file: the session starts a
 * subagent in the background, which starts a subagent of its own in the background and replies;
 * Claude Code keeps the second one's files beside the first's, its meta file naming its parent
 * (`parentAgentId`) and the call that started it, and tells the session that each finished.
 */
const NESTED = join(import.meta.dir, "fixtures", "claude-2.1.310-nested")
const NESTED_SESSION = "638c00e3-d9d8-4734-b383-e82cc5632720"
const CHILD_G = "a1086db7cc924ddaf"
const GRANDCHILD_G = "a9fc88c7afdbdae4f"
/** The session's call that starts the child, and the child's own call that starts the grandchild. */
const START_G = "toolu_01Y7rZgsf4rMUG866nrnTQVK"
const OWN_START_G = "toolu_017jFhwmbDzb4zew1yXNvFMJ"

test("from a fixture of user, assistant and queue-operation rows read whole, a subagent a background subagent started in the background is listed under that subagent's call, with its own page, and ends with Claude Code's notice of it", async () => {
  const configDir = temp()
  await cp(NESTED, configDir, { recursive: true })
  const rows = await recordedRows(join(NESTED, "projects", PROJECT, `${NESTED_SESSION}.jsonl`))
  const notified = rows.find(
    (row) =>
      (row["origin"] as Row | undefined)?.["kind"] === "task-notification" &&
      String((row["message"] as Row | undefined)?.["content"]).includes(
        `<task-id>${GRANDCHILD_G}</task-id>`,
      ),
  )
  // Relinked, so the replay draws the call that started the child, whose row keeps the child's
  // cursor once the child leaves the frame.
  await writeFile(
    join(configDir, "projects", PROJECT, `${NESTED_SESSION}.jsonl`),
    jsonl(relinked(rows)),
  )
  const live = running(undefined, NESTED_SESSION, {
    transcript: { configDir, sessionId: NESTED_SESSION },
  })
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.nested-${replies++}`, NESTED_SESSION)
  const page = async (cursor: string | undefined): Promise<AgentStreamHistoryPage> => {
    const reply = `_INBOX.nested-page-${replies++}`
    await live.control(NESTED_SESSION, historyRequest(cursor ?? ""), reply)
    await waitFor(async () => live.answered(reply) !== undefined, `the page on ${reply}`)
    return live.answered(reply) as AgentStreamHistoryPage
  }
  const listed = async (id: string) =>
    subagentsOf((await replay()).frames).find((child) => child.id === id)
  try {
    await live.control(NESTED_SESSION, watchRequest)
    await waitFor(
      async () => (await listed(GRANDCHILD_G))?.activity === "DONE-G",
      "the subagent's own subagent read",
    )
    const grandchild = await listed(GRANDCHILD_G)
    expect(grandchild).toMatchObject({
      agent: "general-purpose",
      endedAt: timeOfRow(notified),
      state: "completed",
      title: "grandchild-g",
      toolCallId: OWN_START_G,
    })
    const ownPage = await page(grandchild?.transcript)
    expect(
      ownPage.frames.flatMap((frame) =>
        frame.kind === "message"
          ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
          : [],
      ),
    ).toContain("DONE-G")

    // Claude Code hands the session both notices, the child's and then the grandchild's, before
    // the one reply that answers them, so they start one turn, which took both ends and keeps both
    // children; the row of the call that started the child keeps its cursor too.
    let tail = await replay()
    await waitFor(async () => {
      tail = await replay()
      return toolResults(tail.frames).get(START_G) !== undefined
    }, "the result of the call that started the subagent")
    expect(subagentsOf(tail.frames).map(({ id }) => id)).toEqual([CHILD_G, GRANDCHILD_G])
    const started = toolResults(tail.frames).get(START_G)?.view
    expect(started).toMatchObject({ started: [{ id: CHILD_G, state: "completed" }] })
    const childPage = await page(
      started?.kind === "subagent" ? started.started?.[0]?.transcript : undefined,
    )
    expect(toolResults(childPage.frames).get(OWN_START_G)).toMatchObject({
      status: "completed",
      view: { children: [GRANDCHILD_G], kind: "subagent" },
    })
    // The session's transcript is read whole before the child's rows that start the grandchild, so
    // the grandchild's notice is drawn naming no subagent; once those rows link the grandchild, the
    // notice is drawn again naming it.
    const notice = tail.frames.findLast(
      (frame) => frame.kind === "message" && frame.message.id === `e:${String(notified?.["uuid"])}`,
    )
    expect(notice?.kind === "message" && notice.message.subagentIds).toEqual([GRANDCHILD_G])

    // The session's next prompt, after that reply, starts the next turn, which takes both.
    const last = rows.at(-1)
    await appendFile(
      join(configDir, "projects", PROJECT, `${NESTED_SESSION}.jsonl`),
      jsonl([
        {
          isSidechain: false,
          message: { content: "Reply only 'ok'.", role: "user" },
          parentUuid: last?.["uuid"],
          promptSource: "sdk",
          sessionId: NESTED_SESSION,
          timestamp: new Date(timeOfRow(last) + 1_000).toISOString(),
          type: "user",
          uuid: "next-prompt",
        },
      ]),
    )
    await waitFor(
      async () => subagentsOf((await replay()).frames).length === 0,
      "the session's next turn",
    )
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * A real Claude Code 2.1.310 session (`./fixtures/claude-2.1.310-nested-taskstop`), whose fixture
 * holds only user, assistant and queue-operation rows, the `queued_command` attachment of a notice
 * delivered mid-turn and each subagent's meta file: the session starts a subagent in the
 * background, which starts a subagent of its own in the background, waits 20 s, stops it with
 * `TaskStop` and replies. Claude Code refuses that stop with an error, the second subagent runs on,
 * waiting on a background command of its own, and the session is told that the first finished; no
 * row records the second one's end.
 */
const REFUSED = join(import.meta.dir, "fixtures", "claude-2.1.310-nested-taskstop")
const REFUSED_SESSION = "eb031160-b2e1-42d8-b3f0-d8ee4bf1928c"
const CHILD_H = "a0b33ef827c5f7172"
const GRANDCHILD_H = "a328d5a417a27d70e"
/** The child's own call that starts the grandchild, and its `TaskStop` of it. */
const OWN_START_H = "toolu_011CyBes8wGDGreRiNHcXVVT"
const OWN_STOP_H = "toolu_01NCDDe5oDTF26CHZStJkTkJ"

// Claude Code 2.1.310 lets a subagent stop only a task it owns, and a background subagent's task is
// its own, so it refuses the subagent's stop: the subagent that stop named runs on.
test("from a fixture of user, assistant, queue-operation and queued-notice rows read whole, a subagent a background subagent started in the background, whose TaskStop of it Claude Code refused, runs on through the refusal and its parent's end", async () => {
  const configDir = temp()
  await cp(REFUSED, configDir, { recursive: true })
  const live = running(undefined, REFUSED_SESSION, {
    transcript: { configDir, sessionId: REFUSED_SESSION },
  })
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.refused-${replies++}`, REFUSED_SESSION)
  const listed = async (id: string) =>
    subagentsOf((await replay()).frames).find((child) => child.id === id)
  try {
    await live.control(REFUSED_SESSION, watchRequest)
    await waitFor(async () => (await listed(CHILD_H))?.state === "completed", "the child's end")
    await waitFor(async () => (await listed(GRANDCHILD_H)) !== undefined, "the grandchild's start")
    const grandchild = await listed(GRANDCHILD_H)
    expect(grandchild).toMatchObject({ state: "running", toolCallId: OWN_START_H })
    expect(grandchild?.endedAt).toBeUndefined()
    const childPage = async () => {
      const reply = `_INBOX.refused-page-${replies++}`
      await live.control(
        REFUSED_SESSION,
        historyRequest((await listed(CHILD_H))?.transcript ?? ""),
        reply,
      )
      await waitFor(async () => live.answered(reply) !== undefined, `the page on ${reply}`)
      return toolResults((live.answered(reply) as AgentStreamHistoryPage).frames)
    }
    await waitFor(
      async () => (await childPage()).get(OWN_STOP_H)?.status === "failed",
      "the child's refused stop on its page",
    )
    expect((await childPage()).get(OWN_START_H)?.status).toBe("in_progress")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * A real Claude Code 2.1.310 session (`./fixtures/claude-2.1.310-nested-mid-turn`), recorded for
 * this test, whose fixture holds only user, assistant and queue-operation rows, the
 * `queued_command` attachment of each notice taken mid-turn and each subagent's meta file: the
 * session starts a subagent in the background and runs a 75 s command; that subagent starts one of
 * its own in the background and runs a 30 s command, during which the second replies and finishes.
 * Claude Code hands the second one's notice to the first, which takes it mid-turn once its command
 * returns, as an attachment of its own rows; the session's rows hold only the queue's `enqueue`
 * and `remove` of it.
 */
const MID_TURN = join(import.meta.dir, "fixtures", "claude-2.1.310-nested-mid-turn")
const MID_TURN_SESSION = "61066fcf-20fd-48f3-adea-6a9acd33f371"
const CHILD_K = "a26921e336f25ee54"
const GRANDCHILD_K = "ac6ff7da135c1a611"
/** The child's own call that starts the grandchild. */
const OWN_START_K = "toolu_01J6yvtHtuBoG3iuHwM9Hw2b"

/**
 * The view of the mid-turn session, its child's rows each changed by `change`, read whole until
 * the child's rows are read through and the child has ended; `launchOnPage` is the result of the
 * child's own call that started the grandchild, on the child's page.
 */
async function midTurnRead(change: (row: Row) => Row = (row) => row) {
  const configDir = temp()
  await cp(MID_TURN, configDir, { recursive: true })
  const childFile = childFileOf(configDir, MID_TURN_SESSION, CHILD_K, ".jsonl")
  await writeFile(childFile, jsonl((await recordedRows(childFile)).map(change)))
  const live = running(undefined, MID_TURN_SESSION, {
    transcript: { configDir, sessionId: MID_TURN_SESSION },
  })
  let replies = 0
  const replay = () => replayNaming(live, `_INBOX.mid-turn-${replies++}`, MID_TURN_SESSION)
  const listed = async (id: string) =>
    subagentsOf((await replay()).frames).find((child) => child.id === id)
  const launchOnPage = async () => {
    const reply = `_INBOX.mid-turn-page-${replies++}`
    await live.control(
      MID_TURN_SESSION,
      historyRequest((await listed(CHILD_K))?.transcript ?? ""),
      reply,
    )
    await waitFor(async () => live.answered(reply) !== undefined, `the page on ${reply}`)
    return toolResults((live.answered(reply) as AgentStreamHistoryPage).frames).get(OWN_START_K)
  }
  try {
    await live.control(MID_TURN_SESSION, watchRequest)
    await waitFor(async () => {
      const child = await listed(CHILD_K)
      return child?.state === "completed" && child.activity === "WAITED-K"
    }, "the child's rows read through and its end")
  } catch (error) {
    live.runner.stop()
    live.mod.close()
    throw error
  }
  return { launchOnPage, listed, live }
}

// The attachment in the child's rows is the only record of the grandchild's end.
test("from a fixture of user, assistant, queue-operation and queued-notice rows read whole, a subagent a background subagent started in the background ends with Claude Code's notice of it that the background subagent took mid-turn", async () => {
  const childRows = await recordedRows(childFileOf(MID_TURN, MID_TURN_SESSION, CHILD_K, ".jsonl"))
  const taken = childRows.find((row) => row["type"] === "attachment")
  const { launchOnPage, listed, live } = await midTurnRead()
  try {
    expect(await listed(GRANDCHILD_K)).toMatchObject({
      activity: "DONE-K",
      endedAt: timeOfRow(taken),
      state: "completed",
      toolCallId: OWN_START_K,
    })
    expect(await launchOnPage()).toMatchObject({ endedAt: timeOfRow(taken), status: "completed" })
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

// Only an attachment Claude Code writes in the task-notification mode is a notice: the same words
// queued as a prompt, as a person's typed line is, are that prompt's words and end nothing.
test("from a fixture of user, assistant, queue-operation and queued-notice rows read whole, a prompt a background subagent took mid-turn whose words are a notice that its own subagent finished leaves that subagent running", async () => {
  const { launchOnPage, listed, live } = await midTurnRead((row) => {
    const attachment = row["attachment"] as Row | undefined
    return attachment?.["type"] === "queued_command"
      ? {
          ...row,
          attachment: { ...attachment, commandMode: "prompt", origin: { kind: "composer" } },
        }
      : row
  })
  try {
    const grandchild = await listed(GRANDCHILD_K)
    expect(grandchild).toMatchObject({ state: "running", toolCallId: OWN_START_K })
    expect(grandchild?.endedAt).toBeUndefined()
    expect((await launchOnPage())?.status).toBe("in_progress")
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})

/**
 * A real Claude Code 2.1.311 session killed (`kill -USR1`) and resumed while two background
 * subagents ran (`./fixtures/claude-2.1.311-restart`, the API request records dropped, each
 * attachment row cut to its type and the run's paths replaced): `RESTART_WAITING`, which Claude
 * Code had reported completed while it waits on work of its own, and `RESTART_STOPPED`, started
 * in the last turn before the kill. At the resume Claude Code writes its notice that
 * `RESTART_STOPPED` didn't finish, to the transcript alone (`queueTranscriptOnly`), and the
 * person's next prompt starts the next turn.
 */
const RESTART = join(import.meta.dir, "fixtures", "claude-2.1.311-restart")
const RESTART_SESSION = "028c9d51-8fa6-4d2c-8e53-56648db03710"
const RESTART_STOPPED = "a4b33346f64a50752"
const RESTART_WAITING = "ada15a073aaf7f505"
/** A start of the resumed process: between the last row the killed process wrote (14:41:03.763)
 *  and the first the new one wrote (14:41:52.542), at or before its first MCP log (14:41:50.381). */
const RESTARTED_AT = Date.parse("2026-12-21T14:41:50.000Z")

/** The recorded session's rows, its transcript written through the row before the resume's
 *  queue records of the notice, and the options of a view that takes it up as the resumed
 *  process does. */
async function resumedSession() {
  const configDir = temp()
  await cp(RESTART, configDir, { recursive: true })
  const transcript = join(configDir, "projects", PROJECT, `${RESTART_SESSION}.jsonl`)
  const rows = await recordedRows(transcript)
  const notice = rows.findIndex((row) => row["queueTranscriptOnly"] === true)
  const prompt = rows.findIndex((row, index) => index > notice && row["promptSource"] === "sdk")
  const beforeNotice = rows.findLastIndex(
    (row, index) => index < notice && row["type"] !== "queue-operation",
  )
  if (notice === -1 || prompt === -1) throw new Error("Expected the notice and the next prompt")
  await writeFile(transcript, jsonl(rows.slice(0, beforeNotice + 1)))
  return {
    afterNotice: rows.slice(beforeNotice + 1, notice + 1),
    fromPrompt: rows.slice(prompt),
    noticeRow: rows[notice] ?? {},
    options: {
      transcript: { configDir, processStarted: RESTARTED_AT, sessionId: RESTART_SESSION },
    },
    transcript,
  }
}

/** Each subagent the newest `subagents` frame of `frames` pins, as its id, state and end. */
function pinnedEnds(frames: readonly AgentStreamFrame[]): unknown[] {
  return subagentsOf(frames)
    .map(({ endedAt, id, state }) => [id, state, endedAt])
    .sort()
}

/** The frame of `frames` that draws the row `uuid` as an event, where one does. */
function eventFrame(frames: readonly AgentStreamFrame[], uuid: unknown) {
  const frame = frames.find(
    (each) => each.kind === "message" && each.message.id === `e:${String(uuid)}`,
  )
  return frame?.kind === "message" ? frame.message : undefined
}

// Claude Code's notice at the resume is its own row under the task-notification origin, with no
// `turnOrigin`: the view draws it as Claude Code's notice naming the subagent it is about, with
// its summary alone, live and in a later process's replay, never as a prompt.
test("Claude Code 2.1.311's notice at a resume that a background subagent didn't finish is drawn as its notice naming that subagent, with its summary alone, live and after a reload", async () => {
  const { afterNotice, noticeRow, options, transcript } = await resumedSession()
  const id = noticeRow["uuid"]
  const words = String((noticeRow["message"] as Row | undefined)?.["content"])
  const summary = /<summary>(.*)<\/summary>/.exec(words)?.[1]
  const output = /<output-file>(.*)<\/output-file>/.exec(words)?.[1] ?? ""
  const note = /<note>([^<]*)/.exec(words)?.[1]?.slice(0, 40) ?? ""
  expect([summary ?? "", output, note].map((part) => part.length > 0)).toEqual([true, true, true])
  const shown = {
    parts: [
      { text: "Claude Code task notification:", type: "text" },
      { text: summary, type: "text" },
    ],
    subagentIds: [RESTART_STOPPED],
  }
  const live = running(undefined, RESTART_SESSION, options)
  try {
    await live.control(RESTART_SESSION, watchRequest)
    await waitFor(
      async () => subagentsOf(live.frames(RESTART_SESSION)).length > 0,
      "the session taken up",
    )
    await appendFile(transcript, jsonl(afterNotice))
    await waitFor(
      async () => eventFrame(live.frames(RESTART_SESSION), id) !== undefined,
      "the notice's event",
    )
    expect(eventFrame(live.frames(RESTART_SESSION), id)).toMatchObject(shown)
    for (const hidden of [output, note]) {
      expect(JSON.stringify(eventFrame(live.frames(RESTART_SESSION), id))).not.toContain(hidden)
    }
  } finally {
    live.runner.stop()
    live.mod.close()
  }
  const reloaded = running(undefined, RESTART_SESSION, options)
  try {
    await reloaded.control(RESTART_SESSION, watchRequest)
    // The reloaded runner links the subagent once it reads its file, after the transcript, and
    // sends the notice's event again then, naming it: a replay before that draws the notice
    // unnamed, as the frame that follows it names it.
    await waitFor(
      async () =>
        subagentsOf(reloaded.frames(RESTART_SESSION)).some(({ id }) => id === RESTART_STOPPED),
      "the subagent linked",
    )
    const replay = await replayNaming(reloaded, "_INBOX.reloaded-notice", RESTART_SESSION)
    expect(eventFrame(replay.frames, id)).toMatchObject(shown)
    const asPrompt = replay.frames.some(
      (frame) => frame.kind === "message" && frame.message.id === `u:${String(id)}`,
    )
    expect(asPrompt).toBe(false)
    for (const hidden of [output, note]) {
      expect(JSON.stringify(eventFrame(replay.frames, id))).not.toContain(hidden)
    }
  } finally {
    reloaded.runner.stop()
    reloaded.mod.close()
  }
})

// A viewer's watch restores the transcript at once, while the session's records read it on their
// own follower: here that follower finds the transcript only once the restore has read the
// notice, so the records link the subagent the notice names (its call's result row, before the
// notice) after the restore drew the notice naming none.
test("Claude Code 2.1.311's notice at a resume that a restore draws before the session's records link the subagent it names is drawn naming that subagent once they do", async () => {
  const { afterNotice, noticeRow, options, transcript } = await resumedSession()
  await appendFile(transcript, jsonl(afterNotice))
  const id = noticeRow["uuid"]
  const held = Promise.withResolvers<void>()
  const reloaded = running(undefined, RESTART_SESSION, {
    transcript: {
      ...options.transcript,
      discover: async () => {
        await held.promise
        return transcript
      },
    },
  })
  try {
    await reloaded.control(RESTART_SESSION, watchRequest)
    const restored = await replayNaming(reloaded, "_INBOX.notice-restored", RESTART_SESSION)
    held.resolve()
    await waitFor(
      async () =>
        subagentsOf(reloaded.frames(RESTART_SESSION)).some(({ id }) => id === RESTART_STOPPED),
      "the subagent linked",
    )
    const linked = await replayNaming(reloaded, "_INBOX.notice-linked", RESTART_SESSION)
    expect([
      eventFrame(restored.frames, id)?.subagentIds,
      eventFrame(linked.frames, id)?.subagentIds,
    ]).toEqual([undefined, [RESTART_STOPPED]])
  } finally {
    reloaded.runner.stop()
    reloaded.mod.close()
  }
})

// A finished subagent leaves the pins at the turn after the one that took its end. The restart
// ended both subagents with the killed process, at its end, in its last turn; the notice, which
// Claude Code writes to the transcript alone and answers in no turn of its own, ends the one it
// names at its own time and starts no turn. So both stay pinned, incomplete, until the person's
// next prompt starts a turn, live and after a reload.
test("two background subagents a restart of Claude Code 2.1.311 cut stay pinned as incomplete through its notice at the resume, the noticed one ended at the notice, until the person's next prompt, live and after a reload", async () => {
  const { afterNotice, fromPrompt, noticeRow, options, transcript } = await resumedSession()
  const cut = [
    [RESTART_STOPPED, "incomplete", Date.parse(String(noticeRow["timestamp"]))],
    [RESTART_WAITING, "incomplete", RESTARTED_AT - 1],
  ]
  const live = running(undefined, RESTART_SESSION, options)
  try {
    await live.control(RESTART_SESSION, watchRequest)
    await waitFor(
      async () => subagentsOf(live.frames(RESTART_SESSION)).length > 0,
      "the session taken up",
    )
    expect(pinnedEnds(live.frames(RESTART_SESSION))).toEqual([
      [RESTART_STOPPED, "incomplete", RESTARTED_AT - 1],
      [RESTART_WAITING, "incomplete", RESTARTED_AT - 1],
    ])
    await appendFile(transcript, jsonl(afterNotice))
    await waitFor(
      async () => eventFrame(live.frames(RESTART_SESSION), noticeRow["uuid"]) !== undefined,
      "the notice's event",
    )
    await settle()
    expect(pinnedEnds(live.frames(RESTART_SESSION))).toEqual(cut)
  } finally {
    live.runner.stop()
    live.mod.close()
  }

  const reloaded = running(undefined, RESTART_SESSION, options)
  try {
    await reloaded.control(RESTART_SESSION, watchRequest)
    const replay = await replayNaming(reloaded, "_INBOX.reloaded-pins", RESTART_SESSION)
    expect(pinnedEnds(replay.frames)).toEqual(cut)
    await appendFile(transcript, jsonl(fromPrompt))
    await waitFor(
      async () => subagentsOf(reloaded.frames(RESTART_SESSION)).length === 0,
      "the person's next prompt",
      () => JSON.stringify(pinnedEnds(reloaded.frames(RESTART_SESSION))),
    )
  } finally {
    reloaded.runner.stop()
    reloaded.mod.close()
  }

  const afterPrompt = running(undefined, RESTART_SESSION, options)
  try {
    await afterPrompt.control(RESTART_SESSION, watchRequest)
    const replay = await replayNaming(afterPrompt, "_INBOX.after-prompt", RESTART_SESSION)
    expect(subagentsOf(replay.frames)).toEqual([])
  } finally {
    afterPrompt.runner.stop()
    afterPrompt.mod.close()
  }
})

// A prompt joins the turn that is open, as each notice of a batch does, and a turn closes at a
// response or at the row Claude Code writes where a person interrupts it: a turn a person
// interrupted before any answer is over, so the person's next prompt starts a turn of its own, and
// a subagent that ended in the interrupted turn leaves the pins there.
test("a prompt after a turn a person interrupted before any answer starts a turn of its own, and a subagent that ended in the interrupted turn leaves the pins", async () => {
  const lists: string[][] = []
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
      setSubagents: (_subject, list) => {
        lists.push(list.map(({ id }) => id))
        return []
      },
    },
    sessionId: SESSION,
    warn: () => {},
  })
  const fed = (row: Row) => records.row(row, { body: new Uint8Array(), start: 0 })
  const prompt = (uuid: string, parent: string | null, offset: number) =>
    chainRow(uuid, parent, offset, {
      message: { content: "Go on.", role: "user" },
      promptSource: "sdk",
      type: "user",
    })
  records.caughtUp()
  try {
    for (const row of [
      prompt("first", null, 0),
      chainRow("launch", "first", 100, {
        message: {
          content: [
            {
              id: BACKGROUND_CALL,
              input: { description: "Watch the build", prompt: "watch", run_in_background: true },
              name: "Agent",
              type: "tool_use",
            },
          ],
          id: "msg_launch",
          role: "assistant",
        },
        type: "assistant",
      }),
      chainRow("launched", "launch", 110, {
        message: {
          content: [{ content: "Launched.", tool_use_id: BACKGROUND_CALL, type: "tool_result" }],
          role: "user",
        },
        toolUseResult: { agentId: BACKGROUND_AGENT, isAsync: true, status: "async_launched" },
        type: "user",
      }),
      prompt("second", "launched", 1_000),
      // Claude Code hands a notice that comes while a turn runs to that turn, as a queued command.
      chainRow("notified", "second", 1_500, {
        attachment: {
          commandMode: "task-notification",
          prompt: [
            "<task-notification>",
            `<task-id>${BACKGROUND_AGENT}</task-id>`,
            "<status>completed</status>",
            '<summary>Agent "Watch the build" finished</summary>',
            "</task-notification>",
          ].join("\n"),
          type: "queued_command",
        },
        type: "attachment",
      }),
      chainRow("interrupted", "notified", 1_600, {
        message: {
          content: [{ text: "[Request interrupted by user]", type: "text" }],
          role: "user",
        },
        type: "user",
      }),
    ]) {
      fed(row)
    }
    await waitFor(async () => lists.at(-1)?.length === 1, "the subagent that ended in the turn")
    fed(prompt("third", "interrupted", 2_000))
    await settle()
    expect(lists.at(-1)).toEqual([])
  } finally {
    records.stop()
  }
})

test("a SendMessage call read before the notification of the run before, and dated after that run's end, takes the next run once that notification is read: the resumed run's rows are read, live and on its page, as when the call is read after it", async () => {
  const session = await recordedSession(RESUMED, RESUMED_SESSION, CHILD_E)
  const { childRows, configDir, launch, live, notify, rows } = session
  const transcript = join(configDir, "projects", PROJECT, `${RESUMED_SESSION}.jsonl`)
  const childFile = childFileOf(configDir, RESUMED_SESSION, CHILD_E, ".jsonl")
  const resumedRow = rows.findIndex((row) =>
    blocks(row).some((block) => block["tool_use_id"] === RESUME_E),
  )
  const [firstNotice = -1, secondNotice = -1] = rows.flatMap((row, index) =>
    (row["origin"] as Row | undefined)?.["kind"] === "task-notification" ? [index] : [],
  )
  const secondRun = childRows.findIndex((row) => row["isMeta"] === true)
  const child = () => subagentsOf(live.frames(RESUMED_SESSION))[0]
  try {
    expect(timeOfRow(rows[resumedRow])).toBeGreaterThanOrEqual(timeOfRow(rows[firstNotice]))
    await writeFile(
      childFileOf(configDir, RESUMED_SESSION, CHILD_E, ".meta.json"),
      await readFile(childFileOf(RESUMED, RESUMED_SESSION, CHILD_E, ".meta.json")),
    )
    await writeFile(childFile, jsonl(childRows.slice(0, secondRun)))
    live.mod.push(callStep(rows, STARTED_E, "launch"))
    await launch()
    const launched = rows.findIndex((row) =>
      blocks(row).some((block) => block["tool_use_id"] === STARTED_E),
    )
    await appendFile(transcript, jsonl(rows.slice(launched + 1, firstNotice)))
    live.mod.push(callStep(rows, RESUME_E, "resume"))
    const resumed = rows[resumedRow]
    live.mod.push({
      at: timeOfRow(resumed),
      door: "tool-result",
      kind: "append",
      message: {
        content: (resumed?.["message"] as Row | undefined)?.["content"] as ModContentBlock[],
        role: "user",
        type: "user",
      },
      origin: { kind: "tool", tool: "SendMessage" },
      uuid: String(resumed?.["uuid"]),
    })
    await appendFile(transcript, jsonl(rows.slice(firstNotice + 1, resumedRow + 1)))
    await waitFor(
      async () => toolCalls(live.frames(RESUMED_SESSION)).get(RESUME_E) !== undefined,
      "the SendMessage call drawn",
    )
    await notify(rows[firstNotice])
    await appendFile(childFile, jsonl(childRows.slice(secondRun)))
    await waitFor(async () => child()?.activity === "DONE-2", "the resumed run's reply")
    expectResumed(live.frames(RESUMED_SESSION), rows, false)
    await notify(...rows.slice(resumedRow + 1, secondNotice + 1))
    await waitFor(async () => child()?.state === "completed", "the second notification")
    expectResumed(live.frames(RESUMED_SESSION), rows)
    const own = await session.page(child()?.transcript ?? "")
    expect(
      own.frames.some(
        (frame) =>
          frame.kind === "message" &&
          frame.message.parts.some((part) => part.type === "text" && part.text.includes("DONE-2")),
      ),
    ).toBe(true)
  } finally {
    live.runner.stop()
    live.mod.close()
  }
})
