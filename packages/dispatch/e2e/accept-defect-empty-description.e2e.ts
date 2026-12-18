/** A priority with no description: its page and the open row of the priorities table draw the
 *  description's box at the height the editor will have, so nothing under it moves when the editor
 *  is built. The editor's library is held until the row under the box is on the page, so the build
 *  lands after it.
 *
 *  @stack real the description is the server's empty text, and the box is the page's own layout
 *  of it before and after the editor's library loads */
import type { Page } from "@playwright/test";

import { createIssue, createPriority, createProject } from "./api";
import { expect, test } from "./test";

/** The editor's library (`web/src/features/doc/editor.ts`): the chunk Vite names after the
 *  library's entry, `lib.ts`, and not `lib-headless`, the renderer's engine. */
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

declare global {
  interface Window {
    /** The watched row's top in each frame it differed from the frame before. */
    watchedTops?: number[];
  }
}

/** Holds the editor's library until the returned release, and reads `selector`'s top before each
 *  frame is painted, from the first frame that draws it. */
async function holdTheEditorAndWatch(page: Page, selector: string): Promise<() => void> {
  const library = Promise.withResolvers<void>();
  await page.route(EDITOR_LIBRARY, async (route) => {
    await library.promise;
    await route.fallback();
  });
  await page.addInitScript((watched) => {
    const tops: number[] = [];
    window.watchedTops = tops;
    const read = () => {
      const top = document.querySelector(watched)?.getBoundingClientRect().top;
      if (top !== undefined && top !== tops.at(-1)) tops.push(top);
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  }, selector);
  return () => library.resolve();
}

/** Two frames painted after the call, so a move the last commit made has been read. */
async function twoFrames(page: Page): Promise<void> {
  await page.evaluate(() => {
    const painted = Promise.withResolvers<void>();
    requestAnimationFrame(() => requestAnimationFrame(() => painted.resolve()));
    return painted.promise;
  });
}

test("a priority with no description: the first row of its work stays where it first stood while the description's editor is built", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const priority = await createPriority({ description: "", owner: "alice", title: "Nothing written" });
  for (const title of ["First work item", "Second work item"]) {
    await createIssue({ advances: [priority.id], force: true, project: "CORE", title });
  }
  const release = await holdTheEditorAndWatch(
    page,
    '[aria-label="Work advancing this priority"] [data-issue-row]'
  );
  await page.goto(`/priorities/${priority.id}`);
  const main = page.getByTestId("main-content");
  await expect(main.locator("[data-issue-row]").first()).toBeVisible();
  const editor = main.getByRole("textbox", { exact: true, name: "Description" });
  // The scope: the row is on the page before the editor is built.
  await expect(editor).toHaveCount(0);
  release();
  await expect(editor).toBeVisible();
  await twoFrames(page);
  expect(
    await page.evaluate(() => window.watchedTops ?? []),
    "the first row's top in each frame from its first until the editor is shown"
  ).toHaveLength(1);
});

test("a priority with no description: the row under its open row stays where it first stood while the description's editor is built", async ({
  page,
}) => {
  const empty = await createPriority({ description: "", owner: "alice", title: "Nothing written" });
  const next = await createPriority({
    description: "The priority under the empty one.",
    owner: "alice",
    title: "The next priority",
  });
  const rowOf = (id: string) => `tr:has(a[data-priority-link][href$="/priorities/${id}"])`;
  const release = await holdTheEditorAndWatch(page, rowOf(next.id));
  await page.goto("/priorities");
  const disclosure = page
    .getByRole("region", { name: "Priorities" })
    .getByRole("button", { name: "Open #1 Nothing written" });
  await expect(disclosure).toBeVisible();
  await disclosure.click();
  const box = page.locator(`${rowOf(empty.id)} .dispatch-description`);
  await expect(box).toBeVisible();
  const editor = page.getByRole("textbox", { exact: true, name: "Description of #1" });
  // The scope: the open row's box is drawn before the editor is built.
  await expect(editor).toHaveCount(0);
  const before = await page.evaluate(() => (window.watchedTops ?? []).length);
  release();
  await expect(editor).toBeVisible();
  await twoFrames(page);
  expect(
    (await page.evaluate(() => window.watchedTops ?? [])).slice(Math.max(0, before - 1)),
    "the next row's top in each frame from the open row's box until the editor is shown"
  ).toHaveLength(1);
});
