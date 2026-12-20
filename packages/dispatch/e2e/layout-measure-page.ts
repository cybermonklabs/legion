/** The small pages the layout instrument's own controls draw and read
 *  (`e2e/layout-measure.stub.e2e.ts`, `e2e/layout-measure-column.stub.e2e.ts`): each is written
 *  into the browser with `page.setContent`, most as a page's own region, and read as a layout row
 *  reads a page. */
import type { Page } from "@playwright/test";

import type { LayoutFailure } from "./layout-check";
import { type LayoutBreach, type LayoutReading, measureLayout } from "./layout-measure";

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

/** Draws `html` as the whole body at a phone's width, and reads it as a layout row reads a page,
 *  holding the page's column to its room where `column` asks. The viewport is written only when
 *  it is another size: a row's later cases find it set. */
export async function measureBody(
  page: Page,
  html: string,
  column: boolean
): Promise<LayoutReading> {
  const size = page.viewportSize();
  if (size === null || size.width !== PHONE_SIZE.width || size.height !== PHONE_SIZE.height) {
    await page.setViewportSize(PHONE_SIZE);
  }
  await page.setContent(`<!doctype html><html><body style="margin: 0">${html}</body></html>`);
  return await page.evaluate(measureLayout, { column });
}

/** Draws `body` as a page's own region, styled `regionStyle`, and reads it (`measureBody`). With
 *  `column`, the region takes the shell's 24 px inset unless `regionStyle` says otherwise. */
export async function measure(
  page: Page,
  body: string,
  column = false,
  regionStyle = column ? "padding: 0 24px" : ""
): Promise<LayoutReading> {
  const style = regionStyle === "" ? "" : ` style="${regionStyle}"`;
  return await measureBody(page, `<main data-testid="main-content"${style}>${body}</main>`, column);
}

/** One page the measure must report as one breach, of `kind`, named by `locator`. */
export interface DrawnBreach {
  readonly name: string;
  readonly body: string;
  readonly kind: LayoutBreach["kind"];
  readonly locator: string;
}

/** Draws each case alone and reads it (`measure`, with `column`): what each case the measure did
 *  not report as its one breach was read as instead. */
export async function missedBreaches(
  page: Page,
  cases: readonly DrawnBreach[],
  column = false
): Promise<string[]> {
  const missed: string[] = [];
  for (const drawn of cases) {
    const said = (await measure(page, drawn.body, column)).breaches.map(
      (breach) => `${breach.kind} ${breach.locator}`
    );
    if (said.join(" | ") !== `${drawn.kind} ${drawn.locator}`) {
      missed.push(`${drawn.name}: read as [${said.join(" | ")}]`);
    }
  }
  return missed;
}
