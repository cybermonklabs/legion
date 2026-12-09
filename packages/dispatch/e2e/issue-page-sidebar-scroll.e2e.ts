/** @stack real the server holds the empty issue and the blockers whose long titles make its
 *  sidebar taller than the window */

import { createIssue, createProject, patchIssue } from "./api";
import { settledScrollTop } from "./frames";
import { gotoIssue, issueSidebar, sidebarFold, viewportAt } from "./issue-page";
import { expectIssuePageDrawn, focusThePage, nodeRows } from "./issue-page-g";
import { historyHeading, historyPanel } from "./issue-page-m";
import { withIssuePage } from "./issue-page-option";
import { settledValue } from "./settled";
import { test as dispatchTest, expect, type Locator, type Page } from "./test";

const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

/** Five long blockers make the sidebar tall without adding a node to the body's empty outline. */
async function seedTallSidebar(): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A short body beside a tall sidebar" });
  const blockers: string[] = [];
  for (let index = 0; index < 5; index += 1) {
    const blocker = await createIssue({
      force: true,
      project: "CORE",
      title: `Blocker ${index}: a title long enough to wrap over several lines of the sidebar's value column, beside its label`,
    });
    blockers.push(blocker.key);
  }
  await patchIssue(issue.key, { blocked_by: blockers });
  return issue.key;
}

/** A mounted box after layout has settled, not a loading-state measurement. */
async function boxOf(locator: Locator) {
  const box = await settledValue(`${locator}'s box`, () => locator.boundingBox());
  if (box === null) throw new Error(`${locator} has no box`);
  return box;
}

/** The page's scroll and the sidebar host's own scroll, read together after they stop moving. */
function placeOf(column: Locator) {
  return settledValue("the page and sidebar's scroll positions", () =>
    column.evaluate((element) => {
      const box = element.getBoundingClientRect();
      return {
        bottom: Math.min(box.bottom, innerHeight),
        page: Math.round(scrollY),
        room: element.scrollHeight - element.clientHeight,
        sidebar: Math.round(element.scrollTop),
        top: Math.max(box.top, 0),
      };
    })
  );
}

/** Wheel over the visible part of the host, rather than scrolling an element through script. */
async function wheelOver(page: Page, column: Locator, delta: number): Promise<void> {
  const box = await boxOf(column);
  await page.mouse.move(
    box.x + box.width / 2,
    (Math.max(box.y, 0) +
      Math.min(box.y + box.height, viewportAt(page.viewportSize()?.width ?? 1440).height)) /
      2
  );
  await page.mouse.wheel(0, delta);
}

// A tall sidebar used to lengthen the page, so a wheel over it moved the short body too.
// SLOW(>=2s): six issues, two loads, real wheels through the sidebar, then the history's key landing.
test("from 1280 px a tall sidebar scrolls independently while a wheel over the body scrolls the page", async ({
  page,
}) => {
  const key = await seedTallSidebar();
  for (const width of [1280, 1440]) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    await expect(nodeRows(page), "the body must be the empty outline").toHaveCount(0);
    const groups = issueSidebar(page);
    await expect(groups).toContainText("Blocker 4:");
    const column = page.locator("aside[data-issue-sidebar-slot]");
    const about = groups.locator('[data-sidebar-group="About"]');
    expect(
      (await boxOf(groups)).height,
      "the sidebar really is taller than the window"
    ).toBeGreaterThan(900);
    expect((await boxOf(about)).y, "About starts below the window").toBeGreaterThan(900);
    const before = await placeOf(column);
    expect(before.page).toBe(0);
    const body = page.getByTestId("issue-column");
    const bodyTop = (await boxOf(body)).y;

    // Stop each wheel at the sidebar's own end, not after it, where scroll chaining may begin.
    for (let step = 0; step < 20; step += 1) {
      const current = await placeOf(column);
      const target = await boxOf(about);
      if (target.y >= current.top && target.y + target.height <= current.bottom) break;
      await wheelOver(page, column, Math.min(240, current.room - current.sidebar || 240));
      await expect
        .poll(() => column.evaluate((element) => element.scrollTop), {
          message: `at ${width} px the wheel must scroll the sidebar, not the page`,
        })
        .toBeGreaterThan(current.sidebar);
      const next = await placeOf(column);
      expect(next.page, `at ${width} px a sidebar wheel moved the page`).toBe(before.page);
    }
    const revealed = await placeOf(column);
    const aboutBox = await boxOf(about);
    expect(aboutBox.y).toBeGreaterThanOrEqual(revealed.top - 1);
    expect(aboutBox.y + aboutBox.height).toBeLessThanOrEqual(revealed.bottom + 1);
    expect((await boxOf(body)).y, "sidebar wheels must leave the body still").toBe(bodyTop);

    const bodyBox = await boxOf(body);
    await page.mouse.move(bodyBox.x + bodyBox.width / 2, Math.max(bodyBox.y, 0) + 100);
    await page.mouse.wheel(0, 100);
    await expect.poll(() => page.evaluate(() => scrollY)).toBeGreaterThan(before.page);
    const bodyScrolled = await placeOf(column);
    expect(bodyScrolled.sidebar, "a body wheel must leave the sidebar still").toBe(
      revealed.sidebar
    );
    console.log(
      `D4-SIDEBAR width=${width} sidebar=${before.sidebar}->${revealed.sidebar} page-during-sidebar=${revealed.page} page-after-body=${bodyScrolled.page}`
    );

    // Keyboard landings use the sidebar's scroll owner, and the composer stays beside it.
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("v");
    await expect(historyPanel(page)).toBeFocused();
    const landed = await placeOf(column);
    const heading = await boxOf(historyHeading(page));
    expect(heading.y).toBeGreaterThanOrEqual(landed.top - 1);
    expect(heading.y + heading.height).toBeLessThanOrEqual(landed.bottom + 1);
    const composer = await boxOf(page.getByTestId("issue-composer"));
    expect(composer.x + composer.width).toBeLessThanOrEqual((await boxOf(column)).x + 1);
    expect(composer.y + composer.height).toBeLessThanOrEqual(900);
  }
});

// SLOW(>=2s): six issues and loads at the fold's two requested widths and the phone's width.
test("the 1024 and 1146 px fold and the phone's foot sidebar still scroll with the page @phone", async ({
  page,
}) => {
  const key = await seedTallSidebar();
  const widths = test.info().project.name === "iphone" ? [390] : [1024, 1146, 390];
  for (const width of widths) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    const column = page.locator("aside[data-issue-sidebar-slot]");
    const groups = issueSidebar(page);
    if (width > 760) {
      await expect(sidebarFold(page)).toHaveAttribute("aria-expanded", "false");
      await expect(groups).toBeHidden();
      await sidebarFold(page).click();
      await expect(sidebarFold(page)).toHaveAttribute("aria-expanded", "true");
    } else {
      await expect(sidebarFold(page)).toHaveCount(0);
      const body = await boxOf(page.getByTestId("issue-column"));
      expect((await boxOf(column)).y).toBeGreaterThanOrEqual(body.y + body.height - 1);
      await groups
        .locator('[data-sidebar-group="Where it sits"]')
        .evaluate((group) => group.scrollIntoView({ block: "start" }));
    }
    await expect(groups).toContainText("Blocker 2:");
    const before = await placeOf(column);
    const top = (await boxOf(groups)).y;
    await wheelOver(page, column, 200);
    await expect.poll(() => page.evaluate(() => scrollY)).toBeGreaterThan(before.page);
    await settledScrollTop(page);
    const after = await placeOf(column);
    expect(after.sidebar, `at ${width} px the sidebar must not scroll on its own`).toBe(0);
    expect((await boxOf(groups)).y).toBeLessThan(top);
    console.log(
      `D4-FLOW width=${width} sidebar=${after.sidebar} page=${before.page}->${after.page}`
    );
  }
});

// A deep chain with the maximum project-key width and a long parent title fills the line even
// after the title's existing word-boundary cut. The shallow seed of c-fixes row 28 missed it.
// SLOW(>=2s): five related issues and two loads, waiting for the breadcrumb's ancestor reads.
test("the breadcrumb keeps its controls on the first line at 1024 and 1146 px with a long chain", async ({
  page,
}) => {
  await createProject({ key: "HEADERSXYZ", name: "A wide breadcrumb" });
  let parent: string | undefined;
  for (let level = 0; level < 5; level += 1) {
    const issue = await createIssue({
      force: true,
      project: "HEADERSXYZ",
      title: "WIDE WINDOW MIRROR WORK WITH MULTIPLE WORKERS BEFORE THE FINAL CUTOVER",
      ...(parent === undefined ? {} : { parent }),
    });
    parent = issue.key;
  }
  for (const width of [1024, 1146]) {
    await page.setViewportSize(viewportAt(width));
    await gotoIssue(page, `/issues/${parent}/conversation`);
    const row = page.getByTestId("issue-identity");
    await expect(row.locator("[data-breadcrumb-title]")).toBeVisible();
    // Pin, Close issue and "⋯", the acts row one holds at its right end (the design's 11.1
    // row 9); the tree's own controls wrap with it.
    const reading = await settledValue(`the breadcrumb at ${width} px`, () =>
      row.evaluate((element) => {
        const top = element.getBoundingClientRect().top;
        return [
          ...element.querySelectorAll<HTMLElement>(
            '[data-issue-action="pin"], [data-issue-action="close"], button[aria-label="Issue actions"]'
          ),
        ]
          .filter((button) => button.getClientRects().length > 0)
          .map((button) => ({
            name: button.getAttribute("aria-label") ?? button.textContent?.trim(),
            top: Math.round(button.getBoundingClientRect().top - top),
          }));
      })
    );
    expect(reading.length, `at ${width} px row one draws Pin, Close issue and ⋯`).toBe(3);
    expect(
      reading.filter((control) => control.top > 1),
      `at ${width} px: ${JSON.stringify(reading)}`
    ).toEqual([]);
  }
});
