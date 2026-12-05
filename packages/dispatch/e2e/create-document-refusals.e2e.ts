/** @stack real every row reads a refusal: the taken title the control checks against the owner's
 *  own list, the role slug and the duplicate the server refuses in its own words, and the closed
 *  issue's one sentence; each then reads the issue's documents again to prove nothing was
 *  written */
import { writeFile } from "node:fs/promises";
import { expect, type Locator, type Page, test } from "@playwright/test";

import {
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  dashboardOrigin,
  documentBase,
  getProjectArtifact,
  listIssueArtifacts,
  patchIssue,
} from "./api";
import { barAction } from "./filters";
import { resetDatabase } from "./seed";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

/** The control's open form: the Title the person types and the Create that writes it. */
function newDocumentForm(page: Page): Locator {
  return page.getByRole("form", { name: "New document" });
}

// `page.request` sends the page's session cookie and no `Origin`, and the server refuses a
// cookie-authenticated write whose `Origin` is not the dashboard's (enforceCookieOrigin).
function postAsPage(page: Page, path: string, data: object) {
  return page.request.post(path, { data, headers: { Origin: dashboardOrigin } });
}

// SLOW(>=2s): the refused title read twice in the page and the issue's documents read again
// after each refusal and after the write's own.
test("a title the issue already holds is refused by the control, by its name and by its slug", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A title already held",
  });
  await createIssueArtifact(issue.key, {
    content: "# Launch notes\n\nWritten already.\n",
    name: "Launch notes",
  });
  const held = (await listIssueArtifacts(issue.key)).length;

  await page.goto(`/issues/${issue.key}/artifacts`);
  await (await barAction(page, "New document")).click();
  const form = newDocumentForm(page);
  // The write compares the title with each document by name and by slug, and the control says
  // so before it writes: both spellings name the one document that holds the title.
  for (const typed of ["Launch notes", "launch-notes"]) {
    await form.getByRole("textbox", { name: "Title" }).fill(typed);
    await form.getByRole("button", { name: "Create" }).click();
    await expect(form.getByRole("alert")).toHaveText(
      "A document on this issue already holds that title: Launch notes."
    );
    expect(await listIssueArtifacts(issue.key)).toHaveLength(held);
  }

  // The same title through the API, with no content: the write's own refusal names the document
  // that holds the title in the same way, and asks for no content at all.
  const refused = await postAsPage(page, `/api/v1/issues/${issue.key}/artifacts`, {
    name: "Launch notes",
  });
  expect(refused.status()).toBe(400);
  const body = await refused.json();
  expect(body.code).toBe("ARTIFACT_INPUT");
  expect(body.error).toBe(
    '"Launch notes" names artifact launch-notes (Launch notes), which exists; a write with no ' +
      "content makes no document and writes no version: edit it with dispatch doc-edit, or give " +
      "the new document another name"
  );
  expect(body.error).not.toContain("content is required");
  expect(await listIssueArtifacts(issue.key)).toHaveLength(held);
});

// SLOW(>=2s): the refused create, a real upload of plan.md with the version it builds, and the
// API create that writes a second version of it.
test("a title whose slug is a role slug is refused, and the real plan.md is still uploaded", async ({
  page,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A title Dispatch keeps for itself",
  });

  await page.goto(`/issues/${issue.key}/artifacts`);
  await (await barAction(page, "New document")).click();
  const form = newDocumentForm(page);
  await form.getByRole("textbox", { name: "Title" }).fill("Plan.md");
  await form.getByRole("button", { name: "Create" }).click();
  // The slug the title gives is read, not the title: `Plan.md` gives `plan-md`, which is the
  // slug of the plan document Dispatch writes itself.
  await expect(form.getByRole("alert")).toHaveText(
    '"Plan.md" gives the slug plan-md, the slug of the issue\'s plan document, which Dispatch ' +
      "makes itself; give this document another name"
  );
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).not.toContain("plan-md");
  await form.getByRole("button", { name: "Cancel" }).click();

  // What that slug is kept for: a real plan.md, uploaded on the same tab.
  const planFile = testInfo.outputPath("plan.md");
  await writeFile(planFile, "# Plan\n\nThe steps, in order.\n");
  await page.getByLabel("Upload artifact").setInputFiles(planFile);
  await page.getByRole("button", { exact: true, name: "Upload" }).click();
  await expect(page.getByTestId("artifact-plan-md")).toContainText("plan.md");

  const plan = (await listIssueArtifacts(issue.key)).find((item) => item.role === "plan");
  expect(plan?.slug).toBe("plan-md");
  expect(plan?.name).toBe("plan.md");

  // The refusal is of a create that carries nothing, never of the name: the same name with
  // content is taken, and writes a version of the issue's plan document. That write replaces the
  // plan whole, so it names the token of the version it replaces, as every replacement does.
  if (plan === undefined) throw new Error("the issue holds no plan document");
  const accepted = await postAsPage(page, `/api/v1/issues/${issue.key}/artifacts`, {
    content: "# Plan\n\nThe steps, in order, corrected.\n",
    name: "plan.md",
    precondition: await documentBase(plan.id),
  });
  expect(accepted.status()).toBe(201);
  const made = await accepted.json();
  expect(made.artifact.slug).toBe("plan-md");
  expect(made.artifact.id).toBe(plan?.id);
});

// SLOW(>=2s): the issue closed under the open page, which reaches it on the live feed, and the
// strip read again after it.
test("a closed issue refuses both ways to add a document, in one sentence", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A closed issue takes no document",
  });
  const held = (await listIssueArtifacts(issue.key)).length;

  await page.goto(`/issues/${issue.key}/artifacts`);
  // Both are actions of the tab's control bar, items of its More below 640 px of the bar's width,
  // as here (R8).
  const create = await barAction(page, "New document");
  const upload = page.getByRole("menuitem", { exact: true, name: "Upload" });
  await expect(create).toBeVisible();
  await expect(upload).toBeVisible();

  await patchIssue(issue.key, { status: "done" });
  const refusal = "This issue is closed. Reopen it to add a document.";
  // One line under the bar covers both, and each says that line.
  await expect(create).toHaveAttribute("aria-disabled", "true");
  await expect(create).toHaveAccessibleDescription(refusal);
  await expect(upload).toHaveAttribute("aria-disabled", "true");
  await expect(upload).toHaveAccessibleDescription(refusal);

  // `force`: the refusal is `aria-disabled`, which Playwright reads as not enabled, and the
  // press a person can still make is exactly what this reads - it opens no form.
  await create.click({ force: true });
  await expect(newDocumentForm(page)).toHaveCount(0);
  expect(await listIssueArtifacts(issue.key)).toHaveLength(held);
  // Shut, More's items no longer say it under their names: the line under the bar is the one.
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu", { name: "More" })).toHaveCount(0);
  await expect(page.getByText(refusal, { exact: true })).toHaveCount(1);
});

// SLOW(>=2s): the project's document list opened in the browser, a refusal read in it and the
// document the second title makes, with its editor mounted on the live document.
test("a project refuses a title it already holds and takes one whose slug is a role slug", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProjectDocument("CORE", {
    content: "# Launch notes\n\nWritten already.\n",
    name: "Launch notes",
  });

  await page.goto("/projects/CORE/documents");
  await page.getByRole("button", { name: "New document" }).click();
  const form = newDocumentForm(page);
  await form.getByRole("textbox", { name: "Title" }).fill("Launch notes");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "A document on this project already holds that title: Launch notes."
  );

  // A project holds no document Dispatch makes itself but its `evals-md`, so the title an issue
  // refuses is a document of its own here.
  await form.getByRole("textbox", { name: "Title" }).fill("Plan.md");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(page).toHaveURL("/projects/CORE/documents/plan-md");
  expect((await getProjectArtifact("CORE", "plan-md")).name).toBe("Plan.md");
});
