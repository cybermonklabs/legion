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

/** A reader of one rollout's lines, as `transcriptReader` makes one. */
type RolloutReader = (raw: string) => CodexTranscriptEvent[]

const temp = temporaryDirectories("codex-subagents-")

/** A session none of whose turns has started: every child the list leaves out stays counted. */
const NO_TURN = { turnStartedAt: () => undefined }

/** The record that a multi-agent V2 `spawn_agent` call started the subagent `thread`
 *  (`SubAgentActivity` `started`), written at `at`. */
function started(thread: string, at: number) {
  return {
    at,
    id: `call_${thread}`,
    item: { activity: "started", thread, type: "subagent" },
    kind: "tool-item",
  } as const
}

/** The status the work the call `id` started gives its result (`CodexSubagents.result`);
 *  undefined for a call that started none, which keeps its own. */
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

// Codex reads a turn stopped for any reason but an interrupt or its budget as its agent erring
// (core/src/agent/status.rs:13-19 at rust-v0.171.0; the reasons, protocol/src/protocol.rs:
// 4713-4720), and writes the reason in the turn's `turn_aborted` (:4688-4698). The entry carries
// no words of the end: the view shows none.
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

/** A rollout line Codex wrote at `at`. */
function line(at: number, type: string, payload: object): string {
  return JSON.stringify({ timestamp: new Date(at).toISOString(), type, payload })
}

/** Hands `subagents` the subagent `thread`'s own rollout lines `payloads`, each an `event_msg` at
 *  its time, read by a reader of its own; whether a child changed. */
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

/** The first subagent of `SUBAGENTS + 1` V2 subagents started from `since` on, each pending, which
 *  the list left out while it ran; each call whose status a lifecycle event moved goes to `moved`. */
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

/** Each record of a 0.171.0 session that ends the subagent `thread-0`, written at `at`, with the
 *  state it ends it in: a V2 activity (core/src/agent/control/completion.rs:51-83,
 *  core/src/tools/handlers/multi_agents_v2/interrupt_agent.rs:62-74), a `wait` or `close_agent`
 *  call's record of each subagent's `AgentStatus` (protocol/src/items.rs), a `wait_agent` call's
 *  output, and the subagent's own turn's end. */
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

// The session's rollout and the child's own are read apart, so a record of the session's can be
// read after a newer one of the child's, as for a subagent the list holds.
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

/** The record of a `send_message_to_thread` call that the terminal's task tools, as the MCP server
 *  `codex_tui`, answered for the task `thread` (tui/src/dynamic_tools.rs:743-794 at
 *  rust-v0.171.0). */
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

/** The record of a `wait_threads` call whose answer says the task `thread` woke it
 *  (tui/src/dynamic_tools.rs:146-159, :872-876 at rust-v0.171.0). */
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

// A call's children are the children it started: a message to a task, or a wait for one, starts
// none, whoever started that task.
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

// The row of the call that started a subagent keeps it once the list forgot it past its cap, as
// that row showed it then, so a replay or a page still draws it.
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

/** The record of a task tool's call `id` of `tool`, with `args`, that the terminal answered for
 *  the task `thread`, started at `at` (tui/src/dynamic_tools.rs:515-656, :743-794 at
 *  rust-v0.171.0). */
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

// A subagent's own task that had ended and takes a later prompt from that subagent's own call
// runs again as that call's work, as one of the session's does.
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

/** A V1 multi-agent record of the call `id` of `tool` that names the subagent `thread` in the
 *  state `status`, written at `at` (`CollabAgentToolCall`'s `agents_states`). */
function collabRecord(id: string, tool: string, thread: string, status: string, at: number) {
  return {
    at,
    id,
    item: { agents: [{ status, thread }], tool, type: "collab" },
    kind: "tool-item",
  } as const
}

// Codex writes a V1 `send_input`'s record before it answers the model, also where the send failed,
// with the receiver's state after it: `not_found` for a thread it no longer holds
// (core/src/tools/handlers/multi_agents/send_input.rs:102-139 at rust-v0.171.0). Only a send that
// reached the subagent runs it again as that call's work.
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

/** The subagent the `index`th call starts. */
function threadOf(index: number): string {
  return `01a28c00-0000-7000-8000-${String(index).padStart(12, "0")}`
}

/** A call that starts a subagent: the id its result is drawn under, and the session's rollout
 *  lines of it, in their order. */
interface StartedCall {
  readonly call: string
  readonly lines: readonly string[]
}

/** The `index`th call of one form, which starts the subagent `thread` at `at`. */
type StartingCall = (index: number, thread: string, at: number) => StartedCall

/** A `spawn_agent` call that hands its subagent `message`, its `CollabAgentToolCall` record and
 *  its output. */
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

/**
 * Each form a Codex 0.171.0 rollout records a call that starts a subagent in, built on the
 * recorded sessions' lines of each (`fixtures/codex/rollout-0.171.0-v2.jsonl` 12-14 for a V2
 * spawn, `rollout-0.171.0-tasks.jsonl` 3-5 for `create_thread`): a `spawn_agent` call and its
 * `CollabAgentToolCall` record, a V2 `spawn_agent` call and its `SubAgentActivity` `started`, a
 * `create_thread` call and its `McpToolCall` record, each followed by the call's output, and a
 * code-mode script's nested `create_thread`, which Codex records only as its `DynamicToolCall`.
 */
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

/** A Codex live view a viewer watches, whose process began to follow the session at `now`. */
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

/**
 * Feeds `stream` `SUBAGENTS + 1` calls of the form `start`, ten milliseconds apart from `T` on,
 * each followed by the start of its subagent's turn in that subagent's own rollout, read by the
 * reader `childReaders` keeps for it; the first call's id.
 */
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

/** Hands `stream` the line of the subagent `thread`'s own rollout that its turn started, or
 *  completed, at `at`. */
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

/** Each status the result of the call `call` was drawn with, in order, and each place. */
function resultsOf(frames: readonly AgentStreamFrame[], call: string) {
  return frames.flatMap((frame) =>
    frame.kind === "tool-result" && frame.result.toolCallId === call
      ? [{ at: frame.result.at, status: frame.result.status }]
      : [],
  )
}

/** Each status the result of the call `call` was drawn with, in order, one drawn again in a row
 *  counted once: a result also goes out again at each change of a subagent it lists. */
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

/** The subagents the last `subagents` frame of `frames` lists, by id, with its counts of those
 *  left out. */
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

/** Hands `stream` the start of the session's next turn, at `at`, from its own rollout. */
function sessionTurn(stream: CodexAgentStream, at: number): void {
  const read = transcriptReader(NO_DELIVERIES)
  for (const event of read(
    line(at, "event_msg", { turn_id: `turn-${at}`, type: "task_started" }),
  )) {
    stream.event(event)
  }
}

// A subagent the list left out that has ended leaves the frame's count at the session's next
// turn, as each one the frame lists leaves it, so no count of ended subagents stays.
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

// An earlier process's end dates the end of the work it ran that no record ended, so that work
// leaves the frame, and its count, at the session's next turn.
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

// A subagent the list forgot past its cap keeps its page: the cursor its spawn call's result gives
// it still reads its own rollout, which the session kept as the list forgot it.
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

/** A V2 `followup_task` call that hands the subagent at `/root/counter_<index>`, its thread
 *  `thread`, a later task at `at`, with its `SubAgentActivity` `interacted` record and its
 *  output (core/src/tools/handlers/multi_agents_v2/message_tool.rs:86-98 at rust-v0.171.0). */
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

// A later task a call hands a subagent that had ended runs it again as that call's work, as Claude
// Code's SendMessage resumes one: the call that started it keeps the end of the run it started.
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

/** The V2 `SubAgentActivity` `completed` record of the subagent at `/root/counter_<index>`, its
 *  thread `thread`, that Codex writes in the parent's rollout as the subagent's turn completes, at
 *  `at` (`fixtures/codex/rollout-0.171.0-v2.jsonl` line 20). */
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

/** A V1 multi-agent call `id` of `tool` that names the subagent `thread` in the state `state` at
 *  `at`: its call, its `CollabAgentToolCall` record and its output. */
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

/** The lines of a task tool's `send_message_to_thread` call `id` to the task `thread` at `at`, as
 *  the terminal's rollout records them: the call, its `McpToolCall` record and its output. */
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

/** A subagent's start and a later task to it at `T` + 2 000, as each form writes them in the
 *  parent's rollout, with the parent's records of each of its two turns' ends, at `T` + 1 000 and
 *  + 3 000, where the form writes any: the spawn call and the call that hands the later task, with
 *  their lines in the parent's order. */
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

// A process that reads the rollout again, `codex resume` (records all written before it began)
// or the same Codex process after a plugin restart (records written since), reads the parent's
// rollout whole before a subagent's own, so the later task's call comes before any record of the
// run it follows: the call takes the subagent's next run once its own rollout gives the end of the
// run before, so the spawn keeps the end of its run and the later task's run is the run of the
// call that handed it, as live, whether or not a record of the parent's says that run ended.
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

// Each later task a task tool hands one subagent, read before any of the subagent's own records,
// waits for the end of the run before it, however many came before it.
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

// A subagent's process is the session's: one whose records were all written before this process
// began to follow the session, with no end of it, ended with that earlier process.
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

// A turn's calls run side by side, and Codex records each one's record as it completes, so the
// list can leave a subagent out before the output of the call that started it comes.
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

// A `subagents` frame holds at most `stateFrameBytes`, so where its children's entries pass that
// bound it leaves out children that still run, though the session keeps far fewer than its cap.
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

/** Each draw of the result of the call `call` among `frames`: its status, and the children its
 *  view shows as their rows do (`started`). */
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

/** What the last `subagents` frame of `frames` lists of each child that a call's row shows. */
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

// The row of a call that started a subagent shows that subagent as its pinned entry does, and the
// result goes out again at each change of it: the call reads in progress while its subagent waits
// and while it runs, so the subagent's start moves no status of the call.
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

/** The task tools' `wait_threads` call `index`, which waited for the tasks `threads` and whose
 *  answer reads each of them, as its record and its output: built on the recorded session's
 *  `wait_threads` (`fixtures/codex/rollout-0.171.0-tasks.jsonl` 6-8). */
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

// A wait for tasks starts none, so its result lists none, and a task's end draws it no more.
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

/** Line 13 of a recorded Codex 0.171.0 session with multi-agent V2 on: the `SubAgentActivity`
 *  `started` record of its spawn, which names the subagent's thread and its place in the tree of
 *  agents (`fixtures/codex/rollout-0.171.0-v2.jsonl`). */
const V2_STARTED =
  readFileSync(join(import.meta.dir, "fixtures", "codex", "rollout-0.171.0-v2.jsonl"), "utf8")
    .split("\n")
    .at(12) ?? ""
const V2_THREAD = "01a28bb0-c55a-7052-ba14-ee169ee51f1f"

// Codex's notice of a subagent's end to its parent names the subagent by its place in the tree of
// agents where it has one, else by its thread (core/src/agent/control/spawn.rs:1038-1048,
// core/src/context/subagent_notification.rs:37-47 at rust-v0.171.0).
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
