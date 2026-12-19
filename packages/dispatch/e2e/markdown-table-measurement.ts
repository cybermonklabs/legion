import { nextFrames } from "./frames";
import { CAP_EM, expectPixels } from "./markdown-table-seed";
import { settledValue, standingValue } from "./settled";
import { expect, type Locator, type TestInfo } from "./test";

/** The tolerance of a width's read: 1 px, and the float error of a difference of two subpixel
 *  lengths. */
export const WIDTH_TOLERANCE = 1.001;

/** One column of a table as the page draws it, and its cells' widths on one line. */
export interface ColumnReading {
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
export interface TableReading {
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
export async function readTable(where: string, table: Locator): Promise<TableReading> {
  await expect(
    table.locator("xpath=ancestor::*[@data-markdown-pending]"),
    `${where}: the table's body has drawn all of its words`
  ).toHaveCount(0);
  await table.evaluate(() => document.fonts.ready.then(() => undefined));
  // A face lands in the frame after it loads, and the page may answer it in the frame after.
  await nextFrames(table.page());
  // A host can draw its Markdown again after these waits, each time with a new table, as the
  // look's read in `readPlaceTable` meets too: a read of a table that has left the page answers
  // nothing, and the table is found again.
  return settledValue(`${where}: the table's widths`, () =>
    standingValue(`${where}: the table`, () => readTableOnce(table))
  );
}

/** One read of `table`'s boxes and the probe's widths (`readTable`), which waits for nothing:
 *  `readTable` has waited for the fonts and two frames before its poll. It answers `null` for a
 *  table that has left the page. */
function readTableOnce(table: Locator): Promise<TableReading | null> {
  return table.evaluate(
    (element, { attribute, em, sheet }) => {
      if (!(element instanceof HTMLTableElement)) throw new Error("expected a table");
      if (!element.isConnected) return null;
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
    { attribute: PROBE_ATTRIBUTE, em: CAP_EM, sheet: PROBE_SHEET }
  );
}

/** Logs `reading` and attaches it, for a person to read. */
export async function keepReading(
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
export type TableLayout = "one line" | "frame" | "scroll";

/**
 * A table's layout, read against the probe's widths: where its columns' one-line widths fit in
 * the frame, the table is as wide as its text; where only their narrowest widths fit, its first
 * row is as wide as the frame, each column is at least its narrowest width and only a column
 * whose words wrap is wider than that; otherwise it scrolls in its own box, each column at its
 * narrowest width. Each width holds within `tolerance` px. Answers the layout it read.
 */
export function expectLayout(
  where: string,
  reading: TableReading,
  tolerance = WIDTH_TOLERANCE
): TableLayout {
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
    ).toBeGreaterThan(tolerance);
  }
  expect(reading.overflow, `${where}: the frame's scroll box allows sideways scrolling`).toBe(
    "auto"
  );
  const column = (at: number) => `${where}: column ${at + 1} (${columns[at]?.heading})`;
  if (oneLineWidth <= frame) {
    expect(scroll, `${where}: a table whose text fits does not scroll`).toBeLessThanOrEqual(
      client + 1
    );
    expectPixels(reading.width, oneLineWidth, `${where}: as wide as its text`, tolerance);
    for (const [at, { content }] of columns.entries()) {
      const width = oneLine[at] ?? 0;
      expectPixels(content, width, `${column(at)}: its one-line width`, tolerance);
    }
    return "one line";
  }
  if (narrowestWidth <= frame) {
    const fits = `${where}: a table whose narrowest widths fit does not scroll`;
    expect(scroll, fits).toBeLessThanOrEqual(client + 1);
    expectPixels(reading.row, frame, `${where}: the first row is the frame`, tolerance);
    for (const [at, { content }] of columns.entries()) {
      const least = narrowest[at] ?? 0;
      expect(content, `${column(at)}: at least its narrowest width`).toBeGreaterThanOrEqual(
        least - tolerance
      );
      if ((oneLine[at] ?? 0) <= least) {
        const kept = `${column(at)}: its words do not wrap, so it is no wider than its narrowest`;
        expect(content, kept).toBeLessThanOrEqual(least + tolerance);
      }
    }
    return "frame";
  }
  expect(scroll, `${where}: the table is wider than its frame`).toBeGreaterThan(client + 1);
  expect(reading.scrolls, `${where}: the table scrolls sideways in its own box`).toBe(true);
  for (const [at, { content }] of columns.entries()) {
    const least = narrowest[at] ?? 0;
    expectPixels(content, least, `${column(at)}: its narrowest width`, tolerance);
  }
  return "scroll";
}
