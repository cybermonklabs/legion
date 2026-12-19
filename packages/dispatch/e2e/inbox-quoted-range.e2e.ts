/** @stack real the pane draws each document from its live room with the comment's mark lit in it,
 *  and the anchor the server orphans when another session deletes the quoted words is what the pane
 *  falls back to */
import { INBOX_THREAD_KINDS } from "@legion/contracts";
import { DOCUMENT_SETTLE_MS } from "../web/src/features/inbox/column-limit";
import {
  createArtifactComment,
  createComment,
  createIssue,
  createProject,
  createProjectDocument,
  editArtifact,
  listMyReplies,
} from "./api";
import { inboxList, inboxPane, selectRow } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId } from "./inbox-threads";
import { watchLandings } from "./landing";
import { spendPageClock } from "./round-trips";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

/**
 * The reading pane shows a comment on document text inside its document, with the quoted range
 * marked (the in-document pane, R3, check c-quoted-range). A comment on an issue's spec and a
 * comment on a project document each open in their document, at the anchored block, with the
 * thread under that block and the comment's own mark lit and in view. A comment whose words were
 * deleted from the spec draws the thread with its quote and the document page's sentence. The
 * pane reads a document only for a row the reader selected whose thread opens in it.
 *
 * Everything here is made up: this repository is public, so nothing names a real person, host or
 * project.
 */

/** The spec's first paragraph. Its second sentence holds the words the third comment is on,
 *  which the test deletes. */
const ORPHAN_SENTENCE = "The legacy pager rota ends on Friday.";
const ORPHAN_QUOTE = "legacy pager rota";
const OPENING = `The canary starts in the east region. ${ORPHAN_SENTENCE}`;

/** The spec's second paragraph: long enough to run far past the pane's foot, with the quoted
 *  words at its end, so the pane must bring the mark into view itself. */
const SPEC_QUOTE = "the mirror replays one window";
const LONG_PARAGRAPH = [
  ...Array.from(
    { length: 90 },
    (_, index) =>
      `Retry note ${index + 1}: each lease keeps a clock of its own and a budget of its own.`
  ),
  `At the end of a cold start, ${SPEC_QUOTE} and then stops.`,
].join(" ");

/** The project document's one paragraph. */
const DOCUMENT_QUOTE = "three attempts per lease";
const DOCUMENT_LINE = `The replay budget is ${DOCUMENT_QUOTE}, and then the mirror gives up.`;

/** Where the mark stands against the box the pane scrolls in, as the reader sees it: `inside`
 *  says whether it stands wholly inside, and the numbers say where each edge is, for a failure
 *  to show. */
function markInPaneBox(page: Page, markId: string) {
  return inboxPane(page).evaluate((pane, id) => {
    const scroller = pane.querySelector('[data-testid="inbox-pane-scroller"]');
    const mark = pane.querySelector(`[data-id="${CSS.escape(id)}"]`);
    if (scroller === null || mark === null) return { inside: false, missing: true };
    const box = scroller.getBoundingClientRect();
    const rect = mark.getBoundingClientRect();
    return {
      box: [box.top, box.bottom],
      inside: rect.height > 0 && rect.top >= box.top && rect.bottom <= box.bottom,
      mark: [rect.top, rect.bottom],
      scrollTop: scroller.scrollTop,
    };
  }, markId);
}

/** Whether the thread's slot is drawn directly after the block it is anchored to. */
function threadUnderBlock(anchored: Locator, blockId: string): Promise<boolean> {
  return anchored.evaluate((frame, id) => {
    const slot = frame.querySelector(`[data-dispatch-thread-slot="${CSS.escape(id)}"]`);
    const block = frame.querySelector(`[data-block-id="${CSS.escape(id)}"]`);
    return slot !== null && block !== null && slot.previousElementSibling === block;
  }, blockId);
}

/** A thread somebody else started on a range, which the reader replied in and that person
 *  answered. */
async function seedIssueThread(issueKey: string, quote: string, body: string) {
  const root = await createComment(
    issueKey,
    { anchor: { artifact: "spec", quote }, body },
    { login: "bob" }
  );
  await createComment(issueKey, { body: "Which window do you mean?", reply_to: root.id });
  await createComment(
    issueKey,
    { body: "The last one before the lease ends.", reply_to: root.id },
    { login: "bob" }
  );
  return root;
}

test("the reading pane marks the quoted range of a comment on document text", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${OPENING}\n\n${LONG_PARAGRAPH}\n`,
    title: "Mirror cold start",
  });
  const specRoot = await seedIssueThread(issue.key, SPEC_QUOTE, "Is one window enough?");
  const orphanRoot = await seedIssueThread(issue.key, ORPHAN_QUOTE, "Who holds the pager then?");

  const document = await createProjectDocument("CORE", {
    content: `${DOCUMENT_LINE}\n`,
    name: "replay-budget.md",
  });
  const documentRoot = await createArtifactComment(
    document.artifact.id,
    { anchor: { artifact: document.artifact.slug, quote: DOCUMENT_QUOTE }, body: "Per lease?" },
    { login: "bob" }
  );
  await createArtifactComment(document.artifact.id, {
    body: "Per lease, yes.",
    reply_to: documentRoot.id,
  });
  await createArtifactComment(
    document.artifact.id,
    { body: "Then the budget holds.", reply_to: documentRoot.id },
    { login: "bob" }
  );

  // The third comment's words are deleted from the spec, which orphans its anchor.
  await editArtifact(
    issue.primary_artifact_id,
    { ops: [{ find: ORPHAN_SENTENCE, op: "delete" }], summary: "The pager rota goes" },
    asSession()
  );
  await expect
    .poll(async () => {
      const { rows } = await listMyReplies({ kind: INBOX_THREAD_KINDS, state: "inbox" });
      return rows?.find((row) => row.thread_id === orphanRoot.id)?.anchor?.orphaned;
    })
    .toBe(true);

  const specBlock = specRoot.anchor?.block_id;
  const specMark = specRoot.anchor?.mark_id;
  const documentBlock = documentRoot.anchor?.block_id;
  const documentMark = documentRoot.anchor?.mark_id;
  if (
    specBlock === null ||
    specBlock === undefined ||
    specMark === undefined ||
    documentBlock === null ||
    documentBlock === undefined ||
    documentMark === undefined
  ) {
    throw new Error("a seeded comment was anchored to no block");
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    // The page's clock spends the pane's wait for the selection to stand still at once
    // (`spendPageClock`): installed before the page's first load, so every timer the page sets is
    // the clock's.
    await page.clock.install();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    // Every document read the page sends, `GET /api/v1/artifacts/{id}`, by the document's id.
    const reads: string[] = [];
    page.on("request", (request) => {
      const read = /^\/api\/v1\/artifacts\/([^/]+)$/.exec(new URL(request.url()).pathname);
      if (request.method() === "GET" && read !== null) reads.push(read[1] ?? "");
    });
    const readsOf = (id: string) => reads.filter((read) => read === id).length;
    // Every document a landing read in that route's place, by the document's id. The Inbox's
    // landing carries what the reading column reads of the row its address opens: the document
    // that row's thread opens in is its `page.inbox.opened_reads.artifact`, which the page seeds
    // under the key the pane reads it by (`web/src/api/queries.ts`, `seedInboxOpenedReads`), so
    // the pane asks that document's own route nothing.
    const landings = watchLandings(page);
    const landed = async () =>
      (await landings()).flatMap((answer) => {
        const id = answer.page.inbox?.opened_reads?.artifact?.id;
        return id === undefined ? [] : [id];
      });

    // The spec's thread is the one the address selects, so no other row is selected first.
    await page.goto(`/?item=${encodeURIComponent(replyRowId(specRoot.id))}`);
    await expect(inboxList(page).locator('[data-inbox-row^="reply:"]')).toHaveCount(3);
    const pane = inboxPane(page);

    // The spec's thread: the spec drawn in the pane, the comment's mark lit and holding the
    // quoted words, the mark in the pane's visible box, and the thread under its block.
    const specAnchored = pane.locator(`[data-dispatch-thread-anchor="${specBlock}"]`);
    await expect(specAnchored).toBeVisible();
    await expect(specAnchored.locator(`[data-block-id="${specBlock}"]`)).toContainText(
      LONG_PARAGRAPH.slice(0, 40)
    );
    const specMarked = pane.locator(`[data-id="${specMark}"]`);
    await expect(specMarked).toHaveText(SPEC_QUOTE);
    await expect(specMarked.locator(".dispatch-mark-active")).toHaveCount(1);
    await expect.poll(() => markInPaneBox(page, specMark)).toMatchObject({ inside: true });
    await expect(specAnchored.locator("[data-inbox-thread-body]")).toBeVisible();
    expect(await threadUnderBlock(specAnchored, specBlock)).toBe(true);
    // One read of the spec, and none of the project document, whose row is not selected. The
    // spec's read is the landing's: the address names the spec's thread, so the landing read the
    // document that thread opens in, and the pane asked the document's own route nothing.
    expect(await landed()).toEqual([issue.primary_artifact_id]);
    expect(readsOf(issue.primary_artifact_id)).toBe(0);
    expect(readsOf(document.artifact.id)).toBe(0);

    // The project document's thread, drawn the same way, and the spec's mark no longer lit.
    await selectRow(page, replyRowId(documentRoot.id));
    const documentAnchored = pane.locator(`[data-dispatch-thread-anchor="${documentBlock}"]`);
    await expect(documentAnchored).toBeVisible();
    await expect(documentAnchored.locator(`[data-block-id="${documentBlock}"]`)).toHaveText(
      DOCUMENT_LINE
    );
    const documentMarked = pane.locator(`[data-id="${documentMark}"]`);
    await expect(documentMarked).toHaveText(DOCUMENT_QUOTE);
    await expect(documentMarked.locator(".dispatch-mark-active")).toHaveCount(1);
    await expect(pane.locator(`[data-id="${specMark}"] .dispatch-mark-active`)).toHaveCount(0);
    await expect.poll(() => markInPaneBox(page, documentMark)).toMatchObject({ inside: true });
    await expect(documentAnchored.locator("[data-inbox-thread-body]")).toBeVisible();
    expect(await threadUnderBlock(documentAnchored, documentBlock)).toBe(true);
    // The project document's row was opened by no landing, so the pane read the document on its
    // own route, once, and the spec not at all.
    expect(readsOf(issue.primary_artifact_id)).toBe(0);
    expect(readsOf(document.artifact.id)).toBe(1);

    // The orphaned thread: the thread with its quote, as a card draws it, and the sentence.
    await selectRow(page, replyRowId(orphanRoot.id));
    const fallback = pane.locator("[data-inbox-pane-fallback]");
    await expect(fallback.locator("[data-inbox-thread-quote]")).toHaveText(ORPHAN_QUOTE);
    await expect(fallback).toContainText(
      "Text changed. The selected range no longer exists in this document."
    );
    await expect(fallback.getByText("The last one before the lease ends.")).toBeVisible();
    // The page's clock runs past the time the pane waits for the selection to stand still before
    // it reads a document (`DOCUMENT_SETTLE_MS`), and the round trip after it has every read the
    // page sent by then counted: one for each selected row whose thread opens in its document,
    // and nothing else - the spec's by the landing that opened its row, and the project
    // document's on its own route.
    await spendPageClock(
      page,
      2 * DOCUMENT_SETTLE_MS,
      () => JSON.stringify([...reads].sort()),
      JSON.stringify([document.artifact.id]),
      "the pane read a document of a row whose thread does not open in it"
    );
    expect(await landed()).toEqual([issue.primary_artifact_id]);
  } finally {
    await alice.close();
  }
});

async function referenceBoxes(documentArticle: Locator, blockId: string, text: string) {
  await expect(documentArticle.locator(`[data-block-id="${blockId}"]`)).toHaveText(text);
  await expect(documentArticle.locator(`[data-block-references="${blockId}"]`)).toBeVisible();
  return documentArticle.evaluate(async (article, id) => {
    await document.fonts.ready;
    const block = article.querySelector(`[data-block-id="${CSS.escape(id)}"]`);
    const button = article.querySelector(`[data-block-references="${CSS.escape(id)}"]`);
    if (block === null || button === null) throw new Error("The block or its button is missing.");

    const badge = button.getBoundingClientRect();
    const range = document.createRange();
    // A quote mark can split a line into several text fragments. Read each fragment's box.
    const textNodes = document.createTreeWalker(block, NodeFilter.SHOW_TEXT);
    const textBoxes = [];
    for (let node = textNodes.nextNode(); node !== null; node = textNodes.nextNode()) {
      range.selectNodeContents(node);
      textBoxes.push(...range.getClientRects());
    }
    const box = ({ x, y, width, height }: DOMRect) => ({ height, width, x, y });
    const overlaps = textBoxes
      .map((text) => ({
        height: Math.min(text.bottom, badge.bottom) - Math.max(text.top, badge.top),
        width: Math.min(text.right, badge.right) - Math.max(text.left, badge.left),
      }))
      .filter(({ height, width }) => height > 0 && width > 0);
    return { badge: box(badge), overlaps, text: textBoxes.map(box) };
  }, blockId);
}

test("block reference buttons cover no document text in the Inbox pane or on the Spec page", async ({
  browser,
}, testInfo) => {
  const paragraph = `During a cold start, ${SPEC_QUOTE} before it takes a write. A short pause gives the reader time to inspect the checkpoint.`;
  await createProject({ key: "MIRROR", name: "Mirror" });
  const issue = await createIssue({
    project: "MIRROR",
    spec: `${paragraph}\n`,
    title: "Replay checkpoint",
  });
  const root = await seedIssueThread(issue.key, SPEC_QUOTE, "Does the read wait for the pause?");
  const blockId = root.anchor?.block_id;
  if (blockId === null || blockId === undefined) {
    throw new Error("The seeded comment has no block anchor.");
  }

  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    await page.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
    const paneDocument = inboxPane(page).getByRole("article", { exact: true, name: "Document" });
    const paneBoxes = await referenceBoxes(paneDocument, blockId, paragraph);

    await page.goto(`/issues/${issue.key}/spec`);
    const specDocument = page.getByRole("article", { exact: true, name: "Document" });
    const specBoxes = await referenceBoxes(specDocument, blockId, paragraph);

    for (const [surface, boxes] of [
      ["Inbox pane", paneBoxes],
      ["Spec page", specBoxes],
    ] as const) {
      await testInfo.attach(`${surface} boxes`, {
        body: JSON.stringify(boxes),
        contentType: "application/json",
      });
      expect(boxes.text.length, `${surface}: text fragments measured`).toBeGreaterThan(0);
      expect.soft(boxes.overlaps, `${surface}: Block references button overlaps text`).toEqual([]);
    }
  } finally {
    await alice.close();
  }
});
