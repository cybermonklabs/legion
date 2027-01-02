/** @stack real the Plan tab orders the plan's blocks and needs the server stored, charts them
 *  from the step records Legion's daemon persists, and lists each task's runs from the steps read */
import type { Locator, Page, Route } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  DECLARED_WORDS,
  EMPTY_STATE_LINES,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  changeIssueStatus,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  getArtifact,
  patchIssue,
  putStep,
} from "./api";
import { readsBlocks } from "./document-reads";
import { expectStillOnBody, scrollOffsets } from "./frames";
import {
  type PlanOrderSeed,
  seedPlanOrder,
  seedWholeIssue,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import {
  PLAN_ORDER_MINUTES,
  PLAN_ORDER_TASKS,
  requirementBlockId,
  specBlockRef,
} from "./issue-layout-seed-text";
import { gotoIssue, iconRail, issuePage, openDetails, phase } from "./issue-page";
import { DESKTOP, nodeRow } from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { focusedNodeId, focusInside, onScreen } from "./issue-page-i";
import {
  chromeTexts,
  headLayout,
  planBody,
  planChart,
  planChartRows,
  planView,
  seedPlanMarks,
  stepLayouts,
} from "./issue-page-k";
import { putPlan, putStepExperiment, watchStepsReads } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { viewportAt } from "./issue-page-p";
import { viewTab } from "./issue-views";
import { expect, test } from "./test";
import { expectNothingLater, expectQueriesSettled, watchApiRequests, watchLoad } from "./traffic";
import { assertPageFits } from "./unclipped";
import { asUser } from "./users";

const PHONE_K = { height: 664, width: 390 } as const;

const COLOURS = {
  ink: "rgb(28, 25, 23)",
  quiet: "rgb(120, 113, 108)",
  step: "rgb(180, 83, 9)",
  stepTint: "rgb(255, 251, 235)",
} as const;

const RUNS = "Steps and runs";

const SIZED = { minutes: PLAN_ORDER_MINUTES, words: "30m" } as const;

const MADE_UP_WORDS = [
  "Not started",
  "In progress",
  "Done",
  "Blocked",
  "Longest path",
  "points",
] as const;

function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
}

function seedSizedPlanOrder(): Promise<PlanOrderSeed> {
  return seedPlanOrder({ sized: true });
}

async function planOrderPlaces(seeded: PlanOrderSeed) {
  const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
  const step = (blockId: string) => blockNodeId(planSlug, blockId);
  const T = PLAN_ORDER_TASKS;
  return {
    bars: [step(T.third), step(T.second), step(T.first), step(T.loose)],
    charted: [step(T.third), step(T.second), step(T.first), "cycle", step(T.loose)],
    planSlug,
    step,
    stepped: [T.third, T.second, T.first, T.knotA, T.knotB, T.loose],
  };
}

async function chartOrder(page: Page): Promise<string[]> {
  return (await planChartRows(page)).map((row) => (row.kind === "cycle" ? "cycle" : row.id));
}

function stepsList(page: Page): Locator {
  return planBody(page).locator("[data-plan-steps]");
}

function stepRows(page: Page): Locator {
  return stepsList(page).locator(":scope > li");
}

function stepIds(page: Page): Promise<string[]> {
  return stepRows(page).evaluateAll((rows) =>
    rows.map(
      (row) =>
        row.getAttribute("data-plan-task") ??
        `run:${row.getAttribute("data-plan-run-task") ?? "<none>"}`
    )
  );
}

function taskRow(page: Page, id: string): Locator {
  return stepsList(page).locator(`:scope > li[data-plan-task="${id}"]`);
}

function runTaskRow(page: Page, task: string): Locator {
  return stepsList(page).locator(`:scope > li[data-plan-run-task="${task}"]`);
}

function runsOf(row: Locator): Locator {
  return row.locator("[data-plan-runs]").getByRole("button", { exact: true, name: RUNS }).first();
}

async function openRuns(row: Locator, what: string): Promise<void> {
  const runs = runsOf(row);
  await expect(row.locator("[data-plan-runs]"), `${what} holds no "${RUNS}"`).toHaveCount(1);
  await expect(runs, `${what}'s "${RUNS}" is open before a press`).toHaveAttribute(
    "aria-expanded",
    "false"
  );
  await runs.click();
  await expect(runs, `a press on ${what}'s "${RUNS}" does not open it`).toHaveAttribute(
    "aria-expanded",
    "true"
  );
}

function runsTable(page: Page, task: string): Locator {
  return planBody(page).getByRole("table", { exact: true, name: `Steps of task ${task}` });
}

function stepTask(page: Page, task: string): Locator {
  return planBody(page).locator(`section[data-step-task="${task}"]`);
}

async function showSteps(page: Page): Promise<void> {
  await planView(page, "steps").click();
  await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
  await expect(stepsList(page), '"Tasks" draws no list of the steps').toHaveCount(1);
}

async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  const box = await locator.boundingBox();
  expect(box, `${what} draws no box`).not.toBeNull();
  return box ?? { height: 0, width: 0, x: 0, y: 0 };
}

async function expectPlainView(page: Page, where: string): Promise<void> {
  const text = await planBody(page).innerText();
  expect(
    MADE_UP_WORDS.filter((word) => text.includes(word)),
    `the view under ${where} draws what today's model does not hold`
  ).toEqual([]);
  expect(
    (await chromeTexts(page)).flatMap(wordsIn).filter((word) => !DECLARED_WORDS.includes(word)),
    `the view under ${where} draws words of its own that the page's list does not declare`
  ).toEqual([]);
}

async function expectNothingUnder(page: Page, where: string): Promise<void> {
  expect(
    await planBody(page).evaluate((body) => {
      const view = body.querySelector("[data-plan-chart], [data-plan-steps]");
      const panel = body.closest('[role="tabpanel"]') ?? body.parentElement;
      if (view === null || panel === null) return ["no view"];
      const bottom = view.getBoundingClientRect().bottom;
      return [...panel.querySelectorAll<HTMLElement>("*")]
        .filter((element) => {
          if (view.contains(element) || element.contains(view)) return false;
          const box = element.getBoundingClientRect();
          return box.height > 0 && box.top >= bottom - 1 && (element.innerText ?? "").trim() !== "";
        })
        .map((element) => (element.innerText ?? "").replace(/\s+/g, " ").trim().slice(0, 80));
    }),
    `something stands under ${where}`
  ).toEqual([]);
}

const BLOCKS_READ = (url: URL) => readsBlocks(url);

async function expectNothingBeforeTheBlocks(page: Page, path: string): Promise<void> {
  const held = Promise.withResolvers<void>();
  let asked = 0;
  const hold = async (route: Route) => {
    asked += 1;
    await held.promise;
    await route.continue();
  };
  await page.route(BLOCKS_READ, hold);
  try {
    await gotoIssue(page, path);
    await expect
      .poll(() => asked, { message: `${path} reads no document's blocks` })
      .toBeGreaterThan(0);
    await expect(
      planBody(page),
      "the view does not say it is busy while its blocks are read"
    ).toHaveAttribute("aria-busy", "true");
    await expect(
      issuePage(page).getByText(EMPTY_STATE_LINES.plan),
      "the view says the issue has no plan tasks before its blocks are read"
    ).toHaveCount(0);
    await expect(
      issuePage(page).locator("[data-plan-switch]"),
      "the view draws its switch before its blocks are read"
    ).toHaveCount(0);
  } finally {
    held.resolve();
  }
  await expect(
    planView(page, "chart"),
    "the view does not draw the chart once its blocks are read"
  ).toHaveAttribute("aria-pressed", "true");
  await page.unroute(BLOCKS_READ, hold);
}

async function expectRetryAfterAFailedFirstRead(page: Page, seeded: WholeIssueSeed): Promise<void> {
  let refusing = true;
  const refuse = async (route: Route) => {
    if (refusing && route.request().url().includes(seeded.planArtifactId)) {
      await route.fulfill({ status: 500 });
      return;
    }
    await route.continue();
  };
  await page.route(BLOCKS_READ, refuse);
  try {
    await gotoIssue(page, planPath(seeded.key));
    const line = issuePage(page).locator('[data-plan-unreadable="plan"]');
    await expect(
      line,
      "the Plan tab whose first read of the plan's blocks failed does not say it could not load the plan"
    ).toContainText(STATE_LINES.plan_unreadable);
    const retry = line.getByRole("button");
    await expect(retry, "the line saying the plan could not be loaded draws no Retry").toHaveCount(
      1
    );
    await expect(
      planBody(page).locator("[data-plan-bar-row]"),
      "the Plan tab whose first read of the plan's blocks failed draws a bar"
    ).toHaveCount(0);
    await expect(
      planBody(page).locator("[data-plan-switch]"),
      "the Plan tab whose first read of the plan's blocks failed draws its switch"
    ).toHaveCount(0);
    refusing = false;
    await retry.click();
    await expect(
      planView(page, "chart"),
      "Retry once the plan's blocks are read does not draw the chart"
    ).toHaveAttribute("aria-pressed", "true");
    await expect(planChart(page).locator("[data-plan-bar-row]")).toHaveCount(
      seeded.planTasks.length
    );
    await expect(line, "the line saying the plan could not be loaded stays").toHaveCount(0);
  } finally {
    await page.unroute(BLOCKS_READ, refuse);
  }
}

async function expectChartAfterAFailedRead(page: Page, seeded: WholeIssueSeed): Promise<void> {
  const traffic = watchApiRequests(page);
  let failed = 0;
  const fail = async (route: Route) => {
    if (route.request().url().includes(seeded.planArtifactId)) failed += 1;
    await route.fulfill({ status: 500 });
  };
  await page.route(BLOCKS_READ, fail);
  try {
    await expectQueriesSettled(page, traffic, () =>
      expect(async () => {
        const before = failed;
        await createNamedVersion(seeded.planArtifactId, "The plan as it stands");
        await expect.poll(() => failed - before, { timeout: 5_000 }).toBeGreaterThanOrEqual(3);
      }, "a version of the plan document sends no read of its blocks again").toPass({
        timeout: 30_000,
      })
    );
    await viewTab(page, "Spec").click();
    await expect(viewTab(page, "Spec")).toHaveAttribute("aria-selected", "true");
    await viewTab(page, "Plan").click();
    await expect(viewTab(page, "Plan")).toHaveAttribute("aria-selected", "true");
    await expect(
      stepRows(page),
      "the steps drawn again after a failed read of the plan's blocks draw no row of the blocks held"
    ).toHaveCount(seeded.planTasks.length);
    await planView(page, "chart").click();
    await expect(
      planChart(page).locator("[data-plan-bar-row]"),
      "the chart drawn again after a failed read of the plan's blocks draws no bar of the blocks held"
    ).toHaveCount(seeded.planTasks.length);
  } finally {
    await page.unroute(BLOCKS_READ, fail);
  }
}

// SLOW(>=2s): a seeded plan read at seven widths, in both views and at a second address.
test("the Plan tab switches between the chart and the steps, each in the order of the needs @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { bars, charted, step, stepped } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;

    await gotoIssue(page, planPath(seeded.key));
    await expect(planView(page, "chart"), "Plan does not open on the chart").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect(planView(page, "steps"), "Plan opens on the steps").toHaveAttribute(
      "aria-pressed",
      "false"
    );
    await expect(
      issuePage(page).getByRole("group", { exact: true, name: PRESET_NAMES.plan }),
      'the switch is not a group named "Plan"'
    ).toHaveCount(1);
    await expect
      .poll(() => chartOrder(page), {
        message: "the chart does not draw each step after the steps it needs",
      })
      .toEqual(charted);
    const chart = await planChartRows(page);
    const bar = (id: string) => chart.find((row) => row.kind === "bar" && row.id === id);

    const ids = chart.filter((row) => row.kind === "bar").map((row) => row.id);
    expect(ids.length - new Set(ids).size, "a step is drawn more than once").toBe(0);
    expect(
      bars.map((id) => bar(id)?.start),
      "a planned bar does not start, in minutes after now, after the tasks it needs"
    ).toEqual([0, SIZED.minutes, 2 * SIZED.minutes, 0]);
    for (const [task, needed] of [
      [T.first, T.second],
      [T.second, T.third],
    ] as const) {
      expect(
        bar(step(task))?.planned?.from ?? -1,
        `the planned bar of ${task} does not start where the planned bar of ${needed}, which it needs, ends`
      ).toBe(bar(step(needed))?.planned?.to ?? Number.NaN);
    }
    const layouts = await stepLayouts(page);
    expect(
      layouts.map((layout) => layout.id),
      "the chart's bars are not its steps"
    ).toEqual(bars);
    const widths = layouts.map((layout) => layout.bar.width);
    expect(
      Math.max(...widths) - Math.min(...widths),
      `the planned bars of four steps of 30 minutes each are not one length: ${widths}`
    ).toBeLessThanOrEqual(1);
    expect(Math.min(...widths), "a bar draws no box").toBeGreaterThan(20);
    for (const layout of layouts) {
      const at = `the bar of ${layout.id}`;
      expect(layout.bar.borderStyle, `${at} has no solid border`).toBe("solid");
      expect(layout.bar.borderColor, `${at}'s border is not the step's colour`).toBe(COLOURS.step);
      expect(layout.bar.backgroundImage, `${at} is drawn with a hatch`).toBe("none");
      expect(layout.bar.height, `${at} is not 16 px high`).toBeCloseTo(16, 0);
      expect(
        layout.row.height,
        `the row of ${layout.id} is under 54 px high`
      ).toBeGreaterThanOrEqual(54);
    }
    expect(
      bars.map((id) => bar(id)?.estimate),
      "a bar whose task holds 30 minutes does not say so"
    ).toEqual(bars.map(() => SIZED.words));
    await expect(
      issuePage(page).getByRole("treeitem", {
        name: new RegExp(`^Task ${T.third}.*${SIZED.words}`),
      }),
      `the row of ${T.third} is not named by its first line, then "${SIZED.words}"`
    ).toHaveCount(1);

    const needsOf = async (task: string) =>
      (await planChartRows(page)).find((row) => row.kind === "bar" && row.id === step(task))?.needs;
    await expect
      .poll(() => needsOf(T.first), { message: `${T.first} does not name the step it needs` })
      .toEqual([step(T.second)]);
    const facts = (task: string) =>
      nodeRow(page, step(task))
        .first()
        .locator("[data-plan-facts]")
        .evaluate((line) =>
          [...line.children].map((part) => (part.textContent ?? "").replace(/\s+/g, " ").trim())
        );
    expect(await facts(T.first), `${T.first} does not name ${T.second} after "needs"`).toEqual([
      SIZED.words,
      `· ${PLAN_WORDS.needs}`,
      expect.stringMatching(new RegExp(`^Task ${T.second}\\b`)),
    ]);
    expect(await needsOf(T.third), `${T.third} names a step it does not need`).toEqual([]);
    expect(await needsOf(T.loose), `${T.loose} names a step the plan does not hold`).toEqual([]);
    expect(await facts(T.loose), `${T.loose} names a task after "needs"`).toEqual([SIZED.words]);
    const servesOf = async (task: string) =>
      (await planChartRows(page)).find((row) => row.kind === "bar" && row.id === step(task))
        ?.serves;
    await expect
      .poll(() => servesOf(T.first), {
        message: `${T.first} names other than the one statement it serves`,
      })
      .toHaveLength(1);
    await expect
      .poll(() => servesOf(T.third), {
        message: `${T.third} does not name both statements it serves`,
      })
      .toHaveLength(2);
    await expect(
      nodeRow(page, step(T.first)).locator(
        `[data-plan-serve] a[href$="#b-${requirementBlockId(1)}"]`
      ),
      `${T.first} does not link the statement it serves`
    ).toHaveCount(1);
    const statement = new RegExp(`${presetPath(seeded.key, "spec")}#b-${requirementBlockId(1)}$`);
    const chip = nodeRow(page, step(T.first))
      .first()
      .locator(`[data-plan-serve]:has(a[href$="#b-${requirementBlockId(1)}"])`);
    for (const edge of ["left", "top"] as const) {
      await chip.scrollIntoViewIfNeeded();
      const edges = await boxOf(chip, `${T.first}'s statement chip`);
      await page.mouse.click(
        edge === "left" ? edges.x + 2 : edges.x + edges.width / 2,
        edge === "left" ? edges.y + edges.height / 2 : edges.y + 1
      );
      await expect(
        page,
        `a press on the ${edge} edge of ${T.first}'s statement chip does not open the statement`
      ).toHaveURL(statement);
      await page.goBack();
      await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
      await expect.poll(() => chartOrder(page)).toEqual(charted);
      await expect(chip).toHaveCount(1);
    }
    await expect(
      planChart(page).locator("svg[data-plan-links] path[data-plan-link]"),
      "the chart does not draw one line for each need"
    ).toHaveCount(2);

    const cycle = planChart(page).locator("[data-plan-cycle]");
    await expect(cycle, "the cycle is not drawn as one line").toHaveCount(1);
    await expect(cycle).toContainText(PLAN_WORDS.cycle);
    for (const knot of [T.knotA, T.knotB]) {
      await expect(cycle, `the cycle's line does not list ${knot}`).toContainText(`Task ${knot}`);
      await expect(
        cycle.locator(`a[href$="#b-${knot}"]`),
        `the cycle's line does not link ${knot} to its own block`
      ).toHaveCount(1);
      expect(bar(step(knot)), `${knot} is drawn as a bar as well as in the cycle`).toBeUndefined();
    }

    const head = await headLayout(page);
    expect(head, "the chart draws no head row at 1440 px").not.toBeNull();
    expect(
      Math.abs((head?.serves ?? 0) - (head?.servesColumn ?? 1e6)),
      '"Serves" does not stand over the column of the statements'
    ).toBeLessThanOrEqual(1);
    expect(head?.ticks.length ?? 0, "the head row draws no tick of the axis").toBeGreaterThan(0);
    expect(
      (head?.axis ?? []).filter(
        (line) =>
          line.left < (head?.middle.left ?? 0) - 0.5 || line.right > (head?.middle.right ?? 0) + 0.5
      ),
      "a line of the axis stands outside the head row's middle cell"
    ).toEqual([]);
    await expectPlainView(page, "the chart");
    await expectNothingUnder(page, "the chart");

    for (const [width, first, third] of [
      [1000, 260, 220],
      [1240, 260, 220],
      [1241, 330, 320],
    ] as const) {
      await page.setViewportSize({ height: 900, width });
      await expect
        .poll(
          async () => {
            const columns = (await stepLayouts(page))[0]?.columns;
            return [Math.round(columns?.first ?? 0), Math.round(columns?.third ?? 0)];
          },
          { message: `at ${width} px a step's outer columns are not ${first} px and ${third} px` }
        )
        .toEqual([first, third]);
      if (width <= 1240) await assertPageFits(page);
      const chips = (await stepLayouts(page)).flatMap((layout) => layout.chips);
      expect(chips.length, `at ${width} px the chart draws no statement chip`).toBeGreaterThan(0);
      expect(
        chips
          .map((one) => one.height - 4)
          .filter((lines) => Math.abs(lines - 16 * Math.max(1, Math.round(lines / 16))) > 0.5),
        `at ${width} px a statement chip's border is taller than its lines`
      ).toEqual([]);
    }
    const headRow = planChart(page).locator("[data-plan-head]");
    await page.setViewportSize({ height: 900, width: 760 });
    await expect(headRow, "the chart draws its head row at 760 px").toBeHidden();
    await expect
      .poll(
        async () =>
          (await stepLayouts(page)).map((layout) => [
            layout.row.borderLeftWidth,
            layout.row.borderLeftColor,
          ]),
        { message: "a step at 760 px is not a card with a 4 px left edge of the step's colour" }
      )
      .toEqual(bars.map(() => ["4px", COLOURS.step]));
    await page.setViewportSize({ height: 900, width: 761 });
    await expect(headRow, "the chart draws no head row at 761 px").toBeVisible();
    await page.setViewportSize(DESKTOP);

    await showSteps(page);
    await expect(planChart(page), '"Tasks" keeps the chart').toHaveCount(0);
    await expect
      .poll(() => stepIds(page), { message: "the steps are not drawn after the steps they need" })
      .toEqual(stepped);
    const first = taskRow(page, T.first);
    await expect(
      first.locator("[data-plan-facts]"),
      `${T.first} does not say its size`
    ).toContainText(SIZED.words);
    await expect(
      first.locator("[data-plan-facts]"),
      `${T.first} does not say what it needs`
    ).toContainText(PLAN_WORDS.needs);
    await expect(
      first.locator(`[data-plan-need="${step(T.second)}"]`),
      `${T.first} does not name the task it needs`
    ).toHaveText(new RegExp(`^Task ${T.second}\\b`));
    await expect(
      first.locator(`[data-plan-serve] a[href$="#b-${requirementBlockId(1)}"]`),
      `${T.first} does not link the statement it serves`
    ).toHaveCount(1);
    await expect(
      taskRow(page, T.third).locator("[data-plan-serve]"),
      `${T.third} does not name both statements it serves`
    ).toHaveCount(2);
    await expect(
      taskRow(page, T.third).locator("[data-plan-need]"),
      `${T.third} names a step it does not need`
    ).toHaveCount(0);
    const cycleLine = planBody(page).locator("[data-plan-cycle]");
    await expect(cycleLine, "the steps do not draw the cycle's one line").toHaveCount(1);
    await expect(cycleLine).toContainText(PLAN_WORDS.cycle);
    const line = await boxOf(cycleLine, "the cycle's line over the steps");
    expect(
      line.y + line.height,
      "the cycle's line does not stand above the steps"
    ).toBeLessThanOrEqual((await boxOf(stepRows(page).first(), "the first step")).y + 1);
    await expectPlainView(page, "the steps");
    await expectNothingUnder(page, "the steps");

    await page.setViewportSize(PHONE_K);
    await expect
      .poll(() => stepIds(page), { message: "the steps' order is not the same at 390 px" })
      .toEqual(stepped);
    await assertPageFits(page);
    await planView(page, "chart").click();
    await expect
      .poll(() => chartOrder(page), { message: "the chart's order is not the same at 390 px" })
      .toEqual(charted);
    expect(
      (await planChartRows(page)).filter((row) => row.kind === "bar").map((row) => row.estimate),
      "a bar does not say it holds 30 minutes at 390 px"
    ).toEqual(bars.map(() => SIZED.words));
    await assertPageFits(page);

    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, planPath(seeded.key, "?q=Task%20t1"));
    await expect
      .poll(
        async () =>
          (await planChartRows(page)).map((row) => ({
            id: row.id,
            needs: row.needs,
            start: row.start,
          })),
        { message: `?q=Task t1 does not draw ${T.first} alone, where the whole plan puts it` }
      )
      .toEqual([{ id: step(T.first), needs: [step(T.second)], start: 2 * SIZED.minutes }]);
  });
});

// SLOW(>=2s): a seeded plan walked by the keyboard at two widths and at three addresses.
test("the Plan tab's chart is reached in order with the keyboard, and Enter opens a task in its document @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { charted, planSlug, step, stepped } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    const reach = async (key: string, id: string, by = "the arrow") => {
      await page.keyboard.press(key);
      await expect
        .poll(() => focusedNodeId(page), { message: `${by} did not reach ${id}` })
        .toBe(id);
    };

    await gotoIssue(page, planPath(seeded.key));
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));

    for (const next of [T.second, T.first, T.loose]) await reach("ArrowDown", step(next));
    await reach("k", step(T.first), "k");
    await reach("Home", step(T.third), "Home");
    await reach("j", step(T.second), "j");
    await reach("End", step(T.loose), "End");
    await reach("k", step(T.first), "k");

    await expect
      .poll(
        () =>
          nodeRow(page, step(T.first))
            .first()
            .evaluate((row) =>
              getComputedStyle(row)
                .boxShadow.split(/,(?![^(]*\))/)
                .map((layer) => layer.trim())
                .filter((layer) => !layer.startsWith("rgba(0, 0, 0, 0)"))
            ),
        { message: `${T.first}'s focused row draws no 3 px rule of the step's colour` }
      )
      .toEqual([`${COLOURS.step} 3px 0px 0px 0px inset`]);
    const curve = (from: string, to: string) =>
      planChart(page).locator(
        `svg[data-plan-links] path[data-plan-link="${step(from)} ${step(to)}"]`
      );
    await expect(
      curve(T.second, T.first),
      `the curve from ${T.second} to the focused ${T.first} is not 2 px wide`
    ).toHaveCSS("stroke-width", "2px");
    await expect(
      curve(T.second, T.first),
      `the curve from ${T.second} to the focused ${T.first} is not the step's colour`
    ).toHaveCSS("stroke", COLOURS.step);
    await expect(
      curve(T.third, T.second),
      `the curve from ${T.third} to ${T.second} is not 1.4 px wide`
    ).toHaveCSS("stroke-width", "1.4px");
    await expect(
      curve(T.third, T.second),
      `the curve from ${T.third} to ${T.second} is not the quiet grey`
    ).toHaveCSS("stroke", COLOURS.quiet);

    await page.keyboard.press("f");
    await expect(
      nodeRow(page, step(T.first)).locator(
        `[data-plan-serve] a[href$="#b-${requirementBlockId(1)}"]`
      ),
      `f does not reach ${T.first}'s statement link`
    ).toBeFocused();
    await page.keyboard.press("Escape");
    await expect(
      nodeRow(page, step(T.first)).first(),
      `Escape does not give ${T.first}'s row back from its link`
    ).toBeFocused();
    await page.keyboard.press("Tab");
    await expect
      .poll(() => focusInside(planChart(page)), {
        message: "one Tab from a row stays in the chart",
      })
      .toBe(false);

    await nodeRow(page, step(T.loose)).first().focus();
    await page.keyboard.press("Enter");
    await expect(page, `Enter on ${T.loose} does not open it in the plan document`).toHaveURL(
      new RegExp(`/issues/${seeded.key}/artifacts/${planSlug}#b-${T.loose}$`)
    );

    await gotoIssue(page, planPath(seeded.key));
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await expect(planView(page, "steps")).toHaveAccessibleName(PLAN_WORDS.tasks);
    await expect(planView(page, "chart")).toHaveAccessibleName(PLAN_WORDS.chart);
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await planView(page, "chart").focus();
    await page.keyboard.press("Tab");
    await expect(planView(page, "steps"), 'Tab from "Chart" does not reach "Tasks"').toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      planChart(page).locator('[data-node-row][tabindex="0"]'),
      'Tab from "Tasks" does not reach the chart'
    ).toBeFocused();
    expect(await focusedNodeId(page), "the chart's tab stop is not its first step").toBe(
      step(T.third)
    );
    await planView(page, "steps").focus();
    await page.keyboard.press("Enter");
    await expect(planView(page, "steps"), 'Enter on "Tasks" does not press it').toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => stepIds(page), { message: 'Enter on "Tasks" does not draw the steps' })
      .toEqual(stepped);
    await planView(page, "chart").focus();
    await page.keyboard.press("Space");
    await expect(planView(page, "chart"), 'Space on "Chart" does not press it').toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => chartOrder(page), { message: 'Space on "Chart" does not draw the bars' })
      .toEqual(charted);

    await gotoIssue(page, planPath(seeded.key, `#b-${T.first}`));
    await expect
      .poll(() => focusedNodeId(page), { message: `#b-${T.first} does not focus its row` })
      .toBe(step(T.first));
    await planView(page, "steps").focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(() => stepIds(page), {
        message: `Enter on "Tasks" under #b-${T.first} does not draw the steps`,
      })
      .toEqual(stepped);
    await expect(
      planView(page, "steps"),
      `Enter on "Tasks" under #b-${T.first} moves the focus off it`
    ).toBeFocused();
    await planView(page, "chart").focus();
    await page.keyboard.press("Space");
    await expect
      .poll(() => chartOrder(page), {
        message: `Space on "Chart" under #b-${T.first} does not draw the bars`,
      })
      .toEqual(charted);
    await expect(
      planView(page, "chart"),
      `Space on "Chart" under #b-${T.first} moves the focus off it`
    ).toBeFocused();

    await gotoIssue(page, planPath(seeded.key, `#b-${T.knotA}`));
    await expect(
      planChart(page).locator("[data-plan-cycle-row]"),
      `#b-${T.knotA} does not put the focus on the cycle's row`
    ).toBeFocused();
    await expect
      .poll(() => focusedNodeId(page), {
        message: `the cycle's row does not stand for ${T.knotA}, which the address names`,
      })
      .toBe(step(T.knotA));
    await reach("ArrowDown", step(T.loose));

    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));
    for (const next of [T.second, T.first, T.loose]) await reach("ArrowDown", step(next));
    const firstCard = nodeRow(page, step(T.third)).first();
    const last = nodeRow(page, step(T.loose)).first();
    const focusedCard = planChart(page).locator("[data-node-row]:focus-within");
    const backOnScreen = async (
      press: () => Promise<void>,
      card: Locator,
      end: "top" | "bottom",
      before: string,
      after: string,
      shown: Locator = card
    ): Promise<void> => {
      await expect
        .poll(
          async () => [
            await onScreen(focusedCard),
            await page.evaluate(() => {
              const { promise, resolve } = Promise.withResolvers<boolean>();
              const start = window.scrollY;
              requestAnimationFrame(() => {
                const next = window.scrollY;
                requestAnimationFrame(() => resolve(start === next && next === window.scrollY));
              });
              return promise;
            }),
          ],
          {
            message: "the focused card's placing does not settle before the page is scrolled",
            timeout: 10_000,
          }
        )
        .toEqual([true, true]);
      await page.evaluate(
        (bottom) =>
          window.scrollTo({
            behavior: "instant",
            top: bottom ? document.documentElement.scrollHeight : 0,
          }),
        end === "bottom"
      );
      expect(await onScreen(card), before).toBe(false);
      await press();
      await expect.poll(() => onScreen(shown), { message: after }).toBe(true);
    };
    const onALinkOf = (card: Locator): Promise<boolean> =>
      card.evaluate(
        (element) =>
          element.contains(document.activeElement) &&
          document.activeElement !== element &&
          document.activeElement?.tagName === "A"
      );
    await backOnScreen(
      () => reach("Home", step(T.third), "Home"),
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before Home`,
      "Home leaves the focused card under what stays at the top at 390 px"
    );
    await backOnScreen(
      () => reach("End", step(T.loose), "End"),
      last,
      "top",
      `${T.loose}'s card is on screen before End`,
      "End leaves the focused card off the screen at 390 px"
    );
    await backOnScreen(
      () => reach("End", step(T.loose), "End again"),
      last,
      "top",
      `${T.loose}'s card is on screen before End again`,
      "End on the focused last card leaves it off the screen at 390 px"
    );
    await reach("Home", step(T.third), "Home");
    await backOnScreen(
      () => reach("Home", step(T.third), "Home again"),
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before Home again`,
      "Home on the focused first card leaves it off the screen at 390 px"
    );
    await backOnScreen(
      () => reach("ArrowUp", step(T.third), "ArrowUp on the first card"),
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before ArrowUp`,
      "ArrowUp on the focused first card leaves it off the screen at 390 px"
    );
    await reach("End", step(T.loose), "End");
    await backOnScreen(
      () => reach("ArrowDown", step(T.loose), "ArrowDown on the last card"),
      last,
      "top",
      `${T.loose}'s card is on screen before ArrowDown`,
      "ArrowDown on the focused last card leaves it off the screen at 390 px"
    );
    await reach("Home", step(T.third), "Home");
    await page.keyboard.press("f");
    await expect
      .poll(() => onALinkOf(firstCard), {
        message: `f does not reach a link of ${T.third}'s card`,
      })
      .toBe(true);
    await backOnScreen(
      async () => {
        await reach("Home", step(T.third), "Home from the link");
        await expect(
          firstCard,
          `Home from ${T.third}'s link does not focus its card`
        ).toBeFocused();
      },
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before Home from its link`,
      "Home from a link of the focused first card leaves it off the screen at 390 px"
    );
    await page.keyboard.press("f");
    await expect
      .poll(() => onALinkOf(firstCard), {
        message: `f does not reach a link of ${T.third}'s card again`,
      })
      .toBe(true);
    await backOnScreen(
      async () => {
        await page.keyboard.press("Escape");
        await expect(
          firstCard,
          `Escape from ${T.third}'s link does not give its card back`
        ).toBeFocused();
      },
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before Escape`,
      "Escape from a link of the first card leaves the card off the screen at 390 px"
    );
    const link = firstCard.locator("a[href]").first();
    await backOnScreen(
      async () => {
        await page.keyboard.press("f");
        await expect(
          link,
          `f does not reach a link of ${T.third}'s card from off the screen`
        ).toBeFocused();
      },
      firstCard,
      "bottom",
      `${T.third}'s card is on screen before f`,
      "f on the focused first card leaves its link off the screen at 390 px",
      link
    );
  });
});

// SLOW(>=2s): the whole seeded issue, loaded and read in both views at two widths.
test("the Plan tab draws a bar and a step for each task of the plan, nothing before its blocks, and keeps them after a refused read @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const addresses = new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b`, "u");
    const addressesIn = (scope: Locator) =>
      scope.evaluate((view) =>
        [view, ...view.querySelectorAll("*")]
          .map((element) => (element.textContent ?? "").replace(/\s+/g, " ").trim())
          .filter((text) => text !== "")
      );
    for (const size of [DESKTOP, PHONE_K]) {
      const where = `Plan at ${size.width} px`;
      await page.setViewportSize(size);
      await gotoIssue(page, planPath(seeded.key));
      await expect(planView(page, "chart"), `${where} does not open on the chart`).toHaveAttribute(
        "aria-pressed",
        "true"
      );
      if (size === DESKTOP) {
        await expectNothingBeforeTheBlocks(page, planPath(seeded.key));
        await expectRetryAfterAFailedFirstRead(page, seeded);
      }
      await expect(
        planChart(page).locator("[data-plan-bar-row]"),
        `${where} does not draw a bar for each task of the plan`
      ).toHaveCount(seeded.planTasks.length);
      await expect(
        planChart(page).locator("[data-plan-need]").first(),
        `the chart on ${where} names no need by its words`
      ).toHaveText(/\S/);
      await expect
        .poll(
          async () => (await addressesIn(planChart(page))).filter((text) => addresses.test(text)),
          {
            message: `the chart on ${where} draws an address or a slug`,
          }
        )
        .toEqual([]);

      await showSteps(page);
      await expect(
        stepsList(page).locator(":scope > li[data-plan-task]"),
        `the steps on ${where} do not draw a row for each task of the plan`
      ).toHaveCount(seeded.planTasks.length);
      await expect(
        stepsList(page).locator("[data-plan-need]").first(),
        `the steps on ${where} name no need by its words`
      ).toHaveText(/\S/);
      await expect
        .poll(
          async () => (await addressesIn(stepsList(page))).filter((text) => addresses.test(text)),
          {
            message: `the steps on ${where} draw an address or a slug`,
          }
        )
        .toEqual([]);
      if (size === DESKTOP) await expectChartAfterAFailedRead(page, seeded);
    }
  });
});

// SLOW(>=2s): a seeded plan read at two phone widths, with a key pressed between.
test("on a phone the Plan tab's chart is one card for each step @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { bars, charted, step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));

    await expect(
      planChart(page).locator("[data-plan-bar-row]"),
      "the chart does not draw one card for each of its four steps"
    ).toHaveCount(bars.length);
    await expect
      .poll(() => chartOrder(page), {
        message: "the cards are not t3, t2, t1 and t6, with the cycle's line between t1 and t6",
      })
      .toEqual(charted);
    await expect(
      planChart(page).locator("[data-plan-head]"),
      "the chart draws its head row at 390 px"
    ).toBeHidden();
    await expect(
      planChart(page).locator("svg[data-plan-links] path:visible"),
      "the chart draws a curve at 390 px"
    ).toHaveCount(0);

    const estimates = new Map(
      (await planChartRows(page))
        .filter((row) => row.kind === "bar")
        .map((row) => [row.id, row.estimate] as const)
    );
    for (const card of await stepLayouts(page)) {
      const at = `the card of ${card.id}`;
      expect(card.row.borderLeftWidth, `${at} has no 4 px left edge`).toBe("4px");
      expect(card.row.borderLeftColor, `${at}'s left edge is not the step's colour`).toBe(
        COLOURS.step
      );
      expect(card.track.height, `${at}'s track is not 28 px high`).toBeCloseTo(28, 0);
      expect(
        card.bar.width > 0 &&
          card.bar.left >= card.track.left - 0.5 &&
          card.bar.right <= card.track.right + 0.5 &&
          card.bar.top >= card.track.top - 0.5 &&
          card.bar.bottom <= card.track.bottom + 0.5,
        `${at}'s track does not hold its planned bar`
      ).toBe(true);
      expect(card.line.estimate, `${at} draws no estimate on its line`).not.toBeNull();
      expect(estimates.get(card.id), `${at} does not say its estimate, ${SIZED.words}`).toBe(
        SIZED.words
      );
      expect(
        [card.line.estimate ?? -1, ...card.line.needs, ...card.line.serves].filter(
          (top) => top < card.track.bottom
        ),
        `${at} draws its estimate, a need or a statement above the bottom of its track`
      ).toEqual([]);
    }

    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));
    await page.keyboard.press("ArrowDown");
    await expect
      .poll(() => focusedNodeId(page), { message: `the arrow did not reach ${step(T.second)}` })
      .toBe(step(T.second));
    await expect
      .poll(
        async () =>
          (await stepLayouts(page)).find((card) => card.id === step(T.second))?.row.boxShadow ?? "",
        { message: `${T.second}'s focused card draws no ring of ink` }
      )
      .toContain(COLOURS.ink);
    expect(
      (await stepLayouts(page)).find((card) => card.id === step(T.second))?.row.backgroundColor,
      `${T.second}'s focused card is marked by the step's tint`
    ).not.toBe(COLOURS.stepTint);
    await assertPageFits(page);

    await page.setViewportSize({ height: PHONE_K.height, width: 320 });
    await assertPageFits(page);
  });
});

// SLOW(>=2s): a seeded plan read in both views at two widths.
test("the Plan tab names a needed task by its words, with no mark of their source @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedPlanMarks, async (page, seeded) => {
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const first = blockNodeId(planSlug, "t1");
    const second = blockNodeId(planSlug, "t2");
    const expectPlainWords = (words: string, what: string) => {
      expect(
        ["*", "\\", ":::", "dispatch://"].filter((mark) => words.includes(mark)),
        `${what} draws a mark of its source`
      ).toEqual([]);
    };
    const expectPlainNeed = (words: string) => {
      expectPlainWords(words, "a need");
      expect(words, "a need drops the number its task's words start with").toMatch(/^1\./);
      expect(words, "a need is not named by the words of the task it needs").toContain("Stand");
    };
    for (const size of [DESKTOP, PHONE_K]) {
      await page.setViewportSize(size);
      await gotoIssue(page, planPath(seeded.key));
      await expect(
        planView(page, "chart"),
        `Plan does not open on the chart at ${size.width} px`
      ).toHaveAttribute("aria-pressed", "true");
      const need = nodeRow(page, second).first().locator("[data-plan-need]");
      await expect(need.first(), `t2's need draws no words at ${size.width} px`).toHaveText(/\S/);
      for (const [id, words] of [
        [first, "Stand"],
        [second, "Read"],
      ] as const) {
        await expect(
          nodeRow(page, id).first().locator("[data-node-words]"),
          "a chart row names its step by its number alone"
        ).toContainText(words);
      }
      await expect(need, `t2 does not name the task it needs at ${size.width} px`).toHaveCount(1);
      await expect(need).toHaveAttribute("data-plan-need", first);
      expectPlainNeed(await need.innerText());
      const serves = nodeRow(page, second).first().locator("[data-plan-serve]");
      await expect(serves, "t2 does not name both statements it serves").toHaveCount(2);
      expect(
        (await serves.allInnerTexts()).filter((words) =>
          ["*", "\\"].some((mark) => words.includes(mark))
        ),
        "a statement chip draws a mark of its source"
      ).toEqual([]);

      await showSteps(page);
      const row = taskRow(page, "t2");
      const stepNeed = row.locator("[data-plan-need]");
      await expect(
        stepNeed,
        `t2's step does not name the task it needs at ${size.width} px`
      ).toHaveCount(1);
      await expect(stepNeed).toHaveAttribute("data-plan-need", first);
      await expect(stepNeed).toHaveText(/\S/);
      expectPlainNeed(await stepNeed.innerText());
      for (const [id, words] of [
        ["t1", "Stand"],
        ["t2", "Read"],
      ] as const) {
        const link = taskRow(page, id).locator("[data-node-words]");
        await expect(link, `the step of ${id} is not named by its words`).toContainText(words);
        expectPlainWords(await link.innerText(), `the step of ${id}`);
      }
      await expect(row.locator("[data-plan-serve]")).toHaveCount(2);
      expect(
        (await row.locator("[data-plan-serve]").allInnerTexts()).filter((words) =>
          ["*", "\\"].some((mark) => words.includes(mark))
        ),
        "a statement of a step draws a mark of its source"
      ).toEqual([]);
    }
  });
});

// SLOW(>=2s): it seeds the ordered plan, loads the chart at a step's address, and goes back.
test("the Plan tab's chart drawn again after the shell's fallback lands the address's step", async ({
  browser,
}) => {
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    const inboxCode = Promise.withResolvers<void>();
    let asked = 0;
    await page.route(
      (url) => /\/assets\/inbox-surface-[^/]*\.js$/.test(url.pathname),
      async (route) => {
        asked += 1;
        await inboxCode.promise;
        await route.continue();
      }
    );
    try {
      await gotoIssue(page, planPath(seeded.key, `#b-${T.first}`));
      await expect
        .poll(() => focusedNodeId(page), { message: `#b-${T.first} does not focus its row` })
        .toBe(step(T.first));

      await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
      await expect
        .poll(() => asked, { message: "the press on Dispatch asked for no Inbox code" })
        .toBeGreaterThan(0);

      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`${planPath(seeded.key)}#b-${T.first}$`));
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the chart drawn again leaves the focus on no step of its own",
        })
        .toBe(step(T.first));
    } finally {
      inboxCode.resolve();
    }
  });
});

// SLOW(>=2s): seeds two tasks, holds the plan's blocks, and waits for a live parent removal.
test("a late Plan tab address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
  browser,
}) => {
  await createProject({ key: "VLP", name: "View landings" });
  const parent = await createIssue({ project: "VLP", title: "Parent" });
  const issue = await createIssue({
    force: true,
    parent: parent.key,
    project: "VLP",
    spec: ":::requirement{#r1}\nThe chart draws every task of the plan.\n:::\n",
    title: "A late plan task",
  });
  const serves = specBlockRef(issue.key, "r1");
  const plan = await createIssueArtifact(issue.key, {
    content: `The plan.\n\n:::plan_task{#t1 serves="${serves}"}\nStand the harness up.\n:::\n\n:::plan_task{#t2 serves="${serves}"}\nRead the chart back.\n:::\n`,
    name: "plan.md",
  });
  const task = blockNodeId((await getArtifact(plan.artifact.id)).slug, "t2");
  const reader = await asUser(browser, "alice");
  try {
    await withIssuePage(reader, "alice");
    const page = await reader.newPage();
    await page.setViewportSize(DESKTOP);
    const blocks = Promise.withResolvers<void>();
    let held = 0;
    await page.route(
      (url) => readsBlocks(url, plan.artifact.id),
      async (route) => {
        held += 1;
        await blocks.promise;
        await route.continue();
      }
    );
    const traffic = await watchLoad(page);
    await gotoIssue(page, `${presetPath(issue.key, "plan")}#b-t2`);
    await expect.poll(() => held).toBeGreaterThan(0);
    await expect(planBody(page)).toBeVisible();
    await expect(planBody(page).locator("[data-node-row]")).toHaveCount(0);
    await openDetails(page);
    await liveUpdateTakesTheParentLink(page, issue.key, parent.key);
    const row = planBody(page).locator(`[data-node-row][data-node-id="${task}"]`);
    await expect(row).toHaveCount(0);
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    blocks.resolve();
    await expectNothingLater(page, traffic, () => expect(row).toHaveCount(1));
    await expectStillOnBody(page, offsets, before, "the addressed task's chart row was drawn");
  } finally {
    await reader.close();
  }
});

interface SeededRun {
  readonly cells: {
    readonly agent: string;
    readonly attempt: string;
    readonly model: string;
    readonly result: string;
    readonly role: string;
    readonly step: string;
    readonly type: string;
  };
  readonly ended: string | null;
  readonly id: string;
  readonly input: Parameters<typeof putStep>[2];
  readonly started: string | null;
  readonly task: string;
}

const NO_CELL = "—";

const stepAt = (time: string) => `2026-11-16T${time}:00Z`;

async function seedSteps(): Promise<{ key: string; runs: readonly SeededRun[] }> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Runs of two tasks" });
  const agent = (role: string) => `legion-core-${issue.key.toLowerCase()}-${role}`;
  const run = (input: SeededRun["input"], cells: SeededRun["cells"]): SeededRun => ({
    cells,
    ended: input.ended_at ?? null,
    id: crypto.randomUUID(),
    input,
    started: input.started_at ?? null,
    task: input.task ?? "",
  });
  const implementer = { agent: agent("implementer"), role: "implementer", type: "implementation" };
  const runs = [
    run(
      {
        ...implementer,
        ended_at: stepAt("08:30"),
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        result: "passed",
        started_at: stepAt("08:00"),
        step: 1,
        task: "docs",
        type: "documentation",
      },
      {
        agent: agent("implementer"),
        attempt: "1",
        model: "anthropic/claude-opus-5",
        result: "passed",
        role: "implementer",
        step: "1",
        type: "documentation",
      }
    ),
    run(
      {
        ...implementer,
        ended_at: stepAt("09:40"),
        generation: 1,
        kind: "step",
        model: "anthropic/claude-opus-5",
        result: "passed",
        started_at: stepAt("09:00"),
        step: 2,
        task: "default",
      },
      {
        agent: agent("implementer"),
        attempt: "1",
        model: "anthropic/claude-opus-5",
        result: "passed",
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
    run(
      {
        agent: agent("reviewer"),
        ended_at: stepAt("10:30"),
        generation: 1,
        kind: "step",
        model: "openai/gpt-6.1-sol",
        result: "failed",
        returned_to: 2,
        role: "reviewer",
        started_at: stepAt("10:00"),
        step: 4,
        task: "default",
        type: "review",
      },
      {
        agent: agent("reviewer"),
        attempt: "1",
        model: "openai/gpt-6.1-sol",
        result: "failed, returned to step 2",
        role: "reviewer",
        step: "4",
        type: "review",
      }
    ),
    run(
      {
        ...implementer,
        generation: 1,
        kind: "step",
        started_at: stepAt("10:31"),
        step: 2,
        task: "default",
      },
      {
        agent: agent("implementer"),
        attempt: "2",
        model: NO_CELL,
        result: "running",
        role: "implementer",
        step: "2",
        type: "implementation",
      }
    ),
    run(
      {
        ended_at: stepAt("11:00"),
        generation: 1,
        kind: "merge",
        result: "passed",
        role: "merger",
        step: 0,
        task: "default",
      },
      {
        agent: NO_CELL,
        attempt: "1",
        model: NO_CELL,
        result: "passed",
        role: "merger",
        step: "Merge",
        type: NO_CELL,
      }
    ),
  ];
  for (const seeded of runs) await putStep(issue.key, seeded.id, seeded.input);
  return { key: issue.key, runs };
}

function runRow(page: Page, run: SeededRun): Locator {
  const at = run.started ?? run.ended ?? "";
  return runsTable(page, run.task)
    .locator("tbody tr")
    .filter({ has: page.locator(`time[datetime="${at}"]`) });
}

async function expectRunDrawn(page: Page, run: SeededRun, what: string): Promise<void> {
  const row = runRow(page, run);
  await expect(row, `${what}: the steps draw no row of run ${run.id}`).toHaveCount(1);
  const cells = row.getByRole("cell");
  const places = {
    agent: 3,
    attempt: 5,
    model: 4,
    result: 8,
    role: 1,
    step: 0,
    type: 2,
  } as const;
  for (const [field, place] of Object.entries(places) as [keyof SeededRun["cells"], number][]) {
    await expect(cells.nth(place), `${what}: the ${field} of run ${run.id}`).toHaveText(
      run.cells[field]
    );
  }
  for (const [field, place, at] of [
    ["started", 6, run.started],
    ["ended", 7, run.ended],
  ] as const) {
    const cell = cells.nth(place);
    if (at === null) {
      await expect(cell, `${what}: run ${run.id} draws a time it has no ${field} for`).toHaveText(
        NO_CELL
      );
      continue;
    }
    await expect
      .poll(async () => Date.parse((await cell.locator("time").getAttribute("datetime")) ?? ""), {
        message: `${what}: the ${field} of run ${run.id} names another instant`,
      })
      .toBe(Date.parse(at));
  }
}

function cutValues(page: Page): Promise<string[]> {
  return planBody(page).evaluate((body) => {
    const found: string[] = [];
    for (const cell of body.querySelectorAll<HTMLElement>("[data-plan-steps] td")) {
      const what = `"${(cell.textContent ?? "").trim()}"`;
      if (cell.scrollWidth > cell.clientWidth + 1) {
        found.push(`${what} is ${cell.scrollWidth} px in ${cell.clientWidth} px`);
      }
      for (const part of [cell, ...cell.querySelectorAll<HTMLElement>("*")]) {
        const style = getComputedStyle(part);
        if (style.textOverflow === "ellipsis" || style.webkitLineClamp !== "none") {
          found.push(`${what} is cut by ${part.tagName}'s ellipsis or line clamp`);
        }
      }
    }
    return found;
  });
}

// SLOW(>=2s): five step records written, and the Plan tab's steps opened at two widths.
test("each task's row in the Plan tab's steps opens its runs, each as its record holds it, whole at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSteps, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, planPath(seeded.key));
      await showSteps(page);
      for (const task of ["docs", "default"]) {
        await expect(runsTable(page, task), `${task}'s runs are drawn before a press`).toHaveCount(
          0
        );
        await openRuns(runTaskRow(page, task), `the row of ${task}`);
      }
      for (const run of seeded.runs) await expectRunDrawn(page, run, `at ${width} px`);
      await expect(
        runsTable(page, "default").locator("tbody tr"),
        `default's runs are not its four records at ${width} px`
      ).toHaveCount(4);
      expect(await cutValues(page), `a value of a run is not whole at ${width} px`).toEqual([]);
      await assertPageFits(page);
    }
  });
});

// SLOW(>=2s): writes five step records and waits for a real event, its read and catch-up.
test("a task's opened runs draw a run whose record reaches the server after its event's refresh has read", async ({
  browser,
}) => {
  await phase(browser, seedSteps, async (page, seeded) => {
    const reads = watchStepsReads(page, seeded.key);
    await gotoIssue(page, planPath(seeded.key));
    await showSteps(page);
    await openRuns(runTaskRow(page, "default"), "the row of default");
    await expect(runsTable(page, "default").locator("tbody tr")).toHaveCount(4);
    await expect
      .poll(() => reads.sent() > 0 && reads.quietFor(0), {
        message: "the opening read of the steps did not answer",
      })
      .toBe(true);

    const eventRead = reads.sent();
    await patchIssue(seeded.key, { status: "in_progress" });
    await expect
      .poll(() => reads.answered(eventRead), {
        message: "no read of the steps after the status moved has answered",
      })
      .toBe(true);

    const late = crypto.randomUUID();
    const started = new Date().toISOString();
    await putStep(seeded.key, late, {
      agent: `legion-core-${seeded.key.toLowerCase()}-reviewer`,
      generation: 1,
      kind: "step",
      model: "openai/gpt-6.1-sol",
      role: "reviewer",
      started_at: started,
      step: 4,
      task: "default",
      type: "review",
    });
    await expect(
      runsTable(page, "default").locator("tbody tr"),
      "the run written after its event's read was never drawn"
    ).toHaveCount(5, { timeout: 10_000 });
  });
});

async function seedExperiment(): Promise<{ named: string; unnamed: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const named = await createIssue({ project: "CORE", title: "Runs of an experiment" });
  const unnamed = await createIssue({ project: "CORE", title: "Runs of a newest run with none" });
  const write = async (
    key: string,
    generation: number,
    task: string,
    drawn?: Parameters<typeof putStepExperiment>[2]
  ) => {
    const id = crypto.randomUUID();
    await putStep(key, id, {
      agent: `legion-core-${key.toLowerCase()}-implementer`,
      ended_at: stepAt(`${9 + generation}:30`),
      generation,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role: "implementer",
      started_at: stepAt(`${9 + generation}:00`),
      step: 2,
      task,
      type: "implementation",
    });
    if (drawn !== undefined) await putStepExperiment(key, id, drawn);
  };
  const first = { experiment: "planning", variant: "a" };
  const newest = { experiment: "planning", variant: "b" };
  await write(named.key, 1, "default", first);
  await write(named.key, 2, "default", newest);
  await write(named.key, 2, "docs", newest);
  await write(unnamed.key, 1, "default", first);
  await write(unnamed.key, 2, "default");
  return { named: named.key, unnamed: unnamed.key };
}

// SLOW(>=2s): nine step and experiment records written, and two issues loaded at two widths.
test("the Plan tab's steps name the experiment and the variant of the newest run once above the rows, and none where none is named", async ({
  browser,
}) => {
  await phase(browser, seedExperiment, async (page, seeded) => {
    for (const width of [1440, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, planPath(seeded.named));
      await showSteps(page);
      await expect(
        stepRows(page),
        `the steps of ${seeded.named} do not draw its two tasks at ${width} px`
      ).toHaveCount(2);
      const line = planBody(page).locator("[data-step-variant]");
      await expect(
        line,
        `the steps draw no experiment line for the newest run of ${seeded.named} at ${width} px`
      ).toHaveCount(1);
      await expect(line, `the experiment line at ${width} px`).toHaveText(
        "Experiment planning: variant b"
      );
      await expect(
        planBody(page).getByText(/^Experiment /u),
        `the steps draw more than one experiment line at ${width} px`
      ).toHaveCount(1);
      const lineBox = await boxOf(line, "the experiment line");
      expect(
        lineBox.y + lineBox.height,
        `the experiment line is not above the rows at ${width} px`
      ).toBeLessThanOrEqual((await boxOf(stepRows(page).first(), "the first row")).y + 1);

      await gotoIssue(page, planPath(seeded.unnamed));
      await showSteps(page);
      await expect(stepRows(page)).toHaveCount(1);
      await expect(
        planBody(page).getByText(/^Experiment /u),
        `the steps of ${seeded.unnamed} draw an experiment its newest run does not name at ${width} px`
      ).toHaveCount(0);
      await expect(planBody(page).locator("[data-step-variant]")).toHaveCount(0);
    }
  });
});

async function seedPlannedSteps(): Promise<{ planned: string }> {
  await createProject({ key: "CORE", name: "Core" });
  const planned = await createIssue({ project: "CORE", title: "Runs of a plan" });
  await putPlan(planned.key, [
    { id: "docs", needs: [], steps: ["implementer"] },
    { id: "default", needs: [], steps: ["implementer", "reviewer"] },
    { id: "release", needs: ["docs", "default"], steps: ["tester"] },
    { id: "cleanup", steps: ["reviewer"] },
  ]);
  const run = (task: string, step: number, role: string, from: string, to?: string) => {
    const input: Parameters<typeof putStep>[2] = {
      agent: `legion-core-${planned.key.toLowerCase()}-${role}`,
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      role,
      started_at: stepAt(from),
      step,
      task,
      type: role === "reviewer" ? "review" : "implementation",
    };
    return putStep(
      planned.key,
      crypto.randomUUID(),
      to === undefined ? input : { ...input, ended_at: stepAt(to), result: "passed" }
    );
  };
  await run("earlier", 1, "implementer", "07:00", "07:30");
  await run("docs", 1, "implementer", "08:00", "08:30");
  await run("default", 1, "implementer", "09:00", "09:40");
  await run("default", 2, "reviewer", "10:00");
  return { planned: planned.key };
}

async function seedPlannedAndUnrunSteps(): Promise<{ planned: string; unrun: string }> {
  const seeded = await seedPlannedSteps();
  const unrun = await createIssue({ project: "CORE", title: "A plan none of whose steps ran" });
  await putPlan(unrun.key, [
    { id: "default", needs: [], steps: ["implementer", "reviewer"] },
    { id: "docs", needs: ["default"], steps: ["implementer"] },
  ]);
  return { ...seeded, unrun: unrun.key };
}

const PLANNED_TASKS = ["docs", "default", "release", "cleanup", "earlier"] as const;

async function openEveryTasksRuns(
  page: Page,
  key: string,
  tasks: readonly string[]
): Promise<void> {
  await gotoIssue(page, planPath(key));
  await showSteps(page);
  for (const task of tasks) await openRuns(runTaskRow(page, task), `the row of ${task}`);
}

function needsLine(page: Page, task: string): Locator {
  return stepTask(page, task)
    .locator(":scope > p")
    .filter({ hasText: /^Needs / });
}

// SLOW(>=2s): a plan and four step records written, and each task's runs opened.
test("a task's opened runs name the tasks of the plan it needs, and say where its plan recorded none", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    await expect(
      planBody(page).locator("tbody tr"),
      `the steps of ${seeded.planned} do not draw its four runs`
    ).toHaveCount(4);
    await expect(
      needsLine(page, "release"),
      "the steps do not name the two tasks of the plan release needs"
    ).toHaveText("Needs docs, default");
    await expect(
      stepTask(page, "release").locator(":scope > p + ol"),
      "release's line of needs is not directly above its planned steps"
    ).toHaveCount(1);
    await expect(
      needsLine(page, "cleanup"),
      "the steps do not say that cleanup's plan node recorded no needs"
    ).toHaveText("Needs not recorded");
    await expect(
      runsTable(page, "earlier").locator("tbody tr"),
      "earlier draws no run"
    ).toHaveCount(1);
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        needsLine(page, task),
        `${task}, which needs no task or which the plan does not hold, draws a line of needs`
      ).toHaveCount(0);
    }
  });
});

// SLOW(>=2s): a plan and four step records written, and each task's runs opened.
test("a task's opened runs list the steps the plan gives it, each with its place, name and state, above its runs", async ({
  browser,
}) => {
  await phase(browser, seedPlannedSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    for (const [task, steps] of [
      ["docs", ["1 implementer passed"]],
      ["default", ["1 implementer passed", "2 reviewer running"]],
      ["release", ["1 tester not started"]],
      ["cleanup", ["1 reviewer not started"]],
    ] as const) {
      const planned = stepTask(page, task).getByRole("list", {
        exact: true,
        name: `Planned steps of task ${task}`,
      });
      await expect(planned, `the steps list no planned steps of ${task}`).toHaveCount(1);
      await expect(
        planned.getByRole("listitem"),
        `the planned steps of ${task} do not each read their place, their name and their state`
      ).toHaveText([...steps]);
    }
    const above = await boxOf(
      stepTask(page, "default").getByRole("list", { name: "Planned steps of task default" }),
      "default's planned steps"
    );
    expect(
      above.y + above.height,
      "default's planned steps are not above its runs"
    ).toBeLessThanOrEqual((await boxOf(runsTable(page, "default"), "default's runs")).y + 1);
    await expect(runsTable(page, "default").locator("tbody tr")).toHaveCount(2);
    await expect(
      runsTable(page, "earlier").locator("tbody tr"),
      "earlier draws no run"
    ).toHaveCount(1);
    await expect(
      stepTask(page, "earlier").locator("ol"),
      "earlier, which the plan does not hold, lists planned steps"
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): two plans and four step records written, and two issues' runs opened.
test("a task's opened runs say that a task of the plan has no run yet, and a plan none of whose steps ran reads no None", async ({
  browser,
}) => {
  await phase(browser, seedPlannedAndUnrunSteps, async (page, seeded) => {
    await openEveryTasksRuns(page, seeded.planned, PLANNED_TASKS);
    for (const task of ["release", "cleanup"]) {
      await expect(
        stepTask(page, task).locator(":scope > ol + p"),
        `the steps do not say, under its planned steps, that none of ${task}'s steps has run`
      ).toHaveText(`No step of task ${task} has run yet.`);
      await expect(runsTable(page, task)).toHaveCount(0);
    }
    for (const task of ["docs", "default", "earlier"]) {
      await expect(
        stepTask(page, task).getByText(`No step of task ${task} has run yet.`),
        `${task}, which ran, says that none of its steps has run`
      ).toHaveCount(0);
    }

    await openEveryTasksRuns(page, seeded.unrun, ["default", "docs"]);
    await expect(
      planBody(page).getByText(/^No step of task /u),
      `the steps of ${seeded.unrun} do not draw its plan's tasks, each saying none of its steps has run`
    ).toHaveText(["No step of task default has run yet.", "No step of task docs has run yet."]);
    await expect(planBody(page).locator("tbody tr"), `${seeded.unrun} draws a run`).toHaveCount(0);
    await expect(
      planBody(page).getByText("None", { exact: true }),
      `the steps of ${seeded.unrun}, whose plan holds two tasks, read None`
    ).toHaveCount(0);
  });
});

// SLOW(>=2s): a seeded plan read at four addresses in both views.
test("?q= keeps the tasks that hold its words in the chart and in the steps alike, and says when none does", async ({
  browser,
}) => {
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    await gotoIssue(page, planPath(seeded.key, "?q=Task%20t1"));
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await expect
      .poll(() => chartOrder(page), { message: "?q=Task t1 does not chart t1 alone" })
      .toEqual([step(T.first)]);
    await showSteps(page);
    await expect
      .poll(() => stepIds(page), { message: "?q=Task t1 does not list t1 alone" })
      .toEqual([T.first]);
    await expect(planBody(page).locator("[data-plan-cycle]")).toHaveCount(0);

    await gotoIssue(page, planPath(seeded.key, `?q=Task%20${T.knotA}`));
    await expect
      .poll(() => chartOrder(page), {
        message: `?q=Task ${T.knotA} does not chart its cycle alone`,
      })
      .toEqual(["cycle"]);
    await showSteps(page);
    await expect.poll(() => stepIds(page)).toEqual([T.knotA]);

    await gotoIssue(page, planPath(seeded.key, "?q=NOTHING-HOLDS-THIS"));
    const none = planBody(page).getByText(EMPTY_STATE_LINES.no_match, { exact: true });
    await expect(none, "?q= that keeps no task does not say so in the chart").toHaveCount(1);
    await expect(planChart(page).locator("[data-plan-bar-row], [data-plan-cycle-row]")).toHaveCount(
      0
    );
    await showSteps(page);
    await expect(none, "?q= that keeps no task does not say so in the steps").toHaveCount(1);
    await expect(stepRows(page)).toHaveCount(0);

    await gotoIssue(page, planPath(seeded.key));
    await expect(planBody(page).getByText(EMPTY_STATE_LINES.no_match)).toHaveCount(0);
    await expect.poll(() => chartOrder(page)).toHaveLength(5);
  });
});

async function seedSavedLinks(): Promise<{ key: string; slug: string }> {
  await createProject({ key: "LEG", name: "Legion" });
  const issue = await createIssue({ project: "LEG", title: "Records its steps" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content:
      ":::plan_task{#t1}\nRead the issue's open asks.\n:::\n\n" +
      `:::plan_task{#t2 needs="dispatch://${issue.key}/artifact/plan-md#b-t1"}\nSort the drawn asks by urgency.\n:::\n`,
    name: "plan.md",
  });
  await putPlan(
    issue.key,
    [
      { id: "t1", needs: [], steps: ["implementer"] },
      { id: "t2", needs: ["t1"], steps: ["implementer", "reviewer"] },
    ],
    artifact.id
  );
  const run = (task: string, step: number, role: string, from: string, to: string) =>
    putStep(issue.key, crypto.randomUUID(), {
      agent: `legion-leg-${issue.key.toLowerCase()}-${role}`,
      ended_at: stepAt(to),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role,
      started_at: stepAt(from),
      step,
      task,
      type: role === "reviewer" ? "review" : "implementation",
    });
  await run("old-task", 1, "implementer", "07:00", "07:30");
  await run("t2", 1, "implementer", "09:00", "09:40");
  await run("t2", 2, "reviewer", "10:00", "10:30");
  return { key: issue.key, slug: (await getArtifact(artifact.id)).slug };
}

async function openedRuns(page: Page): Promise<string[]> {
  return stepsList(page)
    .locator(':scope > li:has(> [data-plan-runs] [aria-expanded="true"])')
    .evaluateAll((rows) =>
      rows.map(
        (row) => row.getAttribute("data-plan-task") ?? row.getAttribute("data-plan-run-task") ?? ""
      )
    );
}

// SLOW(>=2s): a plan, three runs and a later one written, and the Plan tab read at six addresses.
test("?task=, /steps and a saved Steps link open the addressed task's runs in its row of the steps @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSavedLinks, async (page, seeded) => {
    await gotoIssue(page, planPath(seeded.key));
    await expect(
      planView(page, "chart"),
      "a bare /plan does not open on the chart"
    ).toHaveAttribute("aria-pressed", "true");
    await showSteps(page);
    expect(await openedRuns(page), "a bare /plan opens a task's runs").toEqual([]);
    await expect(
      taskRow(page, "t2").locator("[data-node-words]"),
      "t2's step is not a link to its block in the plan document"
    ).toHaveAttribute("href", `/issues/${seeded.key}/artifacts/${seeded.slug}#b-t2`);
    await expect(
      runTaskRow(page, "old-task"),
      "a task the plan does not hold has no row"
    ).toHaveCount(1);
    await expect
      .poll(() => stepIds(page), {
        message: "a task the plan does not hold does not come after the plan's tasks",
      })
      .toEqual(["t1", "t2", "run:old-task"]);

    await gotoIssue(page, planPath(seeded.key, "?task=t2"));
    await expect(planView(page, "steps"), "?task= does not open the steps").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => openedRuns(page), { message: "?task=t2 does not open t2's runs alone" })
      .toEqual(["t2"]);
    await expect(runsTable(page, "t2").locator("tbody tr")).toHaveCount(2);
    await expect(runsTable(page, "t2").getByRole("cell").first()).toBeInViewport();

    await gotoIssue(page, `/issues/${seeded.key}/steps`);
    await expect(planView(page, "steps"), "/steps does not open the steps").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(() => openedRuns(page), { message: "/steps does not open the newest run's task" })
      .toEqual(["t2"]);

    await gotoIssue(page, `/issues/${seeded.key}/steps?task=old-task`);
    await expect(page).toHaveURL(new RegExp(`/issues/${seeded.key}/plan\\?task=old-task$`));
    await expect
      .poll(() => openedRuns(page), {
        message: "/steps?task=old-task does not open the runs of the task the plan does not hold",
      })
      .toEqual(["old-task"]);
    await expect(runsTable(page, "old-task").locator("tbody tr")).toHaveCount(1);
    await expect(runsTable(page, "old-task").getByRole("cell").first()).toBeInViewport();

    await putStep(seeded.key, crypto.randomUUID(), {
      agent: `legion-leg-${seeded.key.toLowerCase()}-implementer`,
      ended_at: stepAt("11:30"),
      generation: 1,
      kind: "step",
      model: "anthropic/claude-opus-5",
      result: "passed",
      role: "implementer",
      started_at: stepAt("11:00"),
      step: 1,
      task: "t1",
      type: "implementation",
    });
    await gotoIssue(page, `/issues/${seeded.key}/steps`);
    await expect
      .poll(() => openedRuns(page), { message: "/steps does not follow the newest run to t1" })
      .toEqual(["t1"]);

    await gotoIssue(page, planPath(seeded.key, "?task=t1"));
    await runsOf(taskRow(page, "t1")).click();
    await expect(
      runsOf(taskRow(page, "t1")),
      "a press does not close an addressed task's runs"
    ).toHaveAttribute("aria-expanded", "false");
    await openRuns(taskRow(page, "t2"), "the row of t2");
    await assertPageFits(page);
  });
});

async function seedChildren(): Promise<{ child: string; parent: string }> {
  await createProject({ key: "PORD", name: "Plan order" });
  const parent = (await createIssue({ project: "PORD", title: "Ship the ordered plan" })).key;
  const child = (await createIssue({ parent, project: "PORD", title: "Build the child's part" }))
    .key;
  const planText = (
    key: string,
    tasks: readonly (readonly [string, string, string[], number?])[]
  ) =>
    tasks
      .map(([id, label, needs, size]) => {
        const refs = needs.map((need) => `dispatch://${key}/artifact/plan-md#b-${need}`).join(" ");
        return `:::plan_task{#${id}${refs === "" ? "" : ` needs="${refs}"`}${size === undefined ? "" : ` size="${size}"`}}\n${label}\n:::\n`;
      })
      .join("\n");
  await createIssueArtifact(parent, {
    content: planText(parent, [
      ["t1", "Lay the base.", ["t6"], 30],
      ["t2", "Finish on the child's work.", [], 60],
      ["t3", "Agree the wording.", ["t4"], 15],
      ["t4", "Word the agreement.", ["t3"], 15],
      ["t5", "Write the notes.", []],
      ["t6", "Clear the ground.", [], 90],
    ]),
    name: "plan.md",
  });
  await createIssueArtifact(child, {
    content: planText(child, [
      ["c1", "Read the child's input.", [], 20],
      ["c2", "Check the child's output.", ["c1"], 40],
    ]),
    name: "plan.md",
  });
  await changeIssueStatus(
    child,
    { status: "in_progress" },
    { idempotencyKey: `pord-moves-${child}` }
  );
  return { child, parent };
}

// SLOW(>=2s): seeds a parent and a child with two plans, and reads the parent's Plan tab twice.
test("a parent's steps hold its children's tasks in the same order, each marked with its issue's key @phone", async ({
  browser,
}) => {
  await phase(browser, seedChildren, async (page, { child, parent }) => {
    await gotoIssue(page, planPath(parent));
    await showSteps(page);
    await expect
      .poll(() => stepIds(page))
      .toEqual(["t6", "t1", "t2", "t3", "t4", "t5", `${child}/c1`, `${child}/c2`]);
    for (const key of [`${child}/c1`, `${child}/c2`]) {
      const named = taskRow(page, key).getByTestId("plan-task-child");
      await expect(named, `${key} is not marked with its issue's key`).toHaveText(child);
      await expect(named).toHaveAttribute("href", `/issues/${child}/plan`);
      await expect(runsOf(taskRow(page, key)), `${key}, a child's task, holds runs`).toHaveCount(0);
    }
    await expect(stepsList(page).getByTestId("plan-task-child")).toHaveCount(2);
    await expect(
      taskRow(page, `${child}/c2`).locator("[data-plan-need]"),
      "the child's c2 does not name the child's task it needs"
    ).toHaveText("Read the child's input.");
    await expect(
      taskRow(page, `${child}/c1`).locator("[data-node-words]"),
      "the child's c1 is not a link to its block in the child's plan document"
    ).toHaveAttribute("href", new RegExp(`^/issues/${child}/artifacts/[^/#]+#b-c1$`));
    const cycle = planBody(page).locator("[data-plan-cycle]");
    await expect(cycle).toHaveCount(1);
    await expect(cycle.getByRole("link")).toHaveText(["Agree the wording.", "Word the agreement."]);
    await expect(taskRow(page, "t6").locator("[data-plan-facts]")).toContainText("1h30m");
    await expect(taskRow(page, "t5").locator("[data-plan-facts]")).toContainText(
      PLAN_WORDS.no_estimate
    );
    await assertPageFits(page);

    await gotoIssue(page, planPath(parent, "?q=CHILD"));
    await showSteps(page);
    await expect.poll(() => stepIds(page)).toEqual(["t2", `${child}/c1`, `${child}/c2`]);
  });
});
