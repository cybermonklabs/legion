/** @stack real the outliner's move keys on the conversation tree, with a keyboard at 1440 px and
 *  with the bullet's menu by touch at 390 px: Alt+Shift+Arrow (⌘+Shift+Arrow on a Mac) moves the
 *  selected row, or the row being written, one place up or down, and the menu's Move up and Move
 *  down do the same, also on a line still being written; the moved row and the row it passes
 *  change places once, in the first paint after the act, and not again when the answer comes, and
 *  the rows outside the pair stand still; the server holds the order after a reload and a second
 *  reader reads it; one Undo takes a move back; where the row cannot move the key is the field's;
 *  a refused move, a reload before the answer and an offline page keep the order and the words */

import type { Browser, BrowserContextOptions, Route } from "@playwright/test";
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { outage } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { type StillFrame, stepFaults, stillFaults, takeFrames, watchRow } from "./tree-still";
import { signIn } from "./users";

const PROJECT = "MOVES";
const FIRST = "The first row.";
const SECOND = "The second row.";
const THIRD = "The third row.";
const FOURTH = "The fourth row.";
const IN_ORDER = [FIRST, SECOND, THIRD, FOURTH];
const SECOND_DOWN = [FIRST, THIRD, SECOND, FOURTH];
const SECOND_UP = [SECOND, FIRST, THIRD, FOURTH];

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly text?: string;
  readonly parent?: { readonly id: string } | null;
}

/** An issue and the row ids of its four posts, in order. */
interface Rows {
  readonly key: string;
  readonly ids: readonly [string, string, string, string];
}

interface Way {
  readonly name: string;
  readonly touch: boolean;
  readonly viewport: { readonly width: number; readonly height: number };
}

const KEYBOARD: Way = { name: "keyboard", touch: false, viewport: { height: 900, width: 1440 } };
const TOUCH: Way = { name: "touch", touch: true, viewport: { height: 844, width: 390 } };

declare global {
  interface Window {
    /** When the page heard the first move key, or the first press on a menu item, since `markAct`. */
    actAt?: number;
    /** Each arrow key the page heard since `heardArrows`, and whether something took it. */
    arrows?: { readonly key: string; readonly taken: boolean }[];
  }
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outliner's move keys" });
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

const treePath = (key: string) => `/issues/${key}/conversation?conversation=tree`;

async function fourRows(page: Page, title: string): Promise<Rows> {
  const key = await newIssue(title);
  const ids: string[] = [];
  for (const words of IN_ORDER) ids.push(`comment/${await comment(key, words)}`);
  await page.goto(treePath(key));
  await expect(rowOf(page, ids[3] ?? "")).toBeVisible();
  return { ids: ids as unknown as Rows["ids"], key };
}

function rowOf(page: Page, id: string): Locator {
  return page.locator(`[data-tree-row="${id}"]`);
}

/** The words of each drawn row: the field's while it is open, else the drawn words without the
 *  line that says they are not saved yet. */
function drawnWords(page: Page): Promise<readonly string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')].map((row) => {
      const box = row.querySelector<HTMLTextAreaElement>("textarea:not([data-tree-negative])");
      const words = row.querySelector("[data-tree-words]")?.cloneNode(true);
      if (!(words instanceof HTMLElement)) return box?.value ?? "";
      for (const note of words.querySelectorAll("[data-tree-unsaved]")) note.remove();
      return box?.value ?? words.textContent?.trim() ?? "";
    })
  );
}

/** The key held with Shift and an arrow to move a row on this page: ⌘ on a Mac, Alt elsewhere. */
async function moveKey(page: Page, arrow: "ArrowUp" | "ArrowDown"): Promise<string> {
  const mac = await page.evaluate(() => navigator.userAgent.includes("Mac"));
  return `${mac ? "Meta" : "Alt"}+Shift+${arrow}`;
}

function topOf(page: Page, id: string): Promise<number> {
  return rowOf(page, id).evaluate((element) => element.getBoundingClientRect().top);
}

/** Selects the row with a click on its words. */
async function selectRow(page: Page, id: string): Promise<void> {
  await rowOf(page, id).locator("[data-tree-words]").click();
  await expect(rowOf(page, id)).toHaveAttribute("aria-selected", "true");
}

/** Opens the row's words to edit with the keyboard, with the caret `at` letters in. */
async function caretIn(page: Page, id: string, at: number): Promise<Locator> {
  await selectRow(page, id);
  await page.keyboard.press("e");
  const editor = page.locator(`[data-tree-editor="${id}"]`);
  await expect(editor).toBeFocused();
  await page.keyboard.press("Home");
  for (let step = 0; step < at; step += 1) await page.keyboard.press("ArrowRight");
  await expect.poll(() => caretOf(editor)).toEqual([at, at]);
  return editor;
}

function caretOf(editor: Locator): Promise<readonly [number, number]> {
  return editor.evaluate((box: HTMLTextAreaElement) => [box.selectionStart, box.selectionEnd]);
}

/** From now on the page keeps the time of the first move key, or press on a menu item, it hears. */
async function markAct(page: Page): Promise<void> {
  await page.evaluate(() => {
    delete window.actAt;
    const mark = () => {
      window.actAt ??= performance.now();
    };
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.shiftKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) mark();
      },
      { capture: true }
    );
    window.addEventListener(
      "click",
      (event) => {
        if (event.target instanceof Element && event.target.closest("[data-tree-menu-act]")) {
          mark();
        }
      },
      { capture: true }
    );
  });
}

/** From now on the page keeps each arrow key it hears and whether the tree took it, read once the
 *  key has gone through the whole page. */
async function heardArrows(page: Page): Promise<void> {
  await page.evaluate(() => {
    window.arrows = [];
    window.addEventListener("keydown", (event) => {
      if (event.key.startsWith("Arrow")) {
        window.arrows?.push({ key: event.key, taken: event.defaultPrevented });
      }
    });
  });
}

function arrowsHeard(page: Page) {
  return page.evaluate(() => window.arrows ?? []);
}

/** Counts each node operations request the page sends from now on. */
function countMoves(page: Page): { readonly sent: () => number } {
  let sent = 0;
  page.on("request", (request) => {
    if (request.method() === "POST" && request.url().endsWith("/node-operations")) sent += 1;
  });
  return { sent: () => sent };
}

/** Waits until each named watch has read a frame, so its reading holds the page before the act. */
async function watching(page: Page, ...names: readonly string[]): Promise<void> {
  await page.waitForFunction(
    (names) => names.every((name) => (window.stillFrames?.[name]?.length ?? 0) > 0),
    names
  );
}

/** Two rows that change places, the upper one and the lower one, the row drawn after the pair
 *  (which gives the lower row's height with its gap), and the rows that must stand still. */
interface Pair {
  readonly upper: string;
  readonly lower: string;
  readonly next: string;
  readonly still: readonly string[];
}

/** Reads the place of each row of the pair and of the still rows, and watches each from now on. */
async function watchPair(page: Page, pair: Pair): Promise<ReadonlyMap<string, number>> {
  const places = new Map<string, number>();
  for (const id of [pair.upper, pair.lower, pair.next, ...pair.still]) {
    places.set(id, await topOf(page, id));
  }
  for (const id of [pair.upper, pair.lower, ...pair.still]) {
    await watchRow(page, `[data-tree-row="${id}"]`, { name: id });
  }
  await watching(page, pair.upper, pair.lower, ...pair.still);
  return places;
}

/** The frame a watched row first stands 1 px or more from its place in. */
function firstMoved(frames: readonly StillFrame[], before: number): number {
  return frames.findIndex(({ place }) => place !== null && Math.abs(place - before) >= 1);
}

/** The faults in the frames read since `watchPair`: the lower row must step once to the upper
 *  row's place, and the upper row once to where the lower row's height puts it, each in a frame
 *  drawn within 200 ms of the act and in no other; every still row stands still throughout. */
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
      faults.push(`${id}: first drawn moved ${Math.round(painted)} ms after the act`);
  }
  for (const id of pair.still) {
    faults.push(...stillFaults(await takeFrames(page, id), at(id)).map((f) => `${id}: ${f}`));
  }
  return faults;
}

async function secondReader(browser: Browser, way: Way, key: string): Promise<readonly string[]> {
  const options: BrowserContextOptions = {
    hasTouch: way.touch,
    isMobile: way.touch,
    viewport: way.viewport,
  };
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

test.describe("with a keyboard", () => {
  test.use({ viewport: KEYBOARD.viewport });

  // SLOW(>=2s): a move, its undo and a second move through the server, a reload and a second browser.
  test("move-keys-selected: the key moves the selected row past the row below in the first paint, the pair changes places once and the other rows stand still; one u takes it back; the server holds the order after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Move a selected row");
    const [one, two, three, four] = ids;
    const down = await moveKey(page, "ArrowDown");
    await selectRow(page, two);
    const pair = { lower: three, next: four, still: [one, four], upper: two };
    const places = await watchPair(page, pair);
    await markAct(page);
    await page.keyboard.press(down);
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_DOWN);
    await page.waitForTimeout(1000);
    expect(await pairFaults(page, pair, places), "the pair changes places once").toEqual([]);
    await expect(rowOf(page, two), "the moved row keeps the focus").toBeFocused();

    await page.keyboard.press("u");
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(IN_ORDER);
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);

    await selectRow(page, two);
    await page.keyboard.press(down);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_DOWN);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    expect(await secondReader(browser, KEYBOARD, key)).toEqual(SECOND_DOWN);
  });

  // SLOW(>=2s): a move through the server from an open field, then keys the field keeps, and a reload.
  test("move-keys-writing: in the field of a row the key moves the row past the row above in the first paint with the field, its words and caret; at the first row, and with Ctrl+Shift, the key is the field's and nothing moves or is sent", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Move the row being written");
    const [one, two, three, four] = ids;
    const up = await moveKey(page, "ArrowUp");
    const editor = await caretIn(page, two, 4);
    const pair = { lower: two, next: three, still: [three, four], upper: one };
    const places = await watchPair(page, pair);
    await markAct(page);
    await page.keyboard.press(up);
    await expect(editor, "the field keeps the focus").toBeFocused();
    expect(await caretOf(editor)).toEqual([4, 4]);
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_UP);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_UP);
    await page.waitForTimeout(1000);
    expect(await pairFaults(page, pair, places), "the pair changes places once").toEqual([]);
    await expect(editor).toBeFocused();
    expect(await caretOf(editor), "the caret stands where it stood").toEqual([4, 4]);

    const moves = countMoves(page);
    await heardArrows(page);
    await page.keyboard.press(up);
    await page.keyboard.press("Control+Shift+ArrowDown");
    await page.waitForTimeout(500);
    expect(await arrowsHeard(page), "the field keeps both keys").toEqual([
      { key: "ArrowUp", taken: false },
      { key: "ArrowDown", taken: false },
    ]);
    const [start, end] = await caretOf(editor);
    expect(end, "Ctrl+Shift+Down selects words in the field").toBeGreaterThan(start);
    expect(moves.sent()).toBe(0);
    expect(await drawnWords(page)).toEqual(SECOND_UP);
    await page.keyboard.press("Escape");
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_UP);
    expect(await storedWords(key)).toEqual(SECOND_UP);
  });
});

test.describe("with touch", () => {
  test.use({ hasTouch: true, isMobile: true, viewport: TOUCH.viewport });

  // SLOW(>=2s): a move through the server from the menu, a reload and a second browser.
  test("move-menu-touch: Move down in a row's bullet menu moves it past the row below in the first paint, the pair changes places once and the other rows stand still; the server holds the order after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Move a row from its menu");
    const [one, two, three, four] = ids;
    const pair = { lower: three, next: four, still: [one, four], upper: two };
    await rowOf(page, two).locator("[data-tree-bullet]").tap();
    const moveDown = page.getByRole("menuitem", { name: /^Move down/ });
    await expect(moveDown).toBeVisible();
    await expect(page.getByRole("menuitem", { name: /^Move up/ })).toBeVisible();
    const places = await watchPair(page, pair);
    await markAct(page);
    await moveDown.tap();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(SECOND_DOWN);
    await page.waitForTimeout(1000);
    expect(await pairFaults(page, pair, places), "the pair changes places once").toEqual([]);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    expect(await secondReader(browser, TOUCH, key)).toEqual(SECOND_DOWN);
  });

  // SLOW(>=2s): a new row written, moved and indented from its menu, then made through the server.
  test("move-menu-line-touch: a new row still being written moves up and indents from its bullet's menu, keeps its words and the caret, and is made where it was left", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Move a new row from its menu");
    const [, two, three] = ids;
    const words = page.locator(`[data-tree-row="${three}"]`).getByText(THIRD);
    const box = await words.boundingBox();
    if (box === null) throw new Error("the third row's words are not drawn");
    await page.touchscreen.tap(box.x + box.width - 2, box.y + box.height / 2);
    const editor = page.locator(`[data-tree-editor="${three}"]`);
    await expect(editor).toBeFocused();
    await page.keyboard.press("End");
    await page.keyboard.press("Enter");
    const field = page.locator("[data-tree-line] textarea");
    await expect(field).toBeFocused();
    await page.keyboard.type("A new row.");
    const line = page.locator("[data-tree-line]");
    await line.locator("[data-tree-bullet]").tap();
    await page.getByRole("menuitem", { name: /^Move up/ }).tap();
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, SECOND, "A new row.", THIRD, FOURTH]);
    await expect(field, "the field gets the focus back").toBeFocused();
    expect(await caretOf(field)).toEqual(["A new row.".length, "A new row.".length]);
    await line.locator("[data-tree-bullet]").tap();
    await page.getByRole("menuitem", { name: /^Indent/ }).tap();
    await expect(line).toHaveAttribute("data-tree-parent", two);
    await expect(field).toBeFocused();
    await page.keyboard.press("Escape");
    await expect
      .poll(
        async () => (await storedPosts(key)).map((node) => [node.text, node.parent?.id ?? null]),
        {
          timeout: 20_000,
        }
      )
      .toContainEqual(["A new row.", two.replace("comment/", "")]);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, SECOND, "A new row.", THIRD, FOURTH]);
  });
});

test.describe("when a move fails", () => {
  test.use({ viewport: KEYBOARD.viewport });

  // SLOW(>=2s): a refused move, the words saved after it, and a reload.
  test("move-keys-refused: the row moves before the answer; a refusal puts it back, and its field keeps the words typed, the focus and the caret; the words are saved when the field is left", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "A refused move");
    const two = ids[1];
    const held: Route[] = [];
    const refuse = (route: Route) =>
      route.fulfill({
        body: JSON.stringify({ code: "FORBIDDEN", error: "This row stays." }),
        contentType: "application/json",
        status: 403,
      });
    await page.route("**/node-operations", (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      if (held.length > 0) return refuse(route);
      held.push(route);
      return undefined;
    });
    const editor = await caretIn(page, two, 0);
    await page.keyboard.press("End");
    await page.keyboard.type(" More");
    await page.keyboard.press(await moveKey(page, "ArrowUp"));
    await expect.poll(() => held.length).toBe(1);
    expect(await drawnWords(page), "the row moved before the answer").toEqual([
      `${SECOND} More`,
      FIRST,
      THIRD,
      FOURTH,
    ]);
    const first = held[0];
    if (first) await refuse(first);
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, `${SECOND} More`, THIRD, FOURTH]);
    await page.waitForTimeout(500);
    expect(await drawnWords(page)).toEqual([FIRST, `${SECOND} More`, THIRD, FOURTH]);
    await expect(editor).toBeFocused();
    await expect(editor).toHaveValue(`${SECOND} More`);
    expect(await caretOf(editor)).toEqual([SECOND.length + 5, SECOND.length + 5]);
    await page.keyboard.press("Escape");
    await expect
      .poll(() => storedWords(key), { timeout: 20_000 })
      .toEqual([FIRST, `${SECOND} More`, THIRD, FOURTH]);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, `${SECOND} More`, THIRD, FOURTH]);
  });

  // SLOW(>=2s): two page loads; a move held unanswered, a reload, and the kept move sent again.
  test("move-keys-reload: a reload while the move gets no answer sends it again, and the server and the page hold the new order", async ({
    page,
  }) => {
    test.slow();
    const { ids, key } = await fourRows(page, "Reload before a move is answered");
    const held: string[] = [];
    await page.route("**/node-operations", (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      held.push(route.request().url());
      return undefined;
    });
    await selectRow(page, ids[1]);
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => held.length).toBeGreaterThan(0);
    expect(await drawnWords(page), "the row moved before any answer").toEqual(SECOND_DOWN);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect.poll(() => storedWords(key), { timeout: 40_000 }).toEqual(SECOND_DOWN);
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
  });

  // SLOW(>=2s): an offline page, then its move tried again.
  test("move-keys-offline: offline, the moved row stays where the key put it and nothing reaches the server; online again, the move is saved and no row goes back", async ({
    page,
  }) => {
    test.slow();
    const { ids, key } = await fourRows(page, "A move made offline");
    const down = await outage(page, "**/node-operations", "POST");
    await page.context().setOffline(true);
    await selectRow(page, ids[1]);
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
    await page.waitForTimeout(3000);
    expect(await drawnWords(page), "the row stays where the key put it").toEqual(SECOND_DOWN);
    expect(await storedWords(key), "nothing reached the server").toEqual(IN_ORDER);
    await page.context().setOffline(false);
    down.end();
    await expect.poll(() => storedWords(key), { timeout: 60_000 }).toEqual(SECOND_DOWN);
    expect(await drawnWords(page)).toEqual(SECOND_DOWN);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(SECOND_DOWN);
  });
});
