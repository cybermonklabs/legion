import { afterEach, beforeAll, expect, mock, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot dispatch wheel or scroll events.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import type { ReactNode } from "react";
import { MemoryRouter, useLocation, useNavigate } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import {
  artifactBlocksQuery,
  issueQuery,
  issueStepsQuery,
  issueTimelineQuery,
} from "../../api/queries";
import type {
  Artifact,
  ArtifactApproval,
  ArtifactBlock,
  GraphReferences,
  IssueDetails,
  IssueSteps,
  IssueTimeline,
} from "../../api/types";
import { theReaderIsScrolling } from "../doc/readers-scroll";
import { issueDetails } from "../issue-page/decisions-filter/decisions-fixtures";
import { PLAN_WORDS } from "../issue-page/page-words";
import {
  childIssue,
  pullRequest,
  childTask as timelineChildTask,
  timelineDocument,
  timelineRead,
  timelineTask,
} from "../issue-page/timeline/timeline-fixture";
import { TIMELINE_WORDS } from "../issue-page/timeline/timeline-words";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { KeymapProvider } from "../shell/KeymapProvider";
import { useKeymapScope } from "../shell/keymap";
import { stepRecord } from "../steps/step-record-fixture";
import { PlanTab } from "./PlanTab";
import type { PlanTreePage } from "./plan-tree";

beforeAll(async () => {
  await warmMarkdownRenderer();
});

const BLOCK_TEXT: Record<string, string> = {
  "dispatch://CORE-1/artifact/plan-md#b-t0": "Add the routes.",
  "dispatch://CORE-1/artifact/plan-md#b-t1": "Draw the panel.",
  "dispatch://CORE-1/spec#b-r1": "Every issue page shows a Plan tab.",
};

function references(reference: string): GraphReferences {
  return {
    edges: [],
    node: graphNode({
      block_id: reference.split("#b-")[1] ?? "",
      id: reference.slice("dispatch://".length),
      issue_key: "CORE-1",
      kind: "block",
      ref: reference,
      text: BLOCK_TEXT[reference] ?? "",
    }),
  };
}

function plan(approval?: ArtifactApproval): Artifact {
  return {
    created_at: "2026-10-01T00:00:00Z",
    created_by: { id: "alice", kind: "user" },
    id: "artifact-2",
    issue_key: "CORE-1",
    kind: "doc",
    name: "plan.md",
    primary: false,
    project: "CORE",
    role: "plan",
    ref_key: "CORE-1/plan-md",
    session_id: null,
    slug: "plan-md",
    versions: [],
    ...(approval === undefined ? {} : { approval }),
  };
}

const blocks: ArtifactBlock[] = [
  {
    from: 0,
    id: "p1",
    references: { asks: 0, comments: 0 },
    to: 4,
    token: "sha256:p1",
    type: "paragraph",
  },
  {
    attributes: [
      { kind: "block[]", name: "serves", value: "dispatch://CORE-1/spec#b-r1" },
      { kind: "block[]", name: "needs", value: "dispatch://CORE-1/artifact/plan-md#b-t0" },
    ],
    from: 5,
    id: "t1",
    references: { asks: 0, comments: 0 },
    to: 9,
    token: "sha256:t1",
    type: "plan_task",
  },
];

interface TabOptions {
  readonly children?: ReactNode;
  readonly issue?: IssueDetails;
  readonly onOpenStep?: (stepId: string) => void;
  readonly timeline?: IssueTimeline | Promise<IssueTimeline> | (() => Promise<IssueTimeline>);
  readonly tree?: readonly (PlanTreePage | Promise<PlanTreePage>)[];
}

const TREE_PATH = "/api/v2/issues/{key}/tree";

function renderTab(
  artifact: Artifact | undefined,
  artifactBlocks: readonly ArtifactBlock[] | ApiError = blocks,
  path = "/",
  navigation = false,
  { children, issue, onOpenStep, timeline = timelineRead(), tree = [] }: TabOptions = {}
) {
  const original = api.get.bind(api);
  let page = 0;
  const get = spyOn(api, "get").mockImplementation(((path: string, ...rest: unknown[]) =>
    path === TREE_PATH
      ? Promise.resolve(tree[page++] ?? { cursor: null, nodes: [], tuples: [] })
      : (original as (...args: unknown[]) => unknown)(path, ...rest)) as typeof api.get);
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks");
  if (artifactBlocks instanceof ApiError) getArtifactBlocks.mockRejectedValue(artifactBlocks);
  else getArtifactBlocks.mockResolvedValue([...artifactBlocks]);
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (reference: string) =>
    references(reference)
  );
  const names = spyOn(api, "getReferenceTargets").mockImplementation(async (refs) => ({
    targets: refs.map((ref) => ({
      ref,
      kind: "block",
      name: BLOCK_TEXT[ref] ?? (ref.endsWith("#b-gone") ? "Gone block's old title" : ""),
      gone: ref.endsWith("#b-gone"),
    })),
  }));
  const getIssueTimeline = spyOn(api, "getIssueTimeline").mockImplementation(() =>
    typeof timeline === "function" ? timeline() : Promise.resolve(timeline)
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  if (issue !== undefined) client.setQueryData(issueQuery("CORE-1").queryKey, issue);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <KeymapProvider>
          <IssueScope />
          {navigation ? <TestNavigation /> : null}
          <PlanTab
            artifact={artifact}
            documentHasWords
            issueKey="CORE-1"
            {...(onOpenStep === undefined ? {} : { onOpenStep })}
          >
            {children}
          </PlanTab>
          <Address />
        </KeymapProvider>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    get.mockRestore();
    getIssueTimeline.mockRestore();
    names.mockRestore();
    getReferences.mockRestore();
    getArtifactBlocks.mockRestore();
  };
  return { client, get, getArtifactBlocks, getIssueTimeline, getReferences, names };
}

function IssueScope(): ReactNode {
  useKeymapScope("issue");
  return null;
}

function Address(): ReactNode {
  const { hash, pathname, search } = useLocation();
  return <output data-testid="address">{`${pathname}${search}${hash}`}</output>;
}

function TestNavigation() {
  const navigate = useNavigate();
  return (
    <>
      <button onClick={() => navigate("/issues/CORE-1/plan?task=t1")} type="button">
        Follow task
      </button>
      <button onClick={() => navigate(-1)} type="button">
        Back
      </button>
    </>
  );
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

test("a Plan pointer to a deleted document names its deletion", async () => {
  const gone = "dispatch://CORE-1/artifact/notes-md#b-r1";
  const { names } = renderTab(plan(), [
    {
      attributes: [{ kind: "block[]", name: "needs", value: gone }],
      from: 0,
      id: "t1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t1",
      type: "plan_task",
    },
  ]);
  names.mockResolvedValue({
    targets: [
      {
        ref: "dispatch://CORE-1/artifact/plan-md#b-t1",
        kind: "block",
        name: "Draw the panel.",
        gone: false,
      },
      {
        ref: gone,
        kind: "block",
        name: "",
        gone: false,
        deleted_at: "2026-10-01T00:00:00Z",
        deleted_by: { kind: "user", id: "alice" },
      },
    ],
  });
  const task = within(await screen.findByTestId("plan-task"));
  const needs = within(task.getByTestId("plan-task-needs"));
  expect(
    (await needs.findByRole("link", { name: /^Deleted by alice$/ })).getAttribute("href")
  ).toBe("/issues/CORE-1/artifacts/notes-md#b-r1");
});

test("the Plan tab requests each task and pointer name once without reading graphs", async () => {
  const { names, getReferences } = renderTab(plan(), [
    {
      attributes: [{ kind: "block[]", name: "serves", value: "dispatch://CORE-1/spec#b-r1" }],
      from: 0,
      id: "t0",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t0",
      type: "plan_task",
    },
    ...blocks,
  ]);
  await screen.findByRole("link", { name: "Draw the panel." });
  expect(names.mock.calls).toEqual([
    [
      [
        "dispatch://CORE-1/artifact/plan-md#b-t0",
        "dispatch://CORE-1/artifact/plan-md#b-t1",
        "dispatch://CORE-1/spec#b-r1",
      ],
    ],
  ]);
  expect(getReferences).not.toHaveBeenCalled();
});

test("a plan task shows the requirements it serves and the tasks it needs", async () => {
  renderTab(plan());

  const tasks = await screen.findAllByTestId("plan-task");
  expect(tasks).toHaveLength(1);
  const task = within(tasks[0] as HTMLElement);
  await task.findByText("Draw the panel.");
  const serves = within(task.getByTestId("plan-task-serves"));
  expect(serves.getByRole("link", { name: "Every issue page shows a Plan tab." })).toBeTruthy();
  const needs = within(task.getByTestId("plan-task-needs"));
  expect(needs.getByRole("link", { name: "Add the routes." }).getAttribute("href")).toBe(
    "/issues/CORE-1/artifacts/plan-md#b-t0"
  );
});

test("a role's task keeps its needed tasks beside a whole issue and a default task", async () => {
  const issue = "dispatch://HIDE-1";
  const task = "dispatch://CORE-1/artifact/plan-md#b-t0";
  const defaultTask = "dispatch://HIDE-1/tasks/default/change";
  const { names } = renderTab(plan(), [
    {
      attributes: [
        { kind: "string", name: "role", value: "implementer" },
        { kind: "block[]", name: "needs", value: `${issue} ${task} ${defaultTask}` },
      ],
      from: 0,
      id: "t1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t1",
      type: "plan_task",
    },
  ]);

  const needs = within(await screen.findByTestId("plan-task-needs"));
  expect((await needs.findByRole("link", { name: "Add the routes." })).getAttribute("href")).toBe(
    "/issues/CORE-1/artifacts/plan-md#b-t0"
  );
  expect(needs.getAllByRole("link").map((link) => link.getAttribute("href"))).toContain(
    "/issues/HIDE-1"
  );
  expect(needs.getByText(defaultTask)).toBeTruthy();
  expect(names.mock.calls.flat(2)).toContain(issue);
  expect(names.mock.calls.flat(2)).not.toContain(defaultTask);
});

test("a task that serves and needs nothing says so", async () => {
  renderTab(plan(), [
    {
      from: 0,
      id: "t9",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t9",
      type: "plan_task",
    },
  ]);

  const task = within(await screen.findByTestId("plan-task"));
  expect(task.getByTestId("plan-task-serves").textContent).toBe("Servesnone");
  expect(task.getByTestId("plan-task-needs").textContent).toBe("Needsnone");
});

test.each(["t8", "gone"])(
  "a pointer to an empty or gone block (%s) reads as its short form",
  async (id) => {
    const target = `dispatch://CORE-1/artifact/plan-md#b-${id}`;
    const { names } = renderTab(plan(), [
      {
        attributes: [
          { kind: "block[]", name: "serves", value: "dispatch://CORE-1/spec#b-r1" },
          { kind: "block[]", name: "needs", value: target },
        ],
        from: 0,
        id: "t1",
        references: { asks: 0, comments: 0 },
        to: 4,
        token: "sha256:t1",
        type: "plan_task",
      },
    ]);

    const task = within(await screen.findByTestId("plan-task"));
    await within(task.getByTestId("plan-task-serves")).findByRole("link", {
      name: "Every issue page shows a Plan tab.",
    });
    expect(names.mock.calls.flat(2)).toContain(target);
    const needs = within(task.getByTestId("plan-task-needs"));
    expect(needs.getByRole("link").textContent).toBe("CORE-1 plan-md block");
  }
);

test("a value naming a block of a comment or a message is no pointer, and the tab reads and prints no post", async () => {
  const comment = "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b1";
  const message = "dispatch://CORE-1/message/22222222-2222-4222-8222-222222222222#b-b1";
  const { names, getReferences } = renderTab(plan(), [
    {
      attributes: [
        { kind: "block[]", name: "serves", value: comment },
        { kind: "block[]", name: "needs", value: message },
      ],
      from: 0,
      id: "t1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t1",
      type: "plan_task",
    },
  ]);

  const task = within(await screen.findByTestId("plan-task"));
  await task.findByRole("link", { name: "Draw the panel." });
  expect(task.getByTestId("plan-task-serves").textContent).toBe("Servesnone");
  expect(task.getByTestId("plan-task-needs").textContent).toBe("Needsnone");
  expect(names.mock.calls).toEqual([[["dispatch://CORE-1/artifact/plan-md#b-t1"]]]);
  expect(getReferences).not.toHaveBeenCalled();
});

test("a task that serves a requirement of the conversation tree shows its address beside the requirement blocks, and asks no name for it", async () => {
  const shown = "requirement/0b7e2a52-4c4f-4f3e-9d55-2f1a8f6f0c10";
  const node = `dispatch://${shown}`;
  const { names } = renderTab(plan(), [
    {
      attributes: [
        { kind: "block[]", name: "serves", value: `dispatch://CORE-1/spec#b-r1 ${node}` },
      ],
      from: 0,
      id: "t1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t1",
      type: "plan_task",
    },
  ]);

  const task = within(await screen.findByTestId("plan-task"));
  const serves = within(task.getByTestId("plan-task-serves"));
  await serves.findByRole("link", { name: "Every issue page shows a Plan tab." });
  expect(serves.getByText(shown)).toBeTruthy();
  expect(names.mock.calls.flat(2)).not.toContain(node);
});

test("the plan review's approval shows on the tab", async () => {
  renderTab(
    plan({
      carries_version: null,
      kind: "plan_review",
      latest_version: 2,
      state: "approved",
      version: 2,
    })
  );

  expect(screen.getByTestId("plan-approval").textContent).toContain("Approved by plan review v2");
  await screen.findAllByTestId("plan-task");
});

test("a plan that marks no tasks says so", async () => {
  const { names } = renderTab(plan(), [
    {
      from: 0,
      id: "p1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:p1",
      type: "paragraph",
    },
  ]);

  expect((await screen.findByTestId("plan-no-tasks")).textContent).toContain(
    "This plan marks no tasks."
  );
  expect(names).not.toHaveBeenCalled();
});

test("an issue with no plan document shows the command that makes one", async () => {
  const { client, getArtifactBlocks, names } = renderTab(undefined);

  const empty = screen.getByTestId("plan-empty");
  expect(empty.textContent).toContain("CORE-1 has no plan document.");
  expect(empty.textContent).toContain("dispatch artifact --issue CORE-1 --name plan.md");
  expect(within(empty).getByTestId("replacing-upload-note")).not.toBeNull();
  expect(getArtifactBlocks).not.toHaveBeenCalled();
  expect(names).not.toHaveBeenCalled();
  await waitFor(() =>
    expect(client.getQueryState(issueTimelineQuery("CORE-1").queryKey)?.status).toBe("success")
  );
});

test("a Plan with 300 distinct pointers reads two bounded batches", async () => {
  const refs = Array.from({ length: 299 }, (_, index) => `dispatch://CORE-1/spec#b-r${index}`);
  const { names, getReferences } = renderTab(plan(), [
    {
      attributes: [{ kind: "block[]", name: "serves", value: refs.join(" ") }],
      from: 0,
      id: "t1",
      references: { asks: 0, comments: 0 },
      to: 4,
      token: "sha256:t1",
      type: "plan_task",
    },
  ]);
  await screen.findByRole("link", { name: "Draw the panel." });
  expect(names.mock.calls).toHaveLength(2);
  expect(names.mock.calls.flat(2).sort()).toEqual(
    ["dispatch://CORE-1/artifact/plan-md#b-t1", ...refs].sort()
  );
  expect(getReferences).not.toHaveBeenCalled();
});

const defaultFlow = {
  document: null,
  needs: null,
  planned: [{ name: "implementer", state: "passed", step: 1 }],
} satisfies Pick<NonNullable<IssueSteps["tasks"]>[number], "document" | "needs" | "planned">;

const currentDocument = { artifact_id: "artifact-2", version: 7 };
const publishedPlan: Artifact = {
  ...plan(),
  versions: [
    {
      authors: [{ id: "alice", kind: "user" }],
      created_at: "2026-10-01T00:00:00Z",
      named: false,
      number: 7,
      summary: null,
    },
  ],
};

test("Plan puts reused task IDs with the document that ran them", async () => {
  const user = userEvent.setup();
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        document: currentDocument,
        planned: [
          { name: "implementer", state: "passed", step: 1 },
          { name: "tester", state: "passed", step: 2 },
          { name: "reviewer", state: "passed", step: 3 },
          { name: "merger", state: "passed", step: 4 },
        ],
        task: "t1",
        steps: [
          stepRecord({
            agent: "unboundAgent",
            id: "unbound-run",
            role: "merger",
            step: 4,
            task: "t1",
          }),
          stepRecord({
            agent: "foreignAgent",
            ended_at: "2026-11-16T10:40:00Z",
            id: "foreign-run",
            plan_document: { artifact_id: "retired-plan", version: 7 },
            role: "reviewer",
            started_at: "2026-11-16T10:00:00Z",
            step: 3,
            task: "t1",
          }),
          stepRecord({
            agent: "earlierAgent",
            ended_at: "2026-11-16T11:40:00Z",
            id: "earlier-run",
            plan_document: { artifact_id: "artifact-2", version: 3 },
            role: "tester",
            started_at: "2026-11-16T11:00:00Z",
            task: "t1",
          }),
          stepRecord({
            agent: "currentAgent",
            ended_at: "2026-11-16T12:40:00Z",
            id: "aligned-run",
            plan_document: currentDocument,
            started_at: "2026-11-16T12:00:00Z",
            step: 1,
            task: "t1",
          }),
        ],
      },
    ],
  });
  try {
    renderTab(publishedPlan);
    const card = within(await screen.findByTestId("plan-task"));
    await user.click(card.getByText("Steps and runs", { exact: true }));
    const cardRuns = within(await card.findByRole("table", { name: "Steps of task t1" }));
    expect(cardRuns.getByRole("cell", { name: "currentAgent" })).toBeDefined();
    expect(cardRuns.queryByRole("cell", { name: "foreignAgent" })).toBeNull();
    expect(cardRuns.queryByRole("cell", { name: "unboundAgent" })).toBeNull();
    expect(cardRuns.getByRole("row", { name: /earlierAgent/ }).textContent).toContain("Plan v3");
    expect(cardRuns.getByRole("row", { name: /currentAgent/ }).textContent).not.toContain(
      "Plan v7"
    );
    const planned = within(card.getByRole("list", { name: "Planned steps of task t1" }));
    expect(planned.getByText("implementer").parentElement?.textContent).toContain("passed");
    expect(planned.getAllByText("passed", { exact: true })).toHaveLength(4);

    const summary = screen.getByText("Other task runs", { exact: true });
    await user.click(summary);
    const history = within(summary.parentElement as HTMLElement);
    const otherRuns = within(await history.findByRole("table", { name: "Steps of task t1" }));
    const foreign = within(otherRuns.getByRole("row", { name: /foreignAgent/ }));
    expect(foreign.getByText("Other plan v7", { exact: true })).toBeDefined();
    expect(otherRuns.getByRole("cell", { name: "unboundAgent" })).toBeDefined();
  } finally {
    listSteps.mockRestore();
  }
});

test.each([
  { binding: null, label: "missing", registered: false },
  { binding: { artifact_id: "retired-plan", version: 7 }, label: "foreign", registered: false },
  {
    binding: { artifact_id: "artifact-2", version: 3 },
    label: "earlier version",
    registered: true,
  },
])(
  "Plan uses the $label registration only when it names this document",
  async ({ binding, registered }) => {
    const listSteps = spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          document: binding,
          needs: ["docs"],
          task: "t1",
          steps: [
            stepRecord({
              id: "document-history",
              task: "t1",
              step: 1,
              plan_document: { artifact_id: "artifact-2", version: 3 },
            }),
          ],
        },
      ],
    });
    try {
      renderTab(publishedPlan, blocks, "/issues/CORE-1/plan?task=t1");
      const card = within(await screen.findByTestId("plan-task"));
      const table = await card.findByRole("table", { name: "Steps of task t1" });
      expect(within(table).getByText("Plan v3", { exact: true })).toBeDefined();
      const planned = card.queryByRole("list", { name: "Planned steps of task t1" });
      if (registered) {
        expect(planned?.textContent).toContain("implementer passed");
        expect(card.getByText("Needs docs", { exact: true })).toBeDefined();
      } else {
        expect(planned).toBeNull();
        expect(card.queryByText("Needs docs", { exact: true })).toBeNull();
      }
    } finally {
      listSteps.mockRestore();
    }
  }
);

test.each([
  { path: "/issues/CORE-1/steps", bare: true, movesAway: false },
  { path: "/issues/CORE-1/steps", bare: true, movesAway: true },
  { path: "/issues/CORE-1/plan?task=t1", bare: false, movesAway: false },
  { path: "/issues/CORE-1/plan?task=t1", bare: false, movesAway: true },
])(
  "a saved Steps address opens reused-task history ($path, reader moves: $movesAway)",
  async ({ path, bare, movesAway }) => {
    const steps = Promise.withResolvers<IssueSteps>();
    const listSteps = spyOn(api, "listSteps").mockReturnValue(steps.promise);
    const landings: Element[] = [];
    const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
      this: Element
    ) {
      landings.push(this);
    });
    try {
      renderTab(publishedPlan, blocks, path);
      const card = await screen.findByTestId("plan-task");
      const waiting = bare ? screen : within(card);
      await waiting.findByText("Loading steps…");
      if (movesAway) {
        fireEvent.wheel(card, { deltaY: -400 });
        fireEvent.scroll(card);
      }
      const beforeRead = landings.length;
      const bound = stepRecord({
        id: "bound-run",
        agent: "boundAgent",
        task: "t1",
        plan_document: currentDocument,
      });
      const historical = stepRecord({
        id: "historical-run",
        agent: "historicalAgent",
        generation: 2,
        task: "t1",
        role: "planner",
      });
      steps.resolve({
        issue: "CORE-1",
        tasks: [
          {
            ...defaultFlow,
            document: currentDocument,
            task: "t1",
            steps: bare ? [bound, historical] : [historical],
          },
        ],
      });
      const summary = screen.getByText("Other task runs", { exact: true });
      const history = within(summary.parentElement as HTMLElement);
      const table = within(await history.findByRole("table", { name: "Steps of task t1" }));
      expect(table.getByRole("cell", { name: "historicalAgent" })).toBeDefined();
      expect(table.queryByRole("cell", { name: "boundAgent" })).toBeNull();
      expect(card.querySelector("details")?.open).toBe(false);
      if (movesAway) {
        expect(landings).toHaveLength(beforeRead);
      } else {
        expect(landings.at(-1)).toBe(history.getByRole("region", { name: "Task t1" }));
      }
      if (!bare && !movesAway) {
        await userEvent.setup().click(within(card).getByText("Steps and runs", { exact: true }));
        expect(within(card).getByText(/Other task runs/)).toBeDefined();
        expect(within(card).queryByRole("table")).toBeNull();
      }
    } finally {
      scroll.mockRestore();
      listSteps.mockRestore();
    }
  }
);

test("a warm Steps refresh opens the current card without moving the reader", async () => {
  const historical = stepRecord({ agent: "historyAgent", id: "history", task: "t1" });
  const bound = stepRecord({
    agent: "boundAgent",
    generation: 2,
    id: "bound",
    plan_document: currentDocument,
    task: "t1",
  });
  const first: IssueSteps = {
    issue: "CORE-1",
    tasks: [{ document: null, needs: null, task: "t1", steps: [historical] }],
  };
  const listSteps = spyOn(api, "listSteps").mockResolvedValue(first);
  const landings: Element[] = [];
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element
  ) {
    landings.push(this);
  });
  try {
    const { client } = renderTab(publishedPlan, blocks, "/issues/CORE-1/plan?task=t1", true);
    const history = await screen.findByRole("region", { name: "Task t1" });
    await waitFor(() => expect(landings.at(-1)).toBe(history));
    const place = screen.getByRole("button", { name: "Back" });
    place.focus();
    fireEvent.wheel(place, { deltaY: -400 });
    fireEvent.scroll(place);
    await waitFor(() => expect(theReaderIsScrolling()).toBe(false));
    const beforeRefresh = scroll.mock.calls.length;
    const refreshed: IssueSteps = {
      issue: "CORE-1",
      tasks: [
        { ...defaultFlow, document: currentDocument, task: "t1", steps: [historical, bound] },
      ],
    };
    listSteps.mockResolvedValue(refreshed);
    act(() => {
      client.setQueryData(issueStepsQuery("CORE-1").queryKey, refreshed);
    });
    const card = within(await screen.findByTestId("plan-task"));
    expect(await card.findByRole("cell", { name: "boundAgent" })).toBeDefined();
    expect(card.queryByRole("cell", { name: "historyAgent" })).toBeNull();
    expect(scroll.mock.calls).toHaveLength(beforeRefresh);
    expect(document.activeElement).toBe(place);
  } finally {
    scroll.mockRestore();
    listSteps.mockRestore();
  }
});

test("Back leaves a card the reader opened in place when its task address clears", async () => {
  const user = userEvent.setup();
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        document: currentDocument,
        task: "t1",
        steps: [stepRecord({ id: "bound", plan_document: currentDocument, task: "t1" })],
      },
    ],
  });
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  try {
    renderTab(publishedPlan, blocks, "/issues/CORE-1/plan", true);
    const card = within(await screen.findByTestId("plan-task"));
    await user.click(card.getByText("Steps and runs", { exact: true }));
    const table = await card.findByRole("table", { name: "Steps of task t1" });
    const beforeAddress = scroll.mock.calls.length;
    await user.click(screen.getByRole("button", { name: "Follow task" }));
    await waitFor(() => expect(scroll.mock.calls.length).toBeGreaterThan(beforeAddress));
    const place = screen.getByRole("button", { name: "Back" });
    place.focus();
    fireEvent.wheel(place, { deltaY: -400 });
    const beforeBack = scroll.mock.calls.length;
    await user.click(place);
    expect(table.isConnected).toBe(true);
    expect(scroll.mock.calls).toHaveLength(beforeBack);
    expect(document.activeElement).toBe(place);
  } finally {
    scroll.mockRestore();
    listSteps.mockRestore();
  }
});

test.each(["docs", null])(
  "a Plan task uses workflow dependencies without plan pointers (%s)",
  async (dependency) => {
    const listSteps = spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          document: currentDocument,
          needs: dependency === null ? null : [dependency],
          task: "t1",
          steps: [stepRecord({ id: "run", task: "t1", plan_document: currentDocument })],
        },
      ],
    });
    try {
      renderTab(
        publishedPlan,
        blocks.filter(({ id }) => id === "t1").map((block) => ({ ...block, attributes: [] })),
        "/issues/CORE-1/plan?task=t1"
      );
      const runs = await screen.findByRole("region", { name: "Task t1" });
      if (dependency !== null) {
        expect(within(runs).getByText(`Needs ${dependency}`, { exact: true })).toBeDefined();
      }
      expect(within(runs).getByRole("listitem").textContent).toContain("implementer passed");
      expect(screen.queryByTestId("plan-task-needs")).toBeNull();
    } finally {
      listSteps.mockRestore();
    }
  }
);

test.each(["/issues/CORE-1/steps?task=second", "/issues/CORE-1/steps"])(
  "a saved Steps address scrolls to its run history when the task has no Plan card (%s)",
  async (path) => {
    const listSteps = spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        { ...defaultFlow, task: "first", steps: [stepRecord({ id: "older", task: "first" })] },
        {
          ...defaultFlow,
          task: "second",
          steps: [stepRecord({ id: "newer", task: "second", generation: 2 })],
        },
      ],
    });
    const revealed: (string | null)[] = [];
    const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
      this: Element
    ) {
      revealed.push(this.getAttribute("aria-label"));
    });
    try {
      renderTab(plan(), blocks, path);
      await screen.findByRole("table", { name: "Steps of task second" });
      await waitFor(() => expect(revealed.at(-1)).toBe("Task second"));
    } finally {
      scroll.mockRestore();
      listSteps.mockRestore();
    }
  }
);

test.each([
  {
    read: new ApiError(503, { code: "UNAVAILABLE", error: "blocks unavailable" }),
    notice: "plan-error",
  },
  { read: [], notice: "plan-no-tasks" },
])(
  "run history and experiment stay visible when the Plan cannot show cards ($notice)",
  async ({ read, notice }) => {
    const listSteps = spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          task: "other",
          steps: [stepRecord({ id: "run", task: "other", experiment: "planning", variant: "b" })],
        },
      ],
    });
    try {
      renderTab(plan(), read, "/issues/CORE-1/plan?task=other");
      await screen.findByTestId(notice);
      expect(await screen.findByRole("table", { name: "Steps of task other" })).toBeDefined();
      expect(await screen.findByText("Experiment planning: variant b")).toBeDefined();
    } finally {
      listSteps.mockRestore();
    }
  }
);

test("a saved Steps address without a Plan card reveals a failed history read and Retry", async () => {
  const user = userEvent.setup();
  const listSteps = spyOn(api, "listSteps").mockRejectedValue(
    new ApiError(503, { code: "UNAVAILABLE", error: "history unavailable" })
  );
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/steps?task=old-task");
    await waitFor(() => expect(listSteps).toHaveBeenCalledWith("CORE-1"));
    const notice = await screen.findByRole("alert");
    expect(notice.textContent).toContain("history unavailable");

    listSteps.mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          task: "old-task",
          steps: [stepRecord({ id: "old-run", task: "old-task" })],
        },
      ],
    });
    await user.click(within(notice).getByRole("button", { name: "Retry" }));
    expect(await screen.findByRole("table", { name: "Steps of task old-task" })).toBeDefined();
    expect(screen.queryByRole("alert")).toBeNull();
  } finally {
    listSteps.mockRestore();
  }
});

test("the Other task runs empty state is scoped when Plan cards have run history", async () => {
  const user = userEvent.setup();
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        document: currentDocument,
        task: "t1",
        steps: [stepRecord({ id: "run", task: "t1", plan_document: currentDocument })],
      },
    ],
  });
  try {
    renderTab(publishedPlan, blocks, "/issues/CORE-1/plan");
    await user.click(await screen.findByText("Steps and runs", { exact: true }));
    const history = await screen.findByRole("table", { name: "Steps of task t1" });
    const summary = screen.getByText("Other task runs", { exact: true });
    await user.click(summary);
    const other = within(summary.closest("details") as HTMLElement);
    expect(other.getByRole("region", { name: "Other task runs empty state" })).toBeDefined();
    expect(other.queryByRole("table")).toBeNull();
    expect(history.isConnected).toBe(true);
  } finally {
    listSteps.mockRestore();
  }
});

const PLAN_DOCUMENT = { ...timelineDocument("plan-md", -3), name: "plan.md" };
const PAGE_KEYS = ["Tab", "ArrowDown", "ArrowUp", "j", "k", "Home", "End", "f", "Escape", "/"];

function taskBlock(id: string, needs: readonly string[], from: number): ArtifactBlock {
  return {
    attributes: needs.map((need) => ({
      kind: "block[]",
      name: "needs",
      value: `dispatch://CORE-1/artifact/plan-md#b-${need}`,
    })),
    from,
    id,
    references: { asks: 0, comments: 0 },
    to: from + 4,
    token: `sha256:${id}`,
    type: "plan_task",
  };
}

function chart(): Promise<HTMLElement> {
  return screen.findByRole("region", { name: TIMELINE_WORDS.chart });
}

function chartRows(): HTMLElement[] {
  return [
    ...screen
      .getByRole("region", { name: TIMELINE_WORDS.chart })
      .querySelectorAll<HTMLElement>("[data-timeline-task]"),
  ];
}

test("the timeline stands above the ordered steps, and the plan's text below them", async () => {
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
    children: <p data-testid="plan-text">How CORE-1 is built.</p>,
    timeline: timelineRead([timelineTask("t1")]),
  });
  const drawn = await chart();
  const steps = await screen.findByTestId("plan-tasks");
  const following = Node.DOCUMENT_POSITION_FOLLOWING;
  const under = steps.parentElement;
  expect(under?.previousElementSibling?.contains(drawn)).toBe(true);
  expect(drawn.compareDocumentPosition(steps) & following).toBe(following);
  for (const below of [screen.getByTestId("plan-approval"), screen.getByTestId("plan-text")]) {
    expect(under?.contains(below)).toBe(true);
    expect(steps.compareDocumentPosition(below) & following).toBe(following);
  }
});

test("without a plan the timeline stands above the command that makes one", async () => {
  renderTab(undefined, [], "/issues/CORE-1/plan", false, {
    timeline: timelineRead([], { outputs: [pullRequest(41)] }),
  });
  const drawn = await chart();
  const following = Node.DOCUMENT_POSITION_FOLLOWING;
  const command = screen.getByText("dispatch artifact --issue CORE-1 --name plan.md");
  expect(drawn.compareDocumentPosition(command) & following).toBe(following);
});

function sizedBlock(id: string, minutes: number | undefined, from: number): ArtifactBlock {
  return {
    ...taskBlock(id, [], from),
    attributes: minutes === undefined ? [] : [{ kind: "minutes", name: "size", value: minutes }],
  };
}

function sizes(): string[] {
  return screen.getAllByTestId("plan-task-size").map((size) => size.textContent ?? "");
}

test("each step says its size, and No estimate where the plan gives none", async () => {
  const { get } = renderTab(plan(), [sizedBlock("t0", 90, 0), sizedBlock("t1", undefined, 5)]);
  await screen.findAllByTestId("plan-task");
  expect(sizes()).toEqual(["1h30m", PLAN_WORDS.no_estimate]);
  expect(get.mock.calls.filter(([path]) => path === TREE_PATH)).toEqual([]);
});

test("tasks that need each other stand as one line that lists them, above their steps", async () => {
  renderTab(plan(), [taskBlock("t0", ["t1"], 0), taskBlock("t1", ["t0"], 5)]);
  const cycle = await waitFor(() => {
    const line = document.querySelector<HTMLElement>("[data-plan-cycle]");
    if (line === null) throw new Error("no cycle line");
    return line;
  });
  expect(cycle.textContent).toContain(PLAN_WORDS.cycle);
  expect(
    within(cycle)
      .getAllByRole("link")
      .map((link) => link.textContent)
  ).toEqual(["Add the routes.", "Draw the panel."]);
  const cards = screen.getAllByTestId("plan-task");
  expect(cards.map((card) => card.dataset.planTask)).toEqual(["t0", "t1"]);
  expect(cycle.compareDocumentPosition(cards[0] as Node) & Node.DOCUMENT_POSITION_FOLLOWING).toBe(
    Node.DOCUMENT_POSITION_FOLLOWING
  );
});

test("the words of ?q= keep only the steps and the chart's rows that hold them", async () => {
  renderTab(
    plan(),
    [taskBlock("t0", [], 0), taskBlock("t1", ["t0"], 5)],
    "/issues/CORE-1/plan?q=PANEL",
    false,
    { timeline: timelineRead([timelineTask("t0"), timelineTask("t1", { needs: ["t0"] })]) }
  );
  await chart();
  await waitFor(() =>
    expect(screen.getAllByTestId("plan-task").map((card) => card.dataset.planTask)).toEqual(["t1"])
  );
  await waitFor(() => expect(chartRows().map((row) => row.dataset.timelineTask)).toEqual(["t1"]));
});

function childTask(block: string, position: number, needs: readonly string[] = []) {
  const id = `CORE-2/plan-md#${block}`;
  return {
    node: {
      attributes: {},
      author: [],
      block_id: block,
      child_count: 0,
      document: { artifact_id: "artifact-child", position, slug: "plan-md" },
      id,
      issue: "CORE-2",
      kind: "block",
      made_at: null,
      parent: null,
      rank: null,
      role: "query" as const,
      state: "live" as const,
      supertag: "plan_task",
      text: `Child step ${block}`,
      visibility: "project" as const,
    },
    tuples: needs.map((need) => ({
      from: { id, kind: "block" },
      kind: "needs",
      to: { id: need, kind: "block" },
    })),
  };
}

test("a parent's steps hold its child's tasks in the plan's order, each naming the child", async () => {
  const second = childTask("c2", 1, ["CORE-2/plan-md#c1"]);
  const first = childTask("c1", 0, ["CORE-1/plan-md#t1"]);
  const { get } = renderTab(
    plan(),
    [taskBlock("t0", ["t1"], 0), taskBlock("t1", [], 5)].map((block) =>
      block.id === "t0"
        ? {
            ...block,
            attributes: [
              { kind: "block[]", name: "needs", value: "dispatch://CORE-2/artifact/plan-md#b-c2" },
            ],
          }
        : block
    ),
    "/issues/CORE-1/plan",
    false,
    {
      issue: {
        ...issueDetails(),
        children: [{ key: "CORE-2" }] as unknown as IssueDetails["children"],
        key: "CORE-1",
      },
      tree: [
        {
          cursor: null,
          nodes: [second.node, first.node],
          tuples: [...second.tuples, ...first.tuples],
        },
      ],
    }
  );
  await waitFor(() =>
    expect(screen.getAllByTestId("plan-task").map((card) => card.dataset.planTask)).toEqual([
      "t1",
      "CORE-2/c1",
      "CORE-2/c2",
      "t0",
    ])
  );
  expect(screen.getAllByTestId("plan-task-child").map((child) => child.textContent)).toEqual([
    "CORE-2",
    "CORE-2",
  ]);
  expect(get.mock.calls.filter(([path]) => path === TREE_PATH)).toHaveLength(1);
});

function withChild(): IssueDetails {
  return {
    ...issueDetails(),
    children: [{ key: "CORE-2" }] as unknown as IssueDetails["children"],
    key: "CORE-1",
  };
}

test("a parent whose plan marks no task of its own draws its child's tasks, and says it marks none only once its children's plans are read and hold none", async () => {
  for (const nodes of [[childTask("c1", 0).node], []]) {
    restore?.();
    const tree = Promise.withResolvers<PlanTreePage>();
    const { get } = renderTab(plan(), [], "/issues/CORE-1/plan", false, {
      issue: withChild(),
      tree: [tree.promise],
    });
    await waitFor(() => expect(get.mock.calls.some(([path]) => path === TREE_PATH)).toBe(true));
    await waitFor(() => expect(screen.queryByTestId("plan-loading")).toBeNull());
    expect(screen.queryByTestId("plan-no-tasks")).toBeNull();
    tree.resolve({ cursor: null, nodes, tuples: [] });
    if (nodes.length === 0) {
      await screen.findByTestId("plan-no-tasks");
      continue;
    }
    await waitFor(() =>
      expect(screen.getAllByTestId("plan-task").map((card) => card.dataset.planTask)).toEqual([
        "CORE-2/c1",
      ])
    );
    expect(screen.queryByTestId("plan-no-tasks")).toBeNull();
  }
});

test("?q= keeps the chart's row of a child whose task holds its words, and no child's row without one", async () => {
  const read = timelineRead(
    [timelineTask("t0"), timelineTask("t1"), timelineChildTask("CORE-2", "c1")],
    { child_issues: [{ ...childIssue("CORE-2", "in_progress", { tasks: 1 }), spans: [] }] }
  );
  for (const [words, cards, rows] of [
    ["STEP C1", ["CORE-2/c1"], ["#CORE-2"]],
    ["PANEL", ["t1"], ["t1"]],
  ] as const) {
    restore?.();
    renderTab(
      plan(),
      [taskBlock("t0", [], 0), taskBlock("t1", [], 5)],
      `/issues/CORE-1/plan?q=${encodeURIComponent(words)}`,
      false,
      {
        issue: withChild(),
        timeline: read,
        tree: [{ cursor: null, nodes: [childTask("c1", 0).node], tuples: [] }],
      }
    );
    await chart();
    await waitFor(() =>
      expect(screen.getAllByTestId("plan-task").map((card) => card.dataset.planTask)).toEqual([
        ...cards,
      ])
    );
    await waitFor(() =>
      expect(chartRows().map((row) => row.dataset.timelineTask)).toEqual([...rows])
    );
  }
});

test("the steps and the chart's rows stand in the plan's order, each step after the step it needs", async () => {
  renderTab(
    plan(),
    [taskBlock("t2", ["t1"], 0), taskBlock("t1", [], 5)],
    "/issues/CORE-1/plan",
    false,
    {
      timeline: timelineRead([
        timelineTask("t9", { in_plan: false }),
        timelineTask("t1"),
        timelineTask("t2", { needs: ["t1"] }),
      ]),
    }
  );
  await chart();
  const cards = await screen.findAllByTestId("plan-task");
  expect(cards.map((card) => card.dataset.planTask)).toEqual(["t1", "t2"]);
  await waitFor(() =>
    expect(chartRows().map((row) => row.dataset.timelineTask)).toEqual(["t1", "t2", "t9"])
  );
});

test("a press on a task's name opens its step, and a press on a task outside the plan opens its runs", async () => {
  const user = userEvent.setup();
  const onOpenStep = mock((_stepId: string) => {});
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
      onOpenStep,
      timeline: timelineRead([timelineTask("t1"), timelineTask("t9", { in_plan: false })]),
    });
    await chart();
    await screen.findByTestId("plan-task");
    const [planned, outside] = chartRows();
    const name = within(planned as HTMLElement).getByText("Task t1");
    expect(name.closest(".cursor-pointer")).not.toBeNull();
    await user.click(name);
    expect(onOpenStep.mock.calls).toEqual([["t1"]]);
    await user.click(within(outside as HTMLElement).getByText("Task t9"));
    expect(screen.getByTestId("address").textContent).toBe("/issues/CORE-1/plan?task=t9");
    expect(onOpenStep).toHaveBeenCalledTimes(1);
  } finally {
    listSteps.mockRestore();
  }
});

test("a drag across a task's name, or a press on its track, opens nothing", async () => {
  const onOpenStep = mock((_stepId: string) => {});
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
    onOpenStep,
    timeline: timelineRead([timelineTask("t1")]),
  });
  await chart();
  await screen.findByTestId("plan-task");
  const [row] = chartRows();
  const name = within(row as HTMLElement).getByText("Task t1");
  const press = (target: Element, to: number) => {
    fireEvent.pointerDown(target, { button: 0, clientX: 10, clientY: 10, pointerId: 1 });
    fireEvent.pointerUp(target, { button: 0, clientX: to, clientY: 10, pointerId: 1 });
  };
  press(name, 80);
  press(row?.querySelector("[data-timeline-track]") as Element, 10);
  expect(onOpenStep).not.toHaveBeenCalled();
  press(name, 10);
  expect(onOpenStep.mock.calls).toEqual([["t1"]]);
});

test("the chart takes no key from the page or the plan's text, and its rows keep their own keys", async () => {
  const user = userEvent.setup();
  const onOpenStep = mock((_stepId: string) => {});
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
    children: (
      <div contentEditable data-testid="plan-text" suppressContentEditableWarning>
        How CORE-1 is built.
      </div>
    ),
    onOpenStep,
    timeline: timelineRead([
      timelineTask("t1", { outputs: [timelineDocument("notes-md", -1)] }),
      timelineTask("t2"),
    ]),
  });
  await chart();
  await screen.findByTestId("plan-task");
  for (const key of PAGE_KEYS) {
    expect({ key, taken: !fireEvent.keyDown(document.body, { key }) }).toEqual({
      key,
      taken: false,
    });
    expect(document.activeElement).toBe(document.body);
  }
  const text = screen.getByTestId("plan-text");
  text.focus();
  for (const key of PAGE_KEYS) {
    expect({ key, taken: !fireEvent.keyDown(text, { key }) }).toEqual({ key, taken: false });
    expect(document.activeElement).toBe(text);
  }

  const [first, last] = chartRows() as [HTMLElement, HTMLElement];
  act(() => first.focus());
  await user.keyboard("{ArrowDown}");
  expect(document.activeElement).toBe(last);
  await user.keyboard("{Home}");
  expect(document.activeElement).toBe(first);
  await user.keyboard("{End}");
  expect(document.activeElement).toBe(last);
  await user.keyboard("{ArrowUp}");
  expect(document.activeElement).toBe(first);
  await user.keyboard("f");
  expect(document.activeElement).toBe(first.querySelector("a[href]"));
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(first);
  expect(fireEvent.keyDown(first, { key: "/" })).toBe(true);
  await user.keyboard("{Enter}");
  expect(onOpenStep.mock.calls).toEqual([["t1"]]);
  await user.keyboard("{Escape}");
  expect(document.activeElement).toBe(document.body);
});

test.each([
  {
    artifact: plan(),
    label: "a plan with no task and only its own document",
    outputs: [PLAN_DOCUMENT],
  },
  { artifact: undefined, label: "an issue with no plan and nothing it made", outputs: [] },
])("$label draws no chart", async ({ artifact, outputs }) => {
  const { client } = renderTab(
    artifact,
    blocks.filter((block) => block.type !== "plan_task"),
    "/issues/CORE-1/plan",
    false,
    { timeline: timelineRead([], { outputs: [...outputs] }) }
  );
  await waitFor(() =>
    expect(client.getQueryState(issueTimelineQuery("CORE-1").queryKey)?.status).toBe("success")
  );
  // The chart's own script has to have arrived before its absence says anything.
  await act(async () => {
    await import("../issue-page/timeline/Timeline");
  });
  expect(screen.queryByTestId("plan-timeline")).toBeNull();
  expect(document.querySelector("[data-timeline]")).toBeNull();
});

test.each([
  { artifact: plan(), label: "a plan with no task", outputs: [PLAN_DOCUMENT, pullRequest(41)] },
  { artifact: undefined, label: "an issue with no plan", outputs: [pullRequest(41)] },
])("$label draws the chart of its pull requests", async ({ artifact, outputs }) => {
  renderTab(
    artifact,
    blocks.filter((block) => block.type !== "plan_task"),
    "/issues/CORE-1/plan",
    false,
    { timeline: timelineRead([], { outputs: [...outputs] }) }
  );
  const drawn = await chart();
  expect(within(drawn).getByRole("link", { name: /#41 Change 41/ })).toBeDefined();
});

test("a task address lands on its card again once the chart above it has drawn", async () => {
  const drawn = Promise.withResolvers<IssueTimeline>();
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        document: currentDocument,
        task: "t1",
        steps: [stepRecord({ id: "bound", plan_document: currentDocument, task: "t1" })],
      },
    ],
  });
  const landings: Element[] = [];
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(function (
    this: Element
  ) {
    landings.push(this);
  });
  try {
    renderTab(publishedPlan, blocks, "/issues/CORE-1/plan?task=t1", false, {
      timeline: drawn.promise,
    });
    const card = await screen.findByTestId("plan-task");
    await within(card).findByRole("table", { name: "Steps of task t1" });
    const disclosure = card.querySelector("details");
    await waitFor(() => expect(landings.at(-1)).toBe(disclosure as Element));
    const beforeChart = landings.length;
    drawn.resolve(timelineRead([timelineTask("t1")]));
    await chart();
    await waitFor(() => expect(landings.length).toBeGreaterThan(beforeChart));
    expect(landings.at(-1)).toBe(disclosure as Element);
  } finally {
    scroll.mockRestore();
    listSteps.mockRestore();
  }
});

function timelinePlace(): HTMLElement | null {
  return screen.queryByTestId("plan-timeline-place");
}

async function answerWith(
  answer: {
    readonly promise: Promise<IssueTimeline>;
    readonly resolve: (read: IssueTimeline) => void;
  },
  read: IssueTimeline
): Promise<void> {
  await act(async () => {
    answer.resolve(read);
    await answer.promise;
  });
}

test("while the timeline is read its place holds the timeline's waiting tree with the loading look, and closes when the answer has nothing to draw", async () => {
  const answer = Promise.withResolvers<IssueTimeline>();
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
    children: <p data-testid="plan-text">How CORE-1 is built.</p>,
    timeline: answer.promise,
  });
  const place = await screen.findByTestId("plan-timeline-place");
  expect(within(place).getByRole("status", { name: "Timeline loading" })).toBeDefined();
  const waiting = await within(place).findByRole("tree", { name: TIMELINE_WORDS.tasks });
  expect(waiting.getAttribute("aria-busy")).toBe("true");
  const following = Node.DOCUMENT_POSITION_FOLLOWING;
  expect(place.compareDocumentPosition(screen.getByTestId("plan-text")) & following).toBe(
    following
  );
  await answerWith(answer, timelineRead());
  await waitFor(() => expect(timelinePlace()).toBeNull());
  expect(screen.queryByRole("tree", { name: TIMELINE_WORDS.tasks })).toBeNull();
});

test("when the answer has work the chart draws where the place stood, in the same tree", async () => {
  const answer = Promise.withResolvers<IssueTimeline>();
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, { timeline: answer.promise });
  const place = await screen.findByTestId("plan-timeline-place");
  const box = within(place).getByTestId("plan-timeline");
  await within(box).findByRole("tree", { name: TIMELINE_WORDS.tasks });
  await answerWith(answer, timelineRead([timelineTask("t1")]));
  await waitFor(() => expect(timelinePlace()).toBeNull());
  expect(screen.getByTestId("plan-timeline")).toBe(box);
  await waitFor(() => expect(box.querySelector('[data-timeline-task="t1"]')).not.toBeNull());
  expect(screen.queryByRole("status", { name: "Timeline loading" })).toBeNull();
});

function notes(): Artifact {
  const { role: _role, ...document } = plan();
  return { ...document, id: "artifact-notes", name: "notes.md", slug: "notes-md" };
}

const PROSE = blocks.filter((block) => block.type !== "plan_task");
const DOCUMENT_BESIDE: IssueDetails["artifacts"] = [
  ...(issueDetails().artifacts ?? []),
  plan(),
  notes(),
];

test.each([
  {
    label: "nothing beside its own spec and a plan of prose",
    opens: false,
    planBlocks: PROSE,
    read: {},
  },
  { label: "a plan task", opens: true, planBlocks: blocks, read: {} },
  { label: "a route", opens: true, planBlocks: PROSE, read: { route: "legion" } },
  {
    label: "a pull request",
    opens: true,
    planBlocks: PROSE,
    read: {
      pull_request: {
        number: 41,
        repo: "acme/widgets",
        state: "open" as const,
        url: "https://github.com/acme/widgets/pull/41",
      },
    },
  },
  {
    label: "a document beside its own",
    opens: true,
    planBlocks: PROSE,
    read: { artifacts: DOCUMENT_BESIDE },
  },
])(
  "an issue whose read and plan show $label keep the chart's place open once the plan is read: $opens",
  async ({ opens, planBlocks, read }) => {
    const answer = Promise.withResolvers<IssueTimeline>();
    const { client } = renderTab(plan(), planBlocks, "/issues/CORE-1/plan", false, {
      issue: {
        ...issueDetails(),
        artifacts: [...(issueDetails().artifacts ?? []), plan()],
        key: "CORE-1",
        plan_artifact_id: "artifact-2",
        ...read,
      },
      timeline: answer.promise,
    });
    await waitFor(() =>
      expect(client.getQueryState(artifactBlocksQuery("artifact-2").queryKey)?.status).toBe(
        "success"
      )
    );
    await waitFor(() => expect(timelinePlace() !== null).toBe(opens));
    await answerWith(answer, timelineRead());
    await waitFor(() => expect(timelinePlace()).toBeNull());
  }
);

test("an issue with no plan and no other work never opens the chart's place", async () => {
  const answer = Promise.withResolvers<IssueTimeline>();
  renderTab(undefined, blocks, "/issues/CORE-1/plan", false, {
    issue: { ...issueDetails(), key: "CORE-1" },
    timeline: answer.promise,
  });
  expect(timelinePlace()).toBeNull();
  expect(await screen.findByLabelText("Plan empty state")).toBeDefined();
  expect(timelinePlace()).toBeNull();
  await answerWith(answer, timelineRead());
  expect(timelinePlace()).toBeNull();
});

test("a failed timeline read of an issue with no open place shows Retry and stops reading the timeline", async () => {
  const unavailable = () =>
    new Promise<IssueTimeline>((_, reject) => {
      setTimeout(() => reject(new ApiError(503, { error: "timeline unavailable" })), 0);
    });
  const { getIssueTimeline } = renderTab(plan(), PROSE, "/issues/CORE-1/plan", false, {
    issue: {
      ...issueDetails(),
      artifacts: [...(issueDetails().artifacts ?? []), plan()],
      key: "CORE-1",
      plan_artifact_id: "artifact-2",
    },
    timeline: unavailable,
  });
  expect(await screen.findByRole("button", { name: "Retry" })).toBeDefined();
  const reads = async (): Promise<number> => {
    await act(() => new Promise((settled) => setTimeout(settled, 50)));
    return getIssueTimeline.mock.calls.length;
  };
  const first = await reads();
  // The chart's own read mounts after the failure and reads once more.
  expect(first).toBeLessThanOrEqual(2);
  expect(await reads()).toBe(first);
  expect(timelinePlace()).toBeNull();
});

test("a failed read shows the chart's own error and Retry, not the open place", async () => {
  renderTab(plan(), blocks, "/issues/CORE-1/plan", false, {
    timeline: Promise.reject(new ApiError(503, { error: "timeline unavailable" })),
  });
  expect(await screen.findByRole("button", { name: "Retry" })).toBeDefined();
  expect(screen.getByText(TIMELINE_WORDS.unreadable)).toBeDefined();
  expect(timelinePlace()).toBeNull();
});
