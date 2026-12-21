import { afterEach, beforeAll, expect, spyOn, test } from "bun:test";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { render, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { http } from "msw";
import { MemoryRouter } from "react-router-dom";

import { onFakeClock, tick } from "../../__tests__/fake-clock";
import { graphNode } from "../../__tests__/graph-fixture";
import { answerRequests } from "../../__tests__/network";
import { userOnFakeClock } from "../../__tests__/user";
import { ApiError, api } from "../../api/client";
import type { PlanItem } from "../../api/plan-items";
import { issueStepsQuery } from "../../api/queries";
import { refreshQueries } from "../../api/query-refresh";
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

// The rows draw through the shared renderer, whose Markdown engine loads lazily, and they run in
// random order, so the file loads the engine before its first row, whichever row that is.
beforeAll(async () => {
  await warmMarkdownRenderer();
});

/** The words a block reference resolves to, which is what a pointer's link shows. */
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
    // `serves` and `needs` are `block[]` attributes in the one block schema
    // (`pmdoc/schema/blocks.json`), each value a canonical block reference.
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
  artifactBlocks: ArtifactBlock[] | Error = blocks,
  readSteps: IssueSteps | (() => Response | Promise<Response>) = { issue: "CORE-1", tasks: [] },
  items: readonly PlanItem[] = []
) {
  answerRequests(
    http.get("/api/v1/issues/CORE-1/steps", () =>
      typeof readSteps === "function" ? readSteps() : Response.json(readSteps)
    ),
    http.get("/api/v2/issues/CORE-1/items", () =>
      Response.json({
        closed: { done: 0, dropped: 0 },
        goal: null,
        items,
        latest_check_in: null,
        legion_managed: true,
      })
    ),
    http.get("/auth/whoami", () => Response.json({ event_head: "0", kind: "user", login: "alice" }))
  );
  const getArtifactBlocks = spyOn(api, "getArtifactBlocks");
  if (artifactBlocks instanceof Error) getArtifactBlocks.mockRejectedValue(artifactBlocks);
  else getArtifactBlocks.mockResolvedValue(artifactBlocks);
  const getReferences = spyOn(api, "getReferences").mockImplementation(async (reference: string) =>
    references(reference)
  );
  const client = new QueryClient({
    defaultOptions: { mutations: { retry: false }, queries: { retry: false } },
  });
  const view = render(
    <MemoryRouter>
      <QueryClientProvider client={client}>
        <PlanTab artifact={artifact} issueKey="CORE-1" />
      </QueryClientProvider>
    </MemoryRouter>
  );
  restore = () => {
    view.unmount();
    client.clear();
    getArtifactBlocks.mockRestore();
    getReferences.mockRestore();
  };
  return { client, getArtifactBlocks, getReferences };
}

let restore: (() => void) | undefined;
afterEach(() => {
  restore?.();
  restore = undefined;
});

test("a plan task shows the requirements it serves and the tasks it needs", async () => {
  renderTab(plan());

  // Only the `plan_task` blocks are tasks; the plan's prose is the document's to draw.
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

// A pointer's link reads as the block's words through the label every reference link reads its
// text through (`useReferenceLabel`), and a block whose text is empty has no words: its link
// reads as the reference's short form, where an empty headline drew it as a link with no text
// and no size, which a reader could neither see nor click.
test("a pointer to a block whose text is empty reads as the reference's short form", async () => {
  const empty = "dispatch://CORE-1/artifact/plan-md#b-t8";
  const { getReferences } = renderTab(plan(), [
    {
      attributes: [
        { kind: "block[]", name: "serves", value: "dispatch://CORE-1/spec#b-r1" },
        { kind: "block[]", name: "needs", value: empty },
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
  // The serving block's words are drawn once its read lands, and the empty block's read lands
  // beside it.
  await within(task.getByTestId("plan-task-serves")).findByRole("link", {
    name: "Every issue page shows a Plan tab.",
  });
  expect(getReferences).toHaveBeenCalledWith(empty);
  const needs = within(task.getByTestId("plan-task-needs"));
  expect(needs.getByRole("link").textContent).toBe("CORE-1 plan-md block");
});

// A pointer names a block of a document, never a block of a comment or an issue message
// (`parseBlockPointerValue`, after Go's `pmdoc.validateBlockPointerValues`): a value naming one is
// no pointer at all, so the tab reads no post's block and prints none of its words. An edited or
// deleted post has nothing here to mark or to withhold.
test("a value naming a block of a comment or a message is no pointer, and the tab reads and prints no post", async () => {
  const comment = "dispatch://CORE-1/comment/11111111-1111-4111-8111-111111111111#b-b1";
  const message = "dispatch://CORE-1/message/22222222-2222-4222-8222-222222222222#b-b1";
  const { getReferences } = renderTab(plan(), [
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
  // The task's own block is read and drawn; the two values beside it are not.
  await task.findByRole("link", { name: "Draw the panel." });
  expect(task.getByTestId("plan-task-serves").textContent).toBe("Servesnone");
  expect(task.getByTestId("plan-task-needs").textContent).toBe("Needsnone");
  expect(getReferences).not.toHaveBeenCalledWith(comment);
  expect(getReferences).not.toHaveBeenCalledWith(message);
});

// A plan is approved by its plan review, never by a person, and the chip beside it says so.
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
  renderTab(plan(), [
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
});

test("an issue with no plan document shows the command that makes one", async () => {
  const { getArtifactBlocks } = renderTab(undefined);
  await screen.findByRole("button", { name: "Start goal" });

  const empty = screen.getByTestId("plan-empty");
  expect(empty.textContent).toContain("CORE-1 has no plan document.");
  expect(empty.textContent).toContain("dispatch artifact --issue CORE-1 --name plan.md");
  // The note's words are asserted once, in `ArtifactUpload.test.tsx`, where they live: this
  // case asks only that the tab shows the note.
  expect(within(empty).getByTestId("replacing-upload-note")).not.toBeNull();
  expect(getArtifactBlocks).not.toHaveBeenCalled();
});

test("the legacy Plan keeps recorded runs visible after its document read fails", async () => {
  const document = plan();
  renderTab(document, new Error("refused"), {
    issue: "CORE-1",
    tasks: [
      {
        document: { artifact_id: document.id, version: 1 },
        needs: null,
        steps: [
          stepRecord({
            id: "known-run",
            task: "t1",
            plan_document: { artifact_id: document.id, version: 1 },
          }),
        ],
        task: "t1",
      },
    ],
  });
  await screen.findByText("Could not load the plan's tasks.");
  const unmatched = within(
    await screen.findByRole("region", { name: "Runs without a matching plan task" })
  );
  expect(unmatched.getByRole("button", { name: "Runs of t1 (1)" })).toBeVisible();
  expect(screen.queryByText(/^Experiment /)).toBeNull();
});

test("the Plan shows loading until the steps read confirms an issue has no recorded runs", async () => {
  const read = Promise.withResolvers<Response>();
  renderTab(undefined, blocks, () => read.promise);
  expect(screen.getByText("Loading steps…")).toBeVisible();
  expect(screen.queryByText("No step of this issue has run in Legion.")).toBeNull();

  read.resolve(Response.json({ issue: "CORE-1", tasks: [] }));
  const empty = await screen.findByText("No step of this issue has run in Legion.");
  expect(empty).toBeVisible();
  expect(screen.queryByText("Loading steps…")).toBeNull();
  expect(screen.queryByRole("table")).toBeNull();
});

test.each([
  { label: "recorded", line: "Needs prior-task, prepare", needs: ["prior-task", "prepare"] },
  { label: "unknown", line: "Needs not recorded", needs: null },
  { label: "empty", line: null, needs: [] },
])(
  "the Plan draws $label needs from the recorded plan, not the document's pointers",
  async ({ line, needs }) => {
    const user = userEvent.setup();
    const document = {
      ...plan(),
      versions: [
        {
          authors: null,
          created_at: "2026-10-01T00:00:00Z",
          named: false,
          number: 2,
          summary: null,
        },
      ],
    };
    const recordedDocument = { artifact_id: document.id, version: 1 };
    const item: PlanItem = {
      block_id: "t1",
      issue: "CORE-1",
      item_id: "selected-plan/t1",
      kind: "legion",
      plan_document: recordedDocument,
      plan_id: "selected-plan",
      steps: [{ name: "reviewer", state: "not started", step: 3 }],
      task_id: "t1",
      title: "Draw the panel.",
    };
    renderTab(
      document,
      blocks,
      {
        issue: "CORE-1",
        tasks: [
          {
            document: recordedDocument,
            needs: needs === null ? null : [...needs],
            planned: [{ name: "reviewer", state: "not started", step: 3 }],
            steps: [
              stepRecord({
                id: "known-run",
                plan_document: recordedDocument,
                plan_id: "selected-plan",
                task: "t1",
              }),
            ],
            task: "t1",
          },
        ],
      },
      [item]
    );

    const task = within(await screen.findByTestId("plan-task"));
    await within(task.getByTestId("plan-task-needs")).findByRole("link", {
      name: "Add the routes.",
    });
    await user.click(await task.findByRole("button", { name: "Runs of t1 (1)" }));
    const table = task.getByRole("table", { name: "Steps of task t1" });
    expect(within(table).getByText("Plan version 1")).toBeVisible();
    if (line === null) {
      expect(task.queryByText(/^Needs /)).toBeNull();
    } else {
      expect(task.getByText(line)).toBeVisible();
    }
    expect(screen.queryByText("No step of this issue has run in Legion.")).toBeNull();
  }
);

test("the Plan shows a planned task with no run rather than an issue-level empty state", async () => {
  const user = userEvent.setup();
  const document = plan();
  renderTab(document, blocks, {
    issue: "CORE-1",
    tasks: [
      {
        document: { artifact_id: document.id, version: 1 },
        needs: ["prepare"],
        planned: [{ name: "reviewer", state: "not started", step: 3 }],
        steps: [],
        task: "t1",
      },
    ],
  });

  const task = within(await screen.findByTestId("plan-task"));
  await user.click(await task.findByRole("button", { name: "Runs of t1 (0)" }));
  expect(task.getByText("Needs prepare")).toBeVisible();
  expect(task.getByText("No step of task t1 has run yet.")).toBeVisible();
  expect(screen.queryByText("No step of this issue has run in Legion.")).toBeNull();
});

test("the Plan reports a steps read failure and draws the issue's variant after Retry", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const read = spyOn(api, "listSteps").mockRejectedValue(
      new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" })
    );
    try {
      renderTab(undefined);
      await tick(0);
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain("Could not load Legion runs: the database is busy");
      expect(screen.queryByText("Loading steps…")).toBeNull();
      expect(screen.queryByText("No step of this issue has run in Legion.")).toBeNull();
      expect(screen.queryByText(/^Experiment /)).toBeNull();

      read.mockResolvedValue({
        issue: "CORE-1",
        tasks: [
          {
            document: null,
            needs: null,
            steps: [
              stepRecord({
                experiment: "planning",
                id: "docs-implement-1",
                task: "docs",
                variant: "b",
              }),
              stepRecord({
                attempt: 2,
                experiment: "planning",
                id: "docs-review-1",
                result: "stopped",
                role: "reviewer",
                step: 3,
                task: "docs",
                type: "review",
                variant: "b",
              }),
            ],
            task: "docs",
          },
          {
            document: null,
            needs: null,
            steps: [stepRecord({ id: "default-plan-1", role: "planner", step: 1, type: "plan" })],
            task: "default",
          },
        ],
      });
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(read).toHaveBeenCalledTimes(2);
      expect(read).toHaveBeenCalledWith("CORE-1");
      expect(screen.queryByRole("alert")).toBeNull();

      const variant = screen.getByText("Experiment planning: variant b");
      const runs = within(
        screen.getByRole("region", { name: "Runs without a matching plan task" })
      );
      await user.click(runs.getByRole("button", { name: "Runs of docs (2)" }));
      await user.click(runs.getByRole("button", { name: "Runs of default (1)" }));
      const tables = runs.getAllByRole("table");
      expect(tables.map((table) => table.getAttribute("aria-label"))).toEqual([
        "Steps of task docs",
        "Steps of task default",
      ]);
      expect(
        tables.map((table) =>
          within(table)
            .getAllByRole("row")
            .slice(1)
            .map((row) => {
              const cells = within(row).getAllByRole("cell");
              return [0, 1, 2, 5, 8].map((column) => cells[column]?.textContent);
            })
        )
      ).toEqual([
        [
          ["2", "implementer", "implementation", "1", "passed"],
          ["3", "reviewer", "review", "2", "stopped"],
        ],
        [["1", "planner", "plan", "1", "passed"]],
      ]);
      const first = runs.getByRole("table", { name: "Steps of task docs" });
      expect(
        variant.compareDocumentPosition(first) & Node.DOCUMENT_POSITION_FOLLOWING
      ).toBeTruthy();
      expect(screen.getAllByText(/^Experiment /)).toHaveLength(1);
    } finally {
      restore?.();
      restore = undefined;
      read.mockRestore();
    }
  });
});

test("the Plan keeps previously drawn runs under a later steps read failure", async () => {
  await onFakeClock(async () => {
    const user = userOnFakeClock();
    const answer: IssueSteps = {
      issue: "CORE-1",
      tasks: [
        {
          document: null,
          needs: null,
          steps: [stepRecord({ id: "implement-1" })],
          task: "default",
        },
      ],
    };
    const read = spyOn(api, "listSteps").mockResolvedValue(answer);
    try {
      const { client } = renderTab(undefined);
      await tick(0);
      await user.click(screen.getByRole("button", { name: "Runs of default (1)" }));
      const table = screen.getByRole("table", { name: "Steps of task default" });
      expect(within(table).getByRole("cell", { name: "passed" })).toBeVisible();

      read.mockRejectedValue(
        new ApiError(503, { code: "DATABASE_BUSY", error: "the database is busy" })
      );
      refreshQueries(client, [{ exact: true, queryKey: issueStepsQuery("CORE-1").queryKey }]);
      await tick(1_000, 100);
      const alert = screen.getByRole("alert");
      expect(alert.textContent).toContain("Could not load Legion runs: the database is busy");
      expect(alert.compareDocumentPosition(table) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
      expect(within(table).getByRole("cell", { name: "passed" })).toBeVisible();

      read.mockResolvedValue(answer);
      await user.click(within(alert).getByRole("button", { name: "Retry" }));
      await tick(0);
      expect(read).toHaveBeenCalledTimes(3);
      expect(screen.queryByRole("alert")).toBeNull();
      expect(within(table).getByRole("cell", { name: "passed" })).toBeVisible();
    } finally {
      restore?.();
      restore = undefined;
      read.mockRestore();
    }
  });
});
