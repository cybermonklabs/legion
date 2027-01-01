/** @stack real today's Plan tab draws the timeline that the server reads from the stored plan and
 *  its runs, at the top of the tab */
import type { Locator, Page, Route } from "@playwright/test";

import { createIssue, createIssueArtifact, createProject, getArtifactBlocks, putStep } from "./api";
import { putPlan } from "./issue-page-m";
import { expectView, viewButton, viewPanel } from "./issue-views";
import { settledValue } from "./settled";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

const WIRE = "Wire the parser into the page.";
const TASKS = [
  { id: "t2", label: WIRE, needs: ["t1"] },
  { id: "t1", label: "Build the parser.", needs: [] },
  { id: "t3", label: "Read the wired rows back.", needs: ["t2"] },
];
const FIRST = "Where the parser starts";
const LAST = "Checks";
const STEPS = ["planner", "implementer", "tester", "reviewer"];
const HOUR = 3_600_000;

function lines(what: string, count: number): string[] {
  return Array.from({ length: count }, (_, index) => `${what} ${index + 1} of the written plan.\n`);
}

function planText(key: string): string {
  const tasks = TASKS.map(({ id, label, needs }) => {
    const refs = needs.map((need) => `dispatch://${key}/artifact/plan-md#b-${need}`).join(" ");
    return `:::plan_task{#${id}${refs === "" ? "" : ` needs="${refs}"`}}\n${label}\n:::\n`;
  });
  return [
    `## ${FIRST}\n`,
    ...lines("Reason", 12),
    ...tasks,
    ...lines("Line", 40),
    `## ${LAST}\n`,
    ...lines("Check", 10),
  ].join("\n");
}

function hoursAgo(hours: number): string {
  return new Date(Date.now() - hours * HOUR).toISOString();
}

async function seedPlan(): Promise<{ readonly artifact: string; readonly key: string }> {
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
  return { artifact: artifact.id, key };
}

function timelineOf(page: Page): Locator {
  return viewPanel(page, "Plan").locator("section[data-timeline]");
}

function placeOf(page: Page): Locator {
  return viewPanel(page, "Plan").getByTestId("plan-timeline-place");
}

function textOf(page: Page): Locator {
  return viewPanel(page, "Plan").getByRole("textbox", { name: "Document editor" });
}

async function openPlan(page: Page, key: string): Promise<Locator> {
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  const chart = timelineOf(page);
  await expect(chart).toBeVisible();
  return chart;
}

function rowKeys(chart: Locator): Promise<(string | null)[]> {
  return chart
    .locator("[data-timeline-task]")
    .evaluateAll((rows) => rows.map((row) => row.getAttribute("data-timeline-task")));
}

async function holdTheTimeline(page: Page, key: string): Promise<() => Promise<void>> {
  const gate = Promise.withResolvers<void>();
  const read = new RegExp(`/api/v2/issues/${key}/timeline`);
  const held = async (route: Route) => {
    await gate.promise;
    await route.fallback();
  };
  await page.route(read, held);
  return async () => {
    gate.resolve();
    await page.unroute(read, held);
  };
}

function topOf(part: Locator): Promise<number> {
  return part.evaluate((element) => element.getBoundingClientRect().top);
}

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab twice and presses
// a task's name twice.
test("today's Plan tab opens on the timeline above the plan's text and steps, its rows in the steps' order, a press on a task goes to its step, and a reload keeps it there @phone", async ({
  page,
}) => {
  const { key } = await seedPlan();
  const chart = await openPlan(page, key);
  await expect(chart, "the tab opens on the timeline").toBeInViewport();
  const panel = viewPanel(page, "Plan");
  const text = textOf(page);
  const steps = panel.getByTestId("plan-tasks");
  await expect(steps.getByTestId("plan-task")).toHaveCount(3);
  const [drawn, written, listed] = await settledValue(
    "the boxes of the chart, text and steps",
    () => Promise.all([chart.boundingBox(), text.boundingBox(), steps.boundingBox()])
  );
  if (written === null || drawn === null || listed === null) throw new Error("a part has no box");
  expect(drawn.y + drawn.height).toBeLessThanOrEqual(written.y);
  expect(written.y + written.height).toBeLessThanOrEqual(listed.y);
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

// SLOW(>=2s): seeds a plan of three tasks with two runs and loads today's Plan tab with the
// timeline's read held, then lets it through.
test("while the timeline is read its place keeps the plan's text below the first screen, and the chart takes the place @phone", async ({
  page,
}) => {
  const { key } = await seedPlan();
  const release = await holdTheTimeline(page, key);
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  const place = placeOf(page);
  await expect(place, "the place stands while the read is held").toBeInViewport();
  await expect(place.getByRole("status", { name: "Timeline loading" })).toBeVisible();
  const text = textOf(page);
  await expect(text).toBeVisible();
  const screenHeight = await page.evaluate(() => window.innerHeight);
  expect(await topOf(text), "the text starts below the first screen").toBeGreaterThanOrEqual(
    screenHeight
  );
  await release();
  await expect(timelineOf(page)).toBeInViewport();
  await expect(place).toHaveCount(0);
  expect(await page.evaluate(() => window.scrollY)).toBe(0);
});

// SLOW(>=2s): seeds an issue with a written plan and no work, and loads today's Plan tab with
// the timeline's read held, then lets it through.
test("an issue whose own read and plan show no work never opens a place for the timeline and draws no chart @phone", async ({
  page,
}) => {
  await createProject({ key: "PTS", name: "Plan timeline small" });
  const { key } = await createIssue({ project: "PTS", title: "Rename a flag" });
  await createIssueArtifact(key, { content: "Rename the flag and its help.\n", name: "plan.md" });
  await page.addInitScript(() => {
    const watch = new MutationObserver(() => {
      if (document.querySelector('[data-testid="plan-timeline-place"]') === null) return;
      document.documentElement.dataset.seenPlace = "";
      watch.disconnect();
    });
    watch.observe(document, { attributes: true, childList: true, subtree: true });
  });
  const release = await holdTheTimeline(page, key);
  await page.goto(`/issues/${key}/plan`);
  await expectView(page, "Plan");
  await expect(textOf(page)).toBeVisible();
  const answered = page.waitForResponse(new RegExp(`/api/v2/issues/${key}/timeline`));
  await release();
  expect((await answered).ok()).toBe(true);
  expect(await settledValue("charts after the answer", () => timelineOf(page).count())).toBe(0);
  expect(
    await page.locator("html").getAttribute("data-seen-place"),
    "the place never opened"
  ).toBeNull();
});

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab four times, each
// time with the timeline's read held until the page has landed on a heading of the plan's text.
test("a link to a heading of the plan's text keeps the heading where the page put it when the timeline arrives above the text @phone", async ({
  page,
}) => {
  const { artifact, key } = await seedPlan();
  const headings = (await getArtifactBlocks(artifact))
    .filter((block) => block.type === "heading")
    .sort((one, other) => one.from - other.from)
    .map((block) => block.id);
  expect(headings).toHaveLength(2);
  const text = textOf(page);
  for (const anchoring of ["anchoring", "no anchoring"]) {
    for (const [name, id] of [
      [FIRST, headings[0]],
      [LAST, headings[1]],
    ] as const) {
      await page.goto("about:blank");
      const release = await holdTheTimeline(page, key);
      await page.goto(`/issues/${key}/plan#b-${id}`);
      if (anchoring === "no anchoring") {
        // Stands for a browser that does not anchor the scroll.
        await page.addStyleTag({ content: "html, body { overflow-anchor: none !important; }" });
      }
      const heading = text.getByRole("heading", { name, exact: true });
      await expect(heading, `${name}, ${anchoring}: the page lands on it`).toBeInViewport();
      await expect(placeOf(page), `${name}, ${anchoring}: the place is held`).toBeAttached();
      await expect(timelineOf(page)).toHaveCount(0);
      const before = await settledValue(`${name}, ${anchoring}: before`, () => topOf(heading));
      await release();
      await expect(timelineOf(page)).toBeVisible();
      const after = await settledValue(`${name}, ${anchoring}: after`, () => topOf(heading));
      // Scroll positions are rounded, so a kept heading can stand up to a pixel off.
      const moved = Math.abs(after - before);
      expect({ anchoring, moved: moved <= 1, name }, `moved ${moved} px`).toEqual({
        anchoring,
        moved: true,
        name,
      });
    }
  }
});

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab twice with the
// timeline's read held, scrolls the plan's first heading into the first screen, then lets the read
// through.
test("a reader who has scrolled keeps the plan's text where it stood when the timeline arrives, also where the browser does not anchor the scroll @phone", async ({
  page,
}) => {
  const { key } = await seedPlan();
  const text = textOf(page);
  for (const anchoring of ["anchoring", "no anchoring"]) {
    await page.goto("about:blank");
    const release = await holdTheTimeline(page, key);
    await page.goto(`/issues/${key}/plan`);
    await expectView(page, "Plan");
    if (anchoring === "no anchoring") {
      await page.addStyleTag({ content: "html, body { overflow-anchor: none !important; }" });
    }
    await expect(placeOf(page), `${anchoring}: the place is held`).toBeAttached();
    const heading = text.getByRole("heading", { name: FIRST, exact: true });
    await expect(heading).toBeAttached();
    const start = await settledValue(`${anchoring}: start`, () => topOf(heading));
    await page.evaluate((by) => window.scrollBy(0, by), start - 240);
    const before = await settledValue(`${anchoring}: before`, () => topOf(heading));
    expect(before, `${anchoring}: the heading stands in the first screen`).toBeLessThan(
      await page.evaluate(() => window.innerHeight)
    );
    expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(0);
    await expect(timelineOf(page)).toHaveCount(0);
    await release();
    await expect(timelineOf(page)).toBeVisible();
    const after = await settledValue(`${anchoring}: after`, () => topOf(heading));
    const moved = Math.abs(after - before);
    expect({ anchoring, moved: moved <= 1 }, `moved ${moved} px`).toEqual({
      anchoring,
      moved: true,
    });
  }
});

// SLOW(>=2s): seeds a plan of three tasks with two runs, loads today's Plan tab and presses
// keys through it.
test("on today's Plan tab Tab reaches the timeline before the plan's text, a focused row of the timeline takes its keys, and the page and the written plan keep theirs", async ({
  page,
}) => {
  const { key } = await seedPlan();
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

  const text = textOf(page);
  await text.getByText("Line 40 of the written plan.", { exact: true }).click();
  for (const key of ["ArrowUp", "Home", "End"]) {
    await page.keyboard.press(key);
    await expect(text, `${key} in the written plan`).toBeFocused();
  }
  await page.keyboard.press("Enter");
  await page.keyboard.press("/");
  await expect(page.getByRole("menu", { name: "Insert" })).toBeVisible();
  expect(await inChart()).toBe(false);

  await page.reload();
  await expect(rows).toHaveCount(3);
  await viewButton(page, "Plan").focus();
  const reached: string[] = [];
  for (let press = 0; press < 40 && !reached.includes("text"); press += 1) {
    await page.keyboard.press("Tab");
    const part = await page.evaluate(() => {
      const focused = document.activeElement;
      if (focused?.closest("section[data-timeline]")) return "timeline";
      if (focused?.closest('[data-testid="plan-approval"], [role="textbox"]')) return "text";
      if (focused?.closest('[data-testid="plan-tasks"]')) return "steps";
      return "other";
    });
    if (part !== "other" && reached.at(-1) !== part) reached.push(part);
  }
  expect(reached).toEqual(["timeline", "text"]);

  await rows.nth(0).focus();
  await page.keyboard.press("ArrowDown");
  await expect(rows.nth(1), "a row's key after Tab walked into the text").toBeFocused();
});
