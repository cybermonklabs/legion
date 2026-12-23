import { expect, test } from "bun:test";

import type { IssueSteps, StepRecord } from "../../api/types";
import laterVersionAddsTask from "./fixtures/later-version-adds-task.json";
import nodeWithoutNeeds from "./fixtures/node-without-needs.json";
import planBeforeAnyRun from "./fixtures/plan-before-any-run.json";
import returnAndNewAttempt from "./fixtures/return-and-new-attempt.json";
import stoppedWhileOtherAdvances from "./fixtures/stopped-while-other-advances.json";
import twoRunning from "./fixtures/two-running.json";
import waitsForJoinAndForAgent from "./fixtures/waits-for-join-and-for-agent.json";
import { taskNeedsLine } from "./StepsTab";
import { defaultRuns, stepRecord as record } from "./step-record-fixture";
import { type AnsweredState, type StepTaskRows, stepTasks, stepVariant } from "./steps-model";

test("stepTasks keeps the server's order and names each run's step, state and times", () => {
  const tasks = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          defaultRuns.implement1,
          defaultRuns.review1,
          defaultRuns.implement2,
          record({ id: "retro-1", kind: "retro", step: 0, type: "" }),
          defaultRuns.merge1,
        ],
        task: "default",
      },
      {
        document: null,
        needs: null,
        steps: [record({ id: "other-task-1", task: "docs" })],
        task: "docs",
      },
    ],
  });

  expect(tasks.map((task) => [task.task, task.rows.map((row) => row.id)])).toEqual([
    ["default", ["implement-1", "review-1", "implement-2", "retro-1", "merge-1"]],
    ["docs", ["other-task-1"]],
  ]);
  const [first] = tasks;
  expect(first?.rows.map((row) => row.label)).toEqual(["2", "4", "2", "Retro", "Merge"]);
  expect(first?.rows.map((row) => row.state)).toEqual([
    "passed",
    "failed",
    "running",
    "passed",
    "passed",
  ]);
  expect(first?.rows[1]).toEqual({
    agent: "legion-core-core-1-reviewer",
    answered: "unknown",
    attempt: 1,
    commits: null,
    ended: "2026-11-16T10:30:00Z",
    fixOf: null,
    id: "review-1",
    label: "4",
    model: "openai/gpt-6.1-sol",
    returnedTo: "step 2",
    role: "reviewer",
    setModel: "",
    started: "2026-11-16T10:00:00Z",
    state: "failed",
    type: "review",
  });
  expect(first?.rows[2]).toMatchObject({
    answered: "running",
    attempt: 2,
    ended: null,
    state: "running",
  });
  expect(first?.rows[4]).toMatchObject({ agent: "", model: "", started: null, type: "" });
});

test("stepTasks keeps the server's order of tasks, not the order of their names", () => {
  const tasks = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [record({ id: "review-1", task: "review" })],
        task: "review",
      },
      {
        document: null,
        needs: null,
        steps: [record({ id: "default-1" }), record({ attempt: 2, id: "default-2" })],
        task: "default",
      },
      {
        document: null,
        needs: null,
        steps: [record({ id: "docs-1", task: "docs" })],
        task: "docs",
      },
    ],
  });

  expect(tasks.map((task) => [task.task, task.rows.map((row) => row.id)])).toEqual([
    ["review", ["review-1"]],
    ["default", ["default-1", "default-2"]],
    ["docs", ["docs-1"]],
  ]);
});

test("stepTasks reads a null list as empty, and null needs as not recorded", () => {
  expect(stepTasks({ issue: "CORE-1", tasks: null })).toEqual([]);
  expect(stepTasks({ issue: "CORE-1", tasks: [] })).toEqual([]);
  expect(
    stepTasks({
      issue: "CORE-1",
      tasks: [{ document: null, needs: null, steps: null, task: "default" }],
    })
  ).toEqual([{ needs: null, planned: [], rows: [], task: "default" }]);
  expect(
    stepTasks({
      issue: "CORE-1",
      tasks: [{ document: null, needs: [], steps: null, task: "default" }],
    })[0]?.needs
  ).toEqual([]);
});

test("stepTasks gives each task of the plan its needs and its planned steps", () => {
  const tasks = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: [],
        planned: [
          { name: "implementer", state: "running", step: 1 },
          { name: "reviewer", state: "not started", step: 2 },
        ],
        steps: [record({ ended_at: null, id: "a-1", result: "", step: 1, task: "a" })],
        task: "a",
      },
      {
        document: null,
        needs: ["a"],
        planned: [{ name: "tester", state: "not started", step: 1 }],
        steps: [],
        task: "b",
      },
    ],
  });
  expect(
    tasks.map((task) => ({
      needs: task.needs,
      planned: task.planned.map((step) => [step.step, step.name, step.state]),
      task: task.task,
    }))
  ).toEqual([
    {
      needs: [],
      planned: [
        [1, "implementer", "running"],
        [2, "reviewer", "not started"],
      ],
      task: "a",
    },
    { needs: ["a"], planned: [[1, "tester", "not started"]], task: "b" },
  ]);
});

test("stepTasks draws each planned step at the state the server answers", () => {
  const [task] = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: [],
        planned: [
          { name: "implementer", state: "running", step: 1 },
          { name: "reviewer", state: "not started", step: 2 },
          { name: "acceptance:owner", state: "skipped" as AnsweredState, step: 3 },
        ],
        steps: [
          record({
            agent: "legion-core-core-1-reviewer",
            id: "review-1",
            role: "reviewer",
            step: 2,
            type: "review",
          }),
          record({ ended_at: null, generation: 2, id: "implement-2", result: "", step: 1 }),
        ],
        task: "default",
      },
    ],
  });
  expect(task?.planned).toEqual([
    { name: "implementer", state: "running", step: 1 },
    { name: "reviewer", state: "not started", step: 2 },
    { name: "acceptance:owner", result: "skipped", state: "other", step: 3 },
  ]);
});

test("stepTasks draws each planned state the contract names as itself", () => {
  const states = {
    failed: true,
    "not started": true,
    passed: true,
    running: true,
    stopped: true,
  } satisfies Record<AnsweredState, true>;
  for (const state of Object.keys(states) as AnsweredState[]) {
    const [task] = stepTasks({
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          needs: [],
          planned: [{ name: "tester", state, step: 1 }],
          steps: [],
          task: "a",
        },
      ],
    });
    expect(task?.planned, state).toEqual([{ name: "tester", state, step: 1 }]);
  }
});

const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

test("stepTasks gives each run its commits and a fix the check it fixes", () => {
  const [task] = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({
            attempt: 2,
            end_commit: HEAD_Y,
            fix_check: "k-ci",
            id: "fix-1",
            start_commit: HEAD_X,
          }),
          record({
            attempt: 3,
            ended_at: null,
            id: "implement-3",
            result: "",
            start_commit: HEAD_Y,
          }),
        ],
        task: "default",
      },
    ],
  });

  expect(task?.rows.map((row) => [row.id, row.commits, row.fixOf])).toEqual([
    ["fix-1", { end: HEAD_Y, start: HEAD_X }, "k-ci"],
    ["implement-3", { end: null, start: HEAD_Y }, null],
  ]);
});

test("stepTasks gives a run with no check no mark, and a run with no commit no commits", () => {
  const [task] = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ end_commit: HEAD_Y, id: "unchecked", start_commit: HEAD_X }),
          record({ id: "uncommitted" }),
        ],
        task: "default",
      },
    ],
  });

  expect(task?.rows.map((row) => [row.id, row.commits, row.fixOf])).toEqual([
    ["unchecked", { end: HEAD_Y, start: HEAD_X }, null],
    ["uncommitted", null, null],
  ]);
});

test("stepTasks names where a run returned its task, the retro for place 0", () => {
  const [task] = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({
            id: "review-1",
            result: "stopped",
            returned_to: 2,
            role: "reviewer",
            step: 4,
            type: "review",
          }),
          record({
            id: "merge-1",
            kind: "merge",
            result: "failed",
            returned_to: 0,
            role: "merger",
            step: 0,
            type: "",
          }),
          record({ id: "implement-1", result: "failed" }),
        ],
        task: "default",
      },
    ],
  });

  expect(task?.rows).toMatchObject([
    { id: "review-1", returnedTo: "step 2", state: "stopped" },
    { id: "merge-1", returnedTo: "the retro", state: "failed" },
    { id: "implement-1", returnedTo: null, state: "failed" },
  ]);
});

test("stepTasks keeps a run whose result or kind it does not know, in the server's words", () => {
  const [task] = stepTasks({
    issue: "CORE-1",
    tasks: [
      {
        document: null,
        needs: null,
        steps: [
          record({ id: "skipped", result: "skipped" as StepRecord["result"] }),
          record({ id: "pause", kind: "pause" as StepRecord["kind"], step: 0 }),
        ],
        task: "default",
      },
    ],
  });

  expect(
    task?.rows.map((row) => [row.id, row.label, row.state, row.state === "other" && row.result])
  ).toEqual([
    ["skipped", "2", "other", "skipped"],
    ["pause", "pause", "passed", false],
  ]);
});

test("stepVariant names the experiment and the variant the newest run's records name", () => {
  const named = { experiment: "planning", variant: "b" };
  expect(
    stepVariant({
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          needs: null,
          steps: [
            record({ experiment: "planning", id: "older", variant: "a" }),
            record({ generation: 2, id: "newest-unnamed" }),
            record({ generation: 2, id: "newest", ...named }),
          ],
          task: "default",
        },
      ],
    })
  ).toBe("Experiment planning: variant b");
  const older = record({ id: "no-fields" }) as Partial<StepRecord>;
  delete older.experiment;
  delete older.variant;
  for (const steps of [[record({ id: "none" })], [older as StepRecord]]) {
    expect(
      stepVariant({
        issue: "CORE-1",
        tasks: [{ document: null, needs: null, steps, task: "default" }],
      })
    ).toBeNull();
  }
  expect(stepVariant({ issue: "CORE-1", tasks: [] })).toBeNull();
});

function answered(file: object): IssueSteps {
  return file as IssueSteps;
}

function table(tasks: StepTaskRows[]) {
  return tasks.map((task) => ({
    needs: task.needs,
    planned: task.planned.map((step) => `${step.step} ${step.name}: ${step.state}`),
    runs: task.rows.map((row) => {
      const sentBack = "returnedTo" in row ? `, sent back to ${row.returnedTo ?? "no place"}` : "";
      return `${row.label} ${row.role}: ${row.state}${sentBack}, attempt ${row.attempt}`;
    }),
    task: task.task,
  }));
}

const NO_RUN = { planned: ["1 implementer: not started", "2 reviewer: not started"], runs: [] };
const C_WAITS = {
  needs: ["b"],
  planned: ["1 implementer:cd: not started", "2 reviewer:r: not started"],
  runs: [],
  task: "c",
};
const D_WAITS = {
  needs: ["a", "c"],
  planned: ["1 implementer:cd: not started", "2 reviewer:r: not started"],
  runs: [],
  task: "d",
};
const E_WAITS = {
  needs: ["d"],
  planned: ["1 tester: not started"],
  runs: [],
  task: "e",
};

test("stepTasks draws the plan before any run: each task, its needs, every step not started", () => {
  const tasks = stepTasks(answered(planBeforeAnyRun));

  expect(table(tasks)).toEqual([
    { ...NO_RUN, needs: [], task: "a" },
    { ...NO_RUN, needs: [], task: "b" },
    C_WAITS,
    D_WAITS,
    E_WAITS,
  ]);
  expect(tasks.map((task) => taskNeedsLine(task))).toEqual([
    null,
    null,
    "Needs b",
    "Needs a, c",
    "Needs d",
  ]);
});

test("stepTasks draws a and b both running, and the tasks that wait for them not started", () => {
  const tasks = stepTasks(answered(twoRunning));

  expect(table(tasks)).toEqual([
    {
      needs: [],
      planned: ["1 implementer: running", "2 reviewer: not started"],
      runs: ["1 implementer: running, attempt 1"],
      task: "a",
    },
    {
      needs: [],
      planned: ["1 implementer: running", "2 reviewer: not started"],
      runs: ["1 implementer: running, attempt 1"],
      task: "b",
    },
    C_WAITS,
    D_WAITS,
    E_WAITS,
  ]);
  const runs = tasks.slice(0, 2).flatMap((task) => task.rows);
  expect(runs.map((row) => [row.started, row.ended])).toEqual([
    ["2026-11-16T10:00:00Z", null],
    ["2026-11-16T10:01:00Z", null],
  ]);
});

test("stepTasks draws a task that waits for its join and one that waits for its agent as not started", () => {
  const tasks = stepTasks(answered(waitsForJoinAndForAgent));

  expect(table(tasks)).toEqual([
    {
      needs: [],
      planned: ["1 implementer: running", "2 reviewer: not started"],
      runs: ["1 implementer: running, attempt 1"],
      task: "a",
    },
    {
      needs: [],
      planned: ["1 implementer: passed", "2 reviewer: passed"],
      runs: ["1 implementer: passed, attempt 1", "2 reviewer: passed, attempt 1"],
      task: "b",
    },
    C_WAITS,
    {
      needs: [],
      planned: ["1 implementer:k: running"],
      runs: ["1 implementer: running, attempt 1"],
      task: "x",
    },
    { needs: [], planned: ["1 implementer:k: not started"], runs: [], task: "y" },
    {
      needs: ["a", "c", "x", "y"],
      planned: ["1 tester: not started"],
      runs: [],
      task: "e",
    },
  ]);
});

test("stepTasks draws a stopped while b advances", () => {
  const tasks = stepTasks(answered(stoppedWhileOtherAdvances));

  expect(table(tasks)).toEqual([
    {
      needs: [],
      planned: ["1 implementer: stopped", "2 reviewer: not started"],
      runs: ["1 implementer: stopped, sent back to no place, attempt 1"],
      task: "a",
    },
    {
      needs: [],
      planned: ["1 implementer: passed", "2 reviewer: running"],
      runs: ["1 implementer: passed, attempt 1", "2 reviewer: running, attempt 1"],
      task: "b",
    },
    C_WAITS,
    D_WAITS,
    E_WAITS,
  ]);
});

test("stepTasks draws a return and a new attempt of a while b runs", () => {
  const tasks = stepTasks(answered(returnAndNewAttempt));

  expect(table(tasks)).toEqual([
    {
      needs: [],
      planned: ["1 implementer: running", "2 reviewer: failed"],
      runs: [
        "1 implementer: passed, attempt 1",
        "2 reviewer: failed, sent back to step 1, attempt 1",
        "1 implementer: running, attempt 2",
      ],
      task: "a",
    },
    {
      needs: [],
      planned: ["1 implementer: running", "2 reviewer: not started"],
      runs: ["1 implementer: running, attempt 1"],
      task: "b",
    },
    C_WAITS,
    D_WAITS,
    E_WAITS,
  ]);
});

test("stepTasks draws the task a later version of the plan adds", () => {
  const tasks = stepTasks(answered(laterVersionAddsTask));
  const running = {
    needs: [],
    planned: ["1 implementer: running", "2 reviewer: not started"],
    runs: ["1 implementer: running, attempt 1"],
  };

  expect(table(tasks)).toEqual([
    { ...running, task: "a" },
    { ...running, task: "b" },
    C_WAITS,
    D_WAITS,
    E_WAITS,
    { ...NO_RUN, needs: [], task: "f" },
  ]);
});

test("stepTasks draws a node that records no needs as needs not recorded, not as needing none", () => {
  const tasks = stepTasks(answered(nodeWithoutNeeds));
  const running = {
    needs: null,
    planned: ["1 implementer: running", "2 reviewer: not started"],
    runs: ["1 implementer: running, attempt 1"],
  };

  expect(table(tasks)).toEqual([
    { ...running, task: "a" },
    { ...running, task: "b" },
  ]);
  expect(tasks.map((task) => taskNeedsLine(task))).toEqual([
    "Needs not recorded",
    "Needs not recorded",
  ]);
});
