/** @stack real The command bar runs a change request through the plan card: the Do row, the plan's
 *  rows, an unticked row, the approval, the rows that landed and Undo. The test stack plans with no
 *  model, so the page's network answers the capability and the run routes with one fixed run. */
import type { Page, Route } from "@playwright/test";

import { createIssue, createProject } from "./api";
import { modKey } from "./keyboard-palette";
import { expect, test } from "./test";

const RUN = "run-plan-card";
const words = "set the hull survey to P1 and the sextant work to P2";

interface Seeded {
  readonly hull: string;
  readonly sextant: string;
}

interface Answered {
  readonly reviews: unknown[];
  undos: number;
}

type Phase = "waiting" | "landed" | "undone";

function rowsOf(seeded: Seeded, phase: Phase) {
  return [seeded.hull, seeded.sextant].map((key, row) => ({
    after: { priority: row + 1 },
    arguments: {},
    before: { priority: null, priority_from: null, resolved_priority: null },
    class: "field",
    fields: ["priority"],
    issue: key,
    item: key,
    needs: [],
    row,
    state: phase === "waiting" ? "waiting" : row === 0 ? "done" : "skipped",
    tool: "dispatch_update_issue",
  }));
}

function planOf(seeded: Seeded, phase: Phase) {
  return {
    mode: "ask",
    plan: 1,
    rows: rowsOf(seeded, phase),
    run: RUN,
    state: phase === "waiting" ? "waiting" : "done",
    summary: "",
    titles: { [seeded.hull]: "Hull plating survey", [seeded.sextant]: "Sextant calibration" },
    version: "v1",
  };
}

function runOf(seeded: Seeded, phase: Phase) {
  return {
    continues: null,
    conversation: "conversation-plan-card",
    created_at: "2026-12-28T00:00:00Z",
    finished_at: null,
    first_step_at: null,
    first_text_at: null,
    id: RUN,
    issues: [],
    level: "standard",
    line: "do",
    mode: "ask",
    plan: planOf(seeded, phase),
    state: phase === "waiting" ? "waiting" : "done",
    stop_reason: null,
    undoable: phase === "landed",
    used: { calls: 1, tokens: 0, working_ms: 0 },
    words,
  };
}

async function answerTheRun(page: Page, seeded: Seeded): Promise<Answered> {
  const answered: Answered = { reviews: [], undos: 0 };
  let phase: Phase = "waiting";
  const json = (route: Route, body: unknown, status = 200) => route.fulfill({ json: body, status });
  await page.route("**/api/v1/going/capability", (route) =>
    json(route, {
      answer: { configured: false, model: "" },
      can_change: true,
      model_configured: false,
    })
  );
  await page.route("**/api/v2/going-runs", (route) => json(route, runOf(seeded, phase), 201));
  await page.route(`**/api/v2/going-runs/${RUN}`, (route) => json(route, runOf(seeded, phase)));
  await page.route(`**/api/v2/going-runs/${RUN}/events`, (route) =>
    route.fulfill({
      body:
        route.request().headers()["last-event-id"] === undefined
          ? `id: 1\nevent: call\ndata: {"label":"Read ${seeded.hull}"}\n\n` +
            `id: 2\nevent: plan\ndata: {"plan":1,"state":"waiting"}\n\n`
          : "",
      contentType: "text/event-stream",
    })
  );
  await page.route(`**/api/v2/going-runs/${RUN}/plan-review`, (route) => {
    answered.reviews.push(route.request().postDataJSON());
    phase = "landed";
    return json(route, planOf(seeded, phase));
  });
  await page.route(`**/api/v2/going-runs/${RUN}/reversal`, (route) => {
    answered.undos += 1;
    phase = "undone";
    return json(route, { lines: [], run: RUN });
  });
  return answered;
}

test("the bar runs a change: the Do row, the plan's rows, an unticked row, the approval, the landed row and Undo", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const seeded = {
    hull: (await createIssue({ project: "CORE", title: "Hull plating survey" })).key,
    sextant: (await createIssue({ project: "CORE", title: "Sextant calibration" })).key,
  };
  const answered = await answerTheRun(page, seeded);

  await page.goto("/projects/CORE/issues");
  await expect(page.getByRole("link", { name: /Hull plating survey/u })).toBeVisible();
  await page.locator("body").focus();
  await page.keyboard.press(`${await modKey(page)}+k`);
  const bar = page.getByRole("dialog", { name: "Search" });
  await bar.getByRole("combobox", { name: "Search" }).fill(words);
  const doRow = bar.getByRole("option").first();
  await expect(doRow).toHaveId("search-option-do");
  await expect(doRow).toContainText(`Do: ${words}`);
  await expect(doRow).toHaveAttribute("aria-selected", "true");
  await page.keyboard.press("Enter");

  const plan = bar.getByRole("region", { name: "Plan" });
  await expect(plan).toContainText("2 changes on 2 issues");
  const ticks = plan.getByRole("checkbox");
  await expect(ticks).toHaveCount(2);
  await expect(ticks.nth(0)).toHaveAccessibleName(
    `Set the priority of “Hull plating survey” ${seeded.hull}`
  );
  await expect(ticks.nth(1)).toHaveAccessibleName(
    `Set the priority of “Sextant calibration” ${seeded.sextant}`
  );
  await ticks.nth(1).click();
  await expect(ticks.nth(1)).toHaveAttribute("aria-checked", "false");
  await plan.getByRole("button", { name: "Approve 1" }).click();

  await expect(bar.getByTestId("plan-run").getByText("Made 1 change").first()).toBeVisible();
  await expect(plan.locator('[data-plan-row="0"]')).toContainText("Done");
  await expect(plan.locator('[data-plan-row="1"]')).toContainText("Skipped");
  expect(answered.reviews).toEqual([
    {
      decision: "approve",
      plan: 1,
      rows: [
        { row: 0, tick: true },
        { row: 1, tick: false },
      ],
      version: "v1",
    },
  ]);

  await bar.getByRole("button", { name: "Undo" }).click();
  await expect(bar.getByTestId("plan-run").getByText("Undone").first()).toBeVisible();
  expect(answered.undos).toBe(1);
});
