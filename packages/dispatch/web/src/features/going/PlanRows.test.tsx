import { afterEach, beforeEach, expect, spyOn, test } from "bun:test";
import type { paths } from "@legion/contracts/dispatch-api-v2";
import { cleanup, screen, within } from "@testing-library/react";
import userEvent from "@testing-library/user-event";
import { useState } from "react";

import { renderWithQueries } from "../../__tests__/query-provider";
import { api } from "../../api/client";
import type { IssueReferenceSummary } from "../../api/types";
import { pillShapeClassName } from "../../components/Pill";
import { badgeSelectBadge } from "../issue/badge-select";
import { PlannedChanges } from "./PlannedChanges";
import type { Plan, PlanDraft, PlanRow, RowEdits } from "./plan-rows";
import { PlanCard } from "./PlanRows";

type EditArtifact =
  paths["/api/v2/artifacts/{id}/edits"]["post"]["requestBody"]["content"]["application/json"];

function waitingPlan(rows: PlanRow[]): Plan {
  return {
    mode: "ask",
    plan: 1,
    rows,
    run: "run-1",
    state: "waiting",
    summary: "Review the proposed changes.",
    version: "reviewed-version",
  };
}

function update(row: number, issue: string, before: RowEdits, after: RowEdits): PlanRow {
  return {
    after,
    arguments: { issue, ...after },
    before,
    class: "field",
    fields: Object.keys(after),
    issue,
    item: issue,
    needs: [],
    row,
    state: "waiting",
    tool: "dispatch_issue_update",
  };
}

const plan = waitingPlan([
  update(
    0,
    "DEMO-10",
    { labels: ["board", "legacy"], priority: null },
    { labels: ["board", "accessibility"], priority: 2 }
  ),
  update(1, "DEMO-11", { title: "Original title" }, { title: "Proposed title" }),
  update(2, "DEMO-12", { priority: 3 }, { priority: 0 }),
]);

function renderCard(
  plan: Plan,
  unticked: number[] = [],
  edits: [number, RowEdits][] = [],
  rowsOnPage?: readonly PlanRow[]
) {
  const changes: PlanDraft[] = [];
  function Card() {
    const [draft, setDraft] = useState<PlanDraft>({
      edits: new Map(edits),
      plan: plan.plan,
      run: plan.run,
      unticked: new Set(unticked),
    });
    const props = {
      draft,
      onDraftChange(next: PlanDraft) {
        changes.push(next);
        setDraft(next);
      },
      plan,
    };
    return rowsOnPage === undefined ? (
      <PlanCard {...props} />
    ) : (
      <PlannedChanges {...props} rows={rowsOnPage} />
    );
  }
  renderWithQueries(<Card />);
  return changes;
}

function card() {
  return within(screen.getByRole("region", { name: "Plan" }));
}

function drawnRow(wireRow: number, region = card()) {
  const row = region
    .getAllByTestId("going-plan-row")
    .find((element) => element.dataset.row === String(wireRow));
  if (row === undefined) throw new Error(`The card did not draw wire row ${wireRow}.`);
  return within(row);
}

function fieldOf(wireRow: number, field: string, region = card()) {
  const line = drawnRow(wireRow, region)
    .getAllByTestId("going-plan-field")
    .find((element) => element.dataset.field === field);
  if (line === undefined) throw new Error(`Wire row ${wireRow} did not draw ${field}.`);
  return within(line);
}

let issueSummary: { mockRestore(): void } | undefined;
beforeEach(() => {
  issueSummary = spyOn(api, "getIssueSummary").mockImplementation(async (key) => ({
    documents: [],
    key,
    project: "DEMO",
    status: "in_progress",
    title: `Issue ${key}`,
  }));
});
afterEach(() => {
  cleanup();
  issueSummary?.mockRestore();
});

test("the standalone waiting card numbers the changes from one and shows the current selection", async () => {
  const user = userEvent.setup();
  renderCard(plan, [2]);

  expect(card().getByText("Review the proposed changes.")).toBeVisible();
  expect(card().getByTestId("going-plan-mode")).toHaveTextContent("Approval: Ask");
  expect(card().getAllByTestId("going-plan-row").map((row) => row.dataset.row)).toEqual([
    "0",
    "1",
    "2",
  ]);
  expect(drawnRow(0).getByText(/^(?:Change )?1\.?$/u)).toBeVisible();
  expect(drawnRow(1).getByText(/^(?:Change )?2\.?$/u)).toBeVisible();
  expect(drawnRow(2).getByText(/^(?:Change )?3\.?$/u)).toBeVisible();
  expect(drawnRow(0).getByRole("checkbox")).toBeChecked();
  expect(drawnRow(1).getByRole("checkbox")).toBeChecked();
  expect(drawnRow(2).getByRole("checkbox")).not.toBeChecked();

  await user.click(drawnRow(0).getByRole("checkbox"));
  expect(drawnRow(0).getByRole("checkbox")).not.toBeChecked();
  expect(drawnRow(1).getByRole("checkbox")).toBeChecked();
  expect(drawnRow(2).getByRole("checkbox")).not.toBeChecked();
});

test("showing a waiting plan and changing its draft send only issue summary reads", async () => {
  const user = userEvent.setup();
  issueSummary?.mockRestore();
  issueSummary = undefined;
  const requests: string[] = [];
  const fetch = spyOn(globalThis, "fetch").mockImplementation((async (
    input: RequestInfo | URL,
    init?: RequestInit
  ) => {
    const path = String(input);
    const method = init?.method ?? "GET";
    requests.push(`${method} ${path}`);
    const key = /^\/api\/v1\/issues\/(DEMO-1[012])\/summary$/u.exec(path)?.[1];
    if (method !== "GET" || key === undefined) throw new Error(`Unexpected ${method} ${path}`);
    return Response.json({
      documents: [],
      key,
      project: "DEMO",
      status: "in_progress",
      title: `Issue ${key}`,
    } satisfies IssueReferenceSummary);
  }) as typeof globalThis.fetch);

  try {
    renderCard(plan);
    await card().findByText("Issue DEMO-10");
    await card().findByText("Issue DEMO-11");
    await card().findByText("Issue DEMO-12");
    expect(fieldOf(0, "priority").getByTestId("going-plan-now")).toHaveTextContent("No priority");
    expect(fieldOf(0, "priority").getByTestId("going-plan-next")).toHaveTextContent("P2");
    const reads = [
      "GET /api/v1/issues/DEMO-10/summary",
      "GET /api/v1/issues/DEMO-11/summary",
      "GET /api/v1/issues/DEMO-12/summary",
    ];
    expect([...requests].sort()).toEqual(reads);

    await user.click(drawnRow(1).getByRole("checkbox"));
    await user.click(fieldOf(0, "priority").getByRole("button", { name: "Edit priority" }));
    const options = await screen.findByRole("listbox", { name: "Priority of DEMO-10 options" });
    await user.click(within(options).getByRole("option", { name: "P1" }));

    expect(drawnRow(1).getByRole("checkbox")).not.toBeChecked();
    expect(fieldOf(0, "priority").getByTestId("going-plan-next")).toHaveTextContent("P1");
    expect([...requests].sort()).toEqual(reads);
  } finally {
    cleanup();
    fetch.mockRestore();
  }
});

test("editing the first row updates only that draft value and preserves the other rows", async () => {
  const user = userEvent.setup();
  const changes = renderCard(plan, [2], [[1, { title: "Previously edited title" }]]);
  expect(fieldOf(0, "priority").getByTestId("going-plan-next")).toHaveTextContent("P2");

  await user.click(fieldOf(0, "priority").getByRole("button", { name: "Edit priority" }));
  const options = await screen.findByRole("listbox", { name: "Priority of DEMO-10 options" });
  await user.click(within(options).getByRole("option", { name: "P1" }));

  const priority = fieldOf(0, "priority");
  expect(priority.getByTestId("going-plan-now")).toHaveTextContent("No priority");
  expect(priority.getByTestId("going-plan-next")).toHaveTextContent("P1");
  expect(priority.getByTestId("going-plan-edited")).toHaveTextContent("Edited");
  expect(fieldOf(0, "labels").getByTestId("going-plan-next")).toHaveTextContent("accessibility");
  expect(fieldOf(1, "title").getByTestId("going-plan-next")).toHaveTextContent(
    "Previously edited title"
  );
  expect(fieldOf(2, "priority").getByTestId("going-plan-next")).toHaveTextContent("P0");
  expect(drawnRow(2).getByRole("checkbox")).not.toBeChecked();
  expect(changes).toEqual([
    {
      edits: new Map<number, RowEdits>([
        [1, { title: "Previously edited title" }],
        [0, { priority: 1 }],
      ]),
      plan: 1,
      run: "run-1",
      unticked: new Set([2]),
    },
  ]);
});

test("labels use the issue's chip shape and mark additions and removals", async () => {
  renderCard(plan);
  await card().findByText("Issue DEMO-10");
  await card().findByText("Issue DEMO-11");
  await card().findByText("Issue DEMO-12");

  const labels = within(fieldOf(0, "labels").getByTestId("going-plan-next"));
  const kept = labels.getByText("board");
  const added = labels.getByText("accessibility", { selector: "ins" });
  const removed = labels.getByText("legacy", { selector: "del" });
  for (const chip of [kept, added, removed]) {
    expect(chip).toHaveClass(...pillShapeClassName.split(" "));
  }
});

test("the proposed priority appears as the P2 badge rather than a raw number", async () => {
  renderCard(plan);
  await card().findByText("Issue DEMO-10");
  await card().findByText("Issue DEMO-11");
  await card().findByText("Issue DEMO-12");

  const next = fieldOf(0, "priority").getByTestId("going-plan-next");
  expect(next).toHaveTextContent(/^P2$/u);
  expect(within(next).getByText("P2")).toHaveClass(...badgeSelectBadge.split(" "));

  renderCard(plan, [], [], plan.rows?.slice(0, 1) ?? []);
  const onPage = within(screen.getByRole("region", { name: "Planned changes" }));
  await onPage.findByText("Issue DEMO-10");
  expect(onPage.getAllByTestId("going-plan-row").map((row) => row.dataset.row)).toEqual(["0"]);
  const pagePriority = fieldOf(0, "priority", onPage).getByTestId("going-plan-next");
  expect(pagePriority).toHaveTextContent(/^P2$/u);
  expect(within(pagePriority).getByText("P2")).toHaveClass(...badgeSelectBadge.split(" "));
});

test("a document row shows its sentences before opening the ordered two-block diff", async () => {
  const user = userEvent.setup();
  const edit = {
    ops: [
      { op: "replace", find: "The window is three days.", with: "The window is seven days." },
      { op: "replace", find: "Ask the lead.", with: "Ask the reviewer." },
    ],
    summary: "Extend the review window. Change who reviews.",
  } satisfies EditArtifact;
  // E4 does not store text rows. This fixture exercises E5's document projection, not storage.
  renderCard(
    waitingPlan([
      {
        after: null,
        arguments: { artifact: "0190c7d2-1111-7222-8333-444444444444", ...edit },
        before: null,
        class: "field",
        issue: "DEMO-10",
        item: "0190c7d2-1111-7222-8333-444444444444",
        needs: [],
        row: 0,
        state: "waiting",
        tool: "dispatch_doc_edit",
      },
    ])
  );

  const row = drawnRow(0);
  const sentences = row.getByTestId("going-plan-sentences");
  const summary = row.getByText("The diff", { selector: "summary" });
  const details = summary.closest("details");
  if (!(details instanceof HTMLDetailsElement)) throw new Error("The diff has no disclosure.");
  expect(details.open).toBe(false);
  expect(details).not.toContainElement(sentences);
  expect(sentences).toBeVisible();
  expect(sentences).toHaveTextContent("Extend the review window. Change who reviews.");

  await user.click(summary);

  expect(details.open).toBe(true);
  const pieces = within(details).getAllByTestId("going-plan-diff-piece");
  expect(
    pieces.map((piece) => ({
      removed: piece.querySelector("del")?.textContent,
      added: piece.querySelector("ins")?.textContent,
    }))
  ).toEqual([
    { removed: "three", added: "seven" },
    { removed: "lead", added: "reviewer" },
  ]);
  for (const piece of pieces) expect(piece).toBeVisible();
});
