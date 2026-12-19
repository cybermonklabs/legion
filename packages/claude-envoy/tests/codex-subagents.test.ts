import { expect, test } from "bun:test"
import { AGENT_STREAM_TOOL_LIMITS } from "@legion/contracts"
import { CodexSubagents } from "../src/codex/codex-subagents"
import { transcriptReader } from "../src/codex/codex-transcript"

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

test("a subagent forgotten past the cap is made again by no later record of its start, and is counted once", () => {
  const since = 1_000
  const subagents = new CodexSubagents(since)
  const count = AGENT_STREAM_TOOL_LIMITS.subagents + 1
  for (let index = 0; index < count; index += 1) {
    subagents.item(started(`thread-${index}`, since + index))
  }
  const first = subagents.list(() => undefined)
  const kept = first.list.map(({ id }) => id)
  expect(kept).toHaveLength(AGENT_STREAM_TOOL_LIMITS.subagents)
  expect(kept).not.toContain("thread-0")
  expect(first.omitted).toBe(1)

  expect(subagents.item(started("thread-0", since + count))).toBe(false)
  const later = subagents.list(() => undefined)
  expect(later.list.map(({ id }) => id)).toEqual(kept)
  expect(later.omitted).toBe(1)
})

// Codex reads a turn stopped for any reason but an interrupt or its budget as its agent erring
// (core/src/agent/status.rs:13-19 at rust-v0.171.0; the reasons, protocol/src/protocol.rs:
// 4713-4720), and writes the reason in the turn's `turn_aborted` (:4688-4698).
const abortReasons = [
  ["interrupted", "incomplete", undefined],
  ["budget_limited", "incomplete", undefined],
  ["replaced", "failed", "replaced"],
  ["review_ended", "failed", "review_ended"],
] as const
test.each(abortReasons)(
  "reads a subagent whose turn Codex stopped as %s as %s",
  (reason, state, outcome) => {
    const subagents = new CodexSubagents(1_000)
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
    const [child] = subagents.list(() => undefined).list
    expect(child?.state).toBe(state)
    expect(child?.outcome).toBe(outcome)
  },
)
