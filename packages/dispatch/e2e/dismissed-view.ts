import { expect, type Locator, type Page } from "@playwright/test";

import type { MyRepliesResponse } from "../web/src/api/types";
import { isDismissedPage, pageIds } from "./dismissed-seed";
import { frameAndTask } from "./focus";
import { inboxList } from "./inbox-pane";

/** Wide enough for the Inbox list to scroll beside the reading column. */
export const WIDE = { height: 900, width: 1440 };

/** The response and the first drawn row of one opening. */
export interface Opening {
  readonly bytes: number;
  readonly cursor: string | undefined;
  readonly ids: readonly string[];
  /** Milliseconds from navigation to the first drawn row, or NaN without the timing observer. */
  readonly ms: number;
}

/** Starts from a blank page so a response still out from a prior opening cannot count. */
export async function openDismissed(page: Page): Promise<Opening> {
  await page.goto("about:blank");
  const answered = page.waitForResponse((response) => isDismissedPage(response));
  await page.goto("/?show=dismissed");
  const body = await (await answered).body();
  await inboxList(page).locator("[data-inbox-row]").first().waitFor();
  const ms = await page.evaluate(() =>
    Number(document.documentElement.dataset.firstInboxRowAt ?? Number.NaN)
  );
  const answer = JSON.parse(body.toString("utf8")) as MyRepliesResponse;
  return {
    bytes: body.byteLength,
    cursor: answer.next_cursor ?? undefined,
    ids: pageIds(answer),
    ms,
  };
}

export function row(within: Page | Locator, id: string): Locator {
  return inboxList(within).locator(`[data-inbox-row="${id}"]`);
}

/** Drawn row ids, the loaded count on their ARIA attribute, and the count inside the scroller.
 *  An even partly visible row counts as shown. */
export function readWindow(
  box: Locator
): Promise<{ drawn: string[]; loaded: number; shown: number }> {
  return box.evaluate((scroller) => {
    const sight = scroller.getBoundingClientRect();
    const top = Math.max(sight.top, 0);
    const bottom = Math.min(sight.bottom, window.innerHeight);
    const rows = [...scroller.querySelectorAll<HTMLElement>("[data-inbox-row]")];
    const shown = rows.filter((each) => {
      const drawn = each.getBoundingClientRect();
      return drawn.bottom > top && drawn.top < bottom;
    });
    return {
      drawn: rows.map((each) => each.dataset.inboxRow ?? ""),
      loaded: Number(rows[0]?.getAttribute("aria-setsize") ?? 0),
      shown: shown.length,
    };
  });
}

/** Both browser proofs count the DOM after TanStack Virtual measures the first drawn rows. */
export async function expectWindowBounds(page: Page, box: Locator, ids: readonly string[]) {
  const overscanPerEdge = 12;
  await frameAndTask(page);
  await frameAndTask(page);
  const first = await readWindow(box);
  expect(
    first.drawn.length,
    `the list draws ${first.drawn.length} rows, and shows ${first.shown}`
  ).toBeLessThanOrEqual(first.shown + 2 * overscanPerEdge);
  expect(first.drawn.length).toBeLessThan(ids.length);
  expect(first.loaded).toBe(ids.length);
  expect(first.drawn).toEqual(ids.slice(0, first.drawn.length));
}
