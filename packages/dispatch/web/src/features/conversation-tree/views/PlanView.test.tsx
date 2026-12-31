import { afterEach, beforeAll, beforeEach, expect, test } from "bun:test";
import { waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";

import type { IssueSteps, StepRecord } from "../../../api/types";
import { warmMarkdownRenderer } from "../../refs/markdown-engine";
import { stepRecord } from "../../steps/step-record-fixture";
import { type StepTaskRows, stepTaskRows } from "../../steps/steps-model";
import { branchSuperseded } from "../tree-fixtures";
import {
  type DrawnView,
  drawView,
  LONG_REQUIREMENT,
  refuseReads,
  stepHref,
  VIEW_IDS,
  VIEW_ROWS,
  viewNodes,
  viewStep,
  wordsOf as words,
} from "./view-fixtures";
import { VIEW_WORDS } from "./view-words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

let restore = (): void => {};
beforeEach(() => {
  restore = refuseReads();
});
afterEach(() => restore());

const LONG_STEP =
  "Draw each requirement with the steps that serve it.\n\nThe written plan stays below them, whole: its tables, its charts and its last sentence.";

const PLAN = [
  viewStep("t-rows", LONG_STEP, [VIEW_IDS.r1, VIEW_IDS.r2]),
  viewStep("t-lint", "Refuse a check that cannot fail.", [VIEW_IDS.r4]),
];

type Planned = NonNullable<NonNullable<IssueSteps["tasks"]>[number]["planned"]>[number]["state"];

function runsOf(states: readonly Planned[], ...runs: readonly Partial<StepRecord>[]): StepTaskRows {
  return stepTaskRows(
    {
      document: null,
      needs: null,
      planned: states.map((state, index) => ({
        name: `Step ${index + 1}`,
        state,
        step: index + 1,
      })),
      steps: runs.map((run, index) => stepRecord({ id: `run-${index}`, ...run })),
      task: "t-rows",
    },
    new Set()
  );
}

function stepsUnder(view: DrawnView, requirement: string): readonly string[] {
  return view.ids("data-view-step", view.part("data-view-requirement", requirement));
}

test("the plan draws each standing requirement in the tree's order with its words whole, and under it each step that serves it with the step's words whole", async () => {
  const view = drawView("plan", { steps: PLAN });
  try {
    expect(view.ids("data-view-requirement")).toEqual([
      VIEW_ROWS.r1,
      VIEW_ROWS.r2,
      VIEW_ROWS.r3,
      VIEW_ROWS.r4,
    ]);
    expect(stepsUnder(view, VIEW_ROWS.r1)).toEqual(["t-rows"]);
    expect(stepsUnder(view, VIEW_ROWS.r2)).toEqual(["t-rows"]);
    expect(stepsUnder(view, VIEW_ROWS.r4)).toEqual(["t-lint"]);
    const requirement = view.part("data-view-requirement", VIEW_ROWS.r1);
    for (const paragraph of [...LONG_REQUIREMENT.split("\n\n"), ...LONG_STEP.split("\n\n")]) {
      await waitFor(() => expect(words(requirement)).toContain(paragraph));
    }
  } finally {
    view.unmount();
  }
});

test("a requirement that no step serves says so, and one with a step does not", () => {
  const view = drawView("plan", { steps: PLAN });
  try {
    const bare = view.part("data-view-requirement", VIEW_ROWS.r3);
    expect(stepsUnder(view, VIEW_ROWS.r3)).toEqual([]);
    expect(bare.querySelector("[data-view-no-step]")?.textContent).toBe("No step yet");
    for (const id of [VIEW_ROWS.r1, VIEW_ROWS.r2, VIEW_ROWS.r4]) {
      expect(
        view.part("data-view-requirement", id).querySelector("[data-view-no-step]")
      ).toBeNull();
    }
  } finally {
    view.unmount();
  }
});

test("a step's link names the step and opens it in the plan, and a requirement's opens its row in the conversation", async () => {
  const view = drawView("plan", { steps: PLAN });
  try {
    const user = userEvent.setup();
    const link = view
      .part("data-view-requirement", VIEW_ROWS.r4)
      .querySelector<HTMLAnchorElement>('a[data-view-open-step="t-lint"]');
    if (link === null) throw new Error("the step has no link to its place in the plan");
    expect(link.getAttribute("href")).toBe(stepHref("t-lint"));
    expect(link.getAttribute("aria-label")).toBe(
      VIEW_WORDS.openStep("Refuse a check that cannot fail.")
    );
    await user.click(link);
    expect(view.openedSteps).toEqual(["t-lint"]);
    expect(view.opened).toEqual([]);
    await user.click(view.part("data-view-open", VIEW_ROWS.r4));
    expect(view.opened).toEqual([VIEW_ROWS.r4]);
    expect(view.openedSteps).toEqual(["t-lint"]);
  } finally {
    view.unmount();
  }
});

test("a step says the state of its newest run, says passed only once every planned step has, and says nothing before a run", () => {
  const cases: readonly [string, StepTaskRows | undefined, string | undefined][] = [
    ["runs not read", undefined, undefined],
    ["no run yet", runsOf(["not started"]), undefined],
    ["running after a failure", runsOf([], { result: "failed" }, { result: "" }), "running"],
    ["failed after a pass", runsOf(["passed", "failed"], {}, { result: "failed" }), "failed"],
    ["stopped", runsOf([], { result: "stopped" }), "stopped"],
    ["one of three passed", runsOf(["passed", "not started", "not started"], {}), "1 of 3 passed"],
    ["every planned step passed", runsOf(["passed", "passed"], {}, {}), "passed"],
    ["passed, with no planned steps recorded", runsOf([], {}), "passed"],
  ];
  for (const [name, runs, said] of cases) {
    const view = drawView("plan", {
      steps: [viewStep("t-rows", "Draw the rows.", [VIEW_IDS.r1], runs)],
    });
    try {
      const state = view.part("data-view-step", "t-rows").querySelector("[data-view-step-state]");
      expect(state?.textContent, name).toBe(said);
      expect(state?.classList.contains("text-page-failed") ?? false, name).toBe(said === "failed");
    } finally {
      view.unmount();
    }
  }
});

test("a plan whose steps serve no standing requirement of the tree draws nothing at all, not an empty box", () => {
  for (const steps of [undefined, [], [viewStep("t-gone", "Draw a table.", [VIEW_IDS.rGone])]]) {
    const view = drawView("plan", { steps });
    try {
      expect(view.container.innerHTML).toBe("");
    } finally {
      view.unmount();
    }
  }
});

test("a requirement in a superseded branch waits in the plan while the mark waits, and leaves the plan with its steps once the mark holds", () => {
  const branch = [
    VIEW_IDS.q1,
    VIEW_IDS.r1,
    VIEW_IDS.c1,
    VIEW_IDS.r2,
    VIEW_IDS.rGone,
    VIEW_IDS.reply,
  ];
  const waitsIn = (view: DrawnView, id: string) =>
    view.part("data-view-requirement", id).querySelector("[data-view-waits]")?.textContent;
  const before = drawView("plan", { steps: PLAN });
  expect(waitsIn(before, VIEW_ROWS.r2)).toBeUndefined();
  before.unmount();
  const waits = drawView("plan", { nodes: branchSuperseded(viewNodes(), branch), steps: PLAN });
  try {
    expect(waitsIn(waits, VIEW_ROWS.r2)).toBe(VIEW_WORDS.waits);
    expect(stepsUnder(waits, VIEW_ROWS.r2)).toEqual(["t-rows"]);
  } finally {
    waits.unmount();
  }
  const holds = drawView("plan", {
    nodes: branchSuperseded(viewNodes(), branch, { state: "settled" }),
    steps: PLAN,
  });
  try {
    expect(holds.ids("data-view-requirement")).toEqual([VIEW_ROWS.r3, VIEW_ROWS.r4]);
    expect(holds.ids("data-view-step")).toEqual(["t-lint"]);
  } finally {
    holds.unmount();
  }
});
