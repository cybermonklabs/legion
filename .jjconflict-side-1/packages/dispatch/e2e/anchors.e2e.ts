/** @stack real live document edits with the server's anchor state read back */
import type { Comment } from "../web/src/api/types";

import { createIssue, createProject, listComments } from "./api";
import { barAction, deleteEditorText, documentEditor, selectEditorText } from "./editor";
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
