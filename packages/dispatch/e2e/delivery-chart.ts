/** ECharts canvas coordinates for the delivery timeline (`Timeline.tsx`): where a series' point
 *  stands on the page, whether the chart has taken its host's size, and clicking a shape by those
 *  coordinates. Shared by `e2e/delivery.e2e.ts` and `e2e/review-routes.ts`, so this module reaches
 *  no `./psql`, `./seed` or `./delivery-seed`. */
import type { Page } from "@playwright/test";

/** One plotted point of the delivery timeline: its series' name and, where a point is named
 *  directly, its x column and timestamp. */
export interface ChartShape {
  readonly series: string;
  readonly x?: number;
  readonly at?: string;
}

/** Where the chart draws a seeded run's shape: its series' name, its column on the x axis (the
 *  deploys at 0.15 and the failures at 0.85 of the Deploys/fails column, `Timeline.tsx`'s
 *  GLOBAL_DEPLOY_X/GLOBAL_FAILURE_X) and its time. Run 500's production job finished at 01:40 and
 *  run 501's integration tests failed at 12:20 (`seedDeliveryFixture`). */
export const DEPLOY_500 = { at: "2024-06-01T01:40:00Z", series: "Deploys", x: 0.15 } as const;
export const FAILURE_501 = {
  at: "2024-06-01T12:20:00Z",
  series: "Pipeline failures",
  x: 0.85,
} as const;

/** One reading of the chart the page made: where a point of a series stands on the page, and
 *  whether the chart has taken the size of its host. Both answers come from ECharts' own
 *  instance, because the chart draws on a canvas and a deploy dot or a failure triangle has no
 *  element to click. The page loads ECharts through one module,
 *  `features/delivery/echarts-parts.ts`, whose chunk the build names `echarts-parts-<hash>.js`
 *  and whose exports hold `getInstanceByDom`. The page loads that chunk once, so importing the
 *  same URL here hands back that module, whose `getInstanceByDom` finds the chart. `x` and `at`
 *  name the point; without them it is the series' first data point (a merge dot's x carries a
 *  per-PR jitter).
 *  Null until the chart exists, and `position` is null on its own until the chart has painted
 *  the series, the moments it holds an instance that has drawn nothing included: `Timeline.tsx`
 *  registers the chart with `echarts.init` in its mount effect and pushes the first `setOption`
 *  from a second effect React runs in a later task, and in between `getOption()` answers
 *  undefined (`this._model && this._model.getOption()`, echarts' own `core/echarts.js`). A
 *  caller polls this function, and a poll fails on a throw rather than asking again, so those
 *  moments have to read as "nothing painted yet". */
export async function chartReading(
  page: Page,
  shape: ChartShape
): Promise<{ position: { x: number; y: number } | null; tookItsHost: boolean } | null> {
  return page.evaluate(async ({ series, x, at }) => {
    interface Chart {
      convertToPixel: (finder: { seriesName: string }, value: number[]) => number[];
      getHeight: () => number;
      getOption: () => { series?: { name?: string; data?: { value?: number[] }[] }[] } | undefined;
      getWidth: () => number;
    }
    const host = document.querySelector<HTMLElement>("[data-testid=delivery-chart]");
    if (host === null) return null;
    const chunks = performance
      .getEntriesByType("resource")
      .map((resource) => resource.name)
      .filter((name) => /\/assets\/echarts-parts-[\w-]+\.js$/.test(name));
    let chart: Chart | undefined;
    for (const chunk of chunks) {
      // The page's own chunks, found by URL at run time: no specifier is known in advance.
      const loaded = (await import(chunk)) as {
        getInstanceByDom?: (element: HTMLElement) => Chart | undefined;
      };
      chart = loaded.getInstanceByDom?.(host);
      if (chart !== undefined) break;
    }
    if (chart === undefined) return null;
    const tookItsHost =
      chart.getWidth() === host.clientWidth && chart.getHeight() === host.clientHeight;
    const painted = chart.getOption()?.series?.find((candidate) => candidate.name === series);
    const first = painted?.data?.[0]?.value;
    if (first === undefined) return { position: null, tookItsHost };
    const value = x !== undefined && at !== undefined ? [x, Date.parse(at)] : first;
    const [px, py] = chart.convertToPixel({ seriesName: series }, value);
    if (px === undefined || py === undefined) return { position: null, tookItsHost };
    const rect = host.getBoundingClientRect();
    return { position: { x: rect.left + px, y: rect.top + py }, tookItsHost };
  }, shape);
}

/** The page position of a chart point, from ECharts' own coordinate conversion. Null until the
 *  chart has painted the series the shape names. */
export async function shapePosition(
  page: Page,
  shape: ChartShape
): Promise<{ x: number; y: number } | null> {
  return (await chartReading(page, shape))?.position ?? null;
}

/** Clicks a run's shape, placed again at the moment of the click: a phone's browser can scroll
 *  the page between a hover and the click that follows it. */
export async function clickShape(
  page: Page,
  shape: { readonly series: string; readonly x: number; readonly at: string }
): Promise<void> {
  const position = await shapePosition(page, shape);
  if (position === null) throw new Error(`no ${shape.series} shape painted at ${shape.at}`);
  await page.mouse.click(position.x, position.y);
}
