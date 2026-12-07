/** @stack real a correction and two removals written and then re-read on the open page, the issue's
 *  list and its Activity; the refused removal is the server's judgement that the document holds
 *  writing, which only a settled version makes true */
import { expect, type Page, test } from "@playwright/test";

import { NETWORK_ERROR_MESSAGE, REQUEST_DEADLINE_MS } from "../web/src/api/client";
import { ARTIFACTS_NOT_LOADED } from "../web/src/features/artifacts/DocumentWayBack";
import {
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  listIssueArtifacts,
} from "./api";
import { documentEditor } from "./editor";
import { barAction } from "./filters";
import { pendingWrites } from "./keyed-writes";
import { landOffline, retryOffline } from "./offline-writes";
import { runPast } from "./page-clock";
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

// SLOW(>=2s): four documents made in the browser, each with its own editor mounted on the live
// document, the settlement that versions what was typed into the fourth, and the issue's whole
// Activity read after them.
test("a document's title is corrected and a document made by mistake is removed, from its row and from its own page", async ({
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

  // A second document, made by mistake and removed from its row in that list.
  await createDocument(page, "Draft notes");
  await expect(page).toHaveURL(`${documents}/draft-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await navigateInApp(page, documents);
  const draftRow = page.getByTestId("artifact-draft-notes");
  await draftRow.getByRole("button", { name: "Remove" }).click();
  await expect(draftRow).toHaveCount(0);

  // A third, removed from its own page: the person stays on the address the issue no longer
  // holds, where the panel says the document is gone rather than failing to load.
  await createDocument(page, "Spare notes");
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  await expect(documentEditor(page)).toBeAttached();
  await header.getByRole("button", { name: "Remove" }).click();
  await expect(page.getByText(`No artifact spare-notes on ${issue.key}.`)).toBeVisible();
  await expect(page).toHaveURL(`${documents}/spare-notes`);
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).not.toContain(
    "spare-notes"
  );

  // A fourth the person wrote in: the removal is refused in words that say so, and the document
  // is still there after it.
  await navigateInApp(page, documents);
  await createDocument(page, "Kept notes");
  await expect(page).toHaveURL(`${documents}/kept-notes`);
  await expect(documentEditor(page)).toBeAttached();
  // An empty document holds no text a caret can enter, so the first line is typed where the
  // click puts the caret rather than after text (`typeAtEnd` throws on it).
  await documentEditor(page).click();
  await page.keyboard.type("A line nobody is to lose.");
  const kept = await issueDocument(issue.key, "kept-notes");
  // The writing is the server's to see, so the row waits for the settlement that versions it.
  await expect
    .poll(async () => (await getArtifact(kept.id)).versions?.length ?? 0)
    .toBeGreaterThan(1);
  await header.getByRole("button", { name: "Remove" }).click();
  await expect(header.getByRole("alert")).toHaveText(
    "artifact kept-notes (Kept notes) is not untouched: it holds writing; a document is removed " +
      "only while it holds nothing"
  );
  await expect(header.getByRole("heading", { name: "Kept notes" })).toBeVisible();
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).toContain("kept-notes");

  // What the issue records of all of it: one line for the correction, naming both titles, and
  // one for each removal, naming the document.
  await page.getByRole("tab", { name: "Activity" }).click();
  const lines = page.getByRole("list", { name: "Issue activity" }).getByRole("listitem");
  await expect(lines.filter({ hasText: "renamed Lauch notes to Launch notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Draft notes" })).toHaveCount(1);
  await expect(lines.filter({ hasText: "removed Spare notes" })).toHaveCount(1);
});

// A row's Remove on an issue's Documents tab is held, `Removing…`, through the read of the
// issue's document list its removal starts. The browser goes offline as the removal is sent,
// Dispatch takes it, and the page has its answer offline, so that read is one TanStack pauses and
// never answers (`landOffline`). Remove is let go at the read bound (`REQUEST_DEADLINE_MS`), and
// the row says why the list is not read yet, in the line whose Retry reads the list again under
// the same bound and never removes again; back online, the read lands and the row goes. A row
// that says why in a bare alert with no Retry fails `retryOffline`'s first assertion: the alert
// holds no line of its own.
test("a document's Remove whose removal lands offline is released within the read bound, and its row says why with a Retry that reads the list again", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Removed while offline" });
  const { artifact } = await createIssueArtifact(issue.key, { name: "Draft notes" });
  const reason = `${ARTIFACTS_NOT_LOADED} ${NETWORK_ERROR_MESSAGE}.`;
  const removal = await landOffline(page, `**/api/v1/artifacts/${artifact.id}`, "DELETE");
  await page.clock.install();
  await page.goto(`/issues/${issue.key}/artifacts`);
  const row = page.getByTestId(`artifact-${artifact.slug}`);
  // `Removing…` while the removal and its read are out (`RefusableButton`'s `busy`).
  const remove = row.getByRole("button", { name: /^(Remove|Removing…)$/ });
  const line = row.getByRole("alert").filter({ hasText: ARTIFACTS_NOT_LOADED });
  await expect(remove).toHaveText("Remove");
  try {
    await remove.click();
    // The removal is out, Remove held while it is.
    await expect(pendingWrites(page)).toBeVisible();
    await expect(remove).toHaveText("Removing…");
    await expect(remove).toHaveAttribute("aria-disabled", "true");
    removal.land();
    // The removal landed: the shell's account of it goes as it lands, and the hold through the
    // list's read (`onSuccess`) begins in that same task, so the bound is running.
    await expect(pendingWrites(page)).toHaveCount(0);
    await expect(remove).toHaveText("Removing…");

    await runPast(page, REQUEST_DEADLINE_MS);
    await expect(remove, "Remove is still held past the read bound").toHaveText("Remove");
    await expect(remove).not.toHaveAttribute("aria-disabled");
    await expect(row.getByText(reason, { exact: true })).toBeVisible();
    await retryOffline(page, line, reason, "aria-disabled");
  } finally {
    await removal.online();
  }

  // Back online, the read lands and the row goes with the document. The line's Retry read the
  // list again and removed nothing again.
  await expect(row).toHaveCount(0);
  expect(removal.sent()).toBe(1);
});
