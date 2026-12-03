/** the server decides that a file, an image and one earlier version of a file are deleted for
 *  good: each read of the bytes then answers 410 ARTIFACT_DELETED, the owner's list leaves the
 *  file out, the history appends artifact.removed with the version, and the reference reads mark
 *  each link, picture and backlink of it deleted with who and when; each row presses Delete or
 *  Delete version on the file's own page and reads back what the server then answers */
import { expect, type Locator, type Page, test } from "@playwright/test";

import type { ArtifactUploadResponse } from "../web/src/api/types";
import {
  changeIssueStatus,
  createComment,
  createIssue,
  createIssueArtifact,
  createMessage,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  uploadIssueFile,
} from "./api";
import { documentEditor } from "./editor";
import { openIssueDetails } from "./issue-details";
import { ONE_PIXEL_PNG } from "./one-pixel-png";
import { resetDatabase } from "./seed";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

/** An agent's session, which writes the message that links to the file: an issue message is an
 *  agent's post (`activity.e2e.ts`). */
const agent = { actor: { id: "e2e-file-delete", kind: "session" as const }, as: "agent" as const };

/** The bytes of a file the server stores as a file and not a picture: `%PDF-` is no picture's
 *  signature (`download-names.e2e.ts`). Each version holds words of its own, so a read of
 *  version 2 after version 1's delete tells the two apart. */
function pdf(text: string): Uint8Array<ArrayBuffer> {
  return new Uint8Array(Buffer.from(`%PDF-1.4\n% ${text}\n`));
}

/** Uploads `bytes` as the issue file `name`, as alice, through the multipart form the file picker
 *  posts: a new file, or the next version of the file the name finds. */
function uploadPdf(issue: string, name: string, text: string) {
  return uploadIssueFile(issue, { bytes: pdf(text), contentType: "application/pdf", name });
}

/** Uploads ONE_PIXEL_PNG as the project image `name` through the signed-in page, as the multipart
 *  write `download-names.e2e.ts` sends: `page.request` carries the page's session cookie and no
 *  `Origin`, and the server refuses a cookie-authenticated write whose `Origin` is not the
 *  dashboard's (enforceCookieOrigin). */
async function uploadProjectFile(
  page: Page,
  project: string,
  file: { buffer: Buffer; mimeType: string; name: string }
): Promise<ArtifactUploadResponse["artifact"]> {
  const answer = await page.request.post(`/api/v1/projects/${project}/artifacts`, {
    headers: { Origin: dashboardOrigin },
    multipart: { file, name: file.name },
  });
  expect(answer.status(), await answer.text()).toBeLessThan(300);
  return ((await answer.json()) as ArtifactUploadResponse).artifact;
}

/** Each `DELETE` of an artifact the page sends while a row runs, so a row reads whether Cancel
 *  sent anything and whether Delete sent one. */
function recordDeletes(page: Page): string[] {
  const deletes: string[] = [];
  page.on("request", (request) => {
    if (request.method() === "DELETE" && new URL(request.url()).pathname.includes("/artifacts/")) {
      deletes.push(new URL(request.url()).pathname);
    }
  });
  return deletes;
}

/** The status and the body the server answers the page's own session for `path`. */
async function read(page: Page, path: string): Promise<{ status: number; text: string }> {
  const answer = await page.request.get(path);
  return { status: answer.status(), text: await answer.text() };
}

/** Expects `path` to answer 410 ARTIFACT_DELETED naming alice, a time and no restore. */
async function expectGone(page: Page, path: string): Promise<string> {
  const answer = await read(page, path);
  expect(answer.status, `GET ${path}: ${answer.text}`).toBe(410);
  const body = JSON.parse(answer.text) as {
    code: string;
    deleted_at: string;
    deleted_by: { id: string; kind: string };
    error: string;
  };
  expect(body.code).toBe("ARTIFACT_DELETED");
  expect(body.deleted_by).toMatchObject({ id: "alice", kind: "user" });
  expect(body.error).not.toContain("restore");
  return body.deleted_at;
}

/** The file page's header, where Delete and Delete version are. */
function header(page: Page): Locator {
  return page.getByTestId("artifact-header");
}

/** Presses `button` of the file page's header and answers the confirmation it opens, named
 *  `title`, once its linked items are read: the count line or "Nothing links to this file.". */
async function openConfirmation(page: Page, button: string, title: string): Promise<Locator> {
  await header(page).getByRole("button", { exact: true, name: button }).click();
  const dialog = page.getByRole("dialog", { name: title });
  await expect(dialog).toBeVisible();
  await expect(
    dialog.getByText(/items? links? to this file:$|^Nothing links to this file\.$/u)
  ).toBeVisible();
  return dialog;
}

/** A link to the file in a post's or a document's body, read by the address it names: once the
 *  file or the version it pins is deleted it reads `Deleted by alice` in a `[data-post-deleted]`. */
function deletedMark(scope: Locator): Locator {
  return scope.locator("[data-post-deleted]").filter({ hasText: /^Deleted by alice/u });
}

// SLOW(>=2s): the file's page loads three times around two deletes made in the browser, then the
// conversation, a document, the Activity tab and the issue's Details read the deletes back.
test("an issue file's version 1 and then the whole file are deleted from its page, and each link, the history and Referenced by read the deletes", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Ship it" });
  const first = await uploadPdf(issue.key, "report.pdf", "The first draft of the report.");
  const second = await uploadPdf(issue.key, "report.pdf", "The second draft of the report.");
  const { id, name, slug } = first.artifact;
  expect(second.artifact.id).toBe(id);
  const address = `dispatch://${issue.key}/artifact/${slug}`;
  const comment = await createComment(issue.key, { body: `The report is at ${address} now.` });
  const pinned = await createComment(issue.key, {
    body: `The first draft is ${address}@v1 for the record.`,
  });
  const message = await createMessage(
    issue.key,
    { body: `Read ${address} before the review.` },
    agent
  );
  const citing = await createIssueArtifact(issue.key, {
    content: `# Reading list\n\nRead ${address} first.\n`,
    name: "Reading list",
  });
  const deletes = recordDeletes(page);
  const filePath = `/issues/${issue.key}/artifacts/${slug}`;
  const bytes = (version: number) => `/api/v1/artifacts/${id}/versions/${version}`;

  // Version 1's page offers Delete version 1; the confirmation names the file and lists what
  // links to it, the comment among them; Cancel sends nothing and the version still serves.
  await page.goto(`${filePath}?v=1`);
  await expect(header(page).getByRole("heading", { name })).toBeVisible();
  let dialog = await openConfirmation(page, "Delete version 1", `Delete version 1 of ${name}?`);
  await expect(dialog).toContainText(
    "Dispatch deletes the bytes of this version. The other versions do not change. You cannot undo it."
  );
  const linked = dialog.getByRole("list", { name: "Linked items" });
  await expect(linked.locator(`a[href*="${comment.id}"]`)).toHaveCount(1);
  await expect(linked.locator(`a[href*="${message.id}"]`)).toHaveCount(1);
  await dialog.getByRole("button", { exact: true, name: "Cancel" }).click();
  await expect(dialog).toHaveCount(0);
  expect(deletes, "Cancel sent a delete").toEqual([]);
  await expect(page.getByTestId("deleted-version")).toHaveCount(0);
  expect((await read(page, bytes(1))).text).toContain("The first draft of the report.");

  // Delete version 1: its page reads who deleted it and when, and version 2 still serves its bytes.
  dialog = await openConfirmation(page, "Delete version 1", `Delete version 1 of ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  const deletedVersion = page.getByTestId("deleted-version");
  await expect(deletedVersion).toContainText(
    new RegExp(`^Version 1 of ${name.replace(".", "\\.")} was deleted by alice at .+\\.`, "u")
  );
  await expect(deletedVersion.getByRole("img")).toHaveCount(0);
  await expect(deletedVersion.getByRole("link", { name: /^Download/u })).toHaveCount(0);
  expect(deletes).toEqual([`/api/v1/artifacts/${id}/versions/1`]);
  await expectGone(page, bytes(1));
  const live = await read(page, bytes(2));
  expect(live.status).toBe(200);
  expect(live.text).toContain("The second draft of the report.");

  // The comment that pins version 1 reads it deleted; the one that names the file still reads
  // the file's name, since the file is live.
  await page.goto(`/issues/${issue.key}/conversation`);
  const pinnedTurn = page.locator(`[data-turn="comment:${pinned.id}"]`);
  const commentTurn = page.locator(`[data-turn="comment:${comment.id}"]`);
  await expect(deletedMark(pinnedTurn)).toHaveCount(1);
  await expect(commentTurn).toContainText(name);
  await expect(deletedMark(commentTurn)).toHaveCount(0);

  // The whole file: Delete on its page, one confirmation, then the issue's list without it.
  await page.goto(filePath);
  dialog = await openConfirmation(page, "Delete", `Delete ${name}?`);
  await expect(dialog).toContainText(
    "Dispatch deletes every version of this file and its bytes. The history keeps a record of the delete. You cannot undo it."
  );
  await expect(
    dialog.getByRole("list", { name: "Linked items" }).locator(`a[href*="${comment.id}"]`)
  ).toHaveCount(1);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts`);
  await expect(page.getByTestId(`artifact-${citing.artifact.slug}`)).toBeVisible();
  await expect(page.getByTestId(`artifact-${slug}`)).toHaveCount(0);
  expect(deletes).toEqual([`/api/v1/artifacts/${id}/versions/1`, `/api/v1/artifacts/${id}`]);
  const deletedAt = await expectGone(page, `/api/v1/artifacts/${id}`);
  await expectGone(page, bytes(2));

  // The file's page reads who deleted it and when, and offers no Restore.
  await page.goto(filePath);
  const deleted = page.getByTestId("deleted-document");
  await expect(deleted).toContainText(
    new RegExp(`${name.replace(".", "\\.")} was deleted by alice at .+\\.`, "u")
  );
  await expect(deleted.getByRole("button", { name: "Restore" })).toHaveCount(0);

  // Each link reads Deleted: the comment's, the pinned comment's, the message's and the
  // document's.
  await page.goto(`/issues/${issue.key}/conversation`);
  await expect(deletedMark(commentTurn)).toHaveCount(1);
  await expect(deletedMark(pinnedTurn)).toHaveCount(1);
  await expect(deletedMark(page.locator(`[data-turn="message:${message.id}"]`))).toHaveCount(1);
  await page.goto(`/issues/${issue.key}/artifacts/${citing.artifact.slug}`);
  await expect(
    documentEditor(page).locator(`a.dispatch-reference[data-dispatch-href="${address}"]`)
  ).toHaveText("Deleted by alice");

  // The history holds both deletes, the version in the first, each by alice.
  await page.goto(`/issues/${issue.key}`);
  await page.getByRole("tab", { name: "Activity" }).click();
  const rows = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
  const versionLine = rows.filter({ hasText: `removed version 1 of ${name}` });
  const fileLine = rows.filter({ hasText: `removed ${name}` });
  await expect(versionLine).toHaveCount(1);
  await expect(fileLine).toHaveCount(1);
  await expect(versionLine).toContainText("alice");
  await expect(fileLine).toContainText("alice");

  // The issue's Referenced by panel keeps the attached file and shows it deleted, with who and
  // when.
  await openIssueDetails(page);
  await page
    .getByTestId("issue-header")
    .getByRole("button", { name: /^Referenced by/u })
    .click();
  const references = page.getByTestId("issue-header").getByRole("region", {
    name: "Referenced by",
  });
  await expect(deletedMark(references)).toHaveCount(1);
  await expect(references.locator(`time[datetime="${deletedAt}"]`)).toHaveCount(1);
});

// SLOW(>=2s): a project document with its picture's editor loads twice around the image's page,
// whose delete is made in the browser.
test("a project image drawn in a document is deleted from its page, which lands on the documents list, and the document then draws Deleted with no request for the bytes", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const image = await uploadProjectFile(page, "CORE", {
    buffer: Buffer.from(ONE_PIXEL_PNG, "base64"),
    mimeType: "image/png",
    name: "diagram.png",
  });
  const pinnedAddress = `dispatch://CORE/artifact/${image.slug}@v1`;
  const latestAddress = `dispatch://CORE/artifact/${image.slug}`;
  const design = await createProjectDocument("CORE", {
    content: `# Design\n\n![diagram.png](${pinnedAddress})\n\n![latest diagram](${latestAddress})\n\nBelow the pictures.\n`,
    name: "Design",
  });
  const designPath = `/projects/CORE/documents/${design.artifact.slug}`;
  const pinnedPicture = documentEditor(page).locator(
    `[data-dispatch-doc-picture="${pinnedAddress}"]`
  );
  const latestPicture = documentEditor(page).locator(
    `[data-dispatch-doc-picture="${latestAddress}"]`
  );

  // The document draws both pictures, so the browser holds the pinned version's bytes, which the
  // server lets it keep for a year.
  await page.goto(designPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  for (const picture of [pinnedPicture, latestPicture]) {
    const img = picture.locator("img");
    await img.scrollIntoViewIfNeeded();
    await expect
      .poll(() => img.evaluate((element: HTMLImageElement) => element.naturalWidth))
      .toBeGreaterThan(0);
  }

  // The image's own page deletes it, and lands on the project's documents list without it.
  await page.goto(`/projects/CORE/documents/${image.slug}`);
  await expect(header(page).getByRole("heading", { name: image.name })).toBeVisible();
  const dialog = await openConfirmation(page, "Delete", `Delete ${image.name}?`);
  await expect(
    dialog.getByRole("list", { name: "Linked items" }).locator(`a[href*="${design.artifact.slug}"]`)
  ).toHaveCount(1);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL("/projects/CORE/documents");
  await expect(page.getByText("Design", { exact: true }).first()).toBeVisible();
  await expect(page.getByText(image.name, { exact: true })).toHaveCount(0);
  await expectGone(page, `/api/v1/artifacts/${image.id}/versions/1`);

  // Opened again, the document draws Deleted where each picture was and asks for no byte.
  const byteReads: string[] = [];
  page.on("request", (request) => {
    const path = new URL(request.url()).pathname;
    if (
      path.includes(`/artifacts/${image.slug}/versions/`) ||
      path.includes(`/artifacts/${image.id}/versions/`)
    ) {
      byteReads.push(path);
    }
  });
  await page.goto(designPath);
  await expect(documentEditor(page)).toContainText("Below the pictures.");
  for (const picture of [pinnedPicture, latestPicture]) {
    await picture.scrollIntoViewIfNeeded();
    await expect(deletedMark(picture)).toHaveCount(1);
    await expect(picture.locator("img")).toHaveCount(0);
  }
  expect(byteReads, "the page asked for the deleted image's bytes").toEqual([]);
});

// SLOW(>=2s): the file's page and the project's documents list, around a delete made in the
// browser.
test("a project file is deleted from its page, which lands on the project's documents list", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const roadmap = await createProjectDocument("CORE", { content: "# Roadmap\n", name: "Roadmap" });
  const file = await uploadProjectFile(page, "CORE", {
    buffer: Buffer.from(pdf("The budget for the quarter.")),
    mimeType: "application/pdf",
    name: "budget.pdf",
  });

  await page.goto(`/projects/CORE/documents/${file.slug}`);
  await expect(header(page).getByRole("heading", { name: file.name })).toBeVisible();
  const dialog = await openConfirmation(page, "Delete", `Delete ${file.name}?`);
  await expect(dialog.getByText("Nothing links to this file.")).toBeVisible();
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(page).toHaveURL("/projects/CORE/documents");
  await expect(page.getByText(roadmap.artifact.name, { exact: true }).first()).toBeVisible();
  await expect(page.getByText(file.name, { exact: true })).toHaveCount(0);
  await expectGone(page, `/api/v1/artifacts/${file.id}`);

  await page.goto(`/projects/CORE/documents/${file.slug}`);
  await expect(page.getByTestId("deleted-document")).toContainText(
    /budget\.pdf was deleted by alice at .+\./u
  );
});

// SLOW(>=2s): the closed issue's file page and its Artifacts tab, around a delete made in the
// browser.
test("a file of a closed issue is deleted from its page as one of an open issue is", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", spec: "# Launch\n", title: "Shipped" });
  const uploaded = await uploadPdf(issue.key, "bundle.pdf", "The bundle that shipped.");
  await changeIssueStatus(issue.key, { status: "done" });
  const { id, name, slug } = uploaded.artifact;

  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  await expect(header(page).getByRole("heading", { name })).toBeVisible();
  const dialog = await openConfirmation(page, "Delete", `Delete ${name}?`);
  await dialog.getByRole("button", { exact: true, name: "Delete" }).click();
  await expect(dialog.getByRole("alert")).toHaveCount(0);
  await expect(page).toHaveURL(`/issues/${issue.key}/artifacts`);
  await expect(page.getByTestId(`artifact-${slug}`)).toHaveCount(0);
  await expectGone(page, `/api/v1/artifacts/${id}`);

  await page.goto(`/issues/${issue.key}/artifacts/${slug}`);
  await expect(page.getByTestId("deleted-document")).toContainText(
    /bundle\.pdf was deleted by alice at .+\./u
  );
});
