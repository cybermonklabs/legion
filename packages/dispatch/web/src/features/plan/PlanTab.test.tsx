import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import type {
  Artifact,
  ArtifactApproval,
  ArtifactBlock,
  GraphReferences,
  IssueSteps,
} from "@legion/contracts";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
// biome-ignore lint/style/noRestrictedImports: user-event cannot dispatch wheel or scroll events.
import { act, fireEvent, render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter, useNavigate } from "react-router-dom";
import { comeBackFromAnotherPage } from "../../__tests__/came-back";
import { displayTree } from "../../__tests__/display-trees";
import { afterFrameAndTasks } from "../../__tests__/frames";
import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import { issueStepsQuery } from "../../api/queries";
import { KeptPanel } from "../../components/KeptPanel";
import { theReaderIsScrolling } from "../../lib/readers-scroll";
import { warmMarkdownRenderer } from "../refs/markdown-engine";
import { stepRecord } from "../steps/step-record-fixture";
import { PlanTab } from "./PlanTab";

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

function renderTab(
  artifact: Artifact | undefined,
  artifactBlocks: readonly ArtifactBlock[] | ApiError = blocks,
  path = "/",
  navigation = false
) {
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
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        {navigation ? <TestNavigation /> : null}
        <KeptPanel shown>
          <PlanTab artifact={artifact} documentHasWords issueKey="CORE-1" />
        </KeptPanel>
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    names.mockRestore();
    getReferences.mockRestore();
    getArtifactBlocks.mockRestore();
  };
  return { client, getArtifactBlocks, getReferences, names };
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

const SERVES_ALL = Array.from({ length: 40 }, (_, at) => `dispatch://CORE-1/spec#b-r${at}`);

const WORDS = "Draw the panel in its words.";
const SHORT = `:::plan_task{#t1 serves="dispatch://CORE-1/spec#b-r1"}\n${WORDS}`;

test.each([
  ["cut inside a long opener", `:::plan_task{#t1 serves="${SERVES_ALL.join(" ")}`, false, "t1"],
  ["a short opener before its words", SHORT, false, WORDS],
  ["a short opener before its words, with its body's tree", SHORT, true, WORDS],
])("a task named %s reads as its words or its id", async (_, name, tree, title) => {
  const { names } = renderTab(plan(), [{ ...blocks[1], attributes: [] } as ArtifactBlock]);
  const ref = "dispatch://CORE-1/artifact/plan-md#b-t1";
  const text_tree = tree ? displayTree(WORDS) : undefined;
  names.mockResolvedValue({ targets: [{ gone: false, kind: "block", name, ref, text_tree }] });
  const task = await screen.findByTestId("plan-task");
  await waitFor(() => expect(within(task).getAllByRole("link")[0]?.textContent).toBe(title));
  expect(task.textContent).not.toContain(":::");
});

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

test("an issue with no plan document shows the command that makes one", () => {
  const { getArtifactBlocks, names } = renderTab(undefined);

  const empty = screen.getByTestId("plan-empty");
  expect(empty.textContent).toContain("CORE-1 has no plan document.");
  expect(empty.textContent).toContain("dispatch artifact --issue CORE-1 --name plan.md");
  expect(within(empty).getByTestId("replacing-upload-note")).not.toBeNull();
  expect(getArtifactBlocks).not.toHaveBeenCalled();
  expect(names).not.toHaveBeenCalled();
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

    const fold = screen.getByRole("button", { name: "Other task runs" });
    await user.click(fold);
    const history = within(fold.closest<HTMLElement>('[data-testid="plan-runs"]') as HTMLElement);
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
      const fold = screen.getByRole("button", { name: "Other task runs" });
      const history = within(fold.closest<HTMLElement>('[data-testid="plan-runs"]') as HTMLElement);
      const table = within(await history.findByRole("table", { name: "Steps of task t1" }));
      expect(table.getByRole("cell", { name: "historicalAgent" })).toBeDefined();
      expect(table.queryByRole("cell", { name: "boundAgent" })).toBeNull();
      expect(within(card).getByRole("button", { name: "Steps and runs" })).toHaveAttribute(
        "aria-expanded",
        "false"
      );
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

test("Back from another page to a step's address opens the step's runs and does not scroll to them", async () => {
  const leave = comeBackFromAnotherPage();
  const steps = Promise.withResolvers<IssueSteps>();
  const listSteps = spyOn(api, "listSteps").mockReturnValue(steps.promise);
  const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
  try {
    renderTab(publishedPlan, blocks, "/issues/CORE-1/plan?task=t1");
    await within(await screen.findByTestId("plan-task")).findByText("Loading steps…");
    steps.resolve({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          document: currentDocument,
          steps: [stepRecord({ id: "bound", plan_document: currentDocument, task: "t1" })],
          task: "t1",
        },
      ],
    });
    await screen.findByRole("table", { name: "Steps of task t1" });
    expect(scroll).not.toHaveBeenCalled();
  } finally {
    scroll.mockRestore();
    listSteps.mockRestore();
    leave();
  }
});

for (const pressed of ["Other task runs", "Referenced by"]) {
  test(`runs that arrive under a finger on ${pressed} wait for its tap, so that fold opens too`, async () => {
    const user = userEvent.setup();
    const steps = Promise.withResolvers<IssueSteps>();
    const listSteps = spyOn(api, "listSteps").mockReturnValue(steps.promise);
    const scroll = spyOn(Element.prototype, "scrollIntoView").mockImplementation(() => {});
    try {
      renderTab(publishedPlan, blocks, "/issues/CORE-1/plan");
      const card = within(await screen.findByTestId("plan-task"));
      await user.click(card.getByRole("button", { name: "Steps and runs" }));
      await card.findByText("Loading steps…");
      const next = screen.getByRole("button", { name: pressed });
      await user.pointer({ keys: "[TouchA>]", target: next });
      await act(async () =>
        steps.resolve({
          issue: "CORE-1",
          tasks: [
            {
              ...defaultFlow,
              document: currentDocument,
              steps: [stepRecord({ id: "bound", plan_document: currentDocument, task: "t1" })],
              task: "t1",
            },
          ],
        })
      );
      await afterFrameAndTasks();
      expect(card.getByText("Loading steps…")).toBeInTheDocument();
      expect(scroll, "the page moved under the finger").not.toHaveBeenCalled();
      await user.pointer({ keys: "[/TouchA]", target: next });
      await card.findByRole("table", { name: "Steps of task t1" });
      expect(next).toHaveAttribute("aria-expanded", "true");
    } finally {
      scroll.mockRestore();
      listSteps.mockRestore();
    }
  });
}

test("what Referenced by on a card loads waits for a tap on the fold below it, so that fold opens too", async () => {
  const user = userEvent.setup();
  const read = Promise.withResolvers<GraphReferences>();
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({ issue: "CORE-1", tasks: [] });
  try {
    const { getReferences } = renderTab(publishedPlan, blocks, "/issues/CORE-1/plan");
    getReferences.mockReturnValue(read.promise);
    const card = within(await screen.findByTestId("plan-task"));
    await user.click(card.getByRole("button", { name: "Referenced by" }));
    await card.findByText("Loading references…");
    const next = card.getByRole("button", { name: "Steps and runs" });
    await user.pointer({ keys: "[TouchA>]", target: next });
    await act(async () => read.resolve(references("dispatch://CORE-1/artifact/plan-md#b-t1")));
    await afterFrameAndTasks();
    expect(card.getByText("Loading references…")).toBeInTheDocument();
    await user.pointer({ keys: "[/TouchA]", target: next });
    await waitFor(() => expect(card.queryByText("Loading references…")).toBeNull());
    expect(next).toHaveAttribute("aria-expanded", "true");
  } finally {
    listSteps.mockRestore();
  }
});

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
    const fold = screen.getByRole("button", { name: "Other task runs" });
    await user.click(fold);
    const other = within(fold.closest<HTMLElement>('[data-testid="plan-runs"]') as HTMLElement);
    expect(other.getByRole("region", { name: "Other task runs empty state" })).toBeDefined();
    expect(other.queryByRole("table")).toBeNull();
    expect(history.isConnected).toBe(true);
  } finally {
    listSteps.mockRestore();
  }
});
