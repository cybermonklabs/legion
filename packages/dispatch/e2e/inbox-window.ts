import { expect, type Page } from "@playwright/test";

import { frameAndTask } from "./focus";
import { inboxList, inboxRow, listScrollTop } from "./inbox-pane";
import { SPLIT_WIDTH } from "./reading-pane";
import { settledValue } from "./settled";

/** Scroll near a loaded row by its independently known logical order, then use its real box.
 *  Navigate the mounted window rather than requiring every loaded row in the DOM. From the split
 *  width the list scrolls in its own box beside the pane; below it the window scrolls. */
export async function showLoadedRow(
  page: Page,
  loaded: readonly string[],
  id: string
): Promise<void> {
  const index = loaded.indexOf(id);
  expect(index, `${id} is among the loaded Inbox rows`).toBeGreaterThanOrEqual(0);
  await page.mouse.move(0, 0);
  await inboxList(page).evaluate(
    (list, { count, index, split }) => {
      const offset = (list.scrollHeight * index) / count;
      if (window.innerWidth >= split) list.scrollTop = offset;
      else window.scrollTo(0, window.scrollY + list.getBoundingClientRect().top + offset);
    },
    { count: loaded.length, index, split: SPLIT_WIDTH }
  );
  await inboxRow(page, id).scrollIntoViewIfNeeded();
}
/** Read every loaded row, not just the virtual window, with its announced logical position.
 *  A gap, a duplicate id, a changed total or a scroll that cannot reach a row fails this walk. */
export async function loadedDoneIds(
  page: Page,
  expected?: number,
  visit?: (id: string) => Promise<void>
): Promise<string[]> {
  const list = inboxList(page);
  const rows = list.locator("[data-inbox-row]");
  await expect(rows.first()).toHaveAttribute(
    "aria-setsize",
    expected === undefined ? /^[1-9]\d*$/ : String(expected)
  );
  const total = await settledValue("Done's loaded row count", async () =>
    Number(await rows.first().getAttribute("aria-setsize"))
  );
  if (expected !== undefined) expect(total, "the loaded Done count").toBe(expected);
  const seen = new Map<number, string>();
  await page.mouse.move(0, 0);
  await list.evaluate((box, split) => {
    if (window.innerWidth >= split) box.scrollTop = 0;
    else window.scrollTo(0, window.scrollY + box.getBoundingClientRect().top);
  }, SPLIT_WIDTH);
  await frameAndTask(page);
  for (let step = 0; step <= total; step += 1) {
    const sample = await settledValue("Done's drawn window", () =>
      rows.evaluateAll((nodes) =>
        nodes.map((node) => ({
          id: node.getAttribute("data-inbox-row") ?? "",
          index: Number(node.getAttribute("aria-posinset")),
          total: Number(node.getAttribute("aria-setsize")),
        }))
      )
    );
    expect(sample.length, "the Done window draws rows").toBeGreaterThan(0);
    for (const item of sample) {
      expect(item.total, item.id).toBe(total);
      expect(item.index, item.id).toBeGreaterThan(0);
      expect(item.index, item.id).toBeLessThanOrEqual(total);
      const previous = seen.get(item.index);
      if (previous !== undefined)
        expect(item.id, "a loaded row keeps its logical position").toBe(previous);
      if (previous === undefined && visit !== undefined) await visit(item.id);
      seen.set(item.index, item.id);
    }
    if (seen.size === total) {
      const ids = [...seen].sort(([left], [right]) => left - right).map(([, id]) => id);
      expect(new Set(ids).size, "each loaded Done row occurs once").toBe(total);
      return ids;
    }
    const before = await listScrollTop(page);
    // Scroll to the last row already read, including rows the virtualizer mounted past the
    // viewport. This overlaps the window we checked without rereading it every half viewport.
    await list.evaluate(
      (box, { lastReadIndex, split }) => {
        const lastRead = box.querySelector(`[data-inbox-row][aria-posinset="${lastReadIndex}"]`);
        const rowTop = lastRead?.getBoundingClientRect().top;
        if (window.innerWidth >= split) {
          const overlap = rowTop === undefined ? 0 : rowTop - box.getBoundingClientRect().top;
          box.scrollTop += Math.max(box.clientHeight / 2, overlap);
        } else {
          window.scrollBy(0, Math.max(window.innerHeight / 2, rowTop ?? 0));
        }
      },
      { lastReadIndex: sample.at(-1)?.index, split: SPLIT_WIDTH }
    );
    await frameAndTask(page);
    expect(
      await listScrollTop(page),
      "scrolling reaches the remaining loaded Done rows"
    ).toBeGreaterThan(before);
  }
  throw new Error(`Done drew ${seen.size} of ${total} loaded rows`);
}
