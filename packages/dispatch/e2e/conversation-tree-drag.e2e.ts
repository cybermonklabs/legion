/** @stack real a row of the conversation tree dragged by its bullet with a mouse at 1440 px, and
 *  the bullet by touch at 390 px: while the row is dragged a line shows where it would go; on the
 *  drop the row and the row it passes change places once, in the first paint after the drop, and
 *  the other rows stand still; a drag to the right puts the row under the row above it; the server
 *  holds the order after a reload and a second reader reads it; one u takes a drop back; Escape
 *  ends a drag with nothing moved; a press that does not move opens the bullet's menu; a touch
 *  drag moves nothing and a tap opens the menu */

import type { Browser, BrowserContextOptions, Locator, Page } from "@playwright/test";
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { expect, test } from "./test";
import { type StillFrame, stepFaults, stillFaults, takeFrames, watchRow } from "./tree-still";
import { signIn } from "./users";

const PROJECT = "DRAGS";
const FIRST = "The first row.";
const SECOND = "The second row.";
const THIRD = "The third row.";
const FOURTH = "The fourth row.";
const IN_ORDER = [FIRST, SECOND, THIRD, FOURTH];
const SECOND_DOWN = [FIRST, THIRD, SECOND, FOURTH];

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly text?: string;
  readonly parent?: { readonly id: string } | null;
}

interface Rows {
  readonly key: string;
  readonly ids: readonly [string, string, string, string];
}

const WIDE = { height: 900, width: 1440 };
const PHONE = { height: 844, width: 390 };

declare global {
  interface Window {
    actAt?: number;
  }
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outliner's drag by the bullet" });
    made = true;
  }
  return (await createIssue({ project: PROJECT, title })).key;
}

async function comment(key: string, body: string): Promise<string> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/comments`, baseUrl), {
    body: JSON.stringify({ body, under: `dispatch://${key}` }),
    headers: { ...(await userHeaders("alice")), "Content-Type": "application/json" },
    method: "POST",
  });
  expect(response.ok, `a comment: ${await response.clone().text()}`).toBe(true);
  return ((await response.json()) as { readonly id: string }).id;
}

async function storedPosts(key: string): Promise<readonly ReadNode[]> {
  const response = await fetch(new URL(`/api/v2/issues/${key}/tree?view=conversation`, baseUrl), {
    headers: await userHeaders("alice"),
  });
  expect(response.status, `the conversation read: ${await response.clone().text()}`).toBe(200);
  const { nodes } = (await response.json()) as { readonly nodes: readonly ReadNode[] };
  return nodes.filter((node) => node.kind === "comment" && node.state === "live");
}

async function storedWords(key: string): Promise<readonly string[]> {
  return (await storedPosts(key)).map((node) => node.text ?? "");
}

async function storedUnder(key: string): Promise<readonly (readonly [string, string | null])[]> {
  const posts = await storedPosts(key);
  const words = new Map(posts.map((post) => [post.id, post.text ?? ""]));
  return posts.map((post) => [
    post.text ?? "",
    post.parent == null ? null : (words.get(post.parent.id) ?? null),
  ]);
}

const treePath = (key: string) => `/issues/${key}/conversation?conversation=tree`;

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

async function fourRows(page: Page, title: string): Promise<Rows> {
  const key = await newIssue(title);
  const ids: string[] = [];
  for (const words of IN_ORDER) ids.push(`comment/${await comment(key, words)}`);
  await page.goto(treePath(key));
  await expect(rowOf(page, ids[3] ?? "")).toBeVisible();
  return { ids: ids as unknown as Rows["ids"], key };
}

function drawnWords(page: Page): Promise<readonly string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].map((row) => {
      const words = row.querySelector("[data-tree-words]")?.cloneNode(true);
      if (!(words instanceof HTMLElement)) return "";
      for (const note of words.querySelectorAll("[data-tree-unsaved]")) note.remove();
      return words.textContent?.trim() ?? "";
    })
  );
}

async function box(locator: Locator) {
  const found = await locator.boundingBox();
  if (found === null) throw new Error("the element is not drawn");
  return found;
}

async function bulletAt(
  page: Page,
  id: string
): Promise<{ readonly x: number; readonly y: number }> {
  const found = await box(rowOf(page, id).locator(`[data-tree-bullet="${id}"]`));
  return { x: found.x + found.width / 2, y: found.y + found.height / 2 };
}

const dropLine = (page: Page) => page.locator("[data-tree-drop-line]");

async function treeStep(page: Page): Promise<number> {
  return page
    .getByRole("tree")
    .evaluate((tree) => Number.parseFloat(getComputedStyle(tree).getPropertyValue("--tree-step")));
}

async function markDrop(page: Page): Promise<void> {
  await page.evaluate(() => {
    delete window.actAt;
    window.addEventListener(
      "pointerup",
      () => {
        window.actAt ??= performance.now();
      },
      { capture: true }
    );
  });
}

function countMoves(page: Page): { readonly sent: () => number } {
  let sent = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && request.url().endsWith("/node-operations")) sent += 1;
  });
  return { sent: () => sent };
}

async function holdBullet(
  page: Page,
  id: string
): Promise<{ readonly x: number; readonly y: number }> {
  const at = await bulletAt(page, id);
  await page.mouse.move(at.x, at.y);
  await page.mouse.down();
  await page.mouse.move(at.x, at.y + 6, { steps: 2 });
  return at;
}

async function dragBelow(page: Page, id: string, below: string, right = 0): Promise<void> {
  const at = await holdBullet(page, id);
  const under = await box(rowOf(page, below));
  await page.mouse.move(at.x + right, under.y + under.height - 3, { steps: 8 });
  await expect(dropLine(page), "a line shows where the row would go").toBeVisible();
  await page.mouse.up();
}

interface Pair {
  readonly upper: string;
  readonly lower: string;
  readonly next: string;
  readonly still: readonly string[];
}

async function topOf(page: Page, id: string): Promise<number> {
  return (await box(rowOf(page, id))).y;
}

async function watchPair(page: Page, pair: Pair): Promise<ReadonlyMap<string, number>> {
  const places = new Map<string, number>();
  for (const id of [pair.upper, pair.lower, pair.next, ...pair.still]) {
    places.set(id, await topOf(page, id));
  }
  const names = [pair.upper, pair.lower, ...pair.still];
  for (const id of names) await watchRow(page, `[data-tree-row="${id}"]`, { name: id });
  await page.waitForFunction(
    (names) => names.every((name) => (window.stillFrames?.[name]?.length ?? 0) > 0),
    names
  );
  return places;
}

function firstMoved(frames: readonly StillFrame[], before: number): number {
  return frames.findIndex(({ place }) => place !== null && Math.abs(place - before) >= 1);
}

async function pairFaults(
  page: Page,
  pair: Pair,
  places: ReadonlyMap<string, number>
): Promise<readonly string[]> {
  const at = (id: string) => places.get(id) ?? Number.NaN;
  const actAt = await page.evaluate(() => window.actAt ?? Number.NaN);
  const faults: string[] = [];
  const goes = new Map([
    [pair.upper, at(pair.upper) + at(pair.next) - at(pair.lower)],
    [pair.lower, at(pair.upper)],
  ]);
  for (const [id, to] of goes) {
    const frames = await takeFrames(page, id);
    const step = firstMoved(frames, at(id));
    if (step === -1) {
      faults.push(`${id}: never moved`);
      continue;
    }
    faults.push(
      ...stepFaults(frames, at(id), { at: step, size: to - at(id) }).map((f) => `${id}: ${f}`)
    );
    const painted = (frames[step]?.at ?? Number.NaN) - actAt;
    if (!(painted <= 200))
      faults.push(`${id}: first drawn moved ${Math.round(painted)} ms after the drop`);
  }
  for (const id of pair.still) {
    faults.push(...stillFaults(await takeFrames(page, id), at(id)).map((f) => `${id}: ${f}`));
  }
  return faults;
}

async function secondReader(browser: Browser, key: string): Promise<readonly string[]> {
  const options: BrowserContextOptions = { viewport: WIDE };
  const context = await browser.newContext(options);
  try {
    await signIn(context, "bob");
    const page = await context.newPage();
    await page.goto(new URL(treePath(key), baseUrl).href);
    await expect(page.locator('[role="treeitem"][data-tree-row]')).toHaveCount(IN_ORDER.length);
    return await drawnWords(page);
  } finally {
    await context.close();
  }
}

test.describe("with a mouse", () => {
  test.use({ viewport: WIDE });

  // SLOW(>=2s): a drop, its undo and a second drop through the server, a reload and a second browser.
  test("drag-mouse: a row dragged by its bullet below the row under it changes place with that row once, in the first paint after the drop, and the other rows stand still; no menu opens; one u takes it back; the server holds the order after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Drag a row below the next");
    const [one, two, three, four] = ids;
    const moves = countMoves(page);
    const pair = { lower: three, next: four, still: [one, four], upper: two };
    const places = await watchPair(page, pair);
    await markDrop(page);
    await dragBelow(page, two, three);
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    await expect(dropLine(page), "the line goes with the drop").toHaveCount(0);
    await expect(page.getByRole("menu"), "the drop opens no menu").toHaveCount(0);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_DOWN);
    await page.waitForTimeout(1000);
    expect(await pairFaults(page, pair, places), "the pair changes places once").toEqual([]);
    expect(moves.sent(), "one drop sends one move").toBe(1);

    await page.keyboard.press("u");
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(IN_ORDER);
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);

    await dragBelow(page, two, three);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_DOWN);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    expect(await secondReader(browser, key)).toEqual(SECOND_DOWN);
  });

  // SLOW(>=2s): a drop through the server and a reload.
  test("drag-in: a drag one step to the right below a row puts the dragged row under that row, and the server holds it there after a reload", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Drag a row under another");
    const [, , three, four] = ids;
    const step = await treeStep(page);
    expect(step, "the tree's step is read").toBeGreaterThan(0);
    await dragBelow(page, four, three, step + 2);
    await expect(rowOf(page, four)).toHaveAttribute("aria-level", "2");
    await expect
      .poll(() => storedUnder(key), { timeout: 20_000 })
      .toEqual([
        [FIRST, null],
        [SECOND, null],
        [THIRD, null],
        [FOURTH, THIRD],
      ]);
    await page.reload();
    await expect(rowOf(page, four)).toHaveAttribute("aria-level", "2");
  });

  // SLOW(>=2s): a drag ended by Escape, then a press, with the server read after each.
  test("drag-escape: Escape ends a drag with nothing moved and nothing sent, and a press on the bullet that does not move opens its menu", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "End a drag with Escape");
    const [, two, three] = ids;
    const moves = countMoves(page);
    const at = await holdBullet(page, two);
    const under = await box(rowOf(page, three));
    await page.mouse.move(at.x, under.y + under.height - 3, { steps: 8 });
    await expect(dropLine(page)).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(dropLine(page), "Escape takes the line away").toHaveCount(0);
    await page.mouse.up();
    await page.waitForTimeout(500);
    expect(await drawnWords(page)).toEqual(IN_ORDER);
    expect(await storedWords(key)).toEqual(IN_ORDER);
    expect(moves.sent(), "Escape sends nothing").toBe(0);
    await expect(page.getByRole("menu")).toHaveCount(0);

    await rowOf(page, two).locator(`[data-tree-bullet="${two}"]`).click();
    await expect(page.getByRole("menu"), "a press that does not move opens the menu").toBeVisible();
    expect(moves.sent()).toBe(0);
  });
});

test.describe("with touch", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: PHONE });

  // SLOW(>=2s): a touch drag and a tap, with the server read after them.
  test("drag-touch: a touch drag on a bullet moves nothing and draws no line, and a tap on the bullet opens its menu", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Touch drags nothing");
    const [, two] = ids;
    const moves = countMoves(page);
    const at = await bulletAt(page, two);
    const touch = await page.context().newCDPSession(page);
    await touch.send("Input.dispatchTouchEvent", {
      touchPoints: [{ x: at.x, y: at.y }],
      type: "touchStart",
    });
    for (let step = 1; step <= 8; step += 1) {
      await touch.send("Input.dispatchTouchEvent", {
        touchPoints: [{ x: at.x, y: at.y + step * 8 }],
        type: "touchMove",
      });
    }
    await expect(dropLine(page), "a touch drag draws no line").toHaveCount(0);
    await touch.send("Input.dispatchTouchEvent", { touchPoints: [], type: "touchEnd" });
    await page.waitForTimeout(500);
    expect(await drawnWords(page)).toEqual(IN_ORDER);
    expect(moves.sent(), "a touch drag sends no move").toBe(0);
    expect(await storedWords(key)).toEqual(IN_ORDER);

    await rowOf(page, two).locator(`[data-tree-bullet="${two}"]`).tap();
    await expect(page.getByRole("menu"), "a tap opens the menu").toBeVisible();
  });
});
