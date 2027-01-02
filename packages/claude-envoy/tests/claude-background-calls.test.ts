import { describe, expect, test } from "bun:test"
import { appendFile, mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import {
  AGENT_STREAM_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamReplay,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import type { ModEvent } from "../hooks/mod-protocol"
import {
  historyRequest,
  type Running,
  replayRequest,
  running,
  SESSION,
  settle,
  watchRequest,
} from "./agent-stream-harness"

const temp = temporaryDirectories("claude-background-calls-")

const START = Date.parse("2027-01-01T10:00:00.000Z")
const ENDED = START + 32_000
const LATER = START + 600_000
const CALL = "toolu_background"
const TASK = "bq7xk2m4p"
const AGENT = "a5c0ffee5eed1234a"
const OTHER_AGENT = "a0be11ed0ca71e5fa"

type Row = Record<string, unknown>
type End = readonly [string, number | undefined]

const iso = (time: number): string => new Date(time).toISOString()

function transcriptFile(file: string) {
  let parent: string | null = null
  return async (rows: readonly Row[], write = appendFile): Promise<void> => {
    const chained = rows.map((entry) => {
      const { uuid } = entry
      if (typeof uuid !== "string") return entry
      const linked = { ...entry, parentUuid: parent }
      parent = uuid
      return linked
    })
    await write(file, chained.map((entry) => `${JSON.stringify(entry)}\n`).join(""))
  }
}

const row = (uuid: string, time: number, fields: Row): Row => ({
  isSidechain: false,
  sessionId: SESSION,
  timestamp: iso(time),
  uuid,
  ...fields,
})

const typed = (uuid: string, time: number, words: string): Row =>
  row(uuid, time, {
    message: { content: words, role: "user" },
    promptSource: "typed",
    turnOrigin: "human",
    type: "user",
  })

const asked = (uuid: string, time: number, id: string, name: string, input: Row): Row =>
  row(uuid, time, {
    message: {
      content: [{ id, input, name, type: "tool_use" }],
      id: `msg_${uuid}`,
      model: "standin-model",
      role: "assistant",
    },
    type: "assistant",
  })

const answered = (uuid: string, time: number, id: string, words: string, outcome: unknown): Row =>
  row(uuid, time, {
    message: { content: [{ content: words, tool_use_id: id, type: "tool_result" }], role: "user" },
    toolUseResult: outcome,
    type: "user",
  })

function notice(status: string, tasks: readonly string[] = [TASK], toolUse: string | null = CALL) {
  return [
    "<task-notification>",
    ...tasks.map((task) => `<task-id>${task}</task-id>`),
    ...(toolUse === null ? [] : [`<tool-use-id>${toolUse}</tool-use-id>`]),
    `<status>${status}</status>`,
    `<summary>Background work ${status}</summary>`,
    "</task-notification>",
  ].join("\n")
}

const attached = (uuid: string, time: number, words: string): Row =>
  row(uuid, time, {
    attachment: {
      commandMode: "task-notification",
      origin: { kind: "task-notification", producer: "session-task" },
      prompt: words,
      type: "queued_command",
    },
    type: "attachment",
  })

const told = (uuid: string, time: number, words: string, turnOrigin?: string): Row =>
  row(uuid, time, {
    message: { content: words, role: "user" },
    origin: { kind: "task-notification" },
    promptSource: "system",
    ...(turnOrigin !== undefined && { turnOrigin }),
    type: "user",
  })

const queued = (time: number, words: string): Row => ({
  content: words,
  operation: "enqueue",
  sessionId: SESSION,
  timestamp: iso(time),
  type: "queue-operation",
})

const readThrough = (pass: number, time: number): Row[] => {
  const todos = [{ activeForm: "Reading", content: `Read through ${pass}`, status: "in_progress" }]
  return [
    asked(`todo-call-${pass}`, time, `toolu_todo_${pass}`, "TodoWrite", { todos }),
    answered(`todo-result-${pass}`, time + 1, `toolu_todo_${pass}`, "Todos were changed.", {
      newTodos: todos,
      oldTodos: [],
    }),
  ]
}

interface Kickoff {
  readonly tool: string
  readonly input: Row
  readonly words: string
  readonly outcome: unknown
}

const SHELL_OUTPUT = { interrupted: false, isImage: false, noOutputExpected: false, stderr: "" }

const BASH: Kickoff = {
  input: { command: "sleep 30", description: "Nap", run_in_background: true },
  outcome: { ...SHELL_OUTPUT, backgroundTaskId: TASK, stdout: "" },
  tool: "Bash",
  words: `Command running in background with ID: ${TASK}. You will be notified when it completes.`,
}

const MONITOR: Kickoff = {
  input: { command: "tail -n 0 -F notes.log", description: "Watch notes", timeout_ms: 60_000 },
  outcome: { persistent: false, taskId: TASK, timeoutMs: 60_000 },
  tool: "Monitor",
  words: `Monitor started (task ${TASK}, expires in 1m unless the source ends first).`,
}

const SUBAGENT: Kickoff = {
  input: {
    description: "Kid",
    prompt: "Count the notes.",
    run_in_background: true,
    subagent_type: "general-purpose",
  },
  outcome: {
    agentId: AGENT,
    description: "Kid",
    isAsync: true,
    prompt: "Count the notes.",
    status: "async_launched",
  },
  tool: "Agent",
  words: `Async agent launched successfully.\nagentId: ${AGENT}`,
}

const PRINTED: Kickoff = {
  input: { command: `echo 'Command running in background with ID: ${TASK}.'`, description: "Say" },
  outcome: { ...SHELL_OUTPUT, stdout: `Command running in background with ID: ${TASK}.` },
  tool: "Bash",
  words: `Command running in background with ID: ${TASK}.`,
}

const stopResult = `Successfully stopped task: ${TASK} (sleep 30)`

const RUNNING: End = ["in_progress", START + 2_000]

interface Source {
  readonly name: string
  readonly kickoff: Kickoff
  readonly live: readonly Row[]
  readonly restartedAt: number
  readonly restart?: readonly Row[]
  readonly end: End
  readonly restartEnd?: End
  readonly restartRow?: End
}

const SOURCES: readonly Source[] = [
  {
    end: ["completed", ENDED],
    kickoff: BASH,
    live: [attached("end", ENDED, notice("completed"))],
    name: "a notice in an attachment, completed",
    restartedAt: LATER,
  },
  {
    end: ["failed", ENDED],
    kickoff: BASH,
    live: [attached("end", ENDED, notice("failed"))],
    name: "a notice in an attachment, failed",
    restartedAt: LATER,
  },
  {
    end: ["completed", ENDED],
    kickoff: MONITOR,
    live: [told("end", ENDED, notice("completed"), "task_notification")],
    name: "a notice that starts a turn, for a watch",
    restartedAt: LATER,
  },
  {
    end: ["completed", ENDED],
    kickoff: BASH,
    live: [queued(ENDED, notice("completed"))],
    name: "a queue entry that holds only the notice, never delivered",
    restartedAt: LATER,
  },
  {
    end: ["incomplete", ENDED],
    kickoff: BASH,
    live: [
      asked("stop-call", ENDED - 1, "toolu_stop", "TaskStop", { task_id: TASK }),
      answered("stop-result", ENDED, "toolu_stop", JSON.stringify({ message: stopResult }), {
        command: "sleep 30",
        message: stopResult,
        task_id: TASK,
        task_type: "local_bash",
      }),
    ],
    name: "a TaskStop result",
    restartedAt: LATER,
  },
  {
    end: ["completed", ENDED],
    kickoff: SUBAGENT,
    live: [
      told("end", ENDED, notice("completed", [AGENT]), "task_notification"),
      typed("next", ENDED + 1_000, "Go on."),
    ],
    name: "the subagents list, which lets the row go at the next turn",
    restartedAt: LATER,
  },
  {
    end: RUNNING,
    kickoff: BASH,
    live: [],
    name: "a shell whose Claude Code process is gone",
    restart: [
      queued(LATER + 1_000, notice("stopped")),
      told("orphan", LATER + 1_050, notice("stopped")),
    ],
    restartEnd: ["incomplete", LATER],
    restartedAt: LATER,
  },
  {
    end: RUNNING,
    kickoff: SUBAGENT,
    live: [],
    name: "subagents whose Claude Code process is gone, in one notice",
    restart: [
      queued(LATER + 1_000, notice("stopped", [OTHER_AGENT, AGENT], null)),
      told("orphan", LATER + 1_050, notice("stopped", [OTHER_AGENT, AGENT], null)),
    ],
    restartEnd: ["incomplete", LATER],
    restartedAt: LATER,
  },
  {
    end: RUNNING,
    kickoff: SUBAGENT,
    live: [],
    name: "a subagent whose Claude Code process is gone, with no notice",
    restartEnd: ["incomplete", LATER],
    restartRow: ["incomplete", LATER],
    restartedAt: LATER,
  },
  {
    end: RUNNING,
    kickoff: BASH,
    live: [],
    name: "no end yet, and a restart of the plugin alone",
    restartedAt: START - 60_000,
  },
  {
    end: RUNNING,
    kickoff: BASH,
    live: [
      typed("quote-typed", ENDED - 3, notice("completed")),
      queued(ENDED - 2, `Look at this: ${notice("completed")}`),
      asked("quote-call", ENDED - 1, "toolu_cat", "Bash", { command: "cat notice.txt" }),
      answered("quote-result", ENDED, "toolu_cat", notice("completed"), {
        ...SHELL_OUTPUT,
        stdout: notice("completed"),
      }),
    ],
    name: "words that only quote a notice",
    restartedAt: START - 60_000,
  },
  {
    end: ["completed", START + 2_000],
    kickoff: PRINTED,
    live: [],
    name: "words that only quote a start",
    restartedAt: LATER,
  },
]

function kickoffEvents({ input, tool, words }: Kickoff): ModEvent[] {
  return [
    { kind: "turn-start", turnId: "turn-kickoff" },
    {
      at: START + 1_000,
      done: true,
      index: 0,
      kind: "step",
      model: "standin-model",
      parts: [{ args: JSON.stringify(input), id: CALL, name: tool, type: "tool-call" }],
      stopReason: "tool_use",
      turnId: "turn-kickoff",
    },
    {
      at: START + 2_000,
      door: "tool-result",
      kind: "append",
      message: {
        content: [{ content: words, tool_use_id: CALL, type: "tool_result" }],
        role: "user",
        type: "user",
      },
      origin: { kind: "tool", tool },
      uuid: "kickoff-result",
    },
    { kind: "turn-complete", stopReason: "answer", turnId: "turn-kickoff" },
  ]
}

const sent = (frames: readonly AgentStreamFrame[]) =>
  frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === CALL ? [frame] : [],
  )

const once = (frames: readonly AgentStreamFrame[]) => {
  const shown = sent(frames)
  const [only] = shown
  return shown.length === 1 && only !== undefined
    ? [only.result.status, only.result.endedAt]
    : [`${shown.length} rows`]
}

const newest = (frames: readonly AgentStreamFrame[]) => {
  const last = sent(frames)
    .sort((left, right) => left.seq - right.seq)
    .at(-1)
  return [last?.result.status ?? "none", last?.result.endedAt]
}

const listed = (frames: readonly AgentStreamFrame[]) => {
  const row = frames
    .flatMap((frame) => (frame.kind === "subagents" ? [frame] : []))
    .sort((left, right) => left.seq - right.seq)
    .flatMap(({ subagents }) => subagents.filter(({ id }) => id === CALL))
    .at(-1)
  return [row?.state ?? "none", row?.endedAt]
}

const readThroughShown = (live: Running, pass: number) =>
  live
    .frames(SESSION)
    .some(
      (frame) =>
        frame.kind === "plan" &&
        frame.entries.some((entry) => entry.content === `Read through ${pass}`),
    )

async function walk(live: Running, name: string): Promise<AgentStreamFrame[]> {
  await live.control(SESSION, replayRequest, `_INBOX.${name}`)
  const replay = (await until(`the ${name} replay`, () =>
    live.answered(`_INBOX.${name}`),
  )) as AgentStreamReplay
  const frames = [...replay.frames]
  let cursor = replay.earlier
  for (let page = 0; typeof cursor === "string"; page += 1) {
    const inbox = `_INBOX.${name}.${page}`
    await live.control(SESSION, historyRequest(cursor), inbox)
    const earlier = (await until(`page ${page} of the ${name} walk`, () =>
      live.answered(inbox),
    )) as AgentStreamHistoryPage
    frames.push(...earlier.frames)
    cursor = earlier.earlier
  }
  return frames
}

async function attach(live: Running, name: string): Promise<AgentStreamFrame[]> {
  await live.control(SESSION, watchRequest)
  return walk(live, name)
}

async function read(source: Source, dropped: boolean, watching: boolean) {
  const configDir = temp()
  const project = join(configDir, "projects", "-workspace")
  await mkdir(project, { recursive: true })
  const add = transcriptFile(join(project, `${SESSION}.jsonl`))
  const transcript = { configDir, sessionId: SESSION }
  await add([typed("ask", START, "Run it in the background.")], writeFile)
  const { kickoff } = source
  const cells: {
    live?: unknown
    replay?: unknown
    restart?: unknown
    row?: unknown
    stopped?: unknown
  } = {}
  let clock = START + 3_000
  const first = running(undefined, SESSION, {
    now: () => clock,
    startedAt: START - 60_000,
    transcript,
  })
  try {
    if (watching) await attach(first, "kickoff")
    first.mod.push(...kickoffEvents(kickoff))
    await settle()
    await add([
      asked("kickoff-call", START + 1_000, CALL, kickoff.tool, kickoff.input),
      answered("kickoff-result", START + 2_000, CALL, kickoff.words, kickoff.outcome),
    ])
    const fillers = dropped
      ? Array.from({ length: AGENT_STREAM_LIMITS.historyMessages }, (_, index) =>
          row(`filler-${index}`, START + 3_000 + index, {
            attachment: { type: "prefix_delta" },
            type: "attachment",
          }),
        )
      : []
    await add([...fillers, ...source.live, ...readThrough(1, ENDED + 5_000)])
    const late = watching ? [] : await attach(first, "late")
    await until("the rows read through", () => readThroughShown(first, 1))
    const replay = await walk(first, "replay")
    cells.live = newest([...late, ...first.frames(SESSION)])
    cells.replay = once(replay)
    clock = ENDED + 6_000
    await first.control(SESSION, watchRequest)
    first.runner.stop()
    cells.stopped = newest([...late, ...first.frames(SESSION)])
  } finally {
    first.runner.stop()
    first.mod.close()
  }
  await add([...(source.restart ?? []), ...readThrough(2, LATER + 5_000)])
  const again = running(undefined, SESSION, {
    now: () => LATER + 6_000,
    startedAt: source.restartedAt,
    transcript,
  })
  try {
    await again.control(SESSION, watchRequest)
    await until("the rows read through after the restart", () => readThroughShown(again, 2))
    cells.restart = once(await walk(again, "restart"))
    if (source.restartRow !== undefined) cells.row = listed(again.frames(SESSION))
  } finally {
    again.runner.stop()
    again.mod.close()
  }
  return cells
}

describe("a Claude Code call whose work runs on in the background", () => {
  for (const source of SOURCES) {
    test(`reads one end from ${source.name}, in the ring or out of it, seen from the kickoff or only after the end, live, in a replay with its earlier pages, when the session ends and after a restart`, async () => {
      const shown: unknown[] = []
      const expected: unknown[] = []
      for (const dropped of [false, true]) {
        for (const watching of [true, false]) {
          const where = [dropped ? "dropped" : "in ring", watching ? "seen" : "cold"]
          shown.push([...where, await read(source, dropped, watching)])
          const { end, restartEnd = end, restartRow } = source
          const row = restartRow && { row: restartRow }
          const stopped = end === RUNNING ? ["incomplete", ENDED + 6_000] : end
          expected.push([
            ...where,
            { live: end, replay: end, restart: restartEnd, stopped, ...row },
          ])
        }
      }
      expect(shown).toEqual(expected)
    })
  }
})
