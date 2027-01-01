/** @stack real the Conversation outline's first paint holds each question's options and the open
 *  question's body although the questions' read answers after the tree's: from that paint on, at
 *  1440, 800 and 390 px, no row of the tree moves or grows in any painted frame */

import { setTimeout as sleep } from "node:timers/promises";

import { answerAsk, baseUrl, createIssue, createProject, e2eAgentToken, userHeaders } from "./api";
import { sessionIds } from "./session-ids";
import { expect, test } from "./test";
import {
  FEWEST_STILL_FRAMES,
  firstPaintFaults,
  takeTreeFrames,
  watchTreeFromLoad,
} from "./tree-still";

const SESSION = { id: sessionIds.planner, kind: "session" as const };

const DECIDED = ["Every entry", "The last hundred entries", "A day of entries"] as const;
const OPEN = ["Keep the order", "Drop the late entry", "Ask the writer again"] as const;

const POSTS = [
  "The log keeps its order after a restart, and a reader sees the same order as the writer.",
  "A late entry stands where its time puts it, not where it arrived.",
  "Nothing on the page moves while the conversation loads.",
] as const;

/** How long after the tree's read has answered the questions' read is let go, when the page has
 *  drawn no row by then: well under the tab's own wait for the questions, so that its first paint
 *  can hold them. A page that draws a row first gets the questions only after that row. */
const ASKS_AFTER_TREE_MS = 300;

/** How long the reading goes on after the options are drawn. */
const READ_AFTER_MS = 600;

const FAULTS_SHOWN = 12;

async function send(path: string, body: object, as: "session" | "alice"): Promise<Response> {
  const headers =
    as === "session" ? { Authorization: `Bearer ${e2eAgentToken}` } : await userHeaders(as);
  return fetch(new URL(path, baseUrl), {
    body: JSON.stringify(as === "session" ? { actor: SESSION, ...body } : body),
    headers: { ...headers, "Content-Type": "application/json" },
    method: "POST",
  });
}

async function ask(key: string, question: string, options: readonly string[]): Promise<string> {
  const response = await send(
    `/api/v2/issues/${key}/asks`,
    { options: options.map((label) => ({ label })), question, under: `dispatch://${key}` },
    "session"
  );
  expect(response.status, `a session's ask: ${await response.clone().text()}`).toBe(201);
  const asked: { readonly id: string } = await response.json();
  return asked.id;
}

async function post(key: string, body: string): Promise<void> {
  const response = await send(
    `/api/v2/issues/${key}/comments`,
    { body, under: `dispatch://${key}` },
    "alice"
  );
  expect(response.ok, `a post: ${await response.clone().text()}`).toBe(true);
}

// SLOW(>=2s): three page loads, each with the questions' read held back past the tree's read.
test("with the questions' read answering after the tree's, the tree's first paint holds the options and the open question's body, and no row moves or grows after it, at 1440, 800 and 390 px", async ({
  page,
}) => {
  await createProject({ key: "FIRSTPAINT", name: "A log in order" });
  const key = (await createIssue({ project: "FIRSTPAINT", title: "Keep the log in order" })).key;
  const decided = await ask(key, "Which entries does the log keep after a restart?", DECIDED);
  await answerAsk(decided, { expected_edited_at: null, selected: [DECIDED[1]] });
  const open = await ask(
    key,
    "An entry arrives after a later one was written. Where should the reader see it, and should the log hold it back until the writer says where it goes?",
    OPEN
  );
  for (const words of POSTS) await post(key, words);

  let load = { asks: 0, let: 0, tree: 0 };
  let treeAnswered = Promise.withResolvers<void>();
  page.on("requestfinished", (request) => {
    if (new URL(request.url()).pathname !== `/api/v2/issues/${key}/tree`) return;
    load.tree ||= Date.now();
    treeAnswered.resolve();
  });
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${key}/asks`,
    async (route) => {
      load.asks += 1;
      const rowDrawn = page
        .locator("[data-tree-row]")
        .first()
        .waitFor({ state: "attached", timeout: 20_000 });
      const treeLong = treeAnswered.promise.then(() => sleep(ASKS_AFTER_TREE_MS));
      await Promise.race([rowDrawn, treeLong]).catch(() => undefined);
      load.let ||= Date.now();
      await route.continue();
    }
  );
  await watchTreeFromLoad(page);

  for (const size of [
    { height: 900, width: 1440 },
    { height: 900, width: 800 },
    { height: 844, width: 390 },
  ]) {
    await test.step(`${size.width} px`, async () => {
      load = { asks: 0, let: 0, tree: 0 };
      treeAnswered = Promise.withResolvers<void>();
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await expect(page.locator(`[data-tree-row="ask/${open}"]`)).toContainText(OPEN[0]);
      await expect(page.locator(`[data-tree-row="ask/${decided}"]`)).toContainText(DECIDED[0]);
      const optionsSeen = await page.evaluate(() => performance.now());
      await page.waitForTimeout(READ_AFTER_MS);
      const frames = await takeTreeFrames(page);

      expect(load.asks, "the questions' read was not held back").toBeGreaterThan(0);
      expect(load.tree, "the tree's read did not answer").toBeGreaterThan(0);
      expect(
        load.let,
        "the questions' read was let go before the tree's read answered"
      ).toBeGreaterThanOrEqual(load.tree);
      expect(
        frames.filter((frame) => frame.at > optionsSeen).length,
        "the reading stopped before the options were drawn"
      ).toBeGreaterThanOrEqual(FEWEST_STILL_FRAMES);
      const faults = firstPaintFaults(frames);
      expect(
        faults.slice(0, FAULTS_SHOWN),
        `${size.width} px: ${faults.length} faults over ${frames.length} frames`
      ).toEqual([]);
    });
  }
});

/** The letters typed into the title's editor across the tree's first paint, one at a time. */
const TYPED = "ZZZZZZZZZZZZZZZZ";

/** The letter after which the questions' read is let go, so the tree draws while the reader types. */
const LET_GO_AFTER = 3;

/** How many posts stand above the waiting question, so that the first focus has to scroll to it. */
const POSTS_ABOVE = 15;

/** Scrolls, as a program does, a box beside the tree: the sidebar where it can scroll, and a box
 *  added for it, which can scroll at every width. */
function scrollBesideTheTree(): void {
  const beside = document.createElement("div");
  beside.style.cssText =
    "position:fixed;left:0;bottom:0;width:40px;height:40px;overflow-y:auto;opacity:0;pointer-events:none";
  beside.innerHTML = '<div style="height:400px"></div>';
  document.body.append(beside);
  beside.scrollTop = 200;
  for (const box of document.querySelectorAll<HTMLElement>("nav, aside")) {
    if (box.scrollHeight > box.clientHeight) box.scrollTop += 40;
  }
}

/** Adds a box beside the tree that the reader's wheel can scroll, and returns its centre. */
function boxForTheReadersWheel(): { x: number; y: number } {
  const beside = document.createElement("div");
  beside.id = "beside-the-tree";
  beside.style.cssText =
    "position:fixed;right:0;bottom:0;width:60px;height:60px;overflow-y:auto;overscroll-behavior:contain;z-index:2147483647;background:#fff";
  beside.innerHTML = '<div style="height:600px"></div>';
  document.body.append(beside);
  const place = beside.getBoundingClientRect();
  return { x: place.left + place.width / 2, y: place.top + place.height / 2 };
}

/** Scrolls, as the page does, the box that will hold the tree once it is drawn: the nearest box
 *  around the tab that can scroll, given room below the tab, else the page. Returns how far it
 *  moved. */
function scrollTheTreesBox(): number {
  const panel = document.getElementById("issue-conversation-panel");
  if (panel === null) return 0;
  for (
    let box = panel.parentElement;
    box !== null && box !== document.body;
    box = box.parentElement
  ) {
    const overflow = getComputedStyle(box).overflowY;
    if (overflow !== "auto" && overflow !== "scroll") continue;
    const room = box.appendChild(document.createElement("div"));
    room.style.height = "3000px";
    if (box.scrollHeight > box.clientHeight) {
      box.scrollTop = 40;
      return box.scrollTop;
    }
    room.remove();
  }
  const room = document.body.appendChild(document.createElement("div"));
  room.style.height = "3000px";
  window.scrollTo(0, 40);
  return window.scrollY;
}

interface TreeRowScrolls {
  treeRowsScrolled: string[];
}

/** From the page's first script on, records each tree row that is asked to scroll into view. */
function recordTreeRowScrolls(): void {
  const page = window as unknown as TreeRowScrolls;
  page.treeRowsScrolled = [];
  const own = Element.prototype.scrollIntoView;
  Element.prototype.scrollIntoView = function (this: Element, ...options) {
    const row = this.closest("[data-tree-row]")?.getAttribute("data-tree-row");
    if (row != null) page.treeRowsScrolled.push(row);
    own.apply(this, options);
  };
}

// SLOW(>=2s): six page loads, each with the questions' read held back.
test("a reader who opens Edit title with the keyboard while the tree waits for its questions keeps the focus and every letter typed across the tree's first paint, at 390 and 1440 px; with nobody busy and a program's scroll beside the tree, and after the reader's wheel beside the tree and the page's own scroll of the tree's box, the first focus brings the waiting question's row into sight", async ({
  page,
}) => {
  await createProject({ key: "FIRSTFOCUS", name: "A reader's focus" });
  const key = (await createIssue({ project: "FIRSTFOCUS", title: "Review the spec" })).key;
  for (let index = 0; index < POSTS_ABOVE; index += 1) {
    await post(key, `${index + 1}. ${POSTS[index % POSTS.length]}`);
  }
  const open = await ask(key, "Which order does the reader see after a restart?", OPEN);

  let letGo = Promise.withResolvers<void>();
  let held = 0;
  await page.route(
    (url) => url.pathname === `/api/v1/issues/${key}/asks`,
    async (route) => {
      held += 1;
      await letGo.promise;
      await route.continue();
    }
  );
  const row = page.locator(`[data-tree-row="ask/${open}"]`);
  const edit = page.getByRole("button", { name: "Edit title", exact: true });
  const editor = page.getByRole("textbox", { name: "Issue title" });
  await page.addInitScript(recordTreeRowScrolls);

  for (const size of [
    { height: 844, width: 390 },
    { height: 900, width: 1440 },
  ]) {
    await test.step(`${size.width} px, the reader in the title's editor`, async () => {
      letGo = Promise.withResolvers<void>();
      held = 0;
      await page.setViewportSize(size);
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await expect
        .poll(() => held, { message: "the questions' read was not held back" })
        .toBeGreaterThan(0);
      await edit.focus();
      await page.keyboard.press("Enter");
      await expect(editor, "Enter on Edit title opened no editor").toBeFocused();
      const before = await editor.inputValue();
      await expect(row, "the tree was drawn before the reader opened the editor").toHaveCount(0);
      for (const [index, letter] of [...TYPED].entries()) {
        if (index === LET_GO_AFTER) letGo.resolve();
        await page.keyboard.type(letter);
        await page.waitForTimeout(40);
      }
      await expect(row, "the tree was not drawn while the reader typed").toBeAttached();
      await expect(editor, "the tree's first paint took the focus from the editor").toBeFocused();
      await expect(editor, "a letter typed across the first paint was lost").toHaveValue(
        `${before}${TYPED}`
      );
      await page.keyboard.press("Escape");
    });
    await test.step(`${size.width} px, nobody busy, a program scrolls beside the tree`, async () => {
      letGo = Promise.withResolvers<void>();
      const treeRead = page.waitForResponse(
        (response) => new URL(response.url()).pathname === `/api/v2/issues/${key}/tree`
      );
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await treeRead;
      await expect(row, "the tree was drawn before its questions' read was let go").toHaveCount(0);
      await page.evaluate(scrollBesideTheTree);
      await page.waitForTimeout(100);
      await expect(row, "the tree was drawn before the program's scroll").toHaveCount(0);
      letGo.resolve();
      await expect(row, "the first focus did not go to the waiting question's row").toBeFocused();
      await expect(row, "the first focus left the waiting question out of sight").toBeInViewport();
      expect(
        await page.evaluate(() => (window as unknown as TreeRowScrolls).treeRowsScrolled),
        "after the program's scroll, the first focus did not bring the waiting question into view"
      ).toContain(`ask/${open}`);
    });
    await test.step(`${size.width} px, the reader wheels beside the tree, then the page scrolls the tree's box`, async () => {
      letGo = Promise.withResolvers<void>();
      const treeRead = page.waitForResponse(
        (response) => new URL(response.url()).pathname === `/api/v2/issues/${key}/tree`
      );
      await page.goto(`/issues/${key}/conversation?conversation=tree`);
      await treeRead;
      await expect(row, "the tree was drawn before its questions' read was let go").toHaveCount(0);
      const beside = await page.evaluate(boxForTheReadersWheel);
      await page.mouse.move(beside.x, beside.y);
      await page.mouse.wheel(0, 100);
      await expect
        .poll(() => page.locator("#beside-the-tree").evaluate((box) => box.scrollTop), {
          message: "the reader's wheel did not scroll the box beside the tree",
        })
        .toBeGreaterThan(0);
      expect(
        await page.evaluate(scrollTheTreesBox),
        "the page's own scroll did not move the tree's box"
      ).toBeGreaterThan(0);
      await page.waitForTimeout(100);
      await expect(row, "the tree was drawn before the page's own scroll").toHaveCount(0);
      letGo.resolve();
      await expect(row, "the first focus did not go to the waiting question's row").toBeFocused();
      await expect(
        row,
        "after the reader's wheel beside the tree, the first focus left the waiting question out of sight"
      ).toBeInViewport();
      expect(
        await page.evaluate(() => (window as unknown as TreeRowScrolls).treeRowsScrolled),
        "after the reader's wheel beside the tree, the first focus did not bring the waiting question into view"
      ).toContain(`ask/${open}`);
    });
  }
});
