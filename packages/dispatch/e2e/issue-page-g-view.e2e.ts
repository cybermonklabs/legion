/** @stack real its rows seed long planner replies through the server, three of them taller than the
 *  view, and read where the drawn page lays them out as it jumps, on the new page the reader's
 *  stored preference turns on */
import type { Page } from "@playwright/test";

import { createComment, createIssue, createProject } from "./api";
import {
  DESKTOP,
  longWords,
  nodeRow,
  nodeRows,
  openIssue,
  PHONE,
  phase,
  plannerActor,
  rowMore,
  unfoldEveryBranch,
} from "./issue-page-g";
import { expect, test } from "./test";

const PROJECT = "VIEW";
const asPlanner = { actor: plannerActor, as: "agent" as const };

const ROWS = 45;

const TALL = new Map<number, number>([
  [12, 1500],
  [24, 2000],
  [36, 1500],
]);

interface TallRowsSeed {
  readonly key: string;
  readonly rows: readonly string[];
  readonly tallest: string;
}

async function seedTallRows(): Promise<TallRowsSeed> {
  await createProject({ key: PROJECT, name: "View" });
  const { key } = await createIssue({
    force: true,
    project: PROJECT,
    title: "A conversation with rows taller than the view",
  });
  const head = await createComment(key, { body: "Each reply under this one is long." });
  const rows: string[] = [];
  let tallest = "";
  for (let at = 0; at < ROWS; at += 1) {
    const words = TALL.get(at) ?? 160;
    const body = longWords(`r${at}w`, words);
    const { id } = await createComment(key, { body, reply_to: head.id }, asPlanner);
    rows.push(id);
    if (words === Math.max(...TALL.values())) tallest = id;
  }
  return { key, rows, tallest };
}

async function openTallRows(
  page: Page,
  seeded: TallRowsSeed,
  size: { height: number; width: number },
  where: string
): Promise<void> {
  await page.setViewportSize(size);
  await openIssue(page, seeded.key);
  await expect
    .poll(
      async () => {
        await unfoldEveryBranch(page);
        return nodeRows(page).count();
      },
      { message: `${where} the page never drew every row` }
    )
    .toBeGreaterThan(ROWS);
  await expect(
    rowMore(nodeRow(page, seeded.rows[0] ?? "")),
    `${where} the first row was not cut`
  ).toHaveCount(1);
}

interface ViewRead {
  readonly uncutInView: number;
  readonly before: string | null;
  readonly after: string | null;
  readonly moved: number;
}

function jumpAndWatch(page: Page, to: { row: string } | { share: number }): Promise<ViewRead> {
  return page.evaluate(async (target): Promise<ViewRead> => {
    if ("row" in target) {
      const row = document.querySelector(`[data-node-row][data-node-id="${target.row}"]`);
      if (row == null) throw new Error(`the row of ${target.row} is not drawn`);
      const box = row.getBoundingClientRect();
      window.scrollTo(0, box.top + window.scrollY + box.height / 2 - window.innerHeight / 2);
    } else {
      window.scrollTo(0, document.documentElement.scrollHeight * target.share);
    }
    const inView = [...document.querySelectorAll("[data-node-row]")].filter((row) => {
      const box = row.getBoundingClientRect();
      return box.bottom > 0 && box.top < window.innerHeight;
    });
    const middle = window.innerHeight / 2;
    const distance = (box: DOMRect): number =>
      box.top > middle ? box.top - middle : box.bottom <= middle ? middle - box.bottom : 0;
    const words = inView
      .map((row) => row.querySelector("[data-node-words]"))
      .filter((found) => found != null)
      .map((element) => ({ box: element.getBoundingClientRect(), element }))
      .sort((a, b) => distance(a.box) - distance(b.box))[0];
    let line: DOMRect | undefined;
    if (words !== undefined) {
      const walker = document.createTreeWalker(words.element, NodeFilter.SHOW_TEXT);
      const range = document.createRange();
      for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
        if ((node.textContent ?? "").trim() === "") continue;
        range.selectNodeContents(node);
        for (const rect of range.getClientRects()) {
          const inside =
            rect.width > 0 &&
            rect.top >= Math.max(words.box.top, 0) &&
            rect.bottom <= Math.min(words.box.bottom, window.innerHeight);
          if (inside && (line === undefined || distance(rect) < distance(line))) line = rect;
        }
      }
    }
    const x = line === undefined ? window.innerWidth / 2 : line.left + line.width / 2;
    const y = line === undefined ? middle : line.top + line.height / 2;
    const caretDocument = document as Document & {
      caretPositionFromPoint?: (
        x: number,
        y: number
      ) => { offsetNode: Node; offset: number } | null;
    };
    const wordsAtMiddle = (): string | null => {
      const position = caretDocument.caretPositionFromPoint?.(x, y);
      const range = position == null ? document.caretRangeFromPoint?.(x, y) : null;
      const node = position?.offsetNode ?? range?.startContainer;
      const offset = position?.offset ?? range?.startOffset ?? 0;
      if (node == null || node.nodeType !== Node.TEXT_NODE) return null;
      const text = node.textContent ?? "";
      return text.slice(Math.max(0, offset - 24), offset + 24);
    };
    const held = document.elementFromPoint(x, y);
    const top = held?.getBoundingClientRect().top ?? 0;
    const read = {
      before: wordsAtMiddle(),
      uncutInView: inView.filter(
        (row) =>
          row.querySelector("[data-node-words]") != null &&
          row.querySelector("[data-node-more]") == null
      ).length,
    };
    let moved = 0;
    for (let at = 0; at < 60; at += 1) {
      const next = Promise.withResolvers<void>();
      requestAnimationFrame(() => next.resolve());
      await next.promise;
      if (held?.isConnected)
        moved = Math.max(moved, Math.abs(held.getBoundingClientRect().top - top));
    }
    return { ...read, after: wordsAtMiddle(), moved };
  }, to);
}

function expectViewHeld(read: ViewRead, where: string): void {
  expect(
    read.uncutInView,
    `${where} the jump landed on no row a batch had not measured`
  ).toBeGreaterThan(0);
  expect(read.before, `${where} no words stand at the middle of the view`).not.toBeNull();
  expect
    .soft(
      read.after,
      `${where} the words at the middle of the view changed from "${read.before}" to "${read.after}"`
    )
    .toBe(read.before);
  expect
    .soft(read.moved, `${where} the words at the middle of the view moved ${read.moved} px`)
    .toBeLessThanOrEqual(1);
}

// SLOW(>=2s): forty-five long rows seeded, three of them taller than the view, loaded six times at
test("no cut moves the words at the middle of the view after a long jump or a landing inside the tallest row @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedTallRows, async (page, seeded) => {
    for (const size of [DESKTOP, PHONE]) {
      const at = `at ${size.width} px`;

      await openTallRows(page, seeded, size, at);
      expectViewHeld(
        await jumpAndWatch(page, { row: seeded.tallest }),
        `${at}, a landing inside the tallest row:`
      );

      await openTallRows(page, seeded, size, at);
      expectViewHeld(
        await jumpAndWatch(page, { share: 0.5 }),
        `${at}, a jump from the top to the middle:`
      );

      await openTallRows(page, seeded, size, at);
      const above = await page.evaluate((rows) => {
        window.scrollTo(0, document.documentElement.scrollHeight);
        return (
          [...rows]
            .reverse()
            .find(
              (id) =>
                (document
                  .querySelector(`[data-node-row][data-node-id="${id}"]`)
                  ?.getBoundingClientRect().bottom ?? 0) < 0
            ) ?? null
        );
      }, seeded.rows);
      expect(above, `${at} no row lies wholly above the view at the foot`).not.toBeNull();
      await expect(
        rowMore(nodeRow(page, above ?? "")),
        `${at} the row wholly above the view at the foot was not cut`
      ).toHaveCount(1);
      expectViewHeld(
        await jumpAndWatch(page, { share: 0.3 }),
        `${at}, a jump from the foot up to a third of the way down:`
      );
    }
  });
});
