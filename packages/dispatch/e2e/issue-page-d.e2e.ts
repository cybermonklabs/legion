/** @stack real each row signs in for real and turns the new page on through that login's stored
 *  preference, and the view row's counts are the server's coverage, results and block reads of the
 *  seeded issue */
import { ISSUE_TAB_LABELS } from "../web/src/features/issue/issue-tab-list";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { PRESET_NAMES, PRESET_ORDER, type Preset } from "../web/src/features/issue-page/page-words";
import {
  createAsk,
  createIssue,
  createIssueArtifact,
  createProject,
  createProjectDocument,
  getArtifact,
  getAsk,
  requestApproval,
  withOpenedAsk,
} from "./api";
import { nextFrames, scrollOffsets } from "./frames";
import {
  closeDetails,
  contentsPane,
  filterRow,
  gotoIssue,
  iconRail,
  issueColumnAllocation,
  issueColumnWidth,
  issuePage,
  issueRead,
  issueSidebar,
  marginResizeHandle,
  marginShell,
  openDetails,
  openMenu,
  outlineControl,
  outlineSheet,
  phase,
  presetChooser,
  presetCount,
  presetMenu,
  presetMenuItem,
  presetRow,
  presetToggle,
  presetToggles,
  presetToolbar,
  sidebarFold,
  viewportAt,
} from "./issue-page";
import { expectOpeningLanded, focusThePage } from "./issue-page-g";
import { seedTallSpec } from "./issue-page-j";
import { withIssuePage } from "./issue-page-option";
import { modKey } from "./keyboard-palette";
import { searchable, searchPath, searchSession } from "./search";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Route, test } from "./test";
import { expectLoadSettled, watchApiRequests } from "./traffic";
import { assertNoSidewaysScroll, assertPageFits, assertWhole } from "./unclipped";
import { asUser } from "./users";

/**
 * The new issue page's frame (part D): the icon
 * rail, responsive property sidebar, retained comment drawer, Contents pane and Outline sheet, the view row and its
 * chords, the frame's skeleton, and the guards that today's shell is what every other reader
 * and every other page still gets. Every row but the preference-off guard turns the new page on
 * (`phase`, `withIssuePage`).
 */

/** Two statements, so Spec counts two, and one check, so Verification counts one. */
const SPEC = `:::requirement{#r1}
The frame keeps the page's width.
:::

:::requirement{#r2}
The view row is one line at every width.
:::
`;

/** What the seed below gives each control of the view row to count: no question and no thread
 *  of the reader's, two statements, one check, no plan and no decision. Dashboard draws no count,
 *  and neither does Threads, since no thread waits on the reader. */
const SEEDED_COUNTS: Readonly<Record<Exclude<Preset, "dashboard" | "threads">, number>> = {
  conversation: 0,
  decisions: 0,
  plan: 0,
  spec: 2,
  verification: 1,
};

/** An agent, whose question waits on the reader. */
const AGENT = { actor: { id: "e2e-frame-agent", kind: "session" as const }, as: "agent" as const };

/** One issue with a spec of two statements and a Verification document of one check, and beside
 *  it a second issue whose question waits on alice, FRM's default assignee, so the rail's Inbox
 *  has a count to draw. */
async function seedFrame(): Promise<{ key: string }> {
  await createProject({ key: "FRM", name: "Frame" });
  const issue = await createIssue({ project: "FRM", spec: SPEC, title: "The new page's frame" });
  await createIssueArtifact(issue.key, {
    content: `:::check{#c1 serves="dispatch://${issue.key}/spec#b-r1" surface="browser" run="bun run e2e -- e2e/issue-page-d.e2e.ts"}
The frame keeps the page's width.
:::
`,
    name: "verification.md",
  });
  const waiting = await createIssue({ project: "FRM", title: "A question for the reader" });
  await createAsk(waiting.key, { question: "Is the frame ready?" }, AGENT);
  return { key: issue.key };
}

/** The widths R10 of the part holds the frame to. */
const WIDTHS = [320, 390, 768, 1024, 1280, 1440] as const;

/** R10's widths with 390 px first, the width the view row's negative control names. */
const PHONE_FIRST = [390, ...WIDTHS.filter((width) => width !== 390)] as const;

/** The column that holds the stage and the foot, inside its insets. */
async function stageWidth(page: Page): Promise<number> {
  return page.getByTestId("issue-column").evaluate((column) => {
    const style = getComputedStyle(column);
    return (
      column.clientWidth -
      Number.parseFloat(style.paddingLeft) -
      Number.parseFloat(style.paddingRight)
    );
  });
}

/** `locator`'s box once it is drawn, failing the row where it is never drawn. */
async function boxOf(
  locator: Locator,
  what: string
): Promise<{
  height: number;
  width: number;
  x: number;
  y: number;
}> {
  await expect(locator, `${what} is not drawn`).toBeVisible();
  // The wait above drew the element, and a drawn element has a box, so the box is there.
  const box = await locator.boundingBox();
  if (box === null) throw new Error(`${what} draws no box`);
  return box;
}

/**
 * Fails the row where anything drawn inside `locator` reaches past its box's end edge, the side a
 * box scrolls to, naming each: every descendant element's border box, and the text each holds
 * where it does not clip that text itself. What an element that clips holds is drawn inside that
 * element alone, so the element is read in its place. An element that draws nothing -
 * `display: none`, hidden, or cut to a pixel for a screen reader - is skipped, as the layout
 * rule's instrument skips it (`layout-measure.ts`). The start edge is not read: a ghost control
 * that starts a line hangs its own 8 px of padding past it by design (`dsGhostControlStart`), and
 * a box's `scrollWidth` never counted that side either.
 *
 * The box's `scrollWidth` is not the measure: under a coarse pointer each design control hangs a
 * 44 px press square off itself, an `::after` that takes no room in the layout and draws nothing
 * (`styles.css`'s `ds-control`). Where such a control stands at the box's end edge - the pin that
 * ends a History entry - the `scrollWidth` of a box whose overflow is visible counts the part of
 * the square past that edge, though nothing is drawn there and nothing scrolls.
 */
async function assertDrawnInside(locator: Locator, what: string): Promise<void> {
  const { end, past } = await locator.evaluate((box) => {
    const edge = box.getBoundingClientRect().right;
    const passes = (right: number) => right > edge + 0.5;
    const name = (element: Element) =>
      `${element.tagName.toLowerCase()} "${
        element.getAttribute("aria-label") ??
        element.getAttribute("data-sidebar-row") ??
        element.getAttribute("data-sidebar-group") ??
        (element.textContent ?? "").trim().slice(0, 40)
      }"`;
    const insideAClip = (element: Element) => {
      for (let at = element.parentElement; at !== null && at !== box; at = at.parentElement) {
        if (getComputedStyle(at).overflowX !== "visible") return true;
      }
      return false;
    };
    const found: string[] = [];
    for (const element of box.querySelectorAll("*")) {
      if (
        element.getClientRects().length === 0 ||
        !element.checkVisibility({ visibilityProperty: true }) ||
        insideAClip(element)
      ) {
        continue;
      }
      const style = getComputedStyle(element);
      const own = element.getBoundingClientRect();
      if (
        (own.width <= 1 && own.height <= 1) ||
        style.clip === "rect(0px, 0px, 0px, 0px)" ||
        style.clipPath === "inset(50%)"
      ) {
        continue;
      }
      if (passes(own.right)) found.push(`${name(element)} ends at ${own.right} px`);
      if (style.overflowX !== "visible") continue;
      for (const node of element.childNodes) {
        if (node.nodeType !== Node.TEXT_NODE || (node.textContent ?? "").trim() === "") continue;
        const range = document.createRange();
        range.selectNodeContents(node);
        const right = Math.max(
          ...[...range.getClientRects()].filter((rect) => rect.width > 0).map((rect) => rect.right)
        );
        if (passes(right)) {
          found.push(
            `the text "${(node.textContent ?? "").trim().slice(0, 40)}" of ${name(element)} ends at ${right} px`
          );
        }
      }
    }
    return { end: edge, past: found };
  });
  expect(past, `${what} draws past its end edge at ${end} px: ${past.join("; ")}`).toEqual([]);
}

/**
 * Fails the row where `locator`'s box scrolls sideways as the layout rule's instrument counts a
 * box's scroll (`layout-measure.ts`'s `box-scroll`): its `overflow-x` is `auto` or `scroll`, and
 * what it holds is wider than it. A box whose overflow is visible scrolls nothing: what passes it
 * is drawn on the page, whose own sideways scroll `assertPageFits` reads, and that box's
 * `scrollWidth` counts the press squares `assertDrawnInside` says are no measure.
 */
async function assertBoxScrollsNot(locator: Locator, what: string): Promise<void> {
  // One read is enough: each caller reads the box after the row waited for its page to settle,
  // and an overflow style that does not scroll leaves nothing to wait for.
  const box = await locator.evaluate((element) => ({
    client: element.clientWidth,
    overflow: getComputedStyle(element).overflowX,
    scroll: element.scrollWidth,
  }));
  if (box.overflow !== "auto" && box.overflow !== "scroll") return;
  expect(
    box.scroll,
    `${what} scrolls sideways: ${box.scroll} px of content in ${box.client} px`
  ).toBeLessThanOrEqual(box.client);
}

/**
 * Each box inside `locator` that a reader can scroll sideways, named with how far it scrolls and
 * its two widths: `locator`'s own box and every descendant whose `overflow-x` is `auto` or
 * `scroll`, the boxes the layout rule's instrument counts a scroll of (`layout-measure.ts`'s
 * `box-scroll`). The measure is a scroll: each box is scrolled as far toward its end edge as it
 * goes, its `scrollLeft` read, and the box put back where it stood. A box whose overflow is
 * visible is no scroll container and reads 0, though its `scrollWidth` counts the press squares
 * `assertDrawnInside` says are no measure; a box that scrolls reads how far it went.
 */
async function sidewaysScrolls(locator: Locator): Promise<string[]> {
  // One read is enough: each caller reads the boxes after the row waited for its page to settle,
  // and hands the answer to an assertion that names each box it holds.
  return locator.evaluate((outer) => {
    const name = (element: Element) =>
      `${element.tagName.toLowerCase()} "${
        element.getAttribute("aria-label") ??
        element.getAttribute("data-sidebar-row") ??
        element.getAttribute("data-sidebar-group") ??
        (element.textContent ?? "").trim().slice(0, 40)
      }"`;
    const scrolls: string[] = [];
    for (const box of [outer, ...outer.querySelectorAll("*")]) {
      const overflow = getComputedStyle(box).overflowX;
      if (box !== outer && overflow !== "auto" && overflow !== "scroll") continue;
      const stood = box.scrollLeft;
      box.scrollTo({ behavior: "instant", left: box.scrollWidth });
      const reach = box.scrollLeft;
      box.scrollTo({ behavior: "instant", left: stood });
      if (reach > 0) {
        scrolls.push(
          `${name(box)} scrolls ${reach} px sideways: ${box.scrollWidth} px of content in ${box.clientWidth} px`
        );
      }
    }
    return scrolls;
  });
}

/**
 * Fails the row where a box inside the property groups scrolls sideways at `width`, naming each
 * (`sidewaysScrolls`). Then the reading's control, on every run: the People group, which the
 * sidebar draws even where its values are empty, is made to scroll sideways by inline styles -
 * `overflow-x: auto` and a child wider than it - and the same reading has to name that group and
 * no other box. The styles are then taken away. A reading that reads nothing passes the groups
 * and fails here.
 */
async function assertGroupsScrollNot(page: Page, width: number): Promise<void> {
  const groups = issueSidebar(page);
  const scrolls = await sidewaysScrolls(groups);
  expect(
    scrolls,
    `a box inside the property groups scrolls sideways at ${width} px: ${scrolls.join("; ")}`
  ).toEqual([]);

  const people = groups.locator('[data-sidebar-group="People"]');
  await people.evaluate((group) => {
    const wide = document.createElement("div");
    wide.setAttribute("data-e2e-wide", "");
    wide.style.height = "1px";
    wide.style.width = `${group.clientWidth + 200}px`;
    group.append(wide);
    group.style.overflowX = "auto";
  });
  const altered = await sidewaysScrolls(groups);
  expect(
    altered,
    `the reading did not name the People group alone, made to scroll sideways at ${width} px: ${altered.join("; ")}`
  ).toEqual([expect.stringMatching(/^section "People" scrolls [1-9]\d* px sideways: /u)]);
  // The group draws no inline style of its own, so taking the property away restores it.
  await people.evaluate((group) => {
    group.querySelector(":scope > [data-e2e-wide]")?.remove();
    group.style.removeProperty("overflow-x");
  });
}

/** The Contents pane's width beside a measured B: a quarter of B, clamped to 280-420 px. Written
 *  out here, not taken from the app's `computeContentsPaneFit`, so the rows check that rule. */
function contentsWidthAt(body: number): number {
  return Math.min(420, Math.max(280, Math.round(body * 0.25)));
}

// c-frame (1): the frame's half of the checkpoint's "one panel of properties holds no
// conversation list @phone".
test("the frame draws an icon rail, the responsive sidebar and the Contents pane @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedFrame, async (page, { key }) => {
    await gotoIssue(page, `/issues/${key}/conversation`);

    // The rail: 56 px at the left edge, the window's height, R2's links in order, no tooltip, and
    // no sidebar beside it.
    await expect(iconRail(page), "the new page draws no icon rail").toHaveCount(1);
    const rail = await boxOf(iconRail(page), "the rail");
    expect(rail.x, "the rail is not at the left edge").toBe(0);
    expect(rail.width, "the rail is not 56 px wide").toBe(56);
    expect(rail.height, "the rail is not the window's height").toBe(900);
    // The Inbox link names its count: the seed's question for alice.
    await expect
      .poll(
        async () =>
          (await iconRail(page).getByRole("link").nth(1).getAttribute("aria-label")) ?? "",
        { message: "the rail's second link is not the Inbox with its count" }
      )
      .toMatch(/^Inbox [1-9]\d*$/);
    const links = await iconRail(page)
      .getByRole("link")
      .evaluateAll((all) => all.map((link) => link.getAttribute("aria-label") ?? ""));
    expect(
      [links[0], ...links.slice(2)],
      "the rail's links are not Dispatch, Inbox, Agents, Priorities, Delivery, Pipeline, the project and Settings"
    ).toEqual(["Dispatch", "Agents", "Priorities", "Delivery", "Pipeline", "FRM", "Settings"]);
    await expect(iconRail(page).getByRole("link", { exact: true, name: "FRM" })).toHaveAttribute(
      "aria-current",
      "true"
    );
    expect(await iconRail(page).locator("[title]").count(), "a rail entry carries a title").toBe(0);
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" }),
      "the new page draws the sidebar beside its rail"
    ).toHaveCount(0);
    // Its foot opens the whole navigation over the page, and Escape closes it.
    await iconRail(page).getByRole("button", { exact: true, name: "Open navigation" }).click();
    const navigation = page.getByRole("dialog", { exact: true, name: "Navigation" });
    await expect(navigation, "the rail's foot opens no navigation").toBeVisible();
    await page.keyboard.press("Escape");
    await expect(navigation).toBeHidden();
    // `Shift+S`, which folds today's sidebar, does nothing in the frame: no sidebar, the rail, and
    // the reader's stored sidebar unchanged, which the Inbox, in today's shell, draws open.
    await focusThePage(page);
    await page.keyboard.press("Shift+S");
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" }),
      "Shift+S drew the sidebar in the frame"
    ).toHaveCount(0);
    await expect(iconRail(page), "Shift+S took the rail away").toHaveCount(1);
    await iconRail(page).getByRole("link", { exact: true, name: "Dispatch" }).click();
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" }),
      "Shift+S in the frame folded the sidebar of today's pages"
    ).toBeVisible();
    await expect(page.getByTestId("sidebar-rail")).toHaveCount(0);
    await page.goBack();
    if (!page.url().includes(`/issues/${key}`)) await page.goBack();
    await issueRead(page);
    await expectOpeningLanded(page);

    // P includes the rail's room; each inset box and B's row deduct that rail once.
    // The viewport width available to the page, without the scrollbar.
    const viewport = await page.evaluate(() => document.documentElement.clientWidth);
    const column = await boxOf(issuePage(page), "the page");
    expect(column.x, "the rail-inclusive page does not start at P's left edge").toBe(0);
    expect(column.width, "the page does not fill P with the comment drawer shut").toBe(viewport);

    // The sidebar in place of Details: 11.4 takes the panel away ("The Details panel, closed by
    // default… Every field it held has a place above"), and 11.2 puts every property it held in
    // the sidebar, which from 1280 px up "stands beside the body, in a column of its own",
    // always drawn. So at this width the frame opens no drawer over the page, folds nothing
    // away, and the page keeps the column the rail left it. The drawer's own width, its handle
    // and its edge shadow went with the panel.
    await expect(marginShell(page), "a drawer stands over the page").toBeHidden();
    await expect(issueSidebar(page), "the sidebar is not drawn beside the body").toBeVisible();
    await expect(
      sidebarFold(page),
      "the page folds the sidebar's groups away at 1440 px"
    ).toHaveCount(0);
    const sidebar = await boxOf(issueSidebar(page), "the sidebar");
    const body = await boxOf(page.locator("[data-issue-body]").first(), "the page's body");
    expect(sidebar.x, "the sidebar does not stand beside the body").toBeGreaterThan(body.x);
    const bodyColumn = await boxOf(page.getByTestId("issue-column"), "the body column");
    expect(sidebar.x, "the sidebar covers the body's column").toBeGreaterThanOrEqual(
      bodyColumn.x + bodyColumn.width
    );
    await expect(
      page.locator("[data-issue-sidebar-slot]").getByLabel("Resize margin"),
      "the property sidebar has a resize handle"
    ).toHaveCount(0);
    expect(
      (await boxOf(issuePage(page), "the page")).width,
      "the sidebar took a column off the page"
    ).toBe(viewport);
    // Leaving the issue and coming back draws the groups again, with nothing over the page.
    await iconRail(page)
      .getByRole("link", { name: /^Inbox/ })
      .click();
    // The Inbox selects its one entry, so its address may carry `?item=`.
    await expect(page).toHaveURL(/^https?:\/\/[^/]+\/(\?[^/]*)?$/);
    await page.goBack();
    // Where the Inbox pushed its selection as an entry of its own, the issue is one more back.
    if (!page.url().includes(`/issues/${key}`)) await page.goBack();
    await issueRead(page);
    await expect(marginShell(page), "coming back to the issue found a drawer open").toBeHidden();
    await expect(issueSidebar(page), "coming back to the issue found no sidebar").toBeVisible();

    // Contents takes a quarter of measured B, clamped to 280-420 px, against the rail.
    const pane = await boxOf(contentsPane(page), "the Contents pane");
    const bodyFrame = await boxOf(page.locator("[data-body-frame]"), "the body frame B");
    expect(pane.x, "the pane is not against the rail").toBe(rail.width);
    expect(pane.width, "the pane does not fit measured B").toBe(contentsWidthAt(bodyFrame.width));
    // What is left for the body: the window less the rail, the Contents pane, the sidebar's own
    // column - which the design gives it beside the body from 1280 px up (11.2) - and 24 px per
    // side.
    const sidebarColumn = await boxOf(
      page.locator("aside[data-issue-sidebar-slot]"),
      "the sidebar's column"
    );
    expect(sidebarColumn.width, "the sidebar reserves exactly 22rem").toBe(22 * 16);
    const sidebarFit = await page.locator("aside[data-issue-sidebar-slot]").evaluate((element) => {
      const style = getComputedStyle(element);
      return {
        position: style.position,
        shrink: style.flexShrink,
        scroll: style.overflowY,
        maxHeight: style.maxHeight,
      };
    });
    expect(sidebarFit).toMatchObject({ position: "sticky", shrink: "0", scroll: "auto" });
    expect(sidebarFit.maxHeight).not.toBe("none");
    expect(await stageWidth(page), "the stage does not fill the column beside the pane").toBe(
      issueColumnWidth(await issueColumnAllocation(page))
    );
    // It is sticky under the identity's height, and its foot stays at the window's foot even
    // before the row that holds it has reached that band.
    const paneFit = await settledValue("the Contents pane's foot", () =>
      contentsPane(page).evaluate((element) => ({
        bottom: element.getBoundingClientRect().bottom,
        position: getComputedStyle(element).position,
        screen: window.innerHeight,
      }))
    );
    expect(paneFit.position, "the pane is not sticky").toBe("sticky");
    expect(Math.round(paneFit.bottom), "the pane does not end at the window's foot").toBe(
      paneFit.screen
    );
    // A resize changes the share from measured B, not from a presumed sidebar subtraction.
    await page.setViewportSize(viewportAt(1240));
    await expect
      .poll(async () => {
        const body = await boxOf(page.locator("[data-body-frame]"), "B at 1240 px");
        const resized = await boxOf(contentsPane(page), "Contents at 1240 px");
        return resized.width - contentsWidthAt(body.width);
      })
      .toBe(0);
    await page.setViewportSize(viewportAt(1440));
    await gotoIssue(page, presetPath(key, "spec"));
    await expect(contentsPane(page), "a view draws the pane").toHaveCount(0);
    // The sidebar stands beside the body under a view too, so the stage is the window less the
    // rail, the sidebar's column and 24 px per side. No Contents pane under a view.
    const viewAllocation = await issueColumnAllocation(page);
    expect(viewAllocation.sidebar, "the sidebar keeps its 22rem beside a view").toBe(22 * 16);
    expect(viewAllocation.contents, "a view reserves no Contents room").toBe(0);
    expect(await stageWidth(page), "the stage under a view does not fill the column").toBe(
      issueColumnWidth(viewAllocation)
    );

    // The rail follows `md`: drawn at 768 px, not at 767 px, where the compact bar's "Open
    // navigation" is not drawn either: the one at 768 px is the rail's own.
    await page.setViewportSize(viewportAt(768));
    await expect(iconRail(page), "no rail at 768 px").toHaveCount(1);
    await expect(page.getByRole("button", { exact: true, name: "Open navigation" })).toHaveCount(1);
    await page.setViewportSize(viewportAt(767));
    await expect(iconRail(page), "a rail at 767 px").toHaveCount(0);
    // `md` is in `rem`, as the page's room for the rail (`md:pl-14`) is: at a 20 px default font
    // it is 960 px, so there is no rail at 900 px and the page is no wider than the window.
    const cdp = await page.context().newCDPSession(page);
    await cdp.send("Page.setFontSizes", { fontSizes: { standard: 20 } });
    try {
      await page.setViewportSize(viewportAt(900));
      await gotoIssue(page, presetPath(key, "spec"));
      await expect(iconRail(page), "a rail at 900 px under a 20 px default font").toHaveCount(0);
      await assertPageFits(page);
      await page.setViewportSize(viewportAt(1000));
      await expect(iconRail(page), "no rail at 1000 px under a 20 px default font").toHaveCount(1);
    } finally {
      await cdp.send("Page.setFontSizes", { fontSizes: { standard: 16 } });
      await cdp.detach();
    }
    // Below 1280 px the frame lifts the page's scroll padding for the compact bar it does not
    // draw.
    await page.setViewportSize(viewportAt(1279));
    await gotoIssue(page, `/issues/${key}/conversation`);
    expect(
      await page.evaluate(() => getComputedStyle(document.documentElement).scrollPaddingBottom),
      "the frame keeps today's scroll padding at 1279 px"
    ).toBe("0px");

    // At 390 px: no rail; the sidebar's groups after the body, drawn without a press and behind
    // no sheet (11.2); the Outline control opens the Contents sheet 56 px from the top.
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    await expect(iconRail(page), "the phone draws the rail").toHaveCount(0);
    // The header's own "Open navigation" is the frame's; one outside the header is
    // today's compact bar's.
    const openNavigation = { exact: true, name: "Open navigation" };
    await expect(
      page.locator("[data-issue-header]").getByRole("button", openNavigation),
      "the header draws no navigation control at 390 px"
    ).toHaveCount(1);
    await expect
      .poll(
        () =>
          page
            .getByRole("button", openNavigation)
            .evaluateAll(
              (all) => all.filter((one) => one.closest("[data-issue-header]") === null).length
            ),
        { message: "the frame draws today's compact bar at 390 px" }
      )
      .toBe(0);
    await expectOpeningLanded(page);
    // The properties stand in the sidebar after the body, where 11.2 puts them at 760 px and
    // below, so the phone draws no Details dialog over the page and no sheet holds the focus.
    // The key that opened Details opens the groups only where the page folds them, from 761 to
    // 1279 px (11.5), and here they are drawn already.
    await expect(
      page.getByRole("dialog", { exact: true, name: "Details" }),
      "the phone draws Details as a dialog"
    ).toHaveCount(0);
    await expect(issueSidebar(page), "the phone draws no sidebar").toBeVisible();
    await expect(sidebarFold(page), "the phone folds the sidebar's groups away").toHaveCount(0);
    const phoneSidebar = await boxOf(issueSidebar(page), "the sidebar");
    const phoneBody = await boxOf(page.locator("[data-body-frame]"), "the allocated body");
    expect(
      Math.round(phoneSidebar.y),
      "the sidebar does not stand after the body at 390 px"
    ).toBeGreaterThanOrEqual(Math.round(phoneBody.y + phoneBody.height));
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    await expect(
      page.getByTestId("details-shade"),
      "Shift+M drew a shade over the phone's page"
    ).toHaveCount(0);
    await expect(issueSidebar(page), "Shift+M took the groups away at 390 px").toBeVisible();
    await outlineControl(page).click();
    const sheet = page.getByRole("dialog", { exact: true, name: "Contents" });
    await expect(sheet).toBeVisible();
    await expect(outlineSheet(page)).toHaveCount(1);
    expect(Math.round((await boxOf(sheet, "the Outline sheet")).y)).toBe(56);
    await sheet.getByRole("button", { exact: true, name: "Close" }).click();
    await expect(sheet).toBeHidden();
    await outlineControl(page).click();
    await expect(sheet).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(sheet).toBeHidden();

    // At each width, with the sidebar's groups closed and open where they fold, the frame's
    // rail, view row, sidebar and Contents remain whole and never scroll sideways.
    for (const width of WIDTHS) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      for (const open of [false, true]) {
        if (open) await openDetails(page);
        await assertPageFits(page);
        await assertWhole(filterRow(page));
        await assertNoSidewaysScroll(filterRow(page), `the view row at ${width} px`);
        // The shell draws the rail in the render that routes to the new page, from a width query
        // read as it renders, and the view row was drawn above, so one count says whether this
        // width has the rail.
        if ((await iconRail(page).count()) > 0) {
          await assertWhole(iconRail(page));
          await assertNoSidewaysScroll(iconRail(page), `the rail at ${width} px`);
        }
        // The page draws the Contents pane in the render that draws the view row read above,
        // from a width query read as it renders, so one count says whether this width has it.
        if ((await contentsPane(page).count()) > 0) {
          await assertNoSidewaysScroll(contentsPane(page), `the pane at ${width} px`);
        }
        if (open) {
          // What the groups and the slot draw, the slot's own scroll and, above, the page's:
          // not the boxes' `scrollWidth`, which counts the press squares (`assertDrawnInside`).
          await assertDrawnInside(issueSidebar(page), `the property groups at ${width} px`);
          const slot = page.locator("[data-issue-sidebar-slot]");
          await assertDrawnInside(slot, `the sidebar slot at ${width} px`);
          await assertBoxScrollsNot(slot, `the sidebar slot at ${width} px`);
          // At the narrowest width, no box inside the groups scrolls sideways either.
          if (width === 320) await assertGroupsScrollNot(page, width);
          await closeDetails(page);
        }
      }
      // The view row read above draws the Outline control in its own render, from a width query
      // read as it renders, so one count says whether this width has it.
      if ((await outlineControl(page).count()) > 0) {
        await outlineControl(page).click();
        await assertNoSidewaysScroll(outlineSheet(page), `the Outline sheet at ${width} px`);
        await assertNoSidewaysScroll(
          outlineSheet(page).locator(":scope > div").last(),
          `the Outline sheet's scrolling box at ${width} px`
        );
        await page.keyboard.press("Escape");
        await expect(outlineSheet(page)).toHaveCount(0);
      }
    }
  });
});

/** The address `view` has on `key`, at the end of the page's URL. */
function addressOf(key: string, view: Preset): RegExp {
  return new RegExp(`${presetPath(key, view)}$`);
}

/** The view row's height and each control in it, with its box and the words it draws. */
async function rowControls(page: Page): Promise<{
  height: number;
  controls: { height: number; text: string; top: number; width: number }[];
}> {
  const row = await boxOf(filterRow(page), "the view row");
  const controls = await filterRow(page)
    .locator("button, a, input, select")
    .evaluateAll((all) =>
      all
        .filter((control) => control.closest('[role="menu"], [role="dialog"]') === null)
        .map((control) => {
          const box = control.getBoundingClientRect();
          return {
            height: box.height,
            text: (control as HTMLElement).innerText.trim(),
            top: box.top,
            width: box.width,
          };
        })
    );
  return { controls, height: row.height };
}

// c-frame (2): the toggle half of the checkpoint's "the five controls are toggles that draw their
// query's answer @phone", its "the filter row is one line at every width @phone" less the words
// box, and five chords of `e2e/keyboard-issue.e2e.ts`'s "every chord the page bound before the
// redesign brings a target on screen with the focus in it".
test("the controls are toggles with an address each, one line at every width, and the t chords reach them @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedFrame, async (page, { key }) => {
    await gotoIssue(page, `/issues/${key}/conversation`);

    // The toolbar Filters: the controls in `PRESET_ORDER`, Dashboard first, each named by its
    // view's word alone. The four filters are described by their signals, with the seed's counts.
    // Dashboard and Conversation have no count, and Threads has none for this seed (below).
    await expect(presetToolbar(page), "no toolbar named Filters holds the controls").toHaveCount(1);
    await expect(presetToggles(page)).toHaveCount(PRESET_ORDER.length);
    const expectedNames = PRESET_ORDER.map((preset) => PRESET_NAMES[preset]);
    expect(
      await presetToggles(page).evaluateAll((buttons) =>
        buttons.map((button) => button.querySelector("[data-preset-name]")?.textContent ?? "")
      ),
      `the row's controls are not ${expectedNames.join(", ")}`
    ).toEqual(expectedNames);
    for (const preset of PRESET_ORDER) {
      const toggle = presetToggle(page, preset);
      await expect(toggle, `no toggle named ${PRESET_NAMES[preset]}`).toHaveCount(1);
      await expect(toggle).toHaveAttribute(
        "aria-pressed",
        preset === "conversation" ? "true" : "false"
      );
      if (preset === "dashboard" || preset === "conversation") continue;
      // Threads counts the rows of Waiting on me, and no thread of this seed waits on the reader,
      // so it draws no count (dispatch://INFRA-5704/spec#b-r-control).
      if (preset === "threads") {
        await expect(presetCount(page, preset), "Threads draws a count").toHaveCount(0);
        continue;
      }
      await expect(presetCount(page, preset)).toHaveText(String(SEEDED_COUNTS[preset]));
      await expect(
        toggle,
        `${PRESET_NAMES[preset]} is not described by its count`
      ).toHaveAccessibleDescription(new RegExp(`^${SEEDED_COUNTS[preset]}\\b`));
    }
    await expect(presetCount(page, "conversation"), "Conversation drew a count").toHaveCount(0);
    await expect(presetToggle(page, "conversation")).toHaveAccessibleDescription("");

    // A press turns a view on and the others off, a second press turns it off, and each state
    // is its own address.
    for (const view of ["spec", "verification", "plan", "decisions"] as const) {
      await presetToggle(page, view).click();
      await expect(page).toHaveURL(addressOf(key, view));
      for (const other of PRESET_ORDER) {
        await expect(presetToggle(page, other)).toHaveAttribute(
          "aria-pressed",
          other === view ? "true" : "false"
        );
      }
      await presetToggle(page, view).click();
      await expect(page).toHaveURL(addressOf(key, "conversation"));
      await expect(presetToggle(page, "conversation")).toHaveAttribute("aria-pressed", "true");
    }
    for (const view of PRESET_ORDER) {
      await gotoIssue(page, presetPath(key, view));
      await expect(presetToggle(page, view)).toHaveAttribute("aria-pressed", "true");
    }
    // Conversation turns every view off from an address of the issue that is no view's.
    await gotoIssue(page, `/issues/${key}/collaborators`);
    // `/collaborators` opens no drawer: it reads the count and opens the list in the sidebar's
    // Collaborators row, which stands in the page (the design's 11.2, People: "Collaborators: a
    // count, and the list one press away"; 11.3).
    await expect(marginShell(page), "/collaborators opened a drawer over the page").toBeHidden();
    await presetToggle(page, "conversation").click();
    await expect(page).toHaveURL(addressOf(key, "conversation"));

    // One tab stop, moved by the arrows, Home and End.
    expect(
      await presetToggles(page).evaluateAll(
        (buttons) => buttons.filter((button) => (button as HTMLElement).tabIndex === 0).length
      ),
      "the toolbar is not one tab stop"
    ).toBe(1);
    await presetToggle(page, "conversation").focus();
    await page.keyboard.press("ArrowRight");
    await expect(presetToggle(page, "spec")).toBeFocused();
    await page.keyboard.press("End");
    await expect(presetToggle(page, PRESET_ORDER[PRESET_ORDER.length - 1])).toBeFocused();
    await page.keyboard.press("Home");
    await expect(presetToggle(page, PRESET_ORDER[0])).toBeFocused();
    await page.keyboard.press("ArrowLeft");
    await expect(presetToggle(page, PRESET_ORDER[PRESET_ORDER.length - 1])).toBeFocused();

    // Keys opens the list of keys, which names each view's chord; the five of Conversation and
    // the filters are read here.
    await filterRow(page).getByRole("button", { exact: true, name: "Keys" }).click();
    const keys = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keys).toBeVisible();
    for (const view of ["spec", "verification", "plan", "decisions"] as const) {
      await expect(keys).toContainText(`Turn the ${PRESET_NAMES[view]} filter on or off`);
    }
    await expect(keys).toContainText(`${PRESET_NAMES.conversation}: turn every filter off`);
    await page.keyboard.press("Escape");
    await expect(keys).toBeHidden();

    // The chords, each with its pressed control and its address.
    for (const [second, view] of [
      ["s", "spec"],
      ["k", "verification"],
      ["p", "plan"],
      ["d", "decisions"],
      ["c", "conversation"],
    ] as const) {
      await focusThePage(page);
      await page.keyboard.press("t");
      await page.keyboard.press(second);
      await expect(page, `t ${second} did not open ${PRESET_NAMES[view]}`).toHaveURL(
        addressOf(key, view)
      );
      await expect(presetToggle(page, view)).toHaveAttribute("aria-pressed", "true");
    }
    // A chord on the view that is on turns it off: `t s` twice comes back to Conversation.
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page).toHaveURL(addressOf(key, "spec"));
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("s");
    await expect(page, "t s on Spec did not turn it off").toHaveURL(addressOf(key, "conversation"));
    await expect(presetToggle(page, "conversation")).toHaveAttribute("aria-pressed", "true");

    // Below 1280 px the one control, named by the view that is on and its signal, opens a menu
    // of the controls, the one on checked; below 1024 px the Outline control stands beside it.
    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "spec"));
      await expect(
        presetChooser(page),
        `the one control does not name Spec and its count at ${width} px`
      ).toHaveAccessibleName(new RegExp(`^${PRESET_NAMES.spec} ${SEEDED_COUNTS.spec}\\b`));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      await expect(
        presetMenu(page).getByRole("radio"),
        "the menu does not hold every view"
      ).toHaveCount(PRESET_ORDER.length);
      for (const preset of PRESET_ORDER) {
        await expect(presetMenuItem(page, preset)).toBeChecked({ checked: preset === "spec" });
      }
      await page.keyboard.press("Escape");
      await expect(openMenu(page)).toHaveCount(0);
      await expect(presetChooser(page), "Escape left the focus off the one control").toBeFocused();
      // The item of the view that is on keeps it on, and gives the focus back to the control.
      await presetChooser(page).click();
      await presetMenuItem(page, "spec").click();
      await expect(openMenu(page)).toHaveCount(0);
      await expect(page, "the checked item turned Spec off").toHaveURL(addressOf(key, "spec"));
      await expect(presetChooser(page), "a chosen item left the focus nowhere").toBeFocused();
      // Conversation, chosen from an address of the issue that is no view's, goes to the issue's.
      await gotoIssue(page, `/issues/${key}/collaborators`);
      await expect(marginShell(page), "/collaborators opened a drawer over the page").toBeHidden();
      await presetChooser(page).click();
      await presetMenuItem(page, "conversation").click();
      await expect(page).toHaveURL(addressOf(key, "conversation"));
    }
    // A press on Outline while the menu is open closes the menu first, as a press outside every
    // shared panel does, and Escape in the sheet then closes the sheet alone. The menu, opened
    // again, closes on the next Escape.
    await gotoIssue(page, `/issues/${key}/conversation`);
    await presetChooser(page).click();
    await expect(openMenu(page)).toHaveCount(1);
    await outlineControl(page).click();
    await expect(outlineSheet(page)).toHaveCount(1);
    await expect(openMenu(page), "opening the sheet left the menu open under it").toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(outlineSheet(page), "Escape in the sheet did not close it").toHaveCount(0);
    await expect(openMenu(page), "Escape in the sheet opened the menu again").toHaveCount(0);
    await presetChooser(page).click();
    await expect(openMenu(page)).toHaveCount(1);
    await page.keyboard.press("Escape");
    await expect(openMenu(page)).toHaveCount(0);
    for (const width of [1023, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      await expect(outlineControl(page), `no Outline control at ${width} px`).toHaveCount(1);
    }

    // At each of R10's widths, 390 px first, the row is one line, at most 35 px tall from
    // 1280 px and 51 px below, no control in it under 24 px, and each control's words inside
    // its name.
    for (const width of PHONE_FIRST) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      await assertPageFits(page);
      const limit = width >= 1280 ? 35 : 51;
      await expect
        .poll(async () => (await rowControls(page)).height, {
          message: `the view row is over ${limit} px tall at ${width} px`,
        })
        .toBeLessThanOrEqual(limit);
      const { controls } = await rowControls(page);
      const [first] = controls;
      for (const control of controls) {
        expect(
          first !== undefined &&
            control.top < first.top + first.height &&
            control.top + control.height > first.top,
          `"${control.text}" is not on the row's one line at ${width} px`
        ).toBe(true);
      }
      for (const control of controls) {
        expect(
          control.height,
          `"${control.text}" is under 24 px tall at ${width} px`
        ).toBeGreaterThanOrEqual(24);
        expect(
          control.width,
          `"${control.text}" is under 24 px wide at ${width} px`
        ).toBeGreaterThanOrEqual(24);
      }
      // A control's words are the text it shows less what it hides from assistive technology,
      // such as a glyph that names nothing (WCAG 2.5.3 reads words).
      const named = filterRow(page).locator("button:visible");
      // The poll above waited for the row to draw at this width and its controls were measured
      // since, with no press between, so one count lists the buttons it shows.
      for (let at = 0; at < (await named.count()); at += 1) {
        // The count above found this control drawn, and its words are the ones its render wrote,
        // so one read says whether it shows any words.
        const words = await named.nth(at).evaluate((control: HTMLElement) => {
          let text = control.innerText;
          for (const hidden of control.querySelectorAll<HTMLElement>('[aria-hidden="true"]')) {
            text = text.replace(hidden.innerText, " ");
          }
          return text.replace(/\s+/g, " ").trim();
        });
        if (words === "") continue;
        await expect(
          named.nth(at),
          `"${words}" is not inside its control's name`
        ).toHaveAccessibleName(new RegExp(words.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")));
      }
    }

    // At 390 px a scrolled page keeps the row at the top; at 1440 px it scrolls away.
    for (const [width, stays] of [
      [390, true],
      [1440, false],
    ] as const) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      const row = await boxOf(filterRow(page), "the view row");
      if (stays) expect(Math.round(row.y), "the row left the top at 390 px").toBe(0);
      else expect(row.y, "the row stayed at the top at 1440 px").toBeLessThan(0);
    }
  });
});

// "760 px and below" starts at 760 px itself, where `HEADER_SCROLLS_QUERY` (`(max-width:
// 760px)`) matches, the header scrolls away and the view row is the band that stays (decision
// 72 of the parts). Tailwind builds `@max-[761px]/frame:` as `@container frame (width < 761px)`.
// An upper bound of 760 px instead leaves no sticky view row at exactly 760 px and stops
// the one control from filling its row.
test("at 760 px the header scrolls away and the view row stays at the top of a scrolled page", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await page.setViewportSize(viewportAt(760));
    await gotoIssue(page, `/issues/${key}/conversation`);
    const frame = await boxOf(page.locator("[data-page-frame]"), "the page frame");
    expect(frame.width, "the frame does not measure 760 px").toBe(760);
    // The band whose height `useIdentityBlock` publishes at this width is the row's nearest
    // sticky box (`identity-block.ts`'s `stickyAncestor`), and with none it publishes 0. The
    // hook is mounted by the identity block, which no slot of this part draws, so the row reads
    // that band itself.
    const band = await filterRow(page).evaluate((row) => {
      for (let at: Element | null = row; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.position === "sticky") {
          return { height: at.getBoundingClientRect().height, top: style.top };
        }
      }
      return null;
    });
    expect(band, "the view row has no sticky box at 760 px").not.toBeNull();
    expect(band?.top, "the view row's sticky box is not at the top of the screen").toBe("0px");
    expect(band?.height ?? 0, "the band that stays is 0 px tall at 760 px").toBeGreaterThan(0);
    // The one control fills the row beside Outline at 760 px, as it does below.
    expect(
      await presetRow(page).evaluate((control) => getComputedStyle(control).flexGrow),
      "the one control does not fill the row at 760 px"
    ).toBe("1");

    await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
    await expect
      .poll(() => page.evaluate(() => window.scrollY), {
        message: "the page did not scroll at 760 px",
      })
      .toBeGreaterThan(0);
    const row = await boxOf(filterRow(page), "the view row");
    expect(Math.round(row.y), "the row left the top at 760 px").toBe(0);
  });
});

/** The document's `scroll-padding-top`, and against it the summed height of the bands above the
 *  rows that stay at the top of the screen: the header's identity block and the view row's box,
 *  each counted only while it is `position: sticky`. */
async function topPadding(page: Page): Promise<{ padding: string; stays: number }> {
  return page.evaluate(() => {
    const bands = new Set<Element>();
    const block = document.querySelector("[data-identity-block]");
    if (block !== null) bands.add(block);
    for (let at = document.querySelector("[data-filter-row]"); at !== null; at = at.parentElement) {
      if (getComputedStyle(at).position === "sticky") {
        bands.add(at);
        break;
      }
    }
    let stays = 0;
    for (const band of bands) {
      if (getComputedStyle(band).position === "sticky") {
        stays += Math.round(band.getBoundingClientRect().height);
      }
    }
    return { padding: getComputedStyle(document.documentElement).scrollPaddingTop, stays };
  });
}

// What a scroll brings into view stands below everything that stays at the top of the screen
// (decision 113 of the parts): the page scrolls the document, whose
// `scroll-padding-top` is the height of the bands above the rows that are sticky at that width,
// the view row at 390 px and the header's identity block, where a part draws it, at 1440 px. A
// later part's focused row lands by `scrollIntoView`, which reads that padding. With no padding
// set the row fails at 390 px on "scroll-padding-top is not the height of what stays at 390 px".
test("the page's scroll padding at the top is the height of what stays above the rows, at 390 and 1440 px", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      if (width === 390) {
        expect(
          (await topPadding(page)).stays,
          "nothing above the rows stays at the top at 390 px"
        ).toBeGreaterThan(0);
      }
      await expect
        .poll(
          async () => {
            const { padding, stays } = await topPadding(page);
            return padding === `${stays}px` ? "equal" : `${padding} against ${stays}px`;
          },
          { message: `scroll-padding-top is not the height of what stays at ${width} px` }
        )
        .toBe("equal");
    }
  });
});

/** `window.scrollY` two frames from now, so a scroll that a focus started is read. */
async function scrollYInTwoFrames(page: Page): Promise<number> {
  return page.evaluate(() => {
    const { promise, resolve } = Promise.withResolvers<number>();
    requestAnimationFrame(() => requestAnimationFrame(() => resolve(window.scrollY)));
    return promise;
  });
}

// A pointer press on the view chooser's control while its menu is open closes the menu with the
// focus back on the control, as the old chooser did. The menu holds the focus on its checked
// choice, and the press closes it, so a close that does not give the focus back leaves it on the
// body. It runs in Firefox and WebKit by the view chooser's clause of each of those projects
// (e2e/README.md, "The Playwright configuration").
// SLOW(>=2s): a seeded frame, then the menu opened and pressed closed at two widths.
test("below 1280 px a second press on the view chooser's control closes its menu with the focus on the control @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "spec"));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      await expect(
        presetMenuItem(page, "spec"),
        `at ${width} px the menu did not take the focus on the view that is on`
      ).toBeFocused();
      await presetChooser(page).click();
      await expect(
        openMenu(page),
        `at ${width} px the second press left the menu open`
      ).toHaveCount(0);
      await expect(
        presetChooser(page),
        `at ${width} px the second press on the control left the focus off it`
      ).toBeFocused();
    }
  });
});

// Below 1024 px a press on Outline while the view chooser's menu is open closes the menu, whose
// choice held the focus, and opens the outline sheet. Safari focuses no button a pointer presses,
// so the focus was on the body as the sheet opened, and the sheet's Escape left it there. The row
// presses Outline as Safari does, its mousedown taking no focus, in each engine, and runs in WebKit
// by the view chooser's clause of that project (e2e/README.md, "The Playwright configuration").
// SLOW(>=2s): a seeded frame, then the menu and the sheet opened and closed at two widths.
test("below 1024 px Outline pressed while the view chooser's menu is open opens the sheet, and Escape gives the focus back to Outline @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1023, 390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, presetPath(key, "conversation"));
      await presetChooser(page).click();
      await expect(openMenu(page)).toHaveCount(1);
      const outline = outlineControl(page);
      await outline.evaluate((button) =>
        button.addEventListener("mousedown", (event) => event.preventDefault())
      );
      await outline.click();
      const sheet = outlineSheet(page);
      await expect(sheet).toBeVisible();
      await expect(
        openMenu(page),
        `at ${width} px the press on Outline left the view chooser's menu open`
      ).toHaveCount(0);

      await page.keyboard.press("Escape");
      await expect(sheet).toHaveCount(0);
      await expect(
        outline,
        `at ${width} px the sheet's Escape left the focus off Outline`
      ).toBeFocused();
    }
  });
});

// Space on the view that is on, in the open view chooser's menu, closes the menu with the focus on
// the control and changes nothing, as Enter does there and as Space did on the old chooser's
// `menuitemradio` buttons. The choices are radios now, and a radio that is already checked takes
// Space as no change, for which Firefox sends the press's click and Chromium and WebKit send none.
// The menu's own Space handler overrides that: it prevents the key's default and presses the
// choice in every engine (`DisplayMenu.tsx`). The row runs in Firefox and WebKit, by the view
// chooser's clause of each of those projects (e2e/README.md, "The Playwright configuration"),
// because the engines differ in that click: Firefox sends one, which the handler must stop, and
// WebKit sends none, so there the handler's own press must close the menu.
test("below 1280 px Space on the view that is on closes the view chooser's menu with the focus on the control and changes nothing, as Enter does @firefox @webkit", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [1279, 390]) {
      await page.setViewportSize(viewportAt(width));
      for (const close of ["Enter", " "] as const) {
        const name = close === " " ? "Space" : close;
        await gotoIssue(page, presetPath(key, "spec"));
        await presetChooser(page).focus();
        await page.keyboard.press("Enter");
        await expect(openMenu(page)).toHaveCount(1);
        await expect(presetMenuItem(page, "spec")).toBeFocused();
        await page.keyboard.press(close);
        await expect(
          openMenu(page),
          `at ${width} px ${name} on the view that is on left the menu open`
        ).toHaveCount(0);
        await expect(
          presetChooser(page),
          `at ${width} px ${name} on the view that is on left the focus off the control`
        ).toBeFocused();
        await expect(page).toHaveURL(addressOf(key, "spec"));
      }
    }
  });
});

// A focus that enters the view row while it stays at the top of the screen leaves a scrolled page
// where it is (decision 113 of the parts, review 5930786767): each control in the row
// takes a top scroll margin of minus the row's height. The row stands in the band the page's
// `scroll-padding-top` keeps clear, so without that margin the browser scrolls the page up to
// bring a focused control below the band, and the row does not move: this row then fails on
// "Escape in the view menu moved the page".
test("at 390 px a focus that enters the view row leaves a scrolled page where it is: Escape in the view menu, Tab and the Outline sheet's Close", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${key}/conversation`);
    // The sidebar stands after the body at 390 px (the design's 11.2) and what the foot of the
    // page draws is read as the scroll reaches it, so the page is brought to its foot and read
    // there until two readings a poll apart agree: a page that shrinks under a scroll already at
    // its foot moves that scroll with it, which no press of this row did. The scroll this row
    // holds is the one that settled reading's.
    const [, settled] = await settledValue("the page at its foot at 390 px", async () => {
      await page.evaluate(() => window.scrollTo(0, document.documentElement.scrollHeight));
      return page.evaluate(() => [
        document.documentElement.scrollHeight,
        Math.round(window.scrollY),
      ]);
    });
    expect(settled, "the page did not scroll at 390 px").toBeGreaterThan(0);
    const from = await scrollYInTwoFrames(page);
    // What makes a focus there scroll the page: the one control stands in the band the padding
    // keeps clear.
    const padding = await page.evaluate(
      () => getComputedStyle(document.documentElement).scrollPaddingTop
    );
    const chooser = await boxOf(presetChooser(page), "the one control");
    expect(
      chooser.y,
      `the one control does not stand in the ${padding} the scroll padding keeps clear`
    ).toBeLessThan(Number.parseFloat(padding));
    // The reader is where they were, or at the page's foot where the page has lost height under
    // them since: the sidebar stands after the body at 390 px (the design's 11.2) and a read of
    // its own that lands moves the page's foot, and the scroll with it, which is no act of the
    // press this row makes. What the row holds is that the press moved nothing.
    const stays = async (what: string) => {
      const now = await scrollYInTwoFrames(page);
      const foot = await page.evaluate(() =>
        Math.max(0, document.documentElement.scrollHeight - window.innerHeight)
      );
      expect(now, `${what} moved the page, whose foot is at ${foot}`).toBe(Math.min(from, foot));
    };
    // The control is pressed where it is drawn, as a reader's pointer presses it: a locator's
    // click first scrolls its target into view, a scroll of the test's and not of the page's.
    const pressChooser = () =>
      page.mouse.click(chooser.x + chooser.width / 2, chooser.y + chooser.height / 2);

    await pressChooser();
    await expect(presetMenuItem(page, "conversation")).toBeFocused();
    await stays("opening the view menu");
    await page.keyboard.press("Escape");
    await expect(openMenu(page)).toHaveCount(0);
    await expect(presetChooser(page), "Escape left the focus off the one control").toBeFocused();
    await stays("Escape in the view menu");

    await page.keyboard.press("Tab");
    await expect(outlineControl(page), "Tab did not move on to Outline").toBeFocused();
    await stays("Tab into Outline");
    await page.keyboard.press("Shift+Tab");
    await expect(presetChooser(page), "Shift+Tab did not move back").toBeFocused();
    await stays("Shift+Tab into the one control");

    await page.keyboard.press("Tab");
    await page.keyboard.press("Enter");
    await expect(outlineSheet(page)).toHaveCount(1);
    await outlineSheet(page).getByRole("button", { exact: true, name: "Close" }).click();
    await expect(outlineSheet(page)).toHaveCount(0);
    await expect(outlineControl(page), "the sheet left the focus off Outline").toBeFocused();
    await stays("closing the Outline sheet");

    // Each control the row holds takes the margin. The menu's choices are not controls of
    // the row: they are radios of the shared panel (`DisplayMenu`), which draws them in the body,
    // outside the row, so the row's margin, a rule on what the row holds, does not reach them, and
    // the panel is fixed over the page. So the page itself is read for them: each of the seven
    // takes the focus in turn, by a focus rather than a click, which would first scroll it into
    // view, and the page stays where it is at each (`stays`).
    await pressChooser();
    await expect(openMenu(page)).toHaveCount(1);
    const margins = await filterRow(page).evaluate((row) =>
      [...row.querySelectorAll("button, a[href], input, select, [tabindex]")].map(
        (control) => getComputedStyle(control).scrollMarginTop
      )
    );
    expect(margins.length, "the view row holds no control").toBeGreaterThan(0);
    expect(
      new Set(margins),
      "a control of the view row takes no top scroll margin of minus the padding"
    ).toEqual(new Set([`-${padding}`]));
    await stays("opening the view menu again");
    await expect(
      presetMenu(page).getByRole("radio"),
      "the view menu does not hold every view"
    ).toHaveCount(PRESET_ORDER.length);
    for (const preset of PRESET_ORDER) {
      await presetMenuItem(page, preset).focus();
      await expect(presetMenuItem(page, preset)).toBeFocused();
      await stays(`a focus on ${PRESET_NAMES[preset]} in the view menu`);
    }
  });
});

/** How many rows the cost row draws beside the view row: as many as a long outline holds. */
const MANY_ROWS = 5000;

/** The most elements whose style one added row may recalculate: the row and its neighbours. */
const RECALCULATED_FOR_ONE_ROW = 100;

// A change the new page makes recalculates the style of what it changed, not of the whole page:
// adding one row to a page of `MANY_ROWS` rows recalculates the style of that row alone. The
// view row's scroll margin once read `html:has([data-issue-page]) [data-filter-row] *`. A
// selector whose subject is universal under an `html:has()` ancestor made each element added
// with an attribute recalculate every element, so the issue page's rows drew four times
// slower. The reading is Chrome's own count of the elements a style recalculation visits
// (`UpdateLayoutTree`'s `elementCount`), not a time. On a reduced page of 5000 rows in Chrome 158,
// one added row recalculated 10012 elements with that rule, and 3 (1440 px) or 5 (390 px)
// without it. So with it this row fails on "adding one row recalculated the style of".
test("adding one row to a page of many rows recalculates the style of that row alone, not of the whole page", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    for (const width of [390, 1440]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${key}/conversation`);
      const elements = await issuePage(page).evaluate((root, many) => {
        const list = document.createElement("ol");
        list.id = "e2e-many-rows";
        for (let at = 0; at < many; at += 1) {
          const row = document.createElement("li");
          row.textContent = `row ${at}`;
          list.append(row);
        }
        root.append(list);
        getComputedStyle(list.lastElementChild ?? list).color;
        return document.getElementsByTagName("*").length;
      }, MANY_ROWS);
      // The page settles before the trace: the sidebar's own reads land after the page draws
      // (the design's 11.2), and a recalculation one of them sets off in the traced frame is no
      // cost of the added row. The reading is the page's elements and its height together,
      // either of which a read that lands moves.
      await settledValue(`the page at ${width} px`, () =>
        page.evaluate(() => [
          document.getElementsByTagName("*").length,
          document.documentElement.scrollHeight,
        ])
      );
      await browser.startTracing(page, { categories: ["devtools.timeline"] });
      await page.evaluate(() => {
        const row = document.createElement("li");
        row.setAttribute("data-added", "");
        document.getElementById("e2e-many-rows")?.append(row);
        getComputedStyle(row).color;
      });
      const trace = JSON.parse((await browser.stopTracing()).toString()) as {
        traceEvents: { args?: { elementCount?: number }; name: string }[];
      };
      const recalculations = trace.traceEvents.filter((event) => event.name === "UpdateLayoutTree");
      expect(recalculations.length, "the trace read no style recalculation").toBeGreaterThan(0);
      const recalculated = recalculations.reduce(
        (sum, event) => sum + (event.args?.elementCount ?? 0),
        0
      );
      expect(
        recalculated,
        `adding one row recalculated the style of ${recalculated} elements of the page's ${elements} at ${width} px`
      ).toBeLessThan(RECALCULATED_FOR_ONE_ROW);
    }
  });
});

// From an address that names a node (`#b-`), a pointer press on Spec, then on Decisions, then on
// Verification's count moves to each view's address, one history entry each, and leaves the
// focus where it was (decision 93 of the parts). There, a press whose mousedown took the
// focus out of the outline closed the body of the outline's row, the page grew shorter under the
// pointer, and the press ended elsewhere and did nothing. The outline is a later part's; here a
// control outside the outline and every view, the icon rail's project link, holds the focus in
// the row's place: the page's `main` holds the stage, so a view drawn there takes a focus left
// on `main` as nobody's. A count is its button's `<label>`, whose own activation focuses the
// button at the click: with it, this row fails on "a press on Verification's count took the
// focus".
// SLOW(>=2s): a seeded frame, a load waited on until the outline puts the focus on the
// address's row, then three presses each waited on until the view's address moves.
test("from an address that names a node, a press on Spec, on Decisions and on Verification's count moves to each view's address, one history entry each, and leaves the focus where it was", async ({
  browser,
}) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    await gotoIssue(page, `/issues/${key}#b-r1`);
    await expect(page).toHaveURL(new RegExp(`/issues/${key}#b-r1$`));
    // With the outline the page opens with the focus on the row the address names, and takes it
    // back from what holds the outline until the reader acts, so the opening is
    // waited out and the reader acts first - a Shift, which no key of the page binds - or the
    // page would take the focus from the project link below.
    await expectOpeningLanded(page);
    await page.keyboard.press("Shift");
    const holder = iconRail(page).getByRole("link", { exact: true, name: key.split("-")[0] });
    await holder.focus();
    await expect(holder, "the icon rail's project link took no focus").toBeFocused();
    const entries = () => page.evaluate(() => window.history.length);
    const before = await entries();
    await presetToggle(page, "spec").click();
    await expect(page, "a press on Spec did not move to Spec's address").toHaveURL(
      addressOf(key, "spec")
    );
    expect(await entries(), "a press on Spec added no history entry").toBe(before + 1);
    await expect(holder, "a press on Spec took the focus").toBeFocused();
    await presetToggle(page, "decisions").click();
    await expect(page, "a press on Decisions did not move to Decisions' address").toHaveURL(
      addressOf(key, "decisions")
    );
    expect(await entries(), "a press on Decisions added no history entry").toBe(before + 2);
    await expect(holder, "a press on Decisions took the focus").toBeFocused();
    await presetCount(page, "verification").click();
    await expect(page, "a press on Verification's count did not move to its address").toHaveURL(
      addressOf(key, "verification")
    );
    expect(await entries(), "a press on Verification's count added no history entry").toBe(
      before + 3
    );
    await expect(holder, "a press on Verification's count took the focus").toBeFocused();
  });
});

// The row "at 390 px a press on Details' text keeps the focus in the sheet, and Shift+M then
// closes it" is gone with what it read: the design's 11.4 takes the Details panel away ("The
// Details panel, closed by default… Every field it held has a place above"), and 11.2 draws
// every field it held in the sidebar, which at 760 px and below "stands after the body", in the
// page and in no sheet. So there is no modal to keep a press's focus, and Shift+M closes
// nothing there (11.5: the key opens the groups only from 761 to 1279 px, where the page folds
// them). What the sidebar draws at 390 px is read by the frame row above.

/** An issue whose spec links another issue, so today's page draws a reference to hover. */
async function seedTodaysPage(): Promise<{ key: string }> {
  await createProject({ key: "OFF", name: "Today" });
  const target = await createIssue({ project: "OFF", title: "The issue the spec links" });
  const issue = await createIssue({
    project: "OFF",
    spec: `See [the other issue](dispatch://${target.key}) for context.\n`,
    title: "A reader with the preference off",
  });
  return { key: issue.key };
}

// c-frame (3): with the preference off, today's shell on the issue page.
test("a reader with the preference off keeps today's shell on the issue page", async ({
  browser,
}) => {
  const { key } = await seedTodaysPage();
  const alice = await asUser(browser, "alice");
  try {
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/issues/${key}/spec`);
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "today's issue page draws the rail").toHaveCount(0);
    await expect(
      page.getByRole("complementary", { exact: true, name: "Navigation" }),
      "today's issue page lost its sidebar"
    ).toBeVisible();
    await expect(marginShell(page), "today's issue page lost its margin column").toBeVisible();
    await expect(marginShell(page).getByRole("tab", { name: "Comments" })).toBeVisible();
    await expect(marginResizeHandle(page)).toHaveCount(1);
    // `Shift+M` folds the margin to its rail, and back.
    // no opening focus: today's issue page, which the preference off keeps, has no outline and
    // places no focus of its own.
    await focusThePage(page);
    await page.keyboard.press("Shift+M");
    await expect(page.getByTestId("margin-rail"), "Shift+M did not fold the margin").toBeVisible();
    await page.keyboard.press("Shift+M");
    await expect(page.getByTestId("margin-rail")).toHaveCount(0);
    // A resting pointer on a reference opens its card.
    const reference = page.locator("[data-dispatch-href]").first();
    await expect(reference).toBeVisible();
    await reference.hover();
    await expect(page.getByRole("tooltip"), "a hover opened no card on today's page").toBeVisible();

    // While the issue page's chunk loads, today's skeleton names its nine tabs.
    const held = Promise.withResolvers<void>();
    await page.route("**/assets/IssuePage-*.js", async (route) => {
      await held.promise;
      await route.continue();
    });
    const arrival = page.goto(`/issues/${key}`).catch(() => undefined);
    const tabs = page.locator('[aria-busy="true"] [role="tablist"]');
    await expect(tabs).toBeVisible();
    expect(
      (await tabs.innerText())
        .split("\n")
        .map((word) => word.trim())
        .filter((word) => word !== ""),
      "today's skeleton does not name its nine tabs"
    ).toEqual([...ISSUE_TAB_LABELS]);
    held.resolve();
    await arrival;
  } finally {
    await alice.close();
  }
});

/**
 * The new page fills a slot in the shell's margin and draws its own frame (R12, R14), and the
 * margin is mounted once for every route. These three rows say the frame
 * changed no other page for a reader who turned the new page on: each draws its margin as it did,
 * no rail, and no Details. Details carries `data-details` (`margin-slot.tsx`'s
 * `DETAILS_ATTRIBUTE`) open or closed, wherever the shell hands the margin a drawer.
 */
const ISSUE_PANEL = "[data-details]";

test("a project document page draws its margin, and none of the issue page's panel", async ({
  browser,
}) => {
  await createProject({ key: "DOC", name: "Documents" });
  const document = await createProjectDocument("DOC", {
    content: "# The handbook\n\nIts margin is the margin every document page has.\n",
    name: "handbook.md",
  });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto(`/projects/DOC/documents/${document.artifact.slug}`);
    await expect(page.getByRole("heading", { level: 1, name: "The handbook" })).toBeVisible();
    await expect(iconRail(page), "a project document page draws the rail").toHaveCount(0);
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(1);
    await expect(page.getByTestId("margin-sheet")).toBeVisible();
    await expect(page.getByRole("tab", { name: "Comments" })).toBeVisible();
    await expect(page.getByLabel("Resize margin")).toHaveCount(1);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("the Inbox keeps its margin-less layout", async ({ browser }) => {
  await createProject({ key: "INB", name: "Inbox" });
  await createIssue({ project: "INB", spec: SPEC, title: "An issue to list" });
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/");
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "the Inbox draws the rail").toHaveCount(0);
    // A route with no margin spends no width on one, which is what it did before the slot.
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(0);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

test("an Agents page keeps its margin-less layout", async ({ browser }) => {
  const alice = await asUser(browser, "alice");
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    await page.goto("/agents");
    await expect(page.getByTestId("main-content")).toBeVisible();
    await expect(iconRail(page), "the Agents page draws the rail").toHaveCount(0);
    await expect(page.getByTestId("desktop-margin-shell")).toHaveCount(0);
    await expect(page.locator(ISSUE_PANEL)).toHaveCount(0);
  } finally {
    await alice.close();
  }
});

// c-frame (7): the checkpoint's "the issue page's skeleton fits a phone and names its presets
// @phone" (`e2e/phone.e2e.ts`), with the new page on: the frame's skeleton names nothing.
test("the issue page's skeleton fits a phone and names no tab @phone", async ({ browser }) => {
  await phase(browser, seedFrame, async (page, { key }) => {
    // At each of R10's widths, 390 px first. The new page's own chunk is held until the
    // skeleton has been read: it is the only thing between the address and the page, so holding
    // it is what makes the skeleton readable at all. The navigation is not awaited while it is
    // held, and is let go once the width is read.
    for (const width of PHONE_FIRST) {
      await page.setViewportSize(viewportAt(width));
      const held = Promise.withResolvers<void>();
      const hold = async (route: Route) => {
        await held.promise;
        await route.continue();
      };
      await page.route("**/assets/IssuePage-*.js", hold);
      const arrival = page.goto(`/issues/${key}`).catch(() => undefined);
      // The page's skeleton, in `<main>`: the app's own loading state outside it, which names
      // Dispatch while the session is read, is no skeleton of the page's.
      const skeleton = page.getByTestId("main-content").locator('[aria-busy="true"]');
      // The words first: today's skeleton names its tabs and draws no toolbar, so a frame that
      // drew it fails here, on the assertion this row is for.
      await expect(skeleton).toBeVisible();
      expect(
        (await skeleton.innerText()).trim(),
        `the frame's skeleton names a tab at ${width} px`
      ).toBe("");
      await expect(skeleton.locator('[role="toolbar"] > *')).toHaveCount(5);
      const layout = await page.evaluate(() => ({
        client: document.documentElement.clientWidth,
        scroll: document.documentElement.scrollWidth,
      }));
      expect(
        layout.scroll,
        `the skeleton made the page ${layout.scroll}px wide in a ${layout.client}px viewport`
      ).toBeLessThanOrEqual(layout.client);
      held.resolve();
      await arrival;
      await page.unroute("**/assets/IssuePage-*.js", hold);
    }
  });
});

const APPROVAL_SEARCH_WORDS = "supportingapproval";
const APPROVAL_SUMMARY = "Supportingapproval needs review.";

async function seedSupportingApproval() {
  const seeded = await seedTallSpec();
  const supporting = await createIssueArtifact(
    seeded.key,
    {
      content: "The supporting document needs a review of its own.\n",
      name: "supporting-design.md",
    },
    searchSession
  );
  const requested = withOpenedAsk(
    await requestApproval(supporting.artifact.id, { summary: APPROVAL_SUMMARY }, searchSession)
  );
  const artifact = await getArtifact(supporting.artifact.id);
  expect(
    artifact,
    "the approval's document is not a secondary document of the issue"
  ).toMatchObject({
    id: supporting.artifact.id,
    issue_key: seeded.key,
    kind: "doc",
    primary: false,
  });
  expect(artifact.id, "the approval's document is the primary spec").not.toBe(
    seeded.specArtifactId
  );
  expect((await getAsk(requested.ask.id)).ask).toMatchObject({
    anchor: null,
    approval: { artifact_id: artifact.id },
    id: requested.ask.id,
    kind: "approval",
    state: "open",
  });
  await searchable(APPROVAL_SEARCH_WORDS, "ask", requested.ask.id);
  return { ...seeded, approvalId: requested.ask.id, supportingSlug: artifact.slug };
}

// @webkit: exercises "Delayed margin disclosures" in README.md's Playwright configuration;
// this fallback's empty phone Details reproduced in both Chromium and WebKit.
// SLOW(>=2s): seeds a secondary-document approval, waits for indexing, and follows its Search fallback.
test("an approval's real Search fallback at 390 px leaves Details shut without a document card and preserves focus and scroll @webkit", async ({
  browser,
}) => {
  await phase(browser, seedSupportingApproval, async (page, seeded) => {
    const { approvalId, key, requirements, supportingSlug } = seeded;
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, presetPath(key, "spec"));
    await expect(issuePage(page).locator("[data-spec-statement]")).toHaveCount(requirements.length);
    await focusThePage(page);
    await page.keyboard.press("t");
    await page.keyboard.press("c");
    await expect(page).toHaveURL(presetPath(key, "conversation"));
    await expectOpeningLanded(page);
    await expect(issuePage(page).locator(`[data-node-id$="${approvalId}"]`)).toHaveCount(0);
    const main = page.getByRole("main");
    await main.evaluate((element) => element.focus({ preventScroll: true }));
    await page
      .locator(":root")
      .evaluate((element) => element.scrollTo({ behavior: "instant", top: 400 }));
    await nextFrames(page);
    await expect(main).toBeFocused();
    expect(await page.locator(":root").evaluate((element) => element.scrollTop)).toBeGreaterThan(0);

    const askRead = `/api/v1/asks/${approvalId}`;
    const release = Promise.withResolvers<void>();
    let held = 0;
    const hold = async (route: Route) => {
      if (route.request().method() === "GET") {
        held += 1;
        await release.promise;
      }
      await route.continue();
    };
    await page.route((url) => url.pathname === askRead, hold);
    const traffic = watchApiRequests(page);
    try {
      await page.keyboard.press(`${await modKey(page)}+k`);
      const searchDialog = page.getByRole("dialog", { exact: true, name: "Search" });
      const search = searchDialog.getByRole("combobox", { exact: true, name: "Search" });
      await expect(search).toBeFocused();
      const answered = page.waitForResponse((response) => {
        const url = new URL(response.url());
        return searchPath(url) && url.searchParams.get("q") === APPROVAL_SEARCH_WORDS;
      });
      await search.fill(APPROVAL_SEARCH_WORDS);
      const response = await answered;
      expect(response.ok(), "Search refused the approval read").toBe(true);
      const { results } = (await response.json()) as {
        results: { href: string; id: string; kind: string }[];
      };
      const hits = results.filter((result) => result.kind === "ask" && result.id === approvalId);
      expect(hits, "Search returned no single approval result").toHaveLength(1);
      const href = hits[0]?.href ?? "";
      expect(href, "the server's approval result has no address").not.toBe("");
      const optionId = `search-option-ask-${approvalId}`;
      const option = searchDialog.locator(`#${optionId}`);
      await expect(option).toHaveCount(1);
      await expect(option).toBeVisible();
      await expect(option).toContainText(APPROVAL_SUMMARY);
      const optionIds = await searchDialog
        .getByRole("option")
        .evaluateAll((options) => options.map((element) => element.id));
      const target = optionIds.indexOf(optionId);
      // Read Search's current highlight to navigate from its selection; each Arrow step asserts its result.
      const start = optionIds.indexOf((await search.getAttribute("aria-activedescendant")) ?? "");
      expect(target, "the approval is not among the drawn Search options").toBeGreaterThan(-1);
      expect(start, "Search highlights no drawn option").toBeGreaterThan(-1);
      const step = target < start ? -1 : 1;
      for (let row = start; row !== target; row += step) {
        await search.press(step < 0 ? "ArrowUp" : "ArrowDown");
        await expect(search).toHaveAttribute("aria-activedescendant", optionIds[row + step] ?? "");
      }
      await expect(search).toHaveAttribute("aria-activedescendant", optionId);
      await search.press("Enter");
      await expect(searchDialog).toHaveCount(0);
      await expect
        .poll(() => held, "the real approval read never reached its hold")
        .toBeGreaterThan(0);
      await expect(page, "Search changed the server's result address").toHaveURL(href);
      await expect(main, "Search did not return focus to its connected opener").toBeFocused();
      const approvalAnswered = page.waitForResponse(
        (answer) =>
          new URL(answer.url()).pathname === askRead && answer.request().method() === "GET"
      );
      release.resolve();
      expect((await approvalAnswered).ok(), "the held approval read failed").toBe(true);
      await expect(page, "the real fallback did not address the secondary document").toHaveURL(
        `/issues/${key}/artifacts/${supportingSlug}?mark=${approvalId}`
      );
      await expectLoadSettled(traffic);
      await nextFrames(page);
      const details = page.getByRole("dialog", { exact: true, name: "Details" });
      await expect(
        details,
        "the fallback opened empty Details without its document card"
      ).toHaveCount(0);
      await expect(marginShell(page)).toBeHidden();
      await expect(
        page.locator(".ProseMirror"),
        "the absent document unexpectedly bound an editor"
      ).toHaveCount(0);
      await expect(page.locator(`[data-margin-item="${approvalId}"]`)).toHaveCount(0);
      await expect(main, "the fallback moved focus away from Search's actual return").toBeFocused();
      const offsets = await scrollOffsets(page);
      const before = await offsets();
      await nextFrames(page);
      await expect(details, "a late landing opened empty Details").toHaveCount(0);
      await expect(main, "a late landing moved the fallback's focus").toBeFocused();
      expect(await offsets(), "a late landing scrolled the page or a captured box").toEqual(before);
    } finally {
      release.resolve();
      await page.unrouteAll({ behavior: "ignoreErrors" });
    }
  });
});
