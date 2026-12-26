import { expect, spyOn, test } from "bun:test"
import { readFileSync } from "node:fs"
import * as fsPromises from "node:fs/promises"
import { appendFile, type FileHandle, mkdir, rename, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamImagePiece,
  type AgentStreamReplay,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { codexInboxDirectory } from "../src/codex/codex-inbox"
import * as codexRows from "../src/codex/codex-rows"
import { CodexSubagents } from "../src/codex/codex-subagents"
import * as fileLines from "../src/file-lines"
import { historyRequest, replayRequest } from "./agent-stream-harness"
import {
  CUT_POLL,
  callPartIn,
  callStatusIn,
  FIXTURES,
  INTERRUPT,
  interruptWith,
  keepDeliveries,
  keyOf,
  kinds,
  NEAR_STOPPED_OUTPUTS,
  NOW,
  OTHER_STOPPED_OUTPUTS,
  older,
  padding,
  type RowFrame,
  RUNNING_OUTPUT,
  resultStatusIn,
  rollout,
  rows,
  SESSION,
  viewer,
} from "./codex-history-harness"

const directories = temporaryDirectories("codex-subagent-pages-")

const TASK_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_ROLLOUT = readFileSync(join(FIXTURES, "rollout-0.171.0-tasks-child.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const TASK_THREAD = "01a28a83-b04b-7210-9c04-b4432377099b"
const TASK_COMMAND = "call_DVvzE6m1YqnS7V6FYHkVhghW"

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

const yieldedCommands = [
  ["while its process runs", NOW, "in_progress"],
  ["where an earlier process ran it", 1_800_000_000_000, "incomplete"],
] as const
test.each(yieldedCommands)(
  "reads a command whose output says its process runs on alike in the session's rows, on a page of earlier turns, and in a task's rows, %s",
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
      const card = await until("the task's command counted on its entry", () => {
        const listed = host.frames().findLast((frame) => frame.kind === "subagents")
        const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
        return task?.toolCount === 1 ? task : undefined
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
        page: statusOf(paged, "call_yielded"),
        rows: statusOf(rows(host.frames()), "call_yielded"),
        taskRows: statusOf(rows(taskPage.frames), TASK_COMMAND),
      }).toEqual({ page: status, rows: status, taskRows: status })
    } finally {
      await host.stop()
    }
  },
)

const V2_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-v2.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const SPAWN = "call_6dsVbCnsZAk9199AjqNiT0ho"
const SPAWNED_END = V2_SESSION.findIndex((line) => line.includes('"kind":"completed"'))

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
    const { view } = paged.result
    if (view?.kind !== "subagent") throw new Error("Expected the spawn's children on its page")
    const resent: unknown = sent.kind === "tool-result" ? sent.result : undefined
    expect(resent).toEqual({
      ...paged.result,
      endedAt: ended,
      status: "completed",
      view: { ...view, started: view.started?.map((child) => ({ ...child, state: "completed" })) },
    })
  } finally {
    await host.stop()
  }
})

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
    const card = await until(`the task's ${toolName} call counted on its entry`, () => {
      const listed = host.frames().findLast((frame) => frame.kind === "subagents")
      const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
      return task?.toolCount === 1 ? task : undefined
    })
    const taskPage = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
    return rows(taskPage.frames)
  } finally {
    await host.stop()
  }
}

const patchingTasks = [
  ["while its process runs", NOW, "in_progress"],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete"],
] as const
test.each(patchingTasks)(
  "reads a task's apply_patch call with no result on its page, %s",
  async (_label, now, status) => {
    const page = await unansweredTaskCall(now, TASK_PATCH, "apply_patch")
    expect(callStatusIn(page, "call_task_patch")).toBe(status)
  },
)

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

const spawningTasks = [
  ["while its process runs", NOW, "in_progress", "Count the lines of notes.txt."],
  ["once the earlier process that ran it ended", 1_800_000_000_000, "incomplete", "spawn_agent"],
] as const
test.each(spawningTasks)(
  "titles a task's own spawn_agent call with no result on its page, %s",
  async (_label, now, status, title) => {
    const page = await unansweredTaskCall(now, TASK_SPAWN, "spawn_agent")
    const part = callPartIn(page, "call_task_spawn")
    expect({ kind: part?.kind, status: part?.status, title: part?.title }).toEqual({
      kind: "subagent",
      status,
      title,
    })
  },
)

async function taskWriteStdin(interrupt: readonly string[], toolName = "write_stdin") {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([...TASK_ROLLOUT.slice(0, 3), ...interrupt.slice(22, 38)]),
  )
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const card = await until(`the task's ${toolName} counted and its turn's end`, () => {
      const listed = host.frames().findLast((frame) => frame.kind === "subagents")
      const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
      return task?.toolCount === 2 && task.state !== "running" ? task : undefined
    })
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
    return resultStatusIn(rows(page.frames), CUT_POLL)
  } finally {
    await host.stop()
  }
}

test("reads a task's own write_stdin a person's stop cut as incomplete on its page", async () => {
  expect(await taskWriteStdin(INTERRUPT)).toBe("incomplete")
})

test.each(NEAR_STOPPED_OUTPUTS)(
  "reads a task's own %s whose whole output is %p, close to but not Codex's words for a stopped call, as completed on its page",
  async (toolName, output) => {
    expect(await taskWriteStdin(interruptWith(output, toolName), toolName)).toBe("completed")
  },
)

test.each(OTHER_STOPPED_OUTPUTS)(
  "reads a task's stopped %s whose whole output is %p as incomplete on its page",
  async (toolName, output) => {
    expect(await taskWriteStdin(interruptWith(output, toolName), toolName)).toBe("incomplete")
  },
)

function lastSubagents(host: { frames(): readonly AgentStreamFrame[] }) {
  const listed = host.frames().findLast((frame) => frame.kind === "subagents")
  return listed?.kind === "subagents" ? listed.subagents : []
}

const V2_CHILD_ROLLOUT = readFileSync(join(FIXTURES, "rollout-0.171.0-v2-child.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const V2_THREAD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"
const V2_CHILD_SPAWN = "call_v2_child_spawn"

const V2_CHILD_TURN = "01a28bb0-c56a-7221-90de-9fb05628c34d"

const V2_CHILD_SPAWNS = [V2_SESSION[11], V2_SESSION[12], V2_CHILD_ROLLOUT.at(-1)].map(
  (raw, index) => {
    const line = JSON.parse(
      (raw ?? "{}").replaceAll("01a28bb0-bdd8-7940-8ec8-01c816cabd6a", V2_CHILD_TURN),
    )
    const placed = {
      ...line,
      ordinal: 32 + index,
      timestamp: new Date(Date.parse("2026-12-19T00:25:56.630Z") + index).toISOString(),
    }
    if (line.payload.type === "function_call") {
      return JSON.stringify({
        ...placed,
        payload: { ...line.payload, call_id: V2_CHILD_SPAWN, id: `fc_${V2_CHILD_SPAWN}` },
      })
    }
    if (line.payload.type !== "item_completed") return JSON.stringify(placed)
    return JSON.stringify({
      ...placed,
      payload: {
        ...line.payload,
        item: {
          ...line.payload.item,
          agent_path: "/root/line_counter/sub",
          agent_thread_id: "01a28bb0-d000-7000-8000-000000000001",
          id: V2_CHILD_SPAWN,
        },
        thread_id: V2_THREAD,
      },
    })
  },
)

test("reads a V2 session's child's own spawn_agent whose grandchild started, with no output, incomplete on its page once the child ended", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(V2_SESSION.slice(0, 13)))
  await writeFile(
    join(directory, `rollout-2026-12-19T00-25-47-${V2_THREAD}.jsonl`),
    rollout([...V2_CHILD_ROLLOUT.slice(0, -1), ...V2_CHILD_SPAWNS]),
  )
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const child = await until("the V2 child's end on its entry", () =>
      lastSubagents(host).find((each) => each.id === V2_THREAD && each.state === "completed"),
    )
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(child.transcript ?? ""))
    const part = callPartIn(rows(page.frames), V2_CHILD_SPAWN)
    expect(part?.status).toBe("incomplete")
    expect(part?.title).toBeString()
  } finally {
    await host.stop()
  }
})

const NESTED_SESSION = readFileSync(join(FIXTURES, "rollout-0.171.0-nested-task.jsonl"), "utf8")
  .trimEnd()
  .split("\n")
const NESTED_CHILD_ROLLOUT = readFileSync(
  join(FIXTURES, "rollout-0.171.0-nested-task-child.jsonl"),
  "utf8",
)
  .trimEnd()
  .split("\n")
const NESTED_TASK_ROLLOUT = readFileSync(
  join(FIXTURES, "rollout-0.171.0-nested-task-grandchild.jsonl"),
  "utf8",
)
  .trimEnd()
  .split("\n")
const NESTED_CHILD = "01a29075-7916-7763-879b-f00609a35a79"
const NESTED_TASK = "01a29075-a40e-7c83-aa93-037ba09d3c59"
const NESTED_CREATE = "call_ZhhonuQ28zbiqGKi6rnbNv1n"
const NESTED_TASK_COMMAND = "call_WG7G5UOXcVZ0UctQnOZvSoOZ"
const NESTED_CREATE_RECORD = 46
const NESTED_CREATE_OUTPUT = 47
const NESTED_TASK_RUNNING = 17

function nestedPaths(directory: string) {
  return {
    child: join(directory, `rollout-2026-12-19T22-39-07-${NESTED_CHILD}.jsonl`),
    task: join(directory, `rollout-2026-12-19T22-39-18-${NESTED_TASK}.jsonl`),
  }
}

async function nestedHost(directory: string, child: readonly string[], task: readonly string[]) {
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(NESTED_SESSION))
  const paths = nestedPaths(directory)
  await writeFile(paths.child, rollout(child))
  await writeFile(paths.task, rollout(task))
  const host = viewer()
  await host.watch()
  await host.follow(path, directory)
  return host
}

test("follows the task a subagent's own create_thread started under that call: in the session's subagents while it runs and once it ended, and on the subagent's page", async () => {
  const directory = directories()
  const host = await nestedHost(
    directory,
    NESTED_CHILD_ROLLOUT.slice(0, NESTED_CREATE_OUTPUT),
    NESTED_TASK_ROLLOUT.slice(0, NESTED_TASK_RUNNING),
  )
  try {
    const running = await until("the task running among the session's subagents", () =>
      lastSubagents(host).find((each) => each.id === NESTED_TASK && each.state === "running"),
    )
    expect(running).toMatchObject({ title: "gc child command", toolCallId: NESTED_CREATE })
    const paths = nestedPaths(directory)
    await appendFile(paths.child, rollout(NESTED_CHILD_ROLLOUT.slice(NESTED_CREATE_OUTPUT)))
    await appendFile(paths.task, rollout(NESTED_TASK_ROLLOUT.slice(NESTED_TASK_RUNNING)))
    const ended = await until("the task ended among the session's subagents", () =>
      lastSubagents(host).find((each) => each.id === NESTED_TASK && each.state === "completed"),
    )
    expect(ended).toMatchObject({ toolCallId: NESTED_CREATE })
    const carson = lastSubagents(host).find((each) => each.id === NESTED_CHILD)
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(carson?.transcript ?? ""))
    const created = rows(page.frames).find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === NESTED_CREATE,
    )
    expect(created?.kind === "tool-result" ? created.result.view : undefined).toMatchObject({
      children: [NESTED_TASK],
      kind: "subagent",
    })
    const own = await host.ask<AgentStreamHistoryPage>(historyRequest(ended.transcript ?? ""))
    expect(callPartIn(rows(own.frames), NESTED_TASK_COMMAND)).toMatchObject({ kind: "execute" })
  } finally {
    await host.stop()
  }
})

const NESTED_FORK = "01a29075-f0f0-7c83-aa93-037ba09d3c59"
const NESTED_FORK_CALL = "call_carson_fork"

const NESTED_FORKS = [43, 45, 46].map((index) => {
  const answer = JSON.stringify({
    environment: { type: "same-directory" },
    sourceThreadId: NESTED_CHILD,
    threadId: NESTED_FORK,
    continuation: "The fork contains completed history only.",
  })
  const line = JSON.parse(NESTED_CHILD_ROLLOUT[index] ?? "{}")
  const { payload } = line
  if (payload.type === "function_call") {
    return JSON.stringify({
      ...line,
      payload: {
        ...payload,
        arguments: "{}",
        call_id: NESTED_FORK_CALL,
        id: `fc_${NESTED_FORK_CALL}`,
        name: "fork_thread",
      },
    })
  }
  if (payload.type === "item_completed") {
    return JSON.stringify({
      ...line,
      payload: {
        ...payload,
        item: {
          ...payload.item,
          arguments: {},
          id: NESTED_FORK_CALL,
          result: { content: [{ text: answer, type: "text" }], isError: false },
          tool: "fork_thread",
        },
      },
    })
  }
  return JSON.stringify({
    ...line,
    payload: {
      ...payload,
      call_id: NESTED_FORK_CALL,
      id: `fco_${NESTED_FORK_CALL}`,
      output: [payload.output[0], { text: answer, type: "input_text" }],
    },
  })
})

test("lists the fork a subagent's own fork_thread made under that call, among the session's subagents and on the subagent's page", async () => {
  const host = await nestedHost(
    directories(),
    [...NESTED_CHILD_ROLLOUT.slice(0, 43), ...NESTED_FORKS],
    [],
  )
  try {
    const fork = await until("the fork among the session's subagents", () =>
      lastSubagents(host).find((each) => each.id === NESTED_FORK),
    )
    expect(fork).toMatchObject({ toolCallId: NESTED_FORK_CALL })
    const carson = lastSubagents(host).find((each) => each.id === NESTED_CHILD)
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(carson?.transcript ?? ""))
    const forked = rows(page.frames).find(
      (frame) => frame.kind === "tool-result" && frame.result.toolCallId === NESTED_FORK_CALL,
    )
    expect(forked?.kind === "tool-result" ? forked.result.view : undefined).toMatchObject({
      children: [NESTED_FORK],
      kind: "subagent",
    })
  } finally {
    await host.stop()
  }
})

test("reads a subagent's own create_thread whose record came before its output as the record says on the subagent's page, while the task it started runs", async () => {
  const host = await nestedHost(
    directories(),
    NESTED_CHILD_ROLLOUT.slice(0, NESTED_CREATE_RECORD),
    NESTED_TASK_ROLLOUT.slice(0, NESTED_TASK_RUNNING),
  )
  try {
    await until("the task running among the session's subagents", () =>
      lastSubagents(host).some((each) => each.id === NESTED_TASK && each.state === "running"),
    )
    const carson = lastSubagents(host).find((each) => each.id === NESTED_CHILD)
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(carson?.transcript ?? ""))
    expect(callStatusIn(rows(page.frames), NESTED_CREATE)).toBe("completed")
  } finally {
    await host.stop()
  }
})

const CHILD_THREAD = "01a28853-bd72-7e81-abef-00f93d2243c0"
const PICTURE =
  "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg=="

const CHILD_ROWS = [
  "01a28853-bd90-7c21-b09c-099bd1cbeb9e",
  "fc_067d557cc854685d016b24f2a02fc887d1a8df3d5eb615e34d",
  "t:call_BxV0vFyWvCVfcALdOMM87UiS",
  "msg_067d557cc854685d016b24f2a16afc87d1b2daf1c98c5cbdc6",
]

test("follows the subagent's own rollout beside the session's, and answers its rows and a picture's bytes through the cursors the frames carry", async () => {
  const directory = directories()
  const path = join(
    directory,
    "rollout-2026-11-13T23-59-00-01a1d759-d095-7453-9f17-07e18e58c9be.jsonl",
  )
  const inbox = codexInboxDirectory(directory, SESSION)
  const waited = kinds.findIndex((line) => line.includes("call_kQHISmugl0v6Uvu2ZjvgX2CJ"))
  await writeFile(path, rollout(kinds.slice(0, waited)))
  await writeFile(
    join(directory, `rollout-2026-11-13T23-59-22-${CHILD_THREAD}.jsonl`),
    readFileSync(join(FIXTURES, "rollout-kinds-child.jsonl")),
  )
  await keepDeliveries(inbox)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const running = await until("the subagent running with its own call and its words", () =>
      host
        .frames()
        .flatMap((frame) => (frame.kind === "subagents" ? frame.subagents : []))
        .find((entry) => entry.state === "running" && entry.activity === "`date` output:"),
    )
    expect(running).toMatchObject({
      id: CHILD_THREAD,
      toolCallId: "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      toolCount: 1,
    })
    await appendFile(path, rollout(kinds.slice(waited)))
    await host.read()
    const subagent = await until("the subagent's end on its spawn call's row", () => {
      const spawned = rows(host.frames()).findLast(
        (frame) =>
          frame.kind === "tool-result" &&
          frame.result.toolCallId === "call_Fsi0vkvz0zBfMdMpaR9MIKK0",
      )
      const view = spawned?.kind === "tool-result" ? spawned.result.view : undefined
      const entry = view?.kind === "subagent" ? view.started?.[0] : undefined
      return entry?.state === "completed" && entry.transcript !== undefined ? entry : undefined
    })
    expect(subagent).toMatchObject({ id: CHILD_THREAD })
    expect(host.frames().findLast((frame) => frame.kind === "subagents")).toMatchObject({
      subagents: [],
    })
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(subagent.transcript ?? ""))
    expect(rows(page.frames).map(keyOf)).toEqual(CHILD_ROWS)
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

const TASK_VIEW = kinds.slice(143, 146).map((raw, index) =>
  JSON.stringify({
    ...JSON.parse(raw),
    timestamp: new Date(Date.parse("2026-12-18T18:57:00.250Z") + index).toISOString(),
  }),
)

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
  const card = await until("the task's view_image call counted on its entry", () => {
    const listed = host.frames().findLast((frame) => frame.kind === "subagents")
    const task = listed?.kind === "subagents" ? listed.subagents[0] : undefined
    return (task?.toolCount ?? 0) > 0 ? task : undefined
  })
  const page = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
  const result = rows(page.frames).find(
    (frame) => frame.kind === "tool-result" && frame.result.toolCallId === "call_pinned_view",
  )
  const image = result?.kind === "tool-result" ? result.result.images?.[0] : undefined
  return { cursor: card.transcript, host, image, page }
}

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
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(own?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
    expect(host.nats.repliesOn("_INBOX.forgotten")).toEqual([])
  } finally {
    await host.stop()
  }
})

function taskEntry(frames: readonly AgentStreamFrame[]) {
  const listed = frames.findLast((frame) => frame.kind === "subagents")
  return listed?.kind === "subagents"
    ? listed.subagents.find((entry) => entry.id === TASK_THREAD)
    : undefined
}

const LATER_TURN = JSON.stringify({
  timestamp: "2026-12-18T18:58:00.000Z",
  type: "event_msg",
  payload: { turn_id: "turn-later", type: "task_started" },
})

const laterTurns = [
  [
    "in the same file",
    async (childPath: string): Promise<void> => {
      await appendFile(childPath, rollout([LATER_TURN]))
    },
    Buffer.byteLength(rollout([LATER_TURN])),
  ],
  [
    "in a copy put back at its path",
    async (childPath: string): Promise<void> => {
      await writeFile(`${childPath}.copy`, rollout([...TASK_ROLLOUT, LATER_TURN]))
      await rename(`${childPath}.copy`, childPath)
    },
    undefined,
  ],
  [
    "alone in a new file at its path",
    async (childPath: string): Promise<void> => {
      const words = JSON.stringify({
        timestamp: "2026-12-18T18:58:01.000Z",
        type: "response_item",
        payload: {
          content: [
            {
              text: "w".repeat(Buffer.byteLength(rollout(TASK_ROLLOUT))),
              type: "output_text",
            },
          ],
          id: "msg_later_words",
          role: "assistant",
          type: "message",
        },
      })
      await writeFile(`${childPath}.new`, rollout([LATER_TURN, words]))
      await rename(`${childPath}.new`, childPath)
    },
    undefined,
  ],
] as const

test.each(laterTurns)(
  "lets an ended task's rollout go once it is read through, and follows it again from where it stopped when a record names the task, its later turn %s",
  async (_form, writeLaterTurn, readAgain) => {
    const directory = directories()
    const path = join(directory, "rollout.jsonl")
    const childPath = join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`)
    await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
    await writeFile(childPath, rollout(TASK_ROLLOUT))
    const held = new Set<FileHandle>()
    let opened = 0
    let bytesRead = 0
    const realOpen = fsPromises.open
    const opens = spyOn(fsPromises, "open").mockImplementation((async (
      ...args: Parameters<typeof fsPromises.open>
    ) => {
      const handle = await realOpen(...args)
      if (String(args[0]) === childPath) {
        opened += 1
        held.add(handle)
        const close = handle.close.bind(handle)
        handle.close = () => {
          held.delete(handle)
          return close()
        }
        const read = handle.read.bind(handle) as (
          ...readArgs: unknown[]
        ) => Promise<{ bytesRead: number }>
        handle.read = (async (...readArgs: unknown[]) => {
          const result = await read(...readArgs)
          bytesRead += result.bytesRead
          return result
        }) as FileHandle["read"]
      }
      return handle
    }) as typeof fsPromises.open)
    const host = viewer()
    try {
      await host.watch()
      await host.follow(path, directory)
      await until("the task's end on its entry", () =>
        taskEntry(host.frames())?.state === "completed" ? true : undefined,
      )
      expect(opened).toBeGreaterThan(0)
      await until("the task's rollout let go", () => (held.size === 0 ? true : undefined))
      bytesRead = 0
      await writeLaterTurn(childPath)
      await appendFile(path, rollout(TASK_SESSION.slice(5, 7)))
      const later = await until("the task's later turn on its entry", () => {
        const entry = taskEntry(host.frames())
        return entry?.state === "running" ? entry : undefined
      })
      expect(later.toolCount).toBe(1)
      if (readAgain !== undefined) expect(bytesRead).toBe(readAgain)
    } finally {
      opens.mockRestore()
      await host.stop()
    }
  },
)

function rolloutOpens(childPath: string) {
  const held = new Set<FileHandle>()
  const release = Promise.withResolvers<void>()
  let armed = false
  let holding = false
  const realOpen = fsPromises.open
  const opens = spyOn(fsPromises, "open").mockImplementation((async (
    ...args: Parameters<typeof fsPromises.open>
  ) => {
    const ours = String(args[0]) === childPath
    if (ours && armed) {
      armed = false
      holding = true
      await release.promise
    }
    const handle = await realOpen(...args)
    if (ours) {
      held.add(handle)
      const close = handle.close.bind(handle)
      handle.close = () => {
        held.delete(handle)
        return close()
      }
    }
    return handle
  }) as typeof fsPromises.open)
  return {
    held,
    holdNext: (): void => {
      armed = true
    },
    holding: (): boolean => holding,
    restore: (): void => {
      release.resolve()
      opens.mockRestore()
    },
  }
}

test("answers a subagent's page from its rollout while the follower a later record started again has not opened it", async () => {
  const directory = directories()
  const path = join(
    directory,
    "rollout-2026-11-13T23-59-00-01a1d759-d095-7453-9f17-07e18e58c9be.jsonl",
  )
  const childPath = join(directory, `rollout-2026-11-13T23-59-22-${CHILD_THREAD}.jsonl`)
  const waited = kinds.findIndex((line) => line.includes("call_kQHISmugl0v6Uvu2ZjvgX2CJ"))
  await writeFile(path, rollout(kinds.slice(0, waited)))
  await writeFile(childPath, readFileSync(join(FIXTURES, "rollout-kinds-child.jsonl")))
  await keepDeliveries(codexInboxDirectory(directory, SESSION))
  const opens = rolloutOpens(childPath)
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const cursor = await until("the subagent's end on its entry", () => {
      const listed = host.frames().findLast((frame) => frame.kind === "subagents")
      const entry =
        listed?.kind === "subagents"
          ? listed.subagents.find((each) => each.id === CHILD_THREAD)
          : undefined
      return entry?.state === "completed" ? entry.transcript : undefined
    })
    await until("the subagent's rollout let go", () => opens.held.size === 0)
    opens.holdNext()
    await appendFile(path, rollout(kinds.slice(waited)))
    await until("the subagent's rollout followed again", opens.holding)
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(cursor))
    expect(rows(page.frames).map(keyOf)).toEqual(CHILD_ROWS)
  } finally {
    opens.restore()
    await host.stop()
  }
})

function taskPlanUpdate(
  at: number,
  id: string,
  plan: readonly (readonly [string, string])[],
): string[] {
  return [
    {
      timestamp: new Date(at).toISOString(),
      type: "response_item",
      payload: {
        arguments: JSON.stringify({ plan: plan.map(([step, status]) => ({ status, step })) }),
        call_id: `call_${id}`,
        id: `fc_${id}`,
        name: "update_plan",
        type: "function_call",
      },
    },
    {
      timestamp: new Date(at + 100).toISOString(),
      type: "response_item",
      payload: { call_id: `call_${id}`, output: "Plan updated", type: "function_call_output" },
    },
  ].map((line) => JSON.stringify(line))
}

test("draws each of a task's own to-do updates on its page with what it changed in the task's own list before it", async () => {
  const directory = directories()
  const path = join(directory, "rollout.jsonl")
  await writeFile(path, rollout(TASK_SESSION.slice(0, 5)))
  const at = Date.parse("2026-12-18T18:57:01.000Z")
  await writeFile(
    join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
    rollout([
      ...TASK_ROLLOUT.slice(0, 6),
      ...taskPlanUpdate(at, "own_plan_1", [["Count the lines", "in_progress"]]),
      ...taskPlanUpdate(at + 200, "own_plan_2", [
        ["Count the lines", "completed"],
        ["Report the count", "pending"],
      ]),
      ...TASK_ROLLOUT.slice(6),
    ]),
  )
  const host = viewer()
  try {
    await host.watch()
    await host.follow(path, directory)
    const card = await until("the task's end on its entry", () => {
      const entry = taskEntry(host.frames())
      return entry?.state === "completed" ? entry : undefined
    })
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(card.transcript ?? ""))
    const views = rows(page.frames).flatMap((frame) =>
      frame.kind === "tool-result" && frame.result.toolName === "update_plan"
        ? [[frame.result.toolCallId, frame.result.view]]
        : [],
    )
    expect(views).toEqual([
      [
        "call_own_plan_1",
        {
          changes: [{ content: "Count the lines", to: "in_progress" }],
          kind: "plan",
          plan: { entries: [{ content: "Count the lines", status: "in_progress" }] },
        },
      ],
      [
        "call_own_plan_2",
        {
          changes: [
            { content: "Count the lines", from: "in_progress", to: "completed" },
            { content: "Report the count", to: "pending" },
          ],
          kind: "plan",
          plan: {
            entries: [
              { content: "Count the lines", status: "completed" },
              { content: "Report the count", status: "pending" },
            ],
          },
        },
      ],
    ])
  } finally {
    await host.stop()
  }
})

test("answers a running task's page and a picture's bytes after its rollout left its path", async () => {
  const directory = directories()
  const { cursor, host, image, page } = await taskPicture(directory)
  try {
    expect(taskEntry(host.frames())?.state).toBe("running")
    await mkdir(join(directory, "elsewhere"))
    await rename(
      join(directory, `rollout-2026-12-18T18-56-56-${TASK_THREAD}.jsonl`),
      join(directory, "elsewhere", "moved.jsonl"),
    )
    const again = await host.ask<AgentStreamHistoryPage>(historyRequest(cursor ?? ""))
    expect(rows(again.frames).map(keyOf)).toContain("t:call_pinned_view")
    expect(rows(again.frames).map(keyOf)).toEqual(rows(page.frames).map(keyOf))
    const piece = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(piece.image.data).toBe(PICTURE)
  } finally {
    await host.stop()
  }
})

const LARGE_PICTURE = "A".repeat(AGENT_STREAM_LIMITS.historyBytes + 4)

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

test("answers a later piece of a task's picture from its row's line, reading the task's rollout no more", async () => {
  const { host, image } = await taskPicture(directories(), TASK_VIEW_LARGE)
  try {
    const first = await host.ask<AgentStreamImagePiece>(historyRequest(image?.cursor ?? ""))
    expect(first.image.next).toBeString()
    const reads = spyOn(codexRows, "codexChildPicture")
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

const MANY = 600

function manyViews(count: number): string[] {
  return Array.from({ length: count }, (_, index) =>
    TASK_VIEW.map((raw, part) =>
      JSON.stringify({
        ...JSON.parse(raw.replaceAll("pinned_view", `view_${index}`)),
        timestamp: new Date(
          Date.parse("2026-12-18T18:57:00.250Z") + index * TASK_VIEW.length + part,
        ).toISOString(),
      }),
    ),
  ).flat()
}

async function pagedPictures(directory: string) {
  const { host, page } = await taskPicture(directory, manyViews(MANY))
  const pages = [page]
  for (let earlier = page.earlier; earlier !== undefined; ) {
    const next = await host.ask<AgentStreamHistoryPage>(historyRequest(earlier))
    pages.push(next)
    earlier = next.earlier
  }
  const pictures = pages.map((each) =>
    rows(each.frames).flatMap((frame) =>
      frame.kind === "tool-result" ? (frame.result.images ?? []) : [],
    ),
  )
  return { host, pictures }
}

test("answers the oldest picture of a task with more pictures than the session keeps the place of from its row's line", async () => {
  const { host, pictures } = await pagedPictures(directories())
  try {
    expect(pictures.flat()).toHaveLength(MANY)
    const reads = spyOn(codexRows, "codexChildPicture")
    try {
      const oldest = pictures.findLast((listed) => listed.length > 0)?.[0]
      expect(oldest).toMatchObject({ bytes: 70 })
      const piece = await host.ask<AgentStreamImagePiece>(historyRequest(oldest?.cursor ?? ""))
      expect(reads).not.toHaveBeenCalled()
      expect(piece.image.data).toBe(PICTURE)
    } finally {
      reads.mockRestore()
    }
  } finally {
    await host.stop()
  }
})

test("answers a picture on the newest page of a task once the pages asked after it kept the places of more pictures than the session keeps", async () => {
  const { host, pictures } = await pagedPictures(directories())
  try {
    const newest = pictures[0]?.[0]
    expect(newest).toMatchObject({ bytes: 70 })
    const hashed = spyOn(fileLines, "lineDigest")
    try {
      const piece = await host.ask<AgentStreamImagePiece>(historyRequest(newest?.cursor ?? ""))
      expect(piece.image.data).toBe(PICTURE)
      expect(hashed).toHaveBeenCalledTimes(2)
    } finally {
      hashed.mockRestore()
    }
  } finally {
    await host.stop()
  }
})

test("keeps picture lines only for the task rows returned when the page's byte budget fills first", async () => {
  const large = manyViews(150).map((raw) => {
    const line = JSON.parse(raw)
    if (line.payload.type !== "function_call_output") return raw
    return JSON.stringify({
      ...line,
      payload: {
        ...line.payload,
        output: [...line.payload.output, { text: "w".repeat(8_000), type: "input_text" }],
      },
    })
  })
  const { cursor, host } = await taskPicture(directories(), large)
  const kept = spyOn(CodexSubagents.prototype, "keepPictureRow")
  try {
    const page = await host.ask<AgentStreamHistoryPage>(historyRequest(cursor ?? ""))
    const pictures = rows(page.frames).flatMap((frame) =>
      frame.kind === "tool-result" ? (frame.result.images ?? []) : [],
    )
    expect(page.frames.length).toBeLessThan(AGENT_STREAM_LIMITS.historyMessages)
    expect(pictures.length).toBeGreaterThan(0)
    expect(kept).toHaveBeenCalledTimes(pictures.length)
  } finally {
    kept.mockRestore()
    await host.stop()
  }
})
