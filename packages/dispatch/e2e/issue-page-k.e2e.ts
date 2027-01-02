/** @stack real the view orders the plan's blocks and needs the server stored */
import type { Locator, Page } from "@playwright/test";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import {
  DECLARED_WORDS,
  PLAN_WORDS,
  PRESET_NAMES,
  wordsIn,
} from "../web/src/features/issue-page/page-words";
import { blockNodeId } from "../web/src/features/issue-page/statement-rules";
import { TIMELINE_WORDS } from "../web/src/features/issue-page/timeline/timeline-words";
import { getArtifact } from "./api";
import { type PlanOrderSeed, seedPlanOrder } from "./issue-layout-seed";
import { PLAN_ORDER_TASKS, requirementBlockId } from "./issue-layout-seed-text";
import { gotoIssue, issuePage, phase } from "./issue-page";
import { onScreen } from "./issue-page-i";
import { chromeTexts, planBody, planView } from "./issue-page-k";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

test.use({ conversation: "rule" });

const PHONE_K = { height: 664, width: 390 } as const;

function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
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

// SLOW(>=2s): a seeded plan read at two widths under the steps.
// If this test fails because it is brittle, delete it.
test("the Plan filter draws the tasks as ordered steps @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedSizedPlanOrder, async (page, seeded) => {
    const { step } = await planOrderPlaces(seeded);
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

    await planView(page, "steps").click();
    await expect(planView(page, "steps")).toHaveAttribute("aria-pressed", "true");
    const steps = planBody(page).locator("[data-plan-steps] > li");
    const stepIds = () =>
      steps.evaluateAll((rows) => rows.map((row) => row.getAttribute("data-plan-task")));
    await expect
      .poll(stepIds, { message: "the steps are not drawn after the steps they need" })
      .toEqual(order);
    const first = planBody(page).locator(`[data-plan-steps] > li[data-plan-task="${T.first}"]`);
    await expect(
      first.locator("[data-plan-facts]"),
      `${T.first} does not say what it needs`
    ).toContainText(PLAN_WORDS.needs);
    await expect(
      first.locator("[data-plan-need]"),
      `${T.first} does not name the task it needs`
    ).toHaveAttribute("data-plan-need", step(T.second));
    await expect(
      first.locator(`[data-plan-serve] a[href$="#b-${requirementBlockId(1)}"]`),
      `${T.first} does not name the statement it serves`
    ).toHaveCount(1);
    const cycleLine = planBody(page).locator("[data-plan-cycle]");
    await expect(cycleLine, "the steps do not draw the cycle's one line").toHaveCount(1);
    const line = await boxOf(cycleLine, "the cycle's line over the steps");
    expect(
      line.y + line.height,
      "the cycle's line does not stand above the steps"
    ).toBeLessThanOrEqual((await boxOf(steps.first(), "the first step")).y + 1);
    await expectPlainView(page, "the steps");

    await page.setViewportSize(PHONE_K);
    await expect
      .poll(stepIds, { message: "the steps' order is not the same at 390 px" })
      .toEqual(order);
    await planView(page, "chart").click();
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await chartSteps("390 px");
    await assertPageFits(page);
  });
});
