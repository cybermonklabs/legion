import { settledValue } from "./settled";
import type { Page } from "./test";

export const COLUMN_WIDTHS = [1024, 1280, 1440, 1600, 1920] as const;

export const PHONE_SIZE = { height: 844, width: 390 } as const;

export const BESIDE_THE_PAGE = {
  Navigation: 'aside[aria-label="Navigation"]:not([role="dialog"])',
  "the Navigation's rail": '[data-testid="sidebar-rail"]',
  "the margin": "aside#review-margin",
  "the margin's rail": '[data-testid="margin-rail"]',
} as const;

export const NAVIGATION = ':is(aside, [role="dialog"])[aria-label="Navigation"]';
export const NAVIGATION_DRAWER = '[role="dialog"][aria-label="Navigation"]';

export interface ColumnAsk {
  readonly float: string;
  readonly column: string;
  readonly box?: "content" | "border";
  readonly beside?: Readonly<Record<string, string>>;
  readonly under?: Readonly<Record<string, string>>;
  readonly centred?: boolean;
}

interface ColumnReading {
  readonly float: { left: number; right: number; top: number; bottom: number } | null;
  readonly column: { left: number; right: number; scrollBar: number } | null;
  readonly shown: string[];
  readonly met: string[];
  readonly drawnOver: string[];
}

function readColumn(ask: ColumnAsk): ColumnReading {
  const elementOf = (selector: string): Element | null =>
    [...document.querySelectorAll(selector)].find((element) => {
      const box = element.getBoundingClientRect();
      return box.width >= 1 && box.height >= 1;
    }) ?? null;
  const meets = (a: DOMRect, b: DOMRect): boolean =>
    Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 &&
    Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1;
  const floatElement = elementOf(ask.float);
  const float = floatElement?.getBoundingClientRect() ?? null;
  const columnElement = elementOf(ask.column);
  let column: ColumnReading["column"] = null;
  if (columnElement instanceof HTMLElement) {
    const box = columnElement.getBoundingClientRect();
    const style = getComputedStyle(columnElement);
    const padding = box.left + columnElement.clientLeft;
    const scrollBar =
      columnElement.offsetWidth -
      columnElement.clientWidth -
      columnElement.clientLeft -
      parseFloat(style.borderRightWidth);
    column =
      ask.box === "border"
        ? { left: Math.round(box.left), right: Math.round(box.right), scrollBar }
        : {
            left: Math.round(padding + parseFloat(style.paddingLeft)),
            right: Math.round(padding + columnElement.clientWidth - parseFloat(style.paddingRight)),
            scrollBar,
          };
  }
  const shown: string[] = [];
  const met: string[] = [];
  for (const [name, selector] of Object.entries(ask.beside ?? {})) {
    const box = elementOf(selector)?.getBoundingClientRect();
    if (box === undefined) continue;
    shown.push(name);
    if (float !== null && meets(float, box)) met.push(name);
  }
  const drawnOver: string[] = [];
  for (const [name, selector] of Object.entries(ask.under ?? {})) {
    const box = elementOf(selector)?.getBoundingClientRect();
    if (box === undefined) continue;
    shown.push(name);
    if (float === null || floatElement === null) continue;
    for (const y of [float.top + 2, (float.top + float.bottom) / 2, float.bottom - 2]) {
      for (const x of [float.left + 8, (float.left + float.right) / 2, float.right - 8]) {
        if (x < box.left || x > box.right || y < box.top || y > box.bottom) continue;
        const top = document.elementFromPoint(x, y);
        if (top !== null && floatElement.contains(top))
          drawnOver.push(`${name} at ${Math.round(x)},${Math.round(y)}`);
      }
    }
  }
  return {
    column,
    drawnOver,
    float:
      float === null
        ? null
        : {
            bottom: Math.round(float.bottom),
            left: Math.round(float.left),
            right: Math.round(float.right),
            top: Math.round(float.top),
          },
    met,
    shown,
  };
}

const SCROLL_BAR = "scroll bar of the column's own";

export async function columnProblems(
  page: Page,
  cell: string,
  ask: ColumnAsk,
  needs: readonly string[] = [],
  poll?: { intervals: number[]; timeout: number }
): Promise<string[]> {
  const reading = await settledValue(
    `${cell}: the float against its column`,
    () => page.evaluate(readColumn, ask),
    poll
  );
  const { column, float } = reading;
  const problems = needs
    .filter((name) =>
      name === SCROLL_BAR ? (column?.scrollBar ?? 0) < 1 : !reading.shown.includes(name)
    )
    .map((name) => `${cell}: no ${name} drawn`);
  if (float === null) return [...problems, `${cell}: no float drawn (${ask.float})`];
  if (column === null) return [...problems, `${cell}: no column drawn (${ask.column})`];
  const place = `x ${float.left}-${float.right} in a column at x ${column.left}-${column.right}`;
  if (float.left < column.left - 1) problems.push(`${cell}: starts left of its column, ${place}`);
  if (float.right > column.right + 1) problems.push(`${cell}: ends right of its column, ${place}`);
  if (ask.centred === true) {
    const off = (float.left + float.right) / 2 - (column.left + column.right) / 2;
    if (Math.abs(off) > 1) problems.push(`${cell}: ${Math.round(off)}px off centre, ${place}`);
  }
  for (const name of reading.met) problems.push(`${cell}: meets ${name}, ${place}`);
  for (const point of reading.drawnOver) problems.push(`${cell}: drawn over ${point}`);
  return problems;
}
