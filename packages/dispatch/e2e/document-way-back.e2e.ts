/** @stack real a correction and two removals written and then re-read on the open page, the issue's
 *  list and its Activity; the refused removal is the server's judgement that the document holds
 *  writing, which only a settled version makes true */
import { expect, type Page, test } from "@playwright/test";

import {
  claimIssue,
  createIssue,
  createIssueArtifact,
  createProject,
  getArtifact,
  listIssueArtifacts,
  releaseClaim,
} from "./api";
import { documentEditor, holdFirstRequest } from "./editor";
import { barAction } from "./filters";
import { expectStillOnBody, scrollOffsets } from "./frames";
import { issueSidebar } from "./issue-page";
import { onBody } from "./keyboard-issue";
import { safariPress } from "./safari-press";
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

/** The agent session that holds the issue's claim in the row below, until it gives it up. */
const claimant = { id: "e2e-way-back-claimant", kind: "session" as const };

// The correction's submit is held while it is out and the Title box stays enabled, so the
// correction keeps the focus in its form until it lands, and the form hands that focus back to
// Correct title as it closes. A focus on the page's body as it lands says only that a control
// went, not who took it. Here the reader moves to Release, beside the claim on the issue's
// sidebar, while the correction is out, and the agent holding the claim then gives it up in
// Dispatch: the page reads the release through its live feed, Release goes with the claim, and
// the focus falls to the body, where the correction landing leaves it, scrolling nothing. A form
// that took any focus on the body as it closed for the correction's own would move it to Correct
// title. The body is read again two frames later, so a late move fails the row too. `@webkit`
// for Safari's press, which the `webkit` project lists, as the row below: the form takes the
// focus that press walks to for the press's own, and this row shows, in WebKit too, that it takes
// none a live update left on the body.
// SLOW(>=2s): the document's editor mounted on the live document, then a correction held open
// across a claim released in Dispatch, which the page reads through its live feed.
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
  // The correction is held, as a slow server would hold it, across the claim's release.
  const correction = await holdFirstRequest(
    page,
    new RegExp(`/api/v1/artifacts/${made.artifact.id}(\\?|$)`),
    { method: "PATCH" }
  );

  await page.goto(`/issues/${issue.key}/artifacts/${made.artifact.slug}`);
  const header = page.getByTestId("artifact-header");
  await expect(documentEditor(page)).toBeAttached();
  await expect(header.getByRole("heading", { name: "Lauch notes" })).toBeVisible();
  const release = issueSidebar(page)
    .locator('[data-sidebar-row="Claimed by"]')
    .getByRole("button", { name: `Release the claim on ${issue.key}` });
  await expect(release).toHaveCount(1);
  await expect(release).toBeVisible();

  // The reader corrects the title by the keyboard, so the focus is in the form as it goes out.
  await header.getByRole("button", { name: "Correct title" }).focus();
  await page.keyboard.press("Enter");
  const form = page.getByRole("form", { name: "Correct title" });
  const title = form.getByRole("textbox", { name: "Title" });
  await expect(title).toBeFocused();
  await title.fill("Launch notes");
  await page.keyboard.press("Enter");
  const held = await correction.held;

  // While the correction is out the reader moves to Release, and the agent gives the claim up.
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

// Safari focuses no button a pointer press lands on: the press takes the focus out of the Title
// box to the nearest element above the button with a `tabindex`, such as the page's main element,
// so the focus is outside the form as it closes under a press of Cancel, or of Save whose
// correction then lands. Either press is still the reader's own act, and the form hands the focus
// back to Correct title as it closes, as it does for a keyboard press, in every engine.
// Playwright's WebKit on Linux focuses the button pressed, so each press is made as Safari makes
// it (`safariPress`). `@webkit` for Safari's press, which the `webkit` project lists: the press is
// the row's own, so the row fails in every engine where the form hands on only a focus inside it.
// SLOW(>=2s): the document's editor mounted on the live document, then two pressed rounds of the
// title form, one of them a correction written and read back.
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

  // Cancel, pressed with the pointer.
  await safariPress(correct);
  await expect(title).toBeFocused();
  await safariPress(form.getByRole("button", { exact: true, name: "Cancel" }));
  await expect(form, "Cancel was pressed and the form is still open").toHaveCount(0);
  await expect(
    correct,
    "a pointer press of Cancel closed the form and the focus did not go back to Correct title"
  ).toBeFocused();

  // Save, pressed with the pointer, whose correction lands.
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
