import { expect, test } from "bun:test";

import type { Artifact, IssueSteps, StepRecord } from "../../api/types";
import planBeforeAnyRun from "./fixtures/plan-before-any-run.json";
import { taskNeedsLine } from "./StepsTab";
import { defaultRuns, stepRecord as record } from "./step-record-fixture";
import {
  type AnsweredState,
  planRuns,
  type StepTaskRows,
  stepTasks,
  stepVariant,
} from "./steps-model";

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

const planArtifact: Artifact = {
  created_at: "2026-11-16T09:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "current-plan",
  issue_key: "CORE-1",
  kind: "doc",
  name: "plan.md",
  primary: false,
  project: "CORE",
  ref_key: "CORE-1/plan-md",
  role: "plan",
  session_id: null,
  slug: "plan-md",
  versions: [],
};
const currentPlan = { artifact_id: planArtifact.id, version: 2 };
const oldPlan = { artifact_id: "old-plan", version: 1 };
const implementer = "implementer:docs";

function planAnswer(state: AnsweredState, steps: StepRecord[]): IssueSteps {
  return {
    issue: "CORE-1",
    tasks: [
      {
        document: currentPlan,
        needs: [],
        planned: [{ name: implementer, state, step: 1 }],
        steps,
        task: "docs",
      },
    ],
  };
}

function docsRun(fields: Partial<StepRecord> & Pick<StepRecord, "id">): StepRecord {
  return record({ step: 1, task: "docs", ...fields });
}

test("planRuns keeps the current role state when a later plan reuses the task and step", () => {
  const answer = planAnswer("passed", [
    docsRun({ id: "old-unbound", result: "failed" }),
    docsRun({
      id: "old-document",
      plan_document: oldPlan,
      result: "failed",
      started_at: "2026-11-16T09:01:00Z",
    }),
    docsRun({ generation: 2, id: "started-before-registration", result: "failed" }),
    docsRun({
      generation: 2,
      id: "earlier-version",
      plan_document: { artifact_id: currentPlan.artifact_id, version: 1 },
      started_at: "2026-11-16T09:01:00Z",
    }),
    docsRun({
      generation: 2,
      id: "current-version",
      plan_document: currentPlan,
      started_at: "2026-11-16T09:02:00Z",
    }),
  ]);
  const view = planRuns(answer, planArtifact, new Set(["docs"]));

  expect(view.current.get("docs")).toMatchObject({
    needs: [],
    planned: [{ name: implementer, state: "passed", step: 1 }],
    rows: [{ id: "earlier-version", planVersion: 1 }, { id: "current-version" }],
    runsElsewhere: true,
  });
  expect(view.current.get("docs")?.rows[1]?.planVersion).toBeUndefined();
  expect(view.other).toMatchObject([
    {
      planned: [],
      rows: [
        { id: "old-unbound" },
        { id: "old-document", planVersion: 1 },
        { id: "started-before-registration" },
      ],
      task: "docs",
    },
  ]);
  expect(view.other[0]?.rows[0]?.planVersion).toBeUndefined();
  expect(view.other[0]?.rows[2]?.planVersion).toBeUndefined();
});

test("planRuns keeps a role not started when the configured generation has no runs yet", () => {
  const answer = planAnswer("not started", [
    docsRun({
      id: "old-version",
      plan_document: { artifact_id: currentPlan.artifact_id, version: 1 },
    }),
    docsRun({ generation: 2, id: "unbound" }),
  ]);
  const view = planRuns(answer, planArtifact, new Set(["docs"]));

  expect(view.current.get("docs")).toMatchObject({
    planned: [{ name: implementer, state: "not started", step: 1 }],
    rows: [{ id: "old-version", planVersion: 1 }],
  });
  expect(view.other).toMatchObject([{ rows: [{ id: "unbound" }], task: "docs" }]);
});

test("planRuns hides a state supplied only by the current generation's unbound run", () => {
  const answer = planAnswer("passed", [
    docsRun({
      id: "older-bound-run",
      plan_document: { artifact_id: currentPlan.artifact_id, version: 1 },
    }),
    docsRun({ generation: 2, id: "current-unbound-run" }),
  ]);
  const view = planRuns(answer, planArtifact, new Set(["docs"]));

  expect(view.current.get("docs")).toMatchObject({
    planned: [{ name: implementer, state: null, step: 1 }],
    rows: [{ id: "older-bound-run", planVersion: 1 }],
  });
  expect(view.other).toMatchObject([{ rows: [{ id: "current-unbound-run" }], task: "docs" }]);
});
