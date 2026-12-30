/** @stack real the setting is kept under the login the server's sign-in names, and one row signs a
 *  second login in on the same context to read that it holds none; one row reads the server's 404
 *  for a key it does not hold */
import { EMPTY_STATE_LINES } from "../web/src/features/issue-page/page-words";
import { createIssue, createProject, patchIssue } from "./api";
import { withIssuePage } from "./issue-page-option";
import { openRail } from "./rail";
import { expect, type Locator, type Page, test } from "./test";
import { assertPageFits } from "./unclipped";
import { asUser, signIn, withAlice } from "./users";

declare global {
  interface Window {
    __issuePageMarker?: true;
  }
}

const desktop = { height: 900, width: 1440 };
const project = "CORE";
const note = "Shows an issue as the new page, which is not finished. Kept in this browser.";

type Seeded = { readonly key: string; readonly title: string };

async function seedIssue(): Promise<Seeded> {
  await createProject({ key: project, name: "Core" });
  return createIssue({ project, title: "Ship the release notes" });
}

async function navigation(page: Page): Promise<Locator> {
  await openRail(page);
  return page.getByRole("navigation", { name: "Navigation" });
}

async function openSettings(page: Page): Promise<void> {
  const onNewPage = (await page.locator("[data-issue-page]").count()) > 0;
  const navigationControls = await page.getByRole("button", { name: "Open navigation" }).count();
  const frameWithoutNavigation = onNewPage && navigationControls === 0;
  if (frameWithoutNavigation) {
    await page.evaluate(() => (document.activeElement as HTMLElement | null)?.blur());
    await page.keyboard.press("g");
    await page.keyboard.press("s");
  } else {
    const links = await navigation(page);
    await links.getByRole("link", { exact: true, name: "Settings" }).click();
  }
  await expect(page.getByRole("heading", { level: 1, name: "Settings" })).toBeVisible();
}

async function openIssue(page: Page, key: string): Promise<void> {
  const links = await navigation(page);
  await links.locator(`a[href="/projects/${project}"]`).click();
  await page.locator(`a[data-issue-link][href="/issues/${key}"]`).click();
  await expect(page).toHaveURL(`/issues/${key}`);
}

function storedChoice(page: Page, login: string): Promise<string | null> {
  return page.evaluate((key) => window.localStorage.getItem(key), `dispatch.issue.page:${login}`);
}

async function setMarker(page: Page): Promise<void> {
  await page.evaluate(() => {
    window.__issuePageMarker = true;
  });
}

function marked(page: Page): Promise<boolean> {
  return page.evaluate(() => window.__issuePageMarker === true);
}

async function expectTodaysPage(page: Page): Promise<void> {
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toBeVisible();
  await expect(page.locator("[data-issue-page]")).toHaveCount(0);
}

function newPageHeading(page: Page): Locator {
  return page.locator("[data-issue-page]").getByRole("heading", { level: 1 });
}

async function expectNewPageAlone(page: Page, issue: Seeded): Promise<void> {
  const newPage = page.locator("[data-issue-page]");
  await expect(newPageHeading(page)).toHaveText(issue.title);
  await expect(newPage.locator("h1"), "the new page draws an h1 beside its title").toHaveCount(1);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveCount(0);
  await expect(newPage.getByRole("tab")).toHaveCount(0);
  const footSlot = '[data-testid="issue-composer"], [data-outline-end]';
  const filled = `[data-issue-header], [data-filter-row], [data-dashboard], [data-testid="issue-contents"], [data-spec-body], ${footSlot}`;
  const header = newPage.locator("[data-issue-header]");
  const row = newPage.locator("[data-filter-row]");
  const dashboard = newPage.locator("[data-dashboard]");
  await expect(header).toHaveCount(1);
  await expect(row).toHaveCount(1);
  const atIssue = new URL(page.url()).pathname === `/issues/${issue.key}`;
  await expect(dashboard).toHaveCount(atIssue ? 1 : 0);
  if (atIssue) {
    await expect(dashboard.getByText(EMPTY_STATE_LINES.dashboard, { exact: true })).toBeVisible();
  }
  await expect
    .poll(
      () =>
        newPage.evaluate((root, parts) => {
          let text = (root as HTMLElement).innerText;
          for (const part of root.querySelectorAll<HTMLElement>(parts)) {
            text = text.replace(part.innerText, " ");
          }
          return text.replace(/\s+/g, " ").trim();
        }, filled),
      {
        message:
          "the new page draws text outside its header, its view row, Dashboard, the Contents pane, the Spec view and its foot",
      }
    )
    .toBe("");
  const controls = "button, a, input, select, textarea";
  expect(
    await newPage
      .locator(controls)
      .evaluateAll(
        (found, parts) => found.filter((control) => control.closest(parts) === null).length,
        filled
      ),
    "the new page draws a control outside its header, its view row, Dashboard, the Contents pane, the Spec view and its foot"
  ).toBe(0);
}

function recordTraffic(page: Page, sent: string[], outlineChunks: string[]): void {
  page.on("request", (request) => {
    const { pathname } = new URL(request.url());
    if (pathname.startsWith("/api/") || pathname.startsWith("/ws/")) {
      sent.push(`${request.method()} ${request.url()} ${request.postData() ?? ""}`);
    }
    if (pathname.startsWith("/assets/IssueOutlinePage-")) {
      outlineChunks.push(pathname);
    }
  });
  page.on("websocket", (socket) => {
    sent.push(`socket ${socket.url()}`);
    socket.on("framesent", ({ payload }) => {
      sent.push(`frame ${socket.url()} ${String(payload)}`);
    });
  });
}

// SLOW(>=2s): five loads of the issue - the first, its Spec address, bob's on this context and in
test("a reader turns the new issue page on in Settings and off again, by links and with no reload @phone", async ({
  browser,
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const issue = await seedIssue();
  const sent: string[] = [];
  const outlineChunks: string[] = [];
  recordTraffic(page, sent, outlineChunks);
  if (!isPhone) await page.setViewportSize(desktop);

  await page.goto(`/issues/${issue.key}`);
  await expectTodaysPage(page);
  expect(outlineChunks).toEqual([]);

  await setMarker(page);
  await openSettings(page);
  const preview = page.getByRole("region", { name: "Preview" });
  const checkbox = preview.getByRole("checkbox", { exact: true, name: "New issue page" });
  const words = preview.getByText("New issue page", { exact: true });
  await expect(checkbox).not.toBeChecked();
  await expect(preview.getByText(note, { exact: true })).toBeVisible();
  await expect(checkbox).toHaveAccessibleDescription(note);
  if (isPhone) {
    const own = page.getByRole("checkbox", { exact: true, name: "New issue page" });
    const label = await preview.locator("label", { has: own }).boundingBox();
    expect(label?.height ?? 0).toBeGreaterThanOrEqual(44);
  }
  const main = page.getByRole("main");
  await expect(main.getByText(/^Loading/)).toHaveCount(0);
  expect(await main.innerText()).not.toMatch(/\b(outline|tabs)\b/i);
  expect(outlineChunks).toEqual([]);

  await words.click();
  await expect(checkbox).toBeChecked();
  expect(await storedChoice(page, "alice")).toBe("outline");
  await openIssue(page, issue.key);
  await expectNewPageAlone(page, issue);
  expect(await marked(page)).toBe(true);
  expect(outlineChunks).not.toEqual([]);

  await page.goto(`/issues/${issue.key}/spec`);
  await expectNewPageAlone(page, issue);

  await signIn(page.context(), "bob");
  await page.goto(`/issues/${issue.key}`);
  await expectTodaysPage(page);
  expect(await storedChoice(page, "bob")).toBeNull();
  const bob = await asUser(browser, "bob");
  try {
    const bobPage = await bob.newPage();
    recordTraffic(bobPage, sent, outlineChunks);
    if (!isPhone) await bobPage.setViewportSize(desktop);
    await bobPage.goto(`/issues/${issue.key}`);
    await expectTodaysPage(bobPage);
    if (isPhone) await assertPageFits(bobPage);
  } finally {
    await bob.close();
  }
  await signIn(page.context(), "alice");
  await page.goto(`/issues/${issue.key}`);
  await expect(newPageHeading(page)).toHaveText(issue.title);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveCount(0);

  await setMarker(page);
  await openSettings(page);
  await expect(checkbox).toBeChecked();
  await words.click();
  await expect(checkbox).not.toBeChecked();
  expect(await storedChoice(page, "alice")).toBe("tabs");
  await openIssue(page, issue.key);
  await expectTodaysPage(page);
  expect(await marked(page)).toBe(true);
  if (isPhone) await assertPageFits(page);

  expect(sent.filter((line) => /outline|issue\.page/.test(line))).toEqual([]);
});

// SLOW(>=2s): two pages of one context each load the issue, and the second draws the other page
test("a second tab of the same login follows the setting with no reload @phone", async ({
  context,
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const issue = await seedIssue();
  const second = await context.newPage();
  for (const tab of [page, second]) {
    if (!isPhone) await tab.setViewportSize(desktop);
    await tab.goto(`/issues/${issue.key}`);
    await expectTodaysPage(tab);
  }
  await setMarker(second);

  await openSettings(page);
  const preview = page.getByRole("region", { name: "Preview" });
  const checkbox = preview.getByRole("checkbox", { exact: true, name: "New issue page" });
  const words = preview.getByText("New issue page", { exact: true });
  await words.click();
  await expect(checkbox).toBeChecked();
  await expect(newPageHeading(second)).toHaveText(issue.title);
  await expect(second.getByRole("tab", { exact: true, name: "Spec" })).toHaveCount(0);
  expect(await marked(second)).toBe(true);
  if (isPhone) await assertPageFits(second);

  await words.click();
  await expect(checkbox).not.toBeChecked();
  await expectTodaysPage(second);
  expect(await marked(second)).toBe(true);
  if (isPhone) {
    await assertPageFits(page);
    await assertPageFits(second);
  }
});

// SLOW(>=2s): two contexts, the fixture's and withAlice's, each load the issue's new page.
test("withIssuePage turns the new issue page on at the first load of the default context and of a context the row makes @phone", async ({
  browser,
  context,
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const issue = await seedIssue();

  await withIssuePage(context, "alice");
  if (!isPhone) await page.setViewportSize(desktop);
  await page.goto(`/issues/${issue.key}`);
  await expect(newPageHeading(page)).toHaveText(issue.title);
  await expect(page.getByRole("tab", { exact: true, name: "Spec" })).toHaveCount(0);
  if (isPhone) await assertPageFits(page);

  await withAlice(browser, async (alice) => {
    await withIssuePage(alice.context(), "alice");
    if (!isPhone) await alice.setViewportSize(desktop);
    await alice.goto(`/issues/${issue.key}`);
    await expect(newPageHeading(alice)).toHaveText(issue.title);
    await expect(alice.getByRole("tab", { exact: true, name: "Spec" })).toHaveCount(0);
    if (isPhone) await assertPageFits(alice);
  });
});

// SLOW(>=2s): four loads of the new page, two of which wait out the two retries a refused read
test("with the setting on, an issue's loading, failure, absence and refused address are drawn inside the new page @phone", async ({
  context,
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const issue = await seedIssue();
  await withIssuePage(context, "alice");
  if (!isPhone) await page.setViewportSize(desktop);
  const newPage = page.locator("[data-issue-page]");
  const heading = newPageHeading(page);

  let failing = false;
  const held = Promise.withResolvers<void>();
  const issueRead = (url: URL) => url.pathname === `/api/v1/issues/${issue.key}`;
  await page.route(issueRead, async (route) => {
    if (failing) return route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 });
    await held.promise;
    return route.fallback();
  });

  await page.goto(`/issues/${issue.key}`);
  await expect(newPage.getByText("Loading issue…", { exact: true })).toBeVisible();
  held.resolve();
  await expect(heading).toHaveText(issue.title);
  await expect(page).toHaveTitle(`${issue.key} · ${issue.title} · Dispatch`);
  if (isPhone) await assertPageFits(page);

  failing = true;
  await page.goto(`/issues/${issue.key}`);
  await expect(heading).toHaveText("Couldn't load this issue");
  const failure = newPage.getByRole("alert").filter({ hasText: "Couldn't load this issue." });
  await expect(failure).toBeVisible();
  if (isPhone) await assertPageFits(page);
  await page.unroute(issueRead);
  await failure.getByRole("button", { name: "Retry" }).click();
  await expect(heading).toHaveText(issue.title);

  const missing = `${project}-999`;
  await page.goto(`/issues/${missing}`);
  await expect(heading).toHaveText("Issue not found");
  await expect(
    newPage.getByText(`${missing} doesn't exist, or you don't have access to it.`, { exact: true })
  ).toBeVisible();
  await expect(page).toHaveTitle("Dispatch");
  if (isPhone) await assertPageFits(page);

  await page.goto(`/issues/${issue.key}/no-such-tab`);
  await expect(heading).toHaveText("Page not found");
  if (isPhone) await assertPageFits(page);
});

// SLOW(>=2s): a refused read waits out its retries
test("TRIAL the page stays when a later read of the issue fails @phone", async ({
  page,
}, testInfo) => {
  const isPhone = testInfo.project.name === "iphone";
  const issue = await seedIssue();
  if (!isPhone) await page.setViewportSize(desktop);
  await page.goto(`/issues/${issue.key}/artifacts`);
  const summary = page.getByLabel("Summary (optional)");
  await page
    .getByLabel("Upload artifact")
    .setInputFiles({
      buffer: Buffer.from("b"),
      mimeType: "application/octet-stream",
      name: "data.bin",
    });
  await summary.fill("First draft");
  const issueRead = (url: URL) => url.pathname === `/api/v1/issues/${issue.key}`;
  await page.route(issueRead, (route) =>
    route.fulfill({ json: { code: "INTERNAL", error: "boom" }, status: 500 })
  );
  await patchIssue(issue.key, { title: "Ship the release notes today" });
  const line = page.getByRole("alert").filter({ hasText: "Could not refresh this issue." });
  await expect(line).toBeVisible({ timeout: 20_000 });
  await expect(page.getByText("data.bin")).toBeVisible();
  await expect(summary).toHaveValue("First draft");
  const boxes = {
    header: await page.locator("[data-issue-header]").boundingBox(),
    line: await line.boundingBox(),
    main: await page.locator("main").boundingBox(),
  };
  console.log(`TRIAL ${testInfo.project.name} ${JSON.stringify(boxes)}`);
  if (isPhone) await assertPageFits(page);
  const image = await page.screenshot({ quality: 40, type: "jpeg" });
  console.log(`TRIALIMAGE ${testInfo.project.name} ${image.toString("base64")}`);
  await page.unroute(issueRead);
  await line.getByRole("button", { name: "Retry" }).click();
  await expect(line).toHaveCount(0);
  await expect(page.getByText("Ship the release notes today").first()).toBeVisible();
  await expect(summary).toHaveValue("First draft");
  const focused = await page.evaluate(() => document.activeElement?.outerHTML.slice(0, 160));
  expect(`TRIAL ${testInfo.project.name} ${JSON.stringify(boxes)} FOCUS ${focused}`).toBe("shown");
});
