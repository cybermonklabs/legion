import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type { IssueTimeline } from "@legion/contracts/dispatch-api-v2";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { act, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useLocation } from "react-router-dom";
import { ApiError, api } from "../../api/client";
import { issueQuery } from "../../api/queries";
import type { Artifact, ArtifactBlock, IssueDetails, IssueSteps } from "../../api/types";
import { KeymapProvider } from "../../components/KeymapProvider";
import { useKeymapScope } from "../../hooks/keymap";
import { FocusedNodeProvider, useFocusedNode } from "../issue-page/focused-node";
import { issueDetails } from "../issue-page/issue-read-fixtures";
import { EMPTY_STATE_LINES, PLAN_WORDS, PRESET_NAMES, STATE_LINES } from "../issue-page/page-words";
import { FollowingReaderActsProvider } from "../issue-page/reader-acts";
import { timelineRead, timelineTask } from "../issue-page/timeline/timeline-fixture";
import { TIMELINE_WORDS } from "../issue-page/timeline/timeline-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stepRecord } from "../steps/step-record-fixture";
import PlanPanel from "./PlanPanel";
import * as planSteps from "./plan-steps";
import type { PlanTreePage } from "./plan-tree";
import { CHILD_PLANS_UNREADABLE } from "./words";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const TASK_WORDS: Record<string, string> = {
  "dispatch://CORE-1/artifact/plan-md#b-t0": "Add the routes.",
  "dispatch://CORE-1/artifact/plan-md#b-t1": "Draw the panel.",
  "dispatch://CORE-1/spec#b-r1": "Every issue page shows a Plan tab.",
};

const PLAN: Artifact = {
  created_at: "2026-10-01T00:00:00Z",
  created_by: { id: "alice", kind: "user" },
  id: "artifact-2",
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

function task(id: string, attributes: ArtifactBlock["attributes"] = []): ArtifactBlock {
  return {
    attributes,
    from: 0,
    id,
    references: { asks: 0, comments: 0 },
    to: 4,
    token: `sha256:${id}`,
    type: "plan_task",
  };
}

const BLOCKS: readonly ArtifactBlock[] = [
  task("t1", [
    { kind: "block[]", name: "serves", value: "dispatch://CORE-1/spec#b-r1" },
    { kind: "block[]", name: "needs", value: "dispatch://CORE-1/artifact/plan-md#b-t0" },
  ]),
  task("t0", [{ kind: "number", name: "size", value: 30 }]),
];

const RUNS: IssueSteps = {
  issue: "CORE-1",
  tasks: [
    {
      document: null,
      needs: null,
      steps: [stepRecord({ id: "run-t1", task: "t1" })],
      task: "t1",
    },
    {
      document: null,
      needs: null,
      steps: [stepRecord({ id: "run-old", started_at: "2026-11-15T09:00:00Z", task: "old" })],
      task: "old",
    },
  ],
};

function withPlan(): IssueDetails {
  const issue = issueDetails();
  return { ...issue, artifacts: [...(issue.artifacts ?? []), PLAN], plan_artifact_id: PLAN.id };
}

function IssueScope() {
  useKeymapScope("issue");
  return null;
}

function Address() {
  const { hash, pathname, search } = useLocation();
  return <output data-testid="address">{`${pathname}${search}${hash}`}</output>;
}

function Facts() {
  const node = useFocusedNode();
  return (
    <output data-reference={node?.reference ?? ""} data-testid="facts" data-type={node?.type ?? ""}>
      {node?.id ?? ""}
    </output>
  );
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

function renderPanel({
  blocks = BLOCKS,
  issue = withPlan(),
  path = "/issues/CORE-1/plan",
  runs = RUNS,
  timeline: read = timelineRead([timelineTask("t0"), timelineTask("t1")]),
}: {
  blocks?: readonly ArtifactBlock[] | ApiError;
  issue?: IssueDetails;
  path?: string;
  runs?: IssueSteps;
  timeline?: IssueTimeline;
} = {}) {
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks");
  if (blocks instanceof ApiError) getArtifactBlocks.mockRejectedValue(blocks);
  else getArtifactBlocks.mockResolvedValue([...blocks]);
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => ({ gone: false, kind: "block", name: TASK_WORDS[ref] ?? "", ref })),
  }));
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(runs);
  const timeline = spyOn(api, "getIssueTimeline").mockResolvedValue(read);
  const milestones = spyOn(api, "getIssueMilestones").mockResolvedValue([]);
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <FollowingReaderActsProvider>
            <IssueScope />
            <Address />
            <FocusedNodeProvider>
              <Facts />
              <PlanPanel active issue={issue} />
            </FocusedNodeProvider>
          </FollowingReaderActsProvider>
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    getArtifactBlocks.mockRestore();
    names.mockRestore();
    listSteps.mockRestore();
    timeline.mockRestore();
    milestones.mockRestore();
  };
  return { client, getArtifactBlocks };
}

function pressed(name: string): string | null {
  return screen.getByRole("button", { name }).getAttribute("aria-pressed");
}

function stepRows(): HTMLElement[] {
  const list = document.querySelector<HTMLElement>("[data-plan-steps]");
  return list === null ? [] : [...list.querySelectorAll<HTMLElement>(":scope > li")];
}

test("a bare /plan draws the chart under one switch named Plan, and Tasks draws the steps after what they need, with nothing under either", async () => {
  const user = userEvent.setup();
  renderPanel();
  const chart = await screen.findByRole("region", { name: TIMELINE_WORDS.chart });
  expect(screen.getByRole("group", { name: PRESET_NAMES.plan })).toBeDefined();
  expect(pressed(PLAN_WORDS.chart)).toBe("true");
  expect(pressed(PLAN_WORDS.tasks)).toBe("false");
  await waitFor(() =>
    expect(
      [...chart.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["t0", "t1"])
  );
  expect(document.querySelector("[data-plan-steps]")).toBeNull();

  await user.click(screen.getByRole("button", { name: PLAN_WORDS.tasks }));
  expect(pressed(PLAN_WORDS.tasks)).toBe("true");
  expect(document.querySelector("[data-timeline]")).toBeNull();
  await waitFor(() =>
    expect(
      stepRows().map(
        (row) => row.getAttribute("data-plan-task") ?? row.getAttribute("data-plan-run-task")
      )
    ).toEqual(["t0", "t1", "old"])
  );
  const [first, second] = stepRows();
  expect(first?.querySelector("[data-plan-facts]")?.textContent).toBe("30m");
  const facts = second?.querySelector("[data-plan-facts]");
  await waitFor(() => expect(facts?.textContent).toBe("No estimate· needsAdd the routes."));
  expect(facts?.querySelector("[data-plan-need]")?.getAttribute("data-plan-need")).toBe(
    "plan-md#b-t0"
  );
  const row = within(second ?? document.body);
  expect(row.getByRole("link", { name: "Draw the panel." }).getAttribute("href")).toBe(
    "/issues/CORE-1/artifacts/plan-md#b-t1"
  );
  expect(
    (await row.findByRole("link", { name: "Every issue page shows a Plan tab." })).getAttribute(
      "href"
    )
  ).toBe("/issues/CORE-1/spec#b-r1");
  expect(row.getByRole("button", { name: "Steps and runs" }).getAttribute("aria-expanded")).toBe(
    "false"
  );
  expect(screen.queryByRole("table")).toBeNull();
});

test("a focused chart row sends its plan task to Details, arrows move it without drawing the plan again, and leaving the chart takes it back", async () => {
  const user = userEvent.setup();
  renderPanel();
  const chart = await screen.findByRole("region", { name: TIMELINE_WORDS.chart });
  const row = (key: string) => {
    const found = chart.querySelector<HTMLElement>(`[data-timeline-task="${key}"]`);
    if (found === null) throw new Error(`the chart draws no row for ${key}`);
    return found;
  };
  await waitFor(() => expect(row("t1").getAttribute("data-node-id")).toBe("plan-md#b-t1"));
  const facts = screen.getByTestId("facts");
  await waitFor(() => expect(document.activeElement).toBe(row("t0")));
  expect(facts.textContent).toBe("plan-md#b-t0");
  expect(facts.getAttribute("data-type")).toBe("plan_task");
  expect(facts.getAttribute("data-reference")).toBe("dispatch://CORE-1/artifact/plan-md#b-t0");
  const draws = spyOn(planSteps, "usePlanSteps");
  try {
    await user.keyboard("{ArrowDown}");
    expect(document.activeElement).toBe(row("t1"));
    expect(facts.textContent).toBe("plan-md#b-t1");
    expect(facts.getAttribute("data-reference")).toBe("dispatch://CORE-1/artifact/plan-md#b-t1");
    expect(draws).not.toHaveBeenCalled();
  } finally {
    draws.mockRestore();
  }
  act(() => screen.getByRole("button", { name: PLAN_WORDS.tasks }).focus());
  expect(facts.textContent).toBe("");
});

test("?task= opens the steps with the addressed task's runs open and the others shut", async () => {
  renderPanel({ path: "/issues/CORE-1/plan?task=t1" });
  await waitFor(() => expect(pressed(PLAN_WORDS.tasks)).toBe("true"));
  expect(await screen.findByRole("table", { name: "Steps of task t1" })).toBeDefined();
  const opened = stepRows().filter(
    (row) =>
      row.querySelector("[data-plan-runs] [aria-expanded]")?.getAttribute("aria-expanded") ===
      "true"
  );
  expect(opened.map((row) => row.getAttribute("data-plan-task"))).toEqual(["t1"]);
  expect(screen.queryByRole("table", { name: "Steps of task old" })).toBeNull();
});

test("a task whose runs name no plan document draws them in its open fold with no line that it has not run", async () => {
  renderPanel({ path: "/issues/CORE-1/plan?task=t1" });
  const table = await screen.findByRole("table", { name: "Steps of task t1" });
  const row = stepRows().find((one) => one.getAttribute("data-plan-task") === "t1");
  expect(row?.contains(table)).toBe(true);
  expect(within(table).getAllByRole("row")).toHaveLength(2);
  expect(row?.textContent).not.toContain("No step of task t1 has run yet.");
  expect(row?.textContent).not.toContain("Other task runs");
});

test("/steps opens the steps with the newest run's task open, and a task the plan does not hold is a row of its own", async () => {
  renderPanel({ path: "/issues/CORE-1/steps" });
  await waitFor(() => expect(pressed(PLAN_WORDS.tasks)).toBe("true"));
  expect(await screen.findByRole("table", { name: "Steps of task t1" })).toBeDefined();
  expect(screen.queryByRole("table", { name: "Steps of task old" })).toBeNull();
  const old = stepRows().find((row) => row.getAttribute("data-plan-run-task") === "old");
  expect(old?.textContent).toContain("old");
});

test("?q= that keeps no task says so in the chart and in the steps", async () => {
  const user = userEvent.setup();
  renderPanel({ path: "/issues/CORE-1/plan?q=NOTHING-HOLDS-THIS" });
  expect(await screen.findByText(EMPTY_STATE_LINES.no_match)).toBeDefined();
  expect(document.querySelector("[data-timeline]")).toBeNull();
  await user.click(screen.getByRole("button", { name: PLAN_WORDS.tasks }));
  expect(screen.getByText(EMPTY_STATE_LINES.no_match)).toBeDefined();
  expect(stepRows()).toEqual([]);
});

test("?q= keeps the tasks that hold its words, at the places the whole plan gives them", async () => {
  const user = userEvent.setup();
  renderPanel({ path: "/issues/CORE-1/plan?q=panel" });
  await waitFor(() =>
    expect(
      [...document.querySelectorAll("[data-timeline-task]")].map((row) =>
        row.getAttribute("data-timeline-task")
      )
    ).toEqual(["t1"])
  );
  await user.click(screen.getByRole("button", { name: PLAN_WORDS.tasks }));
  expect(stepRows().map((row) => row.getAttribute("data-plan-task"))).toEqual(["t1"]);
});

test("?task= keeps its step, or the run of a task the plan does not hold, with its runs open where ?q= keeps nothing, and the address keeps ?q=", async () => {
  for (const name of ["t1", "old"]) {
    restore?.();
    const path = `/issues/CORE-1/plan?task=${name}&q=NOTHING-HOLDS-THIS`;
    renderPanel({ path });
    await waitFor(() => expect(pressed(PLAN_WORDS.tasks)).toBe("true"));
    expect(await screen.findByRole("table", { name: `Steps of task ${name}` })).toBeDefined();
    expect(
      stepRows().map(
        (row) => row.getAttribute("data-plan-task") ?? row.getAttribute("data-plan-run-task")
      )
    ).toEqual([name]);
    expect(screen.getByTestId("address").textContent).toBe(path);
  }
});

test("an issue with no plan task and no run says so, with no switch", async () => {
  renderPanel({
    blocks: [],
    issue: issueDetails(),
    runs: { issue: "CORE-1", tasks: [] },
    timeline: timelineRead([]),
  });
  expect(await screen.findByText(EMPTY_STATE_LINES.plan)).toBeDefined();
  expect(screen.queryByRole("group", { name: PRESET_NAMES.plan })).toBeNull();
  expect(document.querySelector("[data-timeline-finish]")).toBeNull();
});

test("an open issue past its due day with no plan task and no chart says it is late", async () => {
  renderPanel({
    blocks: [],
    issue: issueDetails(),
    runs: { issue: "CORE-1", tasks: [] },
    timeline: timelineRead([], { due_date: "2020-01-15" }),
  });
  expect(await screen.findByText(EMPTY_STATE_LINES.plan)).toBeDefined();
  expect(document.querySelector("[data-timeline]")).toBeNull();
  expect(document.querySelector("[data-timeline-finish]")?.textContent).toContain("2020");
});

test("a refused first read of the plan's blocks says so with Retry, and draws no switch", async () => {
  const { getArtifactBlocks } = renderPanel({
    blocks: new ApiError(500, { code: "INTERNAL", error: "The plan is not there." }),
  });
  expect(await screen.findByText(STATE_LINES.plan_unreadable)).toBeDefined();
  expect(screen.queryByRole("group", { name: PRESET_NAMES.plan })).toBeNull();
  getArtifactBlocks.mockResolvedValue([...BLOCKS]);
  await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
  await waitFor(() => expect(pressed(PLAN_WORDS.chart)).toBe("true"));
  expect(screen.queryByText(STATE_LINES.plan_unreadable)).toBeNull();
});

test("a refused read of the children's plans keeps the plan's own tasks, says the child plans could not be loaded with Retry, and never that the issue holds nothing", async () => {
  for (const blocks of [[], BLOCKS]) {
    restore?.();
    let refusals = 3;
    const original = api.get.bind(api);
    const get = spyOn(api, "get").mockImplementation(((path: string, ...rest: unknown[]) => {
      if (path !== "/api/v2/issues/{key}/tree") {
        return (original as (...args: unknown[]) => unknown)(path, ...rest);
      }
      if (refusals-- > 0) {
        return Promise.reject(new ApiError(403, { code: "FORBIDDEN", error: "Not yours." }));
      }
      const child: PlanTreePage = { cursor: null, nodes: [], tuples: [] };
      return Promise.resolve(child);
    }) as typeof api.get);
    try {
      const issue = {
        ...withPlan(),
        children: [{ key: "CORE-2" }] as unknown as IssueDetails["children"],
      };
      const { client } = renderPanel({
        blocks,
        issue,
        runs: { issue: "CORE-1", tasks: [] },
        ...(blocks.length === 0 ? { timeline: timelineRead([]) } : {}),
      });
      act(() => {
        client.setQueryData(issueQuery("CORE-1").queryKey, issue);
      });
      expect(await screen.findByText(CHILD_PLANS_UNREADABLE)).toBeDefined();
      expect(screen.queryByText(EMPTY_STATE_LINES.plan)).toBeNull();
      if (blocks.length > 0) {
        expect(pressed(PLAN_WORDS.chart)).toBe("true");
      }
      await userEvent.setup().click(screen.getByRole("button", { name: "Retry" }));
      await waitFor(() => expect(screen.queryByText(CHILD_PLANS_UNREADABLE)).toBeNull());
      if (blocks.length === 0) {
        expect(await screen.findByText(EMPTY_STATE_LINES.plan)).toBeDefined();
      }
    } finally {
      get.mockRestore();
    }
  }
});
