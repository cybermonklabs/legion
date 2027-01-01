import { describe, expect, test } from "bun:test";
import { joinTasks, planTasks, readPlanTasks } from "./plan";

const plan = [
  "# Plan",
  "Before any task: #1 and `feat/outside` belong to no task.",
  ':::plan_task{#first-task serves="dispatch://DEMO-1/spec#b-1"}',
  "Delivered [#15](https://github.com/acme/app/pull/15) and acme/lib#4 on `feat/first`.",
  ":::note",
  "A note inside the task names #16 and DEMO-7.",
  ":::",
  "Still the first task: DEMO-8, and &#17; is no pull request.",
  ":::",
  "Between the tasks: #18.",
  ":::plan_task{#second-task}",
  "https://github.com/acme/app/pull/19",
  ":::",
].join("\n");

describe("planTasks", () => {
  // Fails if a nested directive ends a task, text outside a task counts, or a form of pull request,
  // branch or issue is missed.
  test("each task names the pull requests, branches and issues inside its own block", () => {
    expect(planTasks(plan, "acme/app")).toEqual([
      {
        key: "first-task",
        pulls: ["acme/app#15", "acme/lib#4", "acme/app#16"],
        branches: ["feat/first"],
        issues: ["DEMO-1", "DEMO-7", "DEMO-8"],
      },
      { key: "second-task", pulls: ["acme/app#19"], branches: [], issues: [] },
    ]);
  });

  // Fails if a bare #n names a pull request with no repository known.
  test("a bare #n names no pull request when the issue's repository is not known", () => {
    expect(planTasks(plan, null)[0]?.pulls).toEqual(["acme/app#15", "acme/lib#4"]);
  });

  // Fails if a task the last version dropped counts as current, or one it holds does not.
  test("joins the tasks of several versions: each task once, with all its names; current when the last holds it", () => {
    expect(
      joinTasks([
        [{ key: "a", pulls: ["x/y#1"], branches: ["b1"], issues: [] }],
        [
          { key: "a", pulls: ["x/y#1", "x/y#2"], branches: [], issues: ["DEMO-2"] },
          { key: "b", pulls: [], branches: [], issues: [] },
        ],
      ])
    ).toEqual([
      { key: "a", pulls: ["x/y#1", "x/y#2"], branches: ["b1"], issues: ["DEMO-2"], current: true },
      { key: "b", pulls: [], branches: [], issues: [], current: true },
    ]);
    expect(
      joinTasks([
        [{ key: "a", pulls: [], branches: [], issues: [] }],
        [{ key: "b", pulls: [], branches: [], issues: [] }],
      ]).map((task) => [task.key, task.current])
    ).toEqual([
      ["a", false],
      ["b", true],
    ]);
  });
});

describe("readPlanTasks", () => {
  // Fails if it reads a version that is not the last of its day, or leaves out a task a later
  // version dropped.
  test("reads the last version of each day and joins their tasks", async () => {
    const asked: string[] = [];
    const dispatch = async (path: string) => {
      asked.push(path);
      if (path.endsWith("/plan-md"))
        return {
          versions: [
            { number: 1, created_at: "2026-01-01T01:00:00Z" },
            { number: 2, created_at: "2026-01-01T23:00:00Z" },
            { number: 3, created_at: "2026-01-02T08:00:00Z" },
          ],
        };
      const number = Number(path.split("/").at(-1));
      return {
        markdown:
          number === 2
            ? ":::plan_task{#old}\n#5\n:::\n:::plan_task{#kept}\n#6\n:::"
            : ":::plan_task{#kept}\n#7\n:::",
      };
    };
    const read = await readPlanTasks(dispatch, "DEMO-1", "acme/app");
    expect(asked).toEqual([
      "/api/v1/issues/DEMO-1/artifacts/plan-md",
      "/api/v1/issues/DEMO-1/artifacts/plan-md/versions/2",
      "/api/v1/issues/DEMO-1/artifacts/plan-md/versions/3",
    ]);
    expect(read).toEqual({
      tasks: [
        { key: "old", pulls: ["acme/app#5"], branches: [], issues: [], current: false },
        {
          key: "kept",
          pulls: ["acme/app#6", "acme/app#7"],
          branches: [],
          issues: [],
          current: true,
        },
      ],
      versions: 2,
      unknown: null,
    });
  });

  // Fails if a plan Dispatch refuses reads as a plan with no task instead of an unknown.
  test("a plan Dispatch does not return is an unknown", async () => {
    const read = await readPlanTasks(
      async () => {
        throw new Error("HTTP 404: no such artifact\nmore");
      },
      "DEMO-1",
      null
    );
    expect(read).toEqual({
      tasks: [],
      versions: 0,
      unknown: {
        what: "The plan of DEMO-1",
        reason: "Dispatch did not return plan-md: HTTP 404: no such artifact",
      },
    });
  });
});
