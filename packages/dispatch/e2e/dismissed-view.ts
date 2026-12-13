import { expect, type Locator, type Page } from "@playwright/test";

import { firstDismissedPage, pageIds } from "./dismissed-seed";
import { frameAndTask } from "./focus";
import { inboxList } from "./inbox-pane";

/** Wide enough for the Inbox list to scroll beside the reading column. */
export const WIDE = { height: 900, width: 1440 };

/** The first page and the first drawn row of one opening. */
export interface Opening {
  /** The size of the first page as JSON, as the cold load's landing carries it
   *  (`page.inbox.dismissed`). */
  readonly bytes: number;
  readonly cursor: string | undefined;
  readonly ids: readonly string[];
  /** Milliseconds from navigation to the first drawn row, or NaN without the timing observer. */
  readonly ms: number;
}

/** Starts from a blank page so a response still out from a prior opening cannot count. The open
 *  is a cold load, whose landing carries the Dismissed view's first page and seeds it
 *  (`web/src/api/queries.ts`, `seedInboxPage`), so the page reads no first page of its own and
 *  the page is read from the landing's answer (`firstDismissedPage`). */
export async function openDismissed(page: Page): Promise<Opening> {
  await page.goto("about:blank");
  const answer = await firstDismissedPage(page);
  await inboxList(page).locator("[data-inbox-row]").first().waitFor();
  const ms = await page.evaluate(() =>
    Number(document.documentElement.dataset.firstInboxRowAt ?? Number.NaN)
  );
  return {
    bytes: new TextEncoder().encode(JSON.stringify(answer)).byteLength,
    cursor: answer.next_cursor ?? undefined,
    ids: pageIds(answer),
    ms,
  };
}

export function row(within: Page | Locator, id: string): Locator {
  return inboxList(within).locator(`[data-inbox-row="${id}"]`);
}

/** Drawn row IDs, loaded size, and the three counts relative to the actual scrollport.
 * A row with any pixels inside the scrollport counts as shown. */
export function readWindow(
  box: Locator,
  scroller: "box" | "page" = "box"
): Promise<{ above: number; below: number; drawn: string[]; loaded: number; shown: number }> {
  return box.evaluate((list, scroller) => {
    const boxTop = list.getBoundingClientRect().top + list.clientTop;
    const top = scroller === "page" ? 0 : Math.max(0, boxTop);
    const bottom =
      scroller === "page"
        ? window.innerHeight
        : Math.min(window.innerHeight, boxTop + list.clientHeight);
    const rows = [...list.querySelectorAll<HTMLElement>("[data-inbox-row]")];
    let above = 0;
    let below = 0;
    let shown = 0;
    for (const row of rows) {
      const { bottom: rowBottom, top: rowTop } = row.getBoundingClientRect();
      if (rowBottom <= top) above += 1;
      else if (rowTop >= bottom) below += 1;
      else shown += 1;
    }
    return {
      above,
      below,
      drawn: rows.map((each) => each.dataset.inboxRow ?? ""),
      loaded: Number(rows[0]?.getAttribute("aria-setsize") ?? 0),
      shown,
    };
  }, scroller);
}

/** Both browser proofs count the DOM after TanStack Virtual measures the window. */
export async function expectWindowBounds(
  page: Page,
  box: Locator,
  ids: readonly string[],
  { middle = false, scroller = "box" }: { middle?: boolean; scroller?: "box" | "page" } = {}
) {
  const overscanPerEdge = 12;
  await frameAndTask(page);
  await frameAndTask(page);
  const { above, below, drawn, loaded, shown } = await readWindow(box, scroller);
  expect(above, "rows drawn entirely above the scrollport").toBeLessThanOrEqual(overscanPerEdge);
  expect(below, "rows drawn entirely below the scrollport").toBeLessThanOrEqual(overscanPerEdge);
  if (middle) expect(above).toBeGreaterThan(0);
  else expect(above).toBe(0);
  expect(below).toBeGreaterThan(0);
  expect(shown).toBeGreaterThan(0);
  expect(drawn.length).toBeLessThan(ids.length);
  expect(loaded).toBe(ids.length);
  const first = middle ? ids.indexOf(drawn[0] ?? "") : 0;
  if (middle) expect(first).toBeGreaterThan(0);
  expect(drawn).toEqual(ids.slice(first, first + drawn.length));
}
