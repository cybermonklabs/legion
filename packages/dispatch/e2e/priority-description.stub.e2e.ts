/** @stack stub
 *  Where the priority page draws its work table while the description's editor is still loading
 *  and draws its references' titles, and after: the page's own layout of one recorded priority
 *  whose description cites an issue, an issue by its key, an ask, a comment and a document, with
 *  the editor's library held in the browser, so it runs against a recording rather than against a
 *  harness (packages/dispatch/e2e/stub/README.md, "The stubbed layer"). */
import { expect } from "@playwright/test";

import { fixture } from "../web/src/__tests__/pmdoc-fixtures";
import {
  createAsk,
  createComment,
  createIssue,
  createIssueArtifact,
  createPriority,
  createProject,
  patchIssue,
} from "./api";
import { stubbed } from "./stub/stub-test";

/** The editor's library, which the description's `createDoc` and `createEditor` load
 *  (`web/src/features/doc/editor.ts`): the chunk Vite names after the library's entry, `lib.ts`,
 *  with an eight-character hash, and not `lib-headless`, the renderer's engine. */
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

/** Tight, nested, ordered and loose lists, the blocks whose elements the editor and the
 *  renderer's own body draw differently. With the prose above them the description is taller than
 *  the editor's least height (`styles.css`, `.dispatch-description`). */
const LISTS = fixture("lists");

/** How many references the description cites, each drawn as one title (`.dispatch-reference`):
 *  the issue's address, the issue written by its key, the ask, the comment and the document. */
const TITLES = 5;

const test = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const named = await createIssue({ project: "CORE", title: "Curl and TLS" });
  const ask = await createAsk(cited.key, { question: "Which item builds the method?" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  // A document named past the 24em a title is cut at, so the title the editor draws over its
  // address is one line cut with an ellipsis, where its address and its name as plain words each
  // run over more than one.
  const brief = await createIssueArtifact(cited.key, {
    content: "# The brief\n",
    name: "The order of the priorities, with the quotes of each ruling made on it since the first brief.md",
  });
  // Production's shape: prose of 300 to 2,200 characters holding a few references, the
  // references written as their addresses and an issue as its bare key.
  const description = [
    `Maintainers enroll open-source projects, and the team answers them: sign-ups and inbound requests, the external pull requests, publishing chosen work to the public repository, and the licence and provenance records of what it publishes. This priority is not the method that makes the work; the method is the item "Build a method for the work" (dispatch://${cited.key}/ask/${ask.id}). Placed directly below customer sales, which were deleted on 2026-11-21, so it now follows ${named.key} (dispatch://${cited.key}/comment/${comment.id}).`,
    "",
    `From the brief approved on 2026-11-19, corrected to the rulings of 2026-11-21: dispatch://${cited.key}/artifact/${brief.artifact.slug}@v1.`,
    `The order of 2026-11-17, with its quotes, is dispatch://${cited.key}.`,
    "",
    LISTS.markdown,
  ].join("\n");
  const priority = await createPriority({
    description,
    owner: "alice",
    title: "Description drawn before its editor",
  });
  for (const title of ["First work item", "Second work item", "Third work item"]) {
    const issue = await createIssue({ project: "CORE", title });
    await patchIssue(issue.key, { advances: [priority.id] });
  }
  return {
    ask: ask.id,
    brief: brief.artifact.slug,
    cited: cited.key,
    comment: comment.id,
    named: named.key,
    priority: priority.id,
  };
});

declare global {
  interface Window {
    /** The work table's first row's top in each frame it differed from the frame before, from
     *  the first frame that drew the row (the row's init script below). */
    firstRowTops?: number[];
    /** How many references' titles the description's card drew in the first frame that drew
     *  the work table's first row. */
    titlesAtFirstRow?: number;
  }
}

// The description's card stands above the work table. Its editor is built only once the editor's
// library has loaded, which can be after the table's first rows are drawn, and the editor draws
// each reference as its target's title, on one line, which rewraps the paragraph that holds it.
// The table draws its first page of rows before its whole read answers, and what waits for that
// read - the links out of the scope above the table, its status bar - can come after the rows too.
// Both the library and the whole read are held here until the first row is on the page, so each
// lands after it, and the row's top, read in every frame from the first that draws it, must not
// change until the editor holds the description with every reference drawn as its title. The
// titles come with the priorities read, so the page reads none of the description's references
// itself.
test("the priority page's first row stays where it first stood while the description's editor is built and draws its references @pr", async ({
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
  // Every read the page makes of a record the description cites: one of a batch of reads
  // (`/reference-reads`, each `read=` the path of one), or a read of its own.
  const cites = [
    `/api/v1/asks/${scene.ask}`,
    `/api/v1/comments/${scene.comment}`,
    `/api/v1/issues/${scene.cited}/summary`,
    `/api/v1/issues/${scene.named}/summary`,
  ];
  const readsOfCited: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    const reads = url.pathname.endsWith("/reference-reads")
      ? url.searchParams.getAll("read")
      : [url.pathname];
    for (const read of reads) {
      if (cites.some((cited) => read.startsWith(cited))) readsOfCited.push(read);
    }
  });
  // Read before each frame is painted, so a row that moves for one frame and back is read too.
  await page.addInitScript(() => {
    const tops: number[] = [];
    window.firstRowTops = tops;
    const read = () => {
      const top = document
        .querySelector('[aria-label="Work advancing this priority"] [data-issue-row]')
        ?.getBoundingClientRect().top;
      if (top !== undefined && top !== tops.at(-1)) tops.push(top);
      if (top !== undefined && window.titlesAtFirstRow === undefined) {
        window.titlesAtFirstRow = document.querySelectorAll(
          'section[aria-label="Description"] .dispatch-reference'
        ).length;
      }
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
  // The editor draws each reference written as its address as a title once it holds its name:
  // the ask's and the comment's citations, the document's name and the issue's status mark and
  // key. The row's tops are read once all four stand in the editor.
  for (const address of [
    `dispatch://${scene.cited}/ask/${scene.ask}`,
    `dispatch://${scene.cited}/comment/${scene.comment}`,
    `dispatch://${scene.cited}/artifact/${scene.brief}@v1`,
    `dispatch://${scene.cited}`,
  ]) {
    await expect(
      editor.locator(`.dispatch-reference[data-dispatch-href="${address}"]`),
      `the editor's title of ${address}`
    ).toHaveCount(1);
  }
  expect(
    await page.evaluate(() => window.firstRowTops ?? []),
    "the first row's top in each frame from its first until the editor holds the description with its references' titles"
  ).toHaveLength(1);
  // The issue the description writes as its bare key is drawn as its status mark and key too.
  await expect(editor.locator(".dispatch-reference")).toHaveCount(TITLES);
  expect(readsOfCited, "the page's reads of the records the description cites").toEqual([]);
  expect(
    await page.evaluate(() => window.titlesAtFirstRow),
    "the references' titles the description drew in the first frame of the first row"
  ).toBe(TITLES);
});
