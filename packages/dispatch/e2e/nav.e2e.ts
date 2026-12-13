/** @stack real the sidebar's badges are counts the server computes over the issues and asks the row
 *  seeds, and the row asserts the exact set of requests the page makes of that server */
import { createAsk, createIssue, createProject } from "./api";
import { isLanding, LANDING_PATH } from "./landing";
import { expectNoUnnamedScrollStop, expectRunsPast, walkTabStops } from "./scroll-box-stops";
import { expect, test } from "./test";
import { asUser } from "./users";

/**
 * What the navigation shows in the two configurations the `iphone` project is part of. The row
 * below is read on a desktop and in the phone drawer, and a stubbed row runs in one
 * configuration only - `stub` or `stub-phone`, never both - so it stays here. The rest of this
 * family, the phone badge among it, is in `nav.stub.e2e.ts`.
 */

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
  // The sidebar must never fan out per issue. The one sanctioned per-issue request on the
  // Inbox is an ask card's `GET /issues/{key}/subscribers` (`AskRecipients`, for `Reaches N`),
  // which the card makes once the popover beside its asker's name is opened: the card's, not
  // the navigation's, so the recorder leaves it out.
  //
  // The navigation's own read is its pinned list, and the request that carries it on a cold
  // page is the landing: that one answer carries the pinned issues beside the rest of the shell
  // and seeds them under the key the sidebar reads them by (`web/src/api/queries.ts`,
  // `seedShell`), so the page asks `/issues?pinned=true` not at all. Either request is one read
  // of that list and both are recorded, so a page that sent the landing AND the list's own
  // route would record two and fail here, as a page that fanned out per issue always has.
  const issueRequests: string[] = [];
  page.on("request", (request) => {
    const url = new URL(request.url());
    if (request.method() !== "GET") {
      return;
    }
    if (isLanding(url)) {
      issueRequests.push(url.pathname);
    }
    if (url.pathname === "/api/v1/issues") {
      issueRequests.push(url.search);
    }
    if (url.pathname.startsWith("/api/v1/issues/") && !url.pathname.endsWith("/subscribers")) {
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
    await expect(navigation.getByRole("heading", { name: "Pinned" })).toHaveCount(0);
    await expect(navigation.locator('a[href="/projects/CORE"]')).toContainText("2");
    await expect(navigation.locator('a[href="/projects/OPS"]')).toContainText("1");
    await expect(navigation.getByRole("link", { name: "Settings" })).toBeVisible();
    await expect(navigation.getByRole("link", { name: /^(CORE|OPS)-\d+/ })).toHaveCount(0);
    // The Inbox makes no per-issue read of its own either: the list is one read of the Inbox -
    // carried, on this page, by the same landing - and the reading pane (INFRA-575) draws the
    // selected question from the row it already holds. Only a question written as a decision
    // block has its issue read, for the one field the live document is handed - whether the
    // issue is closed (`DecisionBody` in `ReadingPane.tsx`). These three are ordinary
    // questions, so the pane reads no issue and the navigation's one read stands alone.
    await expect.poll(() => issueRequests).toEqual([LANDING_PATH]);
    await page.screenshot({ path: testInfo.outputPath("projects-sidebar.png"), fullPage: true });
  } finally {
    await context.close();
  }
});

// The Layout rule (`web/src/AGENTS.md`), point 2: a project's name with no break in it wraps
// inside its rail entry, so the rail never scrolls sideways and the entry's count keeps its place.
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
// @firefox: the engine makes a box that scrolls a Tab stop of its own,
// holding controls or not.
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
