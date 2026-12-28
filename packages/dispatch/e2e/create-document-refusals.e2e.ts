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
  renameArtifact,
} from "./api";
import { barAction } from "./filters";
import { watchLiveSockets } from "./live-socket-watch";
import { sql } from "./psql";
import { resetDatabase } from "./reset";
import { expectMountedRows, readsOf, WINDOW_VIEWPORT } from "./row-window";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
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

const DOCUMENT_ROW_FLOOR_PX = 40;

const OVERSCAN = 12;

const DOCUMENT_PAGE_ROWS = 50;

const MOST_DOCUMENT_ROWS = Math.ceil(WINDOW_VIEWPORT.height / DOCUMENT_ROW_FLOOR_PX) + 2 * OVERSCAN;

// SLOW(>=2s): 1,000 project documents seeded in SQL and three pages scrolled through.
test("project Documents mount one window of a thousand documents, and a title held beyond the first page is refused", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await sql(`
    insert into artifacts (id, issue_key, project_key, slug, name, kind, created_by, created_at)
    select ('00000000-0000-4000-8000-' || lpad(n::text, 12, '0'))::uuid, null, 'CORE',
           'note-' || n || '-md', 'Note ' || n, 'doc', '{"kind":"user","id":"alice"}',
           timestamptz '2026-01-01 00:00:00Z' + make_interval(secs => n)
      from generate_series(1, 1000) n
  `);
  await page.setViewportSize(WINDOW_VIEWPORT);
  const cursors: string[] = [];
  const order: string[] = [];
  const listRead = (url: URL) =>
    url.pathname === "/api/v2/projects/CORE/artifacts" &&
    url.searchParams.get("issue") === "none" &&
    !url.searchParams.has("slug") &&
    !url.searchParams.has("name");
  const pageRead = (url: URL) =>
    listRead(url) && url.searchParams.get("limit") === String(DOCUMENT_PAGE_ROWS);
  page.on("response", async (response) => {
    if (response.request().method() !== "GET" || !pageRead(new URL(response.url()))) return;
    const body = (await response.json()) as { after: string; items: { id: string }[] };
    cursors.push(body.after);
    order.push(...body.items.map((item) => item.id));
  });
  const reads = readsOf(
    page,
    (request) => request.method() === "GET" && listRead(new URL(request.url()))
  );

  await page.goto("/projects/CORE/documents");
  const mounted = page.locator('section[aria-label="Project documents"] li[aria-label^="Note "]');
  await expect(mounted.first()).toBeVisible();
  expect(await mounted.count(), "Documents mount more than one window of rows").toBeLessThanOrEqual(
    MOST_DOCUMENT_ROWS
  );
  const list = page.getByRole("list", { name: "1000 project documents" });
  await expect.poll(() => order.length).toBe(50);
  const rows = { key: "data-window-row", rows: '[aria-label="1000 project documents"] > li' };
  await expectMountedRows(page, { ...rows, max: MOST_DOCUMENT_ROWS, order });
  expect(reads, "a page was read before the reader reached the end").toHaveLength(1);

  for (const pages of [2, 3]) {
    const after = cursors.at(-1);
    expect(after, "the preceding response omitted its continuation").toBeTruthy();
    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect.poll(() => reads.length).toBe(pages);
    await expect.poll(() => order.length).toBe(pages * 50);
    const request = reads.at(-1);
    if (!request) throw new Error("no document page was read");
    expect(new URL(request.url()).searchParams.get("after")).toBe(after);
    expect(new Set(order).size, "a document appeared on two pages").toBe(order.length);
    await expectMountedRows(page, { ...rows, max: MOST_DOCUMENT_ROWS, order });
  }
  await expect(list.locator(`[data-window-row="${order[0]}"]`)).toHaveCount(0);

  await page.evaluate(() => window.scrollTo(0, 0));
  await page.getByRole("button", { name: "New document" }).click();
  const form = newDocumentForm(page);
  await form.getByRole("textbox", { name: "Title" }).fill("Note 999");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "A document on this project already holds that title: Note 999."
  );
});

async function openLaterDocument(page: Page, removeEarlier = false) {
  await createProject({ key: "CORE", name: "Core" });
  await sql(`
    insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
    select null, 'CORE', 'entry-' || n, 'Entry ' || n,
           case when n = 55 then 'file' else 'doc' end, '{"kind":"user","id":"alice"}',
           timestamptz '2026-01-01 00:00:00Z' + make_interval(secs => n)
      from generate_series(1, 55) n
  `);
  await page.setViewportSize(WINDOW_VIEWPORT);
  const sockets = watchLiveSockets(page);
  await page.goto("/projects/CORE/documents");
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
  const later = page.getByRole("link", { exact: true, name: "Entry 55" });
  await expect(page.getByRole("list", { name: "55 project documents" })).toBeVisible();
  if (removeEarlier) {
    const removed = await sql(`
      with removed as (
        delete from artifacts where project_key = 'CORE' and slug = 'entry-1' returning name
      ) select name from removed
    `);
    expect(removed).toBe("Entry 1");
  }
  await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
  await expect(later, "the last project artifact must be reachable on page two").toBeVisible();
  return later;
}

test("Documents keeps a focus stop when a write trims the focused page", async ({ page }) => {
  const later = await openLaterDocument(page);
  await later.focus();
  await expect(later).toBeFocused();
  await createProjectDocument("CORE", { content: "# New\n", name: "New" });
  const list = page.getByRole("list", { name: "56 project documents" });
  await expect(list).toBeVisible();
  await expect(list, "a refresh removed the focused document without a handoff").toBeFocused();
});

test("Documents reaches a second page and checks a file title with the preceding server", async ({
  page,
}) => {
  await openLaterDocument(page, true);
  const first = page.getByRole("link", { exact: true, name: "Entry 51" });
  await expect(first, "deleting Entry 1 skipped Entry 51 at the page boundary").toBeVisible();
  await page.getByRole("button", { name: "New document" }).click();
  const form = newDocumentForm(page);
  await form.getByRole("textbox", { name: "Title" }).fill("Entry 55");
  await form.getByRole("button", { name: "Create" }).click();
  await expect(form.getByRole("alert")).toHaveText(
    "An artifact on this project already holds that title: Entry 55."
  );
});

test("the project document cursor grants no access and cannot change the project or owner", async ({
  page,
  playwright,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OTHER", name: "Other" });
  const issue = await createIssue({ project: "CORE", title: "Issue owner" });
  await sql(`
    insert into artifacts (issue_key, project_key, slug, name, kind, created_by, created_at)
    select owner, project, 'note-' || n, 'Note ' || n, 'doc', '{"kind":"user","id":"alice"}',
           timestamptz '2026-01-01 00:00:00Z' + make_interval(secs => n)
      from (values (1, 'CORE', null), (2, 'OTHER', null),
                   (3, 'CORE', '${issue.key}'), (4, 'CORE', null)) as notes(n, project, owner)
  `);
  const list = "/api/v2/projects/CORE/artifacts?issue=none&limit=1";
  const first = await page.request.get(list);
  expect(first.status()).toBe(200);
  const { after, items } = await first.json();
  expect(items.map((row: { name: string }) => row.name)).toEqual(["Note 1"]);
  expect(after).toBeTruthy();
  const next = `${list}&after=${encodeURIComponent(after)}`;
  const guest = await playwright.request.newContext({ baseURL: dashboardOrigin });
  try {
    expect((await guest.get(next)).status()).toBe(401);
  } finally {
    await guest.dispose();
  }
  expect((await page.request.get(`${list}&after=invalid`)).status()).toBe(400);
  const second = await page.request.get(next);
  expect(second.status()).toBe(200);
  expect(await second.json()).toMatchObject({ items: [{ name: "Note 4" }], total: 2 });
});

test("open Documents reflects the server's create and rename without a second version", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const traffic = watchApiRequests(page);
  const sockets = watchLiveSockets(page);
  const reads = readsOf(page, (request) => {
    const url = new URL(request.url());
    return (
      request.method() === "GET" &&
      url.pathname === "/api/v2/projects/CORE/artifacts" &&
      url.searchParams.get("issue") === "none"
    );
  });
  await page.goto("/projects/CORE/documents");
  await expect.poll(() => sockets.received.includes("events_start")).toBe(true);
  await expectQueriesSettled(page, traffic, () =>
    expect(page.getByText("No documents yet.")).toBeVisible()
  );
  expect(reads).toHaveLength(1);
  const { artifact } = await createProjectDocument("CORE", {
    content: "# Notes\n\nBefore review.\n",
    name: "Draft",
  });
  const draft = page.getByRole("link", { exact: true, name: "Draft" });
  await expectQueriesSettled(page, traffic, () => expect(draft).toBeVisible());
  expect(reads).toHaveLength(2);
  await renameArtifact(artifact.id, { name: "Approved" });
  await expectQueriesSettled(page, traffic, () =>
    expect(page.getByRole("link", { exact: true, name: "Approved" })).toBeVisible()
  );
  await expect(draft).toHaveCount(0);
  expect(reads).toHaveLength(3);
  expect((await getProjectArtifact("CORE", artifact.slug)).versions).toHaveLength(1);
});
