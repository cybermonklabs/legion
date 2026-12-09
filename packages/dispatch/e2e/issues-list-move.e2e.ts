/** Check c-move of the Issues list across projects at /issues: in the
 *  view all, in the one board order with no grouping, R moves a1 of A between b1 and b2 of B by
 *  Shift+J and Shift+K and by drag, sees it there while the PATCH is held 2 s, and finds it there
 *  in the server's list with each board keeping its own project's order; a drag onto neighbours
 *  another session has reordered under held live events is refused, put back and said. A move
 *  in the order by priority or across a status group sends no PATCH, and Shift+J on a page's
 *  last row places it in the next page. The seed and page hooks are `e2e/issues-list-seed.ts`'s.
 *  @stack real the server takes a move across projects from the rank neighbours the list sends,
 *  refuses neighbours out of order, and each board reads the order the server keeps */
import { staleBoardMessage } from "../web/src/features/issue/rank-moves";
import { listIssues, listIssuesV2, patchIssue } from "./api";
import { centerInView, viewAtRest } from "./board-drag";
import {
  drawnEntries,
  type IssuesListSeed,
  LIST_PROJECTS,
  LIST_READER,
  listQuery,
  listRow,
  listRows,
  pickListControl,
  readList,
  rowKeys,
  scrollListToTop,
  seedIssuesList,
  watchListReads,
} from "./issues-list-seed";
import { isLiveSocketUrl } from "./live-socket-watch";
import { type HeldPatches, holdIssuePatches, savesAtRoute, savesEnded } from "./pick-writes";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, test } from "./test";

test.use({ signedIn: LIST_READER });

/** How long the harness holds each PATCH of a move: the check's 2 s. */
const MOVE_HOLD_MS = 2_000;

/** The keys of the first `count` rows the list draws, read once two reads a poll apart agree. */
async function topRows(page: Page, count: number): Promise<string[]> {
  // Readiness comes before stability: two empty samples can agree while the list still loads.
  await expect(listRows(page).first()).toBeVisible();
  return rowKeys(await settledValue("the list's first rows", () => drawnEntries(page))).slice(
    0,
    count
  );
}

/** The keys of the first `count` rows the list draws now, for a poll that waits on them. */
async function drawnTop(page: Page, count: number): Promise<string[]> {
  return rowKeys(await drawnEntries(page)).slice(0, count);
}

/**
 * Holds that the move whose PATCH is the save `from` of `held` shows at once: the save reaches
 * the harness carrying `body` and is held there, the list draws `rows` first, and the save is
 * still held after that read, so the rows were read while the answer was out.
 */
async function expectShownWhileHeld(
  page: Page,
  held: HeldPatches,
  from: number,
  body: unknown,
  rows: readonly string[]
): Promise<void> {
  await expect
    .poll(() => savesAtRoute(held).slice(from), {
      message: "the move's PATCH reached the harness, which holds it",
    })
    .toEqual([{ body, held: true }]);
  expect(await drawnTop(page, rows.length), "the rows show the move at once").toEqual(rows);
  expect(held.sent[from]?.held, "the rows were read while the PATCH was held").toBe(true);
}

/** Each element from `element` up to the document whose computed `overflow-y` or `overflow-x`
 *  is `auto` or `scroll`, with its tag, `data-control`, box top and bottom, client height, scroll
 *  height and scroll top: what a drag the view scrolled under says of each scroller. */
function scrollersAround(element: Locator): Promise<string> {
  return element.evaluate((start) => {
    const read: string[] = [];
    for (let node: Element | null = start; node !== null; node = node.parentElement) {
      const style = getComputedStyle(node);
      const overflows = [style.overflowY, style.overflowX];
      if (!overflows.some((overflow) => overflow === "auto" || overflow === "scroll")) continue;
      const box = node.getBoundingClientRect();
      read.push(
        `${node.tagName.toLowerCase()} data-control=${node.getAttribute("data-control")} ` +
          `top ${box.top} bottom ${box.bottom} clientHeight ${node.clientHeight} ` +
          `scrollHeight ${node.scrollHeight} scrollTop ${node.scrollTop}`
      );
    }
    return read.join("; ");
  });
}

/**
 * Drags `source` onto `target` with the mouse, as the board's sensors take a drag (`MouseSensor`,
 * distance 8). The target is centred in every scroller around it and the source's age, a `<time>`
 * outside every link, is hovered before the press, so nothing needs to scroll while the row is
 * carried. The view is read at rest there; the row is pressed on its age, moved 10 px to lift it,
 * carried in 24 steps until the lifted row's middle is on the target's middle, and released only
 * if the view has not scrolled since. A view that did scroll fails the drag with the pointer's
 * place and each scroller around the target as it stood at the aim and at the release.
 */
async function dragRow(page: Page, source: Locator, target: Locator): Promise<void> {
  const grip = source.locator("time[datetime]").last();
  await centerInView(target);
  await grip.hover();
  // viewAtRest waits until the offsets hold still; the release is compared with these.
  const aimedAt = await viewAtRest(target);
  const aimedScrollers = await scrollersAround(target);
  // Hover already waited for the age to be visible and still.
  const from = await grip.boundingBox();
  if (from === null) throw new Error("the dragged row's age is not drawn");
  // The view is at rest above, so the target's box read now is where the drop lands.
  const to = await target.boundingBox();
  if (to === null) throw new Error("the row dragged onto is not drawn");
  const x = from.x + from.width / 2 + 10;
  const y = to.y + to.height / 2;
  await page.mouse.down();
  await page.mouse.move(x, from.y + from.height / 2);
  await page.mouse.move(x, y, { steps: 24 });
  // viewAtRest already waits for stable offsets; compare these with the settled aim.
  const releasedAt = await viewAtRest(target, aimedAt);
  if (releasedAt !== aimedAt) {
    const releasedScrollers = await scrollersAround(target);
    throw new Error(
      `the view scrolled under the drop: the pointer moved to ${x},${y}; aimed at ${aimedAt}, ` +
        `released at ${releasedAt}; scrollers at the aim: ${aimedScrollers}; ` +
        `scrollers at the release: ${releasedScrollers}`
    );
  }
  await page.mouse.up();
}

/** Every PATCH of an issue the page sends, by path, in order. */
function recordPatches(page: Page): string[] {
  const patches: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (request.method() === "PATCH" && path.startsWith("/api/v1/issues/")) patches.push(path);
  });
  return patches;
}

/** Holds what a move of a1 into the gap leaves once its saves have ended: the list read again
 *  from the server, and the server's own first page, show b1, a1, b2; A's board keeps A's order,
 *  a1 first in its column; and B's board shows no issue of A. */
async function expectMovedIntoGap(page: Page, seed: IssuesListSeed): Promise<void> {
  await page.goto("/issues");
  expect(await topRows(page, 3), "the list read again from the server").toEqual([
    seed.b1,
    seed.a1,
    seed.b2,
  ]);
  const first = await listIssuesV2(
    { ...listQuery({}), offset: 0 },
    { via: page.context().request }
  );
  expect((first.items ?? []).slice(0, 3).map((issue) => issue.key)).toEqual([
    seed.b1,
    seed.a1,
    seed.b2,
  ]);

  const ownOrder = (await listIssues(LIST_PROJECTS.a))
    .filter((issue) => issue.status === "todo")
    .map((issue) => issue.key);
  expect(ownOrder[0], "A's own order still starts with a1").toBe(seed.a1);
  await page.goto(`/projects/${LIST_PROJECTS.a}`);
  await page.getByRole("button", { name: "Board" }).click();
  const todo = page.getByRole("region", { name: "Todo" }).getByRole("article");
  for (const [at, key] of ownOrder.slice(0, 5).entries()) {
    await expect(todo.nth(at), "A's board keeps A's order").toHaveAccessibleName(
      new RegExp(`^${key} `)
    );
  }

  await page.goto(`/projects/${LIST_PROJECTS.b}`);
  await page.getByRole("button", { name: "Board" }).click();
  const board = page.getByRole("region", { name: "Project board" });
  await expect(board.getByRole("article", { name: new RegExp(`^${seed.b1} `) })).toBeVisible();
  await expect(
    board.getByRole("article", { name: new RegExp(`^${LIST_PROJECTS.a}-`) }),
    "B's board shows no issue of A"
  ).toHaveCount(0);
}

// SLOW(>=2s): six moves, each PATCH held 2 s, and the list and both boards read after each step.
test("a1 of A moves between b1 and b2 of B by Shift+J, Shift+K and drag, shown there while the PATCH is held, and a drag onto stale neighbours is refused, put back and said", async ({
  page,
}) => {
  test.setTimeout(4 * 60_000);
  const seed = await seedIssuesList();
  const { a1, b1, b2 } = seed;
  const held = await holdIssuePatches(page, a1, { holdMs: MOVE_HOLD_MS });
  // Each save is held 2 s and no longer: the row lets them go from the start.
  held.release();
  // The list's live events, relayed both ways until step 3 holds what the server sends.
  let holdingEvents = false;
  const heldEvents: string[] = [];
  let sockets = 0;
  await page.routeWebSocket(isLiveSocketUrl, (route) => {
    sockets += 1;
    const server = route.connectToServer();
    route.onMessage((message) => server.send(message));
    server.onMessage((message) => {
      if (holdingEvents) heldEvents.push(String(message));
      else route.send(message);
    });
  });

  await test.step("step 1: Shift+J and Shift+K put a1 between b1 and b2, shown while the PATCH is held", async () => {
    await page.goto("/issues");
    const start = await topRows(page, 4);
    // What decides this row's scope: the board order starts a1, b1, b2.
    expect(start.slice(0, 3), "the seed's first rows").toEqual([a1, b1, b2]);
    const row = listRow(page, a1);
    await row.focus();
    await expect(row).toBeFocused();
    await page.keyboard.press("Shift+J");
    await expectShownWhileHeld(page, held, 0, { rank: { after: b1, before: b2 } }, [b1, a1, b2]);
    // On past b2 and back into the gap, each press acting on the focused row.
    await expect(row).toBeFocused();
    await page.keyboard.press("Shift+J");
    await expect.poll(() => drawnTop(page, 4)).toEqual([b1, b2, a1, start[3]]);
    await expect(row).toBeFocused();
    await page.keyboard.press("Shift+K");
    await expect.poll(() => drawnTop(page, 3)).toEqual([b1, a1, b2]);
    await savesEnded(page, held);
    expect(held.forwarded.at(-1), "the last move names b1 and b2").toEqual({
      rank: { after: b1, before: b2 },
    });
    await expectMovedIntoGap(page, seed);
  });

  await test.step("step 2: a1 put back, then dragged between b1 and b2", async () => {
    await page.goto("/issues");
    const row = listRow(page, a1);
    await row.focus();
    await page.keyboard.press("Shift+K");
    await expect.poll(() => drawnTop(page, 3)).toEqual([a1, b1, b2]);
    await savesEnded(page, held);
    expect(held.forwarded.at(-1), "a1 put back before b1").toEqual({ rank: { before: b1 } });

    const from = held.sent.length;
    await dragRow(page, row, listRow(page, b1));
    await expectShownWhileHeld(page, held, from, { rank: { after: b1, before: b2 } }, [b1, a1, b2]);
    await savesEnded(page, held);
    await expectMovedIntoGap(page, seed);
  });

  await test.step("step 3: a drag onto neighbours another session reordered is refused, put back and said", async () => {
    await page.goto("/issues");
    expect(sockets, "the route took the list's live socket").toBeGreaterThan(0);
    const row = listRow(page, a1);
    await row.focus();
    await page.keyboard.press("Shift+K");
    await expect.poll(() => drawnTop(page, 3)).toEqual([a1, b1, b2]);
    await savesEnded(page, held);

    holdingEvents = true;
    await patchIssue(b2, { rank: { before: b1 } });
    await expect
      .poll(() => heldEvents.some((frame) => frame.includes(b2)), {
        message: "the server sent b2's move, which the route holds",
      })
      .toBe(true);
    // The list's shown neighbours are now out of the server's order.
    expect(await topRows(page, 3)).toEqual([a1, b1, b2]);

    const from = held.sent.length;
    const answered = page.waitForResponse(
      (response) =>
        response.request().method() === "PATCH" &&
        new URL(response.url()).pathname === `/api/v1/issues/${a1}`
    );
    await dragRow(page, row, listRow(page, b1));
    // The drag sends the shown b1 and b2, and shows a1 between them until the answer.
    await expectShownWhileHeld(page, held, from, { rank: { after: b1, before: b2 } }, [b1, a1, b2]);
    const refusal = await answered;
    expect(refusal.status()).toBe(400);
    expect(await refusal.text()).toContain("rank neighbors are not ordered");
    await expect
      .poll(() => drawnTop(page, 1), { message: "a1 back in its first place" })
      .toEqual([a1]);
    await expect(page.getByRole("alert").filter({ hasText: staleBoardMessage })).toBeVisible();
  });
});

// SLOW(>=2s): the seed writes 350 issues through the API at 8 writes in flight.
test("in the order by priority neither Shift+J nor a drag sends a PATCH", async ({ page }) => {
  await seedIssuesList();
  const patches = recordPatches(page);
  await page.goto("/issues?sort=priority");
  const before = await topRows(page, 3);
  const [first, second] = before;
  if (first === undefined || second === undefined) throw new Error("the list drew fewer rows");
  await listRow(page, first).focus();
  await page.keyboard.press("Shift+J");
  await dragRow(page, listRow(page, first), listRow(page, second));
  expect(await topRows(page, 3)).toEqual(before);

  // The witness: in the board order a move does send, and its PATCH is the first the page sent,
  // so neither of the two above sent one.
  await pickListControl(page, "Sort by", "Board order");
  const [moved] = await topRows(page, 1);
  if (moved === undefined) throw new Error("the list drew no row");
  await listRow(page, moved).focus();
  const witness = page.waitForRequest((request) => request.method() === "PATCH");
  await page.keyboard.press("Shift+J");
  await witness;
  expect(patches).toEqual([`/api/v1/issues/${moved}`]);
});

// SLOW(>=2s): the seed writes 350 issues through the API at 8 writes in flight.
test("grouped by status, Shift+J on a group's last row and a drag onto another group's row send no PATCH", async ({
  page,
}) => {
  await seedIssuesList();
  const patches = recordPatches(page);
  // Tall enough to draw the whole triage group, its last row and the next group's first.
  await page.setViewportSize({ height: 1800, width: 1440 });
  await page.goto("/issues?group=status");
  // A real row must be ready before the same drawn-order stability check can mean anything.
  await expect(listRows(page).first()).toBeVisible();
  const entries = await settledValue("the list's drawn rows", () => drawnEntries(page));
  const second = entries.findIndex((entry, at) => at > 0 && entry.startsWith("group:"));
  const last = entries[second - 1];
  const other = entries[second + 1];
  const [head, , firstRow] = entries;
  if (
    second === -1 ||
    head?.startsWith("group:") !== true ||
    last?.startsWith("row:") !== true ||
    other?.startsWith("row:") !== true ||
    firstRow?.startsWith("row:") !== true ||
    firstRow === last
  ) {
    throw new Error(`the list drew no two groups of two rows: ${entries.slice(0, 8).join(", ")}`);
  }
  const lastKey = last.slice(4);
  await listRow(page, lastKey).focus();
  await page.keyboard.press("Shift+J");
  await dragRow(page, listRow(page, lastKey), listRow(page, other.slice(4)));
  // `entries` was read at the list's top; the drag centred the target, so the list goes back to
  // its top and the drawn window read now is the same one.
  await scrollListToTop(page);
  expect(await settledValue("the list's drawn rows", () => drawnEntries(page))).toEqual(entries);

  // The witness: a move inside the first group sends, and its PATCH is the first the page sent.
  const inside = firstRow.slice(4);
  await listRow(page, inside).focus();
  const witness = page.waitForRequest((request) => request.method() === "PATCH");
  await page.keyboard.press("Shift+J");
  await witness;
  expect(patches).toEqual([`/api/v1/issues/${inside}`]);
});

// SLOW(>=2s): the seed writes 350 issues, and the list is scrolled into its second page.
test("Shift+J on the last row of a page places the row first in the next page", async ({
  page,
}) => {
  await seedIssuesList();
  const reads = watchListReads(page);
  await page.goto("/issues");
  await readList(page, reads, 102);
  const list = reads.all[0]?.list;
  if (list === undefined) throw new Error("the list read nothing");
  const pageOne = reads.newest(list, 0)?.page?.items ?? [];
  // The second page's own rows: its answer's first row, the last row of the first, is apart.
  const pageTwo = reads.newest(list, 1)?.page?.items ?? [];
  const last = pageOne[99]?.key;
  const next = pageTwo[0]?.key;
  const after = pageTwo[1]?.key;
  if (last === undefined || next === undefined || after === undefined) {
    throw new Error("the list holds no two full pages");
  }
  const row = listRow(page, last);
  await row.scrollIntoViewIfNeeded();
  await row.focus();
  const patch = page.waitForRequest(
    (request) =>
      request.method() === "PATCH" && new URL(request.url()).pathname === `/api/v1/issues/${last}`
  );
  await page.keyboard.press("Shift+J");
  expect((await patch).postDataJSON()).toEqual({ rank: { after: next, before: after } });
  await expect
    .poll(async () => {
      const keys = rowKeys(await drawnEntries(page));
      const lastAt = keys.indexOf(last);
      const nextAt = keys.indexOf(next);
      return lastAt !== -1 && nextAt !== -1 ? lastAt - nextAt : undefined;
    })
    .toBe(1);
  // After the answer the second page, read again, starts with the row after the row it
  // overlaps, as the server's page by offset does.
  await expect
    .poll(() => reads.newest(list, 1)?.page?.items?.[0]?.key, {
      message: "the list's second page read again after the move",
    })
    .toBe(last);
  const server = await listIssuesV2(
    { ...listQuery({}), offset: 100 },
    { via: page.context().request }
  );
  expect(server.items?.[0]?.key).toBe(last);
});
