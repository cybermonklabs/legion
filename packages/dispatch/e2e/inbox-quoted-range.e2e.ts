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
import { readsBlocks, readsDocument } from "./document-reads";
import { inboxList, inboxPane, openFootConversation, selectRow } from "./inbox-pane";
import { asSession, holdReadMarks, replyRowId } from "./inbox-threads";
import { spendPageClock } from "./round-trips";
import { expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const ORPHAN_SENTENCE = "The legacy pager rota ends on Friday.";
const ORPHAN_QUOTE = "legacy pager rota";
const OPENING = `The canary starts in the east region. ${ORPHAN_SENTENCE}`;

const SPEC_QUOTE = "the mirror replays one window";
const LONG_PARAGRAPH = [
  ...Array.from(
    { length: 90 },
    (_, index) =>
      `Retry note ${index + 1}: each lease keeps a clock of its own and a budget of its own.`
  ),
  `At the end of a cold start, ${SPEC_QUOTE} and then stops.`,
].join(" ");

const DOCUMENT_QUOTE = "three attempts per lease";
const DOCUMENT_LINE = `The replay budget is ${DOCUMENT_QUOTE}, and then the mirror gives up.`;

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

function threadUnderBlock(anchored: Locator, blockId: string): Promise<boolean> {
  return anchored.evaluate((frame, id) => {
    const slot = frame.querySelector(`[data-dispatch-thread-slot="${CSS.escape(id)}"]`);
    const block = frame.querySelector(`[data-block-id="${CSS.escape(id)}"]`);
    return slot !== null && block !== null && slot.previousElementSibling === block;
  }, blockId);
}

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
    await page.clock.install();
    await page.setViewportSize({ height: 900, width: 1440 });
    await holdReadMarks(page);
    const reads: string[] = [];
    page.on("request", (request) => {
      const url = new URL(request.url());
      if (request.method() === "GET" && readsDocument(url)) {
        reads.push(url.pathname.slice(url.pathname.lastIndexOf("/") + 1));
      }
    });
    const readsOf = (id: string) => reads.filter((read) => read === id).length;

    await page.goto(`/?item=${encodeURIComponent(replyRowId(specRoot.id))}`);
    await expect(inboxList(page).locator('[data-inbox-row^="reply:"]')).toHaveCount(3);
    const pane = inboxPane(page);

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
    expect(readsOf(issue.primary_artifact_id)).toBe(1);
    expect(readsOf(document.artifact.id)).toBe(0);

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
    expect(readsOf(issue.primary_artifact_id)).toBe(1);
    expect(readsOf(document.artifact.id)).toBe(1);

    await selectRow(page, replyRowId(orphanRoot.id));
    const fallback = pane.locator("[data-inbox-pane-fallback]");
    await expect(fallback.locator("[data-inbox-thread-quote]")).toHaveText(ORPHAN_QUOTE);
    await expect(fallback).toContainText(
      "Text changed. The selected range no longer exists in this document."
    );
    await expect(fallback.getByText("The last one before the lease ends.")).toBeVisible();
    await spendPageClock(
      page,
      2 * DOCUMENT_SETTLE_MS,
      () => JSON.stringify([...reads].sort()),
      JSON.stringify([document.artifact.id, issue.primary_artifact_id].sort()),
      "the pane read a document of a row whose thread does not open in it"
    );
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

test("a thread opened in its document in the Inbox keeps its place and width when the counts beside the document's blocks arrive, at 1440 and 390 px", async ({
  browser,
}) => {
  await createProject({ key: "MIRROR", name: "Mirror" });
  const issue = await createIssue({
    project: "MIRROR",
    spec: `During a cold start, ${SPEC_QUOTE} before it takes a write.\n`,
    title: "Replay checkpoint",
  });
  const root = await seedIssueThread(issue.key, SPEC_QUOTE, "Does the read wait for the pause?");
  const alice = await asUser(browser, "alice");
  try {
    for (const [width, height] of [
      [1440, 900],
      [390, 844],
    ] as const) {
      const page = await alice.newPage();
      await page.setViewportSize({ height, width });
      await holdReadMarks(page);
      const release = Promise.withResolvers<void>();
      await page.route(
        (url) => readsBlocks(url),
        async (route) => {
          await release.promise;
          await route.continue();
        }
      );
      await page.goto(`/?item=${encodeURIComponent(replyRowId(root.id))}`);
      const pane = inboxPane(page);
      const document = pane.getByRole("article", { exact: true, name: "Document" });
      const thread = document.locator("[data-inbox-thread-body]");
      const replies = pane.locator("[data-held-foot] [data-foot-replies]");
      const count = document.locator("[data-block-references]");
      await expect(thread).toContainText("Does the read wait for the pause?");
      await openFootConversation(pane);
      await expect(replies).toContainText("The last one before the lease ends.");
      await expect(count).toHaveCount(0);
      const sides = (part: Locator) =>
        part.evaluate((element) => {
          const { left, right } = element.getBoundingClientRect();
          return { left, right };
        });
      const before = { replies: await sides(replies), thread: await sides(thread) };
      release.resolve();
      await expect(count).toBeVisible();
      expect(await sides(thread), `the thread at ${width} px`).toEqual(before.thread);
      expect(await sides(replies), `the thread's replies at ${width} px`).toEqual(before.replies);
      await page.close();
    }
  } finally {
    await alice.close();
  }
});
