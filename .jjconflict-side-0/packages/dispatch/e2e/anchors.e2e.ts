/** @stack real live document edits with the server's anchor state read back */
import type { Comment } from "../web/src/api/types";

import { createComment, createIssue, createProject, listComments } from "./api";
import { barAction, deleteEditorText, documentEditor, selectEditorText } from "./editor";
import { expect, test } from "./test";
import { asUser } from "./users";

const PROBE = { intervals: [50, 50, 100, 200, 500] };

// SLOW(>=2s): one document editor, a comment anchored to a block, a reword and a deletion -
test("a block-anchored comment remains with its block through a reword and quote deletion", async ({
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

// SLOW(>=2s): a cold load of the spec with its margin, then a tap for each of two controls
test("on a touch screen 1280 px wide, a tap just over Clear filter clears it, and one just under Hide margin hides the margin", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "Introduction.\n\nTarget passage.\n",
    title: "Tap in the margin",
  });
  await createComment(issue.key, {
    anchor: { artifact: "spec", quote: "Target passage" },
    body: "Keep this precise.",
  });
  const context = await asUser(browser, "alice", {
    hasTouch: true,
    viewport: { height: 900, width: 1280 },
  });

  try {
    const page = await context.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    const gutter = page.getByRole("button", { name: "1 references on block" });
    const clear = page.getByRole("button", { exact: true, name: "Clear filter" });
    const hide = page.getByRole("button", { exact: true, name: "Hide margin" });
    await gutter.tap();
    await expect(clear).toBeVisible();
    const over = await clear.boundingBox();
    if (over === null) throw new Error("Clear filter is not drawn");
    await page.touchscreen.tap(over.x + over.width / 2, over.y - 6);
    await expect(clear).toHaveCount(0);

    await gutter.tap();
    await expect(clear).toBeVisible();
    const above = await hide.boundingBox();
    const below = await clear.boundingBox();
    if (above === null || below === null) throw new Error("a control of the margin is not drawn");
    const left = Math.max(above.x, below.x);
    const right = Math.min(above.x + above.width, below.x + below.width);
    expect(right, "Hide margin stands over Clear filter").toBeGreaterThan(left);
    await page.touchscreen.tap((left + right) / 2, above.y + above.height + 7);
    await expect(page.getByTestId("margin-rail")).toBeVisible();
    await expect(clear).toBeHidden();
  } finally {
    await context.close();
  }
});
