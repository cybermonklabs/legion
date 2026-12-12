/** @stack real
 * Dispatch stores the tables and reads them back through the document room, past versions,
 * Inbox selection, and the server-rendered records behind each post surface. */
import { readFileSync } from "node:fs";
import {
  createComment,
  createIssue,
  createIssueArtifact,
  createProject,
  editArtifact,
  getArtifactText,
} from "./api";
import { documentEditor, indexedBlockAsk } from "./editor";
import { nextFrames } from "./frames";
import { inboxPane, selectRow } from "./inbox-pane";
import { asSession, replyRowId } from "./inbox-threads";
import { pinFontFaces } from "./layout-check";
import {
  POST_TABLE,
  SPEC_TABLE_PLACE,
  type TablePlaceGroup,
  visitTablePlaces,
} from "./markdown-table-places";
import {
  CAP_EM,
  DESKTOP,
  expectPixels,
  LONG_TOKEN,
  markdownTable,
  openCommentTable,
  openSpecTables,
  PLACE_HEADERS,
  PX_TOLERANCE,
  placeTable,
  SEEDED_HEADERS,
  SEEDED_ROW_COUNT,
  seedTableSpecAndComment,
  shortTable,
} from "./markdown-table-seed";
import { expectNoneOf } from "./none-of";
import { engineTables } from "./read-back";
import { isPhone, READING_PANE_WIDTH } from "./reading-pane";
import { conversationTurn, expandedComment, referenceSession } from "./reference-surfaces";
import { settledValue } from "./settled";
import { expect, type Locator, type TestInfo, test } from "./test";
import { assertPageFits } from "./unclipped";

/** The window the three wide places are read in. */
const WIDE = { height: 900, width: 1440 };
/** The tolerance of a width's read: 1 px, and the float error of a difference of two subpixel
 *  lengths. */
const WIDTH_TOLERANCE = 1.001;
/** The most a column's narrowest width may be, in ems of its cell's font size. */
const NARROWEST_EM = 24;
const AGENT = asSession(referenceSession);
const LONG_PROSE =
  "Check the cache before opening the gate for traffic. ".repeat(8).trim() +
  " Then read the logs now again today slowly.";
/** A document name far wider than 24em on one line. */
const LONG_NAME =
  "Release checklist for the Dispatch table layout, measured in the Inbox, the Conversation tab and on the spec page at every width";

async function expectWideColumns(table: Locator, place: string): Promise<void> {
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(SEEDED_ROW_COUNT + 1);
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${place}: header cells`
  ).toHaveText([...SEEDED_HEADERS]);
  await expect(
    table.locator("a svg[data-status-glyph]").first(),
    `${place}: references have drawn their status glyphs`
  ).toBeVisible();
  await readTable(place, table);
  // readTable settled the cells and loaded fonts, so this probe compares one final layout with same-font copies.
  const measured = await table.evaluate(async (element, capEm) => {
    if (!(element instanceof HTMLTableElement)) throw new Error("expected a table");
    const scrollBox = element.closest("[data-markdown-table-scroll]");
    if (!(scrollBox instanceof HTMLElement)) {
      throw new Error("expected table inside [data-markdown-table-scroll]");
    }
    await document.fonts.ready;
    const probes = document.createElement("div");
    probes.style.cssText =
      "position:fixed;top:0;left:0;width:0;height:0;overflow:hidden;visibility:hidden";
    const rows = [...element.rows].map((row) =>
      [...row.cells].map((cell) => {
        const isHeader = cell.tagName === "TH";
        const paragraph = isHeader
          ? cell.querySelector("[data-markdown-table-header-text] > p")
          : cell.querySelector(":scope > p");
        if (!(paragraph instanceof HTMLParagraphElement)) {
          throw new Error(
            isHeader
              ? "header cell has no [data-markdown-table-header-text] > p"
              : "body cell has no paragraph"
          );
        }
        const style = getComputedStyle(paragraph);
        const box = getComputedStyle(cell);
        const probe = document.createElement("span");
        probe.style.cssText = "display:inline-block;width:max-content;white-space:nowrap";
        for (const property of [
          "font-family",
          "font-size",
          "font-style",
          "font-weight",
          "font-stretch",
          "font-variant",
          "font-kerning",
          "font-feature-settings",
          "font-variation-settings",
          "letter-spacing",
          "word-spacing",
          "text-transform",
        ]) {
          probe.style.setProperty(property, style.getPropertyValue(property));
        }
        for (const child of paragraph.childNodes) {
          const clone = child.cloneNode(true);
          if (clone instanceof HTMLElement) {
            if (clone.classList.contains("dispatch-reference-text")) continue;
            for (const hidden of clone.querySelectorAll(".dispatch-reference-text")) {
              hidden.remove();
            }
          }
          probe.append(clone);
        }
        probes.append(probe);
        let extra = 0;
        if (isHeader) {
          const controls = cell.querySelector("[data-markdown-table-header-controls]");
          const inner = cell.querySelector(".dispatch-table-header-inner");
          if (!(controls instanceof HTMLElement) || !(inner instanceof HTMLElement)) {
            throw new Error("header cell has no controls slot");
          }
          const innerStyle = getComputedStyle(inner);
          const gap =
            Number.parseFloat(innerStyle.columnGap) || Number.parseFloat(innerStyle.gap) || 0;
          extra = controls.getBoundingClientRect().width + gap;
        }
        const cap = capEm * Number.parseFloat(style.fontSize);
        const edges = [box.paddingLeft, box.paddingRight, box.borderLeftWidth, box.borderRightWidth]
          .map((width) => Number.parseFloat(width))
          .reduce((sum, width) => sum + width, 0);
        return { cap, cell, edges, extra, paragraph, probe };
      })
    );
    const expected: number[] = [];
    const broken: { column: number; lines: number; row: number; word: string }[] = [];
    const range = document.createRange();
    let proseLines = 0;
    document.body.append(probes);
    try {
      for (const [row, cells] of rows.entries()) {
        for (const [column, { cap, edges, extra, paragraph, probe }] of cells.entries()) {
          const oneLine = probe.getBoundingClientRect().width;
          expected[column] = Math.max(
            expected[column] ?? 0,
            Math.min(cap, oneLine) + extra + edges
          );
          const walker = document.createTreeWalker(paragraph, NodeFilter.SHOW_TEXT);
          for (let node = walker.nextNode(); node !== null; node = walker.nextNode()) {
            if (!(node instanceof Text)) continue;
            const parent = node.parentElement;
            if (
              parent !== null &&
              (parent.closest(".dispatch-reference-text") !== null ||
                getComputedStyle(parent).display === "none")
            ) {
              continue;
            }
            for (const word of node.data.matchAll(/\S+/gu)) {
              range.setStart(node, word.index);
              range.setEnd(node, word.index + word[0].length);
              const lines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)))
                .size;
              if (lines !== 1) broken.push({ column, lines, row, word: word[0] });
            }
          }
          if (row === 1 && column === 3) {
            range.selectNodeContents(paragraph);
            proseLines = new Set([...range.getClientRects()].map((rect) => Math.round(rect.top)))
              .size;
          }
        }
      }
    } finally {
      probes.remove();
    }
    const header = rows[0] ?? [];
    const lastCell = header.at(-1)?.cell;
    if (lastCell === undefined) throw new Error("table has no rightmost cell");
    const widths = header.map(({ cell }) => cell.getBoundingClientRect().width);
    const before = scrollBox.scrollLeft;
    const frameLeft = scrollBox.getBoundingClientRect().left + scrollBox.clientLeft;
    const frameRight = frameLeft + scrollBox.clientWidth;
    const lastRightBefore = lastCell.getBoundingClientRect().right;
    scrollBox.scrollLeft = scrollBox.scrollWidth;
    const last = lastCell.getBoundingClientRect();
    const scroll = {
      after: scrollBox.scrollLeft,
      before,
      client: scrollBox.clientWidth,
      frameLeft,
      frameRight,
      lastLeft: last.left,
      lastRight: last.right,
      lastRightBefore,
      overflow: getComputedStyle(scrollBox).overflowX,
      width: scrollBox.scrollWidth,
    };
    const token = rows[1]?.[5];
    if (token === undefined) throw new Error("table has no token cell");
    return {
      broken,
      columnsPerRow: rows.map((cells) => cells.length),
      expected,
      proseLines,
      scroll,
      tokenCap: token.cap,
      tokenWidth: token.paragraph.getBoundingClientRect().width,
      widths,
    };
  }, CAP_EM);

  expect(measured.columnsPerRow, `${place}: columns per row`).toEqual(
    Array(SEEDED_ROW_COUNT + 1).fill(SEEDED_HEADERS.length)
  );
  for (const [column, width] of measured.widths.entries()) {
    expectPixels(width, measured.expected[column], `${place}: width of ${SEEDED_HEADERS[column]}`);
  }
  expect(measured.broken, `${place}: only the 132-character token can break`).toEqual([
    { column: 5, lines: expect.any(Number), row: 1, word: LONG_TOKEN },
  ]);
  expect(measured.broken[0].lines, `${place}: long token wraps`).toBeGreaterThan(1);
  expect(measured.proseLines, `${place}: long prose wraps`).toBeGreaterThan(1);
  expectPixels(measured.tokenWidth, measured.tokenCap, `${place}: token paragraph cap`);
  const scroll = measured.scroll;
  expect(scroll.overflow, `${place}: table scroll box allows sideways scrolling`).toBe("auto");
  expect(scroll.width, `${place}: table content is wider than its frame`).toBeGreaterThan(
    scroll.client
  );
  expect(scroll.lastRightBefore, `${place}: last column ends beyond the frame`).toBeGreaterThan(
    scroll.frameRight
  );
  expect(scroll.after, `${place}: table scroll box actually scrolled`).toBeGreaterThan(
    scroll.before
  );
  expect(scroll.lastLeft, `${place}: last column starts inside the frame`).toBeGreaterThanOrEqual(
    scroll.frameLeft - PX_TOLERANCE
  );
  expect(scroll.lastRight, `${place}: last column ends inside the frame`).toBeLessThanOrEqual(
    scroll.frameRight + PX_TOLERANCE
  );
  await assertPageFits(table.page());
}

// SLOW(>=2s): stores a document and comment, opens both, and measures their cells after layout.
// @webkit @firefox: each engine must use the capped paragraph's intrinsic width for auto table layout.
test("wide Markdown tables size every column before scrolling in their own frame @phone @webkit @firefox", async ({
  page,
}) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedTableSpecAndComment();
  const tables = await openSpecTables(page, issue.key);
  await expectWideColumns(tables.first(), "spec");
  const short = tables.last();
  await expect(short.locator("[data-markdown-table-header-text] > p")).toHaveText([
    "One",
    "Two",
    "Three",
  ]);
  const small = await short.evaluate((element) => {
    const scrollBox = element.closest("[data-markdown-table-scroll]");
    if (!(scrollBox instanceof HTMLElement)) {
      throw new Error("short table has no [data-markdown-table-scroll]");
    }
    const range = document.createRange();
    let columns = 0;
    let natural = 0;
    for (const heading of element.querySelectorAll("th")) {
      const words = heading.querySelector("[data-markdown-table-header-text] > p");
      const controls = heading.querySelector("[data-markdown-table-header-controls]");
      const inner = heading.querySelector(".dispatch-table-header-inner");
      if (words === null || controls === null || inner === null) {
        throw new Error("the short table's header lacks its text or controls slot");
      }
      range.selectNodeContents(words);
      const style = getComputedStyle(heading);
      const innerStyle = getComputedStyle(inner);
      const gap = Number.parseFloat(innerStyle.columnGap) || Number.parseFloat(innerStyle.gap) || 0;
      columns += heading.getBoundingClientRect().width;
      natural +=
        range.getBoundingClientRect().width +
        controls.getBoundingClientRect().width +
        gap +
        Number.parseFloat(style.paddingLeft) +
        Number.parseFloat(style.paddingRight) +
        // Collapsed adjacent borders contribute one half on either side of each cell.
        (Number.parseFloat(style.borderLeftWidth) + Number.parseFloat(style.borderRightWidth)) / 2;
    }
    return {
      client: scrollBox.clientWidth,
      columns,
      frame: element.getBoundingClientRect().width,
      natural,
      scroll: scrollBox.scrollWidth,
    };
  });
  expect(small.scroll - small.client, "short table fits without a scrollbar").toBeLessThanOrEqual(
    1
  );
  expectPixels(small.frame, small.columns, "short table fits its columns");
  expectPixels(small.frame, small.natural, "short table does not stretch its columns");
  await expectWideColumns(await openCommentTable(page, issue.key, comment.id), "comment");
});

declare global {
  interface Window {
    runHeldIdle?: () => void;
  }
}

function headerBoxes(table: Locator): Promise<{ height: number; width: number }[]> {
  return table.evaluate((element) =>
    [...element.querySelectorAll("th")].map((cell) => {
      const box = cell.getBoundingClientRect();
      return {
        height: Math.round(box.height * 100) / 100,
        width: Math.round(box.width * 100) / 100,
      };
    })
  );
}

async function expectHeadersKeepTheirBoxes(table: Locator, place: string): Promise<void> {
  const sortControls = table.getByRole("button", { name: /^Sort by / });
  expect(await sortControls.count(), `${place}: a sort control before the idle callbacks ran`).toBe(
    0
  );
  const before = await headerBoxes(table);
  await table.page().evaluate(() => window.runHeldIdle?.());
  await expect(sortControls).toHaveCount(SEEDED_HEADERS.length);
  const after = await headerBoxes(table);
  expectNoneOf(
    after.map((box, index) => ({
      header: SEEDED_HEADERS[index],
      height: box.height - (before[index]?.height ?? 0),
      width: box.width - (before[index]?.width ?? 0),
    })),
    {
      amongAtLeast: SEEDED_HEADERS.length,
      are: (moved) => Math.abs(moved.width) > 0.5 || Math.abs(moved.height) > 0.5,
      matched: `${place}: headers whose box moved when their controls came`,
      measured: `${place}: headers read before and after their controls came`,
    }
  );
}

// SLOW(>=2s): stores a document and a comment, opens each with the page's idle callbacks held,
// and measures every header before and after its controls come.
test("a header is as wide and as tall before its controls come as after @phone", async ({
  page,
}) => {
  if (!isPhone(page)) await page.setViewportSize(DESKTOP);
  // Holding the idle callbacks reads headers before their controls mount (`useFirstUse`).
  await page.addInitScript(() => {
    const held: (() => void)[] = [];
    window.requestIdleCallback = (callback) => {
      held.push(() => callback({ didTimeout: true, timeRemaining: () => 0 }));
      return held.length;
    };
    window.cancelIdleCallback = () => undefined;
    window.runHeldIdle = () => {
      for (const run of held.splice(0)) run();
    };
  });
  const { comment, issue } = await seedTableSpecAndComment();
  await expectHeadersKeepTheirBoxes((await openSpecTables(page, issue.key)).first(), "spec");
  let commentTable: Locator;
  if (isPhone(page)) {
    await page.goto(`/issues/${issue.key}/conversation`);
    // Open with the keyboard so pointer entry cannot activate the frame before this idle read.
    await conversationTurn(page, "comment", comment.id)
      .getByRole("button", { name: "Expand thread" })
      .press("Enter");
    commentTable = page.getByRole("dialog", { name: "Thread" }).locator(POST_TABLE);
  } else {
    commentTable = await openCommentTable(page, issue.key, comment.id);
  }
  await expectHeadersKeepTheirBoxes(commentTable, "comment");
});

/** One column of a table as the page draws it, and its cells' widths on one line. */
interface ColumnReading {
  /** The first row's cell less its padding and borders: in the collapsing border model, the half
   *  of each border its border box holds (CSS 2.1, 17.6.2). */
  content: number;
  /** 24em at the font size of the column's first cell. */
  em24: number;
  /** The first cell's words. */
  heading: string;
  /** How many lines each cell's words are drawn on, row by row. */
  lines: number[];
  /** The text's one-line width up to 24em, plus the header controls and their gap. */
  narrowests: number[];
  /** The text's one-line width, plus the header controls and their gap. */
  oneLines: number[];
  /** The first cell's padding, left and right together. */
  padding: number;
}

/** A table as the page draws it, read off the page once its fonts loaded and two frames ran. */
interface TableReading {
  /** A cell's border width, which collapsed borders draw once between two columns. */
  border: number;
  /** The scroll box's `clientWidth`. */
  client: number;
  columns: ColumnReading[];
  /** The scroll box's content width, excluding its gutters. */
  frame: number;
  overflow: string;
  /** `document.scrollingElement`'s `clientWidth` and `scrollWidth`. */
  page: { client: number; scroll: number };
  /** The first `a.dispatch-reference` in the table: its box, its title's whole width and 24em at
   *  its cell's font size. */
  reference?: { em24: number; whole: number; width: number };
  /** The first row's width. */
  row: number;
  /** The scroll box's `scrollWidth`. */
  scroll: number;
  /** Whether a scroll of the scroll box to its end moved it. */
  scrolls: boolean;
  /** The table's own width, inside the scroll box. */
  width: number;
}

/** The style element and the root attribute of the one-line probe. */
const PROBE_SHEET = "markdown-table-width-probe";
const PROBE_ATTRIBUTE = "data-markdown-table-width-probe";

/**
 * Reads `table` - the frame, the scroll box, the first row, each column's content width and each
 * cell's lines - once its words are final, its fonts have loaded and two frames have run, and
 * then until two reads a poll apart agree. A cell's width is written in a frame asked for after
 * its words are drawn, and a frame asked for later runs after it, so two frames taken once the
 * words are final come after every such write. A Markdown body keeps `data-markdown-pending`
 * until its last slice is in and asks for that frame before the mark goes, so the words are final
 * once no ancestor of the table carries it; an editor's table has no such ancestor and passes at
 * once. The wait is taken once, before the poll, so no read of the poll waits for a frame, which
 * headless WebKit can hold back for seconds. Each cell's one-line width is the probe's own: for
 * one layout, a sheet draws every cell's paragraph at `width: max-content`, with no minimum or
 * maximum, so it reads the words as drawn - their weight, a code span's face, a reference's
 * title - whatever rule the page sets on the paragraph, and the sheet is off again before
 * anything draws.
 */
async function readTable(where: string, table: Locator): Promise<TableReading> {
  await expect(
    table.locator("xpath=ancestor::*[@data-markdown-pending]"),
    `${where}: the table's body has drawn all of its words`
  ).toHaveCount(0);
  await table.evaluate(() => document.fonts.ready.then(() => undefined));
  // A face lands in the frame after it loads, and the page may answer it in the frame after.
  await nextFrames(table.page());
  return settledValue(`${where}: the table's widths`, () => readTableOnce(table));
}

/** One read of `table`'s boxes and the probe's widths (`readTable`), which waits for nothing:
 *  `readTable` has waited for the fonts and two frames before its poll. */
function readTableOnce(table: Locator): Promise<TableReading> {
  return table.evaluate(
    (element, { attribute, em, sheet }) => {
      if (!(element instanceof HTMLTableElement)) throw new Error("expected a table");
      const px = (value: string): number => Number.parseFloat(value) || 0;
      const scrollBox = element.closest("[data-markdown-table-scroll]");
      if (!(scrollBox instanceof HTMLElement)) {
        throw new Error("expected table inside [data-markdown-table-scroll]");
      }
      let holder: HTMLElement | null = scrollBox;
      while (holder !== null && ["contents", "inline"].includes(getComputedStyle(holder).display)) {
        holder = holder.parentElement;
      }
      if (holder === null) throw new Error("the table has no containing block");
      const around = getComputedStyle(holder);
      const sides = px(around.borderLeftWidth) + px(around.borderRightWidth);
      const scrollbar = Math.max(0, Math.round(holder.offsetWidth - sides - holder.clientWidth));
      const frame =
        holder.getBoundingClientRect().width -
        sides -
        px(around.paddingLeft) -
        px(around.paddingRight) -
        scrollbar;
      const range = document.createRange();
      // The lines a paragraph's words are drawn on: the bands its rectangles fall in.
      const linesOf = (paragraph: Element): number => {
        range.selectNodeContents(paragraph);
        const rects = Array.from(range.getClientRects())
          .filter((rect) => rect.width > 0 && rect.height > 0)
          .sort((one, other) => one.top - other.top);
        let lines = 0;
        let bottom = Number.NEGATIVE_INFINITY;
        for (const rect of rects) {
          if ((rect.top + rect.bottom) / 2 > bottom) {
            lines += 1;
            bottom = rect.bottom;
          } else {
            bottom = Math.max(bottom, rect.bottom);
          }
        }
        return lines;
      };
      const rows = Array.from(element.rows, (row) =>
        Array.from(row.cells, (cell) => {
          const paragraph = cell.querySelector(
            cell.tagName === "TH" ? "[data-markdown-table-header-text] > p" : ":scope > p"
          );
          if (paragraph === null) throw new Error("a cell holds no paragraph");
          let extra = 0;
          if (cell.tagName === "TH") {
            const controls = cell.querySelector("[data-markdown-table-header-controls]");
            const inner = cell.querySelector(".dispatch-table-header-inner");
            if (!(controls instanceof HTMLElement) || !(inner instanceof HTMLElement)) {
              throw new Error("header cell has no controls slot");
            }
            const innerStyle = getComputedStyle(inner);
            extra = controls.getBoundingClientRect().width + px(innerStyle.columnGap);
          }
          const style = getComputedStyle(cell);
          const em24 = em * px(style.fontSize);
          return { cell, em24, extra, lines: linesOf(paragraph), paragraph, style };
        })
      );
      const first = rows[0];
      const firstRow = element.rows[0];
      const head = first?.[0];
      if (first === undefined || firstRow === undefined || head === undefined) {
        throw new Error("the table has no first row");
      }
      const scrolling = document.scrollingElement ?? document.documentElement;
      const drawn = {
        border: px(head.style.borderLeftWidth),
        client: scrollBox.clientWidth,
        frame,
        overflow: getComputedStyle(scrollBox).overflowX,
        page: { client: scrolling.clientWidth, scroll: scrolling.scrollWidth },
        row: firstRow.getBoundingClientRect().width,
        scroll: scrollBox.scrollWidth,
        width: element.getBoundingClientRect().width,
      };
      const left = scrollBox.scrollLeft;
      scrollBox.scrollLeft = scrollBox.scrollWidth;
      const scrolls = scrollBox.scrollLeft > left;
      scrollBox.scrollLeft = left;
      const title = element.querySelector("a.dispatch-reference");
      const reference =
        title instanceof HTMLElement
          ? {
              em24: em * px(getComputedStyle(title.closest("td, th") ?? title).fontSize),
              whole: title.scrollWidth,
              width: title.getBoundingClientRect().width,
            }
          : undefined;
      if (document.getElementById(sheet) === null) {
        const probe = document.createElement("style");
        probe.id = sheet;
        probe.textContent = `html[${attribute}] :is(th, td) > p, html[${attribute}] [data-markdown-table-header-text] > p { width: max-content !important; min-width: 0 !important; max-width: none !important; }`;
        document.head.append(probe);
      }
      document.documentElement.setAttribute(attribute, "");
      const oneLines = rows.map((cells) =>
        cells.map(({ paragraph }) => paragraph.getBoundingClientRect().width)
      );
      document.documentElement.removeAttribute(attribute);
      // A collapsed border is shared, and a cell's border box holds half of it.
      const shared = getComputedStyle(element).borderCollapse === "collapse" ? 2 : 1;
      const columns = first.map(({ cell, em24, style }, column) => {
        const cells = rows.map((row) => {
          const found = row[column];
          if (found === undefined) throw new Error(`a row has no cell in column ${column + 1}`);
          return found;
        });
        const widths = oneLines.map((row) => row[column] ?? 0);
        const padding = px(style.paddingLeft) + px(style.paddingRight);
        const borders = (px(style.borderLeftWidth) + px(style.borderRightWidth)) / shared;
        return {
          content: cell.getBoundingClientRect().width - padding - borders,
          em24,
          heading: cells[0]?.paragraph.textContent?.trim() ?? "",
          lines: cells.map(({ lines }) => lines),
          narrowests: cells.map(
            ({ em24: cap, extra }, row) => Math.min(widths[row] ?? 0, cap) + extra
          ),
          oneLines: widths.map((width, row) => width + (cells[row]?.extra ?? 0)),
          padding,
        };
      });
      return { ...drawn, columns, reference, scrolls };
    },
    { attribute: PROBE_ATTRIBUTE, em: NARROWEST_EM, sheet: PROBE_SHEET }
  );
}

/** Logs `reading` and attaches it, for a person to read. */
async function keepReading(
  where: string,
  reading: TableReading,
  testInfo: TestInfo
): Promise<void> {
  const columns = reading.columns.map((column) => ({
    content: column.content,
    em24: column.em24,
    heading: column.heading,
    lines: Math.max(...column.lines),
    narrowest: Math.max(...column.narrowests),
    oneLine: Math.max(...column.oneLines),
  }));
  const summary = { ...reading, columns };
  console.log(`TABLE ${where} ${JSON.stringify(summary)}`);
  await testInfo.attach(`${where}.json`, {
    body: JSON.stringify(summary, null, 2),
    contentType: "application/json",
  });
}

/** Which of a table's three layouts the frame and the probe's widths call for. */
type TableLayout = "one line" | "frame" | "scroll";

/**
 * A table's layout, read against the probe's widths: where its columns' one-line widths fit in
 * the frame, the table is as wide as its text; where only their narrowest widths fit, its first
 * row is as wide as the frame, each column is at least its narrowest width and only a column
 * whose words wrap is wider than that; otherwise it scrolls in its own box, each column at its
 * narrowest width. Answers the layout it read.
 */
function expectLayout(where: string, reading: TableReading): TableLayout {
  const { client, columns, frame, scroll } = reading;
  // Collapsed borders: one between two columns, and one more at each side of the table.
  const edges =
    columns.reduce((sum, { padding }) => sum + padding, 0) + (columns.length + 1) * reading.border;
  const oneLine = columns.map(({ oneLines }) => Math.max(...oneLines));
  const narrowest = columns.map(({ narrowests }) => Math.max(...narrowests));
  const oneLineWidth = oneLine.reduce((sum, width) => sum + width, edges);
  const narrowestWidth = narrowest.reduce((sum, width) => sum + width, edges);
  for (const [name, width] of [
    ["one-line", oneLineWidth],
    ["narrowest", narrowestWidth],
  ] as const) {
    expect(
      Math.abs(width - frame),
      `${where}: its ${name} width, ${width}px, is too close to its ${frame}px frame to read`
    ).toBeGreaterThan(WIDTH_TOLERANCE);
  }
  expect(reading.overflow, `${where}: the frame's scroll box allows sideways scrolling`).toBe(
    "auto"
  );
  const column = (at: number) => `${where}: column ${at + 1} (${columns[at]?.heading})`;
  if (oneLineWidth <= frame) {
    expect(scroll, `${where}: a table whose text fits does not scroll`).toBeLessThanOrEqual(
      client + 1
    );
    expectPixels(reading.width, oneLineWidth, `${where}: as wide as its text`, WIDTH_TOLERANCE);
    for (const [at, { content }] of columns.entries()) {
      const width = oneLine[at] ?? 0;
      expectPixels(content, width, `${column(at)}: its one-line width`, WIDTH_TOLERANCE);
    }
    return "one line";
  }
  if (narrowestWidth <= frame) {
    const fits = `${where}: a table whose narrowest widths fit does not scroll`;
    expect(scroll, fits).toBeLessThanOrEqual(client + 1);
    expectPixels(reading.row, frame, `${where}: the first row is the frame`, WIDTH_TOLERANCE);
    for (const [at, { content }] of columns.entries()) {
      const least = narrowest[at] ?? 0;
      expect(content, `${column(at)}: at least its narrowest width`).toBeGreaterThanOrEqual(
        least - WIDTH_TOLERANCE
      );
      if ((oneLine[at] ?? 0) <= least) {
        const kept = `${column(at)}: its words do not wrap, so it is no wider than its narrowest`;
        expect(content, kept).toBeLessThanOrEqual(least + WIDTH_TOLERANCE);
      }
    }
    return "frame";
  }
  expect(scroll, `${where}: the table is wider than its frame`).toBeGreaterThan(client + 1);
  expect(reading.scrolls, `${where}: the table scrolls sideways in its own box`).toBe(true);
  for (const [at, { content }] of columns.entries()) {
    const least = narrowest[at] ?? 0;
    expectPixels(content, least, `${column(at)}: its narrowest width`, WIDTH_TOLERANCE);
  }
  return "scroll";
}

/** A table the three wide places draw, the layout its widths call for there, and any read its
 *  own shape adds to the layout's. */
interface WideTable {
  readonly name: string;
  readonly headings: readonly string[];
  readonly markdown: string;
  readonly layout: TableLayout;
  readonly expectShape?: (where: string, reading: TableReading) => void;
}

const COMMENT_HEADINGS = ["Workstream", "What actually changed, and its limit"];
const TWELVE_HEADINGS = Array.from({ length: 12 }, (_, column) => `Column ${column + 1}`);
const FITTING_HEADINGS = ["Check", "Who holds it", "What the check found"];

const WIDE_TABLES: readonly WideTable[] = [
  {
    // (a) A comment's table in made-up words: a short bold name and a long paragraph in each row.
    expectShape(where, { columns }) {
      const [names, words] = columns;
      if (names === undefined || words === undefined) throw new Error(`${where}: two columns`);
      const wide = `${where}: the paragraph column is wider than 24em`;
      expect(words.content, wide).toBeGreaterThan(words.em24);
      for (const [at, lines] of words.lines.entries()) {
        if (at > 0) expect(lines, `${where}: row ${at}'s paragraph wraps`).toBeGreaterThan(1);
      }
      for (const [at, lines] of names.lines.entries()) {
        expect(lines, `${where}: row ${at}'s name is on one line`).toBe(1);
      }
      const widest = Math.max(...names.oneLines.slice(1));
      const fitted = `${where}: the name column is as wide as its widest name`;
      expectPixels(names.content, widest, fitted, WIDTH_TOLERANCE);
    },
    headings: COMMENT_HEADINGS,
    layout: "frame",
    markdown: readFileSync(new URL("./fixtures/long-text-table.md", import.meta.url), "utf8"),
    name: "a",
  },
  {
    // (b) A table whose text fits on one line.
    expectShape(where, { columns, frame, width }) {
      expect(width, `${where}: the table is narrower than its frame`).toBeLessThan(frame);
      for (const { heading, lines } of columns) {
        expect(lines, `${where}: no cell of ${heading} wraps`).toEqual(lines.map(() => 1));
      }
    },
    headings: ["One", "Two", "Three"],
    layout: "one line",
    markdown: shortTable,
    name: "b",
  },
  {
    // (c) Twelve columns of long text, whose narrowest widths are wider than any pane.
    headings: TWELVE_HEADINGS,
    layout: "scroll",
    markdown: markdownTable(TWELVE_HEADINGS, [TWELVE_HEADINGS.map(() => LONG_PROSE)]),
    name: "c",
  },
  {
    // (d) Long-text columns whose narrowest widths fit in each wide pane and whose one-line
    // widths do not: a sentence that fits on one line beside a paragraph that wraps.
    headings: FITTING_HEADINGS,
    layout: "frame",
    markdown: markdownTable(FITTING_HEADINGS, [
      ["Cache", "The release team holds it", LONG_PROSE],
      ["Gate", "The gate keepers hold it", LONG_PROSE],
    ]),
    name: "d",
  },
];

/** (e) Long text and a reference whose title is wider than 24em, on the spec page alone. */
function referenceTable(reference: string): string {
  return markdownTable(["Step", "Note"], [["one", `${LONG_PROSE} See ${reference} for the list.`]]);
}

/** A spec holding the four tables and the reference's, which cites a document named `LONG_NAME`
 *  on an issue of its own. */
async function seedWideSpec() {
  await createProject({ key: "CORE", name: "Core" });
  const holder = await createIssue({ project: "CORE", title: "The cited checklist" });
  const { artifact } = await createIssueArtifact(holder.key, {
    content: "# Checklist\n\nThe release checks.\n",
    name: LONG_NAME,
  });
  const reference = `dispatch://${holder.key}/artifact/${artifact.slug}`;
  const tables = [...WIDE_TABLES.map(({ markdown }) => markdown), referenceTable(reference)];
  const issue = await createIssue({
    project: "CORE",
    spec: `${tables.join("\n\n")}\n`,
    title: "Tables with long text",
  });
  return { issue, reference };
}

/** Each of the four tables as bob's comment in the Conversation tab, on an issue with no spec:
 *  the issue and the comments' ids, in `WIDE_TABLES`' order. */
async function seedWideComments() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Tables with long text" });
  const comments = await Promise.all(
    WIDE_TABLES.map(async ({ markdown }) => {
      const { id } = await createComment(issue.key, { body: markdown }, { login: "bob" });
      return id;
    })
  );
  return { comments, issue };
}

/** Each of the four tables as a session's reply in a thread of the reader's Inbox, on an issue
 *  with no spec: each thread's root and reply ids, in `WIDE_TABLES`' order. */
async function seedWideThreads() {
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({ project: "CORE", title: "Tables with long text" });
  // The four threads are independent writes; a reply waits for its root.
  return Promise.all(
    WIDE_TABLES.map(async ({ markdown }) => {
      const root = await createComment(issue.key, { body: "Report on the work." });
      const reply = await createComment(issue.key, { body: markdown, reply_to: root.id }, AGENT);
      return { reply: reply.id, root: root.id };
    })
  );
}

/** Reads one of the wide tables at `where`: its layout's reads, then its own shape's. */
async function readWideTable(
  where: string,
  table: Locator,
  wide: WideTable,
  testInfo: TestInfo
): Promise<void> {
  await expect(table, `${where}: one table`).toHaveCount(1);
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${where}: the table's headings`
  ).toHaveText(wide.headings);
  const reading = await readTable(where, table);
  await keepReading(where, reading, testInfo);
  expect(expectLayout(where, reading), `${where}: the table's layout`).toBe(wide.layout);
  wide.expectShape?.(where, reading);
  await test.step(`${where}: the page does not scroll sideways`, () =>
    assertPageFits(table.page()));
}

// SLOW(>=2s): stores a cited document and a spec of five tables, then opens the spec page and
// reads each table once its fonts load.
// @webkit @firefox: each engine must give a table's room above its columns' narrowest widths to
// the columns whose words wrap, from each column's one-line width.
test("a Markdown table with long text takes the width of the spec page @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  const { issue, reference } = await seedWideSpec();

  await page.goto(`/issues/${issue.key}/spec`);
  await pinFontFaces(page);
  const specTables = documentEditor(page).locator("table");
  await expect(specTables, "the spec's tables").toHaveCount(WIDE_TABLES.length + 1);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    await readWideTable(`spec (${wide.name})`, specTables.nth(at), wide, testInfo);
  }
  const cited = specTables.nth(WIDE_TABLES.length);
  await expect(
    cited.locator(`a.dispatch-reference[data-dispatch-href="${reference}"]`),
    "spec (e): the cited document is drawn by its name"
  ).toContainText(LONG_NAME.slice(0, 40));
  const cites = await readTable("spec (e)", cited);
  await keepReading("spec (e)", cites, testInfo);
  expect(expectLayout("spec (e)", cites), "spec (e): the table's layout").toBe("frame");
  const note = cites.columns[1];
  const title = cites.reference;
  if (note === undefined || title === undefined) {
    throw new Error("spec (e): no second column or no reference");
  }
  const named = "spec (e): the cited document's name is wider than 24em on one line";
  expect(title.whole, named).toBeGreaterThan(title.em24);
  expect(note.content, "spec (e): the second column is wider than 24em").toBeGreaterThan(note.em24);
  const capped = "spec (e): the reference is no wider than 24em";
  expect(title.width, capped).toBeLessThanOrEqual(title.em24 + WIDTH_TOLERANCE);
  await test.step("spec (e): the page does not scroll sideways", () => assertPageFits(page));
});

// SLOW(>=2s): stores four comments, then opens the Conversation tab and reads each comment's
// table once its fonts load.
// @webkit @firefox: each engine must give a table's room above its columns' narrowest widths to
// the columns whose words wrap, from each column's one-line width.
test("a Markdown table with long text takes the width of the Conversation tab @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  const { comments, issue } = await seedWideComments();

  await page.goto(`/issues/${issue.key}/conversation`);
  await pinFontFaces(page);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    const comment = comments[at];
    if (comment === undefined) throw new Error(`no comment holds table (${wide.name})`);
    const turn = await expandedComment(page, comment);
    await readWideTable(`Conversation (${wide.name})`, turn.locator(POST_TABLE), wide, testInfo);
  }
});

// SLOW(>=2s): stores four Inbox threads, then opens the Inbox and reads each thread's table in
// the reading pane once its fonts load.
// @webkit @firefox: each engine must give a table's room above its columns' narrowest widths to
// the columns whose words wrap, from each column's one-line width.
test("a Markdown table with long text takes the width of the Inbox's reading pane @webkit @firefox", async ({
  page,
}, testInfo) => {
  await page.setViewportSize(WIDE);
  const threads = await seedWideThreads();

  await page.goto("/");
  await pinFontFaces(page);
  for (const [at, wide] of WIDE_TABLES.entries()) {
    const thread = threads[at];
    if (thread === undefined) throw new Error(`no thread holds table (${wide.name})`);
    await selectRow(page, replyRowId(thread.root));
    const turn = inboxPane(page).locator(`[data-inbox-thread-turn="${thread.reply}"]`);
    await readWideTable(`Inbox (${wide.name})`, turn.locator(POST_TABLE), wide, testInfo);
  }
});

/**
 * A table's look: a header's and a body cell's borders and padding, the header's shade and
 * weight, and where the words of a centered and a right-aligned cell sit. Once no body on the
 * page still owes its formatting, it waits once for the fonts to load and two frames to run, and
 * then reads until two reads a poll apart agree, as `readTable` reads: a cell's width is written
 * in a frame after its words are drawn, so a table can show every heading before its columns
 * take their widths, and two frames that run after the words are final come after that write.
 */
async function tableLook(where: string, table: Locator) {
  await expect(table).toBeVisible();
  await expect(table.locator("th")).toHaveCount(12);
  await expect(
    table.page().locator("[data-markdown-pending]"),
    `${where}: no body on the page still owes its formatting`
  ).toHaveCount(0);
  await table.evaluate(() => document.fonts.ready.then(() => undefined));
  // A face lands in the frame after it loads, and the page may answer it in the frame after.
  await nextFrames(table.page());
  return settledValue(`${where}: the table's look`, () =>
    table.evaluate((element) => {
      const cell = (selector: string) => {
        const node = element.querySelector(selector);
        if (node === null) throw new Error(`table has no ${selector}`);
        return node;
      };
      const skin = (node: Element) => {
        const style = getComputedStyle(node);
        return {
          borderColors: [
            style.borderTopColor,
            style.borderRightColor,
            style.borderBottomColor,
            style.borderLeftColor,
          ],
          borderWidths: [
            style.borderTopWidth,
            style.borderRightWidth,
            style.borderBottomWidth,
            style.borderLeftWidth,
          ],
          padding: [style.paddingTop, style.paddingRight, style.paddingBottom, style.paddingLeft],
        };
      };
      const alignment = (node: Element) => {
        const paragraph = node.querySelector(":scope > p");
        if (paragraph === null) throw new Error("cell has no paragraph");
        const range = document.createRange();
        range.selectNodeContents(paragraph);
        const text = range.getBoundingClientRect();
        const bounds = node.getBoundingClientRect();
        const style = getComputedStyle(node);
        const leftGap = text.left - bounds.left - Number.parseFloat(style.paddingLeft);
        const rightGap = bounds.right - text.right - Number.parseFloat(style.paddingRight);
        return { align: style.textAlign, leftGap, rightGap };
      };
      const header = cell("th");
      const style = getComputedStyle(header);
      return {
        body: skin(cell("td")),
        center: alignment(cell("td:nth-child(11)")),
        header: skin(header),
        right: alignment(cell("td:nth-child(12)")),
        shade: style.backgroundColor,
        weight: Number.parseFloat(style.fontWeight),
      };
    })
  );
}

// SLOW(>=2s): loads a spec and a comment and measures both in light and dark.
// @webkit @firefox: collapsed borders and cell alignment must match in each engine.
test("a Markdown table in a comment looks like the table in a document @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const { comment, issue } = await seedTableSpecAndComment();
  const looks = async (place: string, table: Locator) => {
    await page.emulateMedia({ colorScheme: "light" });
    const light = await tableLook(`light ${place}`, table);
    await page.emulateMedia({ colorScheme: "dark" });
    return { dark: await tableLook(`dark ${place}`, table), light };
  };
  const spec = await looks("spec", (await openSpecTables(page, issue.key)).first());
  const post = await looks("comment", await openCommentTable(page, issue.key, comment.id));
  for (const theme of ["light", "dark"] as const) {
    const { center, right, ...skin } = spec[theme];
    expect(post[theme], `${theme}: comment matches the document`).toMatchObject({
      ...skin,
      center: { align: center.align },
      right: { align: right.align },
    });
    expect(skin.weight, `${theme}: header weight`).toBeGreaterThanOrEqual(600);
    for (const [place, look] of [
      ["spec", spec[theme]],
      ["comment", post[theme]],
    ] as const) {
      expect(look.right.align, `${theme} ${place}: right-aligned column`).toBe("right");
      expect(
        look.right.leftGap,
        `${theme} ${place}: right-aligned text has room to move`
      ).toBeGreaterThan(10);
      expectPixels(look.right.rightGap, 0, `${theme} ${place}: short text hugs the right edge`);
      expect(look.center.align, `${theme} ${place}: center-aligned column`).toBe("center");
      expect(
        look.center.leftGap,
        `${theme} ${place}: centered text has room to move`
      ).toBeGreaterThan(10);
      expectPixels(
        look.center.leftGap,
        look.center.rightGap,
        `${theme} ${place}: short text is centered`
      );
    }
  }
  expect(post.dark.shade, "dark mode changes the header shade").not.toBe(post.light.shade);
  expect(post.dark.header.borderColors, "dark mode changes the border color").not.toEqual(
    post.light.header.borderColors
  );
});

// SLOW(>=2s): stores a spec with a decision block and a reply, then opens the live document.
// A reply in a decision block's footer is drawn by MarkdownBody inside the footer's not-prose
// slot, where the footer's own paragraph spacing must not reach the paragraph in a table cell.
test("a table in a reply under a document's decision block keeps the document's cell spacing", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: `${shortTable}\n`,
    title: "A table in a decision reply",
  });
  await editArtifact(
    issue.primary_artifact_id,
    {
      ops: [
        {
          after: "end",
          markdown:
            ':::ask{#naming urgency="low" multiple="false" state="open"}\nShould the CLI be called `legion` or `lg`?\n\n- legion\n- lg\n:::\n',
          op: "insert",
        },
      ],
    },
    { as: "agent" }
  );
  const ask = await indexedBlockAsk(issue.key, "naming");
  await createComment(issue.key, { ask_id: ask.id, body: shortTable }, { as: "agent" });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  const block = editor.locator('[data-dispatch-ask-block="naming"]');
  const replyTable = block.getByTestId(`thread-${ask.id}`).locator(POST_TABLE);
  // A framed header holds its words in its text slot; a body cell holds them itself.
  const headerWords = "[data-markdown-table-header-text] > p";
  await expect(replyTable.locator(headerWords)).toHaveText(["One", "Two", "Three"]);
  const specTable = editor.locator("table").first();
  await expect(specTable.locator(headerWords)).toHaveText(["One", "Two", "Three"]);
  for (const [place, table] of [
    ["spec", specTable],
    ["decision reply", replyTable],
  ] as const) {
    for (const [cell, words] of [
      ["th", headerWords],
      ["td", "td > p"],
    ] as const) {
      const paragraph = table.locator(words).first();
      await expect(paragraph, `${place}: ${cell} paragraph top margin`).toHaveCSS(
        "margin-top",
        "0px"
      );
      await expect(paragraph, `${place}: ${cell} paragraph bottom margin`).toHaveCSS(
        "margin-bottom",
        "0px"
      );
    }
  }
});

// SLOW(>=2s): opens a live spec, edits it through the browser, and waits for the saved text.
// @webkit @firefox: each engine must place the caret in the right cell after a pointer click.
test("a document table edits the clicked cells and saves their words @webkit @firefox", async ({
  page,
}) => {
  await page.setViewportSize(DESKTOP);
  const headings = ["ReleasePrerequisites", "Plan", "Note"];
  const prose = "Check the cache before opening the gate for traffic today. ".repeat(6).trim();
  const firstRow = ["yes", prose, ""];
  const secondRow = ["no", "Ready", "Seen"];
  await createProject({ key: "CORE", name: "Core" });
  const issue = await createIssue({
    project: "CORE",
    spec: markdownTable(headings, [firstRow, secondRow]),
    title: "Edit table cells",
  });
  await page.goto(`/issues/${issue.key}/spec`);
  const editor = documentEditor(page);
  await expect(editor).toHaveAttribute("contenteditable", "true");
  const table = editor.locator("table");
  const cells = table.locator("[data-markdown-table-header-text] > p, td");
  await expect(cells).toHaveText([...headings, ...firstRow, ...secondRow]);

  const longWord = "walkthrough";
  const edits = [
    { column: 0, point: "short", text: " checkpoint" },
    { column: 2, point: "empty", text: "approved" },
    { column: 1, point: "end", text: ` ${longWord}` },
  ] as const;
  const expected = [...firstRow];
  for (const { column, point, text } of edits) {
    await test.step(`edit the ${point} cell (column ${column + 1})`, async () => {
      const cell = table.locator("td").nth(column);
      await cell.scrollIntoViewIfNeeded();
      // The cell is visible after scrolling, and this snapshot waits for the fonts.
      const { x, y } = await cell.evaluate(async (element, where) => {
        await document.fonts.ready;
        const bounds = element.getBoundingClientRect();
        const paragraph = element.querySelector(":scope > p");
        if (paragraph === null) throw new Error("the cell has no paragraph");
        const line = paragraph.getBoundingClientRect();
        const y = line.top + line.height / 2;
        if (where === "empty") return { x: bounds.left + bounds.width / 2, y };
        if (where === "short") {
          const style = getComputedStyle(element);
          const x =
            bounds.right -
            Number.parseFloat(style.paddingRight) -
            Number.parseFloat(style.borderRightWidth) -
            2;
          // The paragraph fills its cell, so the room to click in is past its words.
          const words = document.createRange();
          words.selectNodeContents(paragraph);
          if (x <= words.getBoundingClientRect().right) {
            throw new Error("the short cell has no room past its words");
          }
          return { x, y };
        }
        const last = paragraph.lastChild;
        if (!(last instanceof Text) || last.length === 0) {
          throw new Error("the long cell ends without text");
        }
        const range = document.createRange();
        range.setStart(last, last.length - 1);
        range.setEnd(last, last.length);
        const glyph = range.getBoundingClientRect();
        return {
          x: glyph.right - Math.min(1, glyph.width / 4),
          y: glyph.top + glyph.height / 2,
        };
      }, point);
      await page.mouse.click(x, y);
      await page.keyboard.type(text);
      expected[column] = firstRow[column] + text;
      // Read every cell, so an edit in the wrong cell or a duplicate cannot pass.
      await expect(cells).toHaveText([...headings, ...expected, ...secondRow]);
    });
  }

  let stored = "";
  await expect
    .poll(async () => {
      stored = (await getArtifactText(issue.primary_artifact_id)).markdown;
      return stored;
    })
    .toContain(longWord);
  expect(engineTables(stored)).toEqual([[headings, expected, secondRow]]);
});

async function readPlaceTable(
  place: string,
  table: Locator,
  testInfo: TestInfo
): Promise<Record<string, string>> {
  await expect(table, `${place}: one table`).toHaveCount(1);
  await expect(table, `${place}: table is drawn`).toBeVisible();
  await expect(table.locator("tr"), `${place}: row count`).toHaveCount(6);
  await expect(
    table.locator("[data-markdown-table-header-text] > p"),
    `${place}: column headers`
  ).toHaveText([...PLACE_HEADERS]);
  const reading = await readTable(place, table);
  const measured = await table.evaluate(
    async (element, { capEm, place }) => {
      await document.fonts.ready;
      const scrollBox = element.closest("[data-markdown-table-scroll]");
      if (!(scrollBox instanceof HTMLElement)) {
        throw new Error(`${place}: table has no [data-markdown-table-scroll]`);
      }
      const cells = [
        ["header cell", "th:first-child", "[data-markdown-table-header-text] > p"],
        ["body cell", "td:nth-child(2)", ":scope > p"],
        ["right-aligned cell", "td:nth-child(3)", ":scope > p"],
      ] as const;
      const look: Record<string, string> = {};
      for (const [label, selector, words] of cells) {
        const cell = element.querySelector(selector);
        const paragraph = cell?.querySelector(words);
        if (cell == null || paragraph == null) {
          throw new Error(`${place}: no paragraph in ${label} (${selector})`);
        }
        const style = getComputedStyle(cell);
        const paragraphStyle = getComputedStyle(paragraph);
        for (const side of ["top", "right", "bottom", "left"]) {
          look[`${label} border-${side}-width`] = style.getPropertyValue(`border-${side}-width`);
          look[`${label} border-${side}-color`] = style.getPropertyValue(`border-${side}-color`);
          look[`${label} padding-${side}`] = style.getPropertyValue(`padding-${side}`);
          const margin = `margin-${side}`;
          look[`${label} paragraph ${margin}`] = paragraphStyle.getPropertyValue(margin);
        }
        if (label === "header cell") {
          look[`${label} font-weight`] = style.fontWeight;
          look[`${label} background-color`] = style.backgroundColor;
        }
        if (label === "right-aligned cell") look[`${label} text-align`] = style.textAlign;
      }
      // Count only body rows: the editor puts the header in the same tbody.
      const shortCell = element.querySelectorAll("tr > td:nth-child(3)")[1];
      const short = shortCell?.querySelector(":scope > p");
      if (shortCell == null || short == null) {
        throw new Error(`${place}: no paragraph in the short right-aligned cell`);
      }
      const range = document.createRange();
      range.selectNodeContents(short);
      const text = range.getBoundingClientRect();
      const bounds = shortCell.getBoundingClientRect();
      const shortStyle = getComputedStyle(shortCell);
      const header = element.querySelector("th:nth-child(2)");
      const long = element.querySelector("td:nth-child(2) > p");
      if (header === null || long === null) throw new Error(`${place}: no long column`);
      const style = getComputedStyle(header);
      const cap = capEm * Number.parseFloat(getComputedStyle(long).fontSize);
      return {
        alignment: {
          leftGap: text.left - bounds.left - Number.parseFloat(shortStyle.paddingLeft),
          rightGap: bounds.right - text.right - Number.parseFloat(shortStyle.paddingRight),
        },
        columns: Array.from(element.querySelectorAll("tr"), (row) => row.children.length),
        look,
        words: long.textContent?.trim().split(/\s+/u).length,
        width: {
          actual: header.getBoundingClientRect().width,
          client: scrollBox.clientWidth,
          expected:
            cap +
            Number.parseFloat(style.paddingLeft) +
            Number.parseFloat(style.paddingRight) +
            Number.parseFloat(style.borderLeftWidth) +
            Number.parseFloat(style.borderRightWidth),
          overflow: getComputedStyle(scrollBox).overflowX,
          scroll: scrollBox.scrollWidth,
        },
      };
    },
    { capEm: CAP_EM, place }
  );
  const { alignment, columns, look, width, words } = measured;
  expect(columns, `${place}: four columns in every row`).toEqual([4, 4, 4, 4, 4, 4]);
  expect(words, `${place}: a 60-word cell`).toBe(60);
  expectPixels(width.actual, width.expected, `${place}: capped column`);
  expect(width.overflow, `${place}: the scroll box allows sideways scrolling`).toBe("auto");
  expect(
    width.scroll,
    `${place}: table content exceeds its ${width.client}px frame`
  ).toBeGreaterThan(width.client);
  await keepReading(place, reading, testInfo);
  expect(expectLayout(place, reading), `${place}: the table's layout`).toBe("scroll");
  await test.step(`${place}: page does not scroll sideways`, () => assertPageFits(table.page()));
  expect(look["right-aligned cell text-align"], `${place}: right-aligned cell text-align`).toBe(
    "right"
  );
  expectPixels(alignment.rightGap, 0, `${place}: short text hugs the right edge`);
  expect(alignment.leftGap, `${place}: right-aligned text has room to move`).toBeGreaterThan(10);
  return look;
}

const placeGroups: Record<Exclude<TablePlaceGroup, "control-posts">, string> = {
  agents: "Agents rows, live turns, and broadcasts",
  conversation: "Activity, Conversation, and the new issue page's turns and handoffs",
  documents: "decision, review, margin, backlink, and component prose",
  editors: "the five editor mounts",
  inbox: "Inbox and Answers posts",
};

test.describe("a Markdown table takes its frame's width before it scrolls, in each place that draws it", () => {
  for (const [group, title] of Object.entries(placeGroups)) {
    // SLOW(>=2s): opens the spec, then writes fixtures and visits the group's browser routes.
    // @webkit @firefox: each engine must size each host's table from its columns' one-line
    // widths and keep what overflows inside the table's own box.
    test(`${title} @phone @webkit @firefox`, async ({ browser, page }, testInfo) => {
      // At this desktop width the Inbox draws its split pane and wider hosts still overflow.
      if (!isPhone(page)) await page.setViewportSize({ ...DESKTOP, width: READING_PANE_WIDTH });
      let specLook: Record<string, string> | undefined;
      await visitTablePlaces(
        browser,
        page,
        testInfo.project.name,
        group as TablePlaceGroup,
        placeTable,
        async (place, table) => {
          const look = await readPlaceTable(place, table, testInfo);
          if (place === SPEC_TABLE_PLACE) {
            specLook = look;
            return;
          }
          if (specLook === undefined) throw new Error(`${place}: spec table was not read first`);
          for (const [property, value] of Object.entries(specLook)) {
            expect(look[property], `${place}: ${property}`).toBe(value);
          }
        }
      );
    });
  }
});
