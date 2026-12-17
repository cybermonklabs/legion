/** The small pages the layout instrument's own controls draw and read
 *  (`e2e/layout-measure.stub.e2e.ts`, `e2e/layout-measure-column.stub.e2e.ts`): each is written
 *  into the browser with `page.setContent` as a page's own region, and read as a layout row reads
 *  a page. */
import type { Page } from "@playwright/test";

import type { LayoutFailure } from "./layout-check";
import { type LayoutReading, measureLayout } from "./layout-measure";

/** Words enough to run past any box the controls draw. */
export const LONG =
  "a line of words much wider than the box it is drawn in, with no place to break it";

/** `count` spans, each one entry of a group. */
export function entries(count: number): string {
  return Array.from({ length: count }, (_, index) => `<span>entry ${index + 1}</span>`).join(" ");
}

/** What names each failure of `judgeReading`, without its message: its type and its place, and
 *  for a breach its kind, locator and count. */
export function failureIdentities(failures: readonly LayoutFailure[]): unknown[] {
  return failures.map((failure) =>
    failure.type === "breach"
      ? {
          count: failure.count,
          element: failure.element,
          kind: failure.kind,
          place: failure.place,
          type: failure.type,
        }
      : { place: failure.place, type: failure.type }
  );
}

/** The viewport the controls draw in: a phone's width. */
const PHONE_SIZE = { height: 900, width: 360 } as const;

/** Draws `body` as a page's own region at a phone's width, and reads it as a layout row reads a
 *  page. The viewport is written only when it is another size: a row's later cases find it set.
 *  With `column`, the region takes the shell's 24 px inset and the reading holds the page's
 *  column to the room inside it. */
export async function measure(page: Page, body: string, column = false): Promise<LayoutReading> {
  const size = page.viewportSize();
  if (size === null || size.width !== PHONE_SIZE.width || size.height !== PHONE_SIZE.height) {
    await page.setViewportSize(PHONE_SIZE);
  }
  const inset = column ? ' style="padding: 0 24px"' : "";
  await page.setContent(
    `<!doctype html><html><body style="margin: 0"><main data-testid="main-content"${inset}>${body}</main></body></html>`
  );
  return await page.evaluate(measureLayout, { column });
}
