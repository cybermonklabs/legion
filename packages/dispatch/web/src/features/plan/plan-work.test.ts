import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook, waitFor } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { type PlanItem, type PlanItems, planItemsKey } from "../../api/plan-items";
import type { StepRecord } from "../../api/types";
import { joinPlanWork, usePlanWork } from "./plan-work";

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

const shownPlan = {
  id: "plan-doc",
  versions: [
    { authors: null, created_at: "2026-08-01T00:00:00Z", named: false, number: 5, summary: null },
  ],
};

test("a task keeps all runs of its document without interpreting its item ID", () => {
  const selected = { artifact_id: "plan-doc", version: 5 };
  const former = { artifact_id: "plan-doc", version: 3 };
  const item: PlanItem = {
    block_id: "compile",
    issue: "CORE-1",
    item_id: "plan item 42",
    kind: "legion",
    plan_document: selected,
    plan_id: "p1",
    steps: [{ name: "reviewer", state: "not started", step: 1 }],
    task_id: "compile",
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
          { ...run("other-generation", "compile", "p2", former), generation: 2 },
          run("other-document", "compile", "p1", { artifact_id: "different-doc", version: 5 }),
          run("no-document", "compile"),
        ],
        task: "compile",
      },
      {
        document: former,
        needs: null,
        steps: [run("removed-task", "retired", "p1", former)],
        task: "retired",
      },
    ],
    shownPlan
  );
  expect(
    joined.byBlock.get("compile")?.runs?.rows.map(({ id, planVersion }) => [id, planVersion])
  ).toEqual([
    ["earlier", 3],
    ["current", undefined],
    ["other-generation", 3],
  ]);
  expect(joined.byBlock.get("compile")?.runs?.planned).toEqual([
    { name: "reviewer", state: "not started", step: 1 },
  ]);
  expect(joined.unmatched.map(({ rows }) => rows.map(({ id }) => id))).toEqual([
    ["other-document"],
    ["no-document"],
    ["removed-task"],
  ]);
});

test("a current document's task keeps its runs without a Legion item response", () => {
  const former = { artifact_id: shownPlan.id, version: 3 };
  const steps = [
    {
      document: former,
      needs: null,
      steps: [run("known", "compile", "past-plan", former)],
      task: "compile",
    },
  ];
  const owner: PlanItem = {
    block_id: "compile",
    issue: "CORE-1",
    item_id: "owner-42",
    kind: "owner",
    state: "done",
    title: "Compile",
  };
  for (const items of [undefined, [owner]]) {
    const joined = joinPlanWork(new Set(["compile"]), items, steps, shownPlan);
    expect(joined.byBlock.get("compile")?.item).toBe(items?.[0]);
    expect(
      joined.byBlock.get("compile")?.runs?.rows.map(({ id, planVersion }) => [id, planVersion])
    ).toEqual([["known", 3]]);
    expect(joined.unmatched).toEqual([]);
  }
});

test("a documentless default task does not acquire a run with no recorded plan", () => {
  const item: PlanItem = {
    block_id: "",
    issue: "CORE-1",
    item_id: "default item",
    kind: "legion",
    plan_id: "default-plan",
    task_id: "default",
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

test("a Legion item missing explicit identity does not claim a run by its item ID", () => {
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
        steps: [run("known-run", "default", "default-plan")],
        task: "default",
      },
    ]
  );
  expect(joined.extra[0]?.runs).toBeUndefined();
  expect(joined.unmatched[0]?.rows.map(({ id }) => id)).toEqual(["known-run"]);
});

test("a new run refreshes recorded step badges without a new task-state snapshot", async () => {
  const issue = "CORE-1";
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity } } });
  const key = legionIssueQuery(issue).queryKey;
  const live = {
    configured: false,
    issue,
    plans_revision: 0,
    project: "CORE",
    read: null,
    runs_revision: 0,
    state: null,
    task_state_revision: 0,
  };
  client.setQueryData(key, live);
  const task: PlanItem = {
    block_id: "",
    issue,
    item_id: "default item",
    kind: "legion",
    plan_id: "default-plan",
    steps: [{ name: "reviewer", state: "not started", step: 2 }],
    task_state: "running",
    task_id: "default",
    title: "default",
  };
  const items: PlanItems = {
    closed: { done: 0, dropped: 0 },
    goal: null,
    items: [task],
    latest_check_in: null,
    legion_managed: true,
  };
  client.setQueryData(planItemsKey(issue), items);
  const read = spyOn(api, "getPlanItems").mockResolvedValue({
    ...items,
    items: [{ ...task, steps: [{ name: "reviewer", state: "running", step: 2 }] }],
  });
  const runs = spyOn(api, "listSteps").mockResolvedValue({ issue, tasks: [] });
  const view = renderHook(() => usePlanWork(issue), {
    wrapper: ({ children }: { children: ReactNode }) =>
      createElement(QueryClientProvider, { client }, children),
  });
  try {
    await waitFor(() => expect(runs).toHaveBeenCalledTimes(1));
    expect(view.result.current.items.data?.items[0]?.steps?.[0]?.state).toBe("not started");
    act(() => {
      client.setQueryData(key, { ...live, runs_revision: 1 });
    });
    await waitFor(() =>
      expect(view.result.current.items.data?.items[0]?.steps?.[0]?.state).toBe("running")
    );
    expect(view.result.current.items.data?.items[0]?.task_state).toBe("running");
  } finally {
    view.unmount();
    client.clear();
    read.mockRestore();
    runs.mockRestore();
  }
});
