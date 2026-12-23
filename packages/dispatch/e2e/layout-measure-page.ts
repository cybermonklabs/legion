import type { Page } from "@playwright/test";

import type { LayoutFailure } from "./layout-check";
import { type LayoutBreach, type LayoutReading, measureLayout } from "./layout-measure";

export const LONG =
  "a line of words much wider than the box it is drawn in, with no place to break it";

export function entries(count: number): string {
  return Array.from({ length: count }, (_, index) => `<span>entry ${index + 1}</span>`).join(" ");
}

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

const PHONE_SIZE = { height: 900, width: 360 } as const;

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

export async function measure(
  page: Page,
  body: string,
  column = false,
  regionStyle = column ? "padding: 0 24px" : ""
): Promise<LayoutReading> {
  const style = regionStyle === "" ? "" : ` style="${regionStyle}"`;
  return await measureBody(page, `<main data-testid="main-content"${style}>${body}</main>`, column);
}

export interface DrawnBreach {
  readonly name: string;
  readonly body: string;
  readonly kind: LayoutBreach["kind"];
  readonly locator: string;
}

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
