/** @stack real the sidebar's badges are counts the server computes over the issues and asks the row
 *  seeds, and the row asserts the exact set of requests the page makes of that server; another row
 *  creates an issue on the server while a page is open */
import { createAsk, createIssue, createProject } from "./api";
import { apiPath } from "./api-path";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { expect, test } from "./test";
import { asUser } from "./users";

const session = { actor: { id: "e2e-nav", kind: "session" as const }, as: "agent" as const };

test("sidebar shows Inbox, Pinned, one row per project with its open-ask badge, and Settings — never an issue row — on desktop and in the phone drawer @phone", async ({
  browser,
}, testInfo) => {
  await createProject({ key: "CORE", name: "Core" });
  await createProject({ key: "OPS", name: "Operations" });
  const coreIssues = await Promise.all(
    Array.from({ length: 12 }, (_value, index) =>
      createIssue({ project: "CORE", title: `Core issue ${index + 1}` })
    )
  );
  const opsIssues = await Promise.all(
    Array.from({ length: 8 }, (_value, index) =>
      createIssue({ project: "OPS", title: `Operations issue ${index + 1}` })
    )
  );
  await Promise.all([
    ...coreIssues
      .slice(0, 2)
      .map((issue, index) => createAsk(issue.key, { question: `Core ask ${index + 1}` }, session)),
    ...opsIssues
      .slice(0, 1)
      .map((issue) => createAsk(issue.key, { question: "Operations ask" }, session)),
  ]);

  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  const issueRequests: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    const path = apiPath(url.pathname);
    if (request.method() !== "GET" || path === undefined) return;
    if (path === "issues") issueRequests.push(url.search);
    else if (/(^|\/)issues(\/|$)/.test(path) && !path.endsWith("/subscribers")) {
      issueRequests.push(url.pathname);
    }
  });

  try {
    await page.goto("/");
    if (testInfo.project.name === "iphone") {
      await page.getByRole("button", { name: "Open navigation" }).click();
    }
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    await expect(navigation.getByRole("link", { name: "Inbox" })).toContainText("3");
    await expect(navigation.getByRole("heading", { name: "Pinned", exact: true })).toHaveCount(0);
    await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("2");
    await expect(navigation.locator('a[href="/projects/OPS"]')).toContainText("1");
    await expect(navigation.getByRole("link", { name: "Settings" })).toBeVisible();
    await expect(navigation.getByRole("link", { name: /^(CORE|OPS)-\d+/ })).toHaveCount(0);
    await expect.poll(() => issueRequests).toEqual(["?pinned=true&sort=created&limit=250"]);
    await page.screenshot({ path: testInfo.outputPath("projects-sidebar.png"), fullPage: true });
  } finally {
    await context.close();
  }
});

test("a project name with no break in it wraps inside its rail entry", async ({ browser }) => {
  const name = `Platform${"Infrastructure".repeat(5)}`;
  await createProject({ key: "LONG", name });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto("/");
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    const words = navigation.locator('a[href="/projects/LONG"]').getByText(name, { exact: true });
    await expect(words).toBeVisible();
    const read = await words.evaluate((element) => ({
      fits: element.scrollWidth <= element.clientWidth + 1,
      railFits: (() => {
        const rail = element.closest("nav");
        return rail !== null && rail.scrollWidth <= rail.clientWidth + 1;
      })(),
    }));
    expect(read).toEqual({ fits: true, railFits: true });
  } finally {
    await context.close();
  }
});
// SLOW(>=2s): seeding sixteen projects to overflow the sidebar and walking every Tab stop on /.
test("the sidebar navigation box makes no unnamed Tab stop @firefox", async ({ browser }) => {
  await Promise.all(
    Array.from({ length: 16 }, (_unused, index) =>
      createProject({ key: `NAV${index + 1}`, name: `Project ${index + 1}` })
    )
  );
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ height: 720, width: 1280 });
    await page.goto("/");
    const box = page.locator('aside[aria-label="Navigation"] > div');
    await expect(box, "the desktop sidebar navigation box is not drawn").toBeVisible();
    await expect(
      box.getByRole("link", { name: "Project 16" }),
      "the sidebar navigation box does not hold its project links"
    ).toBeVisible();
    await expectRunsPast(box, "the sidebar navigation box", { axis: "y" });

    const stops = await walkTabStops(page, { bound: 200 });
    expectNoUnnamedScrollStop({ "sidebar navigation at 1280": stops });
  } finally {
    await context.close();
  }
});

test("an issue created after its page said that it was not found is there when the reader goes back", async ({
  page,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  await createIssue({ project: "CORE", title: "The first issue" });
  const absent = page.getByRole("heading", { name: "Issue not found" });
  let withheld = 0;
  await page.routeWebSocket(
    (url) => url.pathname === "/ws/live",
    (socket) => {
      const server = socket.connectToServer();
      server.onMessage((message) => {
        if (String(message).includes('"issue.created"')) withheld += 1;
        else socket.send(message);
      });
    }
  );
  await page.goto("/issues/CORE-2");
  await expect(absent).toBeVisible();
  await page.getByRole("link", { name: "Back to inbox" }).click();
  await expect(absent).toHaveCount(0);

  const created = await createIssue({ project: "CORE", title: "The second issue" });
  expect(created.key).toBe("CORE-2");
  await expect.poll(() => withheld, "the live feed tells of the new issue").toBeGreaterThan(0);
  await page.goBack();
  await expect(page).toHaveTitle("CORE-2 · The second issue · Dispatch");
  await expect(page.getByRole("tablist", { name: "Issue detail" })).toBeVisible();
  await expect(absent).toHaveCount(0);
});
