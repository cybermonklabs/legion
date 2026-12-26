import { expect, test } from "bun:test"
import { readFileSync, writeFileSync } from "node:fs"
import { join } from "node:path"
import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamFrame,
  type AgentStreamHistoryPage,
  type AgentStreamToolStatus,
  agentStreamControlSubject,
  agentStreamFramesSubject,
} from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { type CodexAgentStream, startCodexAgentStream } from "../src/codex/codex-agent-stream"
import { NO_DELIVERIES } from "../src/codex/codex-inbox"
import { CodexSubagents } from "../src/codex/codex-subagents"
import type { CodexToolItem } from "../src/codex/codex-tool-items"
import { type CodexTranscriptEvent, transcriptReader } from "../src/codex/codex-transcript"
import { FakeNats } from "./channel-session-harness"

type RolloutReader = (raw: string) => CodexTranscriptEvent[]

const temp = temporaryDirectories("codex-subagents-")

const NO_TURN = { turnStartedAt: () => undefined }

function started(thread: string, at: number) {
  return {
    at,
    id: `call_${thread}`,
    item: { activity: "started", thread, type: "subagent" },
    kind: "tool-item",
  } as const
}

function workStatus(subagents: CodexSubagents, id: string): AgentStreamToolStatus | undefined {
  const own = { status: "completed" } as const
  const result = subagents.result(id, own)
  return result === own ? undefined : result.status
}

test("a subagent forgotten past the cap is made again by no later record of its start, and is counted once", () => {
  const since = 1_000
  const subagents = new CodexSubagents(since, NO_TURN)
  const count = AGENT_STREAM_TOOL_LIMITS.subagents + 1
  for (let index = 0; index < count; index += 1) {
    subagents.item(started(`thread-${index}`, since + index))
  }
  const first = subagents.list()
  const kept = first.list.map(({ id }) => id)
  expect(kept).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents)
  expect(kept).not.toContain("thread-0")
  expect(first.omitted).toBe(1)

  expect(subagents.item(started("thread-0", since + count))).toBe(false)
  const later = subagents.list()
  expect(later.list.map(({ id }) => id)).toEqual(kept)
  expect(later.omitted).toBe(1)
})

const abortReasons = [
  ["interrupted", "incomplete"],
  ["budget_limited", "incomplete"],
  ["replaced", "failed"],
  ["review_ended", "failed"],
] as const
test.each(abortReasons)(
  "reads a subagent whose turn Codex stopped as %s as %s",
  (reason, state) => {
    const subagents = new CodexSubagents(1_000, NO_TURN)
    subagents.item(started("thread-0", 2_000))
    const read = transcriptReader()
    for (const payload of [
      { type: "task_started", turn_id: "turn-0" },
      { reason, turn_id: "turn-0", type: "turn_aborted" },
    ]) {
      const line = { timestamp: "2026-12-19T00:00:00.000Z", type: "event_msg", payload }
      for (const event of read(JSON.stringify(line))) {
        subagents.childEvent("thread-0", "/child/rollout.jsonl", event)
      }
    }
    const [child] = subagents.list().list
    expect(child?.state).toBe(state)
    expect(child).not.toHaveProperty("outcome")
  },
)

const SUBAGENTS = AGENT_STREAM_TOOL_LIMITS.subagents

function line(at: number, type: string, payload: object): string {
  return JSON.stringify({ timestamp: new Date(at).toISOString(), type, payload })
}

function childLines(
  subagents: CodexSubagents,
  thread: string,
  payloads: readonly (readonly [number, object])[],
): boolean {
  const read = transcriptReader()
  let changed = false
  for (const [at, payload] of payloads) {
    for (const event of read(line(at, "event_msg", payload))) {
      changed = subagents.childEvent(thread, `/child/${thread}.jsonl`, event) || changed
    }
  }
  return changed
}

function pastTheCap(since: number, moved: string[] = []): CodexSubagents {
  const subagents = new CodexSubagents(since, {
    ...NO_TURN,
    callsMoved: (toolCallIds) => void moved.push(...toolCallIds),
  })
  for (let index = 0; index <= SUBAGENTS; index += 1) {
    subagents.item(started(`thread-${index}`, since + index))
  }
  return subagents
}

const endRecords: readonly (readonly [
  string,
  AgentStreamToolStatus,
  (subagents: CodexSubagents, at: number) => boolean,
])[] = [
  [
    "a V2 activity that its turn completed",
    "completed",
    (subagents, at) =>
      subagents.item({
        at,
        id: "activity-completed",
        item: { activity: "completed", thread: "thread-0", type: "subagent" },
        kind: "tool-item",
      }),
  ],
  [
    "a V2 activity that it was interrupted",
    "incomplete",
    (subagents, at) =>
      subagents.item({
        at,
        id: "call_interrupt",
        item: { activity: "interrupted", thread: "thread-0", type: "subagent" },
        kind: "tool-item",
      }),
  ],
  [
    "a wait call's record that it errored",
    "failed",
    (subagents, at) =>
      subagents.item({
        at,
        id: "call_wait",
        item: {
          agents: [{ message: "Model at capacity.", status: "errored", thread: "thread-0" }],
          status: "completed",
          tool: "wait",
          type: "collab",
        },
        kind: "tool-item",
      }),
  ],
  [
    "a close_agent call's record that it shut down",
    "incomplete",
    (subagents, at) =>
      subagents.item({
        at,
        id: "call_close",
        item: {
          agents: [{ status: "shutdown", thread: "thread-0" }],
          status: "completed",
          tool: "close_agent",
          type: "collab",
        },
        kind: "tool-item",
      }),
  ],
  [
    "a wait_agent call's output that it completed",
    "completed",
    (subagents, at) =>
      subagents.waited(
        JSON.stringify({ status: { "thread-0": { completed: "Counted." } }, timed_out: false }),
        at,
      ),
  ],
  [
    "its own rollout's end of its turn",
    "completed",
    (subagents, at) =>
      childLines(subagents, "thread-0", [[at, { turn_id: "turn-0", type: "task_complete" }]]),
  ],
  [
    "its own rollout's end of its turn on a model error",
    "failed",
    (subagents, at) =>
      childLines(subagents, "thread-0", [
        [
          at,
          {
            error: { message: "Selected model is at capacity. Please try a different model." },
            last_agent_message: null,
            turn_id: "turn-0",
            type: "task_complete",
          },
        ],
      ]),
  ],
  [
    "its own rollout's interrupted turn",
    "incomplete",
    (subagents, at) =>
      childLines(subagents, "thread-0", [
        [at, { reason: "interrupted", turn_id: "turn-0", type: "turn_aborted" }],
      ]),
  ],
]

test.each(endRecords)(
  "counts a subagent the list left out while it ran as running, and its call in progress, until %s ends it as %s",
  (_record, state, end) => {
    const since = 1_000
    const moved: string[] = []
    const subagents = pastTheCap(since, moved)
    expect(subagents.list()).toMatchObject({ omitted: 1, runningOmitted: 1 })
    expect(workStatus(subagents, "call_thread-0")).toBe("in_progress")
    expect(workStatus(subagents, "call_thread-1")).toBe("in_progress")
    moved.length = 0

    expect(end(subagents, since + 100)).toBe(true)
    expect(subagents.list()).toMatchObject({ omitted: 1, runningOmitted: 0 })
    expect(workStatus(subagents, "call_thread-0")).toBe(state)
    expect(moved).toEqual(["call_thread-0"])
  },
)

test("a record older than the one that gave a subagent its state when the list left it out does not end it", () => {
  const since = 1_000
  const subagents = new CodexSubagents(since, NO_TURN)
  subagents.item(started("thread-0", since))
  childLines(subagents, "thread-0", [[since + 500, { turn_id: "turn-1", type: "task_started" }]])
  for (let index = 1; index <= SUBAGENTS; index += 1) {
    subagents.item(started(`thread-${index}`, since + 600 + index))
  }
  expect(subagents.list()).toMatchObject({ omitted: 1, runningOmitted: 1 })

  const olderWait = JSON.stringify({ status: { "thread-0": { completed: "The first task." } } })
  expect(subagents.waited(olderWait, since + 400)).toBe(false)
  expect(subagents.list()).toMatchObject({ runningOmitted: 1 })
  expect(workStatus(subagents, "call_thread-0")).toBe("in_progress")

  expect(
    childLines(subagents, "thread-0", [
      [since + 900, { turn_id: "turn-1", type: "task_complete" }],
    ]),
  ).toBe(true)
  expect(subagents.list()).toMatchObject({ runningOmitted: 0 })
  expect(workStatus(subagents, "call_thread-0")).toBe("completed")
})

function sentTo(thread: string): CodexToolItem {
  return {
    arguments: { prompt: "Count the words too.", threadId: thread },
    output: JSON.stringify({ threadId: thread }),
    server: "codex_tui",
    status: "completed",
    tool: "send_message_to_thread",
    type: "mcp",
  }
}

function waitedFor(thread: string): CodexToolItem {
  return {
    arguments: { targets: [{ threadId: thread }], timeoutMs: 30_000 },
    output: JSON.stringify({
      timedOut: false,
      wake: { reason: "turnCompleted", threadId: thread },
    }),
    server: "codex_tui",
    status: "completed",
    tool: "wait_threads",
    type: "mcp",
  }
}

test("lists, as a result's children, only the subagent its record started, kept or forgotten past the cap, and none for a send_message_to_thread or a wait_threads on a task this session started", () => {
  const subagents = pastTheCap(1_000)
  expect(subagents.list().list.map(({ id }) => id)).not.toContain("thread-0")
  expect(subagents.children(started("thread-0", 1_000).item)).toEqual(["thread-0"])
  expect(subagents.children(started("thread-1", 1_001).item)).toEqual(["thread-1"])
  for (const thread of ["thread-0", "thread-1"]) {
    expect(subagents.children(sentTo(thread))).toEqual([])
    expect(subagents.children(waitedFor(thread))).toEqual([])
  }
})

test("keeps the row of a subagent the list forgot past the cap as its call's result showed it, in the state the work still gives it", () => {
  const subagents = pastTheCap(1_000)
  expect(subagents.list().list.map(({ id }) => id)).not.toContain("thread-0")
  expect(subagents.startedChild("thread-0")).toEqual({
    id: "thread-0",
    state: "pending",
    title: "thread-0",
  })
  expect(subagents.startedChild("thread-unknown")).toBeUndefined()
})

function taskToolRecord(id: string, tool: string, args: object, thread: string, at: number) {
  return {
    completed_at_ms: at + 10,
    item: {
      arguments: args,
      id,
      result: {
        content: [{ text: JSON.stringify({ threadId: thread }), type: "text" }],
        isError: false,
      },
      server: "codex_tui",
      status: "completed",
      tool,
      type: "McpToolCall",
    },
    started_at_ms: at,
    type: "item_completed",
  }
}

test("runs a subagent's own task that had ended again as the work of the subagent's send_message_to_thread, while its create keeps the end of the run it started", () => {
  const subagents = new CodexSubagents(1_000, NO_TURN)
  subagents.item(started("thread-0", 1_000))
  childLines(subagents, "thread-0", [
    [1_100, { turn_id: "turn-0", type: "task_started" }],
    [
      1_200,
      taskToolRecord("call_own_create", "create_thread", { prompt: "Count." }, "grand", 1_200),
    ],
  ])
  childLines(subagents, "grand", [
    [1_300, { turn_id: "turn-g", type: "task_started" }],
    [1_400, { turn_id: "turn-g", type: "task_complete" }],
  ])
  expect(workStatus(subagents, "call_own_create")).toBe("completed")
  childLines(subagents, "thread-0", [
    [
      2_000,
      taskToolRecord(
        "call_own_send",
        "send_message_to_thread",
        { prompt: "Again.", threadId: "grand" },
        "grand",
        2_000,
      ),
    ],
  ])
  expect(workStatus(subagents, "call_own_create")).toBe("completed")
  expect(workStatus(subagents, "call_own_send")).toBe("in_progress")
})

function collabRecord(id: string, tool: string, thread: string, status: string, at: number) {
  return {
    at,
    id,
    item: { agents: [{ status, thread }], tool, type: "collab" },
    kind: "tool-item",
  } as const
}

test("runs a subagent that had ended again as a V1 send_input's work where the send reached it, and not where Codex held no such thread", () => {
  const subagents = new CodexSubagents(1_000, NO_TURN)
  subagents.item(collabRecord("call_spawn", "spawn_agent", "thread-0", "pending_init", 1_000))
  childLines(subagents, "thread-0", [
    [1_100, { turn_id: "turn-0", type: "task_started" }],
    [1_200, { turn_id: "turn-0", type: "task_complete" }],
  ])
  expect(workStatus(subagents, "call_spawn")).toBe("completed")

  subagents.item(collabRecord("call_refused", "send_input", "thread-0", "not_found", 2_000))
  expect(workStatus(subagents, "call_refused")).toBeUndefined()
  expect(subagents.list().list.map(({ state }) => state)).toEqual(["completed"])

  subagents.item(collabRecord("call_sent", "send_input", "thread-0", "running", 3_000))
  expect(workStatus(subagents, "call_sent")).toBe("in_progress")
  expect(workStatus(subagents, "call_spawn")).toBe("completed")
  expect(subagents.list().list.map(({ state }) => state)).toEqual(["running"])
})

const SESSION = "codex-subagents"
const T = Date.parse("2026-12-19T01:00:00.000Z")

function threadOf(index: number): string {
  return `01a28c00-0000-7000-8000-${String(index).padStart(12, "0")}`
}

interface StartedCall {
  readonly call: string
  readonly lines: readonly string[]
}

type StartingCall = (index: number, thread: string, at: number) => StartedCall

function spawnAgentCall(
  index: number,
  thread: string,
  at: number,
  message = `Count to ${index}.`,
): StartedCall {
  const call = `call_spawn_${index}`
  return {
    call,
    lines: [
      line(at, "response_item", {
        arguments: JSON.stringify({ message }),
        call_id: call,
        id: `fc_spawn_${index}`,
        name: "spawn_agent",
        type: "function_call",
      }),
      line(at, "event_msg", {
        completed_at_ms: at,
        item: {
          id: call,
          prompt: message,
          receiver_thread_ids: [thread],
          status: "completed",
          tool: "spawn_agent",
          type: "CollabAgentToolCall",
        },
        type: "item_completed",
      }),
      line(at, "response_item", {
        call_id: call,
        id: `fco_spawn_${index}`,
        output: JSON.stringify({ agent_id: thread }),
        type: "function_call_output",
      }),
    ],
  }
}

const startingCalls: readonly (readonly [string, StartingCall])[] = [
  ["spawn_agent", spawnAgentCall],
  [
    "multi-agent V2 spawn_agent",
    (index, thread, at) => {
      const call = `call_v2_${index}`
      return {
        call,
        lines: [
          line(at, "response_item", {
            arguments: JSON.stringify({
              message: `Count to ${index}.`,
              task_name: `counter_${index}`,
            }),
            call_id: call,
            id: `fc_v2_${index}`,
            name: "spawn_agent",
            namespace: "collaboration",
            type: "function_call",
          }),
          line(at, "event_msg", {
            completed_at_ms: at,
            item: {
              agent_path: `/root/counter_${index}`,
              agent_thread_id: thread,
              id: call,
              kind: "started",
              type: "SubAgentActivity",
            },
            started_at_ms: at,
            type: "item_completed",
          }),
          line(at, "response_item", {
            call_id: call,
            id: `fco_v2_${index}`,
            output: JSON.stringify({ task_name: `/root/counter_${index}` }),
            type: "function_call_output",
          }),
        ],
      }
    },
  ],
  [
    "create_thread",
    (index, thread, at) => {
      const call = `call_create_${index}`
      const args = { prompt: `Count to ${index}.`, title: `Counter ${index}` }
      const answer = JSON.stringify({ threadId: thread })
      return {
        call,
        lines: [
          line(at, "response_item", {
            arguments: JSON.stringify(args),
            call_id: call,
            id: `fc_create_${index}`,
            name: "create_thread",
            namespace: "mcp__codex_tui",
            type: "function_call",
          }),
          line(at, "event_msg", {
            completed_at_ms: at,
            item: {
              arguments: args,
              id: call,
              result: { content: [{ text: answer, type: "text" }], isError: false },
              server: "codex_tui",
              status: "completed",
              tool: "create_thread",
              type: "McpToolCall",
            },
            started_at_ms: at,
            type: "item_completed",
          }),
          line(at, "response_item", {
            call_id: call,
            id: `fco_create_${index}`,
            output: [{ text: answer, type: "input_text" }],
            type: "function_call_output",
          }),
        ],
      }
    },
  ],
  [
    "code-mode script's nested create_thread",
    (index, thread, at) => {
      const call = `nested_create_${index}`
      return {
        call,
        lines: [
          line(at, "event_msg", {
            completed_at_ms: at,
            item: {
              arguments: { prompt: `Count to ${index}.`, title: `Counter ${index}` },
              content_items: [{ text: JSON.stringify({ threadId: thread }), type: "inputText" }],
              id: call,
              namespace: "codex_tui",
              status: "completed",
              success: true,
              tool: "create_thread",
              type: "DynamicToolCall",
            },
            started_at_ms: at,
            type: "item_completed",
          }),
        ],
      }
    },
  ],
]

async function watched(now: number) {
  const nats = new FakeNats()
  const stream = startCodexAgentStream({ connection: nats, now: () => now, sessionId: SESSION })
  const frames = (): AgentStreamFrame[] =>
    nats.published
      .filter((entry) => entry.subject === agentStreamFramesSubject(SESSION))
      .map((entry) => JSON.parse(new TextDecoder().decode(entry.data)))
  nats.emit(agentStreamControlSubject(SESSION), JSON.stringify({ type: "watch", v: 1 }))
  await until("a viewer watches the Codex session", () =>
    frames().some((frame) => frame.kind === "settings"),
  )
  return { frames, nats, stream }
}

function startPastTheCap(
  stream: CodexAgentStream,
  start: StartingCall,
  childReaders: Map<string, RolloutReader>,
): string {
  const read = transcriptReader(NO_DELIVERIES)
  let first: string | undefined
  for (let index = 0; index <= SUBAGENTS; index += 1) {
    const at = T + index * 10
    const { call, lines } = start(index, threadOf(index), at)
    first ??= call
    for (const raw of lines) for (const event of read(raw)) stream.event(event)
    childTurn(stream, childReaders, threadOf(index), at + 1, "task_started")
  }
  if (first === undefined) throw new Error("no call started a subagent")
  return first
}

function childTurn(
  stream: CodexAgentStream,
  childReaders: Map<string, RolloutReader>,
  thread: string,
  at: number,
  type: "task_started" | "task_complete",
): void {
  const read = childReaders.get(thread) ?? transcriptReader()
  childReaders.set(thread, read)
  for (const event of read(line(at, "event_msg", { turn_id: `turn-${thread}`, type }))) {
    stream.childEvent(thread, `/child/${thread}.jsonl`, event)
  }
}

function resultsOf(frames: readonly AgentStreamFrame[], call: string) {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === call
      ? [{ at: frame.result.at, status: frame.result.status }]
      : [],
  )
}

function statusRuns(frames: readonly AgentStreamFrame[], call: string): unknown[] {
  return resultsOf(frames, call)
    .map(({ status }) => status)
    .filter((status, index, statuses) => status !== statuses[index - 1])
}

function lastSubagents(frames: readonly AgentStreamFrame[]) {
  return frames.findLast((frame) => frame.kind === "subagents")
}

test.each(startingCalls)(
  "keeps a %s call whose subagent the list left out while it ran in progress, and counts that subagent as running, until its own rollout ends its turn",
  async (_form, start) => {
    const host = await watched(T)
    const childReaders = new Map<string, RolloutReader>()
    try {
      const first = startPastTheCap(host.stream, start, childReaders)
      expect(statusRuns(host.frames(), first)).toEqual(["in_progress"])
      const leftOut = lastSubagents(host.frames())
      expect(leftOut).toMatchObject({ omitted: 1, runningOmitted: 1 })
      expect(
        leftOut?.kind === "subagents" ? leftOut.subagents.map(({ id }) => id) : [],
      ).not.toContain(threadOf(0))

      childTurn(host.stream, childReaders, threadOf(0), T + 5_000, "task_complete")
      const results = resultsOf(host.frames(), first)
      expect(statusRuns(host.frames(), first)).toEqual(["in_progress", "completed"])
      expect(new Set(results.map(({ at }) => at)).size).toBe(1)
      expect(lastSubagents(host.frames())).toMatchObject({ omitted: 1, runningOmitted: 0 })
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

function pinnedCounts(frames: readonly AgentStreamFrame[]) {
  const frame = lastSubagents(frames)
  return frame?.kind === "subagents"
    ? {
        ids: frame.subagents.map(({ id }) => id),
        omitted: frame.omitted ?? 0,
        runningOmitted: frame.runningOmitted ?? 0,
      }
    : undefined
}

function sessionTurn(stream: CodexAgentStream, at: number): void {
  const read = transcriptReader(NO_DELIVERIES)
  for (const event of read(
    line(at, "event_msg", { turn_id: `turn-${at}`, type: "task_started" }),
  )) {
    stream.event(event)
  }
}

test("drops every subagent past the cap that ended, and the one the list left out from its count, when the session's next turn starts", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  try {
    const [, start] = startingCalls[0] ?? []
    if (start === undefined) throw new Error("no starting call")
    startPastTheCap(host.stream, start, childReaders)
    for (let index = 0; index <= SUBAGENTS; index += 1) {
      childTurn(host.stream, childReaders, threadOf(index), T + 5_000 + index, "task_complete")
    }
    expect(pinnedCounts(host.frames())).toMatchObject({ omitted: 1, runningOmitted: 0 })
    sessionTurn(host.stream, T + 10_000)
    expect(pinnedCounts(host.frames())).toEqual({ ids: [], omitted: 0, runningOmitted: 0 })
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

test("dates each subagent an earlier process ran with no record of its end at that process's end, and drops them and the one left out at the session's next turn", async () => {
  const since = T + 60_000
  const host = await watched(since)
  try {
    const [, start] = startingCalls[0] ?? []
    if (start === undefined) throw new Error("no starting call")
    startPastTheCap(host.stream, start, new Map())
    const frame = lastSubagents(host.frames())
    expect(
      frame?.kind === "subagents"
        ? frame.subagents.map(({ endedAt, state }) => [state, endedAt])
        : [],
    ).toEqual(Array.from({ length: SUBAGENTS }, () => ["incomplete", since - 1]))
    sessionTurn(host.stream, since + 10_000)
    expect(pinnedCounts(host.frames())).toEqual({ ids: [], omitted: 0, runningOmitted: 0 })
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

test("pages a subagent's own rows through the cursor its call's result gives it, once the list forgot it past the cap", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  const rollout = join(temp(), `${threadOf(0)}.jsonl`)
  writeFileSync(
    rollout,
    [
      line(T + 1, "event_msg", { turn_id: "turn-0", type: "task_started" }),
      line(T + 2, "response_item", {
        content: [{ text: "Counting to 0.", type: "output_text" }],
        id: "msg_child_0",
        role: "assistant",
        type: "message",
      }),
    ]
      .map((raw) => `${raw}\n`)
      .join(""),
  )
  try {
    const read = transcriptReader(NO_DELIVERIES)
    for (let index = 0; index <= SUBAGENTS; index += 1) {
      const at = T + index * 10
      for (const raw of spawnAgentCall(index, threadOf(index), at).lines) {
        for (const event of read(raw)) host.stream.event(event)
      }
      if (index > 0) childTurn(host.stream, childReaders, threadOf(index), at + 1, "task_started")
      else {
        const readChild = transcriptReader()
        for (const raw of readFileSync(rollout, "utf8").trimEnd().split("\n")) {
          for (const event of readChild(raw)) host.stream.childEvent(threadOf(0), rollout, event)
        }
      }
    }
    expect(pinnedCounts(host.frames())).toMatchObject({ omitted: 1 })
    expect(pinnedCounts(host.frames())?.ids).not.toContain(threadOf(0))
    const transcript = startedDraws(host.frames(), "call_spawn_0").at(-1)?.started?.[0]?.transcript
    if (transcript === undefined) throw new Error("Expected the forgotten subagent's cursor")
    host.nats.emit(
      agentStreamControlSubject(SESSION),
      JSON.stringify({ before: transcript, type: "history", v: 1 }),
      "_INBOX.forgotten-page",
    )
    const reply = await until("the forgotten subagent's page", () =>
      host.nats.repliesOn("_INBOX.forgotten-page").at(0),
    )
    const page = JSON.parse(reply) as AgentStreamHistoryPage
    const words = page.frames.flatMap((frame) =>
      frame.kind === "message"
        ? frame.message.parts.flatMap((part) => (part.type === "text" ? [part.text] : []))
        : [],
    )
    expect(words).toContain("Counting to 0.")
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

function followupCall(index: number, thread: string, at: number): StartedCall {
  const call = `call_followup_${index}`
  return {
    call,
    lines: [
      line(at, "response_item", {
        arguments: JSON.stringify({ message: "Count again.", target: `/root/counter_${index}` }),
        call_id: call,
        id: `fc_followup_${index}`,
        name: "followup_task",
        namespace: "collaboration",
        type: "function_call",
      }),
      line(at, "event_msg", {
        completed_at_ms: at,
        item: {
          agent_path: `/root/counter_${index}`,
          agent_thread_id: thread,
          id: call,
          kind: "interacted",
          type: "SubAgentActivity",
        },
        started_at_ms: at,
        type: "item_completed",
      }),
      line(at, "response_item", {
        call_id: call,
        id: `fco_followup_${index}`,
        output: "",
        type: "function_call_output",
      }),
    ],
  }
}

test("runs a subagent a followup_task hands a later task after it ended as that call's work, while the spawn call keeps the end of the run it started", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  try {
    const read = transcriptReader(NO_DELIVERIES)
    const feed = ({ lines }: StartedCall): void => {
      for (const raw of lines) for (const event of read(raw)) host.stream.event(event)
    }
    const [, start] = startingCalls[1] ?? []
    if (start === undefined) throw new Error("no V2 spawn form")
    const spawn = start(0, threadOf(0), T)
    feed(spawn)
    childTurn(host.stream, childReaders, threadOf(0), T + 1, "task_started")
    childTurn(host.stream, childReaders, threadOf(0), T + 1_000, "task_complete")
    const followup = followupCall(0, threadOf(0), T + 2_000)
    feed(followup)
    childTurn(host.stream, childReaders, threadOf(0), T + 2_001, "task_started")
    const last = (call: string) => resultsOf(host.frames(), call).at(-1)
    const endOf = (call: string) =>
      host
        .frames()
        .findLast((frame) => frame.kind === "tool-result" && frame.result.toolCallId === call)
    expect(last(spawn.call)?.status).toBe("completed")
    const spawnEnd = endOf(spawn.call)
    expect(spawnEnd?.kind === "tool-result" ? spawnEnd.result.endedAt : undefined).toBe(T + 1_000)
    expect(last(followup.call)?.status).toBe("in_progress")
    childTurn(host.stream, childReaders, threadOf(0), T + 3_000, "task_complete")
    expect(last(followup.call)?.status).toBe("completed")
    expect(last(spawn.call)?.status).toBe("completed")
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

function completedActivity(index: number, thread: string, at: number): string {
  return line(at, "event_msg", {
    completed_at_ms: at,
    item: {
      agent_path: `/root/counter_${index}`,
      agent_thread_id: thread,
      id: `subagent-completed-${index}-${at}`,
      kind: "completed",
      type: "SubAgentActivity",
    },
    started_at_ms: at,
    type: "item_completed",
  })
}

function collabCall(id: string, tool: string, thread: string, state: unknown, at: number) {
  return [
    line(at, "response_item", {
      arguments: JSON.stringify({ target: thread }),
      call_id: id,
      id: `fc_${id}`,
      name: tool,
      type: "function_call",
    }),
    line(at, "event_msg", {
      completed_at_ms: at,
      item: {
        agents_states: { [thread]: state },
        id,
        receiver_thread_ids: [thread],
        status: "completed",
        tool,
        type: "CollabAgentToolCall",
      },
      type: "item_completed",
    }),
    line(at, "response_item", {
      call_id: id,
      id: `fco_${id}`,
      output: "{}",
      type: "function_call_output",
    }),
  ]
}

function messageCall(id: string, thread: string, at: number): readonly string[] {
  const args = { prompt: "Count the words too.", threadId: thread }
  const answer = JSON.stringify({ threadId: thread })
  return [
    line(at, "response_item", {
      arguments: JSON.stringify(args),
      call_id: id,
      id: `fc_${id}`,
      name: "send_message_to_thread",
      namespace: "mcp__codex_tui",
      type: "function_call",
    }),
    line(at, "event_msg", {
      completed_at_ms: at,
      item: {
        arguments: args,
        id,
        result: { content: [{ text: answer, type: "text" }], isError: false },
        server: "codex_tui",
        status: "completed",
        tool: "send_message_to_thread",
        type: "McpToolCall",
      },
      started_at_ms: at,
      type: "item_completed",
    }),
    line(at, "response_item", {
      call_id: id,
      id: `fco_${id}`,
      output: [{ text: answer, type: "input_text" }],
      type: "function_call_output",
    }),
  ]
}

const laterTasks = [
  [
    "a V2 followup_task",
    () => {
      const spawn = startingCalls[1]?.[1](0, threadOf(0), T)
      if (spawn === undefined) throw new Error("no V2 spawn form")
      const later = followupCall(0, threadOf(0), T + 2_000)
      return {
        later: later.call,
        lines: [
          ...spawn.lines,
          completedActivity(0, threadOf(0), T + 1_000),
          ...later.lines,
          completedActivity(0, threadOf(0), T + 3_000),
        ],
        spawn: spawn.call,
      }
    },
  ],
  [
    "a V1 send_input",
    () => {
      const spawn = spawnAgentCall(0, threadOf(0), T)
      const done = { completed: "Done." }
      return {
        later: "call_send_0",
        lines: [
          ...spawn.lines,
          ...collabCall("call_wait_0", "wait", threadOf(0), done, T + 1_000),
          ...collabCall("call_send_0", "send_input", threadOf(0), "running", T + 2_000),
          ...collabCall("call_wait_1", "wait", threadOf(0), done, T + 3_000),
        ],
        spawn: spawn.call,
      }
    },
  ],
  [
    "a V1 send_input with no wait before it",
    () => {
      const spawn = spawnAgentCall(0, threadOf(0), T)
      return {
        later: "call_send_0",
        lines: [
          ...spawn.lines,
          ...collabCall("call_send_0", "send_input", threadOf(0), "running", T + 2_000),
        ],
        spawn: spawn.call,
      }
    },
  ],
  [
    "a task tool's send_message_to_thread",
    () => {
      const spawn = startingCalls[2]?.[1](0, threadOf(0), T)
      if (spawn === undefined) throw new Error("no create_thread form")
      return {
        later: "call_message_0",
        lines: [...spawn.lines, ...messageCall("call_message_0", threadOf(0), T + 2_000)],
        spawn: spawn.call,
      }
    },
  ],
] as const

const rereads = laterTasks.flatMap(([form, written]) => [
  [form, "after a codex resume", T + 60_000, written] as const,
  [form, "after a re-read in the same Codex process", T, written] as const,
])
test.each(rereads)(
  "reads %s's later task as that call's run and the spawn as it ended, %s",
  async (_form, _label, since, written) => {
    const host = await watched(since)
    try {
      const { later, lines, spawn } = written()
      const read = transcriptReader(NO_DELIVERIES)
      for (const raw of lines) for (const event of read(raw)) host.stream.event(event)
      const childReaders = new Map<string, RolloutReader>()
      childTurn(host.stream, childReaders, threadOf(0), T + 1, "task_started")
      childTurn(host.stream, childReaders, threadOf(0), T + 1_000, "task_complete")
      childTurn(host.stream, childReaders, threadOf(0), T + 2_001, "task_started")
      childTurn(host.stream, childReaders, threadOf(0), T + 3_000, "task_complete")
      const ended = (call: string) => {
        const frame = host
          .frames()
          .findLast((each) => each.kind === "tool-result" && each.result.toolCallId === call)
        return frame?.kind === "tool-result"
          ? { endedAt: frame.result.endedAt, status: frame.result.status }
          : undefined
      }
      expect({ later: ended(later), spawn: ended(spawn) }).toEqual({
        later: { endedAt: T + 3_000, status: "completed" },
        spawn: { endedAt: T + 1_000, status: "completed" },
      })
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

test("reads each of nine later tasks a task tool's send_message_to_thread handed one subagent as its call's run, after a codex resume", async () => {
  const host = await watched(T + 60_000)
  try {
    const spawn = startingCalls[2]?.[1](0, threadOf(0), T)
    if (spawn === undefined) throw new Error("no create_thread form")
    const sends = Array.from({ length: 9 }, (_, index) => `call_message_${index}`)
    const read = transcriptReader(NO_DELIVERIES)
    const lines = [
      ...spawn.lines,
      ...sends.flatMap((call, index) => messageCall(call, threadOf(0), T + 2_000 * (index + 1))),
    ]
    for (const raw of lines) for (const event of read(raw)) host.stream.event(event)
    const childReaders = new Map<string, RolloutReader>()
    for (let run = 0; run <= sends.length; run += 1) {
      childTurn(host.stream, childReaders, threadOf(0), T + 2_000 * run + 1, "task_started")
      childTurn(host.stream, childReaders, threadOf(0), T + 2_000 * run + 1_000, "task_complete")
    }
    const endedAt = (call: string) => {
      const frame = host
        .frames()
        .findLast((each) => each.kind === "tool-result" && each.result.toolCallId === call)
      return frame?.kind === "tool-result" ? frame.result.endedAt : undefined
    }
    expect([spawn.call, ...sends].map(endedAt)).toEqual(
      Array.from({ length: sends.length + 1 }, (_, run) => T + 2_000 * run + 1_000),
    )
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

test.each(startingCalls)(
  "reads a %s call whose subagent an earlier process ran, and the list left out with no record of its end, as incomplete, and counts no subagent left out as running",
  async (_form, start) => {
    const host = await watched(T + 60_000)
    try {
      const first = startPastTheCap(host.stream, start, new Map())
      expect(statusRuns(host.frames(), first)).toEqual(["incomplete"])
      expect(lastSubagents(host.frames())).toMatchObject({ omitted: 1, runningOmitted: 0 })
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

test("draws the result of a spawn_agent call whose subagent the list left out before its output came as in progress, until its own rollout ends its turn", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  try {
    const read = transcriptReader(NO_DELIVERIES)
    const feed = (raw: string | undefined): void => {
      if (raw === undefined) throw new Error("a call has no such line")
      for (const event of read(raw)) host.stream.event(event)
    }
    const calls = Array.from({ length: SUBAGENTS + 1 }, (_, index) =>
      spawnAgentCall(index, threadOf(index), T + index * 10),
    )
    for (const { lines } of calls) feed(lines[0])
    for (const [index, { lines }] of calls.entries()) {
      feed(lines[1])
      childTurn(host.stream, childReaders, threadOf(index), T + index * 10 + 1, "task_started")
    }
    for (const { lines } of calls) feed(lines[2])
    const first = calls[0]?.call ?? ""
    expect(resultsOf(host.frames(), first).map(({ status }) => status)).toEqual(["in_progress"])

    childTurn(host.stream, childReaders, threadOf(0), T + 5_000, "task_complete")
    expect(resultsOf(host.frames(), first).map(({ status }) => status)).toEqual([
      "in_progress",
      "completed",
    ])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

test("reads each spawn_agent call whose running subagent the frame's byte bound left out as in progress, as the pinned bar counts it, until its own rollout ends its turn", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  try {
    const read = transcriptReader(NO_DELIVERIES)
    const task = "Count the lines of every file under the working directory. ".repeat(40)
    const calls = Array.from({ length: SUBAGENTS / 2 }, (_, index) => {
      const at = T + index * 10
      const started = spawnAgentCall(index, threadOf(index), at, `${index}: ${task}`)
      for (const raw of started.lines) for (const event of read(raw)) host.stream.event(event)
      childTurn(host.stream, childReaders, threadOf(index), at + 1, "task_started")
      return started.call
    })
    const frame = lastSubagents(host.frames())
    const listed = new Set(frame?.kind === "subagents" ? frame.subagents.map(({ id }) => id) : [])
    const dropped = calls.filter((_, index) => !listed.has(threadOf(index)))
    expect(dropped.length).toBeGreaterThan(0)
    expect(frame).toMatchObject({ omitted: dropped.length, runningOmitted: dropped.length })
    for (const call of dropped) {
      expect(statusRuns(host.frames(), call)).toEqual(["in_progress"])
    }

    const first = dropped[0] ?? ""
    childTurn(host.stream, childReaders, threadOf(calls.indexOf(first)), T + 5_000, "task_complete")
    expect(statusRuns(host.frames(), first)).toEqual(["in_progress", "completed"])
    expect(lastSubagents(host.frames())).toMatchObject({
      omitted: dropped.length,
      runningOmitted: dropped.length - 1,
    })
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

function startedDraws(frames: readonly AgentStreamFrame[], call: string) {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === call
      ? [
          {
            started: frame.result.view?.kind === "subagent" ? frame.result.view.started : undefined,
            status: frame.result.status,
          },
        ]
      : [],
  )
}

function pinnedRows(frames: readonly AgentStreamFrame[]) {
  const listed = lastSubagents(frames)
  return (listed?.kind === "subagents" ? listed.subagents : []).map(
    ({ agent, id, state, title, transcript }) => ({
      id,
      title,
      ...(agent !== undefined && { agent }),
      state,
      ...(transcript !== undefined && { transcript }),
    }),
  )
}

test.each(startingCalls)(
  "draws a %s call's result with its subagent as the subagents frame lists it, and again once it runs and once it ends",
  async (_form, start) => {
    const host = await watched(T)
    const childReaders = new Map<string, RolloutReader>()
    try {
      const read = transcriptReader(NO_DELIVERIES)
      const { call, lines } = start(0, threadOf(0), T)
      for (const raw of lines) for (const event of read(raw)) host.stream.event(event)
      const pending = pinnedRows(host.frames())
      childTurn(host.stream, childReaders, threadOf(0), T + 1, "task_started")
      const running = pinnedRows(host.frames())
      childTurn(host.stream, childReaders, threadOf(0), T + 5_000, "task_complete")
      const ended = pinnedRows(host.frames())
      expect([pending, running, ended].map((rows) => rows.map(({ state }) => state))).toEqual([
        ["pending"],
        ["running"],
        ["completed"],
      ])
      expect(startedDraws(host.frames(), call)).toEqual([
        { started: pending, status: "in_progress" },
        { started: running, status: "in_progress" },
        { started: ended, status: "completed" },
      ])
    } finally {
      host.stream.stop()
      await host.nats.close()
    }
  },
)

function waitThreadsCall(index: number, threads: readonly string[], at: number): StartedCall {
  const call = `call_wait_${index}`
  const args = { targets: threads.map((threadId) => ({ threadId })), timeoutMs: 30_000 }
  const answer = JSON.stringify({
    polls: threads.map((id) => ({ schemaVersion: 1, thread: { id, status: { type: "active" } } })),
    timedOut: true,
  })
  return {
    call,
    lines: [
      line(at, "response_item", {
        arguments: JSON.stringify(args),
        call_id: call,
        id: `fc_wait_${index}`,
        name: "wait_threads",
        namespace: "mcp__codex_tui",
        type: "function_call",
      }),
      line(at, "event_msg", {
        completed_at_ms: at,
        item: {
          arguments: args,
          id: call,
          result: { content: [{ text: answer, type: "text" }], isError: false },
          server: "codex_tui",
          status: "completed",
          tool: "wait_threads",
          type: "McpToolCall",
        },
        started_at_ms: at,
        type: "item_completed",
      }),
      line(at, "response_item", {
        call_id: call,
        id: `fco_wait_${index}`,
        output: [{ text: answer, type: "input_text" }],
        type: "function_call_output",
      }),
    ],
  }
}

test("draws a wait_threads result on two tasks this session started with no task of its own, once, as its own record says", async () => {
  const host = await watched(T)
  const childReaders = new Map<string, RolloutReader>()
  try {
    const read = transcriptReader(NO_DELIVERIES)
    const feed = ({ lines }: StartedCall): void => {
      for (const raw of lines) for (const event of read(raw)) host.stream.event(event)
    }
    const create = startingCalls.find(([form]) => form === "create_thread")?.[1]
    if (create === undefined) throw new Error("no create_thread form")
    for (const index of [0, 1]) {
      feed(create(index, threadOf(index), T + index))
      childTurn(host.stream, childReaders, threadOf(index), T + index + 1, "task_started")
    }
    const wait = waitThreadsCall(0, [threadOf(0), threadOf(1)], T + 10)
    feed(wait)
    childTurn(host.stream, childReaders, threadOf(0), T + 5_000, "task_complete")
    childTurn(host.stream, childReaders, threadOf(1), T + 6_000, "task_complete")
    expect(pinnedRows(host.frames()).map(({ state }) => state)).toEqual(["completed", "completed"])
    expect(startedDraws(host.frames(), wait.call)).toEqual([
      { started: undefined, status: "completed" },
    ])
    expect(
      host
        .frames()
        .flatMap((frame) =>
          frame.kind === "tool-result" && frame.result.toolCallId === wait.call
            ? [frame.result.view]
            : [],
        ),
    ).toEqual([undefined])
  } finally {
    host.stream.stop()
    await host.nats.close()
  }
})

const V2_STARTED =
  readFileSync(join(import.meta.dir, "fixtures", "codex", "rollout-0.171.0-v2.jsonl"), "utf8")
    .split("\n")
    .at(12) ?? ""
const V2_THREAD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"

test("names the subagent a notice names by its thread, or by the place in the tree of agents its V2 activity gave it, and none other", () => {
  const subagents = new CodexSubagents(1_000, NO_TURN)
  for (const event of transcriptReader(NO_DELIVERIES)(V2_STARTED)) {
    if (event.kind === "tool-item") subagents.item(event)
  }
  expect(subagents.threadOf("/root/line_counter")).toBe(V2_THREAD)
  expect(subagents.threadOf(V2_THREAD)).toBe(V2_THREAD)
  expect(subagents.threadOf("/root/other_task")).toBeUndefined()
  expect(subagents.threadOf("01a28bb0-0000-7000-8000-000000000000")).toBeUndefined()
})
