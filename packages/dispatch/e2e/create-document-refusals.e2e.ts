/** @stack real every row reads a refusal: the taken title the control checks against the owner's
 *  own list, the role slug and the duplicate the server refuses in its own words, and the closed
 *  issue's one sentence; each then reads the issue's documents again to prove nothing was
 *  written. The rows of a project's Documents need its pages, its title check and its events
 *  from the same server, as documents come and go */
import { writeFile } from "node:fs/promises";
import { expect, type Locator, type Page, test } from "@playwright/test";

import type { Result } from "../web/src/api/paths";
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
import { viewAtRest } from "./board-drag";
import { barAction } from "./filters";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { expectMountedRows, WINDOW_VIEWPORT } from "./row-window";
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

const DOCUMENT_PAGE_ROWS = 50;

const DOCUMENT_ROW_FLOOR_PX = 40;

const OVERSCAN = 12;

const MOST_DOCUMENT_ROWS = Math.ceil(WINDOW_VIEWPORT.height / DOCUMENT_ROW_FLOOR_PX) + 2 * OVERSCAN;

async function openEntries(
  page: Page,
  count: number
): Promise<{ readonly loaded: string[]; readonly pages: () => string[] }> {
  await createProject({ key: "CORE", name: "Core" });
  await sql(`
    insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
    select null, 'CORE', 'entry-' || n, 'Entry ' || n, 'doc', '{"kind":"user","id":"alice"}',
           timestamptz '2026-01-01 00:00:00Z' + make_interval(secs => n)
      from generate_series(1, ${count}) n
  `);
  const loaded: string[] = [];
  const reads: { readonly address: string; readonly next: string | null }[] = [];
  page.on("response", async (response) => {
    const { pathname, search, searchParams } = new URL(response.url());
    if (pathname !== "/api/v2/artifacts" || response.request().method() !== "GET") return;
    if (searchParams.has("reference")) return;
    const { items, next } = (await response.json()) as Result<"/api/v2/artifacts", "get">;
    reads.push({ address: `${pathname}${search}`, next });
    loaded.push(...items.map(({ id }) => id));
  });
  const pages = () =>
    reads.map(({ address }, read) => {
      if (address === "/api/v2/artifacts?project=CORE&issue=none&limit=50") return "first";
      return address === reads[read - 1]?.next ? "next" : address;
    });
  await page.setViewportSize(WINDOW_VIEWPORT);
  await page.goto("/projects/CORE/documents");
  await expect(page.getByRole("list", { name: `${count} project documents` })).toBeVisible();
  return { loaded, pages };
}

function scrollToEnd(page: Page): Promise<void> {
  return page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
}

// SLOW(>=2s): 1,000 project documents seeded in SQL and three pages scrolled through
test("a project's Documents mounts one window of a thousand documents, and refuses a title held beyond the loaded ones", async ({
  page,
}) => {
  const { loaded, pages } = await openEntries(page, 1_000);
  const rows = { key: "data-window-row", rows: '[aria-label="1000 project documents"] > li' };
  await expect.poll(() => loaded.length).toBe(DOCUMENT_PAGE_ROWS);
  await expectMountedRows(page, { ...rows, max: MOST_DOCUMENT_ROWS, order: loaded });
  expect(pages()).toEqual(["first"]);

  for (const count of [2, 3]) {
    await scrollToEnd(page);
    await expect.poll(() => loaded.length).toBe(count * DOCUMENT_PAGE_ROWS);
    const firstOfPage = loaded[(count - 1) * DOCUMENT_PAGE_ROWS];
    await expect(page.locator(`[data-window-row="${firstOfPage}"]`)).toBeAttached();
    await expectMountedRows(page, { ...rows, max: MOST_DOCUMENT_ROWS, order: loaded });
  }
  expect(pages()).toEqual(["first", "next", "next"]);

  await page.evaluate(() => window.scrollTo(0, 0));
  await page.getByRole("button", { name: "New document" }).click();
  const form = newDocumentForm(page);
  await form.getByRole("textbox", { name: "Title" }).fill("Entry 999");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "A document on this project already holds that title: Entry 999."
  );
});

// SLOW(>=2s): a second page read, and then each loaded page read again
test("a document deleted while the reader is in Documents hides no other document", async ({
  page,
}) => {
  const { pages } = await openEntries(page, 55);
  await sql("delete from artifacts where project_key = 'CORE' and slug = 'entry-1'");
  await scrollToEnd(page);
  await expect(page.getByRole("list", { name: "54 project documents" })).toBeVisible();
  await expect(page.getByRole("link", { exact: true, name: "Entry 51" })).toBeVisible();
  await expect.poll(pages).toEqual(["first", "next", "first", "next"]);
});

// SLOW(>=2s): a second page read, and a document made while the page is open
test("a new document reaches the open Documents and leaves the focus where it was", async ({
  page,
}) => {
  await openEntries(page, 55);
  await scrollToEnd(page);
  const last = page.getByRole("link", { exact: true, name: "Entry 55" });
  await expect(last).toBeVisible();
  await last.focus();
  await createProjectDocument("CORE", { content: "# New\n\nWritten now.\n", name: "New" });
  await expect(page.getByRole("list", { name: "56 project documents" })).toBeVisible();
  await expect(last).toBeFocused();
});

function rowTops(list: Locator): Promise<Record<string, number>> {
  return list.locator(":scope > li").evaluateAll((rows) =>
    Object.fromEntries(
      rows.flatMap((row) => {
        const { bottom, top } = row.getBoundingClientRect();
        return bottom > 0 && top < window.innerHeight
          ? [[row.getAttribute("aria-label") ?? "", Math.round(top)] as const]
          : [];
      })
    )
  );
}

// SLOW(>=2s): a list walked down past its second page read, a document opened, and Back
test("Back from a document draws the rows of a scrolled Documents where they were @webkit @firefox", async ({
  page,
}) => {
  const { loaded } = await openEntries(page, 120);
  const list = page.getByRole("list", { name: "120 project documents" });
  for (let top = 400; top <= 2_000; top += 400) {
    await page.evaluate((to) => window.scrollTo(0, to), top);
    await viewAtRest(list);
  }
  await expect.poll(() => loaded.length).toBe(2 * DOCUMENT_PAGE_ROWS);
  await viewAtRest(list);
  const before = await rowTops(list);
  const opened = Object.entries(before).find(([, top]) => top > 300 && top < 500)?.[0] ?? "";
  expect(opened, "no row is in the middle of the screen").not.toBe("");
  await page.getByRole("link", { exact: true, name: opened }).click();
  await expect(page).toHaveURL(/\/projects\/CORE\/documents\/entry-\d+$/);
  await expect(list).toHaveCount(0);
  await page.goBack();
  await expect(list).toBeVisible();
  await expect.poll(() => rowTops(list)).toEqual(before);
});
