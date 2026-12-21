import { expect, test } from "bun:test";

import type { PlanItem } from "../../api/plan-items";
import type { StepRecord } from "../../api/types";
import { joinPlanWork } from "./plan-work";

function run(
  id: string,
  task: string,
  planId?: string,
  document: StepRecord["plan_document"] = null
): StepRecord {
  return {
    agent: "",
    answers: null,
    attempt: 1,
    ended_at: null,
    experiment: null,
    fix_check: null,
    generation: 1,
    id,
    issue: "CORE-1",
    kind: "step",
    model: "",
    plan_document: document,
    ...(planId === undefined ? {} : { plan_id: planId }),
    profile: null,
    pull_request: null,
    rating: null,
    rating_reason: null,
    repo: null,
    report: null,
    result: "",
    returned_to: null,
    role: "implementer",
    session: "",
    set_model: "",
    start_commit: null,
    end_commit: null,
    started_at: null,
    step: 1,
    task,
    type: "",
    variant: null,
  };
}

test("a task shows runs of its selected plan version, not just runs with its name", () => {
  const selected = { artifact_id: "plan-doc", version: 5 };
  const former = { artifact_id: "plan-doc", version: 3 };
  const item: PlanItem = {
    block_id: "compile",
    issue: "CORE-1",
    item_id: "p1/compile",
    kind: "legion",
    plan_document: selected,
    steps: [{ name: "reviewer", state: "not started", step: 1 }],
    title: "Compile",
  };
  const joined = joinPlanWork(
    new Set(["compile"]),
    [item],
    [
      {
        document: former,
        needs: null,
        planned: [{ name: "implementer", state: "passed", step: 1 }],
        steps: [
          run("earlier", "compile", "p1", former),
          run("current", "compile", "p1", selected),
          run("other", "compile", "p2", selected),
        ],
        task: "compile",
      },
    ]
  );
  expect(joined.byBlock.get("compile")?.runs?.rows.map(({ id }) => id)).toEqual(["current"]);
  expect(joined.byBlock.get("compile")?.runs?.planned).toEqual([
    { name: "reviewer", state: "not started", step: 1 },
  ]);
  expect(joined.unmatched.map(({ rows }) => rows.map(({ id }) => id))).toEqual([
    ["earlier"],
    ["other"],
  ]);
});

test("a documentless default task does not acquire a run with no recorded plan", () => {
  const item: PlanItem = {
    block_id: "",
    issue: "CORE-1",
    item_id: "default-plan/default",
    kind: "legion",
    title: "default",
  };
  const joined = joinPlanWork(
    new Set(),
    [item],
    [
      {
        document: null,
        needs: null,
        steps: [run("unplanned", "default"), run("matched", "default", "default-plan")],
        task: "default",
      },
    ]
  );
  expect(joined.extra[0]?.runs?.rows.map(({ id }) => id)).toEqual(["matched"]);
  expect(joined.unmatched[0]?.rows.map(({ id }) => id)).toEqual(["unplanned"]);
});
