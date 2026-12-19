import { expect, test } from "bun:test"
import { AGENT_STREAM_TOOL_LIMITS } from "@legion/contracts"
import { CodexSubagents } from "../src/codex/codex-subagents"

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
