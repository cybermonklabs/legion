/** @stack real the server decides that a person removes an untouched document of an open issue for
 *  good, after which every read of it by id answers 404 and its name is free; that it refuses the
 *  delete of a document with text and of one another document links to, with its own sentence;
 *  that a closed issue's document and a project's document take no delete, and the primary
 *  document and plan.md offer none; each row reads back what its page shows of it */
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
import { answerOf, REMOVED_TEXT } from "./kept-edits";
import { navigateInApp } from "./navigate";
import { resetDatabase } from "./reset";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

/** The text a written document holds, which its delete must not take. */
const TEXT = "The launch goes out on Monday.";

/** What the delete dialog says of every delete. */
const PERMANENT =
  "Removal is permanent: Dispatch keeps no copy of this document, and nothing brings it back.";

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

/** The next answer the page gets to a `DELETE` of the document `id`. */
function deleteAnswer(page: Page, id: string) {
  return page.waitForResponse(
    (response) =>
      response.request().method() === "DELETE" &&
      new URL(response.url()).pathname.endsWith(`/artifacts/${id}`)
  );
}

// SLOW(>=2s): the document's live editor mounts, a dialog is cancelled and confirmed, and every
// read of the removed document is made again, through the page and the API.
test("an untouched document of an open issue is deleted from its page, which says the removal is permanent, and is gone for good", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const { id, name, slug } = spare.artifact;
  const path = `/issues/${issue.key}/artifacts/${slug}`;
  const deletes = recordDeletes(page);
  const header = page.getByTestId("artifact-header");
  await page.goto(path);
  await expect(documentEditor(page)).toBeAttached();
  await expect(header.getByRole("heading", { name })).toBeVisible();

  const remove = header.getByRole("button", { exact: true, name: "Delete" });
  await remove.click();
  const dialog = page.getByRole("dialog", { name: `Delete ${name}?` });
  await expect(dialog).toContainText(PERMANENT);
  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(header.getByRole("heading", { name })).toBeVisible();
  expect(deletes, "Cancel sent a delete").toEqual([]);

  await remove.click();
  const answered = deleteAnswer(page, id);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  expect((await answered).status()).toBe(204);
  expect(deletes).toHaveLength(1);
  // The page goes back to the document's own address, which the issue's list no longer holds.
  await expect(page).toHaveURL(path);
  await expect(page.getByText(`No artifact ${slug} on ${issue.key}.`)).toBeVisible();
  await expect(page.getByRole("link", { name: "View artifacts" })).toBeVisible();
  await expect(page.getByRole("button", { name: "Restore" })).toHaveCount(0);
  await expect(documentEditor(page)).toHaveCount(0);

  const origin = new URL(page.url()).origin;
  expect(await answerOf(await page.request.get(`${origin}/api/v1/artifacts/${id}/text`))).toEqual({
    code: "404 ARTIFACT_TEXT_NOT_FOUND",
    said: REMOVED_TEXT,
  });
  expect((await answerOf(await page.request.get(`${origin}/api/v1/artifacts/${id}`))).code).toBe(
    "404 ARTIFACT_NOT_FOUND"
  );
  expect((await listIssueArtifacts(issue.key)).map((artifact) => artifact.id)).not.toContain(id);
  await page.reload();
  await expect(page.getByText(`No artifact ${slug} on ${issue.key}.`)).toBeVisible();

  // The name is free: a new document takes it, and its address.
  const again = await createIssueArtifact(issue.key, { content: "", name });
  expect(again.artifact.id).not.toBe(id);
  expect(again.artifact.slug).toBe(slug);
});

// SLOW(>=2s): the document's live editor mounts, and its dialog meets the server's refusal.
test("a document with text is refused its delete with the server's sentence, in the dialog and beside Delete after Cancel, and keeps its text", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const notes = await createIssueArtifact(issue.key, {
    content: `# Launch notes\n\n${TEXT}\n`,
    name: "Launch notes",
  });
  const { id, name } = notes.artifact;
  await page.goto(`/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  await expect(documentEditor(page)).toContainText(TEXT);
  const header = page.getByTestId("artifact-header");
  const remove = header.getByRole("button", { exact: true, name: "Delete" });
  await remove.click();
  const dialog = page.getByRole("dialog", { name: `Delete ${name}?` });
  const answered = deleteAnswer(page, id);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  const refusal = await answerOf(await answered);
  expect(refusal.code).toBe("409 ARTIFACT_NOT_UNTOUCHED");
  await expect(dialog.getByRole("alert")).toHaveText(refusal.said);

  await dialog.getByRole("button", { name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  await expect(page.getByRole("alert").filter({ hasText: refusal.said })).toBeVisible();
  await expect(documentEditor(page)).toContainText(TEXT);
  await page.reload();
  await expect(documentEditor(page)).toContainText(TEXT);
});

// SLOW(>=2s): the document's live editor mounts on a closed issue.
test("a document of a closed issue offers its Delete refused, saying why, and a press sends nothing", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Shipped" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  await changeIssueStatus(issue.key, { status: "done" });
  const deletes = recordDeletes(page);
  await page.goto(`/issues/${issue.key}/artifacts/${spare.artifact.slug}`);
  await expect(documentEditor(page)).toBeAttached();
  const remove = page
    .getByTestId("artifact-header")
    .getByRole("button", { exact: true, name: "Delete" });
  await expect(remove).toHaveAttribute("aria-disabled", "true");
  await expect(remove).toHaveAccessibleDescription(
    "This issue is closed. Reopen it to delete this document."
  );
  // Playwright waits out a click on an `aria-disabled` button, so the refused press is forced.
  await remove.click({ force: true });
  await expect(page.getByRole("dialog", { name: `Delete ${spare.artifact.name}?` })).toHaveCount(0);
  expect(deletes, "the refused press sent a delete").toEqual([]);
});

// SLOW(>=2s): four document pages and the issue's document list, each with its editor mounted.
test("the primary document, plan.md and a project's document offer no Delete, where another document of the issue does", async ({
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
  const roadmap = await createProjectDocument("CORE", {
    content: `# Roadmap\n\n${TEXT}\n`,
    name: "Roadmap",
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

  // The pages: the ordinary document's offers Delete, and neither the spec's, the plan's nor the
  // project document's does.
  await navigateInApp(page, `/issues/${issue.key}/artifacts/${notes.artifact.slug}`);
  await expect(documentEditor(page)).toContainText(TEXT);
  await expect(deleteButton).toHaveCount(1);
  for (const path of [
    `/issues/${issue.key}/artifacts/${spec.slug}`,
    `/issues/${issue.key}/artifacts/${plan.artifact.slug}`,
    `/projects/CORE/documents/${roadmap.artifact.slug}`,
  ]) {
    await page.goto(path);
    await expect(documentEditor(page).first()).toBeAttached();
    await expect(deleteButton, `the page of ${path} offers Delete`).toHaveCount(0);
  }
});

// SLOW(>=2s): two document pages, each with its live editor, around a delete refused in the browser.
test("a document another document links to is refused its delete, and the link still reads its name", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const spare = await createIssueArtifact(issue.key, { content: "", name: "Spare notes" });
  const address = `dispatch://${issue.key}/artifact/${spare.artifact.slug}`;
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
  await page.goto(citingPath);
  await expect(link).toHaveText(spare.artifact.name);

  await navigateInApp(page, `/issues/${issue.key}/artifacts/${spare.artifact.slug}`);
  await expect(documentEditor(page)).toBeAttached();
  await page
    .getByTestId("artifact-header")
    .getByRole("button", { exact: true, name: "Delete" })
    .click();
  const dialog = page.getByRole("dialog", { name: `Delete ${spare.artifact.name}?` });
  const answered = deleteAnswer(page, spare.artifact.id);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  const refusal = await answerOf(await answered);
  expect(refusal.code).toBe("409 ARTIFACT_NOT_UNTOUCHED");
  expect(refusal.said).toContain("something in Dispatch links to it");
  await expect(dialog.getByRole("alert")).toHaveText(refusal.said);

  await page.goto(citingPath);
  await expect(link).toHaveText(spare.artifact.name);
});
