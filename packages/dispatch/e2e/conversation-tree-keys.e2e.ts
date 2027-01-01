/** @stack real the outliner's Enter and Backspace on the conversation tree, with a keyboard at
 *  1440 px and with touch at 390 px: Enter in a post's words cuts them into the post and a new row
 *  below it, Backspace at their start gives them to the row above; the first paint shows it, the
 *  row above stands still and the row below moves only by the row that comes or goes, the server
 *  holds the words after a reload, and a second browser reads them and types in both rows. Every
 *  word survives a reload between the two writes, a refused second write and an offline page */

import type { Browser, BrowserContextOptions } from "@playwright/test";
import { baseUrl, createIssue, createProject, userHeaders } from "./api";
import { outage } from "./keyed-writes";
import { expect, type Locator, type Page, test } from "./test";
import { markStep, stepFaults, stillFaults, takeFrames, watchRow } from "./tree-still";
import { signIn } from "./users";

const PROJECT = "KEYS";
const FIRST = "The first row.";
const WORDS = "Ship it today.";
const BELOW = "A row below.";
const CUT_AT = "Ship it".length;

interface ReadNode {
  readonly kind: string;
  readonly id: string;
  readonly state: string;
  readonly text?: string;
}

interface Rows {
  readonly key: string;
  readonly one: string;
  readonly two: string;
  readonly three: string;
}

interface Way {
  readonly name: string;
  readonly touch: boolean;
  readonly viewport: { readonly width: number; readonly height: number };
}

const WAYS: readonly Way[] = [
  { name: "keyboard", touch: false, viewport: { height: 900, width: 1440 } },
  { name: "touch", touch: true, viewport: { height: 844, width: 390 } },
];

declare global {
  interface Window {
    /** When the page heard its first Enter or Backspace since `markKeys`. */
    keyAt?: number;
  }
}

let made = false;

test.beforeEach(() => {
  made = false;
});

async function newIssue(title: string): Promise<string> {
  if (!made) {
    await createProject({ key: PROJECT, name: "The outliner's keys" });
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

async function threeRows(page: Page, title: string): Promise<Rows> {
  const key = await newIssue(title);
  const one = await comment(key, FIRST);
  const two = await comment(key, WORDS);
  const three = await comment(key, BELOW);
  await page.goto(`/issues/${key}/conversation?conversation=tree`);
  await expect(rowOf(page, `comment/${three}`)).toBeVisible();
  return { key, one, three, two };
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

/** Waits until each named watch has read a frame, so its reading holds the page before the key. */
async function watching(page: Page, ...names: readonly string[]): Promise<void> {
  await page.waitForFunction(
    (names) => names.every((name) => (window.stillFrames?.[name]?.length ?? 0) > 0),
    names
  );
}

function topOf(page: Page, id: string): Promise<number> {
  return rowOf(page, id).evaluate((element) => element.getBoundingClientRect().top);
}

/** Opens the row's words to edit as the way does, and puts the caret `at` letters in by keys. */
async function caretIn(page: Page, way: Way, id: string, words: string, at: number) {
  const row = rowOf(page, id);
  if (way.touch) {
    const start = await row.getByText(words).boundingBox();
    if (start === null) throw new Error(`the words "${words}" are not drawn`);
    await page.touchscreen.tap(start.x + 3, start.y + start.height / 2);
  } else {
    await row.locator("[data-tree-words]").click();
    await page.keyboard.press("e");
  }
  const editor = page.locator(`[data-tree-editor="${id}"]`);
  await expect(editor).toBeFocused();
  await page.keyboard.press("Home");
  for (let step = 0; step < at; step += 1) await page.keyboard.press("ArrowRight");
  await expect
    .poll(() => editor.evaluate((box: HTMLTextAreaElement) => box.selectionStart))
    .toBe(at);
  return editor;
}

/** From now on the page keeps the time of the first Enter or Backspace it hears. */
async function markKeys(page: Page): Promise<void> {
  await page.evaluate(() => {
    delete window.keyAt;
    window.addEventListener(
      "keydown",
      (event) => {
        if (event.key === "Enter" || event.key === "Backspace") window.keyAt ??= performance.now();
      },
      { capture: true }
    );
  });
}

function keyAt(page: Page): Promise<number> {
  return page.evaluate(() => window.keyAt ?? Number.NaN);
}

async function secondBrowser(browser: Browser, way: Way) {
  const options: BrowserContextOptions = {
    hasTouch: way.touch,
    isMobile: way.touch,
    viewport: way.viewport,
  };
  const context = await browser.newContext(options);
  await signIn(context, "alice");
  return context;
}

/** Types `more` at the end of a row's words in the page, and leaves the row. */
async function typeAtEnd(page: Page, way: Way, id: string, words: string, more: string) {
  await caretIn(page, way, id, words, 0);
  await page.keyboard.press("End");
  await page.keyboard.type(more);
  await page.keyboard.press("Escape");
}

for (const way of WAYS) {
  test.describe(`with a ${way.name}`, () => {
    test.use({ hasTouch: way.touch, isMobile: way.touch, viewport: way.viewport });

    // SLOW(>=2s): two page loads and a second browser; two rows written through the server, then typed in.
    test(`keys-split-${way.name}: Enter in a post's words keeps the words before the caret in it and puts the rest in a new row below, in the first paint; the row above stands still, the row below moves once by the new row, and a reload and a second browser read both rows and type in them`, async ({
      browser,
      page,
    }) => {
      const { key, one, three, two } = await threeRows(page, `Cut a row with a ${way.name}`);
      await caretIn(page, way, `comment/${two}`, WORDS, CUT_AT);
      const [aboveAt, belowAt] = [
        await topOf(page, `comment/${one}`),
        await topOf(page, `comment/${three}`),
      ];
      await watchRow(page, `[data-tree-row="comment/${one}"]`, { name: "above" });
      await watchRow(page, `[data-tree-row="comment/${three}"]`, {
        mark: "[data-tree-line]",
        name: "below",
      });
      await watching(page, "above", "below");
      await markKeys(page);
      await page.keyboard.press("Enter");

      const line = page.locator("[data-tree-line] textarea");
      await expect(line, "the caret stands in the new row").toBeFocused();
      await expect(line).toHaveValue("today.");
      expect(await line.evaluate((box: HTMLTextAreaElement) => box.selectionStart)).toBe(0);
      await expect
        .poll(() => storedWords(key), { timeout: 20_000 })
        .toEqual([FIRST, "Ship it", "today.", BELOW]);
      const stored = await storedPosts(key);
      expect(stored[1]?.id, "the first half keeps the post's address").toBe(two);
      await page.keyboard.press("Escape");
      await expect.poll(() => drawnWords(page)).toEqual([FIRST, "Ship it", "today.", BELOW]);
      await page.waitForTimeout(500);

      const above = await takeFrames(page, "above");
      const below = await takeFrames(page, "below");
      expect(stillFaults(above, aboveAt), "the row above stands still").toEqual([]);
      const step = markStep(below, "drawn");
      expect(step, "the new row is drawn").toBeDefined();
      if (step !== undefined) {
        expect(
          stepFaults(below, belowAt, step),
          "the row below moves once, by the new row"
        ).toEqual([]);
        const painted = (below[step.at]?.at ?? Number.NaN) - (await keyAt(page));
        expect(painted, "the first paint after Enter shows the cut").toBeLessThanOrEqual(200);
      }

      await page.reload();
      await expect.poll(() => drawnWords(page)).toEqual([FIRST, "Ship it", "today.", BELOW]);

      const made = stored[2]?.id ?? "";
      const other = await secondBrowser(browser, way);
      try {
        const second = await other.newPage();
        await second.goto(new URL(`/issues/${key}/conversation?conversation=tree`, baseUrl).href);
        await expect.poll(() => drawnWords(second)).toEqual([FIRST, "Ship it", "today.", BELOW]);
        await typeAtEnd(second, way, `comment/${two}`, "Ship it", " now");
        await typeAtEnd(second, way, `comment/${made}`, "today.", " Really.");
        await expect
          .poll(() => storedWords(key), { timeout: 20_000 })
          .toEqual([FIRST, "Ship it now", "today. Really.", BELOW]);
      } finally {
        await other.close();
      }
    });

    // SLOW(>=2s): two page loads and a second browser; a row joined through the server, then typed in.
    test(`keys-join-${way.name}: Backspace at the start of a post's words gives them to the row above, with the caret at the joint, in the first paint; the row above stands still, the row below moves once by the post that goes, and a reload and a second browser read the joined row and type in it`, async ({
      browser,
      page,
    }) => {
      const { key, one, three, two } = await threeRows(page, `Join rows with a ${way.name}`);
      await caretIn(page, way, `comment/${two}`, WORDS, 0);
      const [aboveAt, belowAt] = [
        await topOf(page, `comment/${one}`),
        await topOf(page, `comment/${three}`),
      ];
      await watchRow(page, `[data-tree-row="comment/${one}"]`, { name: "above" });
      await watchRow(page, `[data-tree-row="comment/${three}"]`, {
        mark: `[data-tree-row="comment/${two}"]`,
        name: "below",
      });
      await watching(page, "above", "below");
      await markKeys(page);
      await page.keyboard.press("Backspace");

      const joined = `${FIRST} ${WORDS}`;
      const editor = page.locator(`[data-tree-editor="comment/${one}"]`);
      await expect(editor, "the caret stands in the row above").toBeFocused();
      await expect(editor).toHaveValue(joined);
      expect(await editor.evaluate((box: HTMLTextAreaElement) => box.selectionStart)).toBe(
        FIRST.length + 1
      );
      await expect(rowOf(page, `comment/${two}`)).toHaveCount(0);
      await expect.poll(() => storedWords(key), { timeout: 20_000 }).toEqual([joined, BELOW]);
      await page.keyboard.press("Escape");
      await expect.poll(() => drawnWords(page)).toEqual([joined, BELOW]);
      await page.waitForTimeout(500);

      const above = await takeFrames(page, "above");
      const below = await takeFrames(page, "below");
      expect(stillFaults(above, aboveAt), "the row above stands still").toEqual([]);
      const step = markStep(below, "gone");
      expect(step, "the joined post goes").toBeDefined();
      if (step !== undefined) {
        expect(stepFaults(below, belowAt, step), "the row below moves once, by the post").toEqual(
          []
        );
        const painted = (below[step.at]?.at ?? Number.NaN) - (await keyAt(page));
        expect(painted, "the first paint after Backspace shows the join").toBeLessThanOrEqual(200);
      }

      await page.reload();
      await expect.poll(() => drawnWords(page)).toEqual([joined, BELOW]);

      const other = await secondBrowser(browser, way);
      try {
        const second = await other.newPage();
        await second.goto(new URL(`/issues/${key}/conversation?conversation=tree`, baseUrl).href);
        await expect.poll(() => drawnWords(second)).toEqual([joined, BELOW]);
        await typeAtEnd(second, way, `comment/${one}`, joined, " Done.");
        await expect
          .poll(() => storedWords(key), { timeout: 20_000 })
          .toEqual([`${joined} Done.`, BELOW]);
      } finally {
        await other.close();
      }
    });
  });
}

const WIDE = WAYS[0] as Way;

test.describe("when a write fails", () => {
  test.use({ viewport: WIDE.viewport });

  // SLOW(>=2s): two page loads; a new row held unanswered, a reload, and the tab's wait for the words typed before it.
  test("keys-split-reload: a reload while the new row gets no answer sends it again, then the shorter words, and the server holds each word once", async ({
    page,
  }) => {
    test.slow();
    const { key, two } = await threeRows(page, "Reload between the two writes of a cut");
    const held: string[] = [];
    await page.route("**/api/v2/issues/*/comments", (route) => {
      if (route.request().method() !== "POST") return route.fallback();
      held.push(route.request().url());
      return undefined;
    });
    await caretIn(page, WIDE, `comment/${two}`, WORDS, CUT_AT);
    await page.keyboard.press("Enter");
    await expect.poll(() => held.length).toBeGreaterThan(0);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect
      .poll(() => storedWords(key), { timeout: 40_000 })
      .toEqual([FIRST, "Ship it", "today.", BELOW]);
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, "Ship it", "today.", BELOW]);
  });

  // SLOW(>=2s): two page loads; the longer words held unanswered and a reload.
  test("keys-join-reload: a reload while the longer words get no answer keeps the joined post out of sight, saves the words, then removes the post", async ({
    page,
  }) => {
    test.slow();
    const { key, one, two } = await threeRows(page, "Reload between the two writes of a join");
    const held: string[] = [];
    await page.route(`**/api/v1/comments/${one}`, (route) => {
      if (route.request().method() !== "PATCH") return route.fallback();
      held.push(route.request().url());
      return undefined;
    });
    await caretIn(page, WIDE, `comment/${two}`, WORDS, 0);
    await page.keyboard.press("Backspace");
    await expect.poll(() => held.length).toBeGreaterThan(0);
    expect(await storedWords(key), "nothing was removed before the words were saved").toEqual([
      FIRST,
      WORDS,
      BELOW,
    ]);
    await page.unrouteAll({ behavior: "ignoreErrors" });
    await page.reload();
    await expect(rowOf(page, `comment/${one}`)).toBeVisible();
    expect(await drawnWords(page), "the joined post stays out of sight").not.toContain(WORDS);
    await expect
      .poll(() => storedWords(key), { timeout: 40_000 })
      .toEqual([`${FIRST} ${WORDS}`, BELOW]);
  });

  // SLOW(>=2s): two page loads; a removal the server refuses.
  test("keys-join-refused: a removal the server refuses brings the post back, so its words stand twice and never nowhere, also after a reload", async ({
    page,
  }) => {
    const { key, two } = await threeRows(page, "A join whose removal is refused");
    await page.route("**/api/v2/comments/*", (route) =>
      route.request().method() === "DELETE"
        ? route.fulfill({
            body: JSON.stringify({ code: "FORBIDDEN", error: "This post stays." }),
            contentType: "application/json",
            status: 403,
          })
        : route.fallback()
    );
    await caretIn(page, WIDE, `comment/${two}`, WORDS, 0);
    await page.keyboard.press("Backspace");
    await page.keyboard.press("Escape");
    await expect(rowOf(page, `comment/${two}`), "the post comes back").toBeVisible();
    await expect
      .poll(() => storedWords(key), { timeout: 20_000 })
      .toEqual([`${FIRST} ${WORDS}`, WORDS, BELOW]);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual([`${FIRST} ${WORDS}`, WORDS, BELOW]);
  });

  // SLOW(>=2s): two page loads; an offline page, then its writes retried.
  test("keys-split-offline: offline, the cut stands on the page and nothing reaches the server; online again, the new row and then the shorter words are saved", async ({
    page,
  }) => {
    test.slow();
    const { key, two } = await threeRows(page, "A cut made offline");
    const down = await outage(page, "**/api/**", "POST");
    await page.context().setOffline(true);
    await caretIn(page, WIDE, `comment/${two}`, WORDS, CUT_AT);
    await page.keyboard.press("Enter");
    await page.keyboard.press("Escape");
    await page.waitForTimeout(1000);
    expect(await drawnWords(page)).toEqual([FIRST, "Ship it", "today.", BELOW]);
    await expect(
      page.locator("[data-tree-unsaved]").first(),
      "the new row says it is not saved yet"
    ).toBeVisible();
    expect(await storedWords(key), "nothing reached the server").toEqual([FIRST, WORDS, BELOW]);
    await page.context().setOffline(false);
    down.end();
    await expect
      .poll(() => storedWords(key), { timeout: 60_000 })
      .toEqual([FIRST, "Ship it", "today.", BELOW]);
    await page.reload();
    await expect.poll(() => drawnWords(page)).toEqual([FIRST, "Ship it", "today.", BELOW]);
  });
});
