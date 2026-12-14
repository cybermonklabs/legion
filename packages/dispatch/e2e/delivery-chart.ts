// The Delivery timeline's chart as a row reads it: out of ECharts' own instance, because the
// chart draws on a canvas and a shape on it has no element. One module, which registers no rows,
// so `e2e/delivery.e2e.ts` and `e2e/drag-alternatives.e2e.ts` read the chart alike. It imports
// nothing from `web/src`, so it reads the chart of any revision that draws it at
// `[data-testid=delivery-chart]`, the base of a change included.
import { expect, type JSHandle, type Page } from "@playwright/test";

import { TIMELINE_FIXTURE_QUERY } from "./delivery-seed";

/** Where the chart draws a run's shape: its series' name, its column on the x axis (the deploys
 *  at 0.15 and the failures at 0.85 of the Deploys/fails column, `Timeline.tsx`'s
 *  GLOBAL_DEPLOY_X/GLOBAL_FAILURE_X) and its time. Run 500's production job finished at 01:40 and
 *  run 501's integration tests failed at 12:20 (`seedDeliveryFixture`). */
export const DEPLOY_500 = { series: "Deploys", x: 0.15, at: "2024-06-01T01:40:00Z" };
export const FAILURE_501 = { series: "Pipeline failures", x: 0.85, at: "2024-06-01T12:20:00Z" };

/** The members of the chart's ECharts instance these helpers, and the rows that drive the chart
 *  with its own action, call. */
export interface TimelineChart {
  convertFromPixel: (finder: { yAxisIndex: number }, value: number) => number;
  convertToPixel: (finder: { seriesName: string }, value: number[]) => number[];
  dispatchAction: (action: object) => void;
  getDom: () => HTMLElement;
  getHeight: () => number;
  getOption: () => unknown;
  getWidth: () => number;
}

/** The chart's live ECharts instance, as a handle to evaluate in the page, and a handle to null
 *  until the chart's host and its instance exist. The page loads ECharts through one module,
 *  `features/delivery/echarts-parts.ts`, whose chunk the build names `echarts-parts-<hash>.js`
 *  and whose exports hold `getInstanceByDom`. The page loads that chunk once, so importing the
 *  same URL here hands back that module, whose `getInstanceByDom` finds the chart. The caller
 *  disposes of the handle. */
export function chartInstance(page: Page): Promise<JSHandle<TimelineChart | null>> {
  return page.evaluateHandle(async () => {
    const host = document.querySelector<HTMLElement>("[data-testid=delivery-chart]");
    if (host === null) return null;
    const chunks = performance
      .getEntriesByType("resource")
      .map((resource) => resource.name)
      .filter((name) => /\/assets\/echarts-parts-[\w-]+\.js$/.test(name));
    for (const chunk of chunks) {
      // The page's own chunks, found by URL at run time: no specifier is known in advance.
      const loaded = (await import(chunk)) as {
        getInstanceByDom?: (element: HTMLElement) => TimelineChart | undefined;
      };
      const chart = loaded.getInstanceByDom?.(host);
      if (chart !== undefined) return chart;
    }
    return null;
  });
}

/** One reading of the chart the page made: where a point of a series stands on the page, and
 *  whether the chart has taken the size of its host. Both answers come from ECharts' own
 *  instance (`chartInstance`). `x` and `at` name the point; without them it is the series' first
 *  data point (a merge dot's x carries a per-PR jitter). Null until the chart exists, and
 *  `position` is null on its own until the chart has painted the series, the moments it holds an
 *  instance that has drawn nothing included: `Timeline.tsx` registers the chart with
 *  `echarts.init` in its mount effect and pushes the first `setOption` from a second effect React
 *  runs in a later task, and in between `getOption()` answers undefined (`this._model &&
 *  this._model.getOption()`, echarts' own `core/echarts.js`). A caller polls this function, and a
 *  poll fails on a throw rather than asking again, so those moments have to read as "nothing
 *  painted yet". */
export async function chartReading(
  page: Page,
  shape: { series: string; x?: number; at?: string }
): Promise<{ position: { x: number; y: number } | null; tookItsHost: boolean } | null> {
  const chart = await chartInstance(page);
  try {
    return await chart.evaluate((instance, { series, x, at }) => {
      if (instance === null) return null;
      const host = instance.getDom();
      const tookItsHost =
        instance.getWidth() === host.clientWidth && instance.getHeight() === host.clientHeight;
      const option = instance.getOption() as
        | { series?: { name?: string; data?: { value?: number[] }[] }[] }
        | undefined;
      const painted = option?.series?.find((candidate) => candidate.name === series);
      const first = painted?.data?.[0]?.value;
      if (first === undefined) return { position: null, tookItsHost };
      const value = x !== undefined && at !== undefined ? [x, Date.parse(at)] : first;
      const [px, py] = instance.convertToPixel({ seriesName: series }, value);
      if (px === undefined || py === undefined) return { position: null, tookItsHost };
      const rect = host.getBoundingClientRect();
      return { position: { x: rect.left + px, y: rect.top + py }, tookItsHost };
    }, shape);
  } finally {
    await chart.dispose();
  }
}

/** Opens the seeded timeline and waits for its chart to paint run 500's deploy and to have taken
 *  the size of its host, so a position or a page measurement read next is the settled one rather
 *  than one of a layout still running. On a phone the facets sit above the chart, so the chart is
 *  scrolled into view before anything points at it.
 *
 *  Both are read out of one `chartReading`, the one in-page call that answers them: ECharts
 *  measures the host once at `echarts.init` and again on every notice its `ResizeObserver` gets,
 *  and the lane header above it is relaid out from the same `containerWidth` (`Timeline.tsx`), so
 *  until a pass it owes has run its canvas is drawn to a size the host no longer has, every shape
 *  on it stands somewhere other than where it will stand, and the page is still being laid out
 *  around it. The poll's answer names both so a failure says which of the two the chart never
 *  reached. */
export async function openTimeline(page: Page, query = ""): Promise<void> {
  await page.goto(`/delivery?${TIMELINE_FIXTURE_QUERY}${query}`);
  await expect(page.getByRole("heading", { name: "Delivery timeline" })).toBeVisible();
  await page.getByTestId("delivery-chart").scrollIntoViewIfNeeded();
  await expect
    .poll(async () => {
      const reading = await chartReading(page, DEPLOY_500);
      return { painted: reading?.position != null, tookItsHost: reading?.tookItsHost === true };
    })
    .toEqual({ painted: true, tookItsHost: true });
}

/** The time range the chart shows, in epoch milliseconds, `start` before `end`, or null until the
 *  chart has painted its first option (`chartReading` says why that moment exists).
 *
 *  It is read from the instance's own `getOption()` the way the base's ctrl+wheel handler reads
 *  it inline (`Timeline.tsx`, `onWheel`): the first `dataZoom` entry's `startValue` and
 *  `endValue` where each is a number, and else the bound of the window the chart was given, its
 *  time axis's `min` and `max`. It is then held against what the plot draws: the times
 *  `convertFromPixel` gives the plot grid's top and bottom edges (the option's `grid` offsets
 *  from the chart's height), which must be the same two times within the time one pixel of the
 *  grid spans. So a range the option names and the chart does not draw fails here, and every
 *  answer is two finite times in order with time between them. */
export async function shownTimeRange(page: Page): Promise<{ start: number; end: number } | null> {
  const chart = await chartInstance(page);
  let reading: {
    start: number;
    end: number;
    top: number;
    bottom: number;
    height: number;
    atTop: number;
    atBottom: number;
  } | null;
  try {
    // One instant's reading is the answer: the option and the drawn axis change together in one
    // synchronous update of ECharts', and a caller polls this read until the chart has painted.
    reading = await chart.evaluate((instance) => {
      if (instance === null) return null;
      const option: unknown = instance.getOption();
      /** The first entry of one of the option's component lists, as the wheel handler reads its
       *  `dataZoom`: absent where the option or the list is not there. */
      const firstOf = (component: string): Record<string, unknown> | undefined => {
        const list =
          option !== null && typeof option === "object" && component in option
            ? (option as Record<string, unknown>)[component]
            : undefined;
        const entry: unknown = Array.isArray(list) ? list[0] : undefined;
        return entry !== null && typeof entry === "object"
          ? (entry as Record<string, unknown>)
          : undefined;
      };
      const axis = firstOf("yAxis");
      if (axis === undefined) return null;
      const zoom = firstOf("dataZoom");
      const grid = firstOf("grid");
      const start = Number(typeof zoom?.startValue === "number" ? zoom.startValue : axis.min);
      const end = Number(typeof zoom?.endValue === "number" ? zoom.endValue : axis.max);
      const top = Number(grid?.top);
      const bottom = Number(grid?.bottom);
      const height = instance.getHeight();
      return {
        start,
        end,
        top,
        bottom,
        height,
        atTop: Number(instance.convertFromPixel({ yAxisIndex: 0 }, top)),
        atBottom: Number(instance.convertFromPixel({ yAxisIndex: 0 }, height - bottom)),
      };
    });
  } finally {
    await chart.dispose();
  }
  if (reading === null) return null;
  const { atBottom, atTop, bottom, end, height, start, top } = reading;
  const read = `the timeline's shown range (${JSON.stringify(reading)})`;
  expect(
    [start, end, top, bottom, height, atTop, atBottom].every(Number.isFinite),
    `${read}: every value is a finite number`
  ).toBe(true);
  expect(start, `${read}: the start is before the end`).toBeLessThan(end);
  const pixel = (end - start) / (height - top - bottom);
  expect(
    Math.abs(Math.min(atTop, atBottom) - start),
    `${read}: the plot's edge draws the start`
  ).toBeLessThanOrEqual(pixel);
  expect(
    Math.abs(Math.max(atTop, atBottom) - end),
    `${read}: the plot's edge draws the end`
  ).toBeLessThanOrEqual(pixel);
  return { start, end };
}
