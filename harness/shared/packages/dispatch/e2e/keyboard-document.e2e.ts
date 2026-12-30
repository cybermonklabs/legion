/** @stack real comments made from the live document editor */
import { createIssue, createProject, createProjectDocument, listArtifactComments } from "./api";
import {
  composer,
  connectedDot,
  documentEditor,
  expectMark,
  placeCaret,
  selectEditorText,
} from "./editor";
import { nextFrames } from "./frames";
import { modKey } from "./keyboard-palette";
import { commentWithBody } from "./margin-helpers";
import { devices, expect, type Locator, type Page, test } from "./test";
import { asUser } from "./users";

const initialMarkdown = "The quick brown fox";

function commentMarks(page: Page): Locator {
  return documentEditor(page).locator('span[data-proof="comment"][data-id]');
}

test("Ctrl+Alt+M comments on the selected text as the bar's Comment does, and only from the editor", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: initialMarkdown, title: "Chord" });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto(`/issues/${issue.key}/spec`);
    await expect(documentEditor(page)).toContainText(initialMarkdown);
    await expect(connectedDot(page)).toHaveText("connected");
    const form = composer(page);

    await placeCaret(page, "after", "quick");
    await page.keyboard.press(`${await modKey(page)}+Alt+KeyM`);
    await nextFrames(page);
    await expect(form).toHaveCount(0);
    await expect(commentMarks(page)).toHaveCount(0);
    await expect(documentEditor(page)).toHaveText(initialMarkdown);

    await selectEditorText(page, "brown");
    await page.keyboard.press(`${await modKey(page)}+Alt+KeyM`);
    await expect(form).toContainText("brown");
    await expect(form.getByLabel("Comment")).toBeFocused();
    await expect(commentMarks(page)).toHaveCount(1);
    const markId = await commentMarks(page).getAttribute("data-id");

    await page.keyboard.type("Why brown?");
    await page.keyboard.press(`${await modKey(page)}+Alt+KeyM`);
    await nextFrames(page);
    await expect(form.getByLabel("Comment")).toHaveValue("Why brown?");
    await expect(form).toHaveCount(1);
    await expect(commentMarks(page)).toHaveCount(1);
    await expect(commentMarks(page)).toHaveAttribute("data-id", markId ?? "");

    await form.getByRole("button", { exact: true, name: "Send" }).click();
    const comment = await commentWithBody(issue.key, issue.primary_artifact_id, "Why brown?");
    expect(comment.anchor).toMatchObject({ mark_id: markId, quote: "brown" });
    await expectMark(page, markId ?? "", "brown");
  } finally {
    await alice.close();
  }
});

test("Ctrl+Alt+M comments on a project document", async ({ browser }) => {
  await createProject({ key: "CORE", name: "Core" });
  const created = await createProjectDocument("CORE", {
    content: "# Handbook\n\nThe quick brown fox\n",
    name: "Handbook",
  });
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.goto("/projects/CORE/documents/handbook");
    await expect(documentEditor(page)).toContainText("The quick brown fox");
    await expect(connectedDot(page)).toHaveText("connected");
    const form = composer(page);

    await selectEditorText(page, "quick");
    await page.keyboard.press(`${await modKey(page)}+Alt+KeyM`);
    await form.getByLabel("Comment").fill("Which quick?");
    await form.getByRole("button", { exact: true, name: "Send" }).click();
    await expect
      .poll(async () =>
        (await listArtifactComments(created.artifact.id)).map((item) => [
          item.body,
          item.anchor?.quote,
        ])
      )
      .toEqual([["Which quick?", "quick"]]);
  } finally {
    await alice.close();
  }
});

test.describe("under a Mac user agent", () => {
  test.use({ userAgent: devices["iPhone 13"].userAgent });

  test("Cmd+Option+M comments on a project document on a Mac user agent", async ({ page }) => {
    await createProject({ key: "CORE", name: "Core" });
    await createProjectDocument("CORE", {
      content: "# Handbook\n\nThe quick brown fox\n",
      name: "Handbook",
    });
    await page.goto("/projects/CORE/documents/handbook");
    await expect(documentEditor(page)).toContainText("The quick brown fox");
    await expect(connectedDot(page)).toHaveText("connected");
    const form = composer(page);

    await selectEditorText(page, "fox");
    await documentEditor(page).dispatchEvent("keydown", {
      altKey: true,
      bubbles: true,
      cancelable: true,
      code: "KeyM",
      key: "µ",
      metaKey: true,
    });
    await expect(form).toContainText("fox");
    await expect(form.getByLabel("Comment")).toBeFocused();
  });
});
