import { expect, type Locator, type Page } from "@playwright/test";

import type { MyRepliesResponse } from "../web/src/api/types";
import { isDismissedPage, pageIds } from "./dismissed-seed";
import { frameAndTask } from "./focus";
import { inboxList } from "./inbox-pane";

export const WIDE = { height: 900, width: 1440 };

export interface Opening {
  readonly bytes: number;
  readonly cursor: string | undefined;
  readonly ids: readonly string[];
  readonly ms: number;
}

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
