import { expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, renderHook } from "@testing-library/react";
import { createElement, type ReactNode } from "react";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { installFakeLiveSockets, snapshotFrame } from "../../__tests__/live-socket-harness";
import { api } from "../../api/client";
import { legionIssueQuery } from "../../api/legion-issue";
import { liveSocketFor } from "../../api/live-socket";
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
        needs: ["prepare"],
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
  expect(joined.byBlock.get("compile")?.runs?.recordedTask?.needs).toEqual(["prepare"]);
  expect(joined.unmatched.map(({ rows }) => rows.map(({ id }) => id))).toEqual([
    ["other-document"],
    ["no-document"],
    ["removed-task"],
  ]);
});

const replacementPlan = {
  id: "replacement",
  versions: shownPlan.versions.map((version) => ({ ...version, number: 3 })),
};

test.each([
  ["no blocks", [], shownPlan, false],
  ["a different block", ["retained"], shownPlan, false],
  ["no displayed document", [], undefined, false],
  ["a replacement document without the block", ["retained"], replacementPlan, false],
  ["a replacement document with the same block ID", ["compile"], replacementPlan, true],
] as const)(
  "Plan keeps the selected Legion document's runs (%s)",
  (_shape, blocks, displayed, inPlanRow) => {
    const selected = { artifact_id: shownPlan.id, version: 5 };
    const earlier = { artifact_id: shownPlan.id, version: 3 };
    const other = { artifact_id: "other-plan", version: 3 };
    const replacementRuns =
      displayed === replacementPlan
        ? [
            run("displayed-document", "compile", "p3", {
              artifact_id: replacementPlan.id,
              version: 3,
            }),
          ]
        : [];
    const item: PlanItem = {
      block_id: "compile",
      issue: "CORE-1",
      item_id: "unshown-item",
      kind: "legion",
      plan_document: selected,
      plan_id: "p1",
      task_id: "compile",
      title: "Compile",
      steps: [{ name: "implementer", state: "passed", step: 1 }],
    };
    const joined = joinPlanWork(
      new Set<string>(blocks),
      [item],
      [
        {
          document: selected,
          needs: ["setup"],
          steps: [
            run("same-document", "compile", "earlier-plan", earlier),
            run("selected-version", "compile", "p1", selected),
            run("different-document", "compile", "p1", other),
            ...replacementRuns,
          ],
          task: "compile",
        },
      ],
      displayed
    );
    expect(joined.byBlock.size).toBe(inPlanRow ? 1 : 0);
    expect(joined.extra).toHaveLength(inPlanRow ? 0 : 1);
    const row = inPlanRow ? joined.byBlock.get("compile") : joined.extra[0];
    expect(row?.item).toBe(item);
    expect(row?.runs?.rows.map(({ id, planVersion }) => [id, planVersion])).toEqual([
      ["same-document", 3],
      ["selected-version", undefined],
      ...(inPlanRow ? [["displayed-document", undefined]] : []),
    ]);
    expect(row?.runs?.recordedTask?.needs).toEqual(["setup"]);
    expect(joined.unmatched.at(-1)?.recordedTask).toBeUndefined();
    expect(joined.unmatched.map(({ rows }) => rows.map(({ id }) => id))).toEqual([
      ["different-document"],
      ...(!inPlanRow && replacementRuns.length ? [["displayed-document"]] : []),
    ]);
  }
);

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

test("a recorded task without a run or item keeps its selected plan's needs", () => {
  const joined = joinPlanWork(
    new Set(["compile"]),
    undefined,
    [
      {
        document: { artifact_id: shownPlan.id, version: 3 },
        needs: null,
        planned: [{ name: "reviewer", state: "not started", step: 1 }],
        steps: [],
        task: "compile",
      },
    ],
    shownPlan
  );
  const runs = joined.byBlock.get("compile")?.runs;
  expect(runs?.recordedTask?.needs).toBeNull();
  expect(runs?.planned).toEqual([{ name: "reviewer", state: "not started", step: 1 }]);
  expect(runs?.rows).toEqual([]);
});

test("a run of the displayed plan does not take needs from a different selected document", () => {
  const displayed = { artifact_id: shownPlan.id, version: 5 };
  const joined = joinPlanWork(
    new Set(["compile"]),
    undefined,
    [
      {
        document: { artifact_id: "other-document", version: 5 },
        needs: ["unrelated"],
        steps: [run("known", "compile", "past-plan", displayed)],
        task: "compile",
      },
    ],
    shownPlan
  );
  expect(joined.byBlock.get("compile")?.runs?.rows.map(({ id }) => id)).toEqual(["known"]);
  expect(joined.byBlock.get("compile")?.runs?.recordedTask).toBeUndefined();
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
        needs: [],
        planned: [{ name: "implementer", state: "passed", step: 1 }],
        steps: [run("unplanned", "default"), run("matched", "default", "default-plan")],
        task: "default",
      },
    ]
  );
  expect(joined.extra[0]?.runs?.rows.map(({ id }) => id)).toEqual(["matched"]);
  expect(joined.extra[0]?.runs?.recordedTask?.needs).toEqual([]);
  expect(joined.unmatched[0]?.rows.map(({ id }) => id)).toEqual(["unplanned"]);
  expect(joined.unmatched[0]?.recordedTask).toBeUndefined();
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

test.each([
  ["runs_revision", false],
  ["plans_revision", false],
  ["task_state_revision", false],
  ["task_state_revision", true],
] as const)(
  "opening Plan reads once at a nonzero baseline and follows a later %s (cached items: %s)",
  async (revision, cachedItems) => {
    await onFakeClock(async () => {
      const issue = "CORE-1";
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      const key = legionIssueQuery(issue).queryKey;
      const live = {
        configured: false,
        issue,
        plans_revision: 4,
        project: "CORE",
        read: null,
        runs_revision: 8,
        state: null,
        task_state_revision: 3,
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
      if (cachedItems) {
        client.setQueryDefaults(planItemsKey(issue), { staleTime: Infinity });
        client.setQueryData(planItemsKey(issue), {
          ...items,
          items: [{ ...task, task_state: "passed" }],
        });
      }
      const read = spyOn(api, "getPlanItems").mockResolvedValue(items);
      const runs = spyOn(api, "listSteps").mockResolvedValue({ issue, tasks: [] });
      const view = renderHook(() => usePlanWork(issue), {
        wrapper: ({ children }: { children: ReactNode }) =>
          createElement(QueryClientProvider, { client }, children),
      });
      try {
        // Cross the one-second refresh throttle but not the first scheduled two-second catch-up.
        await tick(1_100, 100);
        expect(read).toHaveBeenCalledTimes(1);
        expect(runs).toHaveBeenCalledTimes(1);
        expect(view.result.current.items.data?.items[0]?.steps?.[0]?.state).toBe("not started");
        expect(view.result.current.steps.data?.tasks).toEqual([]);

        read.mockResolvedValue({
          ...items,
          items: [{ ...task, steps: [{ name: "reviewer", state: "running", step: 2 }] }],
        });
        runs.mockResolvedValue({
          issue,
          tasks: [{ document: null, needs: [], steps: [run("new", "default")], task: "default" }],
        });
        act(() => {
          client.setQueryData(key, { ...live, [revision]: live[revision] + 1 });
        });
        await tick(10, 1);

        expect(read).toHaveBeenCalledTimes(2);
        expect(view.result.current.items.data?.items[0]?.steps?.[0]?.state).toBe("running");
        expect(view.result.current.items.data?.items[0]?.task_state).toBe("running");
        if (revision === "task_state_revision") {
          expect(runs).toHaveBeenCalledTimes(1);
          expect(view.result.current.steps.data?.tasks).toEqual([]);
        } else {
          expect(runs).toHaveBeenCalledTimes(2);
          expect(view.result.current.tasks[0]?.steps?.[0]?.id).toBe("new");
        }
      } finally {
        view.unmount();
        client.clear();
        read.mockRestore();
        runs.mockRestore();
      }
    });
  }
);

test("a delayed first live task revision refreshes items after their initial read", async () => {
  await onFakeClock(async () => {
    const issue = "CORE-1";
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const sockets = installFakeLiveSockets();
    const task: PlanItem = {
      block_id: "",
      issue,
      item_id: "default item",
      kind: "legion",
      task_id: "default",
      task_state: "passed",
      title: "Default",
    };
    const items: PlanItems = {
      closed: { done: 0, dropped: 0 },
      goal: null,
      items: [task],
      latest_check_in: null,
      legion_managed: true,
    };
    const read = spyOn(api, "getPlanItems").mockResolvedValue(items);
    const runs = spyOn(api, "listSteps").mockResolvedValue({ issue, tasks: [] });
    const view = renderHook(() => usePlanWork(issue), {
      wrapper: ({ children }: { children: ReactNode }) =>
        createElement(QueryClientProvider, { client }, children),
    });
    try {
      await tick(0);
      expect(read).toHaveBeenCalledTimes(1);
      expect(view.result.current.items.data?.items[0]?.task_state).toBe("passed");
      read.mockResolvedValue({ ...items, items: [{ ...task, task_state: "done" }] });
      const socket = sockets.latest();
      act(() => socket.open());
      const frame = socket.subscribed("legion_issue");
      act(() =>
        socket.receive(
          snapshotFrame(frame.sub, {
            configured: true,
            issue,
            plans_revision: 0,
            project: "CORE",
            read: null,
            runs_revision: 0,
            state: null,
            task_state_revision: 1,
          })
        )
      );
      await tick(1_100, 100);
      expect(view.result.current.items.data?.items[0]?.task_state).toBe("done");
      expect(read).toHaveBeenCalledTimes(2);
      expect(runs).toHaveBeenCalledTimes(1);
    } finally {
      view.unmount();
      liveSocketFor(client).close();
      client.clear();
      sockets.restore();
      read.mockRestore();
      runs.mockRestore();
    }
  });
});
