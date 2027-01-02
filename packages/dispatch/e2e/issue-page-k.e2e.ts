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
import { TIMELINE_WORDS } from "../web/src/features/issue-page/timeline/timeline-words";
import { createNamedVersion, getArtifact, getIssue } from "./api";
import { readsBlocks } from "./document-reads";
import {
  type PlanOrderSeed,
  seedPlanOrder,
  seedWholeIssue,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import { PLAN_ORDER_TASKS, requirementBlockId } from "./issue-layout-seed-text";
import { closeDetails, gotoIssue, issuePage, phase, presetToggle } from "./issue-page";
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
import { focusedNodeId, idsOf, onScreen } from "./issue-page-i";
import { chromeTexts, planBody, planView, seedPlanMarks } from "./issue-page-k";
import { pressChord } from "./keyboard";
import { expect, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertPageFits } from "./unclipped";

const PHONE_K = { height: 664, width: 390 } as const;

function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
}

async function primarySlug(key: string): Promise<string> {
  const primary = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(primary, `${key} carries no primary document`).toBeDefined();
  return primary?.slug ?? "";
}

function seedSizedPlanOrder(): Promise<PlanOrderSeed> {
  const T = PLAN_ORDER_TASKS;
  return seedPlanOrder({ sized: [T.first, T.second, T.loose] });
}

async function planOrderPlaces(seeded: PlanOrderSeed) {
  const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
  const step = (blockId: string) => blockNodeId(planSlug, blockId);
  const T = PLAN_ORDER_TASKS;
  return {
    step,
    stepped: [T.third, T.second, T.first, T.knotA, T.knotB, T.loose].map(step),
  };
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

async function expectRowsAfterAFailedRead(page: Page, seeded: WholeIssueSeed): Promise<void> {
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
      planBody(page).locator("[data-plan-switch]"),
      "the Plan view drawn again after a failed read of the plan's blocks draws no row of the blocks held"
    ).toHaveCount(1);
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
    await pressChord(page, "t", "p");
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
    await pressChord(page, "t", "p");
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
      "Enter on Retry once the plan's blocks are read does not draw the timeline"
    ).toHaveAttribute("aria-pressed", "true");
    await expect(line, "the line saying the plan could not be loaded stays").toHaveCount(0);
    await expect(
      planBody(page).locator("[data-timeline-task]").first(),
      "Enter on Retry once the plan's blocks are read does not put the focus on the timeline's first row"
    ).toBeFocused();
  } finally {
    await page.unroute(BLOCKS_READ, refuse);
  }
}

// SLOW(>=2s): a seeded plan read at two widths under the steps.
// If this test fails because it is brittle, delete it.
test("the Plan filter draws the tasks as ordered steps @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { step, stepped } = await planOrderPlaces(seeded);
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
    await expect(
      planBody(page).locator("section[data-timeline]"),
      "the Plan view draws no timeline"
    ).toBeVisible();
    const order = [T.third, T.second, T.first, T.knotA, T.knotB, T.loose];
    const chartRows = planBody(page).locator(
      "section[data-timeline] [data-timeline-task]:not([data-timeline-outputs])"
    );
    const chartRow = (id: string) =>
      planBody(page).locator(`section[data-timeline] [data-timeline-task="${id}"]`);
    const planned = (id: string) => chartRow(id).locator("[data-plan-bar]");
    const chartSteps = async (where: string) => {
      await expect(chartRows, `the chart at ${where} does not draw the six tasks`).toHaveCount(6);
      await expect(planned(T.loose), `${T.loose} draws no planned bar at ${where}`).toHaveCount(1);
      await expect(
        planned(T.third),
        `${T.third}, with no size, draws a planned bar at ${where}`
      ).toHaveCount(0);
      await expect(chartRow(T.third).locator("[data-timeline-hours]")).toHaveText(
        PLAN_WORDS.no_estimate
      );
      await expect(
        planned(T.second),
        `${T.second}, which needs a task with no size, draws a planned bar at ${where}`
      ).toHaveCount(0);
      await expect(chartRow(T.second).locator("[data-timeline-undated]")).toHaveText(
        TIMELINE_WORDS.no_date_estimate(`Task ${T.third} of the redesign is one step of the build.`)
      );
      await expect
        .poll(
          () =>
            chartRows.evaluateAll((all) =>
              all.map((one) => one.getAttribute("data-timeline-task"))
            ),
          { message: `the chart's rows at ${where} do not stand in the steps' order` }
        )
        .toEqual(order);
      await chartRow(order[0] ?? "").focus();
      for (const [index, id] of order.entries()) {
        if (index > 0) await page.keyboard.press("ArrowDown");
        await expect(chartRow(id), `ArrowDown does not reach ${id} at ${where}`).toBeFocused();
        await expect
          .poll(() => onScreen(chartRow(id)), `${id} is off screen at ${where}`)
          .toBe(true);
      }
      for (const id of [...order].reverse().slice(1)) {
        await page.keyboard.press("ArrowUp");
        await expect(chartRow(id), `ArrowUp does not reach ${id} at ${where}`).toBeFocused();
      }
    };
    await chartSteps("1440 px");

    await closeDetails(page);
    const column = page.getByTestId("issue-column");
    const box = await boxOf(planBody(page), "the view's box at 1440 px");
    expect(box.width, "the view's box is not 1300 px wide at 1440 px").toBeCloseTo(1300, 0);
    expect(
      Math.abs(box.y - (await boxOf(column, "the issue's column")).y - 24),
      "the view's box is not 24 px under the view row at 1440 px"
    ).toBeLessThanOrEqual(1);
    await expect(planBody(page), "the view's box does not keep 32 px under the chart").toHaveCSS(
      "margin-bottom",
      "32px"
    );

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
    await expect(planBody(page), "the view's box does not keep 32 px under the steps").toHaveCSS(
      "margin-bottom",
      "32px"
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
      Math.abs(phoneBox.y - (await boxOf(column, "the issue's column")).y - 12),
      "the view's box is not 12 px under the view row at 390 px"
    ).toBeLessThanOrEqual(1);
    expect(
      Math.abs(phoneBox.width - 346),
      "the view's box is not 346 px wide at 390 px"
    ).toBeLessThanOrEqual(1);
    await planView(page, "chart").click();
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await chartSteps("390 px");
    await assertPageFits(page);
  });
});

// SLOW(>=2s): the whole seeded issue, loaded and read under the steps at two widths.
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
      await planView(page, "steps").click();
      await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
      await expect(
        planBody(page).locator('[data-node-row][data-node-type="plan_task"]'),
        `the steps on ${where} do not draw a row for each task of the plan`
      ).toHaveCount(seeded.planTasks.length);
      expectRowLayouts(await rowLayouts(page, specSlug), where, false, size.width);
      expectRowGroups(await rowGroups(page), where, size.width, addresses);
      if (size === DESKTOP) await expectRowsAfterAFailedRead(page, seeded);
    }
  });
});

// SLOW(>=2s): a seeded plan read under the steps at two widths.
// If this test fails because it is brittle, delete it.
test("the Plan view names a needed task by its words, with no mark of their source @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedPlanMarks, async (page, seeded) => {
    const planSlug = (await getArtifact(seeded.planArtifactId)).slug;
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
