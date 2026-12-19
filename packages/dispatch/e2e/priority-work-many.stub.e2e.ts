/** @stack stub
 *  Where the priority page draws the work of a priority that holds more than the work's first
 *  page while the work's whole read is out, and after: the page's own layout of one recorded
 *  priority, with the whole read and the editor's library held in the browser, so it runs against
 *  a recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). */
import { expect } from "@playwright/test";

import { ISSUE_PAGE_ROWS } from "../web/src/api/issue-pages";
import { createIssue, createPriority, createProject, patchIssue } from "./api";
import { stubbed } from "./stub/stub-test";

/** The editor's library, which the description's `createDoc` and `createEditor` load
 *  (`web/src/features/doc/editor.ts`): the chunk Vite names after the library's entry, `lib.ts`,
 *  with an eight-character hash, and not `lib-headless`, the renderer's engine. */
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

/** The open statuses the work stands in beside triage, the status each issue is created in: one
 *  issue each, so the work stands in eight statuses, whose names with their counts are wider than
 *  the status bar beside the margin at 1280 px and on a phone, where the bar draws its legend. */
const OTHER_STATUSES = [
  "icebox",
  "backlog",
  "todo",
  "in_progress",
  "testing",
  "needs_review",
  "retro",
] as const;

/** The projects the work is spread over, so the page draws one link out of the scope for each. */
const PROJECTS = ["CORE", "OPS"] as const;

/** What the table says while the work's first page is in and its whole read is out. */
const LOADING_THE_REST = new RegExp(
  `Loading the rest of the issues… ${ISSUE_PAGE_ROWS} of ${ISSUE_PAGE_ROWS + 1} in\\.`
);

// One issue more than the work's first page holds, so the first page is not the whole work and
// the table waits for its whole read to count it (`readsInPages`, `useListingRead`). Every title
// shares its words with the others, so each create is forced past the near-copy check.
const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Ops" });
  const priority = await createPriority({
    description: "The work under this priority runs past the first page of it.",
    owner: "alice",
    title: "More work than one page holds",
  });
  const keys: string[] = [];
  for (let at = 0; at <= ISSUE_PAGE_ROWS; at += 1) {
    const issue = await createIssue({
      advances: [priority.id],
      force: true,
      project: PROJECTS[at % PROJECTS.length] ?? "CORE",
      title: `Work item ${at + 1}`,
    });
    keys.push(issue.key);
  }
  for (const [at, status] of OTHER_STATUSES.entries()) {
    await patchIssue(keys[at] ?? "", { status });
  }
  return { priority: priority.id };
});

declare global {
  interface Window {
    /** The work table's first row's top in each frame it differed from the frame before, from
     *  the first frame that drew the row (the row's init script below). */
    firstRowTops?: number[];
  }
}

// The table draws the work's first page of rows before its whole read answers, and what waits for
// that read - the status bar with its counts and its legend, the links out of the scope above the
// table - lands after the rows. The whole read and the editor's library are held here until the
// first row is on the page, so each lands after it, and the row's top, read in every frame from
// the first that draws it, must not change until the status bar, the links and the editor are all
// drawn. A phone draws the bar's legend and the 44 px floor of its controls.
test("the first row of a priority's work stays where it first stood while the rest of the work loads @pr @phone", async ({
  page,
  scene,
}) => {
  const library = Promise.withResolvers<void>();
  const held: string[] = [];
  await page.route(EDITOR_LIBRARY, async (route) => {
    held.push(new URL(route.request().url()).pathname);
    await library.promise;
    await route.fallback();
  });
  const wholeRead = Promise.withResolvers<void>();
  const wholeHeld: string[] = [];
  await page.route(
    (url) =>
      url.pathname === "/api/v1/issues" &&
      url.searchParams.has("advances") &&
      !url.searchParams.has("limit"),
    async (route) => {
      wholeHeld.push(new URL(route.request().url()).search);
      await wholeRead.promise;
      await route.fallback();
    }
  );
  // Read before each frame is painted, so a row that moves for one frame and back is read too.
  await page.addInitScript(() => {
    const tops: number[] = [];
    window.firstRowTops = tops;
    const read = () => {
      const top = document
        .querySelector('[aria-label="Work advancing this priority"] [data-issue-row]')
        ?.getBoundingClientRect().top;
      if (top !== undefined && top !== tops.at(-1)) tops.push(top);
      requestAnimationFrame(read);
    };
    requestAnimationFrame(read);
  });
  await page.goto(`/priorities/${scene.priority}`);
  const main = page.getByTestId("main-content");
  const work = main.getByRole("region", { name: "Work advancing this priority" });
  const firstRow = work.locator("[data-issue-row]").first();
  await expect(firstRow).toBeVisible();
  await expect(firstRow).toContainText("Work item");
  // The first page holds fewer rows than the work: the table says so, and counts nothing yet.
  await expect(work.getByText(LOADING_THE_REST)).toBeVisible();
  await expect(work.getByRole("group", { name: "Issues by status" })).toHaveCount(0);
  expect(held, "the page asked for the editor's library, and the row holds it").toHaveLength(1);
  expect(wholeHeld, "the page asked for its work's whole read, and the row holds it").toHaveLength(
    1
  );

  wholeRead.resolve();
  const bar = work.getByRole("group", { name: "Issues by status" });
  await expect(bar).toBeVisible();
  await expect(bar.getByRole("button")).toHaveCount(OTHER_STATUSES.length + 1);
  for (const project of PROJECTS) {
    await expect(main.getByRole("link", { name: `Open in ${project}` })).toBeVisible();
  }
  library.resolve();
  const editor = main.getByRole("textbox", { exact: true, name: "Description" });
  await expect(editor).toContainText("runs past the first page");
  expect(
    await page.evaluate(() => window.firstRowTops ?? []),
    "the first row's top in each frame from its first until the bar, the links and the editor are drawn"
  ).toHaveLength(1);
});
