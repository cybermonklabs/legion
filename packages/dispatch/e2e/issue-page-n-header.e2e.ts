/** the rows write `pull_request_heads` rows into the database and read the issue the server
 *  builds from them, and time the header on a copy the server's block index has taken in */

/*
 * Two rows of part N (dispatch://INFRA-3940), moved for piece 2 (dispatch://INFRA-6229):
 * the header links the issue's pull request, and the title block draws its lower line from the
 * first pixel scrolled. Both read the new issue page (`withIssuePage`).
 */

import { STATE_LINES } from "../web/src/features/issue-page/page-words";
import { getIssue, patchIssue, requestApproval } from "./api";
import { filterRow, gotoIssue, phase } from "./issue-page";
import { DESKTOP, expectOpeningLanded, focusThePage } from "./issue-page-g";
import { withIssuePage } from "./issue-page-option";
import {
  AROUND_THE_TITLE_AT_390,
  expectHeaderDrawn,
  TWENTY_LABELS as HEADER_LABELS,
  IPHONE_13,
  issueHeader,
  lineOrder,
  MEASURED_TITLE,
  PULL_REQUEST_AT_390,
  propertiesLine,
  seedHeader,
  stickyReading,
  viewportAt,
} from "./issue-page-p";
import { sql } from "./psql";
import { PULL_REQUEST_REPOSITORY, writePullRequestHead } from "./pull-request-heads";
import { settledValue } from "./settled";
import { test as dispatchTest, expect, type Page } from "./test";
import { assertWhole } from "./unclipped";

/** e2e/test.ts's `test`, whose own context - the `page` a row takes - has the new page turned on
 *  for the login it signs in (`withIssuePage`): each row of this file reads the new page. */
const test = dispatchTest.extend({
  context: async ({ context, signedIn }, use) => {
    if (signedIn !== false) await withIssuePage(context, signedIn);
    await use(context);
  },
});

const SELECTORS = {
  /** The whole filter row: the five controls or the one control, Outline, and the small
   *  controls at its right end (`IssuePresets.tsx`). */
  filterRow: "[data-filter-row]",
  /** The part of the identity block that stays at the top of the screen from 761 px up: the
   *  key's row and the title (`IssueHeader.tsx`). */
  identityBand: "[data-identity-block]",
  identityBlock: "header[data-issue-header]",
  issuePage: "[data-issue-page]",
} as const;

/** The header's size: the height from the top of the identity block to the top of the filter
 *  row, the lines of text and control values drawn between the two, each as the words it holds,
 *  left to right, and the title's own box among them. */
interface HeaderSize {
  readonly height: number;
  readonly lines: readonly string[];
  /** The title's height and the lines it wraps to, which the limit at 390 px leaves out: the
   *  header draws the title whole there, however long it is (the design's 11.1 row 2). */
  readonly title: { readonly height: number; readonly lines: number };
  /** Whether the header draws the pull request under the title, as it does at 760 px and below
   *  while the issue has one (the design's 11.1, "Order"). */
  readonly pull: boolean;
}

/** The limit on the header at `width`: root R13's 3 lines and 130 px at 1440 px (R22 repeats it
 *  for the pull request's link), and at 390 px what the design draws around the whole title,
 *  `AROUND_THE_TITLE_AT_390`, with `PULL_REQUEST_AT_390` besides where the issue draws a pull
 *  request under it, since 11.7 rewrites R13's bound there ("the header holds the tree, the
 *  whole title and one line of state, so a long title makes it taller"). None at any other
 *  width. */
function headerLimit(
  width: number,
  pull: boolean
): { readonly height: number; readonly lines: number } | undefined {
  if (width === 1440) return { height: 130, lines: 3 };
  if (width !== 390) return undefined;
  if (!pull) return AROUND_THE_TITLE_AT_390;
  return {
    height: AROUND_THE_TITLE_AT_390.height + PULL_REQUEST_AT_390.height,
    lines: AROUND_THE_TITLE_AT_390.lines + PULL_REQUEST_AT_390.lines,
  };
}

/**
 * The header as it is drawn now, with the page at its top: the lines are those of the text nodes
 * and the controls' values that stand between the top of the identity block and the top of the
 * filter row, each text that wraps counted line by line, and a line is every piece whose top
 * lies above the lowest bottom of the pieces gathered into it. Text laid out unseen (hidden,
 * transparent, or a clipped box a pixel wide or high) is left out, as are the options of a
 * select, which stand in the list and are drawn as its value. Null where the page draws no
 * header or no filter row.
 */
function headerSize(page: Page): Promise<HeaderSize | null> {
  return page.evaluate((selectors) => {
    window.scrollTo(0, 0);
    const header = document.querySelector(`${selectors.issuePage} ${selectors.identityBlock}`);
    const band = header?.querySelector(selectors.identityBand) ?? null;
    const row = document.querySelector(`${selectors.issuePage} ${selectors.filterRow}`);
    if (header === null || band === null || row === null) return null;
    const top = band.getBoundingClientRect().top;
    const bottom = row.getBoundingClientRect().top;
    const inBand = (box: DOMRect): boolean =>
      box.width > 0 && box.height > 0 && box.bottom > top && box.top < bottom;
    const drawn = (element: Element): boolean => {
      for (let at: Element | null = element; at !== null; at = at.parentElement) {
        const style = getComputedStyle(at);
        if (style.visibility !== "visible" || style.opacity === "0") return false;
        const box = at.getBoundingClientRect();
        if (style.overflow !== "visible" && (box.width <= 1 || box.height <= 1)) return false;
      }
      return true;
    };
    const pieces: { bottom: number; left: number; text: string; top: number }[] = [];
    const range = document.createRange();
    const walker = document.createTreeWalker(header, NodeFilter.SHOW_TEXT);
    for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
      const content = node.textContent ?? "";
      const element = node.parentElement;
      if (content.trim() === "" || element === null || element.closest("select") !== null) continue;
      range.selectNodeContents(node);
      const boxes = [...range.getClientRects()].filter(inBand);
      if (boxes.length === 0 || !drawn(element)) continue;
      // A text that wraps is one box per line: each line is given the characters drawn in it.
      const words = boxes.length === 1 ? [content] : boxes.map(() => "");
      for (let at = 0; boxes.length > 1 && at < content.length; at += 1) {
        range.setStart(node, at);
        range.setEnd(node, at + 1);
        const glyph = range.getClientRects()[0];
        if (glyph === undefined) continue;
        const line = boxes.findIndex(
          (box) => glyph.top >= box.top - 1 && glyph.bottom <= box.bottom + 1
        );
        if (line >= 0) words[line] += content[at];
      }
      boxes.forEach((box, line) => {
        const text = (words[line] ?? "").replace(/\s+/g, " ").trim();
        pieces.push({ bottom: box.bottom, left: box.left, text, top: box.top });
      });
    }
    for (const control of header.querySelectorAll("select, input:not([type='hidden']), textarea")) {
      const box = control.getBoundingClientRect();
      if (!inBand(box) || !drawn(control)) continue;
      const size = Number.parseFloat(getComputedStyle(control).fontSize);
      const middle = (box.top + box.bottom) / 2;
      const text =
        control instanceof HTMLSelectElement
          ? (control.selectedOptions[0]?.textContent ?? "").trim()
          : (control as HTMLInputElement).value;
      pieces.push({ bottom: middle + size / 2, left: box.left, text, top: middle - size / 2 });
    }
    pieces.sort((a, b) => a.top - b.top);
    const lines: (typeof pieces)[] = [];
    let lineBottom = Number.NEGATIVE_INFINITY;
    for (const piece of pieces) {
      const line = lines.at(-1);
      if (line !== undefined && piece.top < lineBottom - 1) {
        line.push(piece);
        lineBottom = Math.max(lineBottom, piece.bottom);
      } else {
        lines.push([piece]);
        lineBottom = piece.bottom;
      }
    }
    // The title's own box, and the lines it wraps to: a range over the heading's words gives
    // one rectangle per line. The pull request's own line under the title is drawn only while
    // the issue has one.
    const heading = header.querySelector("h1");
    const headingRange = document.createRange();
    if (heading !== null) headingRange.selectNodeContents(heading);
    const pullLine = header.querySelector('[data-testid="issue-pull-line"]');
    return {
      height: bottom - top,
      pull: pullLine !== null && pullLine.getBoundingClientRect().height > 0,
      lines: lines.map((line) =>
        line
          .sort((a, b) => a.left - b.left)
          .map((piece) => piece.text)
          .join(" ")
      ),
      title: {
        height: heading?.getBoundingClientRect().height ?? 0,
        lines:
          heading === null
            ? 0
            : [...headingRange.getClientRects()].filter((box) => box.width > 1 && box.height > 1)
                .length,
      },
    };
  }, SELECTORS);
}

// c-header-labels (R21, decision 500 (3), the plan's g24) read the header's own labels: how long
// its reading of which chips its line holds took on a cold load, and that a box the fit moves on
// to the count's line draws no chip it hides. The design takes the labels out of the header -
// 11.7: "R13 holds the labels in the header's one properties line. Here they are in the
// sidebar" - so the header draws no labels box, makes no `issue-header-labels` measure and has
// no fit to read. Both rows go with it (rule 3): what the sidebar's Labels group draws, 10 of
// them and then "+N", is read in `issue-page-h.e2e.ts`'s "every property with a value is
// visible in Details at every width".

/** The header as it is drawn at `width`, read with the page at its top, and what it took, in the
 *  run's annotations and its output. `where` names the seed. At 390 px the title is drawn whole,
 *  so the reading counts all of it. */
async function readHeader(page: Page, width: number, where: string): Promise<HeaderSize> {
  await expect(filterRow(page), `the page draws no view row ${where}`).toBeVisible();
  // The view row waited for above is drawn after the header and under it, so both are in the page
  // by now and a null reading only throws.
  const reading = await headerSize(page);
  if (reading === null) throw new Error(`the page draws no header or no view row ${where}`);
  const description = `${where} at ${width} px: ${reading.lines.length} lines, ${reading.height.toFixed(1)} px`;
  console.log(`header ${description}: ${JSON.stringify(reading.lines)}`);
  test.info().annotations.push({ description, type: "header" });
  if (width === IPHONE_13.width) {
    await assertWhole(issueHeader(page).getByRole("heading", { level: 1 }));
  }
  return reading;
}

/** `reading` against the limit on the header at `width`, soft so that one run reports every
 *  width and seed, with the lines it counted in the message. At 390 px the limit is on what the
 *  header draws around the title (`AROUND_THE_TITLE_AT_390` of `e2e/issue-page-p.ts`), so the
 *  title's own lines and height are taken off the reading: the design draws the title whole
 *  there however long it is, and the 115-character title's four lines are no part of the bound
 *  (the design's 11.7, which rewrites root R13's 6 lines and 180 px: "the header holds the tree,
 *  the whole title and one line of state, so a long title makes it taller"). */
function expectHeaderWithinItsLimit(reading: HeaderSize, width: number, where: string): void {
  const limit = headerLimit(width, reading.pull);
  if (limit === undefined) throw new Error(`no limit on the header at ${width} px`);
  const aroundTheTitle = width === IPHONE_13.width;
  const height = reading.height - (aroundTheTitle ? reading.title.height : 0);
  const lines = reading.lines.length - (aroundTheTitle ? reading.title.lines : 0);
  const what = aroundTheTitle ? "around its title" : "in all";
  const drawnAs = `${reading.lines.length} lines, ${reading.height.toFixed(1)} px, of which ${lines} lines and ${height.toFixed(1)} px ${what}`;
  expect
    .soft(
      lines,
      `the header takes ${drawnAs} ${where} at ${width} px: ${JSON.stringify(reading.lines)}`
    )
    .toBeLessThanOrEqual(limit.lines);
  expect
    .soft(height, `the header takes ${drawnAs} ${where} at ${width} px`)
    .toBeLessThanOrEqual(limit.height);
}

/** The header with the link against the same header without it: from 761 px up the link takes no
 *  line and no pixel of the header's height, since it stands in the state line the header draws
 *  anyway. At 760 px and below the design draws it in the line under the title (11.1, "Order"),
 *  so there it takes that line and no more than `PULL_REQUEST_AT_390`, the room the design
 *  leaves for it. */
function expectLinkAddsNothing(
  reading: HeaderSize,
  without: HeaderSize,
  width: number,
  where: string
): void {
  const lines = reading.lines.length - without.lines.length;
  const height = reading.height - without.height;
  const room = width > 760 ? { height: 0, lines: 0 } : PULL_REQUEST_AT_390;
  expect
    .soft(lines, `the link adds ${lines} lines to the header ${where} at ${width} px`)
    .toBeLessThanOrEqual(room.lines);
  expect
    .soft(height, `the link adds ${height.toFixed(1)} px to the header ${where} at ${width} px`)
    .toBeLessThanOrEqual(room.height);
}

// c-pull-request-link (R22): the header draws the issue's pull request as one link, with its
// repository and number, its title, its state and its checks (the design's 11.1 row 5, and
// Part 5, 21.2 rule 5: "A pull request is its state mark, repository and number, and title, as
// one link"), and keeps the header's sizes: root R13's 3 lines and 130 px at 1440 px, and at
// 390 px what the design draws around the whole title (`AROUND_THE_TITLE_AT_390`, the design's
// 11.7). The title, the state and the checks come from the live GitHub read, which this
// harness serves for no repository, so the link draws the repository and the number and says
// the rest is unreadable (`STATE_LINES.github_unreadable`), the design's own state "a pull
// request whose state GitHub has not sent yet" (18.1). The assignee it once stood after is in
// the sidebar's People group now (11.7), so the line's order is read against the priority
// before it and the count after it; at 760 px and below the link stands in the line under the
// title, with the status, the priority and the count before it (11.1, "Order").
// The harness runs with NATS off and serves no
// webhook, so
// the row writes the `pull_request_heads` rows an issue's pull requests would have left, an open
// one and a newer merged one, and reads the answer of `GET /api/v1/issues/{key}` as the server
// gives it. An issue with none carries no `pull_request` and draws no link. The row reads the
// plain seed at each width without the link and with it. Then it reads the header with the
// 115-character title and 20 labels without the link and with it, twice: with only the two
// questions waiting on the reader, where the line of the count has the
// least room left, and with an approval request waiting too, the worst header. Each is at 1440 px
// inside R13's sizes and at 390 px inside `AROUND_THE_TITLE_AT_390`, and the link takes no line
// and
// no pixel of the header the issue draws without it. A pass does not show a state change while
// the page stays open (the field comes with the issue's read).
// SLOW(>=2s): 14.1 s on chromium and 8.2 s on iphone (one worker, the pod): a project and
// the header's seed, four pull request rows written and deleted, a title, 20 labels and an
// approval request written, and six loads at each width: the plain seed and both long-title
// seeds, each read for its header's size without the link and with it.
test("the header links the issue's pull request @phone", async ({ browser }) => {
  test.setTimeout(180_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    const desktopProject = test.info().project.name !== "iphone";
    const widths = desktopProject ? [DESKTOP.width, IPHONE_13.width] : [IPHONE_13.width];
    const openUrl = `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/101`;
    const mergedUrl = `https://github.com/${PULL_REQUEST_REPOSITORY}/pull/102`;
    /** The header's one pull request link (`HeaderPullRequest`), wherever the width draws it:
     *  in the state line from 761 px up and in the line under the title at 760 px and below
     *  (11.1, "Order"). The "+N more" beside it points at the sidebar's Code group and is no
     *  pull request link of its own. */
    const link = () => issueHeader(page).locator('[data-header-pull-request] a[href^="https://"]');
    const loadAt = async (width: number) => {
      await page.setViewportSize(viewportAt(width));
      await gotoIssue(page, `/issues/${seeded.key}`);
      await expectHeaderDrawn(page);
    };
    /** The parts of the header's state line in the order it draws them: the status, the link
     *  where the width keeps it on that line, and the count. */
    const lineParts = () =>
      lineOrder(page, [
        { name: "status", selector: "[data-header-status]" },
        { name: "pull request", selector: "[data-header-pull-request]" },
        { name: "count", selector: '[data-testid="issue-whose-turn"]' },
      ]);
    /** Reads the header's link as the open pull request, in the line the width draws it in, at
     *  each width, and hands the header's size to `judge`. */
    const expectOpenLinked = async (
      where: string,
      judge: (reading: HeaderSize, width: number) => void
    ) => {
      for (const width of widths) {
        await loadAt(width);
        await expect(link(), "the header draws no pull request link").toHaveCount(1);
        await expect(link(), "the header's link names another pull request").toHaveAttribute(
          "href",
          openUrl
        );
        await expect(link(), "the header's link says no repository or no number").toHaveText(
          `${PULL_REQUEST_REPOSITORY}#101${STATE_LINES.github_unreadable}`
        );
        // From 761 px up the state line is one line and holds the link between the status and
        // the count. At 760 px and below the state line holds the status, the priority and the
        // count, and the link stands in the line under the title, which carries its own test id
        // (`IssuePropertiesRow`'s `pull` part; the design's 11.1, "Order").
        if (width > 760) {
          expect(await lineParts(), "the link is not between the status and the count").toEqual([
            "status",
            "pull request",
            "count",
          ]);
        } else {
          expect(await lineParts(), `the state line holds the link itself at ${width} px`).toEqual([
            "status",
            "count",
          ]);
          await expect(
            issueHeader(page).getByTestId("issue-pull-line").locator("[data-header-pull-request]"),
            "the link does not stand in the line under the title"
          ).toHaveCount(1);
        }
        judge(await readHeader(page, width, where), width);
      }
    };
    /** Reads the header of `where`, which has the 115-character title, at each width with no pull
     *  request and then with the open one: each inside its limit, and the link taking no line
     *  and no pixel of the header drawn without it. The pull request is deleted after. */
    const expectLinkAddsNothingOn = async (where: string) => {
      const without = new Map<number, HeaderSize>();
      for (const width of widths) {
        await loadAt(width);
        await expect(issueHeader(page)).toContainText(MEASURED_TITLE);
        await expect(link(), "an issue with no pull request draws a link").toHaveCount(0);
        const reading = await readHeader(page, width, `${where}, no pull request`);
        without.set(width, reading);
        expectHeaderWithinItsLimit(reading, width, `${where}, no pull request`);
      }
      await writePullRequestHead({
        event: "2026-11-10T10:00:00Z",
        issue: seeded.key,
        number: 101,
        state: "open",
        url: openUrl,
      });
      await expectOpenLinked(`${where}, and a pull request`, (reading, width) => {
        const bare = without.get(width);
        if (bare === undefined)
          throw new Error(`no reading of the header without the link at ${width} px`);
        expectHeaderWithinItsLimit(reading, width, `${where}, and a pull request`);
        expectLinkAddsNothing(reading, bare, width, where);
      });
      await sql(`DELETE FROM pull_request_heads WHERE issue_key = '${seeded.key}'`);
    };

    // An issue that holds no pull request carries no field, and draws no link.
    expect(
      Object.hasOwn(await getIssue(seeded.key), "pull_request"),
      "an issue with no pull request carries a pull_request"
    ).toBe(false);
    const without = new Map<number, HeaderSize>();
    for (const width of widths) {
      await loadAt(width);
      await expect(link(), "an issue with no pull request draws a link").toHaveCount(0);
      const reading = await readHeader(page, width, "on the seeded issue, no pull request");
      without.set(width, reading);
      expectHeaderWithinItsLimit(reading, width, "on the seeded issue, no pull request");
    }

    // An open pull request and a newer merged one: the server names the open one, and the header
    // links it.
    await writePullRequestHead({
      event: "2026-11-10T10:00:00Z",
      issue: seeded.key,
      number: 101,
      state: "open",
      url: openUrl,
    });
    await writePullRequestHead({
      event: "2026-11-12T10:00:00Z",
      issue: seeded.key,
      number: 102,
      state: "merged",
      url: mergedUrl,
    });
    expect(
      (await getIssue(seeded.key)).pull_request,
      "the issue names another pull request"
    ).toEqual({ number: 101, repo: PULL_REQUEST_REPOSITORY, state: "open", url: openUrl });
    const seededIssue = "on the seeded issue";
    await expectOpenLinked(seededIssue, (reading, width) => {
      const bare = without.get(width);
      if (bare === undefined)
        throw new Error(`no reading of the header without the link at ${width} px`);
      expectHeaderWithinItsLimit(reading, width, seededIssue);
      expectLinkAddsNothing(reading, bare, width, seededIssue);
    });

    // The pull requests gone, the field and the link go with them.
    await sql(`DELETE FROM pull_request_heads WHERE issue_key = '${seeded.key}'`);
    expect(
      Object.hasOwn(await getIssue(seeded.key), "pull_request"),
      "the issue still carries a pull_request"
    ).toBe(false);

    // The 115-character title and 20 labels, with only the two questions waiting on the reader:
    // the line that holds the count holds the labels and their count too, with the least room
    // left of any line of the header.
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS], title: MEASURED_TITLE });
    await expectLinkAddsNothingOn("with the longest title and 20 labels, no request");
    // The worst header: the same, and an approval request waiting on the reader.
    await requestApproval(seeded.specArtifactId, { summary: "Read it back." });
    await expectLinkAddsNothingOn("with the longest title, 20 labels and a request");
  });
});

/** The layers of the title block's computed `box-shadow`, in words: "the lower line" for the
 *  1 px line in `lineColour`, the page's line colour as the browser writes it, "the soft shadow"
 *  for the prototype's 6 px shadow, each other layer as the browser writes it, and nothing for
 *  `none` or for the transparent layers Tailwind sets under every shadow. A comma inside a
 *  colour's parentheses splits no layer. */
function titleBlockEdge(shadow: string, lineColour: string): string[] {
  if (shadow === "none") return [];
  return shadow
    .split(/,(?![^(]*\))/)
    .map((layer) => layer.trim())
    .filter((layer) => !layer.startsWith("rgba(0, 0, 0, 0) "))
    .map((layer) => {
      if (layer === `${lineColour} 0px 1px 0px 0px`) return "the lower line";
      return layer.endsWith(" 0px 6px 14px 0px") ? "the soft shadow" : layer;
    });
}

// c-title-edge (R22): from 761 px, where the title block stays at the top of the screen, it draws
// its lower line, 1 px in the page's line colour, from the first pixel the page scrolls, and its
// soft shadow under that line past 40 px as the prototype does, so the properties line passes
// under an edge and not under a cut; at the page's top it draws neither. It is read on part P's
// header seed with 20 labels written: at 1440 px the block's computed `box-shadow` is
// `none` at the top, holds the line and no soft shadow at 1, 20 and 40 px scrolled, and the line
// and the soft shadow at 320 px. At 390 px the header scrolls away with the page and the block
// draws neither at any of those places. A pass does not show 760 px or 761 px, which the row does
// not read; part P's sticky rows read both.
// SLOW(>=2s): the header's seed with 20 labels written, then a load of the issue into a short
// window at each of two widths, each page scrolled to five places and its edge read once it holds
// still (`settledValue`).
test("the title block draws its lower line from the first pixel scrolled", async ({ browser }) => {
  test.setTimeout(120_000);
  await phase(browser, seedHeader, async (page, seeded) => {
    await patchIssue(seeded.key, { labels: [...HEADER_LABELS] });
    for (const width of [DESKTOP.width, IPHONE_13.width]) {
      const stays = width > 760;
      // A short window and a page made taller than it, so the page scrolls 320 px at both widths,
      // opened as part P's sticky rows open it (`openScrollingPage` in `e2e/issue-page-p.e2e.ts`):
      // the outline's opening lands and the focus then leaves it, or the page's growth would
      // scroll back to the row it holds.
      await page.setViewportSize({ height: 420, width });
      await gotoIssue(page, `/issues/${seeded.key}/conversation`);
      await expectHeaderDrawn(page);
      await expectOpeningLanded(page);
      await focusThePage(page);
      await page.evaluate(() => {
        const issue = document.querySelector("[data-issue-page]");
        if (issue instanceof HTMLElement) issue.style.minHeight = "2000px";
        window.scrollTo(0, 0);
      });
      // The page's line colour as the browser writes a computed colour, read off an element that
      // takes it, so it compares with a layer of a computed `box-shadow`.
      const lineColour = await page.evaluate(() => {
        const root = getComputedStyle(document.documentElement);
        if (root.getPropertyValue("--color-page-line").trim() === "") {
          throw new Error("the page defines no --color-page-line");
        }
        const probe = document.createElement("span");
        probe.style.color = "var(--color-page-line)";
        document.body.append(probe);
        const colour = getComputedStyle(probe).color;
        probe.remove();
        return colour;
      });
      if (stays) {
        // What passes under the block as the page scrolls. On `main` this line held the labels
        // and the assignee's photo; the design puts both in the sidebar (11.7: "R13 holds the
        // labels in the header's one properties line. Here they are in the sidebar"), so what
        // passes under the block is the state line of 11.1 rows 3 to 7 - here the status and
        // the count of what waits on the reader.
        await expect(
          propertiesLine(page).locator("[data-header-status]"),
          "the properties line holds no status"
        ).toBeVisible();
        await expect(
          propertiesLine(page).getByTestId("issue-whose-turn"),
          "the properties line holds no count of what waits"
        ).toBeVisible();
      }
      for (const y of [0, 1, 20, 40, 320]) {
        await page.evaluate((top) => window.scrollTo(0, top), y);
        await expect
          .poll(async () => (await stickyReading(page))?.scrolled, {
            message: `the page did not scroll to ${y} px at ${width} px`,
          })
          .toBe(y);
        // The band read once two reads a poll apart agree: the scroll's handler and the render it
        // asked for are done by then.
        const reading = await settledValue(`the band at ${y} px scrolled at ${width} px`, () =>
          stickyReading(page)
        );
        if (reading === null) throw new Error(`the page draws no header at ${width} px`);
        expect(reading.scrolled, `the page left ${y} px scrolled at ${width} px`).toBe(y);
        if (!stays) {
          expect
            .soft(
              reading.shadow,
              `the title block draws an edge at ${y} px scrolled at ${width} px, where the header scrolls away`
            )
            .toBe("none");
          if (y === 320) {
            expect(
              reading.block.bottom,
              `the header stayed on screen at ${width} px`
            ).toBeLessThanOrEqual(0);
          }
          continue;
        }
        if (y === 0) {
          expect
            .soft(reading.shadow, "the title block draws an edge at the page's top")
            .toBe("none");
          continue;
        }
        const drawn = titleBlockEdge(reading.shadow, lineColour);
        const under = drawn.filter((layer) => layer !== "the lower line");
        expect
          .soft(drawn, `the title block draws no lower line at ${y} px scrolled`)
          .toContain("the lower line");
        if (y <= 40) {
          expect
            .soft(under, `the title block draws more than its lower line at ${y} px scrolled`)
            .toEqual([]);
        } else {
          expect
            .soft(under, `the title block draws no soft shadow at ${y} px scrolled`)
            .toEqual(["the soft shadow"]);
          expect(
            Math.abs(reading.block.top),
            `the title block left the top of the screen at ${y} px scrolled`
          ).toBeLessThanOrEqual(1);
        }
      }
    }
  });
});
