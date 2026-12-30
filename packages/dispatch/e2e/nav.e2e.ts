/** @stack real the sidebar's badges are counts the server computes over the issues and asks the row
 *  seeds, and the row asserts the exact set of requests the page makes of that server */
import { createAsk, createIssue, createProject } from "./api";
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
    if (request.method() === "GET" && url.pathname === "/api/v1/issues") {
      issueRequests.push(url.search);
    }
    if (
      request.method() === "GET" &&
      url.pathname.startsWith("/api/v1/issues/") &&
      !url.pathname.endsWith("/subscribers")
    ) {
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
    await expect.poll(() => issueRequests).toEqual(["?pinned=true"]);
    await page.screenshot({ path: testInfo.outputPath("projects-sidebar.png"), fullPage: true });
  } finally {
    await context.close();
  }
});

test("a project name with no break in it is cut inside its rail entry, and its link names it whole", async ({
  browser,
}) => {
  const name = `Platform${"Infrastructure".repeat(5)}`;
  await createProject({ key: "LONG", name });
  const context = await asUser(browser, "alice");
  const page = await context.newPage();
  try {
    await page.setViewportSize({ width: 1280, height: 800 });
    await page.goto("/");
    const navigation = page.getByRole("navigation", { name: "Navigation" });
    const link = navigation.locator('a[href="/projects/LONG"]');
    await expect(link).toHaveAccessibleName(new RegExp(name));
    const words = link.getByText(name, { exact: true });
    await expect(words).toBeVisible();
    const read = await words.evaluate((element) => {
      const rail = element.closest("nav");
      const row = element.closest("a");
      if (rail === null || row === null) throw new Error("the name stands in no rail entry");
      return {
        cut: getComputedStyle(element).textOverflow === "ellipsis",
        inRow: element.getBoundingClientRect().right <= row.getBoundingClientRect().right,
        railFits: rail.scrollWidth <= rail.clientWidth + 1,
      };
    });
    expect(read).toEqual({ cut: true, inRow: true, railFits: true });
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
