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
