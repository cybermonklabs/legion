import { nextFrames } from "./frames";
import { settledValue, standingValue } from "./settled";
import { expect, type Locator } from "./test";

export const WIDTH_TOLERANCE = 1.001;
const PX_TOLERANCE = 2;
const NARROWEST_EM = 24;

interface ColumnReading {
  content: number;
  em24: number;
  heading: string;
  lines: number[];
  narrowests: number[];
  oneLines: number[];
  padding: number;
}

export interface TableReading {
  border: number;
  client: number;
  columns: ColumnReading[];
  frame: number;
  lastColumnRevealed: boolean;
  overflow: string;
  page: { client: number; scroll: number };
  reference?: { em24: number; whole: number; width: number };
  row: number;
  scroll: number;
  scrolls: boolean;
  tableWidth: number;
  width: number;
}

export type TableLayout = "one line" | "frame" | "scroll";

export function expectPixels(
  actual: number,
  expected: number,
  message: string,
  tolerance = PX_TOLERANCE
): void {
  expect(
    Math.abs(actual - expected),
    `${message}: ${actual}px, expected ${expected}px`
  ).toBeLessThanOrEqual(tolerance);
}

export async function readTable(where: string, table: Locator): Promise<TableReading> {
  await expect(table, `${where}: the table is visible`).toBeVisible();
  await expect(
    table.locator("xpath=ancestor::*[@data-markdown-pending]"),
    `${where}: the table's body has drawn all of its words`
  ).toHaveCount(0);
  await table.evaluate(() => document.fonts.ready.then(() => undefined));
  await nextFrames(table.page());
  return settledValue(`${where}: the table's widths`, () =>
    standingValue(`${where}: the table`, () => readTableOnce(where, table))
  );
}

function readTableOnce(where: string, table: Locator): Promise<TableReading | null> {
  return table.evaluate(
    (element, { em, where }) => {
      if (!(element instanceof HTMLTableElement)) throw new Error(`${where}: expected a table`);
      if (!element.isConnected) return null;
      const box = element.closest<HTMLElement>("[data-markdown-table-scroll]");
      if (box === null || box === element) throw new Error(`${where}: no table scroll box`);
      const px = (value: string): number => Number.parseFloat(value) || 0;
      let holder = box.parentElement;
      while (holder !== null && ["contents", "inline"].includes(getComputedStyle(holder).display)) {
        holder = holder.parentElement;
      }
      if (holder === null) throw new Error(`${where}: the scroll box has no containing block`);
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
      const rows = Array.from(element.rows).filter((row) => row.getClientRects().length > 0);
      const firstRow = rows[0];
      const lastCell = firstRow?.cells[firstRow.cells.length - 1];
      if (firstRow === undefined || lastCell === undefined) {
        throw new Error(`${where}: the table has no first row with cells`);
      }
      const cells = rows.map((row) =>
        Array.from(row.cells, (cell) => {
          const header = cell.querySelector("[data-markdown-table-header-text]");
          const paragraph = (header ?? cell).querySelector(":scope > p");
          if (paragraph === null) throw new Error(`${where}: a cell holds no paragraph`);
          const controls = cell.querySelector("[data-markdown-table-header-controls]");
          const controlsWidth = controls?.getBoundingClientRect().width ?? 0;
          const headerRow = header?.parentElement;
          const gap = headerRow == null ? 0 : px(getComputedStyle(headerRow).columnGap);
          const style = getComputedStyle(cell);
          return {
            cell,
            em24: em * px(style.fontSize),
            extra: controlsWidth > 0 ? controlsWidth + gap : 0,
            lines: linesOf(paragraph),
            paragraph,
            style,
          };
        })
      );
      const first = cells[0];
      const head = first?.[0];
      if (first === undefined || head === undefined) throw new Error(`${where}: no header cells`);
      const scrolling = document.scrollingElement ?? document.documentElement;
      const drawn = {
        border: px(head.style.borderLeftWidth),
        client: box.clientWidth,
        frame,
        overflow: getComputedStyle(box).overflowX,
        page: { client: scrolling.clientWidth, scroll: scrolling.scrollWidth },
        row: firstRow.getBoundingClientRect().width,
        scroll: box.scrollWidth,
        tableWidth: element.getBoundingClientRect().width,
        width: box.getBoundingClientRect().width,
      };
      const left = box.scrollLeft;
      box.scrollLeft = 0;
      const boxRight = box.getBoundingClientRect().left + box.clientLeft + box.clientWidth;
      const lastRightAtStart = lastCell.getBoundingClientRect().right;
      box.scrollLeft = box.scrollWidth;
      const scrolls = box.scrollLeft > 0;
      const lastColumnRevealed =
        lastRightAtStart > boxRight + 1 && lastCell.getBoundingClientRect().right <= boxRight + 1;
      box.scrollLeft = left;

      const title = element.querySelector<HTMLElement>("a.dispatch-reference");
      let reference: TableReading["reference"];
      if (title !== null) {
        const style = getComputedStyle(title);
        const probe = document.createElement("span");
        probe.textContent = title.innerText;
        probe.style.cssText = `position: absolute; visibility: hidden; width: max-content; white-space: nowrap; font: ${style.font}; letter-spacing: ${style.letterSpacing}`;
        const width = title.getBoundingClientRect().width;
        document.body.append(probe);
        reference = {
          em24: em * px(style.fontSize),
          whole: probe.getBoundingClientRect().width,
          width,
        };
        probe.remove();
      }

      const attribute = "data-markdown-table-width-probe";
      const probe = document.createElement("style");
      probe.textContent = `html[${attribute}] :is(th, td, [data-markdown-table-header-text]) > p { width: max-content !important; min-width: 0 !important; max-width: none !important; }`;
      document.head.append(probe);
      document.documentElement.setAttribute(attribute, "");
      let oneLines: number[][];
      try {
        oneLines = cells.map((row) =>
          row.map(({ paragraph }) => paragraph.getBoundingClientRect().width)
        );
      } finally {
        document.documentElement.removeAttribute(attribute);
        probe.remove();
      }

      const shared = getComputedStyle(element).borderCollapse === "collapse" ? 2 : 1;
      const columns = first.map(({ cell, em24, paragraph, style }, column) => {
        const widths = cells.map((row, at) => {
          const found = row[column];
          const text = oneLines[at]?.[column];
          if (found === undefined || text === undefined) {
            throw new Error(`${where}: a row has no cell in column ${column + 1}`);
          }
          return {
            lines: found.lines,
            narrowest: Math.min(text, found.em24) + found.extra,
            oneLine: text + found.extra,
          };
        });
        const padding = px(style.paddingLeft) + px(style.paddingRight);
        const borders = (px(style.borderLeftWidth) + px(style.borderRightWidth)) / shared;
        return {
          content: cell.getBoundingClientRect().width - padding - borders,
          em24,
          heading: paragraph.textContent?.trim() ?? "",
          lines: widths.map(({ lines }) => lines),
          narrowests: widths.map(({ narrowest }) => narrowest),
          oneLines: widths.map(({ oneLine }) => oneLine),
          padding,
        };
      });
      return { ...drawn, columns, lastColumnRevealed, reference, scrolls };
    },
    { em: NARROWEST_EM, where }
  );
}

export function expectLayout(where: string, reading: TableReading): TableLayout {
  const { client, columns, frame, scroll, tableWidth } = reading;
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
  expect(reading.overflow, `${where}: the table's wrapper scrolls when needed`).toBe("auto");
  expect(reading.width, `${where}: the scroll box stays inside its frame`).toBeLessThanOrEqual(
    frame + WIDTH_TOLERANCE
  );
  const column = (at: number) => `${where}: column ${at + 1} (${columns[at]?.heading})`;
  if (oneLineWidth <= frame) {
    expect(scroll, `${where}: a table whose text fits does not scroll`).toBeLessThanOrEqual(
      client + 1
    );
    expectPixels(tableWidth, oneLineWidth, `${where}: as wide as its text`, WIDTH_TOLERANCE);
    for (const [at, { content }] of columns.entries()) {
      expectPixels(content, oneLine[at] ?? 0, `${column(at)}: its one-line width`, WIDTH_TOLERANCE);
    }
    return "one line";
  }
  if (narrowestWidth <= frame) {
    const fits = `${where}: a table whose narrowest widths fit does not scroll`;
    expect(scroll, fits).toBeLessThanOrEqual(client + 1);
    expectPixels(reading.row, frame, `${where}: the first row fills its frame`, WIDTH_TOLERANCE);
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
  expect(reading.lastColumnRevealed, `${where}: scrolling reveals the last column`).toBe(true);
  for (const [at, { content }] of columns.entries()) {
    expectPixels(
      content,
      narrowest[at] ?? 0,
      `${column(at)}: its narrowest width`,
      WIDTH_TOLERANCE
    );
  }
  return "scroll";
}
