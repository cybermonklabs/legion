/** A priority's description against the real stack: what only a server can say about it. A
 *  priority with no description draws its box at the empty editor's height on its page and in
 *  the open row of the priorities table, so nothing under it moves when the editor is built; a
 *  reference drawn from the read of the priorities (`description_references`) is drawn again as
 *  its target now is when the target changes under an open page, with no reload; and the
 *  priorities table's closed rows draw their excerpts' titles from that read, reading none of the
 *  records the descriptions cite. Its stubbed counterpart, `priority-description.stub.e2e.ts`,
 *  holds the page's first row still while a description with references is built.
 *
 *  @stack real the empty description is the server's own text, the delete and the rename are the
 *  server's writes and reach the open page as its events over the live socket and the reads they
 *  move, and the titles a closed row draws are what the server's read of the priorities answers,
 *  counted against every request the page sends */
import { POST_MARK_WORDS } from "../web/src/features/refs/post-marks";

import {
  createAsk,
  createComment,
  createIssue,
  createPriority,
  createProject,
  deleteComment,
  patchIssue,
} from "./api";
import { expect, type Page, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";

/** The editor's library (`web/src/features/doc/editor.ts`): the chunk Vite names after the
 *  library's entry, `lib.ts`, with an eight-character hash, and not `lib-headless`, the
 *  renderer's engine. */
const EDITOR_LIBRARY = /\/assets\/lib-[\w-]{8}\.js$/;

/** A read of one record a description can cite: the batched reads of references, and each kind's
 *  own read of one record. */
const CITED_READ =
  /^\/api\/v[12]\/(reference-targets|reference-reads|references)\b|^\/api\/v1\/issues\/[^/]+\/summary$|^\/api\/v1\/(asks|comments|artifacts)\//;

declare global {
  interface Window {
    /** The watched row's top in each frame it differed from the frame before
     *  (`holdTheEditorAndWatch`). */
    watchedTops?: number[];
  }
}

/** Holds the editor's library until the returned release, and reads `selector`'s top before each
 *  frame is painted, from the first frame that draws it, so a row that moves for one frame and
 *  back is read too. */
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

// The page draws an empty description's box at the empty editor's height before the editor's
// library is in, so the first row of the work under it stands where it will stand once the editor
// is built. The library is held until that row is on the page, so the build lands after it.
// SLOW(>=2s): a priority and two issues written, and the page read until its editor is built.
test("a priority with no description: the first row of its work stays where it first stood while the description's editor is built", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const priority = await createPriority({
    description: "",
    owner: "alice",
    title: "Nothing written",
  });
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

// The priorities table's open row draws an empty description's box at the empty editor's height
// too, so the row under it stands still while the editor is built.
// SLOW(>=2s): two priorities written, and the table read until the open row's editor is built.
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

// The editor reads a reference the read of the priorities named no more, so a target that changes
// under the open page reaches it through that read: the server's event of the change reads the
// priorities again (`prioritiesCiting`), and the title is drawn as the target now is - a cited
// comment its author deleted, and a cited issue given a new title.
// SLOW(>=2s): an issue, a comment and a priority written, the page read, and two writes awaited.
test("a cited comment deleted and a cited issue renamed while a priority's page is open are drawn as they now are, with no reload", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  const priority = await createPriority({
    description: `The order is dispatch://${cited.key}, moved by the note dispatch://${cited.key}/comment/${comment.id} on 2026-11-21.`,
    owner: "alice",
    title: "Cites a comment",
  });
  await page.goto(`/priorities/${priority.id}`);
  const editor = page
    .getByTestId("main-content")
    .getByRole("textbox", { exact: true, name: "Description" });
  const commentTitle = editor.locator(
    `.dispatch-reference[data-dispatch-href="dispatch://${cited.key}/comment/${comment.id}"]`
  );
  const issueTitle = editor.locator(
    `.dispatch-reference[data-dispatch-href="dispatch://${cited.key}"]`
  );
  // The scope: both references are drawn as titles before the writes, the comment's as a live post.
  await expect(commentTitle).toHaveCount(1);
  await expect(commentTitle).not.toContainText(POST_MARK_WORDS.deleted_by);
  await expect(issueTitle).toHaveAttribute("aria-label", new RegExp(cited.title));

  await deleteComment(comment.id);
  await patchIssue(cited.key, { title: "The order, renamed" });

  await expect(commentTitle, "the deleted comment's title, with no reload").toContainText(
    POST_MARK_WORDS.deleted_by
  );
  await expect(issueTitle, "the renamed issue's title, with no reload").toHaveAttribute(
    "aria-label",
    /The order, renamed/
  );
});

// A closed row's excerpt draws its description's start on one line with each reference as its
// title (`PlainText` in `priorities-columns.tsx`), and those titles come in the read of the
// priorities, so the table's first load reads none of the records its descriptions cite: an
// ask, a comment, an issue by its bare key and an issue by its address.
// SLOW(>=2s): an issue, an ask, a comment and a priority written, and the table read until quiet.
test("the priorities table's closed rows read none of the records their descriptions cite", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const cited = await createIssue({ project: "CORE", title: "The order of the priorities" });
  const named = await createIssue({ project: "CORE", title: "Curl and TLS" });
  const ask = await createAsk(cited.key, { question: "Which item builds the method?" });
  const comment = await createComment(cited.key, { body: "The order moved below sales." });
  await createPriority({
    description: `The method is the item (dispatch://${cited.key}/ask/${ask.id}); it follows ${named.key} (dispatch://${cited.key}/comment/${comment.id}), and the order is dispatch://${cited.key}.`,
    owner: "alice",
    title: "Cites four",
  });
  const traffic = watchApiRequests(page);
  await page.goto("/priorities");
  const priorities = page.getByRole("region", { name: "Priorities" });
  // The scope: the row is drawn, closed, with its excerpt.
  await expect(priorities.getByRole("button", { name: "Open #1 Cites four" })).toBeVisible();
  await expect(priorities.getByText(/The method is the item/)).toBeVisible();
  await expectLoadSettled(traffic);
  expect(
    traffic.requests.filter((request) => CITED_READ.test(request.path)),
    "the page's reads of the records its descriptions cite"
  ).toEqual([]);
});
