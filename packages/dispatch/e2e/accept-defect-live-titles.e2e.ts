/** A priority's description draws each reference's title from the read of the priorities
 *  (`description_references`, `PriorityDescription`'s `references`), and the editor reads a seeded
 *  reference no more. A target that changes while the page is open must still be drawn as it now
 *  is, with no reload, as the editor drew it when it read the reference itself: a cited comment its
 *  author deleted, and a cited issue given a new title.
 *
 *  @stack real the delete and the rename are the server's writes, and what reaches the open page is
 *  the server's event over the live socket and the reads it moves */
import { POST_MARK_WORDS } from "../web/src/features/refs/post-marks";
import {
  createComment,
  createIssue,
  createPriority,
  createProject,
  deleteComment,
  patchIssue,
} from "./api";
import { expect, test } from "./test";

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
