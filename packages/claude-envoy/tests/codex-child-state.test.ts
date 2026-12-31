import { expect, spyOn, test } from "bun:test"
import * as fs from "node:fs/promises"
import { mkdir, writeFile } from "node:fs/promises"
import { join } from "node:path"
import type { AgentStreamSubagent } from "@legion/contracts"
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories"
import { until } from "@legion/test-fixtures/wait"
import { followCodexChild } from "../src/codex/codex-child-rollouts"
import { type CodexTranscriptEvent, transcriptReader } from "../src/codex/codex-transcript"
import { CodexWork } from "../src/codex/codex-work"

const temp = temporaryDirectories("codex-child-state-")
const CHILD = "01a2c100-0000-7000-8000-000000000001"
const PATH = "/root/checker"
const BASE = Date.parse("2026-12-29T10:00:00.000Z")
const BEFORE = BASE - 3_600_000
const AFTER = BASE + 3_600_000
const ms = (seconds: number): number => BASE + Math.round(seconds * 1000)

interface Record {
  readonly from: "main" | "child"
  readonly line: string
}

function record(
  from: Record["from"],
  seconds: number | undefined,
  type: string,
  payload: object,
): Record {
  const timestamp = seconds === undefined ? {} : { timestamp: new Date(ms(seconds)).toISOString() }
  return { from, line: JSON.stringify({ ...timestamp, payload, type }) }
}

const turn = (s: number): Record =>
  record("main", s, "event_msg", { turn_id: `turn-${s}`, type: "task_started" })
const idle = (s: number): Record =>
  record("main", s, "event_msg", { turn_id: `turn-${s}`, type: "task_complete" })
const activity = (s: number, kind: string, id = `activity-${s}`): Record =>
  record("main", s, "event_msg", {
    completed_at_ms: ms(s),
    item: { agent_path: PATH, agent_thread_id: CHILD, id, kind, type: "SubAgentActivity" },
    started_at_ms: ms(s),
    type: "item_completed",
  })
const followup = (s: number): Record[] => [
  record("main", s, "response_item", {
    arguments: "{}",
    call_id: `follow-${s}`,
    name: "followup_task",
    type: "function_call",
  }),
  activity(s, "interacted", `follow-${s}`),
]
const collab = (s: number, tool: string, state: unknown): Record =>
  record("main", s, "event_msg", {
    completed_at_ms: ms(s),
    item: {
      agents_states: { [CHILD]: state },
      id: `${tool}-${s}`,
      receiver_agents: [{ agent_nickname: "Carson", thread_id: CHILD }],
      status: "completed",
      tool,
      type: "CollabAgentToolCall",
    },
    started_at_ms: ms(s),
    type: "item_completed",
  })
const notice = (s: number, status: unknown, path = PATH): Record =>
  record("main", s, "response_item", {
    content: [
      {
        text: `<subagent_notification>\n${JSON.stringify({ agent_path: path, status })}\n</subagent_notification>`,
        type: "input_text",
      },
    ],
    id: `notice-${s}`,
    internal_chat_message_metadata_passthrough: {
      content_item_kinds: ["multi_agent.subagent_notification"],
    },
    role: "user",
    type: "message",
  })
const final = (s: number, said: string): Record =>
  record("main", s, "response_item", {
    author: PATH,
    content: [
      {
        text: `Message Type: FINAL_ANSWER\nTask name: /root\nSender: ${PATH}\nPayload:\n${said}`,
        type: "input_text",
      },
    ],
    id: `final-${s}`,
    recipient: "/root",
    type: "agent_message",
  })
const begun = (s: number | undefined): Record =>
  record("child", s, "event_msg", { turn_id: `child-${s}`, type: "task_started" })
const ended = (s: number | undefined, outcome = "completed"): Record => {
  const turn_id = `child-${s}`
  const payloads: { readonly [outcome: string]: object } = {
    completed: { turn_id, type: "task_complete" },
    failed: {
      error: { codex_error_info: "other", message: "the model refused" },
      turn_id,
      type: "task_complete",
    },
    guardian: {
      error: { codex_error_info: "too_many_denials", message: "denied" },
      reason: "interrupted",
      turn_id,
      type: "turn_aborted",
    },
    incomplete: { reason: "interrupted", turn_id, type: "turn_aborted" },
  }
  return record("child", s, "event_msg", payloads[outcome] ?? {})
}

const v1 = {
  close: (s: number, state: unknown): Record => collab(s, "close_agent", state),
  input: (s: number): Record => collab(s, "send_input", { completed: "done" }),
  spawn: (s: number): Record => collab(s, "spawn_agent", "pending_init"),
  wait: (s: number, state: unknown = { completed: "done" }): Record => collab(s, "wait", state),
}

type Shown = string | AgentStreamSubagent
type Step = readonly [Record | readonly Record[], Shown]

function view(subagents: readonly AgentStreamSubagent[]): Shown {
  const [row] = subagents
  if (row === undefined) return "-"
  return row.endedAt === undefined
    ? row.state
    : `${row.state}@${Math.round((row.endedAt - BASE) / 10) / 100}`
}

const CASES: readonly (readonly [string, number, readonly Step[]])[] = [
  [
    "a second task by followup_task runs the child until its own next turn ends, and an older finished turn read late changes nothing",
    BEFORE,
    [
      [turn(0), "-"],
      [activity(1, "started"), "running"],
      [activity(2, "completed"), "completed@2"],
      [followup(3), "running"],
      [begun(1.1), "running"],
      [ended(1.9), "running"],
      [begun(3.1), "running"],
      [ended(4), "completed@4"],
      [activity(4.1, "completed"), "completed@4"],
    ],
  ],
  [
    "a second task by send_input runs the child until its own next turn ends, and an older finished turn read late changes nothing",
    BEFORE,
    [
      [turn(0), "-"],
      [v1.spawn(1), "running"],
      [v1.wait(2), "completed@2"],
      [v1.input(3), "running"],
      [ended(1.9), "running"],
      [begun(3.1), "running"],
      [ended(4), "completed@4"],
      [v1.wait(4.1), "completed@4"],
    ],
  ],
  [
    "a task given while the main agent has not recorded the first end runs the child past that older end",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [followup(3), "running"],
      [ended(2), "running"],
      [ended(4, "failed"), "failed@4"],
    ],
  ],
  [
    "a child that ends before the main agent's notice keeps its own end, read before the notice",
    BEFORE,
    [
      [v1.spawn(1), "running"],
      [begun(1.1), "running"],
      [ended(2), "completed@2"],
      [notice(2.5, { completed: "done" }, CHILD), "completed@2"],
    ],
  ],
  [
    "a child that ends before the main agent's notice keeps the notice, read after the notice",
    BEFORE,
    [
      [v1.spawn(1), "running"],
      [notice(2.5, { completed: "done" }, CHILD), "completed@2.5"],
      [begun(1.1), "completed@2.5"],
      [ended(2), "completed@2.5"],
    ],
  ],
  [
    "a child that works and ends after the main agent's notice shows its own later turn",
    BEFORE,
    [
      [v1.spawn(1), "running"],
      [notice(2.5, { completed: "done" }, CHILD), "completed@2.5"],
      [begun(2.8), "running"],
      [ended(3, "failed"), "failed@3"],
    ],
  ],
  [
    "a child that fails while the main agent is idle fails at its own end, stays through the next turn and leaves the one after",
    BEFORE,
    [
      [turn(0), "-"],
      [activity(1, "started"), "running"],
      [idle(1.5), "running"],
      [begun(1.1), "running"],
      [ended(2, "failed"), "failed@2"],
      [turn(3), "failed@2"],
      [final(3.1, "Agent errored: the model refused"), "failed@2"],
      [idle(3.5), "failed@2"],
      [turn(5), "-"],
    ],
  ],
  [
    "a child a person interrupts is incomplete at its own end",
    BEFORE,
    [
      [turn(0), "-"],
      [activity(1, "started"), "running"],
      [begun(1.1), "running"],
      [ended(1.5, "incomplete"), "incomplete@1.5"],
      [turn(2), "-"],
    ],
  ],
  [
    "a child Guardian stops is incomplete, from its own rollout or from the main agent's message alone",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [ended(1.5, "guardian"), "incomplete@1.5"],
      [final(1.6, "Agent interrupted by Guardian: denied"), "incomplete@1.5"],
    ],
  ],
  [
    "a child Guardian stops with no readable rollout of its own is incomplete at the main agent's message",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [final(1.6, "Agent interrupted by Guardian: denied"), "incomplete@1.6"],
    ],
  ],
  [
    "an error with no readable child rollout fails the child at the main agent's record",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [final(2, "Agent errored: the model refused"), "failed@2"],
    ],
  ],
  [
    "a shutdown ends a running child as incomplete and keeps an earlier end",
    BEFORE,
    [
      [v1.spawn(1), "running"],
      [v1.close(2, "shutdown"), "incomplete@2"],
    ],
  ],
  [
    "a shutdown after the child's own end keeps that end",
    BEFORE,
    [
      [v1.spawn(1), "running"],
      [begun(1.1), "running"],
      [ended(1.5), "completed@1.5"],
      [v1.close(2, "shutdown"), "completed@1.5"],
    ],
  ],
  [
    "a shutdown notice or a final answer after the child's recorded end keeps that end against older turns of the child read late",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [activity(2, "completed"), "completed@2"],
      [notice(4, "shutdown"), "completed@2"],
      [[begun(1.1), ended(2.1), begun(3)], "completed@2"],
      [final(5, "Agent errored: the model refused"), "completed@2"],
      [[ended(3.5), begun(4.5)], "completed@2"],
    ],
  ],
  [
    "after a host restart, a task given before the start keeps an older turn of the child read late from changing the end",
    AFTER,
    [
      [activity(1, "started"), "incomplete"],
      [activity(2, "completed"), "completed@2"],
      [followup(3), "completed@2"],
      [begun(2.5), "completed@2"],
      [begun(3.1), "incomplete"],
      [ended(3_610), "completed@3610"],
    ],
  ],
  [
    "after a host restart, a recorded end stays and an older end of the child's changes nothing",
    AFTER,
    [
      [turn(0), "-"],
      [activity(1, "started"), "incomplete"],
      [activity(2, "completed"), "completed@2"],
      [begun(1.1), "completed@2"],
      [ended(1.9), "completed@2"],
    ],
  ],
  [
    "after a host restart, an end only the child's rollout records ends the child",
    AFTER,
    [
      [activity(1, "started"), "incomplete"],
      [begun(1.1), "incomplete"],
      [ended(1.9, "failed"), "failed@1.9"],
    ],
  ],
  [
    "after a host restart, a child with no recorded end is incomplete until its own live end",
    AFTER,
    [
      [activity(1, "started"), "incomplete"],
      [begun(1.1), "incomplete"],
      [ended(3_610), "completed@3610"],
    ],
  ],
  [
    "after a host restart, a turn the child started after its recorded end, with no end of its own, is incomplete",
    AFTER,
    [
      [activity(1, "started"), "incomplete"],
      [activity(2, "completed"), "completed@2"],
      [followup(3), "completed@2"],
      [begun(3.1), "incomplete"],
      [ended(3_610), "completed@3610"],
    ],
  ],
  [
    "a child that works again after its row left comes back with its title through followup_task",
    BEFORE,
    [
      [turn(0), "-"],
      [activity(1, "started"), "running"],
      [activity(2, "completed"), "completed@2"],
      [idle(2.5), "completed@2"],
      [turn(3), "-"],
      [
        followup(4),
        {
          id: CHILD,
          startedAt: ms(4),
          state: "running",
          title: "checker",
          toolCallId: "activity-1",
        },
      ],
      [ended(2), "running"],
      [ended(5), "completed@5"],
    ],
  ],
  [
    "a child that works again after its row left comes back with its title through send_input",
    BEFORE,
    [
      [turn(0), "-"],
      [v1.spawn(1), "running"],
      [v1.wait(2), "completed@2"],
      [idle(2.5), "completed@2"],
      [turn(3), "-"],
      [
        v1.input(4),
        {
          id: CHILD,
          startedAt: ms(4),
          state: "running",
          title: "Carson",
          toolCallId: "spawn_agent-1",
        },
      ],
    ],
  ],
  [
    "a finished child whose row left changes nothing with a later turn of its own",
    BEFORE,
    [
      [turn(0), "-"],
      [activity(1, "started"), "running"],
      [ended(2), "completed@2"],
      [turn(3), "-"],
      [begun(3.5), "-"],
      [ended(4), "-"],
    ],
  ],
  [
    "an interaction the main agent ignores stays ignored, and the child's own turn runs it while its row is listed",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [activity(2, "completed"), "completed@2"],
      [activity(3, "interacted"), "completed@2"],
      [begun(3.1), "running"],
      [ended(3.5), "completed@3.5"],
    ],
  ],
  [
    "at the same time the child's own rollout wins",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [ended(2, "failed"), "failed@2"],
      [activity(2, "completed"), "failed@2"],
    ],
  ],
  [
    "a main agent's record at the time of the child's last one gives way, the other way round it does not",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [activity(2, "completed"), "completed@2"],
      [ended(2, "failed"), "failed@2"],
    ],
  ],
  [
    "an undated record applies in the order it is read",
    BEFORE,
    [
      [activity(1, "started"), "running"],
      [ended(undefined, "failed"), "failed"],
      [begun(undefined), "incomplete"],
      [activity(2, "completed"), "completed@2"],
    ],
  ],
]

for (const [name, startedAt, steps] of CASES) {
  test(name, () => {
    let shown: readonly AgentStreamSubagent[] = []
    const work = new CodexWork({
      publish: (_plan, subagents) => {
        shown = subagents
      },
      startedAt,
    })
    const main = transcriptReader()
    const child = transcriptReader()
    const seen: Shown[] = []
    const wanted: Shown[] = []
    for (const [records, expected] of steps) {
      for (const { from, line } of [records].flat()) {
        if (from === "main") for (const event of main(line)) work.event(event)
        else for (const event of child(line)) work.child(CHILD, event)
      }
      seen.push(typeof expected === "string" ? view(shown) : (shown[0] ?? "-"))
      wanted.push(expected)
      expect(work.listed()).toEqual(shown.map(({ id }) => id))
    }
    expect(seen).toEqual(wanted)
  })
}

test("a child's rollout found after a discovery whose publish throws once is still read", async () => {
  const home = temp()
  const day = join(home, "sessions", "2026", "12", "29")
  await mkdir(day, { recursive: true })
  let throws = 1
  const events: CodexTranscriptEvent[] = []
  const warnings: string[] = []
  const follower = followCodexChild(CHILD, {
    event: (event) => void events.push(event),
    hold: () => () => {
      if (throws-- > 0) throw new Error("publish failed")
    },
    home,
    lookMs: 1,
    pollMs: 20,
    warn: (text) => void warnings.push(text),
  })
  try {
    await until("the first discovery's warning", () => warnings.length > 0)
    expect(warnings).toEqual(["the live view could not send a subagent's lists — publish failed"])
    await writeFile(
      join(day, `rollout-2026-12-29T10-00-00-${CHILD}.jsonl`),
      `${[begun(1), ended(2)].map(({ line }) => line).join("\n")}\n`,
    )
    await until("the child's turns", () => events.length === 2)
    expect(events.map(({ kind }) => kind)).toEqual(["turn-started", "turn-ended"])
  } finally {
    follower.stop()
  }
})

test("a child's rollout that exists and cannot be opened gives one warning, not one a poll, and is read once it can be", async () => {
  const home = temp()
  const day = join(home, "sessions", "2026", "12", "29")
  await mkdir(day, { recursive: true })
  const path = join(day, `rollout-2026-12-29T10-00-00-${CHILD}.jsonl`)
  await writeFile(path, `${[begun(1), ended(2)].map(({ line }) => line).join("\n")}\n`)
  let refusing = true
  let refused = 0
  const realOpen = fs.open
  const opens = spyOn(fs, "open").mockImplementation(async (...args) => {
    if (refusing && args[0] === path) {
      refused += 1
      throw Object.assign(new Error(`EACCES: permission denied, open '${path}'`), {
        code: "EACCES",
      })
    }
    return realOpen(...args)
  })
  const events: CodexTranscriptEvent[] = []
  const warnings: string[] = []
  const follower = followCodexChild(CHILD, {
    event: (event) => void events.push(event),
    hold: () => () => undefined,
    home,
    pollMs: 1,
    warn: (text) => void warnings.push(text),
  })
  try {
    await until("five refused opens", () => refused >= 5)
    expect(warnings).toEqual([
      `could not open the Codex subagent transcript ${path}: EACCES: permission denied, open '${path}'`,
    ])
    refusing = false
    await until("the child's turns", () => events.length === 2)
    expect([events.map(({ kind }) => kind), warnings.length]).toEqual([
      ["turn-started", "turn-ended"],
      1,
    ])
  } finally {
    follower.stop()
    opens.mockRestore()
  }
})
