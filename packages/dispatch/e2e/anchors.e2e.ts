/** @stack real live document edits with the server's anchor state read back */
import type { Page } from "@playwright/test";
import type { Comment } from "../web/src/api/types";

import {
  createIssue,
  createProject,
  editArtifact,
  getArtifactBlocks,
  getArtifactText,
  getComment,
  listComments,
} from "./api";
import {
  barAction,
  deleteEditorText,
  documentEditor,
  markSpan,
  markTexts,
  placeCaret,
  selectEditorText,
} from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

// The server's anchor state after a live write is read back from Node, so the probe ladder is
// this row's own: the default one first sees a fact true at 120 ms at 350 ms.
const PROBE = { intervals: [50, 50, 100, 200, 500] };

// SLOW(>=2s): one document editor, a comment anchored to a block, a reword and a deletion -
// every one a real live write.
// @pr: The live document: a block-anchored comment stays with its block through a reword and a deletion.
test("a block-anchored comment remains with its block through a reword and quote deletion @pr", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Introduction.\n\nTarget passage.\n",
    title: "Block anchored review",
  });
  const alice = await asUser(browser, "alice");

  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Target passage.");

    await selectEditorText(page, "Target passage");
    await barAction(page, "Comment");
    const composer = page.getByRole("form", { name: "Comment composer" });
    await composer.getByLabel("Comment").fill("Keep this precise.");
    await composer.getByRole("button", { exact: true, name: "Send" }).click();
    let comment: Comment | undefined;
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        comment = comments.find((candidate) => candidate.body === "Keep this precise.");
        return comment;
      }, PROBE)
      .toMatchObject({ anchor: { block_id: expect.any(String), orphaned: false } });
    if (comment === undefined || comment.anchor === null || comment.anchor.block_id === null) {
      throw new Error("The saved comment does not have a block anchor.");
    }
    const commentId = comment.id;
    const anchoredBlock = comment.anchor.block_id;

    const gutter = page.getByRole("button", { name: "1 references on block" });
    await expect(gutter).toBeVisible();
    await gutter.click();
    await expect(page.getByText("References for this block")).toBeVisible();
    // The comment mark is not inclusive, so typing over the whole passage drops the mark from the
    // typed words, and the server then orphans the anchor. This row's claim is that a reword that
    // keeps the mark keeps the anchor, so it rewords only the start; the quote then shows that
    // the server has read the reworded words.
    await selectEditorText(page, "Target");
    await page.keyboard.type("Reworded");
    await expect(documentEditor(page)).toContainText("Reworded passage");
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        return comments.find((candidate) => candidate.id === commentId)?.anchor;
      }, PROBE)
      .toMatchObject({ block_id: anchoredBlock, orphaned: false, quote: "Reworded passage" });

    await deleteEditorText(page, "Reworded passage");
    await expect
      .poll(async () => {
        const comments = await listComments(issue.key, issue.primary_artifact_id);
        return comments.find((candidate) => candidate.id === commentId)?.anchor;
      }, PROBE)
      .toMatchObject({ block_id: anchoredBlock, orphaned: true });
  } finally {
    await alice.close();
  }
});

/** The live document's text once the room has settled what it holds: a settlement refreshes the
 *  anchors in the transaction that stores the version, and the live text can show an edit before
 *  that version is stored. */
async function settledMarkdown(artifactId: string, holds: (markdown: string) => boolean) {
  let markdown = "";
  await expect
    .poll(async () => {
      const text = await getArtifactText(artifactId);
      markdown = text.markdown;
      return !text.unsettled && holds(markdown);
    }, PROBE)
    .toBe(true);
  return markdown;
}

/** A comment of `artifactId`'s document with `body`, once the server holds it anchored to a block
 *  and not orphaned. */
async function anchoredComment(issueKey: string, artifactId: string, body: string) {
  let comment: Comment | undefined;
  await expect
    .poll(async () => {
      const comments = await listComments(issueKey, artifactId);
      comment = comments.find((candidate) => candidate.body === body);
      return comment;
    }, PROBE)
    .toMatchObject({ anchor: { block_id: expect.any(String), orphaned: false } });
  if (comment === undefined || comment.anchor === null || comment.anchor.block_id === null) {
    throw new Error("The saved comment does not have a block anchor.");
  }
  return { anchor: comment.anchor, id: comment.id };
}

/** Comments on `quote` through the selection bar and the margin's composer, as Alice does. */
async function commentOn(page: Page, quote: string, body: string): Promise<void> {
  await selectEditorText(page, quote);
  await barAction(page, "Comment");
  const composer = page.getByRole("form", { name: "Comment composer" });
  await composer.getByLabel("Comment").fill(body);
  await composer.getByRole("button", { exact: true, name: "Send" }).click();
}

// SLOW(>=2s): a comment, a copy and paste through the system clipboard and a split of the
// commented paragraph, each a live write the server settles.
// @pr: A copy of commented text pasted above the original leaves the comment on the original's later half after a split.
test("a copy of commented text above the original leaves the comment on the original's later half after a split @pr", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n\nBetween.\n\nAlpha beta gamma.\n",
    title: "Copied comment words",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");

  try {
    await alice.grantPermissions(["clipboard-read", "clipboard-write"]);
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Alpha beta gamma.");
    await commentOn(page, "gamma.", "Hold these words.");
    const { anchor, id } = await anchoredComment(issue.key, artifactId, "Hold these words.");

    await selectEditorText(page, "gamma.");
    await page.keyboard.press("ControlOrMeta+C");
    await placeCaret(page, "before", "Intro.");
    await page.keyboard.press("ControlOrMeta+V");
    await expect(documentEditor(page)).toContainText("gamma.Intro.");
    await placeCaret(page, "before", "gamma.", documentEditor(page).locator("p").nth(2));
    await page.keyboard.press("Enter");
    await settledMarkdown(artifactId, (markdown) => /^gamma\.$/m.test(markdown));

    // One read of the comment and the marks, recorded before any assertion.
    const read = (await getComment(id)).comment;
    const paragraphs = await documentEditor(page)
      .locator("p")
      .evaluateAll((elements) =>
        elements.map((element) => ({
          id: element.getAttribute("data-block-id"),
          text: element.textContent ?? "",
        }))
      );
    const marks = await markTexts(markSpan(page, anchor.mark_id));
    testInfo.annotations.push(
      {
        description: JSON.stringify({ anchor: read.anchor, anchor_block: read.anchor_block }),
        type: "the comment",
      },
      { description: JSON.stringify({ marks, paragraphs }), type: "the marks" }
    );

    const laterHalf = paragraphs.find((paragraph) => paragraph.text === "gamma.");
    const firstHalf = paragraphs.find((paragraph) => paragraph.text.startsWith("Alpha beta"));
    expect(paragraphs[0]?.text).toBe("gamma.Intro.");
    expect(laterHalf?.id).toBeTruthy();
    expect(read.anchor?.block_id).toBe(laterHalf?.id);
    expect(read.anchor_block?.id).toBe(laterHalf?.id);
    expect(read.anchor_block?.id).not.toBe(firstHalf?.id);
    expect(read.anchor_block?.id).not.toBe(paragraphs[0]?.id);
    expect(marks[anchor.mark_id]).toBe("gamma.");
  } finally {
    await alice.close();
  }
});

// SLOW(>=2s): a comment, a copy through the system clipboard, a delete of the paragraph by the
// API and a paste, each a live write the server settles.
// @pr: A saved copy of commented words pasted after their paragraph is deleted leaves the comment orphaned.
test("a saved copy of commented words pasted after their paragraph is deleted leaves the comment orphaned @pr", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Intro.\n\nAlpha beta gamma.\n\nOther text.\n",
    title: "Saved comment words",
  });
  const artifactId = issue.primary_artifact_id;
  const alice = await asUser(browser, "alice");

  try {
    await alice.grantPermissions(["clipboard-read", "clipboard-write"]);
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText("Alpha beta gamma.");
    await commentOn(page, "beta gamma", "Keep these words.");
    const { anchor, id } = await anchoredComment(issue.key, artifactId, "Keep these words.");
    const blockId = anchor.block_id;
    if (blockId === null) throw new Error("The comment's anchor names no block.");

    await selectEditorText(page, "beta gamma");
    await page.keyboard.press("ControlOrMeta+C");
    await editArtifact(artifactId, { ops: [{ block: blockId, op: "delete" }] });
    await settledMarkdown(artifactId, (markdown) => !markdown.includes("Alpha beta gamma."));
    expect((await getArtifactBlocks(artifactId)).map((block) => block.id)).not.toContain(blockId);
    await expect
      .poll(async () => (await getComment(id)).comment.anchor?.orphaned, PROBE)
      .toBe(true);

    await placeCaret(page, "after", "Other text.");
    await page.keyboard.press("ControlOrMeta+V");
    await settledMarkdown(artifactId, (markdown) => markdown.includes("Other text.beta gamma"));

    // One read of the comment and the marks, recorded before any assertion.
    const read = (await getComment(id)).comment;
    const marks = await markTexts(markSpan(page, anchor.mark_id));
    testInfo.annotations.push(
      {
        description: JSON.stringify({ anchor: read.anchor, anchor_block: read.anchor_block }),
        type: "the comment",
      },
      { description: JSON.stringify(marks), type: "the marks" }
    );

    expect(read.anchor?.orphaned).toBe(true);
    expect(read.anchor_block).toBeUndefined();
    expect(marks[anchor.mark_id] ?? "").toBe("");
  } finally {
    await alice.close();
  }
});
