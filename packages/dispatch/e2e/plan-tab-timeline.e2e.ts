/** @stack real today's Plan tab draws the timeline that the server reads from the stored plan and
 *  its runs, above the plan's steps */
import type { Locator, Page } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject, putStep } from "./api";
import { putPlan } from "./issue-page-m";
import { expectView, viewPanel } from "./issue-views";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

const WIRE = "Wire the parser into the page.";
const TASKS = [
  { id: "t2", label: WIRE, needs: ["t1"] },
  { id: "t1", label: "Build the parser.", needs: [] },
  { id: "t3", label: "Read the wired rows back.", needs: ["t2"] },
];
const STEPS = ["planner", "implementer", "tester", "reviewer"];
const HOUR = 3_600_000;

function planText(key: string): string {
  const tasks = TASKS.map(({ id, label, needs }) => {
    const refs = needs.map((need) => `dispatch://${key}/artifact/plan-md#b-${need}`).join(" ");
    return `:::plan_task{#${id}${refs === "" ? "" : ` needs="${refs}"`}}\n${label}\n:::\n`;
  });
  const lines = Array.from(
    { length: 40 },
    (_, index) => `Line ${index + 1} of the written plan.\n`
  );
  return [...tasks, ...lines].join("\n");
}

function hoursAgo(hours: number): string {
  return new Date(Date.now() - hours * HOUR).toISOString();
}

async function seedPlan(): Promise<string> {
  await createProject({ key: "PTT", name: "Plan timeline" });
  const { key } = await createIssue({ project: "PTT", title: "Ship the parser" });
  const { artifact } = await createIssueArtifact(key, {
    content: planText(key),
    name: "plan.md",
  });
  await putPlan(
    key,
    TASKS.map(({ id, needs }) => ({ id, needs, steps: [...STEPS] })),
    artifact.id
  );
  const implementer = {
    agent: "legion-implementer",
    generation: 1,
    kind: "step" as const,
    role: "implementer",
    step: 2,
    type: "implementation",
  };
  await putStep(key, crypto.randomUUID(), {
    ...implementer,
    ended_at: hoursAgo(4),
    result: "passed",
    session: "t1-implementer",
    started_at: hoursAgo(6),
    task: "t1",
  });
  await putStep(key, crypto.randomUUID(), {
    ...implementer,
    session: "t2-implementer",
    started_at: hoursAgo(2),
    task: "t2",
  });
  return key;
}

async function openPlan(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  const chart = viewPanel(page, "Plan").locator("section[data-timeline]");
  await expect(chart).toBeVisible();
  return chart;
}

function rowKeys(chart: Locator): Promise<(string | null)[]> {
  return chart
    .locator("[data-timeline-task]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-timeline-task")));
}

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab twice and presses
// a task's name twice.
test("today's Plan tab draws the timeline above the steps and in their order, a press on a task goes to its step, and a reload keeps it there @phone", async ({
  page,
}) => {
  const key = await seedPlan();
  const chart = await openPlan(page, key);
  const panel = viewPanel(page, "Plan");
  const text = panel.getByRole("textbox", { name: "Document editor" });
  const steps = panel.getByTestId("plan-tasks");
  await expect(steps.getByTestId("plan-task")).toHaveCount(3);
  const [written, drawn, listed] = await Promise.all([
    text.boundingBox(),
    chart.boundingBox(),
    steps.boundingBox(),
  ]);
  if (written === null || drawn === null || listed === null) throw new Error("a part has no box");
  expect(written.y + written.height).toBeLessThanOrEqual(drawn.y);
  expect(drawn.y + drawn.height).toBeLessThanOrEqual(listed.y);
  const order = await steps
    .getByTestId("plan-task")
    .evaluateAll((cards) => cards.map((card) => card.getAttribute("data-plan-task")));
  expect(order).toEqual(["t2", "t1", "t3"]);
  await expect.poll(() => rowKeys(chart)).toEqual(order);
  await assertPageFits(page);

  const step = text.getByText(WIRE, { exact: true });
  const name = chart.locator('[data-timeline-task="t2"]').getByText(WIRE, { exact: true });
  for (const press of ["first", "second"]) {
    await name.scrollIntoViewIfNeeded();
    await expect(step, `the step before the ${press} press`).not.toBeInViewport();
    await name.click();
    await expect(step, `the ${press} press goes to the step`).toBeInViewport();
    await expect(page).toHaveURL(new RegExp(`/issues/${key}/plan#b-t2$`));
  }

  await page.reload();
  await expect(chart).toBeVisible();
  await expect(step, "the reload keeps the place").toBeInViewport();
  await expect(page).toHaveURL(new RegExp(`/issues/${key}/plan#b-t2$`));
  await assertPageFits(page);
});

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab and presses
// fourteen keys.
test("on today's Plan tab a focused row of the timeline takes its keys, and the page and the written plan keep theirs", async ({
  page,
}) => {
  const key = await seedPlan();
  const chart = await openPlan(page, key);
  const rows = chart.locator("[data-timeline-task]");
  await expect(rows).toHaveCount(3);
  const inChart = () => chart.evaluate((part) => part.contains(document.activeElement));

  await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
  for (const key of ["ArrowDown", "j", "Tab"]) {
    await page.keyboard.press(key);
    expect(await inChart(), `${key} from the page`).toBe(false);
  }

  await rows.nth(0).focus();
  await page.keyboard.press("ArrowDown");
  await expect(rows.nth(1)).toBeFocused();
  await page.keyboard.press("End");
  await expect(rows.nth(2)).toBeFocused();
  await page.keyboard.press("Home");
  await expect(rows.nth(0)).toBeFocused();
  await page.keyboard.press("f");
  await expect(rows.nth(0).locator("[data-timeline-run]")).toBeFocused();
  await page.keyboard.press("Escape");
  await expect(rows.nth(0)).toBeFocused();
  await page.keyboard.press("/");
  await expect(page.getByRole("dialog", { name: "Search" })).toBeVisible();
  await page.keyboard.press("Escape");
  await expect(page.getByRole("dialog", { name: "Search" })).toHaveCount(0);

  const text = viewPanel(page, "Plan").getByRole("textbox", { name: "Document editor" });
  await text.getByText("Line 40 of the written plan.", { exact: true }).click();
  for (const key of ["ArrowUp", "Home", "End"]) {
    await page.keyboard.press(key);
    await expect(text, `${key} in the written plan`).toBeFocused();
  }
  await page.keyboard.press("Enter");
  await page.keyboard.press("/");
  await expect(page.getByRole("menu", { name: "Insert" })).toBeVisible();
  expect(await inChart()).toBe(false);
});
