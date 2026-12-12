/** @stack real the server holds the empty issue and the blockers whose long titles make its
 *  sidebar taller than the window */

import {
  COLUMNS_ROW_ATTRIBUTE,
  CONDENSED_AFTER,
  IDENTITY_HEIGHT_PROPERTY,
} from "../web/src/features/issue-page/identity-block";
import { createIssue, createProject, patchIssue } from "./api";
import { settledScrollTop } from "./frames";
import {
  contentsPane,
  gotoIssue,
  issueSidebar,
  outlineControl,
  sidebarFold,
  viewportAt,
} from "./issue-page";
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

/** Long blockers, five unless `count` says otherwise, make the sidebar tall without adding a node
 *  to the body's empty outline. */
async function seedTallSidebar(count = 5): Promise<string> {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "A short body beside a tall sidebar" });
  const blockers: string[] = [];
  for (let index = 0; index < count; index += 1) {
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

/** A stuck column's own box, which `placeOf` cuts to the window, with the page's scroll, the
 *  window's height, the band's height the page publishes (`IDENTITY_HEIGHT_PROPERTY`) and whether
 *  what the column holds is taller than its box, read together after they stop moving. */
function ownBoxOf(column: Locator) {
  return settledValue(`${column}'s own box`, () =>
    column.evaluate((element, property) => {
      const box = element.getBoundingClientRect();
      const band = getComputedStyle(document.documentElement).getPropertyValue(property);
      return {
        band: Number.parseFloat(band) || 0,
        bottom: box.bottom,
        overflows: element.scrollHeight > element.clientHeight,
        page: scrollY,
        screen: innerHeight,
        top: box.top,
      };
    }, IDENTITY_HEIGHT_PROPERTY)
  );
}

/** Puts the page at `top` by script and waits until it holds still. */
async function scrollPageTo(page: Page, top: number): Promise<void> {
  await page.evaluate((to) => window.scrollTo(0, to), top);
  await settledScrollTop(page);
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

// From 1280 px the sidebar, and on Conversation the Contents pane wherever it stands, stick under
// the band in the row below the header's properties line and the view row, so at the page's top
// that row stands lower than the band. The pane stands only where the body frame B reaches 64rem
// and keeps the body's 600 px (`useContentsPaneFit`): from 1024 to 1279 px, where B is the
// window, and from 1376 px, where B is the window less the sidebar's 22rem column. At 1280 px B
// is under 64rem, so the page draws no pane there and the view row's Outline control stands in
// its place. Each column ends at the window's foot and never below it: what a column holds below
// the window cannot be seen, and the history's Show more brings its focus into the sidebar's own
// box. Each reading is the column's own box, not `placeOf`'s, which cuts it to the window. The
// sidebar is read before the pane at each width, and the widths where it stands beside the body
// before 1024 px, so a wrong sidebar height fails first on the sidebar.
// SLOW(>=2s): nine issues, then four loads, each read at the page's top, part way down and stuck.
test("from 1280 px the sidebar and wherever it stands the Contents pane end inside the window at the page's top, part way down the properties line and stuck under the band", async ({
  page,
}) => {
  // Eight blockers, so the sidebar is taller than its column at 1920x1080 as well.
  const blockers = 8;
  const key = await seedTallSidebar(blockers);
  const sizes = [
    viewportAt(1280),
    viewportAt(1440),
    { height: 1080, width: 1920 },
    viewportAt(1024),
  ];
  for (const size of sizes) {
    const at = `at ${size.width}x${size.height}`;
    await page.setViewportSize(size);
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expectIssuePageDrawn(page);
    // The sidebar's own column in the row beside the body: the fold below 1280 px is an `aside`
    // of the same mark too (`SidebarFold`), but it stands above the row, in the page's flow.
    const sidebar = page.locator(`[${COLUMNS_ROW_ATTRIBUTE}] > aside[data-issue-sidebar-slot]`);
    const beside = size.width >= 1280;
    await expect(sidebar, `${at} the sidebar's own column`).toHaveCount(beside ? 1 : 0);
    const pane = size.width >= 1024 && (size.width < 1280 || size.width >= 1376);
    if (pane) {
      await expect(contentsPane(page), `${at} Conversation draws no Contents pane`).toBeVisible();
      await expect(
        outlineControl(page),
        `${at} the view row draws the Outline control beside the Contents pane`
      ).toHaveCount(0);
    } else {
      await expect(
        outlineControl(page),
        `${at} the view row draws no Outline control in the Contents pane's place`
      ).toBeVisible();
      await expect(
        contentsPane(page),
        `${at} Conversation draws the Contents pane where it does not fit the body frame`
      ).toHaveCount(0);
    }
    if (beside) await expect(issueSidebar(page)).toContainText(`Blocker ${blockers - 1}:`);
    const columns: (readonly [string, Locator])[] = [
      ...(beside ? [["the sidebar", sidebar] as const] : []),
      ...(pane ? [["the Contents pane", contentsPane(page)] as const] : []),
    ];
    // The sidebar's column is as tall as its bound only where what it holds is taller, and a
    // shorter one ends wherever its groups end; the pane's height is its own whatever it holds.
    const tallEnough = (name: string, reading: { readonly overflows: boolean }, when: string) => {
      if (name !== "the sidebar") return;
      expect(
        reading.overflows,
        `${at} ${when} the sidebar's groups fit its column, so the reading proves nothing`
      ).toBe(true);
    };

    for (const [name, column] of columns) {
      const top = await ownBoxOf(column);
      expect(top.page, `${at} the page did not load at its top`).toBe(0);
      expect(
        top.top,
        `${at} ${name} starts at the band at the page's top, so the reading proves nothing`
      ).toBeGreaterThan(top.band + 1);
      tallEnough(name, top, "at the page's top");
      expect(
        top.bottom,
        `${at} at the page's top ${name} ends at ${top.bottom} px, below the window's foot at ${top.screen} px`
      ).toBeLessThanOrEqual(top.screen + 1);
      console.log(
        `D4-COLUMN width=${size.width} height=${size.height} column="${name}" place=top band=${top.band} top=${top.top} bottom=${top.bottom}`
      );
    }

    // Part way down the properties line: a scroll shorter than the line, and no longer than the
    // page scrolls before the band turns slim (`CONDENSED_AFTER`), so the row still stands
    // below the band.
    const line = await boxOf(page.getByTestId("issue-state-actions"));
    const partWay = Math.min(Math.floor(line.height / 2), CONDENSED_AFTER);
    expect(partWay, `${at} the properties line has no height to scroll into`).toBeGreaterThan(0);
    await scrollPageTo(page, partWay);
    for (const [name, column] of columns) {
      const scrolled = await ownBoxOf(column);
      expect(scrolled.page, `${at} the page is not ${partWay} px down`).toBe(partWay);
      expect(
        scrolled.top,
        `${at} ${name} is stuck ${partWay} px down, so the reading proves nothing`
      ).toBeGreaterThan(scrolled.band + 1);
      tallEnough(name, scrolled, `${partWay} px down`);
      expect(
        scrolled.bottom,
        `${at} ${partWay} px down ${name} ends at ${scrolled.bottom} px, below the window's foot at ${scrolled.screen} px`
      ).toBeLessThanOrEqual(scrolled.screen + 1);
      console.log(
        `D4-COLUMN width=${size.width} height=${size.height} column="${name}" place=${partWay} band=${scrolled.band} top=${scrolled.top} bottom=${scrolled.bottom}`
      );
    }

    // Stuck: the page at its end, the row's top far above the band.
    await scrollPageTo(page, await page.evaluate(() => document.documentElement.scrollHeight));
    for (const [name, column] of columns) {
      const stuck = await ownBoxOf(column);
      expect(stuck.page, `${at} the page did not scroll past ${partWay} px`).toBeGreaterThan(
        partWay
      );
      expect(
        Math.abs(stuck.top - stuck.band),
        `${at} ${name} stands at ${stuck.top} px with the page ${stuck.page} px down, not stuck under the band of ${stuck.band} px`
      ).toBeLessThanOrEqual(1);
      tallEnough(name, stuck, "stuck");
      expect(
        stuck.bottom,
        `${at} stuck ${name} ends at ${stuck.bottom} px, below the window's foot at ${stuck.screen} px`
      ).toBeLessThanOrEqual(stuck.screen + 1);
      expect(
        stuck.bottom,
        `${at} stuck ${name} ends at ${stuck.bottom} px, short of the window's foot at ${stuck.screen} px`
      ).toBeGreaterThanOrEqual(stuck.screen - 1);
      console.log(
        `D4-COLUMN width=${size.width} height=${size.height} column="${name}" place=stuck page=${stuck.page} band=${stuck.band} top=${stuck.top} bottom=${stuck.bottom}`
      );
    }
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
