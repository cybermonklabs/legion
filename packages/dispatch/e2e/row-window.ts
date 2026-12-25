import { expect, type Page, type Request } from "@playwright/test";

import { frameAndTask } from "./focus";

/** The viewport a mounted-row maximum is stated for. */
export const WINDOW_VIEWPORT = { height: 800, width: 1280 };

/** How a list's rows are found and named: the selector matches every mounted row, hidden or
 *  not, on the base and on the head alike, and `key` is the attribute that holds a row's key. */
export interface MountedRows {
  readonly rows: string;
  readonly key: string;
}

/** The keys of the mounted rows, in document order. */
export function mountedKeys(page: Page, { key, rows }: MountedRows): Promise<string[]> {
  return page.evaluate(
    ([selector, attribute]) =>
      [...document.querySelectorAll(selector)].map((row) => row.getAttribute(attribute) ?? ""),
    [rows, key] as const
  );
}

/**
 * Asserts that a list mounts one window of its loaded rows: some rows, no more than `max` (kept
 * rows included), and, apart from the `kept` ones, one unbroken run of `order`, the loaded keys
 * in the order the list draws them.
 */
export async function expectMountedRows(
  page: Page,
  o: MountedRows & {
    readonly max: number;
    readonly order: readonly string[];
    readonly kept?: readonly string[];
  }
): Promise<string[]> {
  await frameAndTask(page);
  await frameAndTask(page);
  const mounted = await mountedKeys(page, o);
  expect(
    mounted.length,
    `no row matches ${o.rows}: the selector or the seed is wrong`
  ).toBeGreaterThan(0);
  expect(mounted.length, `${o.rows} mounts more than one window of rows`).toBeLessThanOrEqual(
    o.max
  );
  const kept = new Set(o.kept ?? []);
  const run = mounted.filter((key) => !kept.has(key));
  const first = o.order.indexOf(run[0] ?? "");
  expect(first, `the first mounted row, ${run[0]}, is not a loaded row`).toBeGreaterThanOrEqual(0);
  expect(run, "the mounted rows are not one unbroken run of the loaded rows").toEqual(
    o.order.slice(first, first + run.length)
  );
  return mounted;
}

/** The requests `match` picks out, as the page sends them, from now on. */
export function readsOf(page: Page, match: (request: Request) => boolean): readonly Request[] {
  const reads: Request[] = [];
  page.on("request", (request) => {
    if (match(request)) reads.push(request);
  });
  return reads;
}
