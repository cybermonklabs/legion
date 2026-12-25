/** @stack stub
 *  Where the application's own routing takes a reader: the issue tabs and their addresses, the
 *  page a missing issue draws after the reads it is allowed, the dialog the rail's New issue
 *  button opens, and the Inbox badge a phone draws twice.
 *
 *  Every row reads only what the page draws over fixed answers, so each runs against a
 *  recording rather than against a harness (packages/dispatch/e2e/stub/README.md, "The stubbed
 *  layer"). The phone row runs under `stub-phone`, which emulates the phone, and under
 *  `stub-webkit-iphone`, its twin in WebKit, from that project's own recording; its ` @phone-only`
 *  tag is what keeps it out of `stub`, which runs at a desktop width. The sidebar row of
 *  `nav.e2e.ts` stayed there: its badges are counts the server computes over the twenty issues
 *  and three asks it seeds, and it asserts the exact set of requests the page makes of that
 *  server, which a recording that answers only what it holds cannot be read for.
 */
import { expect, type Page } from "@playwright/test";

import { QUERY_RETRY_DELAY_MS } from "../web/src/api/query-client";
import { createAsk, createIssue, createProject } from "./api";
import { stubProjects } from "./configurations";
import { engineOf } from "./stub/engine";
import { knownMisses } from "./stub/known-misses";
import { stubbed } from "./stub/stub-test";

const abortsUnanswered = knownMisses(
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-1/asks?limit=20&order=activity&thread=1",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-1/comments?artifact={uuid}&limit=100&order=activity",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-1/comments?limit=20&order=activity&person=in",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-1/map",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-1/messages?limit=20&order=activity&person=in",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/issues/CORE-999/asks?state=open",
  },
  {
    project: "stub",
    row: "issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes",
    request: "GET /api/v1/me/replies?issue=CORE-1&state=unread",
  }
);

const session = { actor: { id: "e2e-nav", kind: "session" as const }, as: "agent" as const };

const test = stubbed(async () => {
  await createProject({ key: "ARC", name: "Archive" });
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Ship the release" });
  await createIssue({ parent: issue.key, project: "CORE", title: "Child task" });
  return { issueKey: issue.key, issueTitle: issue.title, project: "CORE" };
});

test.use({ abortsUnanswered });

const badgeTest = stubbed(async () => {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Badge colour" });
  await createAsk(issue.key, { question: "Which colour?" }, session);
  return { asks: 1, issueKey: issue.key };
});

function reads(page: Page, path: string): { asked: () => number; refused: () => number } {
  let asked = 0;
  let refused = 0;
  page.on("request", (request) => {
    if (new URL(request.url()).pathname === path) asked += 1;
  });
  page.on("response", (response) => {
    if (new URL(response.url()).pathname === path && !response.ok()) refused += 1;
  });
  return { asked: () => asked, refused: () => refused };
}

test("issue tabs are URL-driven and keyboard-navigable, and titles follow direct issue routes", async ({
  page,
  scene,
}, testInfo) => {
  await page.clock.install();
  await page.goto(`/issues/${scene.issueKey}`);
  await expect(page).toHaveTitle(`${scene.issueKey} · ${scene.issueTitle} · Dispatch`);
  expect(await engineOf(page), "the engine the page runs in").toBe(
    stubProjects[testInfo.project.name]?.engine
  );
  await expect(page.getByRole("tab", { name: "Spec" })).toHaveAttribute("aria-selected", "true");

  await page.getByRole("tab", { name: "Children" }).click();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}/children$`));
  await page.reload();
  await expect(page.getByRole("tab", { name: "Children" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(page.getByRole("tabpanel")).toContainText("Child task");

  await page.getByRole("tab", { name: "Children" }).focus();
  await page.keyboard.press("ArrowLeft");
  await expect(page.getByRole("tab", { name: "Conversation" })).toBeFocused();
  await expect(page.getByRole("tab", { name: "Conversation" })).toHaveAttribute(
    "aria-selected",
    "true"
  );
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}/conversation$`));

  await page.keyboard.press("End");
  await expect(page.getByRole("tab", { name: "Collaborators" })).toBeFocused();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}/collaborators$`));
  await page.keyboard.press("ArrowLeft");
  await expect(page.getByRole("tab", { name: "Decisions" })).toBeFocused();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}/decisions$`));
  await page.keyboard.press("ArrowLeft");
  await expect(page.getByRole("tab", { name: "Activity" })).toBeFocused();
  await expect(page).toHaveURL(new RegExp(`/issues/${scene.issueKey}/activity$`));
  await expect(page.getByRole("list", { name: "Issue activity" })).toBeVisible();

  const retries = 2;
  const missing = reads(page, "/api/v1/issues/CORE-999");
  await page.goto("/issues/CORE-999");
  for (let refusal = 1; refusal <= retries; refusal += 1) {
    await expect
      .poll(missing.refused, { intervals: [50, 50, 100, 200, 500] })
      .toBeGreaterThanOrEqual(refusal);
    await page.clock.runFor(QUERY_RETRY_DELAY_MS + 50);
  }
  await expect(page.getByRole("heading", { name: "Issue not found" })).toBeVisible();
  await expect(page.getByRole("link", { name: "Back to inbox" })).toBeVisible();
  await page.clock.runFor(QUERY_RETRY_DELAY_MS * 10);
  expect(missing.asked()).toBe(retries + 1);

  await page.goto(`/issues/${scene.issueKey}/not-a-tab`);
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await expect(page.getByRole("tablist", { name: "Issue detail" })).toHaveCount(0);
  await expect(page).toHaveTitle("Not found · Dispatch");
  await page.goto("/definitely-not-a-dispatch-route");
  await expect(page.getByRole("heading", { name: "Page not found" })).toBeVisible();
  await expect(page).toHaveTitle("Not found · Dispatch");
  await expect(page.getByRole("link", { name: "Back to inbox" })).toBeVisible();
});

test("the rail's New issue button opens the create dialog, preselecting the page's project", async ({
  page,
  scene,
}) => {
  await page.goto(`/projects/${scene.project}`);
  await page
    .getByRole("complementary", { name: "Navigation" })
    .getByRole("button", { name: "New issue" })
    .click();
  const dialog = page.getByRole("dialog", { name: "Create issue" });
  await expect(dialog).toBeVisible();
  await expect(dialog.getByRole("textbox", { name: "Title" })).toBeFocused();
  await expect(dialog.getByRole("button", { name: /^Project(?: |$)/ })).toHaveAccessibleName(
    new RegExp(`^Project ${scene.project} · `)
  );
});

badgeTest(
  "the Inbox count is the same badge in the phone top bar and the drawer @phone @phone-only",
  async ({ page, scene }) => {
    await page.goto("/");
    const fill = (locator: ReturnType<Page["getByText"]>) =>
      locator.evaluate((element) => getComputedStyle(element).backgroundColor);
    const topBar = page.locator("header").first().getByText(String(scene.asks), { exact: true });
    await expect(topBar).toBeVisible();
    const topBarFill = await fill(topBar);
    await page.getByRole("button", { name: "Open navigation" }).click();
    const drawer = page
      .getByRole("navigation", { name: "Navigation" })
      .getByRole("link", { name: /^Inbox/ })
      .getByText(String(scene.asks), { exact: true });
    await expect(drawer).toBeVisible();
    expect(topBarFill).toBe(await fill(drawer));
  }
);
