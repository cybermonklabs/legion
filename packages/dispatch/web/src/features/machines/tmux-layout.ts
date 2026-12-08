import { TMUX_LAYOUT_MAX } from "@legion/contracts/dispatch-api-constants";

/**
 * tmux's tiled `window_layout` string, read into the boxes it names. tmux writes it in one of two
 * forms, and both read to the same `TmuxLayout`. While a pane is zoomed, the string still holds
 * the window's whole saved tiled layout, the zoomed pane at its saved size.
 *
 * The checksum form: four hex digits of checksum, a comma, then the root cell as
 * `<width>x<height>,<x>,<y>`. A cell followed by `[` is split top to bottom and one
 * followed by `{` is split left to right, each holding its children as a comma-separated list
 * inside the bracket; a cell with no bracket is a pane, and the number after it is the pane's id
 * without its leading `%`.
 *
 * The JSON form, which tmux 3.8 writes: an object whose `V` is 2 and whose `L` is the root cell. A
 * cell is an object whose `t` says what it is, `"h"` a split left to right, `"v"` one top to
 * bottom and `"p"` a pane, with its box in `w`, `h`, `x` and `y`. A split holds its children in
 * the array `c`, and a pane names its id, `%` and all, in `I`. A pane's other keys (`i`, `a`,
 * `l`) say nothing of where it is and are not read. A `V` other than 2 is not read either: this
 * reader knows only what that version's keys mean.
 *
 * `z` marks a floating JSON pane, including `z: 0`, and its `x` and `y` may be negative. Any cell
 * with that key, a split or the root among them, refuses the whole layout rather than that cell
 * alone: tmux writes a float into the list of children that holds the cell it was made from,
 * straight after that cell rather than after every tiled sibling, so the tree's order is not the
 * order its panes stack in, and a floating root holds a pane's box rather than the window's. The
 * tiled cells without the float are not the window tmux shows either.
 *
 * Every number is in terminal cells, as tmux states them. tmux spends one cell on the divider
 * between two panes and gives it to neither, so two panes beside each other in an 80-cell window
 * are 40 and 39 wide, and a drawing adds that cell back itself: this parser reports what tmux
 * wrote and invents no gap.
 *
 * The checksum is read for its shape and never recomputed. tmux's own checksum guards a layout a
 * person hands to `select-layout`; here the string came from tmux through a session's
 * registration, so a mismatch would say nothing a reader could act on, while a re-implementation
 * of it that was wrong in any corner would hide windows that draw perfectly well.
 */

/** A box in terminal cells, as the layout string states it. */
export interface TmuxBox {
  readonly width: number;
  readonly height: number;
  readonly x: number;
  readonly y: number;
}

/**
 * One pane of the window. `paneId` carries the leading `%` that the checksum form drops (`,5` is
 * `%5`) and the JSON form keeps, because every other side of the hop writes it that way —
 * `TmuxPlace.pane_id`, the pane's own `$TMUX_PANE`, `tmux list-panes` — so a reader matching a
 * session to a pane never has to know which side stripped it.
 */
export interface TmuxLayoutPane extends TmuxBox {
  readonly kind: "pane";
  readonly paneId: string;
}

export interface TmuxLayoutSplit extends TmuxBox {
  readonly kind: "split";
  /**
   * `rows` for `[` and the JSON form's `"v"`, whose children sit one above the next; `columns`
   * for `{` and `"h"`, whose children sit side by side. tmux's own words for these ("vertical",
   * "horizontal") name opposite things in `split-window` and in its documentation of the layout,
   * so neither is used here.
   */
  readonly into: "rows" | "columns";
  readonly children: readonly TmuxLayoutCell[];
}

export type TmuxLayoutCell = TmuxLayoutPane | TmuxLayoutSplit;

export interface TmuxLayout {
  readonly root: TmuxLayoutCell;
  /** Every pane in the window, in the order the layout string names them. */
  readonly panes: readonly TmuxLayoutPane[];
}

/** Where the read has reached in the string; the only mutable state of the parse. */
interface Cursor {
  readonly text: string;
  at: number;
}

const CHECKSUM = /^[0-9a-f]{4},/;

const JSON_FORM_VERSION = 2;

const PANE_ID = /^%\d+$/;

function isDigit(code: number): boolean {
  // `charCodeAt` past the end is NaN, which fails both bounds, so this also ends the string.
  return code >= 48 && code <= 57;
}

function readDigits(cursor: Cursor): number | undefined {
  const start = cursor.at;
  while (isDigit(cursor.text.charCodeAt(cursor.at))) {
    cursor.at += 1;
  }
  return cursor.at === start ? undefined : Number(cursor.text.slice(start, cursor.at));
}

function readLiteral(cursor: Cursor, literal: string): boolean {
  if (cursor.text[cursor.at] !== literal) {
    return false;
  }
  cursor.at += 1;
  return true;
}

function readChildren(cursor: Cursor, closer: "]" | "}"): TmuxLayoutCell[] | undefined {
  cursor.at += 1; // the opening bracket, which the caller has already read
  const children: TmuxLayoutCell[] = [];
  for (;;) {
    const child = readCell(cursor);
    if (child === undefined) {
      return undefined;
    }
    children.push(child);
    if (readLiteral(cursor, closer)) {
      return children;
    }
    if (!readLiteral(cursor, ",")) {
      return undefined;
    }
  }
}

function readCell(cursor: Cursor): TmuxLayoutCell | undefined {
  const width = readDigits(cursor);
  if (width === undefined || !readLiteral(cursor, "x")) {
    return undefined;
  }
  const height = readDigits(cursor);
  if (height === undefined || !readLiteral(cursor, ",")) {
    return undefined;
  }
  const x = readDigits(cursor);
  if (x === undefined || !readLiteral(cursor, ",")) {
    return undefined;
  }
  const y = readDigits(cursor);
  if (y === undefined) {
    return undefined;
  }
  // What follows the box says what the cell is: a bracket opens a split, a comma introduces the
  // pane id, and a cell that is neither is a cell tmux did not write.
  const opener = cursor.text[cursor.at];
  if (opener === "[" || opener === "{") {
    const children = readChildren(cursor, opener === "[" ? "]" : "}");
    return children === undefined
      ? undefined
      : {
          children,
          height,
          into: opener === "[" ? "rows" : "columns",
          kind: "split",
          width,
          x,
          y,
        };
  }
  if (!readLiteral(cursor, ",")) {
    return undefined;
  }
  const paneNumber = readDigits(cursor);
  return paneNumber === undefined
    ? undefined
    : { height, kind: "pane", paneId: `%${paneNumber}`, width, x, y };
}

/** Reads the checksum form whole: its checksum, then one root cell and nothing after it. */
function readChecksumLayout(layout: string): TmuxLayoutCell | undefined {
  if (!CHECKSUM.test(layout)) {
    return undefined;
  }
  const cursor: Cursor = { at: 5, text: layout };
  const root = readCell(cursor);
  return cursor.at === layout.length ? root : undefined;
}

function isCellCount(value: unknown): value is number {
  return typeof value === "number" && Number.isSafeInteger(value) && value >= 0;
}

function readJsonCell(value: unknown): TmuxLayoutCell | undefined {
  if (typeof value !== "object" || value === null || "z" in value) {
    return undefined;
  }
  const {
    t: type,
    w: width,
    h: height,
    x,
    y,
    c: children,
    I: paneId,
  } = value as Record<string, unknown>;
  if (!isCellCount(width) || !isCellCount(height) || !isCellCount(x) || !isCellCount(y)) {
    return undefined;
  }
  if (type === "p") {
    // A pane that holds children is a cell tmux did not write, as is one without its id.
    return children === undefined && typeof paneId === "string" && PANE_ID.test(paneId)
      ? { height, kind: "pane", paneId, width, x, y }
      : undefined;
  }
  if ((type !== "h" && type !== "v") || !Array.isArray(children) || children.length === 0) {
    return undefined;
  }
  const cells: TmuxLayoutCell[] = [];
  for (const child of children) {
    const cell = readJsonCell(child);
    if (cell === undefined) {
      return undefined;
    }
    cells.push(cell);
  }
  return {
    children: cells,
    height,
    into: type === "v" ? "rows" : "columns",
    kind: "split",
    width,
    x,
    y,
  };
}

/**
 * Reads the JSON form whole: one object of the version this reader knows, holding its root. The
 * caller hands it only a string that opens with `{`, which `JSON.parse` reads as an object or
 * refuses.
 */
function readJsonLayout(layout: string): TmuxLayoutCell | undefined {
  let document: unknown;
  try {
    document = JSON.parse(layout);
  } catch {
    return undefined;
  }
  const { V: version, L: root } = document as Record<string, unknown>;
  return version === JSON_FORM_VERSION ? readJsonCell(root) : undefined;
}

function collectPanes(cell: TmuxLayoutCell, into: TmuxLayoutPane[]): void {
  if (cell.kind === "pane") {
    into.push(cell);
    return;
  }
  for (const child of cell.children) {
    collectPanes(child, into);
  }
}

/**
 * Reads a tiled `window_layout` string of either form into its root cell and its panes, or answers
 * undefined for a string neither form covers whole — a truncated or unbalanced one, a cell that
 * is neither a pane nor a split, anything after the root cell, a floating JSON cell or another
 * JSON version — and for one longer than `TMUX_LAYOUT_MAX`, whatever it holds. A layout holding
 * a floating cell is refused whole, never read as its tiled cells alone.
 */
export function parseTmuxLayout(layout: string): TmuxLayout | undefined {
  // The cap is read here and not taken on trust from the sender. A session's client drops a
  // longer layout before it registers one, but the listener stores whatever a session sends and
  // Dispatch answers it unchanged, so a client with a session bearer could register a string
  // nested about one level per eight characters - and `readCell`/`readChildren` recurse once per
  // level, as `readJsonCell` does for each level of the JSON form, which would overflow the stack
  // of every reader of that machine's page.
  if (layout.length > TMUX_LAYOUT_MAX) {
    return undefined;
  }
  // A JSON form opens its object where a checksum form has its first hex digit.
  const root = layout.startsWith("{") ? readJsonLayout(layout) : readChecksumLayout(layout);
  if (root === undefined) {
    return undefined;
  }
  const panes: TmuxLayoutPane[] = [];
  collectPanes(root, panes);
  return { panes, root };
}
