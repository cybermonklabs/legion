/** @stack real the seed's approvals, claim, blockers and pins are the server's own, and one row
 *  writes each control's value through Dispatch and reads it back after a reload */
import AxeBuilder from "@axe-core/playwright";
import { dueDateTextControlName } from "../web/src/features/issue/DueDateControl";
import { labelsControlName } from "../web/src/features/issue/IssueLabels";
import { repoControlName, repoTextControlName } from "../web/src/features/issue/RepoControl";
import {
  blockedByControlName,
  referencedByControlName,
} from "../web/src/features/issue-page/details-names";
import { DETAILS_ROW_REQUEST_EVENT } from "../web/src/features/issue-page/details-rows";
import { presetPath } from "../web/src/features/issue-page/issue-address";
import { MARGIN_SECTION_ORDER } from "../web/src/features/issue-page/page-structure";
import {
  ANSWER_LINES,
  CONTROL_LABELS,
  PHASE_WORDS,
  PROGRESS_NOUNS,
  ROLE_STATE_WORDS,
} from "../web/src/features/issue-page/page-words";
import { PROPERTY_LABELS } from "../web/src/features/issue-page/property-labels";
import { PAGE_SIZE, showMoreName } from "../web/src/features/issue-page/show-more-fixture";
import {
  priorityTriggerName,
  savingPriorityTriggerName,
} from "../web/src/features/priorities/IssuePriorityLine";
import { buildIssuePath } from "../web/src/features/refs/page-routes";
import { buildDispatchReference } from "../web/src/features/refs/routes";
import { setLiveSessions } from "./agents";
import {
  createComment,
  createIssue,
  createPriority,
  createProject,
  getIssue,
  getIssueLegion,
  getMyState,
  patchIssue,
  putIssueState,
  putProjectDefaultRepository,
} from "./api";
import { listOf } from "./filters";
import { expectStillOnBody, nextFrames, scrollOffsets } from "./frames";
import {
  closeDetails,
  filterRow,
  gotoIssue,
  issuePage,
  issueRead,
  marginShell,
  openDetails,
  openMenu,
  phase,
  viewportAt,
} from "./issue-page";
import {
  addControl,
  CHANGES_REASON,
  COMPONENT_TITLE,
  detailsRow,
  filesList,
  IMPLEMENTING,
  LEGION_PROJECT,
  legionBlock,
  legionLine,
  liveUpdateTakesTheParentLink,
  marginSection,
  marginSectionDisclosure,
  marginSlot,
  ONE_PAST_PAGE,
  OTHER_LINK,
  PINNED_FIRST_LINE,
  PLANNER,
  PLANNER_TITLE,
  PRIORITY_TITLE,
  PROJECT,
  PULL_NUMBER,
  pinsList,
  QUESTION,
  REPOSITORY,
  RUN_AGENT,
  routeLiveLegion,
  seedDetailsIssue,
  seedLegionBlock,
  TWENTY_LABELS,
  UNPINNED_COMMENT,
} from "./issue-page-h";
import { withIssuePage } from "./issue-page-option";
import { assigneeTrigger } from "./issue-page-p";
import { type LegionStateSeed, seedLegionState } from "./legion-state-seed";
import { routeSocketRoundTrips, spendPageClock } from "./round-trips";
import { safariPress } from "./safari-press";
import { settledValue } from "./settled";
import { expect, type Locator, type Page, type Request, test } from "./test";
import { expectQueriesSettled, watchApiRequests } from "./traffic";
import { assertWhole } from "./unclipped";
import { asUser } from "./users";

/**
 * Details' properties and pins: the rows of the three sections and their controls, the one Add
 * control, the key `l`, the reader's pins, and no comment, question or message of the issue.
 * Every row reads `seedDetailsIssue` as alice with the new page on (`phase`), and writes through
 * Dispatch.
 */

/** Development's rows, in the order the section is to draw them, as ONE holds them: ONE's spec
 *  holds a task list, so its last row is `PROPERTY_LABELS.tasks`. Due date is drawn whether the
 *  issue has a day or none, directly before Blocked by. */
const ONE_DEVELOPMENT_ROWS = [
  PROPERTY_LABELS.status,
  PROPERTY_LABELS.priority,
  PROPERTY_LABELS.assignee,
  PROPERTY_LABELS.labels,
  PROPERTY_LABELS.advances,
  PROPERTY_LABELS.parent,
  PROPERTY_LABELS.due_date,
  PROPERTY_LABELS.blocked_by,
  PROPERTY_LABELS.blocks,
  PROPERTY_LABELS.repository,
  PROPERTY_LABELS.pull_request,
  PROPERTY_LABELS.external_links,
  PROPERTY_LABELS.claim,
  PROPERTY_LABELS.route,
  PROPERTY_LABELS.components,
  PROPERTY_LABELS.tasks,
];

/** The due date the row of every property gives ONE. */
const ONE_DUE_DATE = "2026-12-03";

/** The tags `e2e/accessibility.e2e.ts` holds the dashboard to. */
const AXE_TAGS = ["wcag2a", "wcag2aa", "wcag21a", "wcag21aa"];

/** The page's words the labels control and the Repository and Due date rows' text controls are
 *  named from inside `NoTooltips` (`labelsControlName`, `repoTextControlName`,
 *  `dueDateTextControlName`). */
const CONTROL_NAME_WORDS = { ANSWER_LINES, CONTROL_LABELS };

/** The page's ink, the grey of a link's underline, as the prototype's `.lnk` draws them, and
 *  the quieter grey of a row's name. */
const INK = "rgb(28, 25, 23)";
const UNDERLINE = "rgb(168, 162, 158)";
const QUIET = "rgb(120, 113, 108)";

/** The page's reads of Dispatch from now on: every URL it asked for, decoded, and whether none
 *  is still out. Only `fetch` and `xhr` count, so the live socket never holds a read open. */
function watchRequests(page: Page): { readonly settled: () => boolean; readonly urls: string[] } {
  const urls: string[] = [];
  let out = 0;
  const counted = (request: Request) => ["fetch", "xhr"].includes(request.resourceType());
  const ended = (request: Request) => {
    if (counted(request)) out -= 1;
  };
  page.on("request", (request) => {
    if (!counted(request)) return;
    urls.push(decodeURIComponent(request.url()));
    out += 1;
  });
  page.on("requestfailed", ended);
  page.on("requestfinished", ended);
  return { settled: () => out === 0, urls };
}

/** Whether `locator`'s box lies inside the viewport sideways, so it is read with no sideways
 *  scroll. */
async function expectInsideSideways(page: Page, locator: Locator, what: string): Promise<void> {
  const box = await locator.boundingBox();
  const width = page.viewportSize()?.width ?? 0;
  expect(box, `${what} has no box`).not.toBeNull();
  expect(box?.x ?? -1, `${what} starts left of the viewport`).toBeGreaterThanOrEqual(0);
  expect(
    (box?.x ?? 0) + (box?.width ?? 0),
    `${what} ends right of the viewport`
  ).toBeLessThanOrEqual(width + 1);
}

/** Each row's glyph in Details, the column before the row's name (`details-leaves.tsx`'s
 *  `Row`). */
const ROW_GLYPHS = '[data-margin-section] > div > div > div:first-child > span[aria-hidden="true"]';
/** Each document's and file's mark of its kind, in Details' list of them. */
const FILE_MARKS = '[data-testid="issue-files"] a > span[aria-hidden="true"]';
/** The status's own mark, in the pill of the Status row, Development's first row. */
const STATUS_MARK =
  '[data-margin-section="development"] > div > div:first-child > div:last-child > span > svg[data-status-glyph]';

/** A font Chromium says it drew a text in (`CSS.getPlatformFontsForNode`). */
interface DrawnFont {
  readonly familyName: string;
  readonly glyphCount: number;
  readonly isCustomFont: boolean;
  readonly postScriptName: string;
}

/** A glyph of Details: the row it is drawn in, what it holds, and the fonts its text is drawn
 *  in. An icon holds no text, and so no font. */
interface GlyphFonts {
  readonly fonts: readonly DrawnFont[];
  readonly icon: boolean;
  readonly row: string;
  readonly text: string;
}

/** What `drawnFonts` reads of a glyph in the page: the name of the row it is drawn in, followed
 *  for a file's mark by the file's name, and what it holds. */
function describeGlyph(this: Element): Omit<GlyphFonts, "fonts"> {
  const label =
    this.closest("[data-margin-section] > div > div")?.querySelector(
      ":scope > div:first-child > span[data-page-chrome]"
    )?.textContent ?? "";
  const file = this.closest("a")?.querySelector("[data-author-text]")?.textContent;
  return {
    icon: this.querySelector("svg") !== null,
    row: file === undefined || file === null ? label : `${label}, ${file}`,
    text: this.textContent ?? "",
  };
}

/** The glyphs of Details that `selectors` find, each with the fonts Chromium drew its text in, as
 *  Chromium reports them (`CSS.getPlatformFontsForNode`), once the page's typeface has loaded. */
async function drawnFonts(
  page: Page,
  selectors: readonly string[],
  describe: (this: Element) => Omit<GlyphFonts, "fonts"> | null = describeGlyph
): Promise<GlyphFonts[]> {
  try {
    return await sampleDrawnFonts(page, selectors, describe);
  } catch (error) {
    if (
      !(error instanceof Error) ||
      !error.message.includes("Protocol error (DOM.resolveNode): No node with given id found")
    ) {
      throw error;
    }
  }
  // Chromium discarded a node between listing and resolving it. Read the whole sample
  // from the new tree, rather than mixing two snapshots or leaving out the detached glyph.
  return sampleDrawnFonts(page, selectors, describe);
}

async function sampleDrawnFonts(
  page: Page,
  selectors: readonly string[],
  describe: (this: Element) => Omit<GlyphFonts, "fonts"> | null
): Promise<GlyphFonts[]> {
  await page.evaluate(() => document.fonts.ready.then(() => undefined));
  const cdp = await page.context().newCDPSession(page);
  try {
    await cdp.send("DOM.enable");
    await cdp.send("CSS.enable");
    const { root } = await cdp.send("DOM.getDocument", { depth: 0 });
    const glyphs: GlyphFonts[] = [];
    for (const selector of selectors) {
      // Inside Details' panel (`marginSlot`).
      const { nodeIds } = await cdp.send("DOM.querySelectorAll", {
        nodeId: root.nodeId,
        selector: `[data-testid="issue-margin"] ${selector}`,
      });
      for (const nodeId of nodeIds) {
        const { object } = await cdp.send("DOM.resolveNode", { nodeId });
        const { result } = await cdp.send("Runtime.callFunctionOn", {
          functionDeclaration: describe.toString(),
          objectId: object.objectId,
          returnByValue: true,
        });
        const described = result.value as Omit<GlyphFonts, "fonts"> | null;
        if (described === null) continue;
        const { fonts } = await cdp.send("CSS.getPlatformFontsForNode", { nodeId });
        glyphs.push({ ...described, fonts });
      }
    }
    return glyphs;
  } finally {
    await cdp.detach();
  }
}

/** What `drawnFonts` reads of a text of Details' own chrome (`data-page-chrome`) that holds a
 *  symbol outside ASCII, a control's mark such as a section's toggle (the priorities' picker
 *  trigger draws a plain ASCII "+", which is no such symbol), or `null` for any other:
 *  one without such a symbol in its own text, or one inside a reader's own text
 *  (`data-author-text`), which is the author's and drawn in whatever face holds it. It names the
 *  row it stands in and the control's name, where it has one. */
function describeChromeSymbol(this: Element): Omit<GlyphFonts, "fonts"> | null {
  if (this.closest("[data-author-text]") !== null) return null;
  const own = [...this.childNodes]
    .filter((node) => node.nodeType === Node.TEXT_NODE)
    .map((node) => node.textContent ?? "")
    .join("");
  const symbol = [...own].some(
    (character) => (character.codePointAt(0) ?? 0) > 0x7f && /[\p{So}\p{Sm}]/u.test(character)
  );
  if (!symbol) return null;
  const label =
    this.closest("[data-margin-section] > div > div")?.querySelector(
      ":scope > div:first-child > span[data-page-chrome]"
    )?.textContent ?? "";
  // This runs in the page on an element already drawn, so one read of its name is all it needs.
  const name = this.getAttribute("aria-label");
  return { icon: false, row: name === null ? label : `${label} (${name})`, text: own };
}

/** Whether a glyph's text is drawn in a font other than the page's own typeface, or in none: a
 *  face of the reader's machine draws it at that face's width, which no column holds on every
 *  machine. Chromium names a font by the names in its file, so the page's cut of Inter
 *  (`Dispatch Inter`, `styles.css`) is reported as a web font whose PostScript name is Inter's,
 *  `InterVariable`. */
function drawnOutsideThePagesTypeface({ fonts }: GlyphFonts): boolean {
  return (
    fonts.length === 0 ||
    fonts.some((font) => !font.isCustomFont || !font.postScriptName.startsWith("Inter"))
  );
}

/** A glyph's reading as a message says it: its row, its text with its code points, and each
 *  font Chromium drew it in. */
function glyphReading({ fonts, row, text }: GlyphFonts): string {
  const points = [...text]
    .map(
      (character) =>
        `U+${(character.codePointAt(0) ?? 0).toString(16).toUpperCase().padStart(4, "0")}`
    )
    .join(" ");
  const drawn =
    fonts.length === 0
      ? "no font"
      : fonts
          .map(
            (font) =>
              `${font.familyName} (${font.postScriptName}, ${
                font.isCustomFont ? "the page's" : "the machine's"
              }, ${font.glyphCount} glyphs)`
          )
          .join(", ");
  return `${row}: ${text} (${points}) in ${drawn}`;
}

/**
 * `assertWhole` on each of `locators` in Details, with the window made tall enough at its width
 * for every surface that scrolls between them and the document to hold its content whole, as
 * `approval.e2e.ts` holds a card: Details scrolls as it is meant to wherever it is taller than
 * the window, so what is left to flag is a clip. The window's own height is put back after.
 */
async function assertWholeInDetails(page: Page, locators: readonly Locator[]): Promise<void> {
  const viewport = page.viewportSize();
  if (viewport === null) throw new Error("the page has no viewport");
  let taller = 0;
  for (const locator of locators) {
    const hidden = await locator.evaluate((element) => {
      let most = 0;
      for (let node = element.parentElement; node !== null; node = node.parentElement) {
        if (getComputedStyle(node).overflowY !== "visible") {
          most = Math.max(most, node.scrollHeight - node.clientHeight);
        }
      }
      return most;
    });
    taller = Math.max(taller, hidden);
  }
  await page.setViewportSize({ height: viewport.height + taller + 16, width: viewport.width });
  try {
    for (const locator of locators) await assertWhole(locator);
  } finally {
    await page.setViewportSize(viewport);
  }
}

/** The first element with a box that Details draws under its head, the element that holds
 *  Details' Close: it is the section Development, or inside it, while no document is open. */
function firstUnderTheHead(page: Page): Promise<string> {
  return marginShell(page).evaluate((drawer) => {
    const close = drawer.querySelector('[data-testid="details-close"]');
    const head = [...drawer.children].find((child) => close !== null && child.contains(close));
    const development = drawer.querySelector('[data-margin-section="development"]');
    if (head === undefined || development === null) return "no head or no Development";
    const walker = document.createTreeWalker(drawer, NodeFilter.SHOW_ELEMENT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      if (!(node instanceof HTMLElement) || head.contains(node) || node === head) continue;
      if (
        !(head.compareDocumentPosition(node) & Node.DOCUMENT_POSITION_FOLLOWING) ||
        node.contains(development)
      ) {
        continue;
      }
      if (node.getBoundingClientRect().height === 0) continue;
      return development === node || development.contains(node)
        ? "development"
        : node.outerHTML.slice(0, 120);
    }
    return "nothing";
  });
}

test("Details opens on the properties and holds no conversation @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three } = seeded.keys;
    const desktopProject = test.info().project.name !== "iphone";
    if (desktopProject) {
      // (1) Closed, Details reads neither the blockers' titles, nor what the issue blocks, nor
      // its links on GitHub.
      await page.setViewportSize(viewportAt(1440));
      const traffic = watchRequests(page);
      await gotoIssue(page, `/issues/${one}/conversation`);
      await expect(marginSlot(page)).toHaveCount(1);
      await expect
        .poll(() => traffic.settled(), { message: "the load's reads never ended" })
        .toBe(true);
      const urls = traffic.urls;
      const threeRef = `ref=${buildDispatchReference({ key: three, kind: "issue" })}`;
      const blocksRead = (url: string) =>
        url.includes("/api/v1/references?") && url.includes("kind=blocked_by");
      const titlesRead = (url: string) =>
        url.includes("/api/v1/reference-targets?") && url.includes(threeRef);
      // A link on GitHub is read through Dispatch's proxy (`web/src/api/client.ts`'s
      // `githubRest`), which reaches the fake GitHub the seed fills.
      const githubRead = (url: string) => new URL(url).pathname.startsWith("/api/github/rest/");
      expect(urls.filter(blocksRead), "closed Details read what ONE blocks").toEqual([]);
      expect(urls.filter(titlesRead), "closed Details read its blockers' titles").toEqual([]);
      expect(urls.filter(githubRead), "closed Details read ONE's links on GitHub").toEqual([]);
      await openDetails(page);
      await expect
        .poll(() => urls.some(blocksRead), { message: "Details read no Blocks" })
        .toBe(true);
      await expect
        .poll(() => urls.some(titlesRead), { message: "Details read no blocker's title" })
        .toBe(true);
      await expect
        .poll(() => urls.some(githubRead), {
          message: "Details read none of ONE's links on GitHub",
        })
        .toBe(true);

      // (2) Development first under the head, each section drawn once, through a close and an
      // open, and nothing of the conversation.
      expect(await firstUnderTheHead(page), "Details does not open on Development").toBe(
        "development"
      );
      for (let round = 0; round < 2; round += 1) {
        for (const section of MARGIN_SECTION_ORDER) {
          await expect(
            page.locator(`[data-margin-section="${section}"]`),
            `the page draws ${section} other than once`
          ).toHaveCount(1);
        }
        await closeDetails(page);
        await openDetails(page);
      }
      await expect(
        marginShell(page).getByRole("tab", { name: /^(Comments|Pinned)\b/ })
      ).toHaveCount(0);
      await expect(
        marginShell(page).getByText(UNPINNED_COMMENT, { exact: false }),
        "Details draws a comment of the issue"
      ).toHaveCount(0);
      await expect(
        marginShell(page).getByText(QUESTION, { exact: false }),
        "Details draws a question of the issue"
      ).toHaveCount(0);
      await expect(
        marginShell(page).locator("[title]"),
        "an element of Details carries a title"
      ).toHaveCount(0);
      const editLabels = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(one, {
          labels: TWENTY_LABELS,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      });
      await editLabels.click();
      await expect(page.getByRole("combobox", { name: "Search or create label" })).toBeVisible();
      // The popover is drawn over the page, outside the drawer (`AnchoredPanel.tsx`), with no
      // role of its own: it is read as the box that holds the labels' listbox.
      const labelsPopover = page
        .getByRole("listbox", { name: "Labels options" })
        .locator("xpath=..");
      await expect(labelsPopover.getByRole("option").first()).toBeVisible();
      await expect(
        marginShell(page).locator("[title]").or(labelsPopover.locator("[title]")),
        "an element of Details or of its labels' popover carries a title"
      ).toHaveCount(0);
      await page.keyboard.press("Escape");

      // (3) The two pins, each a link to its own address with its Unpin, the comment's by the
      // words of its first line and none of the marks its body writes them with.
      const commentPin = pinsList(page).getByRole("link", { exact: true, name: PINNED_FIRST_LINE });
      await expect(commentPin).toHaveAttribute(
        "href",
        buildIssuePath({ id: seeded.pinnedCommentId, key: one, kind: "comment" })
      );
      await expect(commentPin).toHaveText(PINNED_FIRST_LINE);
      await expect(commentPin, "the comment's pin draws its body's marks").not.toContainText("*");
      const historyPin = pinsList(page).getByRole("link", {
        exact: true,
        name: CONTROL_LABELS.history,
      });
      await expect(historyPin).toHaveAttribute(
        "href",
        buildIssuePath({ key: one, kind: "activity" })
      );
      await expect(pinsList(page).getByRole("button", { name: CONTROL_LABELS.unpin })).toHaveCount(
        2
      );
      await closeDetails(page);
    }

    // (4) On a phone: Escape in a box, the three sections inside Details' width, and a pin's
    // and a document's link that close it.
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    // Escape in the blocked-by box leaves the box's editor and goes no further: the sheet stays.
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await blockedBy.getByRole("button", { name: blockedByControlName(one, 1) }).click();
    const blockersBox = blockedBy.getByLabel(`Issues ${one} waits on`, { exact: true });
    await expect(blockersBox).toBeFocused();
    await blockersBox.press("Escape");
    await nextFrames(page);
    await expect(marginShell(page), "Escape in the blocked-by box closed Details").toBeVisible();
    await expect(blockersBox, "Escape in the blocked-by box left its editor open").toHaveCount(0);
    for (const section of MARGIN_SECTION_ORDER) {
      await expect(marginSection(page, section)).toBeVisible();
    }
    expect(
      await marginShell(page).evaluate((drawer) => drawer.scrollWidth <= drawer.clientWidth),
      "Details scrolls sideways at 390 px"
    ).toBe(true);
    const phonePin = pinsList(page).getByRole("link", { exact: true, name: PINNED_FIRST_LINE });
    await assertWholeInDetails(page, [phonePin]);
    await phonePin.click();
    await expect(marginShell(page), "a pin's link left Details open on a phone").toBeHidden();
    await expect(page).toHaveURL(
      buildIssuePath({ id: seeded.pinnedCommentId, key: one, kind: "comment" })
    );
    // A document's link closes it too, as every link followed in Details does on a phone.
    await openDetails(page);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    const documentPath = buildIssuePath({
      key: one,
      kind: "artifact",
      slug: firstDocument?.slug ?? "",
    });
    const phoneDocument = filesList(page).locator(`a[href="${documentPath}"]`);
    await assertWholeInDetails(page, [phoneDocument]);
    await phoneDocument.click();
    await expect(marginShell(page), "a document's link left Details open on a phone").toBeHidden();
    await expect(page).toHaveURL(documentPath);
    await openDetails(page);
    for (let left = 2; left > 0; left -= 1) {
      const unpin = pinsList(page).getByRole("button", { name: CONTROL_LABELS.unpin });
      await expect(unpin).toHaveCount(left);
      await unpin.first().click();
    }
    await expect(pinsList(page)).toContainText(CONTROL_LABELS.none);
  });
});

test("every property with a value is visible in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(240_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, parent, three } = seeded.keys;
    // The project's default repository is the one suggestion the repository's box offers, so
    // the box below is measured with a list that holds an option. ONE names it as its own, and
    // this row reads no other issue's repository.
    await putProjectDefaultRepository(PROJECT, REPOSITORY);
    // ONE's due date, the one property of ONE the shared seed leaves without a value, so the
    // Due date row draws a day and Add has nothing of ONE to list.
    await patchIssue(one, { due_date: ONE_DUE_DATE });
    const desktopProject = test.info().project.name !== "iphone";
    // ONE as Dispatch reads it, which the readings below take who opened it from.
    const oneRead = await getIssue(one);
    expect(oneRead.due_date, `${one} holds no due date`).toBe(ONE_DUE_DATE);
    const opener = oneRead.created_by?.id;
    expect(opener, `${one} names no one who opened it`).toBeDefined();

    // (5) Every width: the rows' order, the twenty labels whole, and each value in its row.
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      // The labels of Development's rows, in the order they stand (`details-leaves.tsx`'s `Row`).
      await expect(
        marginSection(page, "development").locator(
          ":scope > div > div > div:first-child > span[data-page-chrome]"
        ),
        `Development's rows are out of order at ${width} px`
      ).toHaveText(ONE_DEVELOPMENT_ROWS);
      // Each row's glyph is drawn inside its own column, before the row's name (`Row`'s
      // `w-3.5`): the page's typeface drew Blocked by's ⊘ 19 px wide in that 14 px column, to
      // 2 px from the name, and a face of the machine drew Opened by's ☺ 15.3 px wide in it. An
      // icon is measured by its own box and a text glyph by its text, since the span around
      // either is the column itself, once the page's typeface has loaded, since that is what
      // draws ⊘. Soft, so that a width it fails at does not stop the widths after it.
      await page.evaluate(() => document.fonts.ready.then(() => undefined));
      const glyphs = await marginSlot(page)
        .locator(ROW_GLYPHS)
        .evaluateAll((spans) =>
          spans.map((span) => {
            const icon = span.querySelector("svg");
            const text = document.createRange();
            text.selectNodeContents(span);
            return {
              column: span.getBoundingClientRect().width,
              drawn: (icon ?? text).getBoundingClientRect().width,
              glyph: icon === null ? (span.textContent ?? "") : "icon",
              row: span.nextElementSibling?.textContent ?? "",
            };
          })
        );
      expect(
        glyphs.map(({ row }) => row),
        `Details measures no Blocked by glyph at ${width} px`
      ).toContain(PROPERTY_LABELS.blocked_by);
      expect
        .soft(
          glyphs
            .filter(({ column, drawn }) => drawn > column)
            .map(
              ({ column, drawn, glyph, row }) =>
                `${row}'s ${glyph}: ${drawn} px in a column of ${column} px`
            ),
          `a row's glyph is drawn wider than its column at ${width} px`
        )
        .toEqual([]);
      // Each glyph of Details that is text is drawn in the page's own typeface, as Chromium
      // reports the fonts it drew it in, whatever fonts the machine holds: a character that face
      // does not hold is drawn in one of the machine's faces, at that face's width, or in an
      // emoji face, and a `unicode-range` that takes it in does not say the face holds it (Inter
      // has no ⇄, which DejaVu Sans drew here). Each row's glyph that is text and each file's
      // mark that is. Soft, as above.
      const textGlyphs = (await drawnFonts(page, [ROW_GLYPHS, FILE_MARKS])).filter(
        ({ icon }) => !icon
      );
      expect(
        textGlyphs.map(({ row }) => row),
        `Details reads the fonts of no Blocked by glyph at ${width} px`
      ).toContain(PROPERTY_LABELS.blocked_by);
      expect
        .soft(
          textGlyphs.filter(drawnOutsideThePagesTypeface).map(glyphReading),
          `a glyph of Details is drawn in a font the page does not ship at ${width} px`
        )
        .toEqual([]);
      // So is every symbol in the text of Details' own chrome, whichever control draws it: a
      // section's toggle, a control's mark. The priorities' picker trigger draws a plain ASCII
      // "+", which is no such symbol. A reader's own text is left out.
      const chromeSymbols = await drawnFonts(page, ["[data-page-chrome]"], describeChromeSymbol);
      expect(
        chromeSymbols.filter(drawnOutsideThePagesTypeface).map(glyphReading),
        `a mark of Details' controls is drawn in a font the page does not ship at ${width} px`
      ).toEqual([]);
      // The status's own mark in the Status row's pill is a shape, as the page's other status
      // marks are (`StatusGlyph`), so no font of the machine draws it.
      await expect(
        marginSlot(page).locator(STATUS_MARK),
        `the Status row's pill draws its status mark other than as one shape at ${width} px`
      ).toHaveCount(1);
      // The readings, printed so that what each machine drew is on the record when the row
      // passes too.
      console.log(
        `Details' glyphs at ${width} px: ${glyphs
          .map(({ column, drawn, glyph, row }) => `${row} ${glyph} ${drawn} px in ${column} px`)
          .join("; ")}\nDetails' glyph fonts at ${width} px: ${[...textGlyphs, ...chromeSymbols]
          .map(glyphReading)
          .join("; ")}`
      );
      const labels = detailsRow(page, PROPERTY_LABELS.labels).locator("[data-author-text]");
      await expect
        .poll(async () =>
          (await labels.allTextContents()).filter((label) => TWENTY_LABELS.includes(label))
        )
        .toEqual(TWENTY_LABELS);
      await assertWholeInDetails(
        page,
        TWENTY_LABELS.map((label) =>
          detailsRow(page, PROPERTY_LABELS.labels).getByText(label, { exact: true })
        )
      );
      // The checklist of ONE's spec: one of its two items checked.
      await expect(
        detailsRow(page, PROPERTY_LABELS.tasks).getByTestId("issue-progress-tasks"),
        `the ${PROPERTY_LABELS.tasks} row does not count the spec's items at ${width} px`
      ).toHaveText(`1/2 ${PROGRESS_NOUNS.tasks}`);
      // The status, the priority and the assignee are the header's to change: their rows only
      // say them.
      for (const label of [
        PROPERTY_LABELS.status,
        PROPERTY_LABELS.priority,
        PROPERTY_LABELS.assignee,
      ]) {
        await expect(
          detailsRow(page, label).locator('button, select, input, [role="combobox"]'),
          `the ${label} row holds a control at ${width} px`
        ).toHaveCount(0);
      }
      // The rows a control elsewhere on the page opens Details at (`details-rows.ts`).
      for (const [label, row] of [
        [PROPERTY_LABELS.labels, "labels"],
        [PROPERTY_LABELS.parent, "parent"],
        [PROPERTY_LABELS.route, "route"],
      ] as const) {
        await expect(detailsRow(page, label)).toHaveAttribute("data-details-row", row);
      }
      const pullRequest = detailsRow(page, PROPERTY_LABELS.pull_request).getByRole("link", {
        name: new RegExp(`#${PULL_NUMBER}\\b`),
      });
      // The row draws the repository as text, which wraps where a box would cut a long name: a
      // button whose press opens the box, named by the repository it shows and what it sets.
      const repository = detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(one, { resolvedRepo: REPOSITORY, words: CONTROL_NAME_WORDS }),
      });
      // The row draws the due date as text too: a button whose press opens the date box, named by
      // the day it shows and what it sets.
      const dueDate = detailsRow(page, PROPERTY_LABELS.due_date).getByRole("button", {
        exact: true,
        name: dueDateTextControlName(one, { dueDate: ONE_DUE_DATE, words: CONTROL_NAME_WORDS }),
      });
      const values: readonly (readonly [string, Locator])[] = [
        ["the repository", repository],
        ["the due date", dueDate],
        ["the pull request", pullRequest],
        [
          "the other link",
          detailsRow(page, PROPERTY_LABELS.external_links).locator(`a[href="${OTHER_LINK}"]`),
        ],
        ["the component", detailsRow(page, PROPERTY_LABELS.components).getByText(COMPONENT_TITLE)],
        [
          "the claim's holder",
          detailsRow(page, PROPERTY_LABELS.claim).getByRole("link", {
            exact: true,
            name: PLANNER_TITLE,
          }),
        ],
        [
          "the release",
          detailsRow(page, PROPERTY_LABELS.claim).getByRole("button", {
            name: `Release the claim on ${one}`,
          }),
        ],
        [
          "the route's control",
          detailsRow(page, PROPERTY_LABELS.route).getByRole("button", {
            name: "Messages default to role:architect",
          }),
        ],
        [
          "the priority's link",
          detailsRow(page, PROPERTY_LABELS.advances).getByRole("link").first(),
        ],
        [
          "who opened it",
          detailsRow(page, PROPERTY_LABELS.opened_by).getByText(opener ?? "", { exact: true }),
        ],
        [
          // The chip of ONE's spec approval request, not the step alone: Details draws a Spec
          // step on every issue, which says Not requested where no request exists.
          "the spec's approval request",
          detailsRow(page, PROPERTY_LABELS.approval).locator(
            '[data-approval-step="spec"] [data-approval-artifact]'
          ),
        ],
        [
          // The control draws the issue's stored count once the worker has counted it, and its
          // label alone before (`referencedByControlName`).
          "Referenced by's control",
          marginSection(page, "references").getByRole("button", {
            name: new RegExp(`^${referencedByControlName(null)}( \\(\\d+\\))?$`),
          }),
        ],
        [
          "a document's link",
          marginSection(page, "references").getByRole("link", { name: /notes-01\.md/ }),
        ],
      ];
      for (const [what, at] of values) {
        await expect(at, `${what} is not drawn in Details at ${width} px`).toBeVisible();
        await expectInsideSideways(page, at, `${what} at ${width} px`);
      }
      await expect(
        repository,
        `the Repository row does not draw ${REPOSITORY} at ${width} px`
      ).toHaveText(REPOSITORY);
      await expect(
        dueDate,
        `the Due date row does not draw ${ONE_DUE_DATE} at ${width} px`
      ).toHaveText(ONE_DUE_DATE);
      // Enter on the text opens the box in its place, with the focus and the repository in it;
      // Escape draws the text again with the focus on it, so the next width starts from the
      // same row.
      await repository.focus();
      await page.keyboard.press("Enter");
      const repositoryBox = detailsRow(page, PROPERTY_LABELS.repository).getByRole("combobox", {
        exact: true,
        name: repoControlName(one),
      });
      await expect(
        repositoryBox,
        `Enter on the repository's text opened no box at ${width} px`
      ).toBeVisible();
      await expect(
        repositoryBox,
        `the repository's box did not take the focus at ${width} px`
      ).toBeFocused();
      await expect(
        repositoryBox,
        `the repository's box does not hold ${REPOSITORY} at ${width} px`
      ).toHaveValue(REPOSITORY);
      // The open box is the row's value: as wide as the row's value column, the second of the
      // row's two columns (`details-leaves.tsx`'s `Row`), and wide enough to show the repository
      // whole. The box suggests the project's default repository, set at this row's start, and
      // Chromium draws the list's arrow inside the box once the list holds an option, so both are
      // measured once the list holds the repository, as the reader sees the box.
      // Both are soft, so that a width the box fails at does not stop the widths after it.
      await expect(
        detailsRow(page, PROPERTY_LABELS.repository).locator(
          `datalist > option[value="${REPOSITORY}"]`
        ),
        `the repository's box does not suggest ${REPOSITORY} at ${width} px`
      ).toHaveCount(1);
      const valueColumn = detailsRow(page, PROPERTY_LABELS.repository).locator(
        ":scope > div:last-child"
      );
      const [fieldBox, columnBox] = [
        await repositoryBox.boundingBox(),
        await valueColumn.boundingBox(),
      ];
      expect(fieldBox, `the repository's box has no box at ${width} px`).not.toBeNull();
      expect(columnBox, `the Repository row's value has no box at ${width} px`).not.toBeNull();
      const [fieldWidth, columnWidth] = [fieldBox?.width ?? 0, columnBox?.width ?? 0];
      const { clientWidth, scrollWidth } = await repositoryBox.evaluate((box) => ({
        clientWidth: box.clientWidth,
        scrollWidth: box.scrollWidth,
      }));
      expect
        .soft(
          Math.abs(fieldWidth - columnWidth),
          `the repository's box is ${fieldWidth} px wide in a value column of ${columnWidth} px at ${width} px`
        )
        .toBeLessThanOrEqual(1);
      expect
        .soft(
          scrollWidth,
          `the repository's box cuts ${REPOSITORY}: its text takes ${scrollWidth} px and the box shows ${clientWidth} px of it at ${width} px`
        )
        .toBeLessThanOrEqual(clientWidth);
      await page.keyboard.press("Escape");
      await expect(
        repository,
        `Escape in the repository's box did not give the focus back to its text at ${width} px`
      ).toBeFocused();
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(three);
      await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(seeded.titles.three);
      for (const label of [
        ...ONE_DEVELOPMENT_ROWS,
        PROPERTY_LABELS.opened_by,
        PROPERTY_LABELS.approval,
      ]) {
        await expect(
          detailsRow(page, label).getByText(label, { exact: true }),
          `the ${label} row draws its name other than once at ${width} px`
        ).toHaveCount(1);
      }
      if (width === 390) {
        // On a phone the claim's words and the pull request's link wrap, and nothing cuts them.
        await assertWholeInDetails(page, [
          detailsRow(page, PROPERTY_LABELS.claim).getByTestId("issue-claim"),
          pullRequest,
        ]);
      }
      // Each of ONE's nine properties the add control would list has a value.
      await expect(addControl(page), `ONE draws the add control at ${width} px`).toHaveCount(0);
      await closeDetails(page);
    }

    // (6) Blocks, and Files and documents, draw their first `PAGE_SIZE` entries and under them
    // Show more, which says how many are left, read on a phone.
    await page.setViewportSize(viewportAt(390));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const oneLeft = showMoreName(ONE_PAST_PAGE - PAGE_SIZE);
    const blocking = detailsRow(page, PROPERTY_LABELS.blocks).getByRole("link");
    await expect(blocking).toHaveCount(PAGE_SIZE);
    await detailsRow(page, PROPERTY_LABELS.blocks).getByRole("button", { name: oneLeft }).click();
    await expect(blocking).toHaveCount(ONE_PAST_PAGE);
    expect(
      await blocking.evaluateAll((links) =>
        links
          .filter((link) => Number(getComputedStyle(link).fontWeight) < 600)
          .map((link) => link.textContent)
      ),
      "a key of Blocks is not bold"
    ).toEqual([]);
    // Each issue that waits on ONE, by its key as the way to it and its own title after it.
    for (const [index, key] of seeded.keys.blocks.entries()) {
      const link = detailsRow(page, PROPERTY_LABELS.blocks).getByRole("link", {
        exact: true,
        name: key,
      });
      await expect(link, `Blocks draws no ${key}`).toHaveCount(1);
      await expect(
        link.locator("xpath=following-sibling::span[1]"),
        `Blocks draws ${key} without its title`
      ).toHaveText(seeded.titles.blocks[index] ?? "");
    }
    // Show more is read as it is drawn, with the space before its count: below 1280 px every
    // button is a flex box (`styles.css`), which drops a space between two of its children.
    const showMoreFiles = marginSection(page, "references").getByRole("button", {
      name: oneLeft,
    });
    await expect
      .poll(() => showMoreFiles.evaluate((button) => (button as HTMLElement).innerText), {
        message: "Files and documents' Show more is drawn without the space before its count",
      })
      .toBe(oneLeft);
    const documents = filesList(page).getByRole("link");
    await expect(documents).toHaveCount(PAGE_SIZE);
    await showMoreFiles.click();
    await expect(documents).toHaveCount(ONE_PAST_PAGE);
    const firstDocument = (await getIssue(one)).artifacts?.[0];
    expect(firstDocument, `${one} holds no document`).toBeDefined();
    await expect(documents.first()).toHaveAttribute(
      "href",
      buildIssuePath({ key: one, kind: "artifact", slug: firstDocument?.slug ?? "" })
    );
    // Referenced by's control opens the list of what references ONE.
    const referencedBy = marginSection(page, "references").getByRole("button", {
      name: /Referenced by/,
    });
    await expect(referencedBy).toHaveAttribute("aria-expanded", "false");
    await referencedBy.click();
    await expect(referencedBy).toHaveAttribute("aria-expanded", "true");
    const referencesPanel = page.locator(
      `[id="${await referencedBy.getAttribute("aria-controls")}"]`
    );
    await expect(referencesPanel.getByRole("listitem").first()).toBeVisible();

    if (!desktopProject) return;
    // (7) At 1440 px, the prototype's sizes and the page's own colours.
    await page.setViewportSize(viewportAt(1440));
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const row = await detailsRow(page, PROPERTY_LABELS.parent).evaluate((element) => {
      const style = getComputedStyle(element);
      const name = element.firstElementChild;
      return {
        borderBottomWidth: style.borderBottomWidth,
        columnGap: style.columnGap,
        fontSize: style.fontSize,
        lineHeight: style.lineHeight,
        name: Math.round(name?.getBoundingClientRect().width ?? 0),
        nameColour: name === null ? "" : getComputedStyle(name).color,
        paddingBottom: style.paddingBottom,
        paddingTop: style.paddingTop,
      };
    });
    expect(row).toEqual({
      borderBottomWidth: "1px",
      columnGap: "10px",
      fontSize: "14px",
      lineHeight: "20px",
      name: 112,
      nameColour: QUIET,
      paddingBottom: "8px",
      paddingTop: "8px",
    });
    const chip = await detailsRow(page, PROPERTY_LABELS.labels)
      .getByText(TWENTY_LABELS[0] ?? "", { exact: true })
      .evaluate((element) => {
        const style = getComputedStyle(element);
        return {
          border: [
            style.borderTopWidth,
            style.borderRightWidth,
            style.borderBottomWidth,
            style.borderLeftWidth,
          ],
          fontSize: style.fontSize,
          fontWeight: style.fontWeight,
          lineHeight: style.lineHeight,
          paddingLeft: style.paddingLeft,
          paddingRight: style.paddingRight,
          radius: style.borderTopLeftRadius,
        };
      });
    expect(chip).toEqual({
      border: ["1px", "1px", "1px", "1px"],
      fontSize: "12px",
      fontWeight: "500",
      lineHeight: "18px",
      paddingLeft: "7px",
      paddingRight: "7px",
      radius: "6px",
    });
    const links: readonly (readonly [string, Locator])[] = [
      [
        "the parent",
        detailsRow(page, PROPERTY_LABELS.parent).getByRole("link", { exact: true, name: parent }),
      ],
      [
        "a blocker's key",
        detailsRow(page, PROPERTY_LABELS.blocked_by).getByRole("link", {
          exact: true,
          name: three,
        }),
      ],
      ["a key of Blocks", blocking.first()],
      ["a pin", pinsList(page).getByRole("link").first()],
      ["Referenced by's control", referencedBy],
    ];
    for (const [what, link] of links) {
      const colours = await link.evaluate((element) => {
        const style = getComputedStyle(element);
        return {
          colour: style.color,
          offset: style.textUnderlineOffset,
          underline: style.textDecorationColor,
        };
      });
      expect(colours, `${what} is not the ink, underlined in the grey 3 px under it`).toEqual({
        colour: INK,
        offset: "3px",
        underline: UNDERLINE,
      });
    }
    // Who opened the issue and who holds its claim are drawn by `AgentName`, which draws a
    // session's link in the ink inside `NoTooltips` (its underline is `AgentName`'s own, which
    // this row does not read): alice opened ONE, a person, so her name is words; the planner's
    // claim is a session's link.
    for (const [what, name] of [
      [
        "the opener",
        detailsRow(page, PROPERTY_LABELS.opened_by).getByText("alice", { exact: true }),
      ],
      [
        "the claim's holder",
        detailsRow(page, PROPERTY_LABELS.claim).getByRole("link", {
          exact: true,
          name: PLANNER_TITLE,
        }),
      ],
    ] as const) {
      expect(
        await name.evaluate((element) => getComputedStyle(element).color),
        `${what} in Details is not the ink`
      ).toBe(INK);
    }
    expect(
      await documents.first().evaluate((element) => getComputedStyle(element).color),
      "a document's entry in Details is not the ink"
    ).toBe(INK);
    expect(
      await documents.evaluateAll((entries) =>
        entries.map((entry) => getComputedStyle(entry).textDecorationLine)
      ),
      "a document's entry in Details is underlined"
    ).toEqual(Array.from({ length: PAGE_SIZE }, () => "none"));
    const approve = detailsRow(page, PROPERTY_LABELS.approval).getByRole("button", {
      exact: true,
      name: "Approve",
    });
    expect(
      await approve.evaluate((element) => {
        const style = getComputedStyle(element);
        return { background: style.backgroundColor, colour: style.color };
      })
    ).toEqual({ background: INK, colour: "rgb(255, 255, 255)" });
    const axe = await new AxeBuilder({ page })
      .withTags(AXE_TAGS)
      .include("aside[data-details]")
      .analyze();
    expect(axe.violations.map((violation) => violation.id)).toEqual([]);
  });
});

/** A label of the most characters Dispatch takes (`IssueLabels.tsx`'s `maxLabelLength`, and the
 *  server's `LABELS_INPUT` refusal "each label must be 1 to 40 characters"), with no space to
 *  break it at. */
const LONGEST_LABEL = "a-label-of-forty-characters-and-no-space";

// Step (5) above, for the longest label: the Labels row lists every label, none cut. A
// 40-character label with no space ran 39 px past Details' edge at 1440 px and was cut, at 390 px
// as well.
test("a label of the most characters Dispatch takes is whole in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    expect(LONGEST_LABEL).toHaveLength(40);
    await patchIssue(two, { labels: [LONGEST_LABEL] });
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.labels);
      const label = row.getByText(LONGEST_LABEL, { exact: true });
      await expect(label).toBeVisible();
      const [labelBox, rowBox] = [await label.boundingBox(), await row.boundingBox()];
      expect(labelBox, `the label has no box at ${width} px`).not.toBeNull();
      expect(rowBox, `the Labels row has no box at ${width} px`).not.toBeNull();
      expect(
        (labelBox?.x ?? 0) + (labelBox?.width ?? 0),
        `a label of 40 characters runs past the Labels row at ${width} px`
      ).toBeLessThanOrEqual((rowBox?.x ?? 0) + (rowBox?.width ?? 0) + 1);
      await assertWholeInDetails(page, [label]);
    }
  });
});

/** A repository whose name runs to 45 characters, which GitHub allows (a name of up to 100), with
 *  no space to break it at. A name of 32 characters, which a repository of this deployment has,
 *  already runs 14 px past the row at 1440 px. */
const LONG_REPOSITORY = "acme/a-repository-name-of-exactly-forty-chars";

// Step (5) above, for a long repository: the repository is visible in its row, whole. A
// repository of 44 characters ran 101 px past Details' Repository row at 1440 px and was cut at
// Details' edge, at 390 px as well.
test("a repository of a long name is whole in Details at every width @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await patchIssue(two, { repo: LONG_REPOSITORY });
    const desktopProject = test.info().project.name !== "iphone";
    for (const width of desktopProject ? [1440, 1280, 1024, 390] : [390]) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.repository);
      const repository = row.getByText(LONG_REPOSITORY, { exact: true }).first();
      await expect(repository).toBeVisible();
      const [repositoryBox, rowBox] = [await repository.boundingBox(), await row.boundingBox()];
      expect(repositoryBox, `the repository has no box at ${width} px`).not.toBeNull();
      expect(rowBox, `the Repository row has no box at ${width} px`).not.toBeNull();
      expect(
        (repositoryBox?.x ?? 0) + (repositoryBox?.width ?? 0),
        `a repository of ${LONG_REPOSITORY.length} characters runs past the Repository row at ${width} px`
      ).toBeLessThanOrEqual((rowBox?.x ?? 0) + (rowBox?.width ?? 0) + 1);
      await assertWholeInDetails(page, [repository]);
    }
  });
});

/** The bottom of Details' head, the element that holds its Close, which stays at the top while
 *  the panel under it scrolls. */
function detailsHeadBottom(page: Page): Promise<number> {
  return marginShell(page).evaluate((drawer) => {
    const close = drawer.querySelector('[data-testid="details-close"]');
    const head = [...drawer.children].find((child) => close !== null && child.contains(close));
    return head?.getBoundingClientRect().bottom ?? Number.NaN;
  });
}

// Add opens the control of the property it lists. In a short window the Labels row has
// scrolled up under Details' head by the time Add, at the end of Development, is in view; Add
// brings the control into view before it presses it, since the control's popover is placed from
// where the control is on the screen; without that the popover opened over the head at 390 px.
test("Add brings a control it reaches into view, so its popover opens under Details' head @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await page.setViewportSize({ height: 400, width: 390 });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const labelsControl = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
      name: labelsControlName(two, { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
    });
    await expect(labelsControl).toHaveCount(1);
    await addControl(page).evaluate((control) => control.scrollIntoView({ block: "end" }));
    await nextFrames(page);
    const headBottom = await detailsHeadBottom(page);
    const before = await labelsControl.boundingBox();
    expect(
      (before?.y ?? 0) + (before?.height ?? 0),
      "the Labels control is in view below the head before Add reaches it, so the row proves nothing"
    ).toBeLessThanOrEqual(headBottom);
    await addControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.labels })
      .click();
    const popover = page.getByRole("listbox", { name: "Labels options" }).locator("xpath=..");
    await expect(popover).toBeVisible();
    const [control, opened] = [await labelsControl.boundingBox(), await popover.boundingBox()];
    expect(
      control?.y ?? -1,
      "Add pressed the Labels control under Details' head"
    ).toBeGreaterThanOrEqual(headBottom - 1);
    expect(opened?.y ?? -1, "the labels' popover opened over Details' head").toBeGreaterThanOrEqual(
      headBottom - 1
    );
    await page.keyboard.press("Escape");
  });
});

// Details' history holds no control Add reaches; mutating inside history must not trigger
// synchronous checkVisibility() layout passes, while mutating a property control outside history
// still triggers Add's observer.
test("Add skips checkVisibility when mutations stay inside Details' history @phone", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { two } = seeded.keys;
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    const history = page.getByTestId("issue-history");
    await expect(history).toBeVisible();
    await expect(history.getByText(ANSWER_LINES.loading_history)).toHaveCount(0);
    await expect(addControl(page)).toBeVisible();
    await nextFrames(page);

    const result = await page.evaluate(async () => {
      const historyEl = document.querySelector('[data-testid="issue-history"]');
      const heading = historyEl?.querySelector("h2");
      const labelsBtn = document.querySelector<HTMLElement>(
        'button[aria-label^="Add a label to "]'
      );
      if (
        !(historyEl instanceof HTMLElement) ||
        !(heading instanceof HTMLElement) ||
        labelsBtn === null
      ) {
        throw new Error("Expected history heading and Labels control in Details");
      }
      const orig = Element.prototype.checkVisibility;
      let calls = 0;
      Element.prototype.checkVisibility = function checkVisibilitySpy(
        options?: CheckVisibilityOptions
      ) {
        calls += 1;
        return orig.call(this, options);
      };
      const waitTwoFrames = () =>
        new Promise<void>((resolve) =>
          requestAnimationFrame(() => requestAnimationFrame(() => resolve()))
        );
      try {
        const span = document.createElement("span");
        heading.append(span);
        span.setAttribute("aria-label", "hydrated ref");
        span.setAttribute("class", "italic");
        await waitTwoFrames();
        span.remove();
        await waitTwoFrames();
        const historyCalls = calls;

        labelsBtn.setAttribute("aria-disabled", "true");
        await waitTwoFrames();
        const outsideCalls = calls - historyCalls;
        labelsBtn.removeAttribute("aria-disabled");
        await waitTwoFrames();
        return { historyCalls, outsideCalls };
      } finally {
        Element.prototype.checkVisibility = orig;
      }
    });
    expect(result.historyCalls, "history mutation triggered checkVisibility").toBe(0);
    expect(
      result.outsideCalls,
      "outside control mutation did not trigger checkVisibility"
    ).toBeGreaterThan(0);
  });
});

// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and a load to read back each write.
test("each control in Details saves and reads back", async ({ browser }) => {
  test.setTimeout(300_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    const reopen = async (key: string) => {
      await gotoIssue(page, `/issues/${key}/conversation`);
      await openDetails(page);
    };

    // (8) The labels: one removed and one added, then `l` from a closed Details.
    await reopen(one);
    const editLabels = detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
      name: labelsControlName(one, {
        labels: TWENTY_LABELS,
        saving: false,
        words: CONTROL_NAME_WORDS,
      }),
    });
    await expect(editLabels, "Details draws no Edit labels").toBeVisible();
    await editLabels.click();
    await page.getByRole("option", { exact: true, name: "label-20" }).click();
    const search = page.getByRole("combobox", { name: "Search or create label" });
    await search.fill("label-new");
    await expect(page.getByRole("option", { name: 'Create "label-new"' })).toBeVisible();
    await search.press("Enter");
    await editLabels.click();
    const relabelled = [...TWENTY_LABELS.slice(0, 19), "label-new"];
    await expect
      .poll(async () => [...((await getIssue(one)).labels ?? [])].sort())
      .toEqual([...relabelled].sort());
    await reopen(one);
    await expect
      .poll(async () =>
        (
          await detailsRow(page, PROPERTY_LABELS.labels)
            .locator("[data-author-text]")
            .allTextContents()
        ).filter((label) => label.startsWith("label-"))
      )
      .toEqual(relabelled);
    await closeDetails(page);
    await page.keyboard.press("l");
    // The labels' control is in the DOM while Details is closed, so whether `l` pressed it is
    // read first, and only then whether Details is open on it.
    await expect(
      detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(one, {
          labels: relabelled,
          saving: false,
          words: CONTROL_NAME_WORDS,
        }),
      }),
      "l did not open Details at Edit labels"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(marginShell(page), "l did not open Details").toBeVisible();
    await page.keyboard.press("Escape");
    // The list of keys Keys opens names `l` by what it does.
    await closeDetails(page);
    await filterRow(page).getByRole("button", { exact: true, name: CONTROL_LABELS.keys }).click();
    const keyList = page.getByRole("dialog", { name: "Keyboard shortcuts" });
    await expect(keyList).toBeVisible();
    await expect(
      keyList.getByRole("listitem").filter({ hasText: "Edit labels" }).locator("kbd"),
      "the list of keys does not name l Edit labels"
    ).toHaveText(["l"]);
    await page.keyboard.press("Escape");
    await expect(keyList).toBeHidden();

    // (9) TWO's parent, from Add, then the priority it inherits.
    await reopen(two);
    await expect(detailsRow(page, PROPERTY_LABELS.parent)).toContainText(CONTROL_LABELS.none);
    await expect(detailsRow(page, PROPERTY_LABELS.parent).getByRole("button").first()).toHaveText(
      CONTROL_LABELS.set_parent
    );
    // TWO resolves to no repository, so its Repository row reads None, as an empty row does:
    // a button whose press draws the repository's box.
    await expect(
      detailsRow(page, PROPERTY_LABELS.repository).getByRole("button", {
        exact: true,
        name: repoTextControlName(two, { resolvedRepo: null, words: CONTROL_NAME_WORDS }),
      }),
      "TWO resolves to no repository, but its Repository row does not read None"
    ).toHaveText(CONTROL_LABELS.none);
    await addControl(page).click();
    // Add lists each property TWO has no value for, in `IssueAddMenu`'s order, and Assignee among
    // them: TWO has no assignee, and the header draws the assignee's control, which Add's Assignee
    // presses. Both facts are read as a reader and Dispatch give them, never through the lookup
    // Add makes itself: the control by its role and the name a reader hears (`assigneeTrigger`),
    // and TWO's assignee as Dispatch reads it. An Add that cannot find the control fails on its
    // menu, not on a guard of this row. The header is read once its heading is drawn.
    const twoStored = await getIssue(two);
    await expect(
      issuePage(page).getByRole("heading", { level: 1, name: twoStored.title })
    ).toBeVisible();
    const assignee = assigneeTrigger(page, two);
    await expect(assignee, "the header draws no assignee control for TWO").toBeVisible();
    expect(twoStored.assignee, "TWO has an assignee, so Add would list none").toBeNull();
    await expect(
      openMenu(page).getByRole("menuitem"),
      "the Add menu lists other than TWO's empty fields, in `IssueAddMenu`'s order"
    ).toHaveText([
      PROPERTY_LABELS.parent,
      PROPERTY_LABELS.assignee,
      PROPERTY_LABELS.labels,
      PROPERTY_LABELS.route,
      PROPERTY_LABELS.due_date,
      PROPERTY_LABELS.blocked_by,
      PROPERTY_LABELS.repository,
      PROPERTY_LABELS.components,
      PROPERTY_LABELS.advances,
    ]);
    // Add's Assignee closes Details, which covers the header's control on a phone, and two frames
    // on presses that control, which opens its list. Escape closes the list, picks nothing and
    // hands the focus back to the control.
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.assignee })
      .click();
    await expect(
      listOf(assignee),
      "Add's Assignee opened no list of the header's assignee control"
    ).toBeVisible();
    await expect(
      assignee,
      "the header's assignee control does not say its list is open"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(marginShell(page), "Add's Assignee left Details open").toBeHidden();
    await page.keyboard.press("Escape");
    await expect(listOf(assignee)).toHaveCount(0);
    // Reloaded: closing Details would refocus the assignee's trigger, whose search takes Shift+M.
    await reopen(two);
    await addControl(page).click();
    await openMenu(page)
      .getByRole("menuitem", { exact: true, name: PROPERTY_LABELS.parent })
      .click();
    // The editor and what it holds outlive a close and an open of Details.
    const parentBox = detailsRow(page, PROPERTY_LABELS.parent).getByLabel(PROPERTY_LABELS.parent, {
      exact: true,
    });
    await parentBox.fill(one);
    await closeDetails(page);
    await openDetails(page);
    await expect(parentBox, "closing Details threw the parent's draft away").toHaveValue(one);
    await detailsRow(page, PROPERTY_LABELS.parent)
      .getByRole("button", { name: CONTROL_LABELS.save_parent })
      .click();
    await expect.poll(async () => (await getIssue(two)).parent).toBe(one);
    await reopen(two);
    const parentRow = detailsRow(page, PROPERTY_LABELS.parent);
    await expect(parentRow.getByRole("button").first()).toHaveText(CONTROL_LABELS.edit_parent);
    await expect(parentRow.getByRole("link", { exact: true, name: one })).toBeVisible();
    const advancesRow = detailsRow(page, PROPERTY_LABELS.advances);
    await expect(advancesRow).toContainText(PRIORITY_TITLE);
    await expect(advancesRow).toContainText(CONTROL_LABELS.advances_inherited);
    // TWO's picker offers no row for the priority it inherits from ONE, once it has read the
    // priorities: that relation is ONE's to take off.
    await advancesRow.getByRole("button", { name: priorityTriggerName(two, false) }).click();
    await expect(priorityPicker(page)).toBeVisible();
    await expect(priorityPicker(page)).not.toContainText(ANSWER_LINES.loading_priorities);
    await expect(
      priorityPicker(page).getByRole("option", { name: PRIORITY_TITLE }),
      "TWO can remove the priority it inherits from ONE"
    ).toHaveCount(0);
    await page.keyboard.press("Escape");
    await expect(priorityPicker(page)).toHaveCount(0);
    // An editor open on TWO is not carried to the issue a link moves the page to.
    const routeRow = detailsRow(page, PROPERTY_LABELS.route);
    const routeBox = routeRow.getByLabel(PROPERTY_LABELS.route, { exact: true });
    await routeRow.getByRole("button", { name: "Messages default to no route" }).click();
    await expect(routeBox).toBeVisible();
    await page.evaluate(() => {
      (window as Window & { detailsStayed?: boolean }).detailsStayed = true;
    });
    await parentRow.getByRole("link", { exact: true, name: one }).click();
    await expect(page).toHaveURL(buildIssuePath({ key: one, kind: "issue" }));
    await issueRead(page);
    expect(
      await page.evaluate(() => (window as Window & { detailsStayed?: boolean }).detailsStayed),
      "the parent's link loaded the page rather than moving it"
    ).toBe(true);
    await openDetails(page);
    await expect(
      routeRow.getByRole("button", { name: "Messages default to role:architect" })
    ).toBeVisible();
    await expect(routeBox, `${one} opened with TWO's route editor`).toHaveCount(0);
    await reopen(two);

    // (10) TWO's route, and whether it reaches anyone.
    const noRoute = routeRow.getByRole("button", { name: "Messages default to no route" });
    await expect(noRoute).toHaveText(CONTROL_LABELS.none);
    await noRoute.click();
    await routeBox.fill("role:implementer");
    await routeRow.getByRole("button", { name: CONTROL_LABELS.save_route }).click();
    await expect.poll(async () => (await getIssue(two)).route).toBe("role:implementer");
    await reopen(two);
    await expect(
      routeRow.getByRole("button", {
        name: "Messages default to role:implementer",
      })
    ).toBeVisible();
    expect((await getIssue(two)).route_status, "a live session holds role:implementer").toBe(
      "no_holder"
    );
    await expect(page.getByTestId("issue-details-route-unreachable")).toHaveCount(1);
    // And a route that reaches someone draws no such marker: a live session takes the role.
    await setLiveSessions([{ roles: ["implementer"], session_id: PLANNER, title: PLANNER_TITLE }]);
    await expect
      .poll(async () => (await getIssue(two)).route_status, {
        message: "role:implementer does not reach the live session that holds it",
      })
      .toBe("live");
    await reopen(two);
    await expect(
      routeRow.getByRole("button", { name: "Messages default to role:implementer" })
    ).toBeVisible();
    await expect(
      page.getByTestId("issue-details-route-unreachable"),
      "Details says a route that reaches a live session reaches nobody"
    ).toHaveCount(0);

    // (11) TWO's blockers: a refused key keeps the editor open, then THREE.
    const blockedBy = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await blockedBy.getByRole("button", { name: blockedByControlName(two, 0) }).click();
    const keys = blockedBy.getByLabel(`Issues ${two} waits on`, { exact: true });
    await keys.fill(`${PROJECT}-9999`);
    await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
    await expect(blockedBy.getByRole("alert")).toHaveText(`There is no issue ${PROJECT}-9999.`);
    await expect(keys, "the refused list closed the editor").toBeVisible();
    await keys.fill(three);
    await blockedBy.getByRole("button", { name: CONTROL_LABELS.save_blocked_by }).click();
    await expect.poll(async () => (await getIssue(two)).blocked_by).toEqual([three]);
    await reopen(two);
    const blocker = detailsRow(page, PROPERTY_LABELS.blocked_by).getByRole("link", {
      exact: true,
      name: three,
    });
    await expect(blocker).toBeVisible();
    expect(
      Number(await blocker.evaluate((element) => getComputedStyle(element).fontWeight))
    ).toBeGreaterThanOrEqual(600);
    await expect(detailsRow(page, PROPERTY_LABELS.blocked_by)).toContainText(seeded.titles.three);

    // (12) THREE's priority, added and removed through the priorities' picker.
    await reopen(three);
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);
    await togglePriority(
      page,
      marginSlot(page).getByRole("button", { name: priorityTriggerName(three, true) }),
      PRIORITY_TITLE,
      true
    );
    await expect.poll(async () => (await getIssue(three)).advances?.length ?? 0).toBe(1);
    await reopen(three);
    const added = detailsRow(page, PROPERTY_LABELS.advances).getByRole("link");
    await expect(added).toHaveCount(1);
    await added.click();
    await expect(page).toHaveURL(`/priorities/${seeded.priorityId}`);
    await reopen(three);
    await togglePriority(
      page,
      detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
        name: priorityTriggerName(three, false),
      }),
      PRIORITY_TITLE,
      false
    );
    await expect.poll(async () => (await getIssue(three)).advances?.length ?? 0).toBe(0);
    await reopen(three);
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);

    // (13) Approval: its two controls where no request waits on alice, and bob's reason.
    await expect(detailsRow(page, PROPERTY_LABELS.approval)).toContainText(CHANGES_REASON);
    await reopen(one);
    const approval = detailsRow(page, PROPERTY_LABELS.approval);
    await expect(approval.getByRole("button", { exact: true, name: "Approve" })).toBeVisible();
    await approval.getByRole("button", { exact: true, name: "Request changes" }).click();
    await expect(page.getByRole("dialog")).toBeVisible();
    await page.keyboard.press("Escape");
    await expect(page.getByRole("dialog")).toHaveCount(0);
    await reopen(two);
    await expect(
      detailsRow(page, PROPERTY_LABELS.approval).getByRole("button", {
        name: /^(Approve|Request changes)$/,
      })
    ).toHaveCount(0);

    // (14) The claim, released.
    await reopen(one);
    await detailsRow(page, PROPERTY_LABELS.claim)
      .getByRole("button", { name: `Release the claim on ${one}` })
      .click();
    await expect.poll(async () => (await getIssue(one)).claim).toBeNull();
    await reopen(one);
    await expect(detailsRow(page, PROPERTY_LABELS.claim)).toContainText(CONTROL_LABELS.none);

    // (15) Every section opened on each load so far, and one closed is kept for the next issue.
    await reopen(two);
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "true"
    );
    await marginSectionDisclosure(page, "development").click();
    // A closed section keeps its rows on the page and hides them, so the reader sees none.
    await expect(detailsRow(page, PROPERTY_LABELS.repository)).toBeHidden();
    expect(
      await page.evaluate(() => localStorage.getItem("dispatch.issue.margin-sections:alice"))
    ).toBe("development");
    await reopen(one);
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    // A control elsewhere on the page that opens Details at a row of a closed section asks the
    // drawer for that row first (`useOpenDetailsAt`), and the section opens for it.
    await marginShell(page).evaluate(
      (aside, [event, row]) => aside.dispatchEvent(new CustomEvent(event, { detail: row })),
      [DETAILS_ROW_REQUEST_EVENT, "labels"] as const
    );
    await expect(
      marginSectionDisclosure(page, "development"),
      "a request for the Labels row left Development closed"
    ).toHaveAttribute("aria-expanded", "true");
    await expect(detailsRow(page, PROPERTY_LABELS.labels)).toBeVisible();
    await marginSectionDisclosure(page, "development").click();
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "false"
    );
    await marginSectionDisclosure(page, "development").click();
    await expect(marginSectionDisclosure(page, "development")).toHaveAttribute(
      "aria-expanded",
      "true"
    );

    // Last, a closed issue: `l` leaves Details shut, and Details offers nothing to write.
    await patchIssue(two, { status: "done" });
    await reopen(two);
    await closeDetails(page);
    await page.keyboard.press("l");
    await nextFrames(page);
    await expect(marginShell(page), "l opened Details on a closed issue").toBeHidden();
    await openDetails(page);
    // TWO has no label, so its control is named for adding one.
    await expect(
      detailsRow(page, PROPERTY_LABELS.labels).getByRole("button", {
        name: labelsControlName(two, { labels: [], saving: false, words: CONTROL_NAME_WORDS }),
      }),
      "a closed issue's labels can be edited"
    ).toBeDisabled();
    await expect(addControl(page), "a closed issue draws the add control").toHaveCount(0);
  });
});

/** The priority's line in Details: the Advances row while the issue advances a priority, and
 *  the control that adds one, beside Add, while it advances none. Both places carry the one test
 *  id, and Details draws one of them at a time. */
function priorityLine(page: Page): Locator {
  return marginSlot(page).getByTestId("issue-advances");
}

/** The list of the line's priorities' picker while it is open: portalled to the page's body, out
 *  of the line, and found there by its name, which no other control of the page carries. */
function priorityPicker(page: Page): Locator {
  return page.getByRole("listbox", { name: "Priorities options" });
}

/** The line's picker trigger in `scope` while a write of the line and the reads after it hold it:
 *  it then says "Saving priorities…" in place of its words, and is named by them, in either place
 *  the line stands (`savingPriorityTriggerName`). */
function heldPriorityTrigger(scope: Locator, key: string): Locator {
  return scope.getByRole("button", { name: savingPriorityTriggerName(key, CONTROL_NAME_WORDS) });
}

/**
 * Ticks the priority `title` in the priorities' picker whose trigger is `trigger`, or unticks it,
 * by the keyboard, and leaves it so where `ticks` says: Enter on the trigger opens the picker with
 * the focus in its search box, the title typed there leaves that priority's row alone in the list,
 * Enter toggles it, and Escape closes the picker, which gives the focus back to the trigger and
 * sends the line's one write (`IssuePriorityLine`).
 */
async function togglePriority(
  page: Page,
  trigger: Locator,
  title: string,
  ticks: boolean
): Promise<void> {
  await trigger.focus();
  await expect(trigger).toBeFocused();
  await page.keyboard.press("Enter");
  await expect(
    page.getByRole("combobox", { name: CONTROL_LABELS.priority_to_advance }),
    "the trigger's Enter opened no picker"
  ).toBeFocused();
  await page.keyboard.type(title);
  const option = priorityPicker(page).getByRole("option", { name: title });
  await expect(priorityPicker(page).getByRole("option")).toHaveCount(1);
  await expect(option).toHaveAttribute("aria-selected", String(!ticks));
  await page.keyboard.press("Enter");
  await expect(option).toHaveAttribute("aria-selected", String(ticks));
  await page.keyboard.press("Escape");
  await expect(priorityPicker(page), "Escape left the picker open").toHaveCount(0);
}

/** A priority the rows below create for themselves, beside the seed's own: the second one an
 *  issue advances, or the one its parent advances and it inherits. */
const SECOND_PRIORITY_TITLE = "Details hold a second priority";

/** What a row holds of the page's writes of one issue and of its reads of that issue after. */
interface HeldIssue {
  /** Resolves once the first write's answer has been handed to the page. */
  readonly landed: Promise<void>;
  /** How many reads of the issue are held. */
  readonly readsHeld: () => number;
  /** Lets every held read go, and resolves once one of them has answered the page. */
  readonly releaseReads: () => Promise<void>;
  /** Lets the held write go. */
  readonly releaseWrite: () => void;
  /** Resolves once the first write has left the page. */
  readonly writeOut: Promise<void>;
  /** How many writes of the issue the page has sent: one for each key a write goes under, so a
   *  write the page sends again under its own key, as it does after a long silence, is one. */
  readonly writes: () => number;
}

/**
 * Counts every write of the issue `key` the page sends (`PATCH /api/v1/issues/<key>`), holds
 * the first until `releaseWrite` where `holdWrite` is set, and holds every read of the issue the
 * page asks for once a write has gone on to Dispatch, until `releaseReads`: so a row sees the page
 * while the write is out, and between the write landing and the new read being drawn.
 */
async function holdIssue(page: Page, key: string, holdWrite: boolean): Promise<HeldIssue> {
  const path = `/api/v1/issues/${key}`;
  const writeKeys = new Set<string>();
  let readsHeld = 0;
  let holdingReads = false;
  const writeOut = Promise.withResolvers<void>();
  const writeGoes = Promise.withResolvers<void>();
  const landed = Promise.withResolvers<void>();
  const readsGo = Promise.withResolvers<void>();
  if (!holdWrite) writeGoes.resolve();
  await page.route(
    (url) => url.pathname === path,
    async (route) => {
      const request = route.request();
      if (request.method() === "PATCH") {
        writeKeys.add(request.headers()["idempotency-key"] ?? `unkeyed ${writeKeys.size}`);
        writeOut.resolve();
        await writeGoes.promise;
        // Held from before Dispatch takes the write: the issue's own event may ask for the read
        // before the write's answer reaches the page.
        holdingReads = true;
        await route.fulfill({ response: await route.fetch() });
        landed.resolve();
        return;
      }
      if (request.method() !== "GET" || !holdingReads) return route.fallback();
      readsHeld += 1;
      await readsGo.promise;
      // A read the page dropped meanwhile, as a later refresh of the same issue drops the one
      // before it, has nothing left to answer.
      await route.fallback().catch(() => undefined);
    }
  );
  return {
    landed: landed.promise,
    readsHeld: () => readsHeld,
    releaseReads: async () => {
      const answered = page.waitForResponse(
        (response) =>
          response.request().method() === "GET" && new URL(response.url()).pathname === path
      );
      readsGo.resolve();
      await answered;
    },
    releaseWrite: () => writeGoes.resolve(),
    writeOut: writeOut.promise,
    writes: () => writeKeys.size,
  };
}

/** Waits until the page has asked for a read of the issue after its write, and that read is
 *  held, then for the frames in which the page draws what it holds by then. */
async function readHeld(page: Page, issue: HeldIssue): Promise<void> {
  await expect
    .poll(() => issue.readsHeld(), { message: "the page read the issue no more after its write" })
    .toBeGreaterThan(0);
  await nextFrames(page);
}

/** The rule every row below holds at `moment`: one write of the issue sent, and the focus on
 *  the control or inside `region`, never on the page's body. */
async function expectFocusKept(
  page: Page,
  region: Locator,
  issue: HeldIssue,
  moment: string
): Promise<void> {
  await nextFrames(page);
  const focus = await region.evaluateAll((elements) => {
    const active = document.activeElement;
    if (active === null || active === document.body) return "the page's body";
    return elements.some((element) => element.contains(active))
      ? "kept"
      : active.outerHTML.slice(0, 160);
  });
  expect(
    { focus, writes: issue.writes() },
    `${moment}: the focus left the control's place, or other than one write went out`
  ).toEqual({ focus: "kept", writes: 1 });
}

/** The rule each priority's row holds after an Enter on `pressed` between the write landing and
 *  the new read being drawn: the press was refused, so `pressed` says it takes no press
 *  (`aria-disabled`) and the priorities' picker did not open. A trigger that took that Enter and
 *  opened its picker would send no write, so the writes alone cannot tell it from one that
 *  refused the press. */
async function expectPressRefused(page: Page, pressed: Locator, moment: string): Promise<void> {
  await nextFrames(page);
  await expect(
    priorityPicker(page),
    `${moment}: the press opened the priorities' picker`
  ).toHaveCount(0);
  await expect(pressed, `${moment}: the control pressed takes a press`).toHaveAttribute(
    "aria-disabled",
    "true"
  );
}

// A control of Details shared with the rest of the page keeps the focus where the reader pressed
// it while its write is out and until the new read is drawn, and a second press meanwhile sends
// nothing. Each row presses its control by keyboard and holds the write, presses Enter again
// while it is out, lets it land and holds the issue's read that follows, presses Enter again
// while that read is held, and lets it go: at each of the three it reads where the focus is and
// how many writes went out. The priority's rows act on ONE's Advances row, which stays drawn
// through the write, so what they read is the shared line's alone.
test.describe("the shared controls of Details keep the focus while their write lands", () => {
  test("Details' priority picker keeps the focus in the priority's line while a removal lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { one, parent } = seeded.keys;
      // ONE's parent advances a second priority, which ONE inherits, so the Advances row is
      // still drawn once ONE's own priority is removed.
      const inherited = await createPriority({ owner: "alice", title: SECOND_PRIORITY_TITLE });
      await patchIssue(parent, { advances: [inherited.id] });
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      const advances = detailsRow(page, PROPERTY_LABELS.advances);
      await expect(advances).toContainText(SECOND_PRIORITY_TITLE);
      await expect(advances.getByRole("link", { name: PRIORITY_TITLE })).toHaveCount(1);
      const trigger = advances.getByRole("button", { name: priorityTriggerName(one, false) });
      const issue = await holdIssue(page, one, true);
      await togglePriority(page, trigger, PRIORITY_TITLE, false);
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter while it is out"
      );
      issue.releaseWrite();
      await issue.landed;
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter between the removal landing and the new read"
      );
      await issue.releaseReads();
      await expect(advances.getByRole("link", { name: PRIORITY_TITLE })).toHaveCount(0);
      await expect(advances).toContainText(SECOND_PRIORITY_TITLE);
      await expectFocusKept(page, priorityLine(page), issue, "once the new read is drawn");
    });
  });

  test("Details' priority picker keeps the focus in the priority's line while an added priority lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { one } = seeded.keys;
      await createPriority({ owner: "alice", title: SECOND_PRIORITY_TITLE });
      await gotoIssue(page, `/issues/${one}/conversation`);
      await openDetails(page);
      const advances = detailsRow(page, PROPERTY_LABELS.advances);
      const trigger = advances.getByRole("button", { name: priorityTriggerName(one, false) });
      const issue = await holdIssue(page, one, true);
      // The one priority ONE does not advance yet.
      await togglePriority(page, trigger, SECOND_PRIORITY_TITLE, true);
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter while it is out"
      );
      issue.releaseWrite();
      await issue.landed;
      await readHeld(page, issue);
      await expect(
        heldPriorityTrigger(advances, one),
        "the picker's trigger lost the focus as its write landed"
      ).toBeFocused();
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        priorityLine(page),
        issue,
        "after a second Enter between the added priority landing and the new read"
      );
      await expectPressRefused(
        page,
        heldPriorityTrigger(advances, one),
        "after a second Enter between the added priority landing and the new read"
      );
      await issue.releaseReads();
      await expect(advances.getByRole("link")).toHaveCount(2);
      await expectFocusKept(page, priorityLine(page), issue, "once the new read is drawn");
      await expect(
        trigger,
        "once the new read is drawn, the focus is not on the picker's trigger"
      ).toBeFocused();
    });
  });

  test("Details' Blocked by Save keeps the focus in its row while the save is out and lands, and sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { three, two } = seeded.keys;
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const open = row.getByRole("button", { name: blockedByControlName(two, 0) });
      await open.focus();
      await page.keyboard.press("Enter");
      await expect(row.getByLabel(`Issues ${two} waits on`, { exact: true })).toBeFocused();
      await page.keyboard.type(three);
      const issue = await holdIssue(page, two, true);
      const save = row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by });
      await save.focus();
      await expect(save).toBeFocused();
      await page.keyboard.press("Enter");
      await issue.writeOut;
      await nextFrames(page);
      await page.keyboard.press("Enter");
      await expectFocusKept(page, row, issue, "after a second Enter while the save is out");
      issue.releaseWrite();
      await issue.landed;
      // The save's answer is drawn as it lands: TWO waits on THREE.
      await expect(row.getByRole("link", { exact: true, name: three })).toBeVisible();
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        row,
        issue,
        "after a second Enter between the save landing and the new read"
      );
      await issue.releaseReads();
      await expectFocusKept(page, row, issue, "once the new read is drawn");
    });
  });

  // SLOW(>=2s): it seeds 25 issues, 20 documents and an imported component model, signs in with
  // the new page on and loads the issue once, then holds the Blocked by save while it is out and
  // the issue's read after it, waiting out the page's frames at each of three focus readings.
  test("Details' Blocked by Cancel keeps the focus in its row while the save is out, and the save sends one write", async ({
    browser,
  }) => {
    test.setTimeout(120_000);
    await phase(browser, seedDetailsIssue, async (page, seeded) => {
      const { three, two } = seeded.keys;
      await gotoIssue(page, `/issues/${two}/conversation`);
      await openDetails(page);
      // The hold goes on before the edit starts: reads pass through it until the write it holds
      // goes on to Dispatch, and a route installed the moment before the Enter that sends the
      // write can let that write reach Dispatch unheld.
      const issue = await holdIssue(page, two, true);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const open = row.getByRole("button", { name: blockedByControlName(two, 0) });
      await open.focus();
      await page.keyboard.press("Enter");
      await expect(row.getByLabel(`Issues ${two} waits on`, { exact: true })).toBeFocused();
      await page.keyboard.type(three);
      // The box's Enter sends the list, so Save never held the focus as the save went out.
      await page.keyboard.press("Enter");
      await issue.writeOut;
      await nextFrames(page);
      const cancel = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
      await cancel.focus();
      await expect(cancel, "Cancel does not take the focus while the save is out").toBeFocused();
      await page.keyboard.press("Enter");
      await expectFocusKept(page, row, issue, "after Cancel's Enter while the save is out");
      issue.releaseWrite();
      await issue.landed;
      // The save's answer is drawn as it lands: TWO waits on THREE.
      await expect(row.getByRole("link", { exact: true, name: three })).toBeVisible();
      await readHeld(page, issue);
      await page.keyboard.press("Enter");
      await expectFocusKept(
        page,
        row,
        issue,
        "after a second Enter between the save landing and the new read"
      );
      await issue.releaseReads();
      await expectFocusKept(page, row, issue, "once the new read is drawn");
    });
  });
});

// The blocked-by editor's Save and Cancel are held while its save is out, never disabled, so the
// save keeps the focus in the editor until it lands, and the editor hands that focus back to the
// row's control as it closes (the two rows above). A focus on the page's body as it lands says
// only that a control went, not who took it. Here the reader moves to ONE's parent's link while
// the save is out, and the parent is then cleared in Dispatch: the page reads ONE again through
// its live feed, the link goes, and the focus falls to the body, where the save landing leaves
// it, scrolling nothing. An editor that took any focus on the body as it closed for the save's
// own would move it to the row's Edit. The body is read again two frames later, so a late move
// fails the row too. `@webkit` for Safari's press, which the `webkit` project lists, as the row
// below: the editor takes the focus that press walks to for the press's own, and this row shows,
// in WebKit too, that it takes none a live update left on the body.
// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, one load of ONE, and a save held open
// across a write made in Dispatch, which the page reads through its live feed.
test("a blocked-by save that lands after a live update took away the control the reader moved to leaves the focus on the body @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, parent, three, two } = seeded.keys;
    // Install the hold before the page loads. A PATCH sent past a late route can save
    // successfully without giving the test a chance to move focus before the save lands.
    const issue = await holdIssue(page, one, true);
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
    await row.getByRole("button", { name: blockedByControlName(one, 1) }).focus();
    await page.keyboard.press("Enter");
    const box = row.getByLabel(`Issues ${one} waits on`, { exact: true });
    await expect(box).toBeFocused();
    await expect(box).toHaveValue(three);
    await page.keyboard.press("End");
    await page.keyboard.type(` ${two}`);
    // The box's Enter sends the list, and the focus stays in the box as the save goes out.
    await page.keyboard.press("Enter");
    await expect.poll(issue.writes, { message: "the route did not hold the save" }).toBe(1);

    // While the save is out the reader moves to the parent's link, and the parent is cleared.
    await liveUpdateTakesTheParentLink(page, one, parent);
    const offsets = await scrollOffsets(page);
    const before = await offsets();

    issue.releaseWrite();
    // The save's answer is drawn as it lands: the editor closes, and ONE waits on TWO too.
    await expect(box, "the save landed and its editor is still open").toHaveCount(0);
    await expect(row.getByRole("link", { exact: true, name: two })).toBeVisible();
    await expectStillOnBody(page, offsets, before, "the save landed");
  });
});

/** Where Safari's press of `button` puts the focus (`safariPress`): on the closest element above
 *  the button with a `tabindex`, named `Details` where that is `details` and by its tag where it
 *  is another, and on the page's `body` where no element above the button has one. */
async function safariPressFocus(button: Locator, details: Locator): Promise<string> {
  const detailsBox = await details.elementHandle();
  return button.evaluate((element, box) => {
    const walked = element.parentElement?.closest("[tabindex]") ?? null;
    if (walked === null) return "body";
    return walked === box ? "Details" : walked.tagName.toLowerCase();
  }, detailsBox);
}

// Safari focuses no button a pointer press lands on: the press takes the focus out of the
// editor's box to the first element above the button that takes a mouse focus, and to the page's
// body where there is none. At 1440 px Details stands in the margin beside the page's main
// element, and nothing above the editor takes one, so the press leaves the focus on the body; on
// a phone Details is a sheet (`role="dialog"`, `tabindex="-1"`), so the press puts the focus on
// the sheet. Either way the focus is outside the editor as it closes under a press of Cancel, or
// of Save whose save then lands. Either press is still the reader's own act, and the editor hands
// the focus back to the row's control as it closes, as it does for a keyboard press, in every
// engine. Playwright's WebKit on Linux focuses the button pressed, so each press is made as Safari
// makes it (`safariPress`), and before each press of Cancel or Save the row asserts where the
// press puts the focus at that width, which `safariPress` checks the focus was on as its click
// began. `@webkit` for Safari's press, which the `webkit` project lists: the press is the row's
// own, so the row fails in every engine where the editor hands on only a focus inside it, and at
// 390 px where it hands on only one inside it or on the body.
// SLOW(>=2s): `seedDetailsIssue`'s issues and documents, and at each of two widths a load of TWO
// and two pressed rounds of the editor, one of them a save written and read back.
test("a pointer press of the blocked-by editor's Cancel, then of its Save, as Safari makes it, hands the focus back to the row's control at 1440 px and at 390 px @webkit", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one, three, two } = seeded.keys;
    // Each width's Save adds one issue to the list TWO waits on: THREE at 1440 px, where TWO
    // waits on none yet, and then ONE after it. Safari's press leaves the focus on the page's
    // body at 1440 px and puts it on Details' sheet at 390 px (`safariPressFocus`).
    const rounds = [
      { added: three, typed: three, waitsOn: 0, walksTo: "body", width: 1440 },
      { added: one, typed: ` ${one}`, waitsOn: 1, walksTo: "Details", width: 390 },
    ];
    for (const { added, typed, waitsOn, walksTo, width } of rounds) {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${two}/conversation`);
      // Below 768 px this opens Details as the phone's sheet.
      await openDetails(page);
      const row = detailsRow(page, PROPERTY_LABELS.blocked_by);
      const box = row.getByLabel(`Issues ${two} waits on`, { exact: true });
      const control = row.getByRole("button", { name: blockedByControlName(two, waitsOn) });

      // Cancel, pressed with the pointer.
      await safariPress(control);
      await expect(box).toBeFocused();
      const cancel = row.getByRole("button", { exact: true, name: CONTROL_LABELS.cancel });
      expect(
        await safariPressFocus(cancel, marginShell(page)),
        `at ${width} px Safari's press of Cancel puts the focus elsewhere than the row reads it`
      ).toBe(walksTo);
      await safariPress(cancel);
      await expect(
        box,
        `at ${width} px Cancel was pressed and the editor is still open`
      ).toHaveCount(0);
      await expect(
        control,
        `at ${width} px a pointer press of Cancel closed the editor and the focus did not go back to the row's control`
      ).toBeFocused();

      // Save, pressed with the pointer, whose save lands: TWO then waits on one issue more, and
      // the row's control is named for that many.
      await safariPress(control);
      await expect(box).toBeFocused();
      await page.keyboard.press("End");
      await page.keyboard.type(typed);
      const save = row.getByRole("button", { exact: true, name: CONTROL_LABELS.save_blocked_by });
      expect(
        await safariPressFocus(save, marginShell(page)),
        `at ${width} px Safari's press of Save puts the focus elsewhere than the row reads it`
      ).toBe(walksTo);
      await safariPress(save);
      await expect(box, `at ${width} px the save landed and its editor is still open`).toHaveCount(
        0
      );
      await expect(row.getByRole("link", { exact: true, name: added })).toBeVisible();
      await expect(
        row.getByRole("button", { name: blockedByControlName(two, waitsOn + 1) }),
        `at ${width} px a pointer press of Save closed the editor as its save landed and the focus did not go back to the row's control`
      ).toBeFocused();
    }
  });
});

// Details draws the priority's line in one of two places: beside Add while the issue advances
// none, and in the Advances row once it advances one. The first priority added and the last one
// removed move the line from one place to the other, and a focus the line still holds when it
// leaves moves with it, to the picker trigger of the other place - "Edit priorities" in the
// Advances row, the add control beside Add - rather than fall to the page's body with the line it
// left. Each of these two rows presses Enter again on the trigger it pressed while the issue's
// read after the write is held, which the trigger refuses, and reads, once the new read is drawn,
// that the focus is on the trigger of the line's new place, and the writes sent.
test("Details' Add a priority on an issue that advances none keeps the focus in Details' priority place once the line moves into the Advances row, and sends one write", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { three } = seeded.keys;
    await gotoIssue(page, `/issues/${three}/conversation`);
    await openDetails(page);
    const addPriority = priorityLine(page).getByRole("button", {
      name: priorityTriggerName(three, true),
    });
    const issue = await holdIssue(page, three, false);
    await togglePriority(page, addPriority, PRIORITY_TITLE, true);
    await issue.landed;
    await readHeld(page, issue);
    await expect(
      heldPriorityTrigger(priorityLine(page), three),
      "the add control lost the focus as its write landed"
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expectPressRefused(
      page,
      heldPriorityTrigger(priorityLine(page), three),
      "after a second Enter between the added priority landing and the new read"
    );
    await issue.releaseReads();
    // THREE advances the priority now, so its line is the Advances row.
    await expect(detailsRow(page, PROPERTY_LABELS.advances).getByRole("link")).toHaveCount(1);
    await expectFocusKept(
      page,
      priorityLine(page),
      issue,
      "once the new read moved the line into the Advances row"
    );
    await expect(
      detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
        name: priorityTriggerName(three, false),
      }),
      "once the new read moved the line into the Advances row, the focus is not on its picker trigger"
    ).toBeFocused();
  });
});

test("Details' priority picker's removal of an issue's last priority keeps the focus in Details' priority place once the line moves back beside Add, and sends one write", async ({
  browser,
}) => {
  test.setTimeout(120_000);
  await phase(browser, seedDetailsIssue, async (page, seeded) => {
    const { one } = seeded.keys;
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const trigger = detailsRow(page, PROPERTY_LABELS.advances).getByRole("button", {
      name: priorityTriggerName(one, false),
    });
    await expect(trigger).toHaveCount(1);
    const issue = await holdIssue(page, one, false);
    await togglePriority(page, trigger, PRIORITY_TITLE, false);
    await issue.landed;
    await readHeld(page, issue);
    await expect(
      heldPriorityTrigger(priorityLine(page), one),
      "the picker's trigger lost the focus as its write landed"
    ).toBeFocused();
    await page.keyboard.press("Enter");
    await expectPressRefused(
      page,
      heldPriorityTrigger(priorityLine(page), one),
      "after a second Enter between the removal landing and the new read"
    );
    await issue.releaseReads();
    // ONE advances nothing now, so its line is the control beside Add.
    await expect(detailsRow(page, PROPERTY_LABELS.advances)).toHaveCount(0);
    const addPriority = priorityLine(page).getByRole("button", {
      name: priorityTriggerName(one, true),
    });
    await expect(addPriority).toBeVisible();
    await expectFocusKept(
      page,
      priorityLine(page),
      issue,
      "once the new read moved the line back beside Add"
    );
    await expect(
      addPriority,
      "once the new read moved the line back beside Add, the focus is not on its add control"
    ).toBeFocused();
  });
});

// The Legion block of Details (dispatch://INFRA-4870/spec#b-r-block): its words, its place and
// its read, each state stored as the sampler stores it (`e2e/legion-state-seed.ts`).

/** The Legion block's words (`page-words.ts`). */
const LEGION = CONTROL_LABELS.legion;
/** The page's word for each Legion role. */
const ROLE = CONTROL_LABELS.collaborator_roles;

/** `text` as a regular expression that matches it as written. */
function literally(text: string): string {
  return text.replace(/[.*+?^${}()|[\]\\]/gu, "\\$&");
}

/** A line of the block that reads `words`, then a time the page did not write. */
function thenATime(words: string): RegExp {
  return new RegExp(`^${literally(words)} \\S`, "u");
}

/** A role's line of the block: the role's word, then its claim's word. */
function roleLine(role: keyof typeof ROLE, state: keyof typeof ROLE_STATE_WORDS): string {
  return `${ROLE[role]} ${ROLE_STATE_WORDS[state]}`;
}

// b-c-block. With the new page on and Details open, the block of its own above the history names
// ONE's phase and since when, each role with a claim with its word, "At work" and the time of the
// read, and holds no list of runs or handoffs, while the page's header holds no Legion words. A
// stored change moves its words with no reload, and TWO, which the daemon records nothing of,
// draws no block until the row stores one observation of it.
test("the Details panel holds the Legion block with the phase, every role and the place @phone", async ({
  browser,
}) => {
  test.setTimeout(180_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, two } = seeded.keys;
    await page.setViewportSize(viewportAt(test.info().project.name === "iphone" ? 390 : 1440));
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}`);
    await openDetails(page);
    const block = legionBlock(page);
    await expect(block, `Details holds no block named ${LEGION.heading}`).toBeVisible();
    const read = await getIssueLegion(one);
    if (read.state === null || read.read === null) throw new Error(`${one} read no Legion state`);

    // The phase and since when, every role with its word, the place and the read's time.
    const phaseLine = legionLine(page, "phase");
    await expect(phaseLine).toHaveText(
      thenATime(`${PHASE_WORDS.steps.implementing} ${LEGION.since}`)
    );
    await expect(phaseLine.locator("time")).toHaveAttribute("datetime", read.state.phase_since);
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "in_turn"),
      roleLine("planner", "paused"),
      roleLine("implementer", "in_turn"),
      roleLine("tester", "idle"),
    ]);
    await expect(legionLine(page, "place")).toHaveText(LEGION.at_work);
    const readLine = legionLine(page, "read");
    await expect(readLine).toHaveText(thenATime(LEGION.read_at));
    await expect(readLine.locator("time")).toHaveAttribute("datetime", read.read.at);
    await assertWholeInDetails(page, [block]);

    // No list of runs or handoffs: its one list is the roles', and the run Details lists is not
    // in it.
    await expect(marginSlot(page), `Details lists no run of ${one}`).toContainText(RUN_AGENT);
    await expect(block.getByRole("list")).toHaveCount(1);
    await expect(block, "the block draws a run").not.toContainText(RUN_AGENT);
    await expect(
      block.locator("[data-step-run], [data-history-item], [data-event-seq]")
    ).toHaveCount(0);

    // A block of its own, beside the history: in none of the three sections, directly above the
    // history, and with no control that folds it.
    await expect(
      marginSlot(page).locator('[data-margin-section] [data-testid="legion-block"]')
    ).toHaveCount(0);
    await expect(block.getByRole("button"), "the block holds a control").toHaveCount(0);
    expect(
      await block.evaluate((element) => element.nextElementSibling?.getAttribute("data-testid")),
      "the block does not stand directly above the history"
    ).toBe("issue-history");

    // The page's header holds no Legion words.
    const header = page.locator("[data-issue-header]");
    await expect(header).toHaveCount(1);
    for (const word of [
      LEGION.heading,
      PHASE_WORDS.steps.implementing,
      LEGION.at_work,
      ROLE_STATE_WORDS.in_turn,
      ROLE_STATE_WORDS.paused,
      LEGION.read_at,
    ]) {
      await expect(header, `the header says "${word}"`).not.toContainText(word);
    }

    // The implementer goes idle and ONE moves to testing: the words follow with no reload.
    await seedLegionState(one, {
      ...IMPLEMENTING,
      claims: { ...IMPLEMENTING.claims, implementer: "idle" },
      phase: "testing",
    });
    await expect(phaseLine).toHaveText(thenATime(`${PHASE_WORDS.steps.testing} ${LEGION.since}`), {
      timeout: 5_000,
    });
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "in_turn"),
      roleLine("planner", "paused"),
      roleLine("implementer", "idle"),
      roleLine("tester", "idle"),
    ]);
    await expect(block).not.toContainText(PHASE_WORDS.steps.implementing);

    // TWO, of which the daemon records nothing, draws no block once its read has answered, and
    // draws one as soon as one observation of it is stored.
    await gotoIssue(page, `/issues/${two}`);
    await openDetails(page);
    await expect
      .poll(() => live.answered.includes(two), { message: `${two}'s Legion read never answered` })
      .toBe(true);
    await expect(legionBlock(page), `${two}, which no daemon records, draws a block`).toHaveCount(
      0
    );
    await seedLegionState(two, { phase: "planning" });
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since_before}`),
      { timeout: 5_000 }
    );
  });
});

/** One state of the parent's "Words for the state" that the row of `b-c-states` stores on ONE,
 *  and what the block then draws: its phase's word, its place and wait line (none for null), and
 *  the address the wait links to, where it links. */
interface DrawnState {
  readonly what: string;
  readonly state: LegionStateSeed;
  readonly phase: string;
  readonly place: string | null;
  readonly link?: string;
}

/** A `waiting_on` member that holds markup: an image whose load fails runs its handler, which
 *  marks the window, and a bold `kind`. Drawn as markup, either is an element the row finds. */
const ASK_MARKUP = '<img data-wait-markup="ask" src="x" onerror="window.__legionWaitMarkup = 1">';
const KIND_MARKUP = '<b data-wait-markup="kind">ask</b>';

// b-c-states. Each state of the parent's "Words for the state" is stored on ONE in turn, and the
// block's place and wait line reads exactly its words, so the words of the state before are gone:
// the place in line, at work and in line at once, "Waits for", each wait on a person with the link
// it may draw and the members it draws as text, "Past review", "Not started", "Held" with no place
// word with and without a slot, an answered wait's place in line, a phase with none of these, no
// role in a turn, a failed read, "since before", the page's own read failing with its Retry, and
// no block for a `done` issue and for a project that names no daemon. The row reads Details on
// Conversation: Dashboard, the issue's first tab, holds a subscription of the issue's Legion state
// of its own (`DashboardTab.tsx`), so there Details shut still holds one, and the page's own read
// failing would never reach the block that opens again.
test("the Legion block names the place, the wait and a failed read in each state", async ({
  browser,
}) => {
  test.setTimeout(300_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one, quiet, two } = seeded.keys;
    const { askId, document } = seeded;
    const live = await routeLiveLegion(page);
    await gotoIssue(page, `/issues/${one}/conversation`);
    await openDetails(page);
    const block = legionBlock(page);
    const place = legionLine(page, "place");
    await expect(place).toHaveText(LEGION.at_work);

    /** The waiting line of `length` issues, ONE the `at`th of them. */
    const lineOf = (length: number, at: number) =>
      Array.from({ length }, (_, index) =>
        index === at - 1 ? one : `${LEGION_PROJECT}-${90 + index}`
      );
    const blockers = [`${LEGION_PROJECT}-71`, `${LEGION_PROJECT}-72`];
    const unlisted = "0193a6f2-2222-7000-8000-000000000009";
    const waits = (members: readonly (string | number)[]) =>
      `${LEGION.waits_on_person} ${members.join(" · ")}`;
    const states: readonly DrawnState[] = [
      {
        phase: PHASE_WORDS.steps.admitted,
        place: `3rd ${LEGION.place_of} 5 ${LEGION.in_line}`,
        state: { admission: { waiting: lineOf(5, 3) }, phase: "admitted" },
        what: "third of five in line",
      },
      {
        phase: PHASE_WORDS.steps.implementing,
        place: `${LEGION.at_work} · 2nd ${LEGION.place_of} 4 ${LEGION.in_line}`,
        state: { admission: { waiting: lineOf(4, 2) }, phase: "implementing", slot: 1 },
        what: "at work and in line at once",
      },
      {
        phase: PHASE_WORDS.steps.implementing,
        place: `${LEGION.waits_for} ${blockers.join(", ")}`,
        state: {
          admission: { blocked: [{ blockedBy: blockers, issue: one }] },
          phase: "implementing",
        },
        what: "waits for two blockers",
      },
      {
        link: buildIssuePath({ id: askId, key: one, kind: "ask" }),
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["ask", askId]),
        state: { phase: "awaiting_person", waitingOn: { ask: askId, kind: "ask" } },
        what: "a wait on an ask",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits([KIND_MARKUP, ASK_MARKUP]),
        state: { phase: "awaiting_person", waitingOn: { ask: ASK_MARKUP, kind: KIND_MARKUP } },
        what: "a wait whose ask and kind hold markup",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["ask", "../../settings"]),
        state: { phase: "awaiting_person", waitingOn: { ask: "../../settings", kind: "ask" } },
        what: "an ask that is no UUID",
      },
      {
        link: buildIssuePath({ key: one, kind: "artifact", slug: document.slug, version: 1 }),
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", document.id, 1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: document.id, gateVersion: 1, kind: "gate" },
        },
        what: "a design gate's wait",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", document.id, -1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: document.id, gateVersion: -1, kind: "gate" },
        },
        what: "a gate_version of -1",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["gate", unlisted, 1]),
        state: {
          phase: "awaiting_person",
          waitingOn: { artifactId: unlisted, gateVersion: 1, kind: "gate" },
        },
        what: "a gate on a document the issue's list does not hold",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: waits(["review", askId]),
        state: { phase: "awaiting_person", waitingOn: { ask: askId, kind: "review" } },
        what: "a wait on neither an ask nor a gate",
      },
      {
        phase: PHASE_WORDS.steps.accepting,
        place: LEGION.past_review,
        state: { phase: "accepting" },
        what: "accepting",
      },
      {
        phase: PHASE_WORDS.steps.admitted,
        place: LEGION.not_started,
        state: { phase: "admitted" },
        what: "admitted with nothing else",
      },
      { phase: PHASE_WORDS.held, place: null, state: { phase: "held" }, what: "held" },
      {
        phase: PHASE_WORDS.held,
        place: null,
        state: { admission: { waiting: lineOf(3, 2) }, phase: "held", slot: 2 },
        what: "held, keeping its slot",
      },
      {
        phase: PHASE_WORDS.awaiting_person,
        place: `4th ${LEGION.place_of} 6 ${LEGION.in_line}`,
        state: {
          admission: { waiting: lineOf(6, 4) },
          phase: "awaiting_person",
          slot: 0,
          waitingOn: {
            answeredAt: new Date().toISOString(),
            answeredBy: "ask",
            ask: askId,
            kind: "ask",
          },
        },
        what: "an answered wait",
      },
      {
        phase: PHASE_WORDS.steps.planning,
        place: null,
        state: { claims: { architect: "idle", planner: "idle" }, phase: "planning" },
        what: "a phase with none of these, and no role in a turn",
      },
    ];
    for (const { link, phase: phaseWord, place: words, state, what } of states) {
      await seedLegionState(one, state);
      await expect(legionLine(page, "phase"), what).toHaveText(
        thenATime(`${phaseWord} ${LEGION.since}`),
        { timeout: 5_000 }
      );
      if (words === null) {
        await expect(place, `${what} draws a place word`).toHaveCount(0, { timeout: 5_000 });
      } else {
        await expect(place, what).toHaveText(words, { timeout: 5_000 });
      }
      // A member of the wait is drawn as text: none became an element, and no handler ran.
      await expect(block.locator("[data-wait-markup]"), `${what} drew markup`).toHaveCount(0);
      expect(
        await page.evaluate(() => "__legionWaitMarkup" in window),
        `${what} ran a handler a member of the wait holds`
      ).toBe(false);
      if (link === undefined) {
        await expect(block.getByRole("link"), `${what} links`).toHaveCount(0);
      } else {
        await expect(place.getByRole("link")).toHaveAttribute("href", link);
        await place.getByRole("link").click();
        await expect(page, `${what}'s link`).toHaveURL(
          (url) => `${url.pathname}${url.search}` === link
        );
        await gotoIssue(page, `/issues/${one}/conversation`);
        await openDetails(page);
      }
    }
    await expect(block.getByRole("listitem")).toHaveText([
      roleLine("architect", "idle"),
      roleLine("planner", "idle"),
    ]);

    // The newest read failed: its time and "failed", the error text nowhere, the state stays.
    await seedLegionState(one, {
      claims: { architect: "idle", planner: "idle" },
      phase: "planning",
      read: { error: "dial tcp 127.0.0.1:9: connect: connection refused", ok: false },
    });
    const readLine = legionLine(page, "read");
    await expect(readLine).toHaveText(
      new RegExp(
        `^${literally(LEGION.read_failed.before)} \\S.* ${LEGION.read_failed.after}$`,
        "u"
      ),
      { timeout: 5_000 }
    );
    const failed = await getIssueLegion(one);
    await expect(readLine.locator("time")).toHaveAttribute("datetime", failed.read?.at ?? "");
    await expect(block, "the block draws the read's error text").not.toContainText("refused");
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since}`)
    );

    // The page's own read fails: the panel's error line with Retry, and Retry reads again.
    await closeDetails(page);
    live.refuse = true;
    await openDetails(page);
    await expect(block.getByRole("alert")).toHaveText(ANSWER_LINES.legion_unreadable);
    live.refuse = false;
    await block.getByRole("button", { exact: true, name: CONTROL_LABELS.retry }).click();
    await expect(block.getByRole("alert")).toHaveCount(0);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since}`)
    );

    // A `done` issue draws no block.
    await seedLegionState(one, { phase: "done" });
    await expect(block, "a done issue draws a block").toHaveCount(0, { timeout: 5_000 });

    // Dispatch did not see TWO's first phase start: "since before".
    await seedLegionState(two, { phase: "planning" });
    await gotoIssue(page, `/issues/${two}/conversation`);
    await openDetails(page);
    await expect(legionLine(page, "phase")).toHaveText(
      thenATime(`${PHASE_WORDS.steps.planning} ${LEGION.since_before}`)
    );

    // A project that names no daemon: its read answers, and no block is drawn.
    await gotoIssue(page, `/issues/${quiet}/conversation`);
    await openDetails(page);
    await expect
      .poll(() => live.answered.includes(quiet), {
        message: `${quiet}'s Legion read never answered`,
      })
      .toBe(true);
    await expect(legionBlock(page), "a project that names no daemon draws a block").toHaveCount(0);
  });
});

// b-c-shut. With Details shut, on a tab of the issue that is no Dashboard, the page subscribes no
// live view of ONE's Legion state and reads no `/legion`; opening Details subscribes it once
// through `legionIssueQuery`, whose snapshot comes over `/ws/live`, reads no `/legion` either, and
// shutting Details lets the subscription go.
test("the Legion block reads nothing while Details is shut", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedLegionBlock, async (page, seeded) => {
    const { one } = seeded.keys;
    const live = await routeLiveLegion(page);
    /** The round trip over the page's routed sockets that ends each absence window, routed before
     *  the page opens, as `live` is. */
    const socketRoundTrip = await routeSocketRoundTrips(page);
    const legionReads: string[] = [];
    page.on("request", (request) => {
      if (new URL(request.url()).pathname === `/api/v1/issues/${one}/legion`) {
        legionReads.push(request.url());
      }
    });
    const traffic = watchRequests(page);
    const subscriptions = () => live.subscribed.filter((issue) => issue === one).length;
    /** An absence window (`spendPageClock`), and then the socket round trip, which comes back only
     *  once every frame the page sent before the round-trip socket opened has reached `live`
     *  (`routeSocketRoundTrips`). */
    const spendAbsenceWindow = async (): Promise<void> => {
      await spendPageClock(
        page,
        2_000,
        () => traffic.settled(),
        true,
        "a read the page sent in the window never ended"
      );
      await socketRoundTrip();
    };
    await page.clock.install();
    await gotoIssue(page, `/issues/${one}/spec`);
    await expect
      .poll(() => traffic.settled(), { message: "the load's reads never ended" })
      .toBe(true);
    // An absence window: the claim is that nothing subscribes in it, so it is spent on the page's
    // clock, not polled for a subscription.
    await spendAbsenceWindow();
    expect(subscriptions(), "Details shut subscribed the issue's Legion state").toBe(0);
    expect(legionReads, "Details shut read the issue's Legion state").toEqual([]);

    await openDetails(page);
    await expect
      .poll(subscriptions, {
        message: "opening Details opened no live view of the issue's Legion state",
      })
      .toBe(1);
    await expect
      .poll(() => live.answered.includes(one), {
        message: "no snapshot of the issue's Legion state came over /ws/live",
      })
      .toBe(true);
    await expect(legionBlock(page)).toBeVisible();
    expect(subscriptions(), "open Details subscribed the issue's Legion state twice").toBe(1);
    expect(legionReads, "open Details read the issue's Legion state by its route").toEqual([]);

    await closeDetails(page);
    await expect
      .poll(() => live.unsubscribed.filter((issue) => issue === one).length, {
        message: "shutting Details kept the live view of the issue's Legion state",
      })
      .toBe(1);
    // An absence window after the close: nothing may subscribe again while Details stays shut.
    await spendAbsenceWindow();
    expect(subscriptions(), "Details shut subscribed the issue's Legion state again").toBe(1);
    expect(legionReads).toEqual([]);
  });
});

// WebKit: "A focused control taken away, itself or with a parent" in e2e/README.md (Firefox fires no `focusout` either, so the row runs in WebKit alone); see the module doc of `components/focus-place.ts`.
// SLOW(>=2s): Seeds 21 pins and waits for another device's unpin to replace the focused row with the held-back pin; see the module doc of `components/focus-place.ts`.
test("an Unpin in Details' Pinned that another device takes away, with no press of the reader's, gives the focus to no other pin's Unpin @webkit", async ({
  browser,
}) => {
  await phase(
    browser,
    async () => {
      await createProject({ key: "PINS", name: "Pins" });
      const issue = await createIssue({ project: "PINS", title: "Twenty-one pins" });
      const markers: string[] = [];
      for (let n = 1; n <= 21; n += 1) {
        const made = await createComment(issue.key, { body: `Pinned comment ${n}.` });
        markers.push(`pinned_items:comment:${made.id}`);
      }
      const state = (await getMyState("alice"))[issue.key];
      await putIssueState(
        issue.key,
        { dismissed: [...(state?.dismissed ?? []), ...markers], seq: (state?.seq ?? 0) + 1 },
        { login: "alice" }
      );
      return { key: issue.key, markers };
    },
    async (page, seeded) => {
      await gotoIssue(page, `/issues/${seeded.key}`);
      await openDetails(page);
      const pins = pinsList(page);
      const rows = pins.locator("li[data-pin]");
      await expect(rows).toHaveCount(20);
      const drawn = await rows.evaluateAll((items) =>
        items.map((item) => item.getAttribute("data-pin") ?? "")
      );
      const held = seeded.markers
        .map((marker) => marker.slice("pinned_items:".length))
        .filter((pin) => !drawn.includes(pin));
      expect(held, "the first page did not hold back exactly one pin").toHaveLength(1);
      const reader = drawn[1] ?? "";
      const next = held[0] ?? "";
      const readerRow = pins.locator(`li[data-pin="${reader}"]`);
      const unpin = readerRow.getByRole("button", { exact: true, name: CONTROL_LABELS.unpin });
      await unpin.focus();
      await expect(unpin).toBeFocused();
      const offsets = await scrollOffsets(page);
      const before = await offsets();

      const now = (await getMyState("alice"))[seeded.key];
      await putIssueState(
        seeded.key,
        {
          dismissed: (now?.dismissed ?? []).filter((marker) => marker !== `pinned_items:${reader}`),
          seq: (now?.seq ?? 0) + 1,
        },
        { login: "alice" }
      );
      await expect(readerRow).toHaveCount(0);
      await expect(pins.locator(`li[data-pin="${next}"]`)).toHaveCount(1);
      await expectStillOnBody(
        page,
        offsets,
        before,
        "another device unpinned the pin whose Unpin held the focus"
      );
    }
  );
});

// @webkit: Exercises "Delayed margin disclosures" in README.md's Playwright configuration.
// Holds Details' comments through a Close and a Tab, then reads the closed drawer and focus;
// see the module doc of `components/focus-place.ts`.
// SLOW(>=2s): seeds an anchored comment, holds its read through a reader act, then waits for the load to settle.
test("a marked card that reaches Details after the reader's first act leaves Details closed and preserves the focus @webkit", async ({
  browser,
}) => {
  await createProject({ key: "CORE", name: "Core" });
  const { key } = await createIssue({
    project: "CORE",
    spec: ":::requirement{#r1}\nThe list merges routes by last activity.\n:::\n",
    title: "A card that lands late",
  });
  const comment = await createComment(key, {
    anchor: { artifact: "spec", quote: "merges routes by last activity" },
    body: "A card beside the spec's words.",
  });
  const alice = await asUser(browser, "alice");
  const released = Promise.withResolvers<void>();
  try {
    await withIssuePage(alice, "alice");
    const page = await alice.newPage();
    await page.setViewportSize({ height: 900, width: 1440 });
    const traffic = watchApiRequests(page);
    const commentsRead = `/api/v1/issues/${key}/comments`;
    let held = 0;
    await page.route(
      (url) => url.pathname === commentsRead,
      async (route) => {
        if (route.request().method() === "GET") {
          held += 1;
          await released.promise;
        }
        await route.continue();
      }
    );
    await gotoIssue(page, `${presetPath(key, "spec")}?mark=${comment.id}`);
    await expect.poll(() => held, { message: "the comments read was not held" }).toBeGreaterThan(0);
    await expect(marginShell(page)).toHaveAttribute("aria-label", CONTROL_LABELS.details);
    await nextFrames(page);
    const initiallyOpen = await settledValue("Details while its comments read is held", () =>
      marginShell(page).isVisible()
    );
    if (initiallyOpen) await closeDetails(page);
    await expect(marginShell(page), "the reader left Details open").toBeHidden();
    const skip = page.getByRole("link", { exact: true, name: "Skip to content" });
    await skip.focus();
    await expect(skip).toBeFocused();
    await page.keyboard.press("Tab");
    const placed = page.getByRole("link", { exact: true, name: "Dispatch" });
    await expect(placed, "Tab did not reach the rail's Dispatch link").toBeFocused();
    const offsets = await scrollOffsets(page);
    const before = await offsets();
    const answered = page.waitForResponse(
      (response) =>
        new URL(response.url()).pathname === commentsRead && response.request().method() === "GET"
    );
    released.resolve();
    const response = await answered;
    expect(response.ok(), `the comments read answered ${response.status()}`).toBe(true);
    const comments: unknown = await response.json();
    if (Array.isArray(comments)) {
      expect(comments).toEqual(
        expect.arrayContaining([expect.objectContaining({ id: comment.id })])
      );
    } else {
      expect(comments).toEqual(
        expect.objectContaining({
          threads: expect.arrayContaining([
            expect.objectContaining({ comment: expect.objectContaining({ id: comment.id }) }),
          ]),
        })
      );
    }
    await expectQueriesSettled(page, traffic, () => expect(placed).toBeFocused());
    await nextFrames(page);
    await expect(placed, "the late card took the reader's focus").toBeFocused();
    await expect(marginShell(page), "the late card reopened Details").toBeHidden();
    await nextFrames(page);
    await expect(placed, "the late card took the focus a frame later").toBeFocused();
    expect(await offsets(), "the late card scrolled the page").toEqual(before);
  } finally {
    released.resolve();
    await alice.close();
  }
});
