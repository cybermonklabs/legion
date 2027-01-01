/** @stack real the outliner's keys on several rows of the conversation tree, with a keyboard at
 *  1440 px: Shift+ArrowDown and Shift+ArrowUp take in the next row with the selected one, each with
 *  the ground of the selected row, and Escape keeps only the first; the move keys, Tab and
 *  Shift+Tab move all of them in one write, drawn in the first paint after the key while the rows
 *  outside stand still, and one Undo takes the move back in one write; Delete deletes each of them,
 *  a row the server refuses stays with the refusal under its words, and one Undo brings back the
 *  rest; the server holds each result after a reload and a second reader reads it; a refused or
 *  offline move keeps the order */

import type { Browser, Route } from "@playwright/test";
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { outage } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { type StillFrame, stepFaults, stillFaults, takeFrames, watchRow } from "./tree-still";
import { signIn } from "./users";

const PROJECT = "SEVERAL";
const FIRST = "The first row.";
const SECOND = "The second row.";
const THIRD = "The third row.";
const FOURTH = "The fourth row.";
const IN_ORDER = [FIRST, SECOND, THIRD, FOURTH];
const PAIR_DOWN = [THIRD, FIRST, SECOND, FOURTH];
const REFUSAL = "Only its author may delete it.";
/** The states of a row that is deleted, drawn or not. */
const REMOVED = ["gone", "rejected", "withdrawn", "deleted"];
const VIEWPORT = { height: 900, width: 1440 };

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

declare global {
  interface Window {
    /** When the page heard the first move key since `markAct`. */
    actAt?: number;
  }
}

let made = false;

test.beforeEach(() => {
  made = false;
});

test.use({ viewport: VIEWPORT });

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outliner's keys on several rows" });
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

/** The words of each stored post, with the words of the post it stands under, if any. */
async function storedUnder(key: string): Promise<readonly (readonly [string, string | null])[]> {
  const posts = await storedPosts(key);
  const words = new Map(posts.map((post) => [post.id, post.text ?? ""]));
  return posts.map((post) => [
    post.text ?? "",
    post.parent == null ? null : (words.get(post.parent.id) ?? null),
  ]);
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

/** The drawn words of each row that is not deleted, without the line that says they are not saved
 *  yet. */
function drawnWords(page: Page): Promise<readonly string[]> {
  return page.evaluate(
    (removed) =>
      [...document.querySelectorAll<HTMLElement>('[role="treeitem"][data-tree-row]')]
        .filter((row) => !removed.includes(row.getAttribute("data-tree-state") ?? ""))
        .map((row) => {
          const words = row.querySelector("[data-tree-words]")?.cloneNode(true);
          if (!(words instanceof HTMLElement)) return "";
          for (const note of words.querySelectorAll("[data-tree-unsaved]")) note.remove();
          return words.textContent?.trim() ?? "";
        }),
    REMOVED
  );
}

/** The state the row is drawn in, or "gone" when it is not drawn. */
function stateOf(page: Page, id: string): Promise<string> {
  return rowOf(page, id).evaluateAll((rows) =>
    rows[0] === undefined ? "gone" : (rows[0].getAttribute("data-tree-state") ?? "")
  );
}

/** The ids of the rows the tree marks as selected, in the drawn order. */
function takenRows(page: Page): Promise<readonly string[]> {
  return page.evaluate(() =>
    [...document.querySelectorAll<HTMLElement>('[role="treeitem"][aria-selected="true"]')].map(
      (row) => row.getAttribute("data-tree-row") ?? ""
    )
  );
}

function groundOf(page: Page, id: string): Promise<string> {
  return rowOf(page, id).evaluate((row) => getComputedStyle(row).backgroundColor);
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

/** Selects the row `first` and takes in the rows up to `last` with Shift+ArrowDown. */
async function takeRows(page: Page, ids: readonly string[], first: number, last: number) {
  await selectRow(page, ids[first] ?? "");
  for (let at = first; at < last; at += 1) await page.keyboard.press("Shift+ArrowDown");
  await expect.poll(() => takenRows(page)).toEqual(ids.slice(first, last + 1));
}

/** From now on the page keeps the time of the first move key it hears. */
async function markAct(page: Page): Promise<void> {
  await page.evaluate(() => {
    delete window.actAt;
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.shiftKey && (event.key === "ArrowUp" || event.key === "ArrowDown")) {
          window.actAt ??= performance.now();
        }
      },
      { capture: true }
    );
  });
}

/** Counts each request the page sends from now on with this method to a path that ends so. */
function countRequests(page: Page, method: string, end: RegExp): { readonly sent: () => number } {
  let sent = 0;
  page.on("request", (request) => {
    if (request.method() === method && end.test(new URL(request.url()).pathname)) sent += 1;
  });
  return { sent: () => sent };
}

/** The rows that move and the place each goes to, and the rows that must stand still. */
interface Block {
  readonly goes: ReadonlyMap<string, number>;
  readonly still: readonly string[];
}

/** The rows a move takes, and the place each row stood in before it. */
interface WatchedBlock {
  readonly block: Block;
  readonly places: ReadonlyMap<string, number>;
}

/** Reads the place of each row and watches the moving and the still rows from now on. */
async function watchBlock(
  page: Page,
  ids: readonly string[],
  block: (places: ReadonlyMap<string, number>) => Block
): Promise<WatchedBlock> {
  const places = new Map<string, number>();
  for (const id of ids) places.set(id, await topOf(page, id));
  const read = block(places);
  const names = [...read.goes.keys(), ...read.still];
  for (const name of names) await watchRow(page, `[data-tree-row="${name}"]`, { name });
  await page.waitForFunction(
    (names) => names.every((name) => (window.stillFrames?.[name]?.length ?? 0) > 0),
    names
  );
  return { block: read, places };
}

function firstMoved(frames: readonly StillFrame[], before: number): number {
  return frames.findIndex(({ place }) => place !== null && Math.abs(place - before) >= 1);
}

/** The faults in the frames read since `watchBlock`: each moving row steps once to its place, in
 *  a frame drawn within 200 ms of the act and in no other; every still row stands still. */
async function blockFaults(
  page: Page,
  { block, places }: WatchedBlock
): Promise<readonly string[]> {
  const at = (id: string) => places.get(id) ?? Number.NaN;
  const actAt = await page.evaluate(() => window.actAt ?? Number.NaN);
  const faults: string[] = [];
  for (const [id, to] of block.goes) {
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
  for (const id of block.still) {
    faults.push(...stillFaults(await takeFrames(page, id), at(id)).map((f) => `${id}: ${f}`));
  }
  return faults;
}

async function secondReader(
  browser: Browser,
  key: string,
  rows: number
): Promise<readonly string[]> {
  const context = await browser.newContext({ viewport: VIEWPORT });
  try {
    await signIn(context, "bob");
    const page = await context.newPage();
    await page.goto(new URL(treePath(key), baseUrl).href);
    await expect.poll(() => drawnWords(page)).toHaveLength(rows);
    return await drawnWords(page);
  } finally {
    await context.close();
  }
}

test.describe("with a keyboard", () => {
  // SLOW(>=2s): a move of two rows, its undo, a second move, a reload and a second browser.
  test("several-keys-move: Shift+Down takes in the row below with the same ground; the move key moves both past the row below in the first paint and in one write while the row outside stands still; one u takes it back in one write; the server holds the order after a reload and a second reader reads it", async ({
    browser,
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Move two rows");
    const [one, two, three, four] = ids;
    await takeRows(page, ids, 0, 1);
    expect(await groundOf(page, two), "a taken row has the ground of the selected row").toBe(
      await groundOf(page, one)
    );
    expect(await groundOf(page, two)).not.toBe(await groundOf(page, three));
    const moves = countRequests(page, "POST", /\/node-operations$/u);
    const watched = await watchBlock(page, ids, (places) => {
      const down = (places.get(four) ?? 0) - (places.get(three) ?? 0);
      return {
        goes: new Map([
          [three, places.get(one) ?? 0],
          [one, (places.get(one) ?? 0) + down],
          [two, (places.get(two) ?? 0) + down],
        ]),
        still: [four],
      };
    });
    await markAct(page);
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => drawnWords(page)).toEqual(PAIR_DOWN);
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(PAIR_DOWN);
    await page.waitForTimeout(1000);
    expect(await blockFaults(page, watched), "the rows step once, in the first paint").toEqual([]);
    expect(moves.sent(), "both rows move in one write").toBe(1);
    expect(await takenRows(page), "both rows stay taken").toEqual([one, two]);
    await expect(rowOf(page, one), "the first row keeps the focus").toBeFocused();

    await page.keyboard.press("u");
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(IN_ORDER);
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);
    expect(moves.sent(), "one undo takes both back in one write").toBe(2);

    await page.keyboard.press("Escape");
    await expect.poll(() => takenRows(page)).toEqual([one]);
    await page.keyboard.press("Shift+ArrowDown");
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(PAIR_DOWN);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(PAIR_DOWN);
    expect(await secondReader(browser, key, 4)).toEqual(PAIR_DOWN);
  });

  // SLOW(>=2s): an indent and an outdent of two rows through the server, and a reload.
  test("several-keys-tab: Tab puts two taken rows under the row above them in one write, and Shift+Tab puts both back out; the server holds each after a reload", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Indent two rows");
    const moves = countRequests(page, "POST", /\/node-operations$/u);
    await takeRows(page, ids, 1, 2);
    await page.keyboard.press("Tab");
    const under = [
      [FIRST, null],
      [SECOND, FIRST],
      [THIRD, FIRST],
      [FOURTH, null],
    ];
    await expect.poll(() => storedUnder(key), { timeout: 20_000 }).toEqual(under);
    expect(moves.sent()).toBe(1);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);
    await expect(rowOf(page, ids[0])).toHaveAttribute("aria-expanded", "true");

    await takeRows(page, ids, 1, 2);
    await page.keyboard.press("Shift+Tab");
    await expect
      .poll(() => storedUnder(key), { timeout: 20_000 })
      .toEqual(IN_ORDER.map((words) => [words, null]));
    expect(moves.sent()).toBe(2);
  });

  // SLOW(>=2s): three deletes, one refused, their undo through the server, a reload and a second browser.
  test("several-keys-delete: Delete on three taken rows sends one delete for each; the row the server refuses stays with the refusal under its words and the others are deleted; one u brings both back; the server holds them after a reload and a second reader reads them", async ({
    browser,
    page,
  }) => {
    const { ids, key } = await fourRows(page, "Delete three rows");
    const [one, two, three] = ids;
    const refused = three.replace("comment/", "");
    await page.route(`**/api/v2/comments/${refused}`, (route) =>
      route.request().method() === "DELETE"
        ? route.fulfill({
            body: JSON.stringify({ code: "NOT_AUTHOR", error: REFUSAL }),
            contentType: "application/json",
            status: 403,
          })
        : route.fallback()
    );
    const deletes = countRequests(page, "DELETE", /\/api\/v2\/comments\/[^/]+$/u);
    await takeRows(page, ids, 0, 2);
    await page.keyboard.press("Delete");
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual([THIRD, FOURTH]);
    await expect(rowOf(page, three).locator("[data-tree-note]")).toContainText(REFUSAL);
    expect(deletes.sent(), "one delete for each row").toBe(3);
    await expect.poll(() => stateOf(page, one)).toMatch(/^(deleted|gone)$/);
    await expect.poll(() => stateOf(page, two)).toMatch(/^(deleted|gone)$/);
    expect(await stateOf(page, three)).toBe("live");

    await page.keyboard.press("u");
    await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual(IN_ORDER);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);
    expect(await secondReader(browser, key, 4)).toEqual(IN_ORDER);
  });
});

test.describe("when a move of several rows fails", () => {
  // SLOW(>=2s): a refused move of two rows and a reload.
  test("several-keys-refused: the rows move before the answer; a refusal puts both back, and nothing of the move is stored", async ({
    page,
  }) => {
    const { ids, key } = await fourRows(page, "A refused move of two rows");
    const held: Route[] = [];
    await page.route("**/node-operations", (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      held.push(route);
      return undefined;
    });
    await takeRows(page, ids, 0, 1);
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => held.length).toBe(1);
    expect(await drawnWords(page), "the rows moved before the answer").toEqual(PAIR_DOWN);
    await held[0]?.fulfill({
      body: JSON.stringify({ code: "FORBIDDEN", error: "These rows stay." }),
      contentType: "application/json",
      status: 403,
    });
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);
    await page.waitForTimeout(500);
    expect(await drawnWords(page)).toEqual(IN_ORDER);
    expect(await storedWords(key)).toEqual(IN_ORDER);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(IN_ORDER);
  });

  // SLOW(>=2s): an offline page, then its move of two rows tried again.
  test("several-keys-offline: offline, the moved rows stay where the key put them and nothing reaches the server; online again, the move is saved and no row goes back", async ({
    page,
  }) => {
    test.slow();
    const { ids, key } = await fourRows(page, "A move of two rows made offline");
    const down = await outage(page, "**/node-operations", "POST");
    await page.context().setOffline(true);
    await takeRows(page, ids, 0, 1);
    await page.keyboard.press(await moveKey(page, "ArrowDown"));
    await expect.poll(() => drawnWords(page)).toEqual(PAIR_DOWN);
    await page.waitForTimeout(3000);
    expect(await drawnWords(page), "the rows stay where the key put them").toEqual(PAIR_DOWN);
    expect(await storedWords(key), "nothing reached the server").toEqual(IN_ORDER);
    await page.context().setOffline(false);
    down.end();
    await expect.poll(() => storedWords(key), { timeout: 60_000 }).toEqual(PAIR_DOWN);
    expect(await drawnWords(page)).toEqual(PAIR_DOWN);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual(PAIR_DOWN);
  });
});
