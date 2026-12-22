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

// What the tab draws, without a DOM: the server's tasks in the server's order, each task's runs
// in the order the read listed them, a retro and a merge named by their kind, and a run that has
// not ended read as running.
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

// The server orders tasks by each task's first step, which is no order of their names: three
// tasks whose names sort neither up nor down keep the server's order, each with its own runs.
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

// The generated shape lets both lists be null, and an issue with no plan and no run has no task at
// all. A task whose needs are null - its plan node recorded none, or the plan does not hold it -
// keeps them null, which is not [], a task that needs none.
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

// A model that drops the child link or equates ready work with completed verification fails;
// an ordinary task from an older server still has no workflow badges.
test("stepTasks keeps workflow links and shows readiness separately from verification", () => {
  const tasks = stepTasks(
    answered({
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          task: "binding",
          issue: "CORE-2",
          work_ready: true,
          verification_pending: true,
          children: [
            {
              document: null,
              task: "part",
              needs: [],
              steps: [record({ issue: "CORE-2", task: "part", id: "canonical", attempt: 2 })],
            },
          ],
          steps: [],
        },
        {
          document: null,
          task: "inline",
          view: "CORE-3",
          work_ready: false,
          verification_pending: false,
          steps: [],
        },
        { document: null, task: "ordinary", needs: [], steps: [] },
      ],
    })
  );
  expect(tasks[0]).toMatchObject({
    child: "CORE-2",
    workReady: true,
    verificationPending: true,
    children: [{ task: "part", rows: [{ id: "canonical", attempt: 2 }] }],
  });
  expect(tasks[1]).toMatchObject({
    child: "CORE-3",
    workReady: false,
    verificationPending: false,
  });
  expect(tasks[2]).toEqual({ needs: [], planned: [], rows: [], task: "ordinary" });
});

// The tasks of the plan come with what the plan says of them: the tasks each needs, and each step
// the plan gives it, in its place, at the state the server answers for it. The fault is a planned
// step that a person cannot see; the control is the model that keeps the runs alone, under which b
// has no step and a no second one.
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

// The server reads where a planned step stands from the runs of the plan's own run of the issue;
// the model takes that state as answered and works out none from the runs it lists, which hold the
// runs of every run of the issue. A state this build has no word for keeps the server's word. The
// fault is a step of a new run that shows the result of an older one; the control is the model that
// takes the newest run at the step's place, under which the reviewer reads passed.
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

// Each state of the contract's enum (PLANNED_STEP_STATES, the generated union) is drawn as itself,
// never as `other`. The list below is held to the union by `satisfies`, which refuses a key the
// union lacks and a list that lacks one of its states, so a state renamed in the contract fails
// the web client's typecheck here and in the model's switch (plannedStep), until both name it.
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

// Two commits of the head of CORE-1's task, in the order it moved.
const HEAD_X = "a1b2c3d4e5f60718293a4b5c6d7e8f9012345678";
const HEAD_Y = "b2c3d4e5f60718293a4b5c6d7e8f9012345678a1";

// A run carries the commits its task's head was at when it started and when it ended, which the
// column Commits draws, and a fix carries the CI check it fixes, which the mark "Fix of <check>"
// names. A run still running holds its start commit alone.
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

// The control of the row above: a run whose record names no check carries no mark, and one whose
// record holds no commit carries no commits, so the cell draws none.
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

// A move back names where it sent the task. Place 0 is the retro's, which a merger's move back
// reaches and no plan names, so it reads as the retro and never as `step 0`; and a return to place
// 0 is a return, not the nothing a failed run that returned nowhere names.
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

// A result or a kind this build has no word for comes from a newer Dispatch: the run is kept, in
// its place, with the server's own word, rather than dropped or read as one of the known states.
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

// The variant of the issue is the one the records of its newest run, its highest generation,
// name: an older run that names another and a newest record that names none yet change nothing,
// and records that name none, null or left out as a Dispatch older than the two fields answers
// them, name none.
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

// The state table of the model while two tasks run. Each row below reads the answer of the real
// route GET /api/v1/issues/{key}/steps for its state, captured from Dispatch (testdata/README.md
// holds the seed of each file and the command that captures it), so no row stands on a record
// this file wrote by hand. `answered` is a file as the generated shape reads it; `table` is what
// the model drew of it, one line for each planned step and each run, which every row compares
// whole. The fault is a model that drops a task with no run; the control is the model that keeps
// the tasks with a run alone, under which every row below but `node-without-needs`, each of whose
// tasks has a run, fails at its list of tasks.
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

// The tasks of the example plan: a and b need nothing, c needs b, d needs a and c, e needs d.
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

// The plan before any run: every task of the plan is there, in the plan's order, with the tasks it
// needs and every step of it not started, though no run is recorded. A task that needs none reads
// [], which has no line of needs, where a task that needs two reads them.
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

// A and B both running: the first step of each reads running and holds the one run that started
// it, not ended; the tasks that wait for them are still there, with no run, their steps not
// started.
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

// A task whose step waits for its join (c: b is done, c's first step has no run) and one whose step
// waits for its agent (y: x holds agent k and runs, y names k and has no run) each read `not
// started` and have no run, while a runs; neither is dropped for having no run, and neither reads
// as running.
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

// A stopped while B advances: a's first step ended stopped and sent its task nowhere (the run
// carries no place it returned to), its second step not started; b's first passed and its second
// runs. The other tasks wait.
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

// A return and a new attempt of A: a's review failed and sent its task back to step 1, and a's
// implementer runs again as attempt 2 while b runs. The planned steps read the plan's own run of
// the issue: step 1 is running, and step 2 stays at the result of its newest run, failed. The runs
// keep the order they ran in.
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

// A later version that adds a task: version 2 of the plan adds f, which needs nothing, while a and b
// run. f comes last, in the plan's order, with its steps not started and no run, and the tasks of
// version 1 keep what they read.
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

// A node that records no needs: a daemon of the release before wrote the plan's tasks with no
// needs key, while both tasks run. Their needs read null, which is not [] (a task that needs
// none): the line of needs reads `Needs not recorded`, never nothing, which would say the tasks
// need none.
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
