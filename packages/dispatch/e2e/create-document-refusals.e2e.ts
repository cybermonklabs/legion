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
import { resetDatabase } from "./reset";
import { signIn } from "./users";

test.beforeEach(async ({ context }) => {
  await resetDatabase();
  await signIn(context, "alice");
});

function newDocumentForm(page: Page): Locator {
  return page.getByRole("form", { name: "New document" });
}

function postAsPage(page: Page, path: string, data: object) {
  return page.request.post(path, { data, headers: { Origin: dashboardOrigin } });
}

// SLOW(>=2s): the refused title read twice in the page and the issue's documents read again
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
  for (const typed of ["Launch notes", "launch-notes"]) {
    await form.getByRole("textbox", { name: "Title" }).fill(typed);
    await form.getByRole("button", { name: "Create" }).click();
    await expect(form.getByRole("alert")).toHaveText(
      "A document on this issue already holds that title: Launch notes."
    );
    expect(await listIssueArtifacts(issue.key)).toHaveLength(held);
  }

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
  await expect(form.getByRole("alert")).toHaveText(
    '"Plan.md" gives the slug plan-md, the slug of the issue\'s plan document, which Dispatch ' +
      "makes itself; give this document another name"
  );
  expect((await listIssueArtifacts(issue.key)).map((item) => item.slug)).not.toContain("plan-md");
  await form.getByRole("button", { name: "Cancel" }).click();

  const planFile = testInfo.outputPath("plan.md");
  await writeFile(planFile, "# Plan\n\nThe steps, in order.\n");
  await page.getByLabel("Upload artifact").setInputFiles(planFile);
  await page.getByRole("button", { exact: true, name: "Upload" }).click();
  await expect(page.getByTestId("artifact-plan-md")).toContainText("plan.md");

  const plan = (await listIssueArtifacts(issue.key)).find((item) => item.role === "plan");
  expect(plan?.slug).toBe("plan-md");
  expect(plan?.name).toBe("plan.md");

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
test("a closed issue refuses both ways to add a document, in one sentence", async ({ page }) => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: "# Launch\n\nThe spec itself.\n",
    title: "A closed issue takes no document",
  });
  const held = (await listIssueArtifacts(issue.key)).length;

  await page.goto(`/issues/${issue.key}/artifacts`);
  const create = await barAction(page, "New document");
  const upload = page.getByRole("menuitem", { exact: true, name: "Upload" });
  await expect(create).toBeVisible();
  await expect(upload).toBeVisible();

  await patchIssue(issue.key, { status: "done" });
  const refusal = "This issue is closed. Reopen it to add a document.";
  await expect(create).toHaveAttribute("aria-disabled", "true");
  await expect(create).toHaveAccessibleDescription(refusal);
  await expect(upload).toHaveAttribute("aria-disabled", "true");
  await expect(upload).toHaveAccessibleDescription(refusal);

  await create.click({ force: true });
  await expect(newDocumentForm(page)).toHaveCount(0);
  expect(await listIssueArtifacts(issue.key)).toHaveLength(held);
  await page.keyboard.press("Escape");
  await expect(page.getByRole("menu", { name: "More" })).toHaveCount(0);
  await expect(page.getByText(refusal, { exact: true })).toHaveCount(1);
});

// SLOW(>=2s): the project's document list opened in the browser, a refusal read in it and the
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

  await form.getByRole("textbox", { name: "Title" }).fill("Plan.md");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(page).toHaveURL("/projects/CORE/documents/plan-md");
  expect((await getProjectArtifact("CORE", "plan-md")).name).toBe("Plan.md");
});
