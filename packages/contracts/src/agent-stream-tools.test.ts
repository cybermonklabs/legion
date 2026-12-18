import { describe, expect, test } from "bun:test";

import {
  AGENT_STREAM_TOOL_LIMITS,
  parseAgentStreamControlMessage,
  readAgentStreamPlan,
  readAgentStreamSubagents,
  readAgentStreamToolCallView,
  readAgentStreamToolResultView,
} from "./agent-stream-tools";

describe("a replay or watch request", () => {
  test("keeps the state frames it names that this build knows, each once, and only on a replay", () => {
    expect(
      parseAgentStreamControlMessage({
        frames: ["subagents", "later", "plan", "plan"],
        type: "replay",
        v: 1,
      })
    ).toEqual({ frames: ["subagents", "plan"], type: "replay", v: 1 });
    expect(parseAgentStreamControlMessage({ frames: ["later"], type: "replay", v: 1 })).toEqual({
      type: "replay",
      v: 1,
    });
    expect(parseAgentStreamControlMessage({ frames: ["plan"], type: "watch", v: 1 })).toEqual({
      type: "watch",
      v: 1,
    });
  });

  test("refuses another type or version", () => {
    expect(parseAgentStreamControlMessage({ type: "history", v: 1 })).toBeNull();
    expect(parseAgentStreamControlMessage({ type: "replay", v: 2 })).toBeNull();
    expect(parseAgentStreamControlMessage(["replay"])).toBeNull();
  });
});

describe("a call's views", () => {
  test("a view of a known kind with a field of the wrong type is no view", () => {
    expect(readAgentStreamToolCallView({ command: "ls", kind: "execute" })).toEqual({
      command: "ls",
      kind: "execute",
    });
    expect(readAgentStreamToolCallView({ command: 7, kind: "execute" })).toBeUndefined();
    expect(readAgentStreamToolCallView({ kind: "read", line: 0, path: "a.txt" })).toBeUndefined();
    expect(readAgentStreamToolCallView({ kind: "teleport" })).toBeUndefined();
    expect(readAgentStreamToolResultView({ exitCode: 1.5, kind: "execute" })).toBeUndefined();
  });

  test("a diff past its line or character bound is no view", () => {
    const lines = (count: number, text = "x") =>
      Array.from({ length: count }, () => ({ kind: "added", text }));
    const diff = (hunkLines: unknown[]) => ({
      diff: { files: [{ hunks: [{ lines: hunkLines, newStart: 1, oldStart: 0 }], path: "a.ts" }] },
      kind: "edit",
    });
    expect(
      readAgentStreamToolResultView(diff(lines(AGENT_STREAM_TOOL_LIMITS.diffLines)))
    ).toBeDefined();
    expect(
      readAgentStreamToolResultView(diff(lines(AGENT_STREAM_TOOL_LIMITS.diffLines + 1)))
    ).toBeUndefined();
    const wide = "y".repeat(AGENT_STREAM_TOOL_LIMITS.diffChars / 2);
    expect(readAgentStreamToolResultView(diff(lines(2, wide)))).toBeDefined();
    expect(readAgentStreamToolResultView(diff(lines(3, wide)))).toBeUndefined();
  });
});

describe("a plan and the subagents", () => {
  test("a plan entry takes Oh My Pi's blocked and abandoned beside ACP's statuses, and no other", () => {
    for (const status of ["pending", "in_progress", "completed", "blocked", "abandoned"]) {
      expect(readAgentStreamPlan({ entries: [{ content: "c", status }] })).toBeDefined();
    }
    expect(readAgentStreamPlan({ entries: [{ content: "c", status: "deleted" }] })).toBeUndefined();
    expect(
      readAgentStreamPlan({
        entries: Array.from({ length: AGENT_STREAM_TOOL_LIMITS.planEntries + 1 }, () => ({
          content: "c",
          status: "pending",
        })),
      })
    ).toBeUndefined();
  });

  test("a subagent needs its id, its starting call, its task and its state", () => {
    const child = {
      id: "a03c15fd2674e562b",
      state: "running" as const,
      title: "Print the date",
      toolCallId: "toolu_1",
    };
    expect(readAgentStreamSubagents([child])).toEqual([child]);
    expect(readAgentStreamSubagents([{ ...child, toolCallId: undefined }])).toBeUndefined();
    expect(readAgentStreamSubagents([{ ...child, state: "sleeping" }])).toBeUndefined();
    expect(
      readAgentStreamSubagents([
        {
          ...child,
          recentCalls: [
            { toolName: "Bash" },
            { toolName: "Bash" },
            { toolName: "Read" },
            { toolName: "Read" },
          ],
        },
      ])
    ).toBeUndefined();
  });
});
