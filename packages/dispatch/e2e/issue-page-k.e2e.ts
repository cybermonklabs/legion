/** @stack real the view orders the plan's blocks and needs the server stored */
import type { Locator, Page, Route } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  BLOCK_ATTRIBUTE_LABELS,
  DECLARED_WORDS,
  EMPTY_STATE_LINES,
  PLAN_WORDS,
  PRESET_NAMES,
  STATE_LINES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createNamedVersion,
  createProject,
  getArtifact,
  getIssue,
} from "./api";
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
import { gotoIssue, iconRail, issuePage, openDetails, phase, presetToggle } from "./issue-page";
import {
  DESKTOP,
  drawnRows,
  expectIssuePageDrawn,
  expectOpeningLanded,
  expectRowGroups,
  expectRowLayouts,
  focusThePage,
  nodeRow,
  rowGroups,
  rowLayouts,
  rowOf,
  tree,
} from "./issue-page-g";
import { liveUpdateTakesTheParentLink } from "./issue-page-h";
import { focusedNodeId, focusInside, idsOf, onScreen } from "./issue-page-i";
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
import { withIssuePage } from "./issue-page-option";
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

function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
}

async function primarySlug(key: string): Promise<string> {
  const primary = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(primary, `${key} carries no primary document`).toBeDefined();
  return primary?.slug ?? "";
}

/** `seedPlanOrder` with a size of `PLAN_ORDER_MINUTES` (30) minutes on `T.first`, `T.second`,
 *  `T.third` and `T.loose`, so each of those four has a known end and the chart draws its planned
 *  bar and the curves that join them. */
function seedSizedPlanOrder(): Promise<PlanOrderSeed> {
  return seedPlanOrder({ sized: true });
}

/** How long each sized task of `seedSizedPlanOrder` is: its minutes, the seed's own, and the
 *  words the chart writes them in. */
const SIZED = { minutes: PLAN_ORDER_MINUTES, words: "30m" } as const;

async function planOrderPlaces(seeded: PlanOrderSeed) {
  const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
  const step = (blockId: string) => blockNodeId(planSlug, blockId);
  const T = PLAN_ORDER_TASKS;
  return {
    bars: [step(T.third), step(T.second), step(T.first), step(T.loose)],
    charted: [step(T.third), step(T.second), step(T.first), "cycle", step(T.loose)],
    step,
    stepped: [T.third, T.second, T.first, T.knotA, T.knotB, T.loose].map(step),
  };
}

async function chartOrder(page: Page): Promise<string[]> {
  return (await planChartRows(page)).map((row) => (row.kind === "cycle" ? "cycle" : row.id));
}

async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  const box = await locator.boundingBox();
  expect(box, `${what} draws no box`).not.toBeNull();
  return box ?? { height: 0, width: 0, x: 0, y: 0 };
}

const MADE_UP_WORDS = [
  "Not started",
  "In progress",
  "Done",
  "Blocked",
  "Longest path",
  "points",
] as const;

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

const BLOCKS_READ = "**/api/v1/artifacts/*/blocks";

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
      planBody(page).locator('[role="tree"]'),
      "the view draws no tree waiting on its blocks while they are read"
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
    await presetToggle(page, "spec").click();
    await expect(presetToggle(page, "spec")).toHaveAttribute("aria-pressed", "true");
    await presetToggle(page, "plan").click();
    await expect(
      planChart(page).locator("[data-plan-bar-row]"),
      "the Plan view drawn again after a failed read of the plan's blocks draws no bar of the blocks held"
    ).toHaveCount(seeded.planTasks.length);
  } finally {
    await page.unroute(BLOCKS_READ, fail);
  }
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
    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    const question = blockNodeId(await primarySlug(seeded.key), seeded.openQuestion.blockId);
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), {
        message: "the conversation does not open on the question that waits on the reader",
      })
      .toBe(question);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("p");
    await expect(page).toHaveURL(new RegExp(`${planPath(seeded.key)}$`));
    const line = issuePage(page).locator('[data-plan-unreadable="plan"]');
    await expect(
      line,
      "the Plan view whose first read of the plan's blocks failed does not say it could not load the plan"
    ).toContainText(STATE_LINES.plan_unreadable);
    const retry = line.getByRole("button");
    await expect(retry, "the line saying the plan could not be loaded draws no Retry").toHaveCount(
      1
    );
    await expect(
      retry,
      "the Plan view with a refused read does not put the focus on its Retry"
    ).toBeFocused();
    await expect(
      planBody(page).locator("[data-plan-bar-row]"),
      "the Plan view whose first read of the plan's blocks failed draws a bar"
    ).toHaveCount(0);
    await expect(
      planBody(page).locator("[data-plan-switch]"),
      "the Plan view whose first read of the plan's blocks failed draws its switch"
    ).toHaveCount(0);
    await presetToggle(page, "spec").focus();
    await page.keyboard.press("Enter");
    await expect(presetToggle(page, "spec")).toHaveAttribute("aria-pressed", "true");
    await expect(
      presetToggle(page, "spec"),
      "Enter on the Spec control leaves the focus off it"
    ).toBeFocused();
    await page.keyboard.press("t");
    await page.keyboard.press("p");
    await expect(page).toHaveURL(new RegExp(`${planPath(seeded.key)}$`));
    await expect(
      retry,
      "t p from the Spec control with the plan's blocks refused does not put the focus on the plan's Retry"
    ).toBeFocused();
    await expect
      .poll(() => onScreen(retry), {
        message: "t p from the Spec control leaves the plan's focused Retry off the screen",
      })
      .toBe(true);
    refusing = false;
    await page.keyboard.press("Enter");
    await expect(
      planView(page, "chart"),
      "Enter on Retry once the plan's blocks are read does not draw the chart"
    ).toHaveAttribute("aria-pressed", "true");
    const bars = planChart(page).locator("[data-plan-bar-row]");
    await expect(bars).toHaveCount(seeded.planTasks.length);
    await expect(line, "the line saying the plan could not be loaded stays").toHaveCount(0);
    const first = await bars.first().getAttribute("data-node-id");
    await expect
      .poll(() => focusedNodeId(page), {
        message:
          "Enter on Retry once the plan's blocks are read does not put the focus on the chart's first row",
      })
      .toBe(first);
  } finally {
    await page.unroute(BLOCKS_READ, refuse);
  }
}

// SLOW(>=2s): a seeded plan read at seven widths, under both drawings and at a second address.
// If this test fails because it is brittle, delete it.
test("the Plan filter draws the tasks as ordered steps @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { bars, charted, step, stepped } = await planOrderPlaces(seeded);
    const specSlug = await primarySlug(seeded.key);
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
    await expectIssuePageDrawn(page);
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
        `the cycle's line does not link ${knot} to its own node`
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

    const column = page.getByTestId("issue-column");
    const box = await boxOf(planBody(page), "the view's box at 1440 px");
    expect(box.width, "the view's box is not 1300 px wide at 1440 px").toBeCloseTo(1300, 0);
    expect(
      Math.abs(box.y - (await boxOf(column, "the issue's column")).y - 22),
      "the view's box is not 22 px under the view row at 1440 px"
    ).toBeLessThanOrEqual(1);
    await expect(planBody(page), "the view's box does not keep 120 px under the chart").toHaveCSS(
      "margin-bottom",
      "120px"
    );
    await expectPlainView(page, "the chart");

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
          .map((chip) => chip.height - 2)
          .filter((lines) => Math.abs(lines - 18 * Math.max(1, Math.round(lines / 18))) > 0.5),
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

    await planView(page, "steps").click();
    await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
    await expectIssuePageDrawn(page);
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: "the steps are not drawn after the steps they need",
      })
      .toEqual(stepped);
    const rows = await drawnRows(page);
    const first = rowOf(rows, step(T.first));
    expect(first?.chips.join(" "), `${T.first} does not say what it needs`).toContain(
      BLOCK_ATTRIBUTE_LABELS.needs
    );
    expect(first?.chips.join(" "), `${T.first} does not name the task it needs`).toContain(
      `Task ${T.second}`
    );
    expect(first?.parent?.id, `${T.first} does not name the statement it serves`).toBe(
      blockNodeId(specSlug, requirementBlockId(1))
    );
    expect(first?.parent?.type).toBe("requirement");
    const cycleLine = planBody(page).locator("[data-plan-cycle]");
    await expect(cycleLine, "the steps do not draw the cycle's one line").toHaveCount(1);
    const line = await boxOf(cycleLine, "the cycle's line over the steps");
    expect(
      line.y + line.height,
      "the cycle's line does not stand above the steps"
    ).toBeLessThanOrEqual(
      (await boxOf(tree(page).locator("[data-node-row]").first(), "the first step")).y + 1
    );
    await expect(planBody(page), "the view's box does not keep 120 px under the steps").toHaveCSS(
      "margin-bottom",
      "120px"
    );
    await expectPlainView(page, "the steps");

    await page.setViewportSize(PHONE_K);
    await expectIssuePageDrawn(page);
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: "the steps' order is not the same at 390 px",
      })
      .toEqual(stepped);
    const phoneBox = await boxOf(planBody(page), "the view's box at 390 px");
    expect(
      Math.abs(phoneBox.y - (await boxOf(column, "the issue's column")).y - 10),
      "the view's box is not 10 px under the view row at 390 px"
    ).toBeLessThanOrEqual(1);
    expect(
      Math.abs(phoneBox.width - 342),
      "the view's box is not 342 px wide at 390 px"
    ).toBeLessThanOrEqual(1);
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

// SLOW(>=2s): a seeded plan walked by the keyboard at two widths and at five addresses.
// If this test fails because it is brittle, delete it.
test("the Plan view's chart is reached in order with the keyboard @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { charted, step, stepped } = await planOrderPlaces(seeded);
    const specSlug = await primarySlug(seeded.key);
    const T = PLAN_ORDER_TASKS;
    const reach = async (key: string, id: string, by = "the arrow") => {
      await page.keyboard.press(key);
      await expect
        .poll(() => focusedNodeId(page), { message: `${by} did not reach ${id}` })
        .toBe(id);
    };

    await gotoIssue(page, `/issues/${seeded.key}/conversation`);
    await expectIssuePageDrawn(page);
    await expectOpeningLanded(page);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("p");
    await expect(planView(page, "chart"), "t p does not open Plan on the chart").toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect(page).toHaveURL(new RegExp(`${planPath(seeded.key)}$`));
    await expect
      .poll(() => focusedNodeId(page), { message: `t p does not put the focus on ${T.third}` })
      .toBe(step(T.third));
    await expect
      .poll(() => onScreen(nodeRow(page, step(T.third)).first()), {
        message: `t p leaves ${T.third}'s row off screen`,
      })
      .toBe(true);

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
    await expect(page, `Enter on ${T.loose} does not go to it in the conversation`).toHaveURL(
      new RegExp(`/issues/${seeded.key}/conversation#b-${T.loose}$`)
    );

    await gotoIssue(page, planPath(seeded.key));
    await expectOpeningLanded(page);
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await planView(page, "chart").focus();
    await page.keyboard.press("Tab");
    await expect(planView(page, "steps"), 'Tab from "Chart" does not reach "Steps"').toBeFocused();
    await page.keyboard.press("Tab");
    await expect(
      planChart(page).locator('[data-node-row][tabindex="0"]'),
      'Tab from "Steps" does not reach the chart'
    ).toBeFocused();
    expect(await focusedNodeId(page), "the chart's tab stop is not its first step").toBe(
      step(T.third)
    );
    await planView(page, "steps").focus();
    await page.keyboard.press("Enter");
    await expect(planView(page, "steps"), 'Enter on "Steps" does not press it').toHaveAttribute(
      "aria-pressed",
      "true"
    );
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: 'Enter on "Steps" does not draw the steps',
      })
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
    await expectOpeningLanded(page);
    await expect
      .poll(() => focusedNodeId(page), { message: `#b-${T.first} does not focus its row` })
      .toBe(step(T.first));
    await planView(page, "steps").focus();
    await page.keyboard.press("Enter");
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: `Enter on "Steps" under #b-${T.first} does not draw the steps`,
      })
      .toEqual(stepped);
    await expect(
      planView(page, "steps"),
      `Enter on "Steps" under #b-${T.first} moves the focus off it`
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
    await expectOpeningLanded(page);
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

    const comment = await createComment(seeded.key, { body: "The plan reads in its order." });
    await gotoIssue(page, planPath(seeded.key, `?comment=${comment.id}`));
    await expect
      .poll(() => focusedNodeId(page), {
        message: "?comment= leaves the focus off the outline's row of the comment",
      })
      .toBe(comment.id);
    await expect(planChart(page), "?comment= draws the chart where the outline is").toHaveCount(0);
    const statement = blockNodeId(specSlug, requirementBlockId(1));
    await gotoIssue(page, planPath(seeded.key, `#b-${requirementBlockId(1)}`));
    await expect
      .poll(() => focusedNodeId(page), {
        message: `#b-${requirementBlockId(1)} leaves the focus off the outline's row of the statement`,
      })
      .toBe(statement);
    await expect(
      planChart(page),
      `#b-${requirementBlockId(1)} draws the chart in the outline's place`
    ).toHaveCount(0);

    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));
    await expectOpeningLanded(page);
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));
    for (const next of [T.second, T.first, T.loose]) await reach("ArrowDown", step(next));
    const first = nodeRow(page, step(T.third)).first();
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
      first,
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
      first,
      "bottom",
      `${T.third}'s card is on screen before Home again`,
      "Home on the focused first card leaves it off the screen at 390 px"
    );
    await backOnScreen(
      () => reach("ArrowUp", step(T.third), "ArrowUp on the first card"),
      first,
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
      .poll(() => onALinkOf(first), { message: `f does not reach a link of ${T.third}'s card` })
      .toBe(true);
    await backOnScreen(
      async () => {
        await reach("Home", step(T.third), "Home from the link");
        await expect(first, `Home from ${T.third}'s link does not focus its card`).toBeFocused();
      },
      first,
      "bottom",
      `${T.third}'s card is on screen before Home from its link`,
      "Home from a link of the focused first card leaves it off the screen at 390 px"
    );
    await page.keyboard.press("f");
    await expect
      .poll(() => onALinkOf(first), {
        message: `f does not reach a link of ${T.third}'s card again`,
      })
      .toBe(true);
    await backOnScreen(
      async () => {
        await page.keyboard.press("Escape");
        await expect(
          first,
          `Escape from ${T.third}'s link does not give its card back`
        ).toBeFocused();
      },
      first,
      "bottom",
      `${T.third}'s card is on screen before Escape`,
      "Escape from a link of the first card leaves the card off the screen at 390 px"
    );
    const link = first.locator("a[href]").first();
    await backOnScreen(
      async () => {
        await page.keyboard.press("f");
        await expect(
          link,
          `f does not reach a link of ${T.third}'s card from off the screen`
        ).toBeFocused();
      },
      first,
      "bottom",
      `${T.third}'s card is on screen before f`,
      "f on the focused first card leaves its link off the screen at 390 px",
      link
    );
  });
});

// SLOW(>=2s): the whole seeded issue, loaded and read under both drawings at two widths.
test("the Plan view's steps are drawn as every row of the outline @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedWholeIssue, async (page, seeded) => {
    const addresses = new RegExp(`dispatch://|${seeded.key} \\S+( block)?$|-md\\b`, "u");
    const specSlug = await primarySlug(seeded.key);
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
          async () =>
            (
              await planChart(page).evaluate((chart) =>
                [chart, ...chart.querySelectorAll("*")]
                  .map((element) => (element.textContent ?? "").replace(/\s+/g, " ").trim())
                  .filter((text) => text !== "")
              )
            ).filter((text) => addresses.test(text)),
          { message: `the chart on ${where} draws an address or a slug` }
        )
        .toEqual([]);

      await planView(page, "steps").click();
      await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
      await expect(
        planBody(page).locator('[data-node-row][data-node-type="plan_task"]'),
        `the steps on ${where} do not draw a row for each task of the plan`
      ).toHaveCount(seeded.planTasks.length);
      expectRowLayouts(await rowLayouts(page, specSlug), where, false, size.width);
      expectRowGroups(await rowGroups(page), where, size.width, addresses);
      if (size === DESKTOP) await expectChartAfterAFailedRead(page, seeded);
    }
  });
});

// SLOW(>=2s): a seeded plan read at two phone widths, with a key pressed between.
// If this test fails because it is brittle, delete it.
test("on a phone the Plan chart is one card for each step @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { bars, charted, step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));
    await expectOpeningLanded(page);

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

    // Each card's estimate words, read once the cards' count and order have settled just above.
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

// SLOW(>=2s): a seeded plan read under both drawings at two widths.
// If this test fails because it is brittle, delete it.
test("the Plan view names a needed task by its words, with no mark of their source @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedPlanMarks, async (page, seeded) => {
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
    const first = blockNodeId(planSlug, "t1");
    const second = blockNodeId(planSlug, "t2");
    const expectPlainNeed = (words: string) => {
      expect(
        ["*", "\\", ":::", "dispatch://"].filter((mark) => words.includes(mark)),
        "a need draws a mark of its source"
      ).toEqual([]);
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
      await expect(serves, `t2 does not name both statements it serves`).toHaveCount(2);
      expect(
        (await serves.allInnerTexts()).filter((words) =>
          ["*", "\\"].some((mark) => words.includes(mark))
        ),
        "a statement chip draws a mark of its source"
      ).toEqual([]);

      await planView(page, "steps").click();
      await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
      const chips = nodeRow(page, second).first().locator("[data-node-chip]");
      await expect(chips.first(), `t2's row draws no chip at ${size.width} px`).toBeVisible();
      const needs = async () =>
        (
          await chips.evaluateAll((all) =>
            all.map((chip) => ({
              label: (chip.querySelector("[data-page-chrome]")?.textContent ?? "").trim(),
              name: (chip.querySelector("[data-chip-name]")?.textContent ?? "").trim(),
            }))
          )
        ).flatMap((chip) => (chip.label === BLOCK_ATTRIBUTE_LABELS.needs ? [chip.name] : []));
      await expect
        .poll(needs, { message: `t2's row does not draw one needs chip at ${size.width} px` })
        .toEqual([expect.stringMatching(/\S/)]);
      expectPlainNeed((await needs())[0] ?? "");
    }
  });
});

// The shell draws one Suspense fallback while a route's code loads (`web/src/app.tsx`), which
// hides the page the reader leaves instead of taking it away. This row holds the Inbox's code
// back, presses the rail's Dispatch link and goes Back before that code arrives, so the shell
// draws the same chart again with the state it held. The chart lands the address's step again
// there, as it does at a load: the browser dropped the focus of the row while the page was
// hidden.
// SLOW(>=2s): it seeds the ordered plan, loads the chart at an address that names a step, and
// makes one trip away and back.
test("the Plan chart drawn again after the shell's fallback lands the address's step", async ({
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
// If this test fails because it is brittle, delete it.
test("a late Plan chart address after a reader act and a live focus loss keeps focus on the body and scrolls nothing @webkit", async ({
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
      (url) => url.pathname === `/api/v1/artifacts/${plan.artifact.id}/blocks`,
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

// A Spec address that names a statement, drawn again after the shell's fallback. The row asserts
// the page was hidden under the fallback and the same statement row survived, so a redraw, not a
// reload, is what lands the focus. The Spec and Verification views land through one hook
// (`issue-page/address-landing.ts`).
// SLOW(>=2s): it seeds the ordered plan, loads Spec at an address that names a statement, and
// makes one trip away and back.
test("the Spec view drawn again after the shell's fallback lands the address's statement", async ({
  browser,
}) => {
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const block = requirementBlockId(1);
    const statement = blockNodeId(await primarySlug(seeded.key), block);
    const address = `${presetPath(seeded.key, "spec")}#b-${block}`;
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
      await gotoIssue(page, address);
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the Spec view's address leaves the focus on no statement of its own",
        })
        .toBe(statement);

      await page
        .getByTestId("icon-rail")
        .getByRole("link", { exact: true, name: "Dispatch" })
        .click();
      await expect
        .poll(() => asked, { message: "the press on Dispatch asked for no Inbox code" })
        .toBeGreaterThan(0);
      await expect(
        page.locator("main [aria-busy='true']"),
        "the shell took the page away rather than hiding it under its fallback"
      ).toHaveCount(1);
      await page.goBack();
      await expect(page).toHaveURL(new RegExp(`${address}$`));
      await expect(
        nodeRow(page, statement),
        "the shell drew another statement's row rather than the one it had"
      ).toHaveCount(1);
      await expect
        .poll(() => focusedNodeId(page), {
          message: "the Spec view drawn again leaves the focus on no statement of its own",
        })
        .toBe(statement);
    } finally {
      inboxCode.resolve();
    }
  });
});
