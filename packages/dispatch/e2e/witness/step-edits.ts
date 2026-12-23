import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { StepEdit, WitnessStep } from "./cases";
import { expectationOf, holdsWord } from "./judge";

const CELLS: Readonly<Partial<Record<string, true>>> = { table_cell: true, table_header: true };
const ROWS: Readonly<Partial<Record<string, true>>> = { table_header_row: true, table_row: true };
const LISTS: Readonly<Partial<Record<string, true>>> = { bullet_list: true, ordered_list: true };

export function textOf(node: DocumentJSON | undefined): string {
  if (node === undefined) return "";
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

interface Placed {
  readonly node: DocumentJSON;
  readonly above: readonly DocumentJSON[];
}

function placedNodes(tree: DocumentJSON): Placed[] {
  const placed: Placed[] = [];
  const visit = (node: DocumentJSON, above: readonly DocumentJSON[]) => {
    placed.push({ above, node });
    for (const child of node.content ?? []) visit(child, [...above, node]);
  };
  visit(tree, []);
  return placed;
}

export function paragraphReading(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => node.type === "paragraph" && textOf(node) === text
  );
  return found?.node;
}

function itemPlaced(tree: DocumentJSON, text: string): Placed | undefined {
  return placedNodes(tree).find(
    ({ node }) => node.type === "list_item" && textOf(node.content?.[0]).includes(text)
  );
}

export function itemReading(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => node.type === "list_item" && textOf(node.content?.[0]) === text
  );
  return found?.node;
}

function cellHolding(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => Object.hasOwn(CELLS, node.type) && textOf(node).includes(text)
  );
  return found?.node;
}

function tablesOf(tree: DocumentJSON): DocumentJSON[] {
  return placedNodes(tree)
    .filter(({ node }) => node.type === "table")
    .map(({ node }) => node);
}

function rowsOf(table: DocumentJSON): DocumentJSON[] {
  return (table.content ?? []).filter((row) => Object.hasOwn(ROWS, row.type));
}

export function tableHolding(
  tree: DocumentJSON,
  text: string
): { readonly table: DocumentJSON; readonly at: number; readonly row: number } | undefined {
  for (const [at, table] of tablesOf(tree).entries()) {
    const row = rowsOf(table).findIndex((candidate) =>
      (candidate.content ?? []).some((cell) => textOf(cell) === text)
    );
    if (row >= 0) return { at, row, table };
  }
  return undefined;
}

export function blockIdOf(node: DocumentJSON | undefined, what: string): string {
  const id = node?.attrs?.blockId;
  if (typeof id !== "string" || id === "") throw new Error(`${what} carries no block id`);
  return id;
}

interface Shape {
  readonly type: string;
  readonly checked?: boolean | null;
  readonly text?: string;
  readonly marks?: readonly string[];
  readonly content?: readonly Shape[];
}

function shapeOf(node: DocumentJSON, withText = true): Shape {
  if (node.type === "text") {
    if (!withText) return { type: "text" };
    const marks = (node.marks ?? []).map((mark) => mark.type).sort();
    return { marks, text: node.text ?? "", type: "text" };
  }
  const content: Shape[] = [];
  for (const child of node.content ?? []) {
    if (!withText && child.type === "text") continue;
    const shape = shapeOf(child, withText);
    const last = content.at(-1);
    const sameMarks = (last?.marks ?? []).join(",") === (shape.marks ?? []).join(",");
    if (shape.type === "text" && last?.type === "text" && sameMarks) {
      content[content.length - 1] = { ...last, text: `${last.text ?? ""}${shape.text ?? ""}` };
      continue;
    }
    content.push(shape);
  }
  const checked = node.attrs?.checked;
  const box = typeof checked === "boolean" ? checked : null;
  return {
    type: node.type,
    ...(node.type === "list_item" ? { checked: box } : {}),
    ...(content.length === 0 ? {} : { content }),
  };
}

function firstDifference(actual: Shape, wanted: Shape, path = "doc"): string | undefined {
  const own = (shape: Shape) => {
    const { checked, marks, text, type } = shape;
    return JSON.stringify({ checked, marks, text, type });
  };
  if (own(actual) !== own(wanted)) {
    return `${path} is ${own(actual)} where ${own(wanted)} was wanted`;
  }
  const have = actual.content ?? [];
  const want = wanted.content ?? [];
  for (let index = 0; index < Math.max(have.length, want.length); index += 1) {
    const child = have[index];
    const wantedChild = want[index];
    const at = `${path} > ${(child ?? wantedChild)?.type ?? "?"}[${index}]`;
    if (child === undefined) return `${at} is missing`;
    if (wantedChild === undefined) return `${at} is there and was not wanted`;
    const difference = firstDifference(child, wantedChild, at);
    if (difference !== undefined) return difference;
  }
  return undefined;
}

function withoutFirst(
  tree: DocumentJSON,
  matches: (node: DocumentJSON) => boolean
): DocumentJSON | undefined {
  let removed = false;
  const visit = (node: DocumentJSON): DocumentJSON => {
    if (node.content === undefined) return node;
    const content: DocumentJSON[] = [];
    for (const child of node.content) {
      if (!removed && matches(child)) {
        removed = true;
        continue;
      }
      content.push(removed ? child : visit(child));
    }
    return { ...node, content };
  };
  const out = visit(tree);
  return removed ? out : undefined;
}

function replaced(
  tree: DocumentJSON,
  changes: ReadonlyMap<DocumentJSON, DocumentJSON>
): DocumentJSON {
  const change = changes.get(tree);
  if (change !== undefined) return change;
  if (tree.content === undefined) return tree;
  return { ...tree, content: tree.content.map((child) => replaced(child, changes)) };
}

export interface CellPlace {
  readonly row: number;
  readonly column: number;
}

export interface TableShapeChange {
  readonly table: number;
  readonly cellsPerRow: { readonly before: readonly number[]; readonly after: readonly number[] };
  readonly dropped: CellPlace & { readonly text: string };
  readonly target: CellPlace & { readonly text: string };
  readonly padded: readonly (CellPlace & { readonly type: string })[];
}

export function draggedTableShape(
  edit: Extract<StepEdit, { kind: "dragged-to-new-cell" }>,
  before: DocumentJSON,
  after: DocumentJSON
): { readonly shape: TableShapeChange } | { readonly why: string } {
  const source = placedNodes(before).find(
    ({ above, node }) =>
      node.type === "paragraph" &&
      textOf(node) === edit.text &&
      !above.some((parent) => parent.type === "table")
  )?.node;
  if (source === undefined) {
    return { why: `the tree before holds no paragraph reading ${edit.text} outside a table` };
  }
  const found = tableHolding(before, edit.cell);
  if (found === undefined) {
    return { why: `the tree before holds no table with a cell reading ${edit.cell}` };
  }
  const cellsOf = (row: DocumentJSON | undefined) => row?.content ?? [];
  const rows = rowsOf(found.table);
  const targetRow = cellsOf(rows[found.row]);
  const column = targetRow.findIndex((cell) => textOf(cell) === edit.cell);
  const target = targetRow[column];
  const dropped: DocumentJSON = {
    content: [{ content: source.content ?? [], type: "paragraph" }],
    type: target.type,
  };
  const padded: (CellPlace & { readonly type: string })[] = [];
  const wantedRows = rows.map((row, index): DocumentJSON => {
    const cells = cellsOf(row);
    if (index === found.row) {
      return { ...row, content: [...cells.slice(0, column), dropped, ...cells.slice(column)] };
    }
    const type = cells.at(-1)?.type ?? "table_cell";
    padded.push({ column: cells.length, row: index, type });
    return { ...row, content: [...cells, { content: [{ type: "paragraph" }], type }] };
  });
  const wanted = replaced(
    before,
    new Map<DocumentJSON, DocumentJSON>([
      [source, { ...source, content: [] }],
      [found.table, { ...found.table, content: wantedRows }],
    ])
  );
  const difference = firstDifference(shapeOf(after), shapeOf(wanted));
  if (difference !== undefined) {
    return {
      why: `the tree is not the one before with ${edit.text} moved to a new cell before ${edit.cell} and every other row padded: ${difference}`,
    };
  }
  const kept = cellsOf(rowsOf(tablesOf(after)[found.at])[found.row])[column + 1];
  if (kept.content?.[0]?.attrs?.blockId !== target.content?.[0]?.attrs?.blockId) {
    return {
      why: `the cell after the new one holds a paragraph reading ${edit.cell} with another block id, not the one ${edit.cell}'s cell held`,
    };
  }
  return {
    shape: {
      cellsPerRow: {
        after: wantedRows.map((row) => cellsOf(row).length),
        before: rows.map((row) => cellsOf(row).length),
      },
      dropped: { column, row: found.row, text: edit.text },
      padded,
      table: found.at,
      target: { column: column + 1, row: found.row, text: edit.cell },
    },
  };
}

function itemDepth(tree: DocumentJSON, text: string): number | undefined {
  const found = itemPlaced(tree, text);
  return found?.above.filter((node) => node.type === "list_item").length;
}

function stepWordsShown(step: WitnessStep, words: readonly string[]): string | undefined {
  const kept = step.deletes.words.filter((word) => holdsWord(words, word));
  if (kept.length > 0) return `the tree still holds ${kept.join(", ")}`;
  const missing = step.adds.filter((word) => !holdsWord(words, word));
  return missing.length > 0 ? `the tree holds no ${missing.join(", ")}` : undefined;
}

function wordsShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const had = expectationOf(before).words;
  const has = expectationOf(after).words;
  const why = stepWordsShown(step, has);
  if (why !== undefined) return why;
  const deleted = new Set(step.deletes.words);
  const lost = had.filter((word) => !deleted.has(word) && !holdsWord(has, word));
  return lost.length > 0 ? `the tree lost ${lost.join(", ")}` : undefined;
}

function editShapeShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const { edit } = step;
  switch (edit.kind) {
    case "paragraph-removed": {
      const wanted = withoutFirst(
        before,
        (node) => node.type === "paragraph" && textOf(node) === edit.text
      );
      if (wanted === undefined) return `the tree before holds no paragraph reading ${edit.text}`;
      const difference = firstDifference(shapeOf(after), shapeOf(wanted));
      return difference === undefined
        ? undefined
        : `the tree is not the one before less the paragraph ${edit.text}: ${difference}`;
    }
    case "row-removed": {
      const was = tableHolding(before, edit.text);
      if (was === undefined) {
        return `the tree before holds no table with a cell reading ${edit.text}`;
      }
      const table = tablesOf(after)[was.at];
      if (table === undefined) return "the table is gone";
      const wanted = rowsOf(was.table).length - 1;
      const rows = rowsOf(table).length;
      return rows === wanted
        ? undefined
        : `the table holds ${rows} rows where ${wanted} were wanted, so no row went`;
    }
    case "header-row-left-to-repair": {
      const was = tableHolding(before, edit.text);
      if (was === undefined || was.row !== 0) {
        return `the tree before holds no header row with a cell reading ${edit.text}`;
      }
      const table = tablesOf(after)[was.at];
      if (table === undefined) return "the table is gone";
      const [, body] = rowsOf(was.table);
      const rows = rowsOf(table);
      if (rows.length !== rowsOf(was.table).length - 1) {
        return `the table holds ${rows.length} rows where ${rowsOf(was.table).length - 1} were wanted, so no row went`;
      }
      const [first] = rows;
      if (first?.type !== "table_header_row") {
        return `the table's first row is a ${first?.type ?? "missing row"}, so no repair promoted a body row`;
      }
      return textOf(first) === textOf(body)
        ? undefined
        : `the header row reads ${textOf(first)}, not ${textOf(body)}, the first body row's text`;
    }
    case "typed": {
      const had = expectationOf(before).words;
      const at = had.findIndex((token) => token.includes(edit.quote));
      if (at < 0) return `the tree before holds no ${edit.quote}`;
      const wanted = had.map((token, index) => {
        if (index !== at) return token;
        return edit.edge === "after" ? `${token}${edit.text}` : `${edit.text}${token}`;
      });
      const has = expectationOf(after).words;
      if (JSON.stringify(has) !== JSON.stringify(wanted)) {
        return `the tree reads ${has.join(" ")} where ${wanted.join(" ")} was wanted`;
      }
      const difference = firstDifference(shapeOf(after, false), shapeOf(before, false));
      return difference === undefined
        ? undefined
        : `typing changed the tree's blocks: ${difference}`;
    }
    case "enter":
      return firstDifference(shapeOf(after), shapeOf(before)) === undefined
        ? `Enter at the end of ${edit.text} changed nothing`
        : undefined;
    case "pasted": {
      const first = step.adds[0] ?? "";
      const cell = cellHolding(after, edit.text);
      if (cell === undefined) return `no cell holds ${edit.text}`;
      return textOf(cell).includes(first)
        ? undefined
        : `the cell holding ${edit.text} holds no ${first}, so the paste went elsewhere`;
    }
    case "text-cut":
    case "cells-cut": {
      const difference = firstDifference(shapeOf(after, false), shapeOf(before, false));
      return difference === undefined
        ? undefined
        : `the cut changed the table's cells: ${difference}`;
    }
    case "dragged-to-new-cell": {
      const made = draggedTableShape(edit, before, after);
      return "why" in made ? made.why : undefined;
    }
    case "cell-split": {
      const cell = cellHolding(after, edit.text);
      if (cell === undefined) return `no cell holds ${edit.text}`;
      const children = (cell.content ?? []).map((child) => child.type);
      return children.length === 2 && children.every((type) => type === "paragraph")
        ? undefined
        : `the cell holding ${edit.text} holds ${children.join(", ") || "nothing"}`;
    }
    case "list-retyped": {
      const found = itemPlaced(after, edit.text);
      if (found === undefined) return `no item reads ${edit.text}`;
      const list = [...found.above].reverse().find((node) => Object.hasOwn(LISTS, node.type));
      return list?.type === edit.type
        ? undefined
        : `the list holding ${edit.text} is a ${list?.type ?? "no list"}, not a ${edit.type}`;
    }
    case "item-sunk":
    case "item-lifted": {
      const was = itemDepth(before, edit.text);
      const is = itemDepth(after, edit.text);
      if (was === undefined) return `the tree before holds no item reading ${edit.text}`;
      if (is === undefined) return `no item reads ${edit.text}`;
      const wanted = edit.kind === "item-sunk" ? was + 1 : was - 1;
      return is === wanted
        ? undefined
        : `the item reading ${edit.text} has ${is} items above it where ${wanted} were wanted`;
    }
    case "table-removed":
      return tablesOf(after).length === tablesOf(before).length - 1
        ? undefined
        : "the whole table was not removed";
    case "item-removed":
    case "list-removed":
    case "paragraph-inserted":
    case "document-replaced":
      return undefined;
  }
}

export function editShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  return wordsShown(step, before, after) ?? editShapeShown(step, before, after);
}

export function apiEditShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const why = stepWordsShown(step, expectationOf(after).words);
  if (why !== undefined) return why;
  if (step.edit.kind !== "paragraph-removed") return editShapeShown(step, before, after);
  const { text } = step.edit;
  const id = blockIdOf(paragraphReading(before, text), text);
  return placedNodes(after).some(({ node }) => node.attrs?.blockId === id)
    ? `the paragraph reading ${text} still has its element`
    : undefined;
}
