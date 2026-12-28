import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, waitFor, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { MemoryRouter } from "react-router-dom";

import { graphNode } from "../../__tests__/graph-fixture";
import { ApiError, api } from "../../api/client";
import { issueStepsQuery } from "../../api/queries";
import type {
  Artifact,
  ArtifactApproval,
  ArtifactBlock,
  GraphReferences,
  IssueSteps,
} from "../../api/types";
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
    versions: [
      {
        authors: [{ id: "alice", kind: "user" }],
        created_at: "2026-10-01T00:00:00Z",
        named: false,
        number: 3,
        summary: null,
      },
    ],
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
  cached?: IssueSteps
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
  if (cached) client.setQueryData(issueStepsQuery("CORE-1").queryKey, cached);
  const view = render(
    <MemoryRouter initialEntries={[path]}>
      <QueryClientProvider client={client}>
        <PlanTab artifact={artifact} issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    names.mockRestore();
    getReferences.mockRestore();
    getArtifactBlocks.mockRestore();
  };
  return { getArtifactBlocks, getReferences, names };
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

const current = { artifact_id: plan().id, version: 3 };
const defaultFlow = {
  document: current,
  needs: null,
  planned: [{ name: "implementer", state: "passed", step: 1 }],
} satisfies Pick<NonNullable<IssueSteps["tasks"]>[number], "document" | "needs" | "planned">;

test.each([
  { needs: ["docs"], line: "Needs docs" },
  { needs: null, line: "Needs not recorded" },
])(
  "a Plan task shows recorded workflow dependencies without plan pointers ($line)",
  async ({ needs, line }) => {
    const listSteps = spyOn(api, "listSteps").mockResolvedValue({
      issue: "CORE-1",
      tasks: [
        {
          ...defaultFlow,
          needs: needs === null ? null : [...needs],
          task: "t1",
          steps: [stepRecord({ id: "run", plan_document: current, task: "t1" })],
        },
      ],
    });
    try {
      renderTab(
        plan(),
        blocks.filter(({ id }) => id === "t1").map((block) => ({ ...block, attributes: [] })),
        "/issues/CORE-1/plan?task=t1"
      );
      const runs = await screen.findByRole("region", { name: "Task t1" });
      expect(within(runs).getByText(line, { exact: true })).toBeDefined();
      expect(screen.queryByTestId("plan-task-needs")?.textContent).not.toBe("Needsnone");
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
        task: "t1",
        steps: [stepRecord({ id: "run", plan_document: current, task: "t1" })],
      },
    ],
  });
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/plan");
    await user.click(await screen.findByText("Steps and runs", { exact: true }));
    const history = await screen.findByRole("table", { name: "Steps of task t1" });
    const summary = screen.getByText("Other task runs", { exact: true });
    await user.click(summary);
    expect(summary.closest("details")?.textContent).toContain(
      "No runs for tasks without a Plan card."
    );
    expect(history.isConnected).toBe(true);
  } finally {
    listSteps.mockRestore();
  }
});

test("a bare Steps link waits for the new read before choosing a cached task", async () => {
  const older = {
    ...defaultFlow,
    task: "old-task",
    steps: [stepRecord({ id: "earlier", task: "old-task" })],
  };
  const fresh = Promise.withResolvers<IssueSteps>();
  const listSteps = spyOn(api, "listSteps").mockReturnValue(fresh.promise);
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/steps", { issue: "CORE-1", tasks: [older] });
    await waitFor(() => expect(listSteps).toHaveBeenCalledWith("CORE-1"));
    fresh.resolve({
      issue: "CORE-1",
      tasks: [
        older,
        {
          ...defaultFlow,
          task: "t1",
          steps: [stepRecord({ id: "later", generation: 2, plan_document: current, task: "t1" })],
        },
      ],
    });
    expect(await screen.findByRole("table", { name: "Steps of task t1" })).toBeDefined();
    expect(screen.queryByRole("table", { name: "Steps of task old-task" })).toBeNull();
  } finally {
    listSteps.mockRestore();
  }
});

test("reused task IDs keep other documents and unbound turns out of the card", async () => {
  const record = (agent: string, document: typeof current | null) =>
    stepRecord({ agent, id: agent, plan_document: document, task: "t1" });
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        task: "t1",
        steps: [
          record("other-agent", { artifact_id: "artifact-9", version: 3 }),
          record("unbound-agent", null),
          record("earlier-agent", { ...current, version: 2 }),
          record("current-agent", current),
        ],
      },
    ],
  });
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/plan?task=t1");
    const card = await screen.findByTestId("plan-task");
    const table = await within(card).findByRole("table", { name: "Steps of task t1" });
    expect(table.querySelectorAll("tbody tr")).toHaveLength(2);
    expect(within(table).getByText("earlier-agent").closest("tr")?.textContent).toContain(
      "Plan v2"
    );
    expect(within(table).getByText("current-agent").closest("tr")?.textContent).not.toContain(
      "Plan v3"
    );
    const summary = screen.getByText("Other task runs", { exact: true });
    await userEvent.setup().click(summary);
    const other = summary.closest("details");
    expect(other?.querySelectorAll("tbody tr")).toHaveLength(2);
    expect(other?.textContent).toContain("other-agent");
    expect(other?.textContent).toContain("unbound-agent");
  } finally {
    listSteps.mockRestore();
  }
});

test("a later edit to the document does not relabel a turn of the registered plan", async () => {
  const artifact = plan();
  const versions = artifact.versions ?? [];
  const latest = versions.at(-1);
  if (!latest) throw new Error("The fixture must have an existing version");
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        task: "t1",
        steps: [stepRecord({ id: "registered", plan_document: current, task: "t1" })],
      },
    ],
  });
  try {
    renderTab(
      { ...artifact, versions: [...versions, { ...latest, number: 4 }] },
      blocks,
      "/issues/CORE-1/plan?task=t1"
    );
    const table = await screen.findByRole("table", { name: "Steps of task t1" });
    const row = table.querySelector('[data-step-run="registered"]');
    expect(row).not.toBeNull();
    expect(row?.textContent).not.toContain("Plan v3");
  } finally {
    listSteps.mockRestore();
  }
});

test("default roles stay on their task while unbound runs remain separate", async () => {
  const listSteps = spyOn(api, "listSteps").mockResolvedValue({
    issue: "CORE-1",
    tasks: [
      {
        ...defaultFlow,
        document: null,
        needs: ["docs"],
        task: "t1",
        steps: [stepRecord({ id: "unbound", plan_document: null, task: "t1" })],
      },
    ],
  });
  try {
    renderTab(plan(), blocks, "/issues/CORE-1/steps?task=t1");
    const history = await screen.findByRole("table", { name: "Steps of task t1" });
    expect(history.querySelector('[data-step-run="unbound"]')).not.toBeNull();
    expect(history.closest("[data-plan-task]")).toBeNull();
    const card = await screen.findByTestId("plan-task");
    const details = card.querySelector("details");
    if (!details?.open) await userEvent.setup().click(within(card).getByText("Steps and runs"));
    expect(within(card).getByText("Needs docs")).toBeDefined();
    const roles = within(card).getByRole("list", { name: "Planned steps of task t1" });
    expect(roles.textContent).toContain("implementer");
    expect(card.textContent).not.toContain("No step of task t1 has run yet");
  } finally {
    listSteps.mockRestore();
  }
});
