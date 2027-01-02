import { TMUX_LAYOUT_MAX } from "@legion/contracts/dispatch-api-constants";

export interface TmuxBox {
  readonly width: number;
  readonly height: number;
  readonly x: number;
  readonly y: number;
}

export interface TmuxLayoutPane extends TmuxBox {
  readonly kind: "pane";
  readonly paneId: string;
}

export interface TmuxLayoutSplit extends TmuxBox {
  readonly kind: "split";
  readonly into: "rows" | "columns";
  readonly children: readonly TmuxLayoutCell[];
}

export type TmuxLayoutCell = TmuxLayoutPane | TmuxLayoutSplit;

export interface TmuxLayout {
  readonly root: TmuxLayoutCell;
  readonly panes: readonly TmuxLayoutPane[];
}

interface Cursor {
  readonly text: string;
  at: number;
}

const CHECKSUM = /^[0-9a-f]{4},/;

const JSON_FORM_VERSION = 2;

const PANE_ID = /^%\d+$/;

function isDigit(code: number): boolean {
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
  cursor.at += 1;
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

export function parseTmuxLayout(layout: string): TmuxLayout | undefined {
  if (layout.length > TMUX_LAYOUT_MAX) {
    return undefined;
  }
  const root = layout.startsWith("{") ? readJsonLayout(layout) : readChecksumLayout(layout);
  if (root === undefined) {
    return undefined;
  }
  const panes: TmuxLayoutPane[] = [];
  collectPanes(root, panes);
  return { panes, root };
}
