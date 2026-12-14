/** @stack real the server decides that a document of an open issue, of a closed issue and of a
 *  project is deleted with its text in it, that every read of it then answers 410
 *  ARTIFACT_DELETED and its owner's include_deleted list its mark, that the primary document and
 *  plan.md are not deletable, and that the restore brings back the text it kept; a reference to it
 *  reads its mark from the names read; each row reads back its own delete and restore on the open
 *  page */
import { expect, type Page, test } from "@playwright/test";

import {
  changeIssueStatus,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  listIssueArtifacts,
} from "./api";
import { documentEditor } from "./editor";
import { navigateInApp } from "./navigate";
import { resetDatabase } from "./seed";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

/** The text each deleted document holds, which its deleted page must not draw and its restore
 *  must bring back. */
const TEXT = "The launch goes out on Monday.";

/** Each `DELETE` of a document the page sends while a row runs, so a row reads whether Cancel
 *  sent anything and whether Delete sent one. */
function recordDeletes(page: Page): string[] {
  const deletes: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "DELETE" && new URL(request.url()).pathname.includes("/artifacts/")) {
      deletes.push(request.url());
    }
  });
  return deletes;
}

/**
 * The whole of one document's delete and restore on its own page, `path`, which shows the
 * document `name` holding `TEXT`: Delete is offered and opens one dialog naming the document;
 * Cancel keeps it and sends nothing; Delete deletes it, and the page reads who deleted it and
 * when, with Restore and none of its text; a reload of the address draws the same page; Restore
 * brings the document back with its text. That no read retries the 410 the reload meets is the
 * client's own rule (`isRetryableQueryError`, `client.test.ts`): a read the page makes again on
 * focus or on the feed's event is no retry, so a count of requests here could not tell them apart.
 */
async function deleteAndRestore(page: Page, path: string, name: string): Promise<void> {
  const deletes = recordDeletes(page);
  const header = page.getByTestId("artifact-header");
  await page.goto(path);
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(header.getByRole("heading", { name })).toBeVisible();

  const remove = header.getByRole("button", { exact: true, name: "Delete" });
  await expect(remove).toBeVisible();
  await remove.click();
  const dialog = page.getByRole("dialog", { name: `Delete ${name}?` });
  await expect(dialog).toContainText(
    "Comments, asks and links on it stay, and Restore brings it back."
  );
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(documentEditor(page)).toContainText(TEXT);
  expect(deletes, "Cancel sent a delete").toEqual([]);

  await remove.click();
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  const deleted = page.getByTestId("deleted-document");
  await expect(deleted.getByRole("heading", { name })).toBeVisible();
  await expect(deleted.getByText(/^Deleted by alice at .+\.$/u)).toBeVisible();
  await expect(deleted.getByRole("button", { name: "Restore" })).toBeVisible();
  await expect(documentEditor(page)).toHaveCount(0);
  await expect(page.getByText(TEXT)).toHaveCount(0);
  await expect(page).toHaveURL(path);
  expect(deletes).toHaveLength(1);

  await page.reload();
  await expect(deleted.getByText(/^Deleted by alice at .+\.$/u)).toBeVisible();
  await expect(deleted.getByRole("button", { name: "Restore" })).toBeVisible();
  await expect(documentEditor(page)).toHaveCount(0);

  await deleted.getByRole("button", { name: "Restore" }).click();
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(header.getByRole("heading", { name })).toBeVisible();
  await expect(deleted).toHaveCount(0);
}

// SLOW(>=2s): the document's live editor mounts twice, around a delete, a reload of the deleted
// page and a restore, each read back from the server on the open page.
test("a document with text on an open issue is deleted from its page, which then offers Restore, and restored", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  await deleteAndRestore(
    page,
    `/issues/${issue.key}/artifacts/${notes.artifact.slug}`,
    notes.artifact.name
  );
});

// SLOW(>=2s): the same delete, reload and restore on a closed issue's document.
test("a document of a closed issue is deleted and restored as one of an open issue is", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Shipped" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  await changeIssueStatus(issue.key, { status: "done" });
  await deleteAndRestore(
    page,
    `/issues/${issue.key}/artifacts/${notes.artifact.slug}`,
    notes.artifact.name
  );
});

// SLOW(>=2s): the same delete, reload and restore on a project's own document page.
test("a project's document is deleted and restored from its own page", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const roadmap = await createProjectDocument("CORE", {
    content: `# Roadmap\n\n${TEXT}\n`,
    name: "Roadmap",
  });
  await deleteAndRestore(
    page,
    `/projects/CORE/documents/${roadmap.artifact.slug}`,
    roadmap.artifact.name
  );
});

// SLOW(>=2s): three document pages and the issue's document list, each with its editor mounted.
test("the primary document and plan.md offer no Delete, where another document of the issue does", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const plan = await createIssueArtifact(issue.key, {
    content: "How it is built.\n",
    name: "plan.md",
  });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  const spec = (await listIssueArtifacts(issue.key)).find((artifact) => artifact.primary);
  if (spec === undefined) throw new Error(`${issue.key} holds no primary document`);
  const deleteButton = page.getByRole("button", { exact: true, name: "Delete" });

  // The rows of the issue's document list: the guard is the row of the document that offers one.
  await page.goto(`/issues/${issue.key}/artifacts`);
  const notesRow = page.getByTestId(`artifact-${notes.artifact.slug}`);
  await expect(notesRow.getByRole("button", { exact: true, name: "Delete" })).toHaveCount(1);
  await expect(
    page.getByTestId(`artifact-${spec.slug}`).getByRole("button", { exact: true, name: "Delete" })
  ).toHaveCount(0);
  await expect(
    page
      .getByTestId(`artifact-${plan.artifact.slug}`)
      .getByRole("button", { exact: true, name: "Delete" })
  ).toHaveCount(0);

  // The pages: the ordinary document's offers Delete, and neither the spec's nor the plan's does.
  await navigateInApp(page, `/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(deleteButton).toHaveCount(1);
  for (const slug of [spec.slug, plan.artifact.slug]) {
    await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
    await expect(documentEditor(page).first()).toBeAttached();
    await expect(deleteButton, `the page of ${slug} offers Delete`).toHaveCount(0);
  }
});

// SLOW(>=2s): two document pages, each with its live editor, around a delete made in the browser.
test("another document's link to a deleted document reads who deleted it", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  const address = `dispatch://${issue.key}/artifact/${notes.artifact.slug}`;
  const citing = await createIssueArtifact(issue.key, {
    content: `# Reading list\n\nRead ${address} first.\n`,
    name: "Reading list",
  });
  const citingPath = `/issues/${issue.key}/artifacts/${citing.artifact.slug}`;
  // The editor draws a reference as a title of its own over the stored address
  // (`reference-decorations.ts` in the editor package).
  const link = documentEditor(page).locator(
    `a.dispatch-reference[data-dispatch-href="${address}"]`
  );

  // Standing, the link reads the document's name, so the row's selector is seen to name it.
  await page.goto(citingPath);
  await expect(link).toHaveText(notes.artifact.name);

  await navigateInApp(page, `/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  await expect(documentEditor(page)).toContainText(TEXT);
  await page
    .getByTestId("artifact-header")
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  await page
    .getByRole("dialog", { name: `Delete ${notes.artifact.name}?` })
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  await expect(page.getByTestId("deleted-document")).toBeVisible();

  await page.goto(citingPath);
  await expect(link).toHaveText("Deleted by alice");
});
