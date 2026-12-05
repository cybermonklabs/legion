/** The Evals tab's inventory rows (dispatch://INFRA-2918/artifact/plan-md, "Inventory tests"):
 *  each names every member of a class the tab must hold, so a member the tab leaves out fails its
 *  row rather than passing unseen. Each runs over `e2e/evals-seed.ts`'s project with every source
 *  live, and reads the tab by the locators its components draw (`web/src/features/evals/`).
 *  Each is tagged `@evals`, which the browser suite's Job selects them by
 *  (`bun run e2e -- --grep @evals`).
 *
 *  @stack real the Evals tab draws every number from the live hub's evals views over seeded
 *  delivery rows, and each inventory reads what the server's views answer for them */

// acme/widgets-shaped placeholders throughout (AGENTS.md: "This repository is public").
import {
  chartFigure,
  EVERY_SOURCE,
  expectEveryRelation,
  expectLegionWork,
  groupLinks,
  headersCutEachSort,
  openGroupLink,
  openTab,
  pinnedOverShare,
  RELATIONS_EVAL,
  seedEverySource,
  seedRelations,
  showChart,
  showGroupLinks,
  showP0Link,
  TAB_QUERY,
} from "./evals-seed";
import { graphValues, openMergeTimeline, paintedSection, tableValues } from "./evals-tab";
import { listTrigger, openFilterPanel } from "./filters";
import { expect, type Locator, test } from "./test";

/** A brush window inside the tab's window, which the timeline's address carries as the Delivery
 *  page's did. */
const BRUSH_QUERY = "ws=2026-09-05T00%3A00%3A00Z&we=2026-09-20T00%3A00%3A00Z";

/** Which of `items` the page shows none of, read until it shows every one or the poll's time
 *  ends, so the failure names each item missing rather than the first. */
async function expectEveryItem(items: readonly (readonly [string, Locator])[]): Promise<void> {
  await expect
    .poll(async () => {
      const counts = await Promise.all(items.map(([, locator]) => locator.count()));
      return items.map(([name], index) => [name, (counts[index] ?? 0) > 0]);
    })
    .toEqual(items.map(([name]) => [name, true]));
}

/**
 * The tab's charts (`EvalChart`'s figure, and the merge timeline's), by the one selector the rows
 * find them by and a reading run in the page places a control by (`chartsHolding`).
 *
 * A walk over them turns each chart back to its graph once it has read its table. The page holds
 * about 1,800 elements with every chart drawn as a graph and 32,000 with every chart turned to its
 * table, and a first attempt records a trace (`trace: "retain-on-first-failure"`,
 * e2e/playwright.config.ts) that snapshots the whole page at each call a row makes, so each table
 * left drawn made every later call slower: 0.1 s a chart at the walk's start and 1.1 s at its end
 * on one worker of a build-farm Job, and past the rows' bounds in CI's browser shard
 * (dispatch://INFRA-2918/comment/a49bd068-a429-4880-bb0e-4343994a0758).
 */
const CHARTS = "main figure[data-chart]";

/** The chart (`CHARTS`) that holds each control `controls` finds, in the page's order, each named
 *  by its place among the tab's charts and its own name: a chart that holds one such control is
 *  named once, one that holds two twice, one that holds none not at all. One reading. */
function chartsHolding(controls: Locator): Promise<string[]> {
  return controls.evaluateAll((nodes, selector) => {
    const charts = [...document.querySelectorAll(selector)];
    return nodes.map((node) => {
      const chart = node.closest(selector);
      return chart === null
        ? "no chart"
        : `${charts.indexOf(chart)} ${chart.getAttribute("data-chart") ?? ""}`;
    });
  }, CHARTS);
}

// SLOW(>=2s): seeds every source, opens the tab, a chart's table and the timeline, and opens the
// drill-down of a merge from the merge list.
test("the tab draws every item of root R4's list @evals", async ({ page }) => {
  await seedEverySource();
  await openTab(page, EVERY_SOURCE, `${TAB_QUERY}&${BRUSH_QUERY}`);
  const cards = await paintedSection(page, "cards");
  const deploys = await paintedSection(page, "deploys");
  const ci = await paintedSection(page, "ci");
  // The per-day table is a chart's table, drawn once the reader turns the chart to it.
  await showChart(chartFigure(deploys, "deploy-run-success"), "Table");
  const timeline = await openMergeTimeline(page);
  const freshness = page.getByRole("region", { name: "Source freshness" });
  // The facets and **Edit groups** are in the panel the timeline's one **Filter** trigger opens.
  const filterPanel = await openFilterPanel(page, timeline);

  await expectEveryItem([
    ["target cards", cards.locator("[data-card]")],
    ["definitions", deploys.locator("[data-method]")],
    ["per-day table", deploys.getByRole("table", { name: /per day$/ })],
    ["the timeline", timeline.getByTestId("delivery-chart")],
    ["the timeline's brush", timeline.getByRole("button", { name: "clear brush window" })],
    ["the timeline's colour-by", listTrigger(timeline, "Color merges by")],
    ["the facets", filterPanel.getByRole("button", { name: /^Repository:/ })],
    ["the session groups", filterPanel.getByRole("button", { name: "Edit groups" })],
    ["the freshness line", freshness],
    ["live updates", freshness.locator('[data-source="prs"]').filter({ hasText: /^PRs Live/ })],
    ["the staging end-to-end card", ci.locator('[data-eval="staging-e2e"]')],
    ["the staging deploy card", ci.locator('[data-eval="staging-deploy"]')],
    ["the production deploy card", ci.locator('[data-eval="production-deploy"]')],
    ["the slowest jobs", ci.getByRole("region", { name: "PR CI: slowest jobs" })],
    [
      "the jobs failed in the last 24 hours",
      ci.getByRole("region", { name: "PR CI: jobs that failed in the last 24 hours" }),
    ],
    ["P0 with no owner", cards.locator('[data-card="unowned-p0"]')],
  ]);

  await page.keyboard.press("Escape");
  // The merge list, and the drill-down a merge's deploy opens from it.
  await timeline.getByRole("button", { exact: true, name: "List" }).click();
  await timeline.getByRole("button", { name: "Open deploy run #501" }).first().click();
  await expect(page.getByRole("dialog", { name: "Details" })).toBeVisible();
});

// SLOW(>=2s): seeds every source and walks every chart of the tab twice, in Graph and in Table.
test("every chart of the tab has both controls @evals", async ({ page }) => {
  await seedEverySource();
  await openTab(page, EVERY_SOURCE, TAB_QUERY);
  for (const section of ["cards", "legion", "ci", "deploys", "logged"]) {
    await paintedSection(page, section);
  }
  await openMergeTimeline(page);
  const charts = page.locator(CHARTS);
  // Zero charts is a failure, not an empty walk: the tab draws a chart in every section it shows.
  await expect.poll(() => charts.count()).toBeGreaterThan(0);
  // The charts are drawn, so the name and kind each carries are on it already and never change.
  const drawn = await charts.evaluateAll((figures) =>
    figures.map((figure) => ({
      kind: figure.getAttribute("data-chart-kind"),
      name: figure.getAttribute("data-chart") ?? "",
    }))
  );
  const every = drawn.map(({ name }, index) => `${index} ${name}`);
  // R7 exempts the merge timeline from the compare control, and a pending chart draws no data.
  const comparing = every.filter(
    (_, index) => drawn[index]?.name !== "timeline" && drawn[index]?.kind !== "pending"
  );
  const graph = charts.getByRole("button", { exact: true, name: "Graph" });
  const table = charts.getByRole("button", { exact: true, name: "Table" });
  await expect.poll(() => chartsHolding(graph.filter({ visible: true })), "Graph").toEqual(every);
  await expect.poll(() => chartsHolding(table.filter({ visible: true })), "Table").toEqual(every);
  await expect
    .poll(() => chartsHolding(charts.getByRole("checkbox", { name: "Compare" })), "Compare")
    .toEqual(comparing);

  // Read after the poll above has seen the charts drawn, so the walk covers the tab's charts.
  for (const [index, chart] of (await charts.all()).entries()) {
    const graphed = await graphValues(chart);
    await chart.getByRole("button", { exact: true, name: "Table" }).click();
    // Read until the table is drawn, so the values it misses are read off the table itself.
    await expect
      .poll(
        async () => {
          const tabled = await tableValues(chart.getByRole("table"));
          return graphed.filter((value) => !tabled.includes(value));
        },
        { message: every[index] }
      )
      .toEqual([]);
    // Back to its graph, so each chart is read on a page that draws no other chart's table: each
    // table left drawn made every later call of the walk slower (`CHARTS`).
    await chart.getByRole("button", { exact: true, name: "Graph" }).click();
  }
});

// SLOW(>=2s): seeds every source, reads the tables the tab draws as tables and then turns each
// chart to its table in turn, sorting every column of every table once and reading each header
// unsorted and sorted, then reads the issue table's pinned columns.
test("every column header draws its natural width sorted and unsorted @evals", async ({ page }) => {
  // Every column of every table of the tab is sorted once, each sort a render of its table: 454
  // sorts over 34 tables, and the row took 7.9 s on one worker of a build-farm Job.
  test.setTimeout(120_000);
  await seedEverySource();
  await openTab(page, EVERY_SOURCE, TAB_QUERY);
  for (const section of ["cards", "legion", "ci", "deploys", "logged"]) {
    await paintedSection(page, section);
  }
  const timeline = await openMergeTimeline(page);
  await timeline.getByRole("button", { exact: true, name: "List" }).click();
  await expect(timeline.getByRole("table", { name: "Merged pull requests" })).toBeVisible();

  // The tables the tab draws as tables, the CI section's job lists and the merge list, before any
  // chart is turned to its own.
  // Read after the merge list was seen drawn above, its sections painted, so each such is read.
  for (const table of await page.locator("main table").all()) {
    expect(await headersCutEachSort(table)).toEqual([]);
  }
  const charts = page.locator(CHARTS);
  await expect.poll(() => charts.count()).toBeGreaterThan(0);
  // Read after the poll above has seen the charts drawn, so every chart is turned to its table.
  for (const chart of await charts.all()) {
    await chart.getByRole("button", { exact: true, name: "Table" }).click();
    expect(await headersCutEachSort(chart.getByRole("table"))).toEqual([]);
    // Back to its graph, so each table is read and sorted on a page that draws no other chart's
    // table (`CHARTS`).
    await chart.getByRole("button", { exact: true, name: "Graph" }).click();
  }

  // The tab pins no column (EvalTable names no pins); the issue table its group links open pins
  // its key and title columns, which stay within their share of the box once each header's natural
  // width is applied.
  await page.goto(`/projects/${EVERY_SOURCE}/issues?nofilter=1`);
  await expect(page.locator("[data-issue-row]").first()).toBeVisible();
  expect(await pinnedOverShare(page)).toEqual([]);
});

// SLOW(>=2s): seeds every source and opens at least ten group numbers, each on a tab of its own.
test("every group number opens a view with its count @evals", async ({ page }) => {
  // Each link is opened from a tab of its own, since pressing one leaves the tab.
  test.setTimeout(120_000);
  await seedEverySource();
  await expectLegionWork();
  await showGroupLinks(page);
  // The tab itself lists no issue (spec R8): its tables' rows carry `data-row`.
  await expect(page.locator("[data-issue-row]")).toHaveCount(0);
  // Read after groupLinks' own poll has seen at least ten links drawn, so every link is walked.
  const links = await groupLinks(page, 10);
  // The Legion headlines, each phase bar that holds hours and the per-day rows,
  // over the default window.
  const phaseBars = links.filter((link) => link.selector.includes('"legion-phase-time"'));
  expect(phaseBars.length).toBeGreaterThan(0);
  for (const [index, link] of links.entries()) {
    // The first link opens from the tab the read above stood on: nothing has left it.
    if (index > 0) await showGroupLinks(page);
    await openGroupLink(page, link);
  }
  // The P0 card's one link, over the days from its input's first day (`showP0Link`).
  await openGroupLink(page, await showP0Link(page));
});

// SLOW(>=2s): seeds every source and a logged eval, and opens its rows, its reading and its panel.
test("each relation draws as its kind @evals", async ({ page }) => {
  await seedEverySource();
  await seedRelations(EVERY_SOURCE);
  await openTab(page, EVERY_SOURCE, TAB_QUERY);
  const logged = await paintedSection(page, "logged");
  const box = logged.locator(`[data-eval="${RELATIONS_EVAL.slug}"]`);

  // The reading as logged, with the links it carried, under the box's Rows.
  await box.getByRole("button", { exact: true, name: "Rows" }).click();
  await expectEveryRelation(box.locator("[data-reading]"), "the reading as logged");

  // The number's own panel: the eval's links and its primary series' links, under the method.
  await box.getByRole("button", { exact: true, name: RELATIONS_EVAL.name }).click();
  const panel = page.getByRole("dialog", { name: RELATIONS_EVAL.name });
  await expectEveryRelation(panel.getByRole("list", { name: "Links" }), "the panel");

  // The rows behind the number: each row's links beside its own href.
  await expectEveryRelation(panel.locator("[data-eval-row]"), "the rows");
});
