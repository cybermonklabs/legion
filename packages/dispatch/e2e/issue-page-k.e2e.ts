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
import { createComment, createNamedVersion, getArtifact, getIssue } from "./api";
import {
  type PlanOrderSeed,
  seedPlanOrder,
  seedWholeIssue,
  type WholeIssueSeed,
} from "./issue-layout-seed";
import { PLAN_ORDER_TASKS, requirementBlockId } from "./issue-layout-seed-text";
import {
  gotoIssue,
  issueColumnWidth,
  issuePage,
  phase,
  presetToggle,
  viewportClientWidth,
} from "./issue-page";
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
import { focusedNodeId, focusInside, idsOf, onScreen } from "./issue-page-i";
import {
  chromeTexts,
  planBody,
  planChart,
  planChartRows,
  planView,
  seedPlanMarks,
} from "./issue-page-k";
import { expandedState, settledValue } from "./settled";
import { expect, test } from "./test";
import { assertPageFits } from "./unclipped";

/**
 * The Plan view's rows of the new issue page, read on the real stack. Each row turns the new
 * page on for its reader with `phase`, seeds the plan it reads (`seedPlanOrder` and
 * `seedWholeIssue` of `e2e/issue-layout-seed.ts`, or `seedPlanMarks` of `e2e/issue-page-k.ts`),
 * opens the page with `gotoIssue`, and reads it through `e2e/issue-page.ts`,
 * `e2e/issue-page-g.ts`, `e2e/issue-page-i.ts` and `e2e/issue-page-k.ts`.
 *
 * The rows are the five of the check c-rows, under the titles it names and with its messages,
 * and with readings of their own beyond it. Each reads at 1440 by 900 px, where `phase` opens
 * the page, and at 390 by 664 px (`PHONE_K`, the iPhone 13's own viewport, where
 * `e2e/issue-page-g.ts`'s `PHONE` is 390 by 844); row (4) reads the phone alone. Each row's
 * first reading is an assertion of its own on the view, so on a build whose slot draws nothing
 * it fails there and not on its deadline.
 *
 * Rows (1), (2) and (4) read `seedPlanOrder`, whose second write deletes the gone task by its
 * block id; row (5) reads the tree's names (a block chip named by the words of its `text_tree`,
 * and a number label kept with its sentence) as the outline's chip draws them; and row (2)
 * reads at 390 px that a row the keys move to stands clear of what stays at the top of the
 * screen, whose height the page publishes for the rows to be placed below
 * (`--issue-identity-height`).
 */

/** The phone every row reads: 390 px wide, and as tall as the iPhone 13's viewport. */
const PHONE_K = { height: 664, width: 390 } as const;

/** A phone's width on a screen 300 px tall, which the chart's one-line rows and In short above
 *  them run past at either end, so a row the page is scrolled away from stands off the screen.
 *  With a mouse a row is 32 px (dispatch://INFRA-6968's design part 5.5): the five rows and the
 *  120 px under the chart are 280 px, which a screen 360 px tall held whole under the 51 px view
 *  row, the first row with them. */
const PHONE_SHORT = { height: 300, width: 390 } as const;

/** The page's colour tokens as the browser computes them. */
const COLOURS = {
  /** `page-step`: the focused row's rule and the lines of what it needs. */
  step: "rgb(180, 83, 9)",
} as const;

/** The view's own address, and the address beside it. */
function planPath(key: string, rest = ""): string {
  return `${presetPath(key, "plan")}${rest}`;
}

/** The slug of the issue's own spec, which is how its blocks are addressed. */
async function primarySlug(key: string): Promise<string> {
  const primary = ((await getIssue(key)).artifacts ?? []).find((artifact) => artifact.primary);
  expect(primary, `${key} carries no primary document`).toBeDefined();
  return primary?.slug ?? "";
}

/** `seedPlanOrder`'s places by node id: its four steps, the chart's rows (the cycle as
 *  `"cycle"`) and the steps' rows, each in the order the page draws them. Each task stands after
 *  every task in its needs, which is not the order the plan is written in: the document holds
 *  `T.first`, `T.second`, `T.third`, and the first needs the second and the second the third.
 *  The two that need each other stand where the order puts them; the task whose need names no
 *  task the plan holds waits on nothing. */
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

/** The chart's rows in order, each step's by its node id and each cycle's as `"cycle"`. */
async function chartOrder(page: Page): Promise<string[]> {
  return (await planChartRows(page)).map((row) => (row.kind === "cycle" ? "cycle" : row.id));
}

/** `locator`'s box, failing the row where it draws none. */
async function boxOf(
  locator: Locator,
  what: string
): Promise<{ height: number; width: number; x: number; y: number }> {
  const box = await locator.boundingBox();
  expect(box, `${what} draws no box`).not.toBeNull();
  return box ?? { height: 0, width: 0, x: 0, y: 0 };
}

/** The words the view never draws, since the model holds none of them: states, their legend,
 *  the longest path and points. */
const MADE_UP_WORDS = [
  "Not started",
  "In progress",
  "Done",
  "Blocked",
  "Longest path",
  "points",
] as const;

/** What the box draws: none of the made-up words, and every word the page draws of its own in
 *  its one list. */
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

/** Every read of a document's blocks, which the tree's tasks and statements are built from
 *  (`useIssueTree.ts`). */
const BLOCKS_READ = "**/api/v1/artifacts/*/blocks";

/** Before the reads it needs answer: opened with every document's blocks read held, `path`
 *  draws no line saying the issue has no task and no switch, since a task is a block of the
 *  plan document and the plan holds none until that read answers (`slots/view-plan.tsx`, which
 *  draws the view's tasks, its switch and its empty line once the plan's and the spec's blocks
 *  reads have answered); let go, it draws the chart. */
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
    // An absence window: a blocks read is out, so the page that sent it has drawn, and a view
    // that drew before its reads answer would draw its empty line within a frame; 250 ms is
    // many frames.
    await page.waitForTimeout(250);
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

/** What the view waits for (`slots/view-plan.tsx`): the blocks held, not the last read's
 *  success. With the chart drawn, a version of the plan document refreshes that document's reads
 *  (`api/event-refresh.ts`), and every blocks read then fails: the plan's is asked three times,
 *  the page's two retries 500 ms apart included (`api/query-client.ts`'s `queryRetry`), and then
 *  holds its blocks as a read that failed. A move to Spec and back to Plan draws the view again,
 *  which draws the chart from the blocks held. The version is given again until its event
 *  reaches the page, since an event published before the page's feed has started reaches no
 *  page. */
async function expectChartAfterAFailedRead(page: Page, seeded: WholeIssueSeed): Promise<void> {
  let failed = 0;
  const fail = async (route: Route) => {
    if (route.request().url().includes(seeded.planArtifactId)) failed += 1;
    await route.fulfill({ status: 500 });
  };
  await page.route(BLOCKS_READ, fail);
  try {
    await expect(async () => {
      const before = failed;
      await createNamedVersion(seeded.planArtifactId, "The plan as it stands");
      await expect.poll(() => failed - before, { timeout: 5_000 }).toBeGreaterThanOrEqual(3);
    }, "a version of the plan document sends no read of its blocks again").toPass({
      timeout: 30_000,
    });
    await expect
      .poll(
        async () => {
          const at = failed;
          // An absence window longer than the wait between two retries: no read of the plan's
          // blocks is sent in it, so the last one has failed and none is still to come.
          await page.waitForTimeout(750);
          return failed - at;
        },
        { message: "the read of the plan's blocks is still being asked again" }
      )
      .toBe(0);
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

/** A first read that fails (`slots/view-plan.tsx`): with every read of the plan document's
 *  blocks refused, the page's two retries included, the page still opens on the question that
 *  waits on the reader, the spec's open question. `t p` from the conversation then opens Plan,
 *  which says in the page's words that it could not load the plan, with a Retry that holds the
 *  focus, and draws no bar and no switch. `t p` pressed from a control that holds the focus, the
 *  Spec control of the view row, puts the focus on that Retry too: the chord focuses the view's
 *  tree, and the stage the view is drawn in hands the focus on to the Retry
 *  (`web/src/features/issue-page/slots/stage.tsx`). With the read let through, Enter on that Retry
 *  asks it again, and the view draws the chart with the focus on its first row. */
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
    // The page places its first focus once, when the reads its first rows come from have
    // answered: on the question that waits on the reader, whatever reads failed (`IssueTree.tsx`).
    // The focus is moved to the page only after that, or the first focus could land after the
    // move and keep the focus off the page.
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
    // The Spec control pressed from the keyboard, which leaves the focus on it: a pointer's press
    // of a view's control leaves the focus where it was (`IssuePresets.tsx`).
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
    // The chord shows the tree it focused from its own top (`useIssueKeymap.ts`'s `showPart`),
    // and the Retry stands over the tree, so the stage, which focuses the Retry, brings it on
    // screen in the frame after (`slots/stage.tsx`'s `focusOn`).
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

// c-rows (1): the Plan view opens on the chart, and one control switches to the ordered steps.
// The order and each step's place are the page's own, worked out from the `needs` the plan
// document holds (`web/src/features/issue-page/plan-filter/plan-order.ts`), because no read
// gives them. Not read here, since no read gives them either: each task's position and size - so
// no row draws a bar, and its cell says why: "No estimate", or "after" and the places of the
// steps it waits on (dispatch://INFRA-6968's design part 5.5) - a parent's Plan view drawing its
// children's tasks, and a step's state. Read here too: each task is drawn once, after every task
// it needs, each one line, 32 px with a mouse, with its 120 px cell at its right end; a press
// opens a row in place with what it needs and the statements it serves; the lines of what a
// step needs for the focused row alone; the box's width, the treeitem's name and the switch's
// group; the widths 1440, 1241, 1240, 1000, 761, 760 and 390 px, none of which scrolls sideways;
// and the words filter, which keeps the whole plan's places. The plan is `seedPlanOrder`
// (e2e/issue-layout-seed.ts), whose second write deletes the gone task by its block id, which
// leaves the loose task's need pointing at no task the plan holds.
// SLOW(>=2s): a seeded plan read at seven widths, under both drawings and at a second address.
test("the Plan filter draws the tasks as ordered steps @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedPlanOrder, async (page, seeded) => {
    const { bars, charted, step, stepped } = await planOrderPlaces(seeded);
    const specSlug = await primarySlug(seeded.key);
    const T = PLAN_ORDER_TASKS;

    await gotoIssue(page, planPath(seeded.key));

    // The view opens on the chart, and its one control says so.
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
    const chart = await settledValue("Plan's chart", () => planChartRows(page));
    // A cycle's row carries the node id of the task it stands for, so a step is read on a
    // step's row alone.
    const bar = (id: string) => chart.find((row) => row.kind === "bar" && row.id === id);

    // One row per step, each drawn once, its places in the order the rows stand, and its cell
    // naming the places of the steps it waits on, or "No estimate" where it waits on none.
    const ids = chart.filter((row) => row.kind === "bar").map((row) => row.id);
    expect(ids.length - new Set(ids).size, "a step is drawn more than once").toBe(0);
    const places = chart.map((row) => row.place);
    expect(
      places.filter((place, at) => at > 0 && place <= (places[at - 1] ?? 0)),
      `the rows' places do not grow in the order they stand: ${places}`
    ).toEqual([]);
    const placeOf = (task: string) => bar(step(task))?.place ?? -1;
    expect(
      bars.map((id) => bar(id)?.track.words),
      "a step's cell does not say why it draws no bar"
    ).toEqual([
      PLAN_WORDS.no_estimate,
      `${PLAN_WORDS.after} ${placeOf(T.third)}`,
      `${PLAN_WORDS.after} ${placeOf(T.second)}`,
      PLAN_WORDS.no_estimate,
    ]);
    // Each row one line, 32 px with a mouse and 44 px by touch (dispatch://INFRA-6968's design
    // parts 4 and 5.5: a row of the chart is a line of a list that is its own target), its cell
    // 120 px wide at its right end inside the row's 8 px.
    const rowHeight = test.info().project.use.hasTouch === true ? 44 : 32;
    for (const row of chart) {
      expect(
        Math.abs(row.height - rowHeight),
        `the row of ${row.id} is ${row.height} px tall, not one line of ${rowHeight} px`
      ).toBeLessThanOrEqual(1);
      expect(
        [Math.round(row.track.width), Math.round(row.track.gap)],
        `the cell of ${row.id} is not 120 px wide at the row's right end`
      ).toEqual([120, 8]);
    }
    await expect(
      issuePage(page).getByRole("treeitem", {
        name: new RegExp(`Task ${T.third}.*${PLAN_WORDS.no_estimate}`),
      }),
      `the row of ${T.third} is not named by its first line, then "No estimate"`
    ).toHaveCount(1);

    // A press opens a step in place: what it needs and the statements it serves, each statement
    // a link to it; the step that serves two statements names both. A closed row draws neither.
    expect(bar(step(T.first))?.needs, `${T.first} draws its needs closed`).toEqual([]);
    /** Opens `task`'s row by a press, and answers what it then draws. */
    const opened = async (task: string) => {
      const row = nodeRow(page, step(task)).first();
      if ((await expandedState(`${task}'s row`, row)) === "shut") {
        await row.locator("[data-plan-label]").click();
      }
      await expect(row, `a press does not open ${task}'s row`).toHaveAttribute(
        "aria-expanded",
        "true"
      );
      return row;
    };
    const facts = async (task: string) =>
      (await opened(task))
        .locator("[data-plan-facts]")
        .evaluate((line) =>
          [...line.children].map((part) => (part.textContent ?? "").replace(/\s+/g, " ").trim())
        );
    const firstFacts = await facts(T.first);
    expect(firstFacts.slice(0, 3), `${T.first} does not name ${T.second} after "needs"`).toEqual([
      PLAN_WORDS.no_estimate,
      `· ${PLAN_WORDS.needs}`,
      expect.stringMatching(new RegExp(`^Task ${T.second}\\b`)),
    ]);
    expect(
      (await planChartRows(page)).find((row) => row.id === step(T.first))?.needs,
      `${T.first} does not name the step it needs`
    ).toEqual([step(T.second)]);
    expect(
      (await facts(T.loose)).filter((part) => part === `· ${PLAN_WORDS.needs}`),
      `${T.loose} names a task after "needs"`
    ).toEqual([]);
    // A statement's name comes with the batched names read, as the words of the treeitem's name
    // read above do, and an opened row draws no statement that has no name yet: so the
    // statements are read again until they hold.
    const servesOf = async (task: string) => {
      await opened(task);
      return (await planChartRows(page)).find((row) => row.kind === "bar" && row.id === step(task))
        ?.serves;
    };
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
    const statementLink = (await opened(T.first)).locator(
      `[data-plan-serve] a[href$="#b-${requirementBlockId(1)}"]`
    );
    await expect(statementLink, `${T.first} does not link the statement it serves`).toHaveCount(1);
    // A press on the link opens the statement in Spec, and the page goes back to the chart.
    await statementLink.click();
    await expect(
      page,
      `a press on ${T.first}'s statement link does not open the statement`
    ).toHaveURL(new RegExp(`${presetPath(seeded.key, "spec")}#b-${requirementBlockId(1)}$`));
    await page.goBack();
    await expect(planView(page, "chart")).toHaveAttribute("aria-pressed", "true");
    await expect.poll(() => chartOrder(page)).toEqual(charted);

    // The lines of what a step needs are drawn for the focused row alone: none with no row
    // focused, and one from the step it needs to the focused step.
    await focusThePage(page);
    const lines = planChart(page).locator("svg[data-plan-links] path[data-plan-link]");
    await expect(lines, "the chart draws a need's line with no row focused").toHaveCount(0);
    await nodeRow(page, step(T.first)).first().focus();
    await expect(
      lines,
      `the focused ${T.first} does not draw one line from the step it needs`
    ).toHaveCount(1);
    await expect(lines.first()).toHaveAttribute(
      "data-plan-link",
      `${step(T.second)} ${step(T.first)}`
    );
    await focusThePage(page);

    // The two tasks that need each other are one line that lists both, each a link to its own
    // node, and neither is a step's row: no order can put either after every task it needs.
    const cycle = planChart(page).locator("[data-plan-cycle]");
    await expect(cycle, "the cycle is not drawn as one line").toHaveCount(1);
    await expect(cycle).toContainText(PLAN_WORDS.cycle);
    for (const knot of [T.knotA, T.knotB]) {
      await expect(cycle, `the cycle's line does not list ${knot}`).toContainText(`Task ${knot}`);
      await expect(
        cycle.locator(`a[href$="#b-${knot}"]`),
        `the cycle's line does not link ${knot} to its own node`
      ).toHaveCount(1);
      expect(
        bar(step(knot)),
        `${knot} is drawn as a step's row as well as in the cycle`
      ).toBeUndefined();
    }

    // The chart has no axis or separate Serves column. A step exposes its statements on opening.
    await expect(planChart(page).locator("[data-plan-head]")).toHaveCount(0);
    await expect(planChart(page).locator("[data-plan-axis]")).toHaveCount(0);
    await expect(planChart(page).locator("[data-plan-serve]")).toHaveCount(0);

    const column = page.getByTestId("issue-column");
    const box = await boxOf(planBody(page), "the view's box at 1440 px");
    const viewport = await viewportClientWidth(page);
    const width = issueColumnWidth(viewport, { pane: 260 });
    expect(box.width, "the Plan view does not fill the content column").toBeCloseTo(width, 0);
    await expect(planBody(page), "the Plan view's top margin").toHaveCSS("margin-top", "12px");
    await expect(planBody(page), "the view's box does not keep 120 px under the chart").toHaveCSS(
      "margin-bottom",
      "120px"
    );
    await expectPlainView(page, "the chart");

    // The chart at every width, a phone's included: no sideways scroll, each row one line, its
    // cell 120 px wide at its right end (design part 5.5).
    for (const width of [1241, 1240, 1000, 761, 760]) {
      await page.setViewportSize({ height: 900, width });
      await expect
        .poll(async () => (await planChartRows(page)).map((row) => Math.round(row.height)), {
          message: `at ${width} px a row of the chart is not one line of ${rowHeight} px`,
        })
        .toEqual(charted.map(() => rowHeight));
      await assertPageFits(page);
      expect(
        (await planChartRows(page)).map((row) => Math.round(row.track.width)),
        `at ${width} px a row's cell is not 120 px wide`
      ).toEqual(charted.map(() => 120));
    }
    await page.setViewportSize(DESKTOP);

    // The control switches to the ordered steps, which are the outline's own rows in the same
    // order, with the cycle's tasks as rows where the order puts the cycle.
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

    // The same order on a phone, in both views, where the page fits in one direction, in a box
    // as wide as its column.
    await page.setViewportSize(PHONE_K);
    await expectIssuePageDrawn(page);
    await expect
      .poll(async () => idsOf(await drawnRows(page)), {
        message: "the steps' order is not the same at 390 px",
      })
      .toEqual(stepped);
    const phoneBox = await boxOf(planBody(page), "the view's box at 390 px");
    const phoneColumn = await column.evaluate((element) => {
      const style = getComputedStyle(element);
      return (
        element.clientWidth -
        Number.parseFloat(style.paddingLeft) -
        Number.parseFloat(style.paddingRight)
      );
    });
    expect(
      Math.abs(phoneBox.width - (phoneColumn - 20)),
      `the view's box is ${phoneBox.width} px wide, not ${phoneColumn - 20} px at 390 px`
    ).toBeLessThanOrEqual(1);
    await assertPageFits(page);
    await planView(page, "chart").click();
    await expect
      .poll(() => chartOrder(page), { message: "the chart's order is not the same at 390 px" })
      .toEqual(charted);
    expect(
      (await planChartRows(page)).filter((row) => row.kind === "bar").map((row) => row.track.words),
      "a step's cell does not say why it draws no bar at 390 px"
    ).toEqual(bars.map((id) => bar(id)?.track.words));
    await assertPageFits(page);

    // The words filter chooses which places are drawn, and every place is the whole plan's:
    // `T.first` alone, at its place on the whole plan, after the step it needs.
    await page.setViewportSize(DESKTOP);
    await gotoIssue(page, planPath(seeded.key, "?q=Task%20t1"));
    await expect
      .poll(
        async () =>
          (await planChartRows(page)).map((row) => ({
            id: row.id,
            place: row.place,
            track: row.track.words,
          })),
        { message: `?q=Task t1 does not draw ${T.first} alone, where the whole plan puts it` }
      )
      .toEqual([
        {
          id: step(T.first),
          place: placeOf(T.first),
          track: `${PLAN_WORDS.after} ${placeOf(T.second)}`,
        },
      ]);
  });
});

// c-rows (2): the chart is one tab stop of the page, and the outline's own keys move through its
// steps in their order, passing over a cycle's row. Beyond the check: an address naming a task of
// a cycle puts the focus on the cycle's row, one naming a node the view draws no row for lands on
// it in the outline, Escape gives a row back from its link, and a press of the switch under an
// address leaves the focus on the button pressed.
// The plan is `seedPlanOrder`, as row (1) reads it. At 390 px, after End and after Home, the
// focused row stands on screen, clear of what stays at the top, whose height the page publishes
// (`--issue-identity-height`).
// SLOW(>=2s): a seeded plan walked by the keyboard at two widths and at five addresses.
test("the Plan view's chart is reached in order with the keyboard @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedPlanOrder, async (page, seeded) => {
    const { charted, step, stepped } = await planOrderPlaces(seeded);
    const specSlug = await primarySlug(seeded.key);
    const T = PLAN_ORDER_TASKS;
    const reach = async (key: string, id: string, by = "the arrow") => {
      await page.keyboard.press(key);
      await expect
        .poll(() => focusedNodeId(page), { message: `${by} did not reach ${id}` })
        .toBe(id);
    };

    // `t p` turns Plan on from the conversation, and puts the focus on the first step's row. The
    // page's opening puts the focus on a row first, and the focus leaves for the page after it.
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
    // The row places itself once it holds the focus (`useRowOnScreen`), so it is read until it
    // stands on screen.
    await expect
      .poll(() => onScreen(nodeRow(page, step(T.third)).first()), {
        message: `t p leaves ${T.third}'s row off screen`,
      })
      .toBe(true);

    // The arrows reach the bars in order, past the cycle's row, and so do the outline's keys.
    for (const next of [T.second, T.first, T.loose]) await reach("ArrowDown", step(next));
    await reach("k", step(T.first), "k");
    await reach("Home", step(T.third), "Home");
    await reach("j", step(T.second), "j");
    await reach("End", step(T.loose), "End");
    await reach("k", step(T.first), "k");

    // The focused row's mark is a rule, not its colour alone, and the lines of what it needs are
    // drawn for it alone, 2 px wide in the step's colour (dispatch://INFRA-6968's design part
    // 5.5): the line from the step it needs, and none of another row's needs. The row's shadow
    // is read by the layers it draws: Tailwind writes its empty ring layers, transparent, before
    // the row's own.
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
      `the line from ${T.second} to the focused ${T.first} is not 2 px wide`
    ).toHaveCSS("stroke-width", "2px");
    await expect(
      curve(T.second, T.first),
      `the line from ${T.second} to the focused ${T.first} is not the step's colour`
    ).toHaveCSS("stroke", COLOURS.step);
    await expect(
      curve(T.third, T.second),
      `the line of ${T.second}'s need is drawn while ${T.first} holds the focus`
    ).toHaveCount(0);

    // The right arrow opens the row in place, `f` reaches its statement link, Escape gives the
    // row back, and one Tab from the row leaves the chart, which is one tab stop.
    await page.keyboard.press("ArrowRight");
    await expect(
      nodeRow(page, step(T.first)).first(),
      `the right arrow does not open ${T.first}'s row`
    ).toHaveAttribute("aria-expanded", "true");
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

    // Enter on a step goes to its task in the conversation.
    await nodeRow(page, step(T.loose)).first().focus();
    await page.keyboard.press("Enter");
    await expect(page, `Enter on ${T.loose} does not go to it in the conversation`).toHaveURL(
      new RegExp(`/issues/${seeded.key}/conversation#b-${T.loose}$`)
    );

    // Back on /plan, Tab goes from "Chart" to "Steps", then into the chart at its first step;
    // Enter and Space press the two buttons.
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

    // Under an address that names a step, a press of the switch is the reader taking over: the
    // focus stays on the button pressed.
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

    // An address naming a task of a cycle puts the focus on the cycle's row, which stands for
    // that task, and the arrow goes on to the step after it.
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

    // An address naming a node the view draws no row for - a comment, a statement - draws the
    // outline in the view's place, which lands on that node's row. The view tells the stage so
    // once every read has answered, so each reading waits for the focus on that row before it
    // reads that no chart is drawn. Each address is a page load of its own: the comment's comes
    // after a fragment and the statement's after the comment's search, so neither changes the
    // fragment alone on the page that is already open.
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

    // On a phone the down arrow moves from row to row in the same order.
    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));
    await expectOpeningLanded(page);
    await expect.poll(() => chartOrder(page)).toEqual(charted);
    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));
    for (const next of [T.second, T.first, T.loose]) await reach("ArrowDown", step(next));
    // After End and after Home the focused row stands on screen, clear of the view row that
    // stays at the top (`onScreen`): the rows' own hook places it below the height the page
    // publishes for that band (`useRowOnScreen`, `bringOnScreen`, `--issue-identity-height`).
    // Each key is pressed with the page put at its far end from the row the key goes to, so that
    // row is off the screen until its placing puts it on. The chart draws one line a step
    // (design part 5.5), so the page is read on a screen 300 px tall (`PHONE_SHORT`), which the
    // plan's rows and In short above them run past at either end. A smaller window moves no row
    // the focus is on (a row places itself as it takes the focus or grows), so the focused card is
    // put back on that screen by a move key before the first reading.
    await page.setViewportSize(PHONE_SHORT);
    await reach("ArrowUp", step(T.first));
    await reach("ArrowDown", step(T.loose));
    const first = nodeRow(page, step(T.third)).first();
    const last = nodeRow(page, step(T.loose)).first();
    /** The card that holds the focus, itself or a link inside it. */
    const focusedCard = planChart(page).locator("[data-node-row]:focus-within");
    /** Puts the page at its `end`, from where `card` stands off the screen (`before` fails the
     *  row where it does not), runs `press`, which presses a key and reads where it left the
     *  focus, and reads until `shown` - the card, or the link the key focused - stands on screen
     *  (`after` fails the row where it never does). */
    const backOnScreen = async (
      press: () => Promise<void>,
      card: Locator,
      end: "top" | "bottom",
      before: string,
      after: string,
      shown: Locator = card
    ): Promise<void> => {
      // The key before this one moved the focus, and the card it focused places itself on screen
      // after the focus lands (`useRowOnScreen`: in its layout effect, and in its resize
      // observer's first callback a frame later). The page is scrolled once that placing has
      // settled - the card on screen and the scroll position still over two consecutive animation
      // frames - or the placing undoes the scroll. A resize observer reports in the rendering
      // step after the call that observes, which runs after the first of the two frame callbacks,
      // so a scroll it makes there is read by the second.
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
    /** Whether the focus is on a link inside `card`, and not on the card itself. */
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
    // A move key that lands on the card already holding the focus brings it back on screen, as
    // the outline's own move keys do (`useTreeKeymap.ts`'s `moveToRow`): End on the last card and
    // Home on the first, each after the reader scrolled that card off the screen, move no focus,
    // so the card's own placing never runs unless the key brings the card back itself. Under
    // "Steps" the outline's rows come back, and the chart's cards must too.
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
    // The arrows at the ends of the chart are move keys too: the outline's down arrow on its last
    // row and its up arrow on its first land on the row they are on and bring it back on screen.
    // The chart's must do the same with a card the reader scrolled off the screen.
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
    // A move key pressed from a link of the row works on the row: Home from the first row's
    // statement link, which the right arrow draws as it opens the row, focuses that row and
    // brings it back on screen, as it does under "Steps".
    await reach("Home", step(T.third), "Home");
    await page.keyboard.press("ArrowRight");
    await expect(first, `the right arrow does not open ${T.third}'s row`).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await page.keyboard.press("f");
    await expect
      .poll(() => onALinkOf(first), { message: `f does not reach a link of ${T.third}'s row` })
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
    // Escape from the link gives the card back, and the card it gives back stands on screen, as
    // the outline's row does under "Steps".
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
    // f is a move key as well: from a card the reader scrolled off the screen it puts the focus
    // on the card's first link and brings that link on screen, as the outline's f does.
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

// c-rows (3), read on Plan: the steps are the outline's own rows, so the outline's readers of
// every row (`e2e/issue-page-g.ts`) hold on them, and the chart names each tie by words and never
// by an address or a slug. Beyond the check: at 1440 px, with the blocks reads held, the view
// draws no line saying the issue has no task and no switch, and draws the chart once they are let
// go (`expectNothingBeforeTheBlocks`); a first read of the plan's blocks that fails draws the
// page's line for it with a Retry, which `t p` leaves the focus on, from the page itself and from
// the Spec control the reader pressed, and no bar and no switch, and Enter on the Retry draws the
// chart with the focus on its first row once the read is let through
// (`expectRetryAfterAFailedFirstRead`); and a read of the plan's blocks that fails once the chart
// is drawn leaves the chart drawn on a return to Plan (`expectChartAfterAFailedRead`).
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
        `${where} does not draw a row for each task of the plan`
      ).toHaveCount(seeded.planTasks.length);
      // A step's needs are drawn in its row opened in place (dispatch://INFRA-6968's design part
      // 5.5), so a row whose cell says it waits on another step is opened by a press. The chart's
      // words are the batched names read's, which is sent once every other read of the tree has
      // answered (`useIssueTree.ts`): until it lands a row reads its kind's word and draws no
      // need, since a need holds no name until then. So the texts are read once a need is drawn
      // (the seed's later tasks need the earlier ones), and read again until they hold.
      await planChart(page)
        .locator("[data-plan-bar-row]")
        .filter({ has: page.locator("[data-plan-track]", { hasText: PLAN_WORDS.after }) })
        .first()
        .locator("[data-plan-label]")
        .click();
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

// c-rows (4), as dispatch://INFRA-6968's design part 5.5 draws the chart at every width, a
// phone's included: at 390 px by touch the chart is one line for each step, in the same order,
// each 44 px tall with its 120 px cell at its right end, no line of a need drawn with no row
// focused, and the page does not scroll sideways from 320 px. The arrow moves from row to row,
// the focused row marked by its rule of the step's colour.
// The plan is `seedPlanOrder`, as row (1) reads it.
// SLOW(>=2s): a seeded plan read at two phone widths, with a key pressed between.
test("on a phone the Plan chart is one line for each step @phone @phone-only", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedPlanOrder, async (page, seeded) => {
    const { bars, charted, step } = await planOrderPlaces(seeded);
    const T = PLAN_ORDER_TASKS;
    await page.setViewportSize(PHONE_K);
    await gotoIssue(page, planPath(seeded.key));
    await expectOpeningLanded(page);

    await expect(
      planChart(page).locator("[data-plan-bar-row]"),
      "the chart does not draw one line for each of its four steps"
    ).toHaveCount(bars.length);
    await expect
      .poll(() => chartOrder(page), {
        message: "the lines are not t3, t2, t1 and t6, with the cycle's line between t1 and t6",
      })
      .toEqual(charted);
    await focusThePage(page);
    await expect(
      planChart(page).locator("svg[data-plan-links] path:visible"),
      "the chart draws a need's line at 390 px with no row focused"
    ).toHaveCount(0);

    // A line of a list that is its own target is 44 px by touch and 32 px with a mouse
    // (design part 4), and its cell 120 px wide at its right end.
    const touch = await page.evaluate(() => window.matchMedia("(any-pointer: coarse)").matches);
    const tall = touch ? 44 : 32;
    for (const row of await settledValue("Plan's chart at 390 px", () => planChartRows(page))) {
      expect(
        Math.abs(row.height - tall),
        `the row of ${row.id} is ${row.height} px tall at 390 px, not one line of ${tall} px`
      ).toBeLessThanOrEqual(1);
      expect(
        Math.round(row.track.width),
        `the cell of ${row.id} is not 120 px wide at 390 px`
      ).toBe(120);
    }
    await assertPageFits(page);

    // The focused row is marked by its rule of the step's colour, and the arrow moves on.
    await nodeRow(page, step(T.third)).first().focus();
    await expect.poll(() => focusedNodeId(page)).toBe(step(T.third));
    await page.keyboard.press("ArrowDown");
    await expect
      .poll(() => focusedNodeId(page), { message: `the arrow did not reach ${step(T.second)}` })
      .toBe(step(T.second));
    await expect
      .poll(
        () =>
          nodeRow(page, step(T.second))
            .first()
            .evaluate((row) => getComputedStyle(row).boxShadow),
        { message: `${T.second}'s focused row draws no rule of the step's colour` }
      )
      .toContain(COLOURS.step);
    await assertPageFits(page);

    await page.setViewportSize({ height: PHONE_K.height, width: 320 });
    await assertPageFits(page);
  });
});

// c-rows (5): a need is named by the needed task's words, as a reader reads them, with none of
// the marks its markdown is written in, in the chart and in the steps. Beyond the check: the
// chart's first reading is that each step's row names its step by its words past the number they
// start with, and a statement chip draws no `*` or `\` either.
// The names are the tree's: a task's first line is the first line of its first block's words,
// its number label kept with its sentence, so each chart row reads past `1.` and `2.`; a task's
// `needs` chip is named by that line of the needed task's `text_tree`, so a need holds none of
// its markdown. The outline's chip draws `chipWords(chip.name)` with no markdown pass
// (`NodeRow.tsx`'s `Chip`), so the steps' needs chip draws the same words.
// SLOW(>=2s): a seeded plan read under both drawings at two widths.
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
      // A step's needs and the statements it serves are drawn in its row opened in place
      // (dispatch://INFRA-6968's design part 5.5), which a press on the second task's row opens.
      // The chart's words of a task are the batched names read's, which lands after the blocks
      // are read (`useIssueTree.ts`): until it does, a need holds no words and a row its kind's
      // word. So the chart is read once the second task's need holds words.
      await nodeRow(page, second).first().locator("[data-plan-label]").click();
      const need = nodeRow(page, second).first().locator("[data-plan-need]");
      await expect(need.first(), `t2's need draws no words at ${size.width} px`).toHaveText(/\S/);
      // Each step's row names its step by its words, and not by the number they start with
      // alone: the first task's words start `**1\. Stand the harness up.**`, the second's
      // `**2\. Read the needs back.**` (`seedPlanMarks`).
      for (const [id, words] of [
        [first, "Stand"],
        [second, "Read"],
      ] as const) {
        await expect(
          nodeRow(page, id).first().locator("[data-plan-words]"),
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
      // The outline's chip draws its name once its own markdown reading answers
      // (`NodeRow.tsx`'s `Chip`), so the needs chip is read until it is drawn with a name.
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
