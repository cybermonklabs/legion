/** Where a float stands against the column of the page it acts on
 *  (`web/src/hooks/useColumnEdges.ts`): the selection bar, `Jump to latest`, the shell's status
 *  corner and the chord indicator are fixed to the window, and each must stand inside that column
 *  - the bar centred on it - meet none of the boxes beside the page, and be drawn under a dialog
 *  over it. The rows that read it are in `e2e/table-controls-interactions.e2e.ts`,
 *  `e2e/conversation.e2e.ts` and `e2e/issue-page-p.e2e.ts`, and `e2e/agent-view-parts.e2e.ts`
 *  reads the live view's activity pane and its pills' lists against the same column. */
import { settledValue } from "./settled";
import type { Page } from "./test";

/** The widths a float is read at against its column: a small laptop's, below `xl`, where the
 *  Navigation is a drawer and the margin a sheet, and four desktops' from `xl`, where each stands
 *  beside the page as a column or as the rail it collapses to. */
export const COLUMN_WIDTHS = [1024, 1280, 1440, 1600, 1920] as const;

/** A phone's window, where the page's column is the window less the shell's inset. */
export const PHONE_SIZE = { height: 844, width: 390 } as const;

/** The shell's columns and rails beside the page, by the name a problem gives each: the
 *  Navigation's column and its collapsed rail, and the margin's column - its sheet at the foot
 *  below `xl` - and its collapsed rail. */
export const BESIDE_THE_PAGE = {
  Navigation: 'aside[aria-label="Navigation"]:not([role="dialog"])',
  "the Navigation's rail": '[data-testid="sidebar-rail"]',
  "the margin": "aside#review-margin",
  "the margin's rail": '[data-testid="margin-rail"]',
} as const;

/** The drawer the Navigation opens in over the page below `xl`. */
export const NAVIGATION_DRAWER = 'aside[role="dialog"][aria-label="Navigation"]';

/** What a reading asks: the float, the column, and the boxes it is read against, each by a CSS
 *  selector whose first match with a box answers. */
export interface ColumnAsk {
  /** The float. */
  readonly float: string;
  /** The element whose content box, less its own scroll bar, is the column the float stands in,
   *  or whose border box where `box` says so. */
  readonly column: string;
  /** Which box of `column` the float stands in: its content box, as a float of the page's column
   *  does; or its border box, as a float kept from the edges of the page's region does - the
   *  status corner, the chord indicator - which may stand in the gutter `<main>`'s padding keeps
   *  and is kept off what stands beside the page by `beside`. The content box where none. */
  readonly box?: "content" | "border";
  /** The boxes beside the page or the column, by name, that the float meets nowhere. */
  readonly beside?: Readonly<Record<string, string>>;
  /** The dialogs over the page, by name, drawn over the float wherever the two meet. */
  readonly under?: Readonly<Record<string, string>>;
  /** Whether the float stands centred on the column rather than anywhere inside it. */
  readonly centred?: boolean;
}

/** What a reading answers, in whole CSS pixels: the float's box and the column's edges, null
 *  where either has no box; the width of the column's own vertical scroll bar; each box of
 *  `beside` and `under` that has one, by name; each name of `beside` the float meets by more than
 *  1px on both axes; and each of the float's nine points - 8px in from each side and its centre,
 *  2px inside its top, its middle and 2px inside its bottom - that lies in a box of `under` and at
 *  which the float, not that dialog, is drawn. */
interface ColumnReading {
  readonly float: { left: number; right: number; top: number; bottom: number } | null;
  readonly column: { left: number; right: number; scrollBar: number } | null;
  readonly shown: string[];
  readonly met: string[];
  readonly drawnOver: string[];
}

/** Reads `ask` in the page in one task. Self-contained, so Playwright can send it to the page. */
function readColumn(ask: ColumnAsk): ColumnReading {
  // The first match with a box: a selector can match a copy of an element the page keeps hidden.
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
    // The padding box less any scroll bar of the column's own: `clientLeft` and `clientWidth`.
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

/** A name of `needs` (`columnProblems`): the column's own vertical scroll bar, which a browser
 *  launched without `--hide-scrollbars` draws. */
export const SCROLL_BAR = "scroll bar of the column's own";

/**
 * The problems of `ask` read on `page`, each prefixed with `cell`: no float or no column drawn, a
 * float that runs past either edge of the column by more than 1px, one off its centre by more
 * than 1px where `ask` asks it centred, each box of `beside` it meets, each point at which it is
 * drawn over a dialog of `under`, and each name of `needs` - a box of `beside` or `under`, or
 * `SCROLL_BAR`, the column's own vertical scroll bar - that is not drawn, since a reading that
 * found nothing to read the float against shows nothing. The page
 * is read once two readings a poll apart agree (`settledValue`), so a page still laying itself
 * out after a resize or a press is not read halfway; `poll` sets that poll's intervals and
 * timeout, for a float that shows for a moment only.
 */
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
