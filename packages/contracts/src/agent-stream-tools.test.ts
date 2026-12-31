import { describe, expect, test } from "bun:test";
import {
  AGENT_STREAM_HISTORY_CURSOR_BYTES,
  AGENT_STREAM_TRUNCATION_SUFFIX,
  AGENT_STREAM_WORK_LIMITS,
} from "./agent-stream";
import {
  AGENT_STREAM_TOOL_KINDS,
  AGENT_STREAM_TOOL_LIMITS,
  AGENT_STREAM_TOOL_STATUSES,
  type AgentStreamDiffFile,
  capAgentStreamDiff,
  capAgentStreamList,
  capAgentStreamToolText,
  fitAgentStreamToolCallView,
  fitAgentStreamToolResultView,
  readAgentStreamToolCallView,
  readAgentStreamToolEnd,
  readAgentStreamToolKind,
  readAgentStreamToolResultView,
  readAgentStreamToolStatus,
  readAgentStreamToolTime,
} from "./agent-stream-tools";

const tooLong = "x".repeat(
  AGENT_STREAM_TOOL_LIMITS.lineChars + AGENT_STREAM_TRUNCATION_SUFFIX.length + 1
);

function readCall(value: unknown): unknown {
  return readAgentStreamToolCallView(value);
}

function readResult(value: unknown): unknown {
  return readAgentStreamToolResultView(value);
}

function file(path: string, texts: readonly string[]): AgentStreamDiffFile {
  return {
    hunks: [
      { lines: texts.map((text) => ({ kind: "added" as const, text })), newStart: 1, oldStart: 1 },
    ],
    path,
  };
}

describe("a tool call's kind and status", () => {
  test("are ACP's kinds and Legion's three, and ACP's statuses and incomplete", () => {
    expect([...AGENT_STREAM_TOOL_KINDS]).toEqual([
      "read",
      "edit",
      "search",
      "execute",
      "fetch",
      "other",
      "plan",
      "subagent",
      "question",
    ]);
    expect([...AGENT_STREAM_TOOL_STATUSES]).toEqual([
      "pending",
      "in_progress",
      "completed",
      "failed",
      "incomplete",
    ]);
  });

  test("read as nothing when the publisher sends a word this viewer does not know", () => {
    expect(readAgentStreamToolKind("execute")).toBe("execute");
    expect(readAgentStreamToolKind("think")).toBeUndefined();
    expect(readAgentStreamToolKind(7)).toBeUndefined();
    expect(readAgentStreamToolStatus("in_progress")).toBe("in_progress");
    expect(readAgentStreamToolStatus("cancelled")).toBeUndefined();
  });

  test("on a result is only an end: completed, failed or incomplete", () => {
    expect(readAgentStreamToolEnd("completed")).toBe("completed");
    expect(readAgentStreamToolEnd("failed")).toBe("failed");
    expect(readAgentStreamToolEnd("incomplete")).toBe("incomplete");
    expect(readAgentStreamToolEnd("in_progress")).toBeUndefined();
    expect(readAgentStreamToolEnd("pending")).toBeUndefined();
  });

  test("start and end times are finite numbers, and anything else reads as no time", () => {
    expect(readAgentStreamToolTime(1_800_000_000_000)).toBe(1_800_000_000_000);
    expect(readAgentStreamToolTime(Number.NaN)).toBeUndefined();
    expect(readAgentStreamToolTime(Number.POSITIVE_INFINITY)).toBeUndefined();
    expect(readAgentStreamToolTime("1800000000000")).toBeUndefined();
  });
});

describe("the half of a view the arguments give", () => {
  test("reads each kind's fields", () => {
    const views = [
      { command: "bun test", cwd: "/work", kind: "execute" },
      { kind: "read", limit: 40, line: 10, path: "src/a.ts" },
      { diff: { files: [file("src/a.ts", ["b"])] }, kind: "edit", path: "src/a.ts" },
      { kind: "search", path: "src", query: "TODO" },
      { kind: "fetch", url: "https://example.com" },
      { kind: "fetch", query: "bun test timeout" },
      {
        kind: "question",
        more: [{ choices: [], question: "Anything else?" }],
        question: { choices: ["Yes", "No"], multiple: false, question: "Ship it?" },
      },
      { kind: "subagent", omitted: 2, tasks: [{ agent: "scout", title: "Find the bug" }] },
      { kind: "plan", plan: { entries: [{ content: "Write it", status: "pending" }] } },
      { kind: "plan" },
    ];
    for (const view of views) expect(readCall(view)).toEqual(view);
  });

  test("is nothing without its kind's required field, or for a kind this viewer does not know", () => {
    for (const view of [
      { kind: "execute" },
      { command: tooLong, kind: "execute" },
      { kind: "read", path: "" },
      { kind: "edit" },
      { kind: "search", path: "src" },
      { kind: "fetch", url: 7 },
      { kind: "fetch" },
      { kind: "question", question: { question: "Ship it?" } },
      { kind: "subagent", tasks: [{}] },
      { kind: "other" },
      { kind: "think", text: "hm" },
      null,
      "execute",
    ]) {
      expect(readCall(view)).toBeUndefined();
    }
  });

  test("drops a broken optional field alone and keeps the rest", () => {
    expect(readCall({ command: "ls", cwd: tooLong, kind: "execute" })).toEqual({
      command: "ls",
      kind: "execute",
    });
    expect(readCall({ kind: "read", limit: 0, line: 1.5, path: "a" })).toEqual({
      kind: "read",
      path: "a",
    });
    expect(readCall({ diff: { files: "a" }, kind: "edit", path: "src/a.ts" })).toEqual({
      kind: "edit",
      path: "src/a.ts",
    });
    expect(
      readCall({
        kind: "question",
        more: [{ choices: [], question: "One" }, "two"],
        omitted: -1,
        question: { choices: ["A"], question: "Pick" },
      })
    ).toEqual({ kind: "question", question: { choices: ["A"], question: "Pick" } });
    expect(readCall({ kind: "plan", plan: { entries: "x" } })).toEqual({
      kind: "plan",
    });
    expect(
      readCall({
        kind: "subagent",
        tasks: [
          { agent: 7, title: "Find the bug" },
          { agent: "scout", title: "Read" },
        ],
      })
    ).toEqual({
      kind: "subagent",
      tasks: [{ title: "Find the bug" }, { agent: "scout", title: "Read" }],
    });
    expect(
      readCall({
        kind: "question",
        more: [{ choices: [], multiple: "yes", omitted: 0, question: "One" }],
        question: { choices: ["A"], multiple: 1, question: "Pick" },
      })
    ).toEqual({
      kind: "question",
      more: [{ choices: [], question: "One" }],
      question: { choices: ["A"], question: "Pick" },
    });
    expect(readCall({ kind: "fetch", query: "bun", url: 7 })).toEqual({
      kind: "fetch",
      query: "bun",
    });
  });

  test("keeps only the fields the contract names, at every depth", () => {
    expect(
      readCall({
        command: "ls",
        extra: "x",
        kind: "execute",
      })
    ).toEqual({ command: "ls", kind: "execute" });
    expect(
      readCall({
        diff: {
          files: [
            {
              hunks: [
                {
                  lines: [{ kind: "added", note: "x", text: "b" }],
                  newStart: 1,
                  oldStart: 1,
                  size: 9,
                },
              ],
              mode: "100644",
              path: "a.ts",
            },
          ],
          stats: {},
        },
        kind: "edit",
        path: "a.ts",
      })
    ).toEqual({ diff: { files: [file("a.ts", ["b"])] }, kind: "edit", path: "a.ts" });
    expect(
      readCall({
        kind: "subagent",
        tasks: [{ id: "t1", title: "Find" }],
      })
    ).toEqual({ kind: "subagent", tasks: [{ title: "Find" }] });
    expect(
      readCall({
        kind: "plan",
        plan: { entries: [{ content: "Write", owner: "x", status: "pending" }], source: "y" },
      })
    ).toEqual({ kind: "plan", plan: { entries: [{ content: "Write", status: "pending" }] } });
  });

  test("holds a capped text with its suffix, and refuses one longer than the cap", () => {
    const capped = capAgentStreamToolText(`${tooLong}tail`);
    expect(capped.endsWith(AGENT_STREAM_TRUNCATION_SUFFIX)).toBe(true);
    expect(readCall({ command: capped, kind: "execute" })).toEqual({
      command: capped,
      kind: "execute",
    });
    expect(readCall({ command: `${capped}x`, kind: "execute" })).toBeUndefined();
  });

  test("keeps at most the listed choices, questions and tasks", () => {
    const choices = Array.from(
      { length: AGENT_STREAM_TOOL_LIMITS.questionChoices + 1 },
      (_, index) => String(index)
    );
    expect(readCall({ kind: "question", question: { choices, question: "Pick" } })).toBeUndefined();
    const more = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.questions }, () => ({
      choices: [],
      question: "More",
    }));
    expect(
      readCall({
        kind: "question",
        more,
        question: { choices: [], question: "First" },
      })
    ).toEqual({ kind: "question", question: { choices: [], question: "First" } });
    const tasks = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.tasks + 1 }, () => ({
      title: "t",
    }));
    expect(readCall({ kind: "subagent", tasks })).toBeUndefined();
  });
});

describe("the half of a view only the result gives", () => {
  test("reads an exit code, applied hunks, a to-do list with its changes, and started children", () => {
    const views = [
      { exitCode: 2, kind: "execute" },
      { exitCode: -1, kind: "execute" },
      { kind: "execute" },
      { diff: { files: [file("a.ts", ["x"])], omitted: 3 }, kind: "edit" },
      {
        changes: [
          { content: "Write it", from: "pending", to: "completed" },
          { content: "Ship it", to: "pending" },
          { content: "Drop it", from: "in_progress" },
        ],
        changesOmitted: 4,
        kind: "plan",
        plan: { entries: [{ content: "Write it", status: "completed" }], omitted: 1 },
      },
      {
        children: [
          {
            agent: "scout",
            id: "child-1",
            seq: 7,
            state: "running",
            title: "Find the bug",
            transcriptCursor: "child.1",
          },
          { id: "child-2", seq: 8, state: "completed", title: "Fix it" },
        ],
        kind: "subagent",
        omitted: 1,
      },
    ];
    for (const view of views) expect(readResult(view)).toEqual(view);
  });

  test("is nothing without its kind's required field, or for a kind with no result half", () => {
    for (const view of [
      { kind: "edit" },
      { kind: "plan" },
      { kind: "subagent" },
      { children: [{ id: "c", seq: 3, title: "t" }], kind: "subagent" },
      { children: [{ id: "c", state: "running", title: "t" }], kind: "subagent" },
      { kind: "read", path: "a" },
      { kind: "question" },
    ]) {
      expect(readResult(view)).toBeUndefined();
    }
  });

  test("drops a broken optional field alone and keeps the rest", () => {
    expect(readResult({ exitCode: 1.5, kind: "execute" })).toEqual({
      kind: "execute",
    });
    const plan = { entries: [{ content: "Write it", status: "completed" as const }] };
    expect(
      readResult({
        changes: [{ content: "Write it", from: "completed", to: "completed" }],
        changesOmitted: 0,
        kind: "plan",
        plan,
      })
    ).toEqual({ kind: "plan", plan });
    const cursor = "é".repeat(AGENT_STREAM_HISTORY_CURSOR_BYTES / 2 + 1);
    expect(
      readResult({
        children: [{ id: "c", seq: 3, state: "running", title: "t", transcriptCursor: cursor }],
        kind: "subagent",
      })
    ).toEqual({ children: [{ id: "c", seq: 3, state: "running", title: "t" }], kind: "subagent" });
    expect(
      readResult({
        children: [{ id: "c", seq: 3, state: "running", title: "t", transcriptCursor: "" }],
        kind: "subagent",
      })
    ).toEqual({ children: [{ id: "c", seq: 3, state: "running", title: "t" }], kind: "subagent" });
    expect(
      readResult({
        children: [{ agent: 7, id: "c", seq: 3, state: "running", title: "t" }],
        kind: "subagent",
      })
    ).toEqual({ children: [{ id: "c", seq: 3, state: "running", title: "t" }], kind: "subagent" });
  });

  test("keeps only the fields the contract names, at every depth", () => {
    expect(readResult({ exitCode: 2, kind: "execute", signal: "SIGTERM" })).toEqual({
      exitCode: 2,
      kind: "execute",
    });
    expect(
      readResult({
        changes: [{ content: "Write it", from: "pending", note: "x", to: "completed" }],
        kind: "plan",
        plan: { entries: [{ content: "Write it", status: "completed" }] },
        source: "todo",
      })
    ).toEqual({
      changes: [{ content: "Write it", from: "pending", to: "completed" }],
      kind: "plan",
      plan: { entries: [{ content: "Write it", status: "completed" }] },
    });
    expect(
      readResult({
        children: [{ id: "c", pid: 4, seq: 3, state: "running", title: "t" }],
        kind: "subagent",
      })
    ).toEqual({ children: [{ id: "c", seq: 3, state: "running", title: "t" }], kind: "subagent" });
  });

  test("keeps at most the listed children, plan entries and changes", () => {
    const children = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.tasks + 1 }, (_, index) => ({
      id: `c${index}`,
      state: "running",
      title: "t",
    }));
    expect(readResult({ children, kind: "subagent" })).toBeUndefined();
    const entries = Array.from({ length: AGENT_STREAM_WORK_LIMITS.planEntries + 1 }, () => ({
      content: "c",
      status: "pending",
    }));
    expect(readResult({ kind: "plan", plan: { entries } })).toBeUndefined();
    const plan = { entries: [{ content: "c", status: "pending" as const }] };
    const changes = Array.from(
      { length: AGENT_STREAM_WORK_LIMITS.planEntries + 1 },
      (_, index) => ({
        content: `c${index}`,
        to: "pending",
      })
    );
    expect(readResult({ changes, changesOmitted: 2, kind: "plan", plan })).toEqual({
      kind: "plan",
      plan,
    });
    expect(
      readResult({ changes: changes.slice(1), changesOmitted: 2, kind: "plan", plan })
    ).toEqual({ changes: changes.slice(1), changesOmitted: 2, kind: "plan", plan });
  });
});

describe("a diff", () => {
  test("cut to its line cap keeps the first lines and counts the rest", () => {
    const texts = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.diffLines + 5 }, (_, index) =>
      String(index)
    );
    const diff = capAgentStreamDiff([
      file("a.ts", texts.slice(0, 10)),
      file("b.ts", texts.slice(10)),
    ]);
    const kept = diff?.files.flatMap((each) => each.hunks.flatMap((hunk) => hunk.lines)) ?? [];
    expect(kept).toHaveLength(AGENT_STREAM_TOOL_LIMITS.diffLines);
    expect(kept.at(-1)?.text).toBe(String(AGENT_STREAM_TOOL_LIMITS.diffLines - 1));
    expect(diff?.omitted).toBe(5);
    const view: unknown = { diff, kind: "edit" };
    expect(readResult(view)).toEqual(view);
  });

  test("cut to its character cap ends at a whole line and counts the lines it left out", () => {
    const line = "y".repeat(1_000);
    const count = AGENT_STREAM_TOOL_LIMITS.diffChars / line.length + 2;
    const diff = capAgentStreamDiff([
      file(
        "a.ts",
        Array.from({ length: count }, () => line)
      ),
    ]);
    const kept = diff?.files[0]?.hunks[0]?.lines ?? [];
    expect(kept).toHaveLength(AGENT_STREAM_TOOL_LIMITS.diffChars / line.length);
    expect(diff?.omitted).toBe(2);
  });

  test("past either cap is refused whole by the reader", () => {
    const texts = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.diffLines + 1 }, (_, index) =>
      String(index)
    );
    expect(readResult({ diff: { files: [file("a.ts", texts)] }, kind: "edit" })).toBeUndefined();
    const half = texts.slice(0, AGENT_STREAM_TOOL_LIMITS.diffLines / 2 + 1);
    expect(
      readResult({ diff: { files: [file("a.ts", half), file("b.ts", half)] }, kind: "edit" })
    ).toBeUndefined();
    const wide = "z".repeat(AGENT_STREAM_TOOL_LIMITS.lineChars);
    const many = Array.from(
      { length: AGENT_STREAM_TOOL_LIMITS.diffChars / AGENT_STREAM_TOOL_LIMITS.lineChars + 1 },
      () => wide
    );
    expect(readResult({ diff: { files: [file("a.ts", many)] }, kind: "edit" })).toBeUndefined();
  });

  test("with a line longer than a line's cap is refused whole by the reader", () => {
    const capped = capAgentStreamToolText("w".repeat(AGENT_STREAM_TOOL_LIMITS.lineChars + 9));
    const view = { diff: { files: [file("a.ts", [capped])] }, kind: "edit" };
    expect(readResult(view)).toEqual(view);
    expect(
      readResult({ diff: { files: [file("a.ts", [`${capped}w`])] }, kind: "edit" })
    ).toBeUndefined();
  });

  test("with no line left is nothing", () => {
    expect(capAgentStreamDiff([])).toBeUndefined();
    expect(capAgentStreamDiff([{ hunks: [], path: "a.ts" }])).toBeUndefined();
  });
});

test("a capped list keeps the first items and counts the rest, and counts nothing it kept whole", () => {
  expect(capAgentStreamList([1, 2, 3], 2)).toEqual({ items: [1, 2], omitted: 1 });
  expect(capAgentStreamList([1, 2], 2)).toEqual({ items: [1, 2] });
});

describe("a view's byte budget", () => {
  const { lineChars, questionChoices, tasks, viewBytes } = AGENT_STREAM_TOOL_LIMITS;
  const encoder = new TextEncoder();
  const bytesOf = (value: unknown) => encoder.encode(JSON.stringify(value)).length;
  const sent = (value: unknown): unknown => JSON.parse(JSON.stringify(value));
  const wide = (mark: string, units: number) => `${mark}${"界".repeat(units)}`;
  const choices = Array.from({ length: questionChoices }, (_, index) => wide(`c${index}`, 300));
  const asked = (index: number) => ({ choices, question: wide(`q${index}`, 300) });
  const entries = (count: number, mark: string) =>
    Array.from({ length: count }, (_, index) => ({
      content: wide(`${mark}${index}`, 150),
      status: "pending" as const,
    }));
  const changed = (count: number, mark: string) =>
    Array.from({ length: count }, (_, index) => ({
      content: wide(`${mark}${index}`, 150),
      to: "completed" as const,
    }));
  const changedFile = (mark: string, count: number) => ({
    hunks: [
      {
        lines: Array.from({ length: count }, (_, index) => ({
          kind: "added" as const,
          text: wide(`${mark}${index}`, 30),
        })),
        newStart: 1,
        oldStart: 1,
      },
    ],
    path: wide(mark, 100),
  });

  test("holds a command at its largest, which always fits", () => {
    const longest = "\u0001".repeat(lineChars + AGENT_STREAM_TRUNCATION_SUFFIX.length);
    const view = { command: longest, cwd: longest, kind: "execute" as const };
    expect(bytesOf(view)).toBeGreaterThan(viewBytes / 2);
    expect(bytesOf(view)).toBeLessThanOrEqual(viewBytes);
    expect(fitAgentStreamToolCallView(view)).toEqual(view);
    expect(readAgentStreamToolCallView(view)).toEqual(view);
  });

  test("leaves a view that fits exactly as it is", () => {
    const view = { kind: "question" as const, question: { choices: ["界"], question: "Which?" } };
    expect(fitAgentStreamToolCallView(view)).toEqual(view);
    expect(fitAgentStreamToolResultView({ exitCode: 2, kind: "execute" as const })).toEqual({
      exitCode: 2,
      kind: "execute",
    });
  });

  test("cuts a question's choices, then its later questions, in reading order", () => {
    const view = {
      kind: "question",
      more: [asked(1), asked(2), asked(3)],
      omitted: 2,
      question: asked(0),
    };
    expect(bytesOf(view)).toBeGreaterThan(viewBytes);
    expect(readAgentStreamToolCallView(view)).toBeUndefined();
    const fitted = fitAgentStreamToolCallView(view);
    const cut = fitted?.kind === "question" ? fitted : undefined;
    const kept = cut?.question.choices ?? [];
    expect(kept.length).toBeGreaterThan(0);
    expect(kept.length).toBeLessThan(questionChoices);
    expect(kept).toEqual(choices.slice(0, kept.length));
    expect(cut?.question.question).toBe(view.question.question);
    expect(cut?.question.omitted).toBe(questionChoices - kept.length);
    expect(cut?.more).toBeUndefined();
    expect(cut?.omitted).toBe(5);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolCallView(sent(cut))).toEqual(cut);
  });

  test("keeps a later question whose choices do not all fit", () => {
    const few = { choices: choices.slice(0, 2), question: wide("q0", 300) };
    const view = { kind: "question", more: [asked(1), asked(2)], question: few };
    const fitted = fitAgentStreamToolCallView(view);
    const cut = fitted?.kind === "question" ? fitted : undefined;
    expect(cut?.question.choices).toEqual(few.choices);
    expect(cut?.question.omitted).toBeUndefined();
    expect(cut?.more).toHaveLength(1);
    expect(cut?.more?.[0]?.question).toBe(asked(1).question);
    expect(cut?.more?.[0]?.omitted).toBe(questionChoices - (cut?.more?.[0]?.choices.length ?? 0));
    expect(cut?.omitted).toBe(1);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolCallView(sent(cut))).toEqual(cut);
  });

  test("cuts a subagent call's tasks and a subagent result's children", () => {
    const call = {
      kind: "subagent",
      tasks: Array.from({ length: tasks }, (_, index) => ({
        agent: "scout",
        title: wide(`t${index}`, 300),
      })),
    };
    const fittedCall = fitAgentStreamToolCallView(call);
    const cutCall = fittedCall?.kind === "subagent" ? fittedCall : undefined;
    const keptTasks = cutCall?.tasks ?? [];
    expect(keptTasks.length).toBeGreaterThan(0);
    expect(keptTasks).toEqual(call.tasks.slice(0, keptTasks.length));
    expect(cutCall?.omitted).toBe(tasks - keptTasks.length);
    expect(bytesOf(cutCall)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolCallView(sent(cutCall))).toEqual(cutCall);

    const result = {
      children: Array.from({ length: tasks }, (_, index) => ({
        agent: "scout",
        id: `child-${index}`,
        seq: 1 + index,
        state: "running" as const,
        title: wide(`t${index}`, 300),
      })),
      kind: "subagent",
      omitted: 3,
    };
    expect(readAgentStreamToolResultView(result)).toBeUndefined();
    const fitted = fitAgentStreamToolResultView(result);
    const cut = fitted?.kind === "subagent" ? fitted : undefined;
    const kept = cut?.children ?? [];
    expect(kept).toEqual(result.children.slice(0, kept.length));
    expect(cut?.omitted).toBe(3 + tasks - kept.length);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolResultView(sent(cut))).toEqual(cut);
  });

  test("cuts a plan result's entries first, then its changes", () => {
    const many = { changes: changed(20, "c"), kind: "plan", plan: { entries: entries(100, "e") } };
    const fittedMany = fitAgentStreamToolResultView(many);
    const cutMany = fittedMany?.kind === "plan" ? fittedMany : undefined;
    const keptEntries = cutMany?.plan.entries ?? [];
    expect(keptEntries.length).toBeGreaterThan(0);
    expect(keptEntries).toEqual(many.plan.entries.slice(0, keptEntries.length));
    expect(cutMany?.plan.omitted).toBe(100 - keptEntries.length);
    expect(cutMany?.changes).toEqual([]);
    expect(cutMany?.changesOmitted).toBe(20);
    expect(bytesOf(cutMany)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolResultView(sent(cutMany))).toEqual(cutMany);

    const few = { changes: changed(100, "c"), kind: "plan", plan: { entries: entries(10, "e") } };
    const fittedFew = fitAgentStreamToolResultView(few);
    const cutFew = fittedFew?.kind === "plan" ? fittedFew : undefined;
    expect(cutFew?.plan.entries).toEqual(few.plan.entries);
    expect(cutFew?.plan.omitted).toBeUndefined();
    const keptChanges = cutFew?.changes ?? [];
    expect(keptChanges.length).toBeGreaterThan(0);
    expect(keptChanges).toEqual(few.changes.slice(0, keptChanges.length));
    expect(cutFew?.changesOmitted).toBe(100 - keptChanges.length);
    expect(bytesOf(cutFew)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolResultView(sent(cutFew))).toEqual(cutFew);
  });

  test("cuts a plan call's entries", () => {
    const view = { kind: "plan", plan: { entries: entries(100, "e"), omitted: 7 } };
    const fitted = fitAgentStreamToolCallView(view);
    const cut = fitted?.kind === "plan" ? fitted : undefined;
    const kept = cut?.plan?.entries ?? [];
    expect(kept.length).toBeGreaterThan(0);
    expect(kept).toEqual(view.plan.entries.slice(0, kept.length));
    expect(cut?.plan?.omitted).toBe(7 + 100 - kept.length);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolCallView(sent(cut))).toEqual(cut);
  });

  test("cuts an edit's diff lines and leaves out a file with no line left", () => {
    const files = ["a", "b", "c", "d"].map((mark) => changedFile(mark, 100));
    const result = { diff: { files }, kind: "edit" };
    expect(readAgentStreamToolResultView(result)).toBeUndefined();
    const fitted = fitAgentStreamToolResultView(result);
    const cut = fitted?.kind === "edit" ? fitted : undefined;
    const kept = cut?.diff.files ?? [];
    expect(kept.length).toBeGreaterThan(1);
    expect(kept.length).toBeLessThan(files.length);
    expect(kept.map((file) => file.path)).toEqual(
      files.slice(0, kept.length).map((file) => file.path)
    );
    const keptLines = kept.flatMap((file) => file.hunks.flatMap((hunk) => hunk.lines));
    const last = kept.at(-1)?.hunks[0]?.lines ?? [];
    expect(last).toEqual(files[kept.length - 1]?.hunks[0]?.lines.slice(0, last.length) ?? []);
    expect(cut?.diff.omitted).toBe(400 - keptLines.length);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolResultView(sent(cut))).toEqual(cut);

    const call = { diff: { files }, kind: "edit", path: wide("a", 100) };
    const fittedCall = fitAgentStreamToolCallView(call);
    const cutCall = fittedCall?.kind === "edit" ? fittedCall : undefined;
    expect(cutCall?.path).toBe(call.path);
    expect(cutCall?.diff?.omitted).toBeGreaterThan(0);
    expect(bytesOf(cutCall)).toBeLessThanOrEqual(viewBytes);
    expect(readAgentStreamToolCallView(sent(cutCall))).toEqual(cutCall);
  });

  test("counts the escaping of a control character, not the characters", () => {
    const control = `${"\u0001".repeat(400)}界`;
    const view = {
      kind: "subagent",
      tasks: Array.from({ length: tasks }, () => ({ title: control })),
    };
    const written = view.tasks.reduce((sum, task) => sum + task.title.length, 0);
    expect(written).toBeLessThan(viewBytes);
    expect(bytesOf(view)).toBeGreaterThan(viewBytes);
    const fitted = fitAgentStreamToolCallView(view);
    const cut = fitted?.kind === "subagent" ? fitted : undefined;
    expect(cut?.omitted).toBeGreaterThan(0);
    expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
  });

  test("keeps the last item that fits, to the byte", () => {
    for (let width = 600; width < 660; width += 1) {
      const all = Array.from({ length: tasks }, (_, index) => ({
        title: `${index}${"x".repeat(width)}`,
      }));
      const fitted = fitAgentStreamToolCallView({ kind: "subagent", tasks: all });
      const cut = fitted?.kind === "subagent" ? fitted : undefined;
      const kept = cut?.tasks.length ?? 0;
      expect(bytesOf(cut)).toBeLessThanOrEqual(viewBytes);
      const left = tasks - kept - 1;
      const wider = {
        kind: "subagent",
        tasks: all.slice(0, kept + 1),
        ...(left > 0 && { omitted: left }),
      };
      expect({ over: bytesOf(wider) > viewBytes, width }).toEqual({ over: true, width });
    }
  });

  test("keeps an item that makes the count of what is left shorter", () => {
    const task = (width: number, index: number) => ({
      title: `${index}${"x".repeat(width - 1)}`,
    });
    const all = [
      ...Array.from({ length: 54 }, (_, index) => task(579, index)),
      task(701, 54),
      ...Array.from({ length: 9 }, (_, index) => task(1_900, 55 + index)),
    ];
    const fitted = fitAgentStreamToolCallView({ kind: "subagent", tasks: all });
    const cut = fitted?.kind === "subagent" ? fitted : undefined;
    expect(bytesOf({ kind: "subagent", omitted: 9, tasks: all.slice(0, 55) })).toBe(viewBytes);
    expect({ bytes: bytesOf(cut), kept: cut?.tasks.length, omitted: cut?.omitted }).toEqual({
      bytes: viewBytes,
      kept: 55,
      omitted: 9,
    });
  });

  test("is nothing for a view the reader refuses", () => {
    expect(fitAgentStreamToolCallView({ command: "", kind: "execute" })).toBeUndefined();
    expect(fitAgentStreamToolResultView({ kind: "edit" })).toBeUndefined();
  });
});
