import { describe, expect, test } from "bun:test";

import {
  AGENT_STREAM_TOOL_LIMITS,
  type AgentStreamDiffLine,
  type AgentStreamPlan,
  type AgentStreamSubagentState,
  agentStreamChildrenView,
  agentStreamFirstLine,
  agentStreamPlanDone,
  agentStreamPlanUpdate,
  agentStreamQuestion,
  agentStreamQuestionView,
  agentStreamSubagentEnded,
  agentStreamSubagentPinned,
  agentStreamSubagentToEvict,
  capAgentStreamDiff,
  capAgentStreamLine,
  capAgentStreamPlan,
  capAgentStreamSubagents,
  parseAgentStreamControlMessage,
  readAgentStreamImagePiece,
  readAgentStreamOmitted,
  readAgentStreamPlan,
  readAgentStreamRunningOmitted,
  readAgentStreamSubagentIds,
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

  test("only an explicit approval capability opens the response path", () => {
    const watch = { type: "watch", v: 1 } as const;
    expect(parseAgentStreamControlMessage({ ...watch, approvals: "true" })).toEqual(watch);
    expect(parseAgentStreamControlMessage({ ...watch, approvals: true })?.approvals).toBe(true);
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

  test("a question view carries the form's later questions and what each list left out", () => {
    const question = (words: string) => ({ choices: ["yes", "no"], question: words });
    const asked = {
      kind: "question",
      more: [question("Second?"), question("Third?")],
      omitted: 2,
      question: { ...question("First?"), omitted: 3 },
    };
    expect<unknown>(readAgentStreamToolCallView(asked)).toEqual(asked);
    const tooMany = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.questions }, (_, index) =>
      question(`Q${index}`)
    );
    expect(readAgentStreamToolCallView({ ...asked, more: tooMany })).toBeUndefined();
    expect(readAgentStreamToolCallView({ ...asked, omitted: -1 })).toBeUndefined();
    expect(
      readAgentStreamToolCallView({ ...asked, question: { ...question("First?"), omitted: 0.5 } })
    ).toBeUndefined();
    expect(
      readAgentStreamToolResultView({ children: ["a"], kind: "subagent", omitted: 7 })
    ).toEqual({ children: ["a"], kind: "subagent", omitted: 7 });
    expect(
      readAgentStreamToolResultView({ children: ["a"], kind: "subagent", omitted: "7" })
    ).toBeUndefined();
    expect(readAgentStreamOmitted(4)).toBe(4);
    expect(readAgentStreamOmitted(-4)).toBeUndefined();
    expect(readAgentStreamOmitted("4")).toBeUndefined();
  });

  test("the views every publisher builds keep within the caps the readers check, and count what they left out", () => {
    const { entryChars, lineChars, questionChoices, questions, subagentTasks } =
      AGENT_STREAM_TOOL_LIMITS;
    const long = "x".repeat(entryChars + 10);
    const asked = (index: number) =>
      agentStreamQuestion({
        choices: Array.from({ length: questionChoices + 2 }, () => long),
        multiple: index === 0 ? true : undefined,
        question: `${long}${index}`,
      });
    const form = agentStreamQuestionView(
      Array.from({ length: questions + 3 }, (_, index) => asked(index))
    );
    expect(readAgentStreamToolCallView(form)).toEqual(form);
    expect(form?.question).toMatchObject({ multiple: true, omitted: 2 });
    expect(form?.more).toHaveLength(questions - 1);
    expect(form?.omitted).toBe(3);
    expect(form?.more?.[0]).not.toHaveProperty("multiple");
    expect(agentStreamQuestionView([])).toBeUndefined();
    expect(agentStreamQuestionView([asked(1)])).not.toHaveProperty("omitted");

    const children = agentStreamChildrenView(
      Array.from({ length: subagentTasks + 4 }, (_, index) => `${long}${index}`)
    );
    expect(readAgentStreamToolResultView(children)).toEqual(children);
    expect(children.omitted).toBe(4);
    expect(capAgentStreamLine("y".repeat(lineChars + 1))).not.toBe("y".repeat(lineChars + 1));
    expect(agentStreamFirstLine("\n  Print the date  \nthen stop")).toBe("Print the date");
    expect(agentStreamFirstLine("  \n ")).toBe("");
  });
});

describe("a capped plan", () => {
  test("cuts each text of each entry and leaves out the entries past the cap, counted", () => {
    const long = "z".repeat(AGENT_STREAM_TOOL_LIMITS.planEntryChars + 1);
    const entry = {
      activeForm: long,
      blocker: long,
      content: long,
      id: long,
      phase: long,
      status: "blocked" as const,
    };
    const plan = capAgentStreamPlan(
      Array.from({ length: AGENT_STREAM_TOOL_LIMITS.planEntries + 2 }, () => entry)
    );
    expect(readAgentStreamPlan(plan)).toEqual(plan);
    expect(plan.omitted).toBe(2);
    expect(capAgentStreamPlan([{ content: "c", status: "pending" }])).toEqual({
      entries: [{ content: "c", status: "pending" }],
    });
  });
});

describe("an edit's capped diff", () => {
  const added = (text: string): AgentStreamDiffLine => ({ kind: "added", text });
  const file = (path: string, ...hunks: AgentStreamDiffLine[][]) => ({
    hunks: hunks.map((lines) => ({ lines, newStart: 1, oldStart: 1 })),
    path,
  });

  test("stops at the first line that does not fit and keeps no line after it", () => {
    const long = "x".repeat(AGENT_STREAM_TOOL_LIMITS.diffChars);
    expect(
      capAgentStreamDiff([
        file("a.ts", [added("a"), added(long), added("}")], [added("next")]),
        file("b.ts", [added("b")]),
      ])
    ).toEqual({ files: [file("a.ts", [added("a")])], omitted: 4 });
  });

  test("keeps every line that fits, and counts the lines past the line bound", () => {
    const lines = Array.from({ length: AGENT_STREAM_TOOL_LIMITS.diffLines + 5 }, (_, index) =>
      added(`${index}`)
    );
    const capped = capAgentStreamDiff([
      file("a.ts", lines.slice(0, 10)),
      file("b.ts", lines.slice(10)),
    ]);
    expect(capped?.omitted).toBe(5);
    expect(capped?.files.flatMap((each) => each.hunks.flatMap((hunk) => hunk.lines))).toEqual(
      lines.slice(0, AGENT_STREAM_TOOL_LIMITS.diffLines)
    );
    expect(capAgentStreamDiff([file("a.ts", [added("a")])])).toEqual({
      files: [file("a.ts", [added("a")])],
    });
  });

  test("a first line past the bound leaves no file and counts every line; no line at all is no diff", () => {
    const long = "x".repeat(AGENT_STREAM_TOOL_LIMITS.diffChars + 1);
    expect(capAgentStreamDiff([file("a.ts", [added(long), added("b")])])).toEqual({
      files: [],
      omitted: 2,
    });
    expect(capAgentStreamDiff([file("a.ts", [])])).toBeUndefined();
    expect(capAgentStreamDiff([])).toBeUndefined();
  });
});

interface Child {
  readonly id: string;
  state: AgentStreamSubagentState;
  readonly toolCallId: string;
}

describe("the subagents a capped list keeps", () => {
  const child = (id: string, state: AgentStreamSubagentState, toolCallId = "call"): Child => ({
    id,
    state,
    toolCallId,
  });

  test("a child has ended once it is completed, failed or incomplete", () => {
    expect(
      (["pending", "running", "completed", "failed", "incomplete"] as const).map(
        agentStreamSubagentEnded
      )
    ).toEqual([false, false, true, true, true]);
  });

  test("an ended child goes first, oldest first, and a running one only when none has ended", () => {
    const list = [
      child("r1", "running"),
      child("c1", "completed"),
      child("p1", "pending"),
      child("f1", "failed"),
      child("r2", "running"),
    ];
    expect(agentStreamSubagentToEvict(list)?.id).toBe("c1");
    expect(agentStreamSubagentToEvict([child("r1", "running"), child("p1", "pending")])?.id).toBe(
      "r1"
    );
    expect(agentStreamSubagentToEvict([])).toBeUndefined();

    expect(capAgentStreamSubagents(list, 5)).toEqual({ items: list });
    expect(capAgentStreamSubagents(list, 3)).toEqual({
      items: [child("r1", "running"), child("p1", "pending"), child("r2", "running")],
      omitted: 2,
    });
    expect(capAgentStreamSubagents(list, 2)).toEqual({
      items: [child("p1", "pending"), child("r2", "running")],
      omitted: 3,
    });
  });
});

describe("an image's piece", () => {
  const piece = {
    frames: [],
    image: { data: "QUJD", next: "c2" },
    kind: "history",
    session_id: "s1",
    v: 1,
  };

  test("is read for its own session, and a page of frames or a bad cursor is no piece", () => {
    expect<unknown>(readAgentStreamImagePiece(piece, "s1")).toEqual(piece);
    expect(readAgentStreamImagePiece({ ...piece, image: { data: "QUJD" } }, "s1")).toBeDefined();
    expect(readAgentStreamImagePiece(piece, "s2")).toBeUndefined();
    expect(readAgentStreamImagePiece({ ...piece, frames: [{}] }, "s1")).toBeUndefined();
    expect(
      readAgentStreamImagePiece({ ...piece, image: { data: "QUJD", next: "" } }, "s1")
    ).toBeUndefined();
    expect(readAgentStreamImagePiece({ ...piece, image: { data: 7 } }, "s1")).toBeUndefined();
    expect(readAgentStreamImagePiece({ ...piece, image: undefined }, "s1")).toBeUndefined();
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
    const older = {
      ...child,
      outcome: "Done.",
      recentCalls: [
        { toolName: "Bash" },
        { toolName: "Bash" },
        { toolName: "Read" },
        { toolName: "Read" },
      ],
    };
    expect(readAgentStreamSubagents([older])).toEqual([older]);
  });

  test("a subagents frame's count of running children left out is a count no greater than its omitted", () => {
    expect(readAgentStreamRunningOmitted(3, 5)).toBe(3);
    expect(readAgentStreamRunningOmitted(0, 5)).toBe(0);
    expect(readAgentStreamRunningOmitted(6, 5)).toBeUndefined();
    expect(readAgentStreamRunningOmitted(-1, 5)).toBeUndefined();
    expect(readAgentStreamRunningOmitted("1", 5)).toBeUndefined();
    expect(readAgentStreamRunningOmitted(1.5, 5)).toBeUndefined();
    expect(readAgentStreamRunningOmitted(1, undefined)).toBeUndefined();
  });
});

describe("a to-do update's changes", () => {
  const plan = (...entries: [string, AgentStreamPlan["entries"][number]["status"]][]) =>
    capAgentStreamPlan(entries.map(([content, status]) => ({ content, status })));

  test("name each entry the update added, moved or removed by its words, and a renamed entry as removed and added", () => {
    const before = plan(
      ["Read the notes", "in_progress"],
      ["Count", "pending"],
      ["Old", "pending"]
    );
    const after = plan(["Read the notes", "completed"], ["Count", "pending"], ["New", "pending"]);
    const view = agentStreamPlanUpdate(before, after);
    expect(view).toEqual({
      changes: [
        { content: "Read the notes", from: "in_progress", to: "completed" },
        { content: "New", to: "pending" },
        { content: "Old", from: "pending" },
      ],
      kind: "plan",
      plan: after,
    });
    expect(readAgentStreamToolResultView(view)).toBe(view);
  });

  test("match entries of the same words in their order, add every entry of a first list, and say an update that changed nothing changed nothing", () => {
    const twice = plan(["Test", "completed"], ["Test", "pending"]);
    expect(
      agentStreamPlanUpdate(twice, plan(["Test", "completed"], ["Test", "in_progress"]))
    ).toMatchObject({ changes: [{ content: "Test", from: "pending", to: "in_progress" }] });
    expect(agentStreamPlanUpdate(undefined, twice).changes).toEqual([
      { content: "Test", to: "completed" },
      { content: "Test", to: "pending" },
    ]);
    expect(agentStreamPlanUpdate(twice, twice).changes).toEqual([]);
  });

  test("keep the first changes within the plan's cap and count the rest", () => {
    const { planEntries } = AGENT_STREAM_TOOL_LIMITS;
    const many = (prefix: string) =>
      plan(
        ...Array.from(
          { length: planEntries },
          (_, index) => [`${prefix}${index}`, "pending"] as [string, "pending"]
        )
      );
    const view = agentStreamPlanUpdate(many("a"), many("b"));
    expect(view.changes).toHaveLength(planEntries);
    expect(view.changesOmitted).toBe(planEntries);
    expect(readAgentStreamToolResultView(view)).toEqual(view);
  });

  test("a malformed change list, or a count of changes left out with no list, is dropped and the list kept", () => {
    const after = plan(["Count", "pending"]);
    const view = { kind: "plan", plan: after };
    for (const changes of [
      [{ content: "Count" }],
      [{ content: "Count", from: "pending", to: "pending" }],
      [{ content: "Count", to: "deleted" }],
      [{ content: 7, to: "pending" }],
      "Count",
      Array.from({ length: AGENT_STREAM_TOOL_LIMITS.planEntries + 1 }, () => ({
        content: "Count",
        to: "pending",
      })),
    ]) {
      expect<unknown>(
        readAgentStreamToolResultView({ ...view, changes, changesOmitted: 3 })
      ).toEqual(view);
    }
    const changes = [{ content: "Count", to: "pending" }];
    expect<unknown>(readAgentStreamToolResultView({ ...view, changes, changesOmitted: 0 })).toEqual(
      {
        ...view,
        changes,
      }
    );
    expect<unknown>(readAgentStreamToolResultView({ ...view, changesOmitted: 2 })).toEqual(view);
  });
});

describe("a done list and the children a turn keeps", () => {
  test("a list is done once every entry is completed or abandoned and none was left out", () => {
    expect(agentStreamPlanDone({ entries: [] })).toBe(true);
    expect(
      agentStreamPlanDone({
        entries: [
          { content: "a", status: "completed" },
          { content: "b", status: "abandoned" },
        ],
      })
    ).toBe(true);
    for (const status of ["pending", "in_progress", "blocked"] as const) {
      expect(agentStreamPlanDone({ entries: [{ content: "a", status }] })).toBe(false);
    }
    expect(
      agentStreamPlanDone({ entries: [{ content: "a", status: "completed" }], omitted: 1 })
    ).toBe(false);
  });

  test("a turn keeps each child that runs and each whose end it took, and no child an earlier turn ended", () => {
    const turn = 1_000;
    expect(agentStreamSubagentPinned({ state: "running" }, turn)).toBe(true);
    expect(agentStreamSubagentPinned({ state: "pending" }, turn)).toBe(true);
    expect(agentStreamSubagentPinned({ endedAt: turn - 1, state: "completed" }, turn)).toBe(false);
    expect(agentStreamSubagentPinned({ endedAt: turn - 1, state: "incomplete" }, turn)).toBe(false);
    expect(agentStreamSubagentPinned({ endedAt: turn, state: "failed" }, turn)).toBe(true);
    expect(agentStreamSubagentPinned({ endedAt: turn + 1, state: "completed" }, turn)).toBe(true);
    expect(agentStreamSubagentPinned({ endedAt: turn - 1, state: "completed" }, undefined)).toBe(
      true
    );
    expect(agentStreamSubagentPinned({ state: "completed" }, turn)).toBe(true);
  });
});

describe("a subagent call's started children and a notice's children", () => {
  const known = (id: string) =>
    id === "lost"
      ? undefined
      : {
          agent: "general-purpose",
          id,
          state: "running" as const,
          title: `${id} ${"t".repeat(AGENT_STREAM_TOOL_LIMITS.entryChars * 2)}`,
          transcript: `cursor-${id}`,
        };

  test("list each child the publisher knows, in the children's order, cut as the children are", () => {
    const view = agentStreamChildrenView(["a", "lost", "b"], known);
    expect(view.children).toEqual(["a", "lost", "b"]);
    expect(view.started?.map(({ id }) => id)).toEqual(["a", "b"]);
    expect(view.started?.[0]).toMatchObject({
      agent: "general-purpose",
      state: "running",
      transcript: "cursor-a",
    });
    expect(view.started?.[0]?.title.length).toBeLessThan(known("a")?.title.length ?? 0);
    expect(readAgentStreamToolResultView(view)).toBe(view);
    expect(agentStreamChildrenView(["lost"], known)).toEqual({
      children: ["lost"],
      kind: "subagent",
    });
    const { subagentTasks } = AGENT_STREAM_TOOL_LIMITS;
    const capped = agentStreamChildrenView(
      Array.from({ length: subagentTasks + 2 }, (_, index) => `c${index}`),
      known
    );
    expect(capped.started).toHaveLength(subagentTasks);
    expect(capped.omitted).toBe(2);
  });

  test("a started list that names a child the call did not start, out of order or in a malformed shape, is dropped and the children kept", () => {
    const child = { id: "a", state: "running", title: "Count" };
    const view = { children: ["a", "b"], kind: "subagent" };
    expect<unknown>(readAgentStreamToolResultView({ ...view, started: [child] })).toEqual({
      ...view,
      started: [child],
    });
    for (const started of [
      [{ ...child, id: "c" }],
      [{ ...child, id: "b" }, child],
      [child, child],
      [{ ...child, state: "sleeping" }],
      [{ ...child, transcript: "" }],
      [{ ...child, title: undefined }],
      child,
    ]) {
      expect<unknown>(readAgentStreamToolResultView({ ...view, started })).toEqual(view);
    }
  });

  test("a notice names its children by a list of ids within the cap, or names none", () => {
    expect(readAgentStreamSubagentIds(["a", "b"])).toEqual(["a", "b"]);
    expect(readAgentStreamSubagentIds([])).toBeUndefined();
    expect(readAgentStreamSubagentIds("a")).toBeUndefined();
    expect(readAgentStreamSubagentIds(["a", 7])).toBeUndefined();
    expect(
      readAgentStreamSubagentIds(
        Array.from({ length: AGENT_STREAM_TOOL_LIMITS.subagents + 1 }, (_, index) => `${index}`)
      )
    ).toBeUndefined();
  });
});
