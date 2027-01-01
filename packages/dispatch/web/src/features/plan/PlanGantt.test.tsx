import { afterEach, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, type RenderResult, render, waitFor } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter } from "react-router-dom";

import { ApiError, api } from "../../api/client";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "../../api/types";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import type { FocusedNode } from "../issue-page/focused-node";
import { EMPTY_STATE_LINES, PLAN_WORDS, STATE_LINES } from "../issue-page/page-words";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { stepRecord } from "../steps/step-record-fixture";
import { estimateWords } from "./gantt/gantt-rows";
import { PlanGantt } from "./PlanGantt";

const PLAN: Artifact = {
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-plan",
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

const SPEC_R1 = "dispatch://CORE-1/spec#b-r1";

function taskRef(id: string): string {
  return `dispatch://CORE-1/artifact/plan-md#b-${id}`;
}

const NAMES: Readonly<Record<string, string>> = {
  [SPEC_R1]: "Every issue page shows a Plan tab.",
  [taskRef("t0")]: "Add the routes.",
  [taskRef("t1")]: "Draw the panel.\n\nWith its own words below.",
  [taskRef("t2")]: "Write the guide.",
};

function block(
  id: string,
  { needs, serves, size }: { needs?: string[]; serves?: string[]; size?: number } = {}
): ArtifactBlock {
  return {
    attributes: [
      ...(needs === undefined ? [] : [{ kind: "block[]", name: "needs", value: needs.join(" ") }]),
      ...(serves === undefined
        ? []
        : [{ kind: "block[]", name: "serves", value: serves.join(" ") }]),
      ...(size === undefined ? [] : [{ kind: "minutes", name: "size", value: size }]),
    ],
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 1,
    token: `sha256:${id}`,
    type: "plan_task",
  };
}

const BLOCKS: readonly ArtifactBlock[] = [
  block("t1", { needs: [taskRef("t0")], serves: [SPEC_R1], size: 90 }),
  block("t0", { size: 30 }),
  block("t2"),
];

const STEPS: IssueSteps = {
  issue: "CORE-1",
  tasks: [
    {
      document: null,
      needs: null,
      steps: [
        stepRecord({
          ended_at: null,
          id: "default step",
          kind: "step",
          result: "",
          role: "implementer",
          started_at: "2026-11-24T17:00:00Z",
          step: 1,
          task: "default",
          type: "implementation",
        }),
      ],
      task: "default",
    },
  ],
};

function theIssue(): IssueDetails {
  return { ...issueDetails(), artifacts: [PLAN], plan_artifact_id: PLAN.id };
}

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

type Drawn = RenderResult & {
  readonly focused: (FocusedNode | string)[];
  readonly opened: string[];
};

let restore: (() => void) | undefined;

afterEach(() => {
  restore?.();
  restore = undefined;
});

function drawPlan({
  blocks = BLOCKS,
  filter = "",
  names = "answer",
  reveal,
  steps = STEPS,
}: {
  blocks?: readonly ArtifactBlock[] | "refused";
  filter?: string;
  names?: "answer" | "refused";
  reveal?: string;
  steps?: IssueSteps | "refused";
} = {}): Drawn {
  const refused = () => new ApiError(503, { code: "UNAVAILABLE", error: "refused" });
  const getBlocks = spyOn(api, "getArtifactBlocks").mockImplementation(async () => {
    if (blocks === "refused") throw refused();
    return [...blocks];
  });
  const getNames = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => {
    if (names === "refused") throw refused();
    return {
      targets: refs.map((ref) => ({ gone: false, kind: "block", name: NAMES[ref] ?? "", ref })),
    };
  });
  const listSteps = spyOn(api, "listSteps").mockImplementation(async () => {
    if (steps === "refused") throw refused();
    return steps;
  });
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const focused: (FocusedNode | string)[] = [];
  const opened: string[] = [];
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          <PlanGantt
            filter={filter}
            issue={theIssue()}
            onOpen={(id) => opened.push(id)}
            onRowFocus={(row) => focused.push(row ?? "none")}
            reveal={reveal}
          />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    client.clear();
    getBlocks.mockRestore();
    getNames.mockRestore();
    listSteps.mockRestore();
  };
  return { ...view, focused, opened };
}

function rowKeys(view: RenderResult): string[] {
  return [...view.container.querySelectorAll<HTMLElement>("[data-plan-bar-row]")].map(
    (row) => row.dataset.planBarRow ?? ""
  );
}

function rowOf(view: RenderResult, key: string): HTMLElement {
  const row = view.container.querySelector<HTMLElement>(
    `[data-plan-bar-row="${CSS.escape(key)}"]`
  );
  if (row === null) throw new Error(`the chart drew no row ${key}`);
  return row;
}

async function drawnRows(view: RenderResult): Promise<string[]> {
  await waitFor(() => expect(rowKeys(view).length).toBeGreaterThan(0));
  return rowKeys(view);
}

test("the chart draws one row for each task of the plan document, after what it needs, each by the first line of its name, and Legion's run in the page's words", async () => {
  const view = drawPlan();
  expect(await drawnRows(view)).toEqual(["t0", "t1", "t2", "default"]);
  await waitFor(() => expect(rowOf(view, "t1").textContent).toContain("Draw the panel."));
  expect(rowOf(view, "t1").textContent).not.toContain("With its own words below.");
  expect(rowOf(view, "t0").textContent).toContain("Add the routes.");
  expect(rowOf(view, "default").textContent).toContain(PLAN_WORDS.legion_run);
  expect(rowOf(view, "t1").getAttribute("data-node-type")).toBe("plan_task");
  expect(rowOf(view, "default").getAttribute("data-node-type")).toBeNull();
});

test("a row's facts say its estimate and the names of the tasks it needs, and its third column the statements it serves", async () => {
  const view = drawPlan();
  await drawnRows(view);
  const t1 = rowOf(view, "t1");
  await waitFor(() => expect(t1.querySelector("[data-plan-need]")?.textContent).toBe("Add the routes."));
  expect(t1.querySelector("[data-plan-need]")?.getAttribute("data-plan-need")).toBe("t0");
  expect(t1.textContent).toContain(`· ${PLAN_WORDS.needs}`);
  expect(t1.textContent).toContain(estimateWords(90));
  expect(rowOf(view, "t2").textContent).toContain(PLAN_WORDS.no_estimate);
  expect(rowOf(view, "t2").querySelector("[data-plan-need]")).toBeNull();
  const serves = [...t1.querySelectorAll("[data-plan-serve]")].map((chip) => chip.textContent);
  expect(serves).toEqual(["Every issue page shows a Plan…"]);
  expect(rowOf(view, "t0").querySelectorAll("[data-plan-serve]")).toHaveLength(0);
});

test("the words filter draws only the tasks whose words hold it, whatever their case, and no Legion row", async () => {
  const held = drawPlan({ filter: "  PANEL " });
  expect(await drawnRows(held)).toEqual(["t1"]);
  restore?.();
  const deeper = drawPlan({ filter: "own words below" });
  expect(await drawnRows(deeper)).toEqual(["t1"]);
  restore?.();
  const none = drawPlan({ filter: "nothing holds this" });
  await waitFor(() =>
    expect(none.container.textContent).toContain(EMPTY_STATE_LINES.no_match)
  );
  expect(rowKeys(none)).toEqual([]);
  restore?.();
  const all = drawPlan({ filter: "" });
  expect(await drawnRows(all)).toEqual(["t0", "t1", "t2", "default"]);
  expect(all.container.textContent).not.toContain(EMPTY_STATE_LINES.no_match);
});

test("tasks that need each other are one cycle line that names each of them", async () => {
  const view = drawPlan({
    blocks: [block("t0", { needs: [taskRef("t1")] }), block("t1", { needs: [taskRef("t0")] })],
    steps: { issue: "CORE-1", tasks: [] },
  });
  const cycle = await waitFor(() => {
    const found = view.container.querySelector("[data-plan-cycle]");
    if (found === null) throw new Error("the chart drew no cycle");
    return found;
  });
  await waitFor(() => expect(cycle.textContent).toContain("Draw the panel."));
  expect(cycle.textContent).toContain(PLAN_WORDS.cycle);
  expect(cycle.textContent).toContain("Add the routes.");
});

test("the task an address names is the chart's tab stop", async () => {
  const named = drawPlan({ reveal: "t2" });
  await drawnRows(named);
  expect(rowOf(named, "t2").getAttribute("tabindex")).toBe("0");
  expect(rowOf(named, "t0").getAttribute("tabindex")).toBe("-1");
  restore?.();
  const bare = drawPlan();
  await drawnRows(bare);
  expect(rowOf(bare, "t0").getAttribute("tabindex")).toBe("0");
  expect(rowOf(bare, "t2").getAttribute("tabindex")).toBe("-1");
});

test("a task's row in focus puts the task in Details, Legion's row puts nothing, and Enter opens the task", async () => {
  const view = drawPlan();
  await drawnRows(view);
  await waitFor(() => expect(rowOf(view, "t1").textContent).toContain("Draw the panel."));
  act(() => rowOf(view, "t1").focus());
  const [first] = view.focused;
  expect(typeof first === "string" ? first : [first?.id, first?.type, first?.reference]).toEqual([
    "t1",
    "plan_task",
    taskRef("t1"),
  ]);
  expect(typeof first === "string" ? "" : first?.text).toBe(NAMES[taskRef("t1")]);
  await userEvent.keyboard("{Enter}");
  expect(view.opened).toEqual(["t1"]);
  act(() => rowOf(view, "default").focus());
  expect(view.focused.at(-1)).toBe("none");
  await userEvent.keyboard("{Enter}");
  expect(view.opened).toEqual(["t1"]);
});

test("a refused read says so: the plan's hides the rows, Legion's and the names' keep them", async () => {
  const plan = drawPlan({ blocks: "refused" });
  await waitFor(() =>
    expect(plan.container.querySelector('[data-plan-unreadable="plan"]')?.textContent).toContain(
      STATE_LINES.plan_unreadable
    )
  );
  expect(rowKeys(plan)).toEqual([]);
  restore?.();
  const steps = drawPlan({ steps: "refused" });
  await waitFor(() =>
    expect(steps.container.querySelector('[data-plan-unreadable="steps"]')?.textContent).toContain(
      STATE_LINES.steps_unreadable
    )
  );
  expect(await drawnRows(steps)).toEqual(["t0", "t1", "t2"]);
  restore?.();
  const names = drawPlan({ names: "refused" });
  await waitFor(() =>
    expect(names.container.querySelector('[data-plan-unreadable="names"]')?.textContent).toContain(
      STATE_LINES.names_unreadable
    )
  );
  expect(await drawnRows(names)).toEqual(["t0", "t1", "t2", "default"]);
  expect(rowOf(names, "t1").textContent).toContain("t1");
});
