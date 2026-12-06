/** @stack real a correction and two deletes written and then re-read on the open page, the issue's
 *  list and its Activity; the deleted page reads the server's mark of the delete, who made it and
 *  when */
import { expect, type Page, test } from "@playwright/test";

import { createIssue, createProject, listIssueArtifacts } from "./api";
import { documentEditor } from "./editor";
import { barAction } from "./filters";
import { resetDatabase } from "./seed";
import { navigateInApp } from "./sends";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

/** The whole press a person makes on the Documents tab: `New document`, the title, `Create`. */
async function createDocument(page: Page, title: string): Promise<void> {
  await (await barAction(page, "New document")).click();
  const form = page.getByRole("form", { name: "New document" });
  await form.getByRole("textbox", { name: "Title" }).fill(title);
  await form.getByRole("button", { name: "Create" }).click();
}

/** The issue's document of `slug`, read through the list the Documents tab itself reads. */
async function issueDocument(issue: string, slug: string) {
  const document = (await listIssueArtifacts(issue)).find((item) => item.slug === slug);
  if (document === undefined) {
    throw new Error(`the issue ${issue} holds no document ${slug}`);
  }
  return document;
}

// SLOW(>=2s): three documents made in the browser, each with its own editor mounted on the live
// document, and the issue's whole Activity read after them.
test("a document's title is corrected and a document made by mistake is deleted, from its row and from its own page", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "The two ways back",
  });
  const documents = `/issues/${issue.key}/artifacts`;
  const header = page.getByTestId("artifact-header");

  await page.goto(documents);
  await createDocument(page, "Lauch notes");
  await expect(page).toHaveURL(`${documents}/lauch-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await expect(header.getByRole("heading", { name: "Lauch notes" })).toBeVisible();

  // The correction, from the document's own page.
  await header.getByRole("button", { name: "Correct title" }).click();
  const correction = page.getByRole("form", { name: "Correct title" });
  await correction.getByRole("textbox", { name: "Title" }).fill("Launch notes");
  await correction.getByRole("button", { name: "Save" }).click();
  await expect(header.getByRole("heading", { name: "Launch notes" })).toBeVisible();
  // The write carries the name alone, so the slug does not move: the address every citation of
  // the document holds is the address the person is still on.
  await expect(page).toHaveURL(`${documents}/lauch-notes`);
  expect((await issueDocument(issue.key, "lauch-notes")).name).toBe("Launch notes");

  // The issue's document list, reached without loading the page again, reads the new title too.
  await navigateInApp(page, documents);
  await expect(page.getByRole("link", { exact: true, name: "Launch notes" })).toBeVisible();
  await expect(page.getByRole("link", { exact: true, name: "Lauch notes" })).toHaveCount(0);

  // A second document, made by mistake and deleted from its row in that list, through the
  // dialog the row's Delete opens.
  await createDocument(page, "Draft notes");
  await expect(page).toHaveURL(`${documents}/draft-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await navigateInApp(page, documents);
  const draftRow = page.getByTestId("artifact-draft-notes");
  await draftRow.getByRole("button", { exact: true, name: "Delete" }).click();
  await page
    .getByRole("dialog", { name: "Delete Draft notes?" })
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  await expect(draftRow).toHaveCount(0);

  // A third, deleted from its own page: the person stays on the address the issue's list no
  // longer holds, where the page says who deleted it and offers Restore rather than failing to
  // load. A document with text in it, and the restore, are `document-delete.e2e.ts`'s rows.
  await createDocument(page, "Spare notes");
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await header.getByRole("button", { exact: true, name: "Delete" }).click();
  await page
    .getByRole("dialog", { name: "Delete Spare notes?" })
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  const deleted = page.getByTestId("deleted-document");
  await expect(deleted.getByText(/^Deleted by alice at .+\.$/u)).toBeVisible();
  await expect(deleted.getByRole("button", { name: "Restore" })).toBeVisible();
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).not.toContain(
    "spare-notes"
  );

  // What the issue records of all of it: one line for the correction, naming both titles, and
  // one for each delete, naming the document.
  await page.getByRole("tab", { name: "Activity" }).click();
  const lines = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
  await expect(lines.filter({ hasText: "renamed Lauch notes to Launch notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Draft notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Spare notes" })).toHaveCount(1);
});
