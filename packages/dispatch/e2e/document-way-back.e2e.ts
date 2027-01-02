/** @stack real a correction and two deletes written and then re-read on the open page, the issue's
 *  list and its history; a delete from the document's own page leaves the person on its address,
 *  which the issue's list no longer holds and which offers no way to bring the document back */
import { expect, type Page, test } from "@playwright/test";

import {
  changeIssueStatus,
  claimIssue,
  createIssue,
  createIssueArtifact,
  createProject,
  listIssueArtifacts,
  releaseClaim,
} from "./api";
import { documentEditor, holdFirstRequest } from "./editor";
import { barAction } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { marginShell } from "./issue-page";
import { historyEntries } from "./issue-page-m";
import { onBody } from "./keyboard-issue";
import { resetDatabase } from "./reset";
import { safariPress } from "./safari-press";
import { navigateInApp } from "./sends";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

async function createDocument(page: Page, title: string): Promise<void> {
  await (await barAction(page, "New document")).click();
  const form = page.getByRole("form", { name: "New document" });
  await form.getByRole("textbox", { name: "Title" }).fill(title);
  await form.getByRole("button", { name: "Create" }).click();
}

async function issueDocument(issue: string, slug: string) {
  const document = (await listIssueArtifacts(issue)).find((item) => item.slug === slug);
  if (document === undefined) {
    throw new Error(`the issue ${issue} holds no document ${slug}`);
  }
  return document;
}

// SLOW(>=2s): three documents made in the browser, each with its own editor mounted on the live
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

  await header.getByRole("button", { name: "Correct title" }).click();
  const correction = page.getByRole("form", { name: "Correct title" });
  await correction.getByRole("textbox", { name: "Title" }).fill("Launch notes");
  await correction.getByRole("button", { name: "Save" }).click();
  await expect(header.getByRole("heading", { name: "Launch notes" })).toBeVisible();
  await expect(page).toHaveURL(`${documents}/lauch-notes`);
  expect((await issueDocument(issue.key, "lauch-notes")).name).toBe("Launch notes");

  await navigateInApp(page, documents);
  await expect(page.getByRole("link", { exact: true, name: "Launch notes" })).toBeVisible();
  await expect(page.getByRole("link", { exact: true, name: "Lauch notes" })).toHaveCount(0);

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

  await createDocument(page, "Spare notes");
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await header.getByRole("button", { exact: true, name: "Delete" }).click();
  await page
    .getByRole("dialog", { name: "Delete Spare notes?" })
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  await expect(page.getByText(`No artifact spare-notes on ${issue.key}.`)).toBeVisible();
  await expect(page.getByRole("link", { name: "View artifacts" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Restore" })).toHaveCount(0);
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).not.toContain(
    "spare-notes"
  );

  await navigateInApp(page, `/issues/${issue.key}/activity`);
  const lines = historyEntries(page);
  await expect(lines.filter({ hasText: "renamed Lauch notes to Launch notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Draft notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Spare notes" })).toHaveCount(1);
});

const claimant = { id: "e2e-way-back-claimant", kind: "session" as const };

// SLOW(>=2s): the document's editor mounted on the live document, then a correction held open
test("a correction that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A correction under a released claim",
  });
  const made = await createIssueArtifact(issue.key, {
    content: "Written already.\n",
    name: "Lauch notes",
  });
  await claimIssue(issue.key, { actor: claimant, as: "agent" });
  const correction = await holdFirstRequest(
    page,
    new RegExp(`/api/v2/artifacts/${made.artifact.id}$`),
    { method: "PATCH" }
  );

  await page.goto(`/issues/${issue.key}/artifacts/${made.artifact.slug}`);
  const header = page.getByTestId("artifact-header");
  await expect(documentEditor(page)).toBeAttached();
  await expect(header.getByRole("heading", { name: "Lauch notes" })).toBeVisible();
  const release = marginShell(page).getByRole("button", {
    name: `Release the claim on ${issue.key}`,
  });
  await expect(release).toBeVisible();

  await header.getByRole("button", { name: "Correct title" }).focus();
  await page.keyboard.press("Enter");
  const form = page.getByRole("form", { name: "Correct title" });
  const title = form.getByRole("textbox", { name: "Title" });
  await expect(title).toBeFocused();
  await title.fill("Launch notes");
  await page.keyboard.press("Enter");
  const held = await correction.held;

  await release.focus();
  await expect(release).toBeFocused();
  await releaseClaim(issue.key, { actor: claimant, as: "agent" });
  await expect(release).toHaveCount(0);
  await expect
    .poll(() => onBody(page), "Release went and the focus did not fall to the page's body")
    .toBe(true);
  const offsets = await scrollOffsets(page);
  const before = await offsets();

  await held.continue();
  await expect(header.getByRole("heading", { name: "Launch notes" })).toBeVisible();
  await expect(form, "the correction landed and its form is still open").toHaveCount(0);
  await expectStillOnBody(page, offsets, before, "the correction landed");
});

// SLOW(>=2s): the document's editor mounted on the live document, then two pressed rounds of the
test("a pointer press of the title form's Cancel, then of its Save, as Safari makes it, hands the focus back to Correct title @webkit", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A title corrected by pointer",
  });
  const made = await createIssueArtifact(issue.key, {
    content: "Written already.\n",
    name: "Lauch notes",
  });

  await page.goto(`/issues/${issue.key}/artifacts/${made.artifact.slug}`);
  const header = page.getByTestId("artifact-header");
  await expect(documentEditor(page)).toBeAttached();
  await expect(header.getByRole("heading", { name: "Lauch notes" })).toBeVisible();
  const correct = header.getByRole("button", { name: "Correct title" });
  const form = page.getByRole("form", { name: "Correct title" });
  const title = form.getByRole("textbox", { name: "Title" });

  await safariPress(correct);
  await expect(title).toBeFocused();
  await safariPress(form.getByRole("button", { exact: true, name: "Cancel" }));
  await expect(form, "Cancel was pressed and the form is still open").toHaveCount(0);
  await expect(
    correct,
    "a pointer press of Cancel closed the form and the focus did not go back to Correct title"
  ).toBeFocused();

  await safariPress(correct);
  await expect(title).toBeFocused();
  await title.fill("Launch notes");
  await safariPress(form.getByRole("button", { exact: true, name: "Save" }));
  await expect(header.getByRole("heading", { name: "Launch notes" })).toBeVisible();
  await expect(form, "the correction landed and its form is still open").toHaveCount(0);
  await expect(
    correct,
    "a pointer press of Save closed the form as its correction landed and the focus did not go back to Correct title"
  ).toBeFocused();
});

// SLOW(>=2s): the document's live editor mounts on a closed issue.
test("a document of a closed issue offers its Name version refused and out of the Tab order, saying why, and a press opens nothing", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Shipped" });
  const { artifact } = await createIssueArtifact(issue.key, {
    content: "# Launch notes\n",
    name: "Launch notes",
  });
  await changeIssueStatus(issue.key, { status: "done" });
  await page.goto(`/issues/${issue.key}/artifacts/${artifact.slug}`);
  await expect(documentEditor(page)).toBeAttached();
  const header = page.getByTestId("artifact-header");
  const nameVersion = header.getByRole("button", { exact: true, name: "Name version" });
  const reason = "This issue is closed. Reopen it to name a version.";
  await expect(nameVersion).toHaveAttribute("aria-disabled", "true");
  await expect(nameVersion).toHaveAccessibleDescription(reason);
  await expect(nameVersion).toHaveAttribute("title", reason);
  const remove = header.getByRole("button", { exact: true, name: "Delete" });
  await remove.focus();
  await page.keyboard.press("Tab");
  await expect(page.locator(":focus")).toHaveCount(1);
  await expect(remove).not.toBeFocused();
  await expect(nameVersion).not.toBeFocused();
  await nameVersion.focus();
  await expect(nameVersion).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(page.getByRole("dialog")).toHaveCount(0);
  await expect(nameVersion).toBeFocused();
});
