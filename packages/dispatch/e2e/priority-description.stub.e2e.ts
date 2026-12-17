/** @stack stub
 *  Where the priority page draws its work table while the description's editor is still loading,
 *  and after: the page's own layout of one recorded priority, with the editor's library held in
 *  the browser, so it runs against a recording rather than against a harness
 *  (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import { createIssue, createPriority, createProject, patchIssue } from "./api";
import { stubbed } from "./stub/stub-test";

/** The editor's library, which the description's `createDoc` and `createEditor` load
 *  (`web/src/features/doc/editor.ts`): the chunk Vite names after the library's entry, `lib.ts`,
 *  with an eight-character hash, and not `lib-headless`, the renderer's engine. */
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

/** A description taller than the editor's least height (`styles.css`, `.dispatch-description`),
 *  of tight, nested, ordered and loose lists, the blocks whose elements the editor and the
 *  renderer's own body draw differently. */
const DESCRIPTION = fixture("lists");

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const priority = await createPriority({
    description: DESCRIPTION.markdown,
    owner: "alice",
    title: "Description drawn before its editor",
  });
  for (const title of ["First work item", "Second work item", "Third work item"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { advances: [priority.id] });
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

// The description's card stands above the work table, and its editor is built only once the
// editor's library has loaded, which can be after the table's first rows are drawn. The table
// draws its first page of rows before its whole read answers, and what waits for that read - the
// links out of the scope above the table, its status bar - can come after the rows too. Both the
// library and the whole read are held here until the first row is on the page, so each lands
// after it, and the row's top, read in every frame from the first that draws it, must not change
// until the editor holds the description.
test("the priority page's first row stays where it first stood while the description's editor is built @pr", async ({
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
  const firstRow = main
    .getByRole("region", { name: "Work advancing this priority" })
    .locator("[data-issue-row]")
    .first();
  await expect(firstRow).toBeVisible();
  await expect(firstRow).toContainText("work item");
  const editor = main.getByRole("textbox", { exact: true, name: "Description" });
  expect(held, "the page asked for the editor's library, and the row holds it").toHaveLength(1);
  expect(wholeHeld, "the page asked for its work's whole read, and the row holds it").toHaveLength(
    1
  );
  await expect(editor).toHaveCount(0);

  wholeRead.resolve();
  await expect(main.getByRole("group", { name: "Issues by status" })).toBeVisible();
  await expect(main.getByRole("link", { name: "Open in CORE" })).toBeVisible();
  library.resolve();
  await expect(editor).toBeVisible();
  await expect(editor).toContainText("loose two");
  expect(
    await page.evaluate(() => window.firstRowTops ?? []),
    "the first row's top in each frame from its first until the editor holds the description"
  ).toHaveLength(1);
});
