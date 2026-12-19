import { describe, expect, test } from "bun:test";
import type { AgentStreamSubagent } from "@legion/contracts";

import { runningLeftOut } from "./plan-subagents";

const subagent = (id: string, state: AgentStreamSubagent["state"]): AgentStreamSubagent => ({
  id,
  state,
  title: `Task ${id}`,
  toolCallId: "toolu_task",
});

describe("the running subagents a frame left out", () => {
  // 65 children ran at once, so the session left out the first while it ran; then the last
  // ended. The frame holds 63 running children and one ended one.
  const kept = [
    ...Array.from({ length: 63 }, (_, index) => subagent(`Kid${index + 1}`, "running")),
    subagent("Kid64", "completed"),
  ];

  test("are the count the frame sends, though the frame holds an ended child", () => {
    expect(runningLeftOut(kept, 1, 1)).toBe(1);
    expect(runningLeftOut(kept, 3, 0)).toBe(0);
    expect(runningLeftOut(kept.slice(0, 63), 2, 0)).toBe(0);
  });

  test("from a publisher that sends no such count, are every child left out while the frame holds only running ones, else none", () => {
    expect(runningLeftOut(kept.slice(0, 63), 2)).toBe(2);
    expect(runningLeftOut(kept, 2)).toBe(0);
    expect(runningLeftOut(kept, undefined)).toBe(0);
  });
});
