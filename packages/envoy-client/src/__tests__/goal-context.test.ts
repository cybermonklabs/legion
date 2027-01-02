import { expect, test } from "bun:test";
import { DispatchServiceError } from "../dispatch-http";
import { type GoalContextInput, goalContext, omittedRecords } from "../goal-context";

const ROOT = "ACME-1";
const CHILD = "ACME-2";
const WHEN = new Date("2026-12-01T00:00:00Z");
const moves = (minutes: number) => new Date(WHEN.getTime() - minutes * 60_000).toISOString();
const goal = { openedAt: moves(10080), nextCheckAt: moves(-60) };
const atIssue = `/api/v1/issues/${ROOT}`;
const atOutcome = `${atIssue}/artifacts/goal-check-md/text`;
const atReviews = "/api/v1/artifacts/spec/reviews";
const atVersion = (doc: string, number: number) =>
  `/api/v1/artifacts/${doc}/versions/${number}?blocks=true`;
const encoder = new TextEncoder();
const units = (text: string) => [...text].length;
const headline = (n: number) =>
  `R${n}. ${"Keep the result readable. ".repeat(n > 35 ? 3 : 1).trimEnd()}`;

function spec(version: number, count = 60) {
  let markdown = `## Summary\n\nSpec ${version} ${"🦉".repeat(3_000)}\n\n## Requirements\n\n`;
  const blocks = Array.from({ length: count }, (_, i) => {
    const n = i + 1;
    const id = `r${n}`;
    const from = encoder.encode(markdown).length;
    const title = n === 1 ? "**R1.** Keep the result readable." : `**${headline(n)}**`;
    markdown += `:::requirement{#${id}}\n${title} The body must not enter context.\n:::\n\n`;
    return { type: "requirement", id, from, to: encoder.encode(markdown).length };
  });
  return { number: version, markdown, blocks };
}

function plan(version: number, serves: readonly number[]) {
  return {
    number: version,
    markdown: "Plan body must not enter context.",
    blocks: serves.map((n, i) => ({
      type: "plan_task",
      id: `task-${i}`,
      from: 0,
      to: 0,
      attributes: [
        { name: "serves", value: `dispatch://${ROOT}/spec#b-${n === 35 ? "r%33%35@v3" : `r${n}`}` },
      ],
    })),
  };
}

function fixture({ defaultTask = false, taskCount = 300, requirementCount = 60 } = {}) {
  const phase = {
    phase: "reviewing",
    status: "in_progress",
    priority: null,
    resolvedPriority: null,
  } as const;
  const tasks = Array.from({ length: taskCount }, (_, i) => ({
    id: `selected-${String(i).padStart(3, "0")}`,
    state: "running",
    lastMovedAt: i === 0 ? moves(60 * 48) : moves(300 - i),
    ...(i === 0
      ? { claim: "reviewer-a", workerState: "running", workerInTurn: false, role: "reviewer" }
      : {}),
    ...(i === 1
      ? { claim: "reviewer-b", workerState: "running", workerInTurn: true, role: "reviewer" }
      : {}),
  }));
  const state = {
    issues: {
      [ROOT]: {
        ...phase,
        tree: ROOT,
        goal,
        plan: defaultTask
          ? { version: 1, source: "default" }
          : { document: "root-plan", version: 7, source: "document" },
        tasks: [...tasks, { id: "ended", state: "done" }, { id: "left", state: "left" }],
        workers: { reviewer: { claim: { state: "working" as const } } },
      },
      [CHILD]: {
        ...phase,
        tree: ROOT,
        plan: { document: "child-plan", version: 1, source: "document" },
        tasks: [{ id: "child", state: "pending" }],
      },
      "ACME-3": { ...phase, tree: "ACME-3", tasks: [{ id: "other-tree", state: "running" }] },
    },
  };
  const docs = new Map<string, unknown>([
    [atIssue, { primary_artifact_id: "spec" }],
    ["/api/v1/artifacts/spec", { slug: "spec" }],
    ["/api/v1/artifacts/root-plan", { slug: "selected-plan" }],
    ["/api/v1/artifacts/child-plan", { slug: "child-selected-plan" }],
    [
      atReviews,
      [
        {
          version: 4,
          state: "approved",
          kind: "plan_review",
          actor: { kind: "user", id: "reviewer" },
        },
        { version: 4, state: "approved", actor: { kind: "session", id: "worker" } },
        { version: 3, state: "approved", kind: "person", actor: { kind: "user", id: "owner" } },
      ],
    ],
    [atVersion("spec", 3), spec(3, requirementCount)],
    [atVersion("spec", 4), spec(4, requirementCount)],
    [atVersion("spec", 5), spec(5, requirementCount)],
    [
      atVersion("root-plan", 7),
      plan(
        7,
        Array.from({ length: 33 }, (_, i) => i + 1)
      ),
    ],
    [atVersion("root-plan", 8), plan(8, [60])],
    [atVersion("child-plan", 1), plan(1, [34, 35])],
    [
      atOutcome,
      {
        version: 2,
        markdown: `# Goal check\n\n## Outcome\n\n${"y".repeat(2_000)}\n\n## Loop breaker\n\nNot the outcome.`,
      },
    ],
  ]);
  const calls: string[] = [];
  const input: GoalContextInput = {
    root: ROOT,
    state,
    now: WHEN.getTime(),
    dispatch: {
      readRoute: async (path) => {
        calls.push(path);
        if (!docs.has(path)) throw new Error(`Unexpected Dispatch route: ${path}`);
        return { status: 200, payload: docs.get(path) };
      },
    },
  };
  return { input, docs, calls, tasks };
}

async function textOf(input: GoalContextInput) {
  const text = await goalContext(input);
  if (text === undefined) throw new Error("the issue has no goal context");
  return text;
}

function section(text: string, title: string) {
  return text.split(`## ${title}\n`)[1]?.split("\n\n## ")[0]?.split("\n\n")[0] ?? "";
}

function cut(text: string, part: string) {
  const line = text.split("\n").find((line) => line.includes(`dispatch goal --part ${part}`));
  if (line === undefined) throw new Error(`No cut for ${part}`);
  return {
    count: Number(/\b(\d+) \D+ left out:/.exec(line)?.[1]),
    after: / --after "([^"]+)"/.exec(line)?.[1],
  };
}

test("the approved spec and selected plans are read at their immutable versions, not the latest drafts", async () => {
  const { input, docs, calls } = fixture();
  const before = await textOf(input);
  expect(before).toContain("Approved spec version: 3");
  expect(before).toContain("Spec 3");
  expect(before).toContain("dispatch://ACME-1/artifact/spec@v3");
  expect(before).toContain("dispatch://ACME-1/artifact/selected-plan@v7");
  expect(before).toContain("- r1: R1. Keep the result readable.");
  expect(before).toContain("- r2: R2. Keep the result readable.");
  expect(before).not.toContain("The body must not enter context.");
  expect(before).toContain("60 requirements; 25 unlinked; 301 open tasks");
  expect(before).not.toContain("Plan body");
  expect(before).not.toContain("Not the outcome");
  expect(calls).toContain(atVersion("root-plan", 7));
  expect(calls).not.toContain(atVersion("root-plan", 8));
  expect(calls).not.toContain(atVersion("spec", 4));

  docs.set(atReviews, [
    { version: 5, state: "approved", kind: "person", actor: { kind: "user", id: "owner" } },
    {
      version: 4,
      state: "changes_requested",
      kind: "person",
      actor: { kind: "user", id: "owner" },
    },
    { version: 3, state: "approved", kind: "person", actor: { kind: "user", id: "owner" } },
  ]);
  const after = await textOf(input);
  expect(after).toContain("Approved spec version: 5");
  expect(after).toContain("Spec 5");
});

test("open plan tasks show their state, worker activity and last movement", async () => {
  const text = await textOf(fixture({ taskCount: 3 }).input);
  expect(section(text, "Open plan tasks and their state").split("\n")).toEqual([
    "- ACME-2/child: pending; worker not working; never moved",
    "- ACME-1/selected-000: running; worker not working; moved 2 days ago",
    "- ACME-1/selected-001: running; worker working; moved 4 hours ago",
    "- ACME-1/selected-002: running; worker not working; moved 4 hours ago",
  ]);
  const workerOf = (id: string) =>
    section(text, "Open plan tasks and their state")
      .split("\n")
      .find((line) => line.startsWith(`- ACME-1/${id}:`))
      ?.split("; ")[1];
  const [betweenTurns, inTurn, noWorker] = ["selected-000", "selected-001", "selected-002"].map(
    workerOf
  );
  expect(inTurn).toBe("worker working");
  expect(betweenTurns).toBe("worker not working");
  expect(noWorker).toBe(betweenTurns);
  expect(text.split("\n")[0]).toBe("Legion runtime: goal context");
  expect(text).not.toContain("other-tree");
  expect(text).not.toContain("ACME-1/ended");
  expect(text).not.toContain("ACME-1/left");
});

test("child plan links still count when the root runs its default task", async () => {
  const text = await textOf(fixture({ defaultTask: true, taskCount: 0 }).input);
  expect(text).toContain("The root runs the default task: no plan document, no links.");
  expect(text).not.toContain("selects no plan");
  expect(text).toContain("60 requirements; 58 unlinked; 1 open tasks");
});

test("every size cap counts Unicode characters and the cuts return the omitted records only", async () => {
  const { input, tasks } = fixture();
  const text = await textOf(input);
  expect(text.startsWith("Legion runtime: goal context")).toBe(true);
  expect(units(text)).toBeLessThanOrEqual(8_000);
  expect(units(text.split("\n\n")[0] ?? "")).toBeLessThanOrEqual(600);
  expect(units(section(text, "Summary"))).toBeLessThanOrEqual(1_500);
  expect(units(section(text, "Last goal-check outcome"))).toBeLessThanOrEqual(800);
  expect(units(section(text, "Unlinked requirements"))).toBeLessThanOrEqual(1_000);
  expect(text).not.toContain("�");

  const taskCut = cut(text, "tasks");
  const omittedTasks = await omittedRecords(input, "tasks", taskCut.after);
  expect(omittedTasks).toHaveLength(taskCut.count);
  const kept = new Set(
    Array.from(text.matchAll(/^- (ACME-\d+\/[^:]+): (?:pending|running);/gm), (m) => m[1])
  );
  const ordered = ["ACME-2/child", ...tasks.map((task) => `${ROOT}/${task.id}`)];
  expect(kept.has("ACME-1/selected-000")).toBe(true);
  expect(omittedTasks.map((line) => line.split(":")[0])).toEqual(
    ordered.filter((id) => !kept.has(id)).map((id) => `- ${id}`)
  );

  const unlinkedCut = cut(text, "unlinked");
  const omittedUnlinked = await omittedRecords(input, "unlinked", unlinkedCut.after);
  expect(omittedUnlinked).toHaveLength(unlinkedCut.count);
  expect(omittedUnlinked.at(-1)).toBe(`- r60: ${headline(60)}`);
  expect(omittedUnlinked.some((line) => /^- r(33|34|35):/.test(line))).toBe(false);
});

test("the remaining task lines give way before the requirement headlines do", async () => {
  const { input } = fixture({ requirementCount: 120 });
  const text = await textOf(input);
  expect(text).not.toContain("ACME-1/selected-000");
  const headCut = cut(text, "headlines");
  const omitted = await omittedRecords(input, "headlines", headCut.after);
  expect(omitted).toHaveLength(headCut.count);
  const kept = new Set(
    Array.from(section(text, "Requirement headlines").matchAll(/^- (r\d+):/gm), (m) => m[1])
  );
  expect(omitted.map((line) => line.split(":")[0])).toEqual(
    Array.from({ length: 120 }, (_, i) => `r${i + 1}`)
      .filter((id) => !kept.has(id))
      .map((id) => `- ${id}`)
  );
});

test("a failed Dispatch read fails the goal context, and a child does not read Dispatch", async () => {
  const { input, docs, calls } = fixture();
  expect(await goalContext({ ...input, root: CHILD })).toBeUndefined();
  expect(calls).toEqual([]);
  docs.delete(atVersion("root-plan", 7));
  await expect(goalContext(input)).rejects.toThrow("Unexpected Dispatch route");
});

test("the outcome is read from the last saved version, not unsettled text", async () => {
  const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
  docs.set(atOutcome, { version: 2, unsettled: true, markdown: "## Outcome\nUnsettled note" });
  docs.set(`${atIssue}/artifacts/goal-check-md/versions/2`, {
    number: 2,
    markdown:
      "```md\n## Outcome\nNot a heading\n```\n\n## Outcome\nThe saved decision.\n\n## Loop breaker\nNot part of the outcome.",
  });
  const text = await textOf(input);
  expect(text).toContain("The saved decision.");
  expect(text).not.toContain("Not a heading");
  expect(text).not.toContain("Unsettled note");
  expect(text).not.toContain("Not part of the outcome");
});

test("a saved goal-check document without an outcome does not hide the goal or open tasks", async () => {
  const { input, docs } = fixture({ taskCount: 1, requirementCount: 1 });
  docs.set(atOutcome, { version: 2, markdown: "## Loop breaker\n\nNo outcome was recorded." });
  const text = await textOf(input);
  expect(text).toContain("Approved spec version: 3");
  expect(text).toContain("ACME-1/selected-000");
  expect(text).toContain("goal-check.md version 2 has no Outcome section.");
});

test("only Dispatch's not-found answer is read as no goal check yet", async () => {
  const { input } = fixture({ taskCount: 1, requirementCount: 1 });
  const withoutOutcome = (code: string, status: number): GoalContextInput => ({
    ...input,
    dispatch: {
      readRoute: (path) => {
        if (path === atOutcome)
          throw new DispatchServiceError(code, status, "Outcome read refused");
        return input.dispatch.readRoute(path);
      },
    },
  });
  expect(await textOf(withoutOutcome("ARTIFACT_NOT_FOUND", 404))).toContain("No goal check yet.");
  await expect(goalContext(withoutOutcome("INTERNAL", 500))).rejects.toThrow(
    "Outcome read refused"
  );
});

test("an imported root that Dispatch selects no plan for is said to run no task, while a root that runs its default task keeps the default task's sentence", async () => {
  const { input } = fixture({ defaultTask: true, taskCount: 0 });
  const child = {
    tree: ROOT,
    plan: { document: "child-plan", version: 1, source: "document" },
    tasks: [{ id: "child", state: "pending" }],
  };
  const unplanned = `Dispatch selects no plan for ${ROOT} yet; the root runs no task.`;
  const defaulted = "The root runs the default task: no plan document, no links.";
  for (const [name, root, want, not] of [
    ["imported root", { tree: ROOT, goal, noPlanSelected: true }, unplanned, defaulted],
    [
      "default-task root",
      { tree: ROOT, goal, plan: { version: 1, source: "default" } },
      defaulted,
      unplanned,
    ],
  ] as const) {
    const text = await textOf({ ...input, state: { issues: { [ROOT]: root, [CHILD]: child } } });
    const head = text.split("\n\n")[0]?.split("\n") ?? [];
    expect(head, name).toContain(want);
    expect(text, name).not.toContain(not);
    expect(head, name).toContain("Plan: dispatch://ACME-2/artifact/child-selected-plan@v1");
    expect(text, name).toContain("- ACME-2/child: pending; worker not working; never moved");
  }
});

test("where the daemon cannot read the plans and tasks, the goal context keeps the goal, the approved spec, its links and the requirement headlines, and says why the plans and tasks are missing", async () => {
  const { input, calls } = fixture({ requirementCount: 120 });
  const read = {
    state: { issues: { [ROOT]: { goal: {} } } },
    tasksUnreadable: "goal task state unavailable: Dispatch answered 500",
  };
  const text = await textOf({ ...input, ...read });
  expect(text.split("\n\n")[0]?.split("\n")).toEqual([
    "Legion runtime: goal context",
    "Deliver the approved spec as fast as possible without compromising its goals.",
    "Approved spec version: 3",
    "Spec: dispatch://ACME-1/artifact/spec@v3",
    "Goal check: dispatch://ACME-1/artifact/goal-check-md",
    "120 requirements; the plans, unlinked requirements and open tasks could not be read",
  ]);
  expect(section(text, "Requirement headlines").split("\n")[0]).toBe(
    "- r1: R1. Keep the result readable."
  );
  expect(section(text, "Last goal-check outcome")).toStartWith("yyy");
  expect(section(text, "Open plan tasks and their state")).toBe(
    `Could not be read: ${read.tasksUnreadable}`
  );
  expect(section(text, "Unlinked requirements")).toBe(`Could not be read: ${read.tasksUnreadable}`);
  expect(text).not.toContain("None.");
  expect(text).not.toContain("Plan: dispatch://");
  expect(text).not.toContain("default task");
  expect(calls.filter((path) => path.includes("-plan"))).toEqual([]);
  const headCut = cut(text, "headlines");
  expect(await omittedRecords({ ...input, ...read }, "headlines", headCut.after)).toHaveLength(
    headCut.count
  );
  await expect(omittedRecords({ ...input, ...read }, "tasks")).rejects.toThrow(
    `The goal context's task lines could not be read: ${read.tasksUnreadable}`
  );
  await expect(omittedRecords({ ...input, ...read }, "unlinked")).rejects.toThrow(
    `The goal context's unlinked requirements could not be read: ${read.tasksUnreadable}`
  );
});
