import { expect, spyOn, test } from "bun:test"
import { readFileSync } from "node:fs"
import * as fsPromises from "node:fs/promises"
import { appendFile, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import { historyRequest, replayRequest } from "./agent-stream-harness"
import {
  callPartIn,
  callStatusIn,
  FIXTURES,
  keepDeliveries,
  keyOf,
  kinds,
  NOW,
  older,
  padding,
  type RowFrame,
  RUNNING_OUTPUT,
  rollout,
  rows,
  SESSION,
  viewer,
} from "./codex-history-harness"

// A Codex session's subagents: each one's own rows, read from its rollout through the cursor its
// entry carries, its card's last calls, and the pictures its rows hold.

const directories = temporaryDirectories("codex-subagent-pages-")

/** A recorded Codex 0.171.0 terminal session whose turn starts a task with `create_thread`, and
 *  that task's own rollout, whose one command is `wc -l < notes.txt` (`TASK_COMMAND`). */
const TASK_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_ROLLOUT = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks-child.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_THREAD = "01a28a83-b04b-7210-9c04-b4432377099b"
const TASK_COMMAND = "call_DVvzE6m1YqnS7V6FYHkVhghW"

/** The session's own `exec_command` `make test`, whose output says its process runs on, and
 *  whose record has not come. */
const YIELDED = [
  {
    timestamp: "2026-12-18T18:56:57.000Z",
    type: "response_item",
    payload: {
      arguments: JSON.stringify({ cmd: "make test" }),
      call_id: "call_yielded",
      id: "fc_yielded",
      name: "exec_command",
      type: "function_call",
    },
  },
  {
    timestamp: "2026-12-18T18:57:07.000Z",
    type: "response_item",
    payload: {
      call_id: "call_yielded",
      id: "fco_yielded",
      output: RUNNING_OUTPUT,
      type: "function_call_output",
    },
  },
].map((line) => JSON.stringify(line))

// A command whose output says its process runs on is work of its call that its record ends
// (`CodexSubagents.command`), and every place that draws it reads that work: one this process
// follows runs, and one an earlier process ran, whose record never came, ended with that process.
const yieldedCommands = [
  ["while its process runs", NOW, "in_progress"],
  ["where an earlier process ran it", 1_800_000_000_000, "incomplete"],
] as const
test.each(yieldedCommands)(
  "reads a command whose output says its process runs on alike in the session's rows, on a page of earlier turns, and in a task's rows and card, %s",
  async (_label, now, status) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    await writeFile(
      path,
      rollout([
        ...TASK_SESSION.slice(0, 5),
        ...YIELDED,
        ...padding(AGENT_STREAM_LIMITS.historyMessages + 1),
      ]),
    )
    const output = JSON.parse(TASK_ROLLOUT[5] ?? "{}")
    await writeFile(
      join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
      rollout([
        ...TASK_ROLLOUT.slice(0, 4),
        JSON.stringify({ ...output, payload: { ...output.payload, output: RUNNING_OUTPUT } }),
      ]),
    )
    const host = viewer(now)
    try {
      await host.watch()
      await host.follow(path, directory)
      const card = await until("the task's command on its card", () => {
        const listed = host.frames().findLast((frame) => frame.kind === "subagents")
        const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
        return task?.recentCalls === undefined ? undefined : task
      })
      const replay = await host.ask<AgentStreamReplay>(replayRequest)
      expect(rows(replay.frames).map(keyOf)).not.toContain("t:call_yielded")
      const paged = older(await host.pages(replay.earlier))
      const taskPage = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
      const statusOf = (frames: readonly RowFrame[], call: string) => {
        const result = frames.findLast(
          (frame) => frame.kind === "tool-result" && frame.result.toolCallId === call,
        )
        return result?.kind === "tool-result" ? result.result.status : undefined
      }
      expect({
        card: card.recentCalls?.find((call) => call.toolName === "exec_command")?.status,
        page: statusOf(paged, "call_yielded"),
        rows: statusOf(rows(host.frames()), "call_yielded"),
        taskRows: statusOf(rows(taskPage.frames), TASK_COMMAND),
      }).toEqual({ card: status, page: status, rows: status, taskRows: status })
    } finally {
      await host.stop()
    }
  },
)

/** A recorded Codex 0.171.0 session whose `spawn_agent` (`SPAWN`) starts one subagent with
 *  multi-agent V2, which a later `SubAgentActivity` of kind `completed` ends (`SPAWNED_END`). */
const V2_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-v2.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const SPAWN = "call_6dsVbCnsZAk9199AjqNiT0ho"
const SPAWNED_END = V2_SESSION.findIndex((line) => line.includes('"kind":"completed"'))

// A V2 spawn's result reads as its child does, and its child can outlive the result's place in the
// ring: a viewer holds that result from a page, and the record of the child's end sends the result
// again, read alone from the rollout as the page read it, with the child's end.
test("sends again a V2 spawn's result that only a page holds once its child's end comes", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  const spawned = V2_SESSION.findIndex(
    (line) => line.includes('"function_call_output"') && line.includes(SPAWN),
  )
  await writeFile(
    path,
    rollout([
      ...V2_SESSION.slice(0, spawned + 1),
      ...padding(AGENT_STREAM_LIMITS.historyMessages + 1),
    ]),
  )
  const ended = Date.parse(JSON.parse(V2_SESSION[SPAWNED_END] ?? "{}").timestamp)
  const host = viewer(NOW)
  try {
    await host.watch()
    await host.follow(path, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    expect(rows(replay.frames).map(keyOf)).not.toContain(`t:${SPAWN}`)
    const paged = older(await host.pages(replay.earlier)).find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === SPAWN,
    )
    if (paged?.kind !== "tool-result") throw new Error("Expected the spawn's result on a page")
    expect(paged.result.status).toBe("in_progress")
    await appendFile(path, rollout([V2_SESSION[SPAWNED_END] ?? ""]))
    const sent = await until("the spawn's result sent again", () =>
      host
        .frames()
        .findLast(
          (frame) =>
            frame.kind === "tool-result" &&
            frame.result.toolCallId === SPAWN &&
            frame.result.status === "completed",
        ),
    )
    expect(sent.kind === "tool-result" ? sent.result : undefined).toEqual({
      ...paged.result,
      endedAt: ended,
      status: "completed",
    })
  } finally {
    await host.stop()
  }
})

/** The line of a task's own rollout in which its `apply_patch` call asks to add a file, which no
 *  output follows: its process ended during the call. */
const TASK_PATCH = JSON.stringify({
  timestamp: "2026-12-18T18:57:00.250Z",
  type: "response_item",
  payload: {
    call_id: "call_task_patch",
    id: "ctc_task_patch",
    input: "*** Begin Patch\n*** Add File: count.txt\n+3\n*** End Patch\n",
    name: "apply_patch",
    status: "completed",
    type: "custom_tool_call",
  },
})

/**
 * The call of the tool `toolName` on the card of the task the recorded session starts, and the
 * rows of the task's page, read by a host that began to follow the session at `now`, where the
 * task's own rollout ends with `last`, that call with no output.
 */
async function unansweredTaskCall(now: number, last: string, toolName: string) {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([...TASK_ROLLOUT.slice(0, 3), last]),
  )
  const host = viewer(now)
  try {
    await host.watch()
    await host.follow(path, directory)
    const card = await until(`the task's ${toolName} call on its card`, () => {
      const listed = host.frames().findLast((frame) => frame.kind === "subagents")
      const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
      return task?.recentCalls?.some((call) => call.toolName === toolName) === true
        ? task
        : undefined
    })
    const taskPage = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
    return {
      call: card.recentCalls?.find((call) => call.toolName === toolName),
      page: rows(taskPage.frames),
    }
  } finally {
    await host.stop()
  }
}

// A task whose process ended during its `apply_patch` has ended, so its page and its card read
// the call it left with no result `incomplete`; while that process runs, the call runs.
const patchingTasks = [
  ["while its process runs", NOW, "in_progress"],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete"],
] as const
test.each(patchingTasks)(
  "reads a task's apply_patch call with no result alike on its page and its card, %s",
  async (_label, now, status) => {
    const { call, page } = await unansweredTaskCall(now, TASK_PATCH, "apply_patch")
    expect({ card: call?.status, page: callStatusIn(page, "call_task_patch") }).toEqual({
      card: status,
      page: status,
    })
  },
)

/** The line of a task's own rollout in which it starts a subagent of its own with V1's
 *  `spawn_agent`, which no output follows: its process ended during the call. */
const TASK_SPAWN = JSON.stringify({
  timestamp: "2026-12-18T18:57:00.250Z",
  type: "response_item",
  payload: {
    arguments: JSON.stringify({ message: "Count the lines of notes.txt." }),
    call_id: "call_task_spawn",
    id: "fc_task_spawn",
    name: "spawn_agent",
    namespace: "multi_agent_v1",
    type: "function_call",
  },
})

// A subagent call whose turn ended with no result started no task its records name, so it is
// titled by its tool's name, on the task's card as on its page.
const spawningTasks = [
  ["while its process runs", NOW, "in_progress", "Count the lines of notes.txt."],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete", "spawn_agent"],
] as const
test.each(spawningTasks)(
  "titles a task's own spawn_agent call with no result alike on its page and its card, %s",
  async (_label, now, status, title) => {
    const { call, page } = await unansweredTaskCall(now, TASK_SPAWN, "spawn_agent")
    const part = callPartIn(page, "call_task_spawn")
    expect({
      card: { kind: call?.kind, status: call?.status, title: call?.title ?? call?.toolName },
      page: { kind: part?.kind, status: part?.status, title: part?.title },
    }).toEqual({
      card: { kind: "subagent", status, title },
      page: { kind: "subagent", status, title },
    })
  },
)

const CHILD_THREAD = "01a28853-bd72-7e81-abef-00f93d2243c0"
/** The picture the committed rollout's `view_image` output holds, as base64. */
const PICTURE =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

test("follows the subagent's own rollout beside the session's, and answers its rows and a picture's bytes through the cursors the frames carry", async () => {
  const directory = directories()
  const path = join(
    directory,
    "rollout-2026-11-13T23-59-00-01a1d759-d095-7453-9f17-07e18e58c9be.jsonl",
  )
  const inbox = codexInboxDirectory(directory, SESSION)
  await writeFile(path, rollout(kinds))
  await writeFile(
    join(directory, `rollout-2026-11-13T23-59-22-${CHILD_THREAD}.jsonl`),
    readFileSync(join(FIXTURES, "rollout-kinds-child.jsonl")),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const subagent = await until("the subagent's own rollout read to its end", () => {
      const last = host.frames().findLast((frame) => frame.kind === "subagents")
      const entry = last?.kind === "subagents" ? last.subagents[0] : undefined
      return entry?.recentCalls?.[0]?.status === "completed" && entry.state === "completed"
        ? entry
        : undefined
    })
    expect(subagent).toMatchObject({
      id: CHILD_THREAD,
      toolCallId: "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      toolCount: 1,
    })
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(subagent.transcript ?? ""))
    expect(rows(page.frames).map(keyOf)).toEqual([
      "01a28853-bd90-7c21-b09c-099bd1cbeb9e",
      "fc_067d557cc854685d016b24f2a02fc887d1a8df3d5eb615e34d",
      "t:call_BxV0vFyWvCVfcALdOMM87UiS",
      "msg_067d557cc854685d016b24f2a16afc87d1b2daf1c98c5cbdc6",
    ])
    const result = rows(host.frames()).findLast(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
    )
    const image = result?.kind === "tool-result" ? result.result.images?.[0] : undefined
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(piece).toEqual({
      frames: [],
      image: { data: PICTURE },
      kind: "history",
      session_id: SESSION,
      v: 1,
    })
    expect(Buffer.from(piece.image.data, "base64")).toHaveLength(70)
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

/** The committed rollout's `view_image` call, its record and its output, which holds `PICTURE`,
 *  as lines of a task's own rollout. */
const TASK_VIEW = kinds.slice(143, 146).map((raw, index) =>
  JSON.stringify({
    ...JSON.parse(raw),
    timestamp: new Date(Date.parse("2026-12-18T18:57:00.250Z") + index).toISOString(),
  }),
)

/** A watched host that follows the recorded session whose task's own rollout ends with `view`
 *  (`TASK_VIEW` by default), in the plugin state directory `directory`, and the picture the task's
 *  page lists. */
async function taskPicture(directory: string, view: readonly string[] = TASK_VIEW) {
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([...TASK_ROLLOUT.slice(0, 3), ...view]),
  )
  const host = viewer()
  await host.watch()
  await host.follow(path, directory)
  const card = await until("the task's view_image call on its card", () => {
    const listed = host.frames().findLast((frame) => frame.kind === "subagents")
    const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
    return task?.recentCalls?.some((call) => call.toolName === "view_image") === true
      ? task
      : undefined
  })
  const page = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
  const result = rows(page.frames).find(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
  )
  return { host, image: result?.kind === "tool-result" ? result.result.images?.[0] : undefined }
}

// A task's page lists the pictures its rows hold as the session's rows do, each under a locator
// that names the task's thread, and their bytes are read again from the task's own rollout.
test("lists a picture a task's row holds on the task's page, and answers its bytes from the task's rollout", async () => {
  const { host, image } = await taskPicture(directories())
  try {
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
    expect(host.warnings).toEqual([])
  } finally {
    await host.stop()
  }
})

// Only a subagent the session holds names a rollout a picture is read from: once the session
// follows another rollout, the task's picture names a thread it did not start.
test("answers nothing for a picture whose locator names a thread the session does not hold", async () => {
  const directory = directories()
  const { host, image } = await taskPicture(directory)
  try {
    expect(image).toMatchObject({ bytes: 70, mimeType: "image/png" })
    const other = join(directory, "other.jsonl")
    await writeFile(other, rollout(kinds.slice(143, 146)))
    await host.follow(other, directory)
    const replay = await host.ask<AgentStreamReplay>(replayRequest)
    const result = rows(replay.frames).find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
    )
    const own = result?.kind === "tool-result" ? result.result.images?.[0] : undefined
    host.send(historyRequest(image?.cursor ?? ""), "_INBOX.forgotten")
    // The session's own picture is read from its rollout's file, so its answer comes after the
    // request before it, which the thread's lookup ends before any file is read.
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(own?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
    expect(host.nats.repliesOn("_INBOX.forgotten")).toEqual([])
  } finally {
    await host.stop()
  }
})

/** A picture's base64 bytes longer than one piece of a history answer, which a page's byte
 *  budget bounds, so it is answered in two pieces. */
const LARGE_PICTURE = "A".repeat(AGENT_STREAM_LIMITS.historyBytes + 4)

/** `TASK_VIEW` with `LARGE_PICTURE` in place of its output's picture. */
const TASK_VIEW_LARGE = TASK_VIEW.map((raw) => {
  const line = JSON.parse(raw)
  if (line.payload.type !== "function_call_output") return raw
  const [image] = line.payload.output
  return JSON.stringify({
    ...line,
    payload: {
      ...line.payload,
      output: [{ ...image, image_url: `data:image/png;base64,${LARGE_PICTURE}` }],
    },
  })
})

// Each piece of a picture is read from its row's line alone, which the task's page kept: no
// piece reads and reads again the task's whole rollout.
test("answers a later piece of a task's picture from its row's line, reading the task's rollout no more", async () => {
  const { host, image } = await taskPicture(directories(), TASK_VIEW_LARGE)
  try {
    const first = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(first.image.next).toBeString()
    const reads = spyOn(fsPromises, "readFile")
    try {
      const second = await host.ask<AgentStreamImagePiece>(historyRequest(first.image.next ?? ""))
      expect(reads).not.toHaveBeenCalled()
      expect(`${first.image.data}${second.image.data}`).toBe(LARGE_PICTURE)
    } finally {
      reads.mockRestore()
    }
  } finally {
    await host.stop()
  }
})
