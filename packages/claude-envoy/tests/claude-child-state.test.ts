import { describe, expect, test } from "bun:test"
import { readFileSync } from "node:fs"
import { join } from "node:path"
import type { AgentStreamSubagent } from "@legion/contracts"
import { ClaudeWork } from "../src/claude-work"

type Row = Record<string, unknown>

const FIXTURES = join(import.meta.dir, "fixtures", "claude")
const AGENT = "a0f00000000000001"
const LAUNCH = "toolu_launch"

const at = (seconds: number): string =>
  new Date(Date.UTC(2026, 11, 29, 5, 0, 0, seconds * 1000)).toISOString()

function call(id: string, name: string, input: Row, time: number, outcome: Row): Row[] {
  return [
    {
      message: {
        content: [{ id, input, name, type: "tool_use" }],
        id: `msg_${id}`,
        role: "assistant",
      },
      timestamp: at(time),
      type: "assistant",
    },
    {
      message: { content: [{ content: "ok", tool_use_id: id, type: "tool_result" }], role: "user" },
      timestamp: at(time + 0.01),
      toolUseResult: outcome,
      type: "user",
    },
  ]
}

const launch = (time: number): Row[] =>
  call(
    LAUNCH,
    "Agent",
    {
      description: "Kid",
      prompt: "work",
      run_in_background: true,
      subagent_type: "general-purpose",
    },
    time,
    { agentId: AGENT, isAsync: true, status: "async_launched" },
  )

const resume = (id: string, time: number): Row[] =>
  call(id, "SendMessage", { message: "more", to: AGENT }, time, {
    resumedAgentId: AGENT,
    success: true,
  })

const taskStop = (time: number): Row[] =>
  call("toolu_stop", "TaskStop", { task_id: AGENT }, time, { task_id: AGENT })

function notice(time: number, status: string, named: boolean, durationMs?: number): Row {
  const named_ = named ? `<tool-use-id>${LAUNCH}</tool-use-id>\n` : ""
  const usage =
    durationMs === undefined ? "" : `<usage><duration_ms>${durationMs}</duration_ms></usage>\n`
  return {
    content: `<task-notification>\n<task-id>${AGENT}</task-id>\n${named_}<status>${status}</status>\n${usage}</task-notification>`,
    operation: "enqueue",
    timestamp: at(time),
    type: "queue-operation",
  }
}

const stopAll = (time: number): Row => ({
  subtype: "agents_killed",
  timestamp: at(time),
  type: "system",
})

function own(type: "user" | "assistant", time: number | undefined, message: Row): Row {
  return {
    agentId: AGENT,
    isSidechain: true,
    message,
    type,
    ...(time === undefined ? {} : { timestamp: at(time) }),
  }
}

const says = (time: number | undefined, words: string): Row =>
  own("user", time, { content: words, role: "user" })

const answers = (time: number, stopReason: string): Row =>
  own("assistant", time, {
    content: [{ text: "ok", type: "text" }],
    id: `msg_own_${time}`,
    role: "assistant",
    stop_reason: stopReason,
  })

const result = (time: number, words: string): Row =>
  own("user", time, {
    content: [{ content: words, is_error: true, tool_use_id: "toolu_own", type: "tool_result" }],
    role: "user",
  })

type Step = readonly ["main", readonly Row[]] | readonly ["own", readonly Row[]]

const HOST_STARTED = Date.parse(at(0))

function shownStates(steps: readonly Step[], startedAt: number): string[] {
  let subagents: readonly AgentStreamSubagent[] = []
  const work = new ClaudeWork({
    publish: (_plan, shown) => {
      subagents = shown
    },
    startedAt,
  })
  return steps.map(([source, fed]) => {
    for (const row of fed) {
      if (source === "main") work.row(row)
      else work.child(AGENT, row)
    }
    return subagents.find(({ id }) => id === LAUNCH)?.state ?? "absent"
  })
}

describe("a Claude Code subagent's own transcript", () => {
  test.each<[string, readonly Step[], string[], number?]>([
    [
      "a subagent its own command wakes after its end runs again, then ends",
      [
        ["main", launch(1)],
        ["own", [answers(1.5, "tool_use"), answers(2, "end_turn")]],
        ["main", [notice(2.1, "completed", true)]],
        ["own", [says(5, "[SYSTEM NOTIFICATION - NOT USER INPUT] the command ended")]],
        ["own", [answers(6, "end_turn")]],
        ["main", [notice(6.1, "completed", false)]],
      ],
      ["running", "running", "completed", "running", "running", "completed"],
    ],
    [
      "a subagent that reads a message after its run ended runs again, then ends",
      [
        ["main", launch(1)],
        ["own", [says(1.2, "work"), answers(2, "end_turn")]],
        ["main", [notice(2.1, "completed", true)]],
        ["own", [says(3, "the message that came while it ran"), answers(3.5, "tool_use")]],
        ["main", [notice(4.1, "completed", false)]],
      ],
      ["running", "running", "completed", "running", "completed"],
    ],
    [
      "a subagent a person resumes from its transcript view runs again, then ends",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        ["own", [says(7, "please check once more")]],
        ["own", [answers(7.5, "tool_use"), result(7.8, "done"), answers(8, "end_turn")]],
        ["main", [notice(8.1, "completed", false)]],
      ],
      ["running", "completed", "running", "running", "completed"],
    ],
    [
      "a later notice that repeats the launch's tool use id and status ends the run its own row started",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true, 931)]],
        ["own", [says(5, "[SYSTEM NOTIFICATION - NOT USER INPUT] the command ended")]],
        ["main", [notice(6.1, "completed", true, 2100)]],
      ],
      ["running", "completed", "running", "completed"],
    ],
    [
      "a main record older than the subagent's own later row does not end it",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        ["own", [says(5, "more")]],
        ["main", [notice(4, "failed", false)]],
      ],
      ["running", "completed", "running", "running"],
    ],
    [
      "an own row older than the subagent's last end does not run it",
      [
        ["main", launch(1)],
        ["main", [notice(3, "completed", true)]],
        ["own", [says(1.2, "work"), answers(2, "tool_use")]],
      ],
      ["running", "completed", "completed"],
    ],
    [
      "a row that ends its run or closes an interrupted call does not run it",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        ["own", [answers(3, "end_turn")]],
        ["own", [says(3.5, "[Request interrupted by user for tool use]")]],
        [
          "own",
          [
            result(
              4,
              "[Tool call interrupted: the session ended before this call's result was recorded]",
            ),
          ],
        ],
      ],
      ["running", "completed", "completed", "completed", "completed"],
    ],
    [
      "a subagent TaskStop stops stays stopped while its own rows go on, until SendMessage resumes it",
      [
        ["main", launch(1)],
        ["own", [says(1.2, "work")]],
        ["main", taskStop(2)],
        ["own", [result(2.5, "Exit code 137"), answers(3, "tool_use")]],
        ["main", resume("toolu_resume", 4)],
        ["own", [says(4.5, "more"), answers(5, "end_turn")]],
        ["main", [notice(5.1, "completed", false)]],
      ],
      ["running", "running", "incomplete", "incomplete", "running", "running", "completed"],
    ],
    [
      "a subagent a person stops with all agents stays stopped while its own rows go on",
      [
        ["main", launch(1)],
        ["main", [stopAll(2)]],
        ["own", [result(2.5, "Exit code 137"), answers(3, "tool_use")]],
      ],
      ["running", "incomplete", "incomplete"],
    ],
    [
      "a subagent a killed notice ends stays stopped while its own rows go on",
      [
        ["main", launch(1)],
        ["main", [notice(2, "killed", true)]],
        ["own", [answers(3, "tool_use")]],
      ],
      ["running", "incomplete", "incomplete"],
    ],
    [
      "an own row from before the host started shows incomplete, and a later one running",
      [
        ["main", launch(1)],
        ["main", [notice(2, "completed", true)]],
        ["own", [says(5, "more")]],
        ["own", [says(11, "more")]],
      ],
      ["incomplete", "completed", "incomplete", "running"],
      Date.parse(at(10)),
    ],
    [
      "an own row with no time counts in the order read, as one from before the host started",
      [
        ["main", launch(1)],
        ["main", [notice(2, "completed", true)]],
        ["own", [says(undefined, "more")]],
      ],
      ["running", "completed", "incomplete"],
    ],
    [
      "an own row from before a stop of all agents, read after it, shows the stop and not a run",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        ["main", [stopAll(6)]],
        ["own", [says(5, "[SYSTEM NOTIFICATION - NOT USER INPUT] the command ended")]],
        ["own", [answers(7, "tool_use")]],
      ],
      ["running", "completed", "completed", "incomplete", "incomplete"],
    ],
    [
      "an own row after a stop of all agents that found the subagent ended runs it",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        ["main", [stopAll(6)]],
        ["own", [says(7, "please check once more")]],
      ],
      ["running", "completed", "completed", "running"],
    ],
    [
      "rows that Claude Code writes to close, skip or summarise do not run it",
      [
        ["main", launch(1)],
        ["main", [notice(2.1, "completed", true)]],
        [
          "own",
          [
            own("assistant", 3, {
              content: [{ text: "No response requested.", type: "text" }],
              model: "<synthetic>",
              role: "assistant",
              stop_reason: "stop_sequence",
            }),
          ],
        ],
        ["own", [says(3.5, "[Tool call skipped: the turn ended before this call ran.]")]],
        ["own", [result(3.6, "[Tool call not completed: an approval request expired.]")]],
        ["own", [result(3.7, "[Tool call result not in this copy: copied before the result.]")]],
        ["own", [result(3.8, "The user doesn't want to take this action right now. STOP.")]],
        ["own", [{ ...says(4, "This session is being continued."), isCompactSummary: true }]],
        ["own", [{ ...says(4.5, "Summary."), isVisibleInTranscriptOnly: true }]],
        ["own", [says(5, "please check once more")]],
      ],
      [
        "running",
        "completed",
        "completed",
        "completed",
        "completed",
        "completed",
        "completed",
        "completed",
        "completed",
        "running",
      ],
    ],
  ])("%s", (_case, steps, expected, startedAt = HOST_STARTED) => {
    expect(shownStates(steps, startedAt)).toEqual(expected)
  })

  test("the host follows a subagent's own transcript only while its row is listed", () => {
    const work = new ClaudeWork({ publish: () => undefined, startedAt: HOST_STARTED })
    for (const row of launch(1)) work.row(row)
    expect(work.followed()).toEqual([AGENT])
    const ended = notice(2, "completed", true)
    work.row(ended)
    const prompt = (content: unknown, time: number): Row => ({
      message: { content, role: "user" },
      timestamp: at(time),
      type: "user",
    })
    work.row({
      ...prompt(ended["content"], 3),
      origin: { kind: "task-notification" },
      promptSource: "system",
      turnOrigin: "task_notification",
    })
    expect(work.followed()).toEqual([AGENT])
    work.row(prompt("next", 4))
    expect(work.followed()).toEqual([])
  })

  test("a subagent its own command wakes, recorded from Claude Code 2.1.311, runs again until its second notice", () => {
    const read = (name: string): Row[] =>
      readFileSync(join(FIXTURES, name), "utf8")
        .trimEnd()
        .split("\n")
        .map((line) => JSON.parse(line) as Row)
    const main = read("work-2.1.311-child-woken.jsonl")
    const ownRows = read("work-2.1.311-child-woken/subagents/agent-af439b32268b713ea.jsonl")
    const time = (row: Row): number => Date.parse(String(row["timestamp"]))
    const changes: string[] = []
    const work = new ClaudeWork({
      publish: (_plan, subagents) => {
        const row = subagents[0]
        const shown = row === undefined ? "absent" : `${row.state}@${row.endedAt ?? "-"}`
        if (shown !== changes.at(-1)) changes.push(shown)
      },
      startedAt: Date.parse("2026-12-29T05:00:00Z"),
    })
    let next = 0
    for (const row of main) {
      while (
        next < ownRows.length &&
        row["timestamp"] !== undefined &&
        time(ownRows[next] as Row) <= time(row)
      ) {
        work.child("af439b32268b713ea", ownRows[next] as Row)
        next += 1
      }
      work.row(row)
    }
    const ended = (stamp: string): string => `completed@${Date.parse(`2026-12-29T05:29:${stamp}Z`)}`
    expect(changes).toEqual(["running@-", ended("11.092"), "running@-", ended("16.146"), "absent"])
  })
})
