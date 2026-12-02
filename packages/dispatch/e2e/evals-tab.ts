// The Evals tab (`/projects/<KEY>/evals`, dispatch://INFRA-2918), which draws a project's delivery
// and pipeline numbers, as the browser rows open it: by the locators its components draw
// (`web/src/features/evals/`), never by a page heading. The delivery
// fixtures of `delivery-seed.ts` are project ACME's, so the rows open ACME's tab.
import { expect, type Locator, type Page } from "./test";

/** The project the delivery fixtures (`delivery-seed.ts`) seed. */
export const DELIVERY_PROJECT = "ACME";

/** The address of `project`'s Evals tab, with `query` (no leading "?") as its URL state: the
 *  window (`window`, or `from` and `to`), the merge timeline's facets, search and `mode`. */
export function evalsTabPath(query = "", project = DELIVERY_PROJECT): string {
  return `/projects/${project}/evals${query === "" ? "" : `?${query}`}`;
}

/** Waits for the tab to be the project page's selected tab (`ProjectPage.tsx`). */
export async function expectEvalsTab(page: Page): Promise<void> {
  await expect(page.getByRole("tab", { name: "Evals" })).toHaveAttribute("aria-selected", "true");
}

/** The tab's section `id` (`data-section`: `cards`, `legion`, `ci`, `deploys`, `timeline`,
 *  `logged`), which `EvalsSection.tsx` and `TimelineSection.tsx` draw. */
export function evalsSection(page: Page, id: string): Locator {
  return page.locator(`[data-section="${id}"]`);
}

/** Waits for section `id` to paint and draw: every view it reads has answered (`data-state`),
 *  and its charts are drawn, not the box of their size it shows below the first screen until the
 *  page draws them (`data-drawn`, `EvalsSection.tsx`). */
export async function paintedSection(page: Page, id: string): Promise<Locator> {
  const section = evalsSection(page, id);
  await expect(section).toHaveAttribute("data-state", "painted");
  await expect(section).not.toHaveAttribute("data-drawn", "false");
  return section;
}

/** Every value `scope`'s graphs draw, as each names it: a node of one value's `data-value`, and
 *  each value a group of a whole range names in its `data-values` (the per-day charts, whose days
 *  one path draws, `features/delivery/Sparkbars.tsx`'s `valueList`). */
export function graphValues(scope: Locator): Promise<string[]> {
  return scope
    .locator("[data-value], [data-values]")
    .evaluateAll((nodes) =>
      nodes.flatMap((node) =>
        node.hasAttribute("data-value")
          ? [node.getAttribute("data-value") ?? ""]
          : (node.getAttribute("data-values") ?? "").split(" ").filter((value) => value !== "")
      )
    );
}

/** Every value `table` names in a cell's `data-value`, as the chart's table draws it; with
 *  `range`, only that range's cells (`data-range`). */
export function tableValues(table: Locator, range?: "window" | "compare"): Promise<string[]> {
  return table
    .locator(range === undefined ? "[data-value]" : `[data-range="${range}"][data-value]`)
    .evaluateAll((values) => values.map((value) => value.getAttribute("data-value") ?? ""));
}

/** One CI eval's figure over the window (`EvalChart.tsx`'s `data-window-statistic`) on its
 *  timing chart (`data-eval`, the eval's slug), in the CI health section `ci`. */
export function ciFigure(ci: Locator, slug: string, statistic: string): Locator {
  return ci.locator(
    `[data-eval="${slug}"] [data-window-series="minutes"] [data-window-statistic="${statistic}"]`
  );
}

/** Opens the merge timeline, which the tab keeps closed on its first paint (spec R13), and waits
 *  for its project-timeline view's first snapshot to paint it. */
export async function openMergeTimeline(page: Page): Promise<Locator> {
  const timeline = evalsSection(page, "timeline");
  await timeline.getByRole("button", { name: "Show the merge timeline" }).click();
  await expect(timeline).toHaveAttribute("data-state", "painted");
  return timeline;
}

/** Opens `project`'s Evals tab at `query` and its merge timeline: `mode=list` in `query` shows the
 *  merged pull request list. */
export async function openEvalsTimeline(
  page: Page,
  query = "",
  project = DELIVERY_PROJECT
): Promise<Locator> {
  await page.goto(evalsTabPath(query, project));
  await expectEvalsTab(page);
  return openMergeTimeline(page);
}

/** The drill-down of deploy run `id`, opened from the merge list `timeline` holds. */
export async function openDeployRun(timeline: Locator, page: Page, id: number): Promise<Locator> {
  await timeline
    .getByRole("button", { name: `Open deploy run #${id}` })
    .first()
    .click();
  const details = page.getByRole("dialog", { name: "Details" });
  await expect(details.getByRole("heading", { name: `Deploy: run #${id}` })).toBeVisible();
  return details;
}
