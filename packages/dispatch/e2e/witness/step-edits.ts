/** What a step's edit looks like in a page writer's own tree. `editShown` reads the tree the
 *  writer holds once a producer ran against the tree it held before, and answers why the tree does
 *  not show the step's edit (`StepEdit`, `cases.ts`), or undefined where it does: every word the
 *  step deletes gone, every word it adds there, every other word kept, and the edit's own shape -
 *  the paragraph's element gone, the row gone, the item moved. `gestures.ts` asks it of every
 *  producer candidate and of the producer a run makes its step with (`PreparedStep.shows`), so a
 *  producer that did something else, or nothing, is never taken for the step.
 *
 *  It also finds, by their text, the nodes a gesture aims at and an agent's write names, since the
 *  API addresses a block by its id (`blockIdOf`).
 *
 *  A tree is compared by its shape: each node's type, a list item's box state, and each run of
 *  text with its marks. No other attribute counts, so a block id the editor minted or a heading id
 *  it derived is no change, except where a check names the block it reads by its id
 *  (`apiEditShown`, `draggedTableShape`). Everything here is pure over its arguments, so the unit
 *  rows of `e2e/__tests__/witness-step-edits.test.ts` read it with no browser. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import type { StepEdit, WitnessStep } from "./cases";
import { expectationOf, holdsWord } from "./judge";
import type { ListType } from "./placement";

/** The cell types of a table, header cells included. */
const CELLS: Readonly<Partial<Record<string, true>>> = { table_cell: true, table_header: true };
/** The row types of a table, the header row included. */
const ROWS: Readonly<Partial<Record<string, true>>> = { table_header_row: true, table_row: true };
/** The list types. */
const LISTS: Readonly<Partial<Record<string, true>>> = { bullet_list: true, ordered_list: true };

/** The text of `node`: its text nodes' text, joined, as ProseMirror's `textContent` reads it. */
export function textOf(node: DocumentJSON | undefined): string {
  if (node === undefined) return "";
  return node.text ?? (node.content ?? []).map(textOf).join("");
}

/** One node of a tree with the nodes above it, outermost first. */
interface Placed {
  readonly node: DocumentJSON;
  readonly above: readonly DocumentJSON[];
}

/** Every node of `tree`, the tree itself first, in document order. */
function placedNodes(tree: DocumentJSON): Placed[] {
  const placed: Placed[] = [];
  const visit = (node: DocumentJSON, above: readonly DocumentJSON[]) => {
    placed.push({ above, node });
    for (const child of node.content ?? []) visit(child, [...above, node]);
  };
  visit(tree, []);
  return placed;
}

/** The first paragraph of `tree` whose whole text is `text`. */
export function paragraphReading(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => node.type === "paragraph" && textOf(node) === text
  );
  return found?.node;
}

/** The first top-level list of `tree` whose first item's first paragraph starts with `text`. */
export function topLevelList(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  return (tree.content ?? []).find(
    (node) =>
      Object.hasOwn(LISTS, node.type) && textOf(node.content?.[0]?.content?.[0]).startsWith(text)
  );
}

/** The first list item of `tree` whose first child's text holds `text`, with the nodes above it. */
function itemPlaced(tree: DocumentJSON, text: string): Placed | undefined {
  return placedNodes(tree).find(
    ({ node }) => node.type === "list_item" && textOf(node.content?.[0]).includes(text)
  );
}

/** The first list item of `tree` whose first paragraph's text holds `text`. */
export function itemHolding(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  return itemPlaced(tree, text)?.node;
}

/** The first list item of `tree` whose first paragraph's whole text is `text`. */
export function itemReading(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => node.type === "list_item" && textOf(node.content?.[0]) === text
  );
  return found?.node;
}

/** The type of the innermost list holding the first item of `tree` whose first child's text holds
 *  `text`, or undefined where no list item holds it. */
export function listTypeHolding(tree: DocumentJSON, text: string): string | undefined {
  const found = itemPlaced(tree, text);
  return [...(found?.above ?? [])].reverse().find((node) => Object.hasOwn(LISTS, node.type))?.type;
}

/** A list item line of Markdown: its indent, its marker, and the space after the marker. */
const ITEM_LINE = /^(\s*)([-*+]|\d+[.)])(\s+)/u;

/** `markdown` with only the markers of the list holding the item line that holds `text` changed to
 *  `type`'s: `1.`, `2.` and on for an ordered list, `-` for a bullet list. Each item's box and its
 *  text stay as they are, and every line nested under an item keeps its place under it: where the
 *  item's marker grows or shrinks, its nested lines move by as many spaces, since CommonMark nests
 *  a line under an item only past the width of the item's marker. The list is the run of item
 *  lines at the indent of the line holding `text`, with the lines indented deeper among them; a
 *  blank line, or a line at that indent or less that is no item, ends it. Refuses Markdown with no
 *  item line holding `text`. */
export function withListMarkers(markdown: string, text: string, type: ListType): string {
  const lines = markdown.split("\n");
  const at = lines.findIndex((line) => ITEM_LINE.test(line) && line.includes(text));
  const indent = ITEM_LINE.exec(lines[at] ?? "")?.[1];
  if (indent === undefined) throw new Error(`no list item line of the Markdown holds ${text}`);
  const inList = (line: string) => {
    if (line.trim() === "") return false;
    const own = /^\s*/u.exec(line)?.[0] ?? "";
    return own.length > indent.length || (own === indent && ITEM_LINE.test(line));
  };
  let first = at;
  while (first > 0 && inList(lines[first - 1] ?? "")) first -= 1;
  let number = 0;
  let shift = 0;
  for (let index = first; index < lines.length && inList(lines[index] ?? ""); index += 1) {
    const line = lines[index] ?? "";
    const item = ITEM_LINE.exec(line);
    if (item === null || item[1] !== indent) {
      lines[index] = shift >= 0 ? `${" ".repeat(shift)}${line}` : line.slice(-shift);
      continue;
    }
    number += 1;
    const marker = type === "ordered_list" ? `${number}.` : "-";
    shift = marker.length - (item[2] ?? "").length;
    lines[index] = `${indent}${marker}${item[3]}${line.slice(item[0].length)}`;
  }
  return lines.join("\n");
}

/** `markdown` with an item reading `text` added right after the item line that holds `after`, at
 *  its indent and with its kind of marker (`-` for a bullet, the next number for an ordered one).
 *  Refuses Markdown with no item line holding `after`. */
export function withItemAfter(markdown: string, after: string, text: string): string {
  const lines = markdown.split("\n");
  const at = lines.findIndex((line) => ITEM_LINE.test(line) && line.includes(after));
  const item = ITEM_LINE.exec(lines[at] ?? "");
  if (item === null) throw new Error(`no list item line of the Markdown holds ${after}`);
  const [, indent = "", marker = "-", space = " "] = item;
  const number = /^(\d+)([.)])$/u.exec(marker);
  const next = number === null ? marker : `${Number(number[1]) + 1}${number[2]}`;
  lines.splice(at + 1, 0, `${indent}${next}${space}${text}`);
  return lines.join("\n");
}

/** The first cell of `tree` whose text holds `text`. */
function cellHolding(tree: DocumentJSON, text: string): DocumentJSON | undefined {
  const found = placedNodes(tree).find(
    ({ node }) => Object.hasOwn(CELLS, node.type) && textOf(node).includes(text)
  );
  return found?.node;
}

/** The tables of `tree`, in document order. */
function tablesOf(tree: DocumentJSON): DocumentJSON[] {
  return placedNodes(tree)
    .filter(({ node }) => node.type === "table")
    .map(({ node }) => node);
}

/** The rows of `table`, the header row first. */
function rowsOf(table: DocumentJSON): DocumentJSON[] {
  return (table.content ?? []).filter((row) => Object.hasOwn(ROWS, row.type));
}

/** The table of `tree` that holds a cell reading `text`, its place among the tree's tables, and
 *  the index of the row of that cell, which is the index `delete_row` takes (0 the header row). */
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

/** The block id `node` carries, which is the id the API names it by. */
export function blockIdOf(node: DocumentJSON | undefined, what: string): string {
  const id = node?.attrs?.blockId;
  if (typeof id !== "string" || id === "") throw new Error(`${what} carries no block id`);
  return id;
}

/** A node as a tree is compared: its type, a list item's box state, and its children, each run
 *  of text with its marks, or with `text` false the runs alone. */
interface Shape {
  readonly type: string;
  readonly checked?: boolean | null;
  readonly text?: string;
  readonly marks?: readonly string[];
  readonly content?: readonly Shape[];
}

/** `node`'s shape, with the runs of text it holds, or with `withText` false without them. */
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
    // Two runs side by side with the same marks are one run, as ProseMirror keeps them.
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

/** Where `actual` first differs from `wanted`, as a path of node types and indexes with what each
 *  holds there, or undefined where they are the same. */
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

/** `tree` without the first node `matches` holds, or undefined where it holds none. */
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

/** `tree` with each node of `changes`, found by identity, replaced by its change. */
function replaced(
  tree: DocumentJSON,
  changes: ReadonlyMap<DocumentJSON, DocumentJSON>
): DocumentJSON {
  const change = changes.get(tree);
  if (change !== undefined) return change;
  if (tree.content === undefined) return tree;
  return { ...tree, content: tree.content.map((child) => replaced(child, changes)) };
}

/** One cell of a table: its row, 0 the header row, and its column. */
export interface CellPlace {
  readonly row: number;
  readonly column: number;
}

/** The change of a table's shape that a drag onto a cell makes (`dragged-to-new-cell`,
 *  `cases.ts`). A record names it apart from the judgement: the judge counts words, marks and box
 *  states, never cells, so a cell the drop added or table repair appended is no loss. */
export interface TableShapeChange {
  /** The table's place among the tree's tables. */
  readonly table: number;
  /** Each row's count of cells, the header row first, before the drag and after it. */
  readonly cellsPerRow: { readonly before: readonly number[]; readonly after: readonly number[] };
  /** The new cell, which holds the dragged text, immediately before the target cell. */
  readonly dropped: CellPlace & { readonly text: string };
  /** The target cell, which holds its own paragraph unchanged, one column further on. */
  readonly target: CellPlace & { readonly text: string };
  /** The empty cell table repair appended at the end of each other row, with its type. */
  readonly padded: readonly (CellPlace & { readonly type: string })[];
}

/** Whether `after` is exactly the tree a drag of `edit` makes over `before`: the table-shape
 *  change it holds where it is, or why it is not.
 *
 *  The wanted tree is `before` with three changes. The paragraph whose whole text is `edit.text`,
 *  outside every table, stays and is empty. In the row of the cell reading `edit.cell`, a new cell
 *  of that cell's type, holding one paragraph of the dragged text's runs, stands immediately before
 *  that cell. Every other row ends in one more cell, of the type of the row's last cell, holding
 *  one empty paragraph. `after` must have that shape, so the text inside the target cell, a cell
 *  of two paragraphs, the new cell anywhere else, or a row left short does not qualify. The target
 *  is known by its paragraph's block id, which the drop keeps: the new cell carries the block id
 *  the target cell had, and the target's paragraph stands in a cell with a new one. */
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

/** How many list items stand above the item that reads `text`, or undefined where none reads it. */
function itemDepth(tree: DocumentJSON, text: string): number | undefined {
  const found = itemPlaced(tree, text);
  return found?.above.filter((node) => node.type === "list_item").length;
}

/** The text of each item's first paragraph in the list that directly holds `placed`. */
function siblingTexts(placed: Placed): string[] {
  return (placed.above.at(-1)?.content ?? []).map((item) => textOf(item.content?.[0]));
}

/** Whether `node` is the list item whose first paragraph's whole text is `text`, or a table row
 *  holding a cell whose whole text is `text`: the node a kept copy names (`node-saved`). */
export function itemOrRowReading(node: DocumentJSON, text: string): boolean {
  if (node.type === "list_item") return textOf(node.content?.[0]) === text;
  return (
    Object.hasOwn(ROWS, node.type) && (node.content ?? []).some((cell) => textOf(cell) === text)
  );
}

/** The box of a list item, `null` for a plain item. */
function boxOf(node: DocumentJSON): boolean | null {
  const checked = node.attrs?.checked;
  return typeof checked === "boolean" ? checked : null;
}

/** The words that directly show a step: its deleted words absent and its added words present. */
function stepWordsShown(step: WitnessStep, words: readonly string[]): string | undefined {
  const kept = step.deletes.words.filter((word) => holdsWord(words, word));
  if (kept.length > 0) return `the tree still holds ${kept.join(", ")}`;
  const missing = step.adds.filter((word) => !holdsWord(words, word));
  return missing.length > 0 ? `the tree holds no ${missing.join(", ")}` : undefined;
}

/** A page producer's isolated local edit must also keep every word it did not delete, and every
 *  part of a word that is left once the words it deleted are cut out of it, as an Undo leaves
 *  `KTARGET` of `KTARGETKEPT`. */
function wordsShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const had = expectationOf(before).words;
  const has = expectationOf(after).words;
  const why = stepWordsShown(step, has);
  if (why !== undefined) return why;
  const lost = had.filter((word) => {
    const left = step.deletes.words.reduce((rest, deleted) => rest.replace(deleted, ""), word);
    return left !== "" && !holdsWord(has, left);
  });
  return lost.length > 0 ? `the tree lost ${lost.join(", ")}` : undefined;
}

/** Why `after` does not read `before`'s words with `edit`'s text typed against the first word
 *  holding its quote, or undefined. */
function typedWordsShown(
  edit: Extract<StepEdit, { kind: "typed" }>,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const had = expectationOf(before).words;
  const at = had.findIndex((token) => token.includes(edit.quote));
  if (at < 0) return `the tree before holds no ${edit.quote}`;
  const wanted = had.map((token, index) => {
    if (index !== at) return token;
    return edit.edge === "after" ? `${token}${edit.text}` : `${edit.text}${token}`;
  });
  const has = expectationOf(after).words;
  return JSON.stringify(has) === JSON.stringify(wanted)
    ? undefined
    : `the tree reads ${has.join(" ")} where ${wanted.join(" ")} was wanted`;
}

/** Why `after` does not show the shape of `step`'s edit over `before`, or undefined. */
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
    case "paragraph-moved": {
      const had = (before.content ?? []).map(textOf);
      const at = had.indexOf(edit.text);
      if (at < 0) return `the tree before holds no top-level paragraph reading ${edit.text}`;
      const rest = had.filter((_, index) => index !== at);
      const anchor = rest.findIndex((text) => text.includes(edit.after));
      if (anchor < 0) return `the tree before holds no top-level block holding ${edit.after}`;
      const wanted = [...rest.slice(0, anchor + 1), edit.text, ...rest.slice(anchor + 1)];
      // An agent's read-back may hold text a page typed after a block's words since.
      const has = (after.content ?? []).map(textOf);
      const same =
        has.length === wanted.length &&
        has.every((text, index) => text.startsWith(wanted[index] ?? ""));
      return same
        ? undefined
        : `the top-level blocks read ${has.join(" | ")} where ${wanted.join(" | ")} was wanted`;
    }
    case "list-moved": {
      // A page's typing and box changes since may stand in the read-back, so the lists are named
      // by their first items' starts and the other blocks are only counted.
      const blocks = after.content ?? [];
      const moved = topLevelList(after, edit.text);
      const anchor = topLevelList(after, edit.after);
      if (moved === undefined || anchor === undefined) {
        return `the tree holds no top-level list starting with ${moved === undefined ? edit.text : edit.after}`;
      }
      const had = (before.content ?? []).length;
      if (blocks.length !== had) {
        return `the tree holds ${blocks.length} top-level blocks where ${had} were`;
      }
      return blocks.indexOf(moved) === blocks.indexOf(anchor) + 1
        ? undefined
        : `the list starting with ${edit.text} does not stand right after the one starting with ${edit.after}`;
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
      const why = typedWordsShown(edit, before, after);
      if (why !== undefined) return why;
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
        : `the cut changed the tree's blocks: ${difference}`;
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
    case "list-retyped":
    case "list-retyped-in-turn": {
      // A retype in turn shows only its last type: the one before it is the producer's to check,
      // on the read-back of each write (`gestures.ts`).
      const type = edit.kind === "list-retyped" ? edit.type : edit.types.at(-1);
      if (itemPlaced(after, edit.text) === undefined) return `no item reads ${edit.text}`;
      const added = edit.kind === "list-retyped-in-turn" ? edit.added : undefined;
      if (added !== undefined) {
        const placed = itemPlaced(after, added.text);
        if (placed === undefined) return `no item reads ${added.text}`;
        const siblings = siblingTexts(placed);
        const at = siblings.findIndex((text) => text.includes(added.text));
        if (at < 1 || !(siblings[at - 1] ?? "").includes(added.after)) {
          return `the item reading ${added.text} does not follow the one reading ${added.after}`;
        }
      }
      const list = listTypeHolding(after, edit.text);
      return list === type
        ? undefined
        : `the list holding ${edit.text} is a ${list ?? "no list"}, not a ${type}`;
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
    case "item-moved": {
      const was = itemPlaced(before, edit.text);
      const is = itemPlaced(after, edit.text);
      if (was === undefined) return `the tree before holds no item reading ${edit.text}`;
      if (is === undefined) return `no item reads ${edit.text}`;
      const moved = textOf(was.node.content?.[0]);
      const rest = siblingTexts(was).filter((text) => text !== moved);
      const anchor = rest.findIndex((text) => text.includes(edit.of));
      if (anchor < 0) return `the item reading ${edit.text} has no sibling reading ${edit.of}`;
      const wanted = [...rest];
      wanted.splice(edit.edge === "before" ? anchor : anchor + 1, 0, moved);
      // An agent's read-back may hold a page's edits since: text typed among an item's words (a
      // rewrite in place can put it anywhere in them), text cut from their end, or a whole item
      // deleted. Each item it holds still reads, in order, as an item of the wanted list.
      const typedInto = (text: string, want: string) => {
        for (let at = 0; at <= want.length; at += 1) {
          if (text.startsWith(want.slice(0, at)) && text.endsWith(want.slice(at))) return true;
        }
        return false;
      };
      const has = siblingTexts(is);
      let next = 0;
      const same = has.every((text) => {
        for (; next < wanted.length; next += 1) {
          const want = wanted[next] ?? "";
          if (typedInto(text, want) || (text !== "" && want.startsWith(text))) break;
        }
        next += 1;
        return next <= wanted.length;
      });
      if (!same) {
        return `the list holding ${edit.text} reads ${has.join(", ")} where ${wanted.join(", ")} was wanted`;
      }
      const depth = { is: itemDepth(after, edit.text), was: itemDepth(before, edit.text) };
      return depth.is === depth.was
        ? undefined
        : `the item reading ${edit.text} has ${depth.is} items above it where ${depth.was} were wanted`;
    }
    case "task-toggled": {
      const was = itemPlaced(before, edit.text)?.node;
      if (was === undefined) return `the tree before holds no item reading ${edit.text}`;
      const box = boxOf(was);
      if (box === null) return `the item reading ${edit.text} is no task`;
      const wanted = replaced(
        before,
        new Map<DocumentJSON, DocumentJSON>([
          [was, { ...was, attrs: { ...was.attrs, checked: !box } }],
        ])
      );
      const difference = firstDifference(shapeOf(after), shapeOf(wanted));
      return difference === undefined
        ? undefined
        : `the tree is not the one before with the box of ${edit.text} flipped: ${difference}`;
    }
    case "typed-and-toggled": {
      const typed = { edge: "after", kind: "typed", quote: edit.quote, text: edit.text } as const;
      const why = typedWordsShown(typed, before, after);
      if (why !== undefined) return why;
      const was = itemPlaced(before, edit.toggled)?.node;
      if (was === undefined) return `the tree before holds no item reading ${edit.toggled}`;
      const box = boxOf(was);
      if (box === null) return `the item reading ${edit.toggled} is no task`;
      const wanted = replaced(
        before,
        new Map<DocumentJSON, DocumentJSON>([
          [was, { ...was, attrs: { ...was.attrs, checked: !box } }],
        ])
      );
      const difference = firstDifference(shapeOf(after, false), shapeOf(wanted, false));
      return difference === undefined
        ? undefined
        : `the tree is not the one before with the box of ${edit.toggled} flipped: ${difference}`;
    }
    case "untyped":
    case "character-deleted": {
      const typed =
        edit.edge === "after" ? `${edit.quote}${edit.text}` : `${edit.text}${edit.quote}`;
      const had = expectationOf(before).words;
      const at = had.findIndex((token) => token.includes(typed));
      if (at < 0) return `the tree before holds no ${typed}`;
      const wanted = had.map((token, index) =>
        index === at ? token.replace(typed, edit.quote) : token
      );
      const has = expectationOf(after).words;
      if (JSON.stringify(has) !== JSON.stringify(wanted)) {
        return `the tree reads ${has.join(" ")} where ${wanted.join(" ")} was wanted`;
      }
      const difference = firstDifference(shapeOf(after, false), shapeOf(before, false));
      return difference === undefined
        ? undefined
        : `${edit.kind === "untyped" ? "the Undo" : "the delete"} changed the tree's blocks: ${difference}`;
    }
    case "item-sunk-typed": {
      const at = edit.text.indexOf(edit.quote);
      if (at < 0) return `the step's text ${edit.text} holds no ${edit.quote}`;
      const split = edit.edge === "after" ? at + edit.quote.length : at;
      const reads = `${edit.text.slice(0, split)}${edit.typed}${edit.text.slice(split)}`;
      const was = placedNodes(before).find(
        ({ node }) => node.type === "list_item" && textOf(node.content?.[0]) === edit.text
      );
      const is = placedNodes(after).find(
        ({ node }) => node.type === "list_item" && textOf(node.content?.[0]) === reads
      );
      if (was === undefined) return `the tree before holds no item reading ${edit.text}`;
      if (is === undefined) return `no item reads ${reads}`;
      const wantedDepth = was.above.filter((node) => node.type === "list_item").length + 1;
      const depth = is.above.filter((node) => node.type === "list_item").length;
      if (depth !== wantedDepth) {
        return `the item reading ${reads} has ${depth} items above it where ${wantedDepth} were wanted`;
      }
      const wanted = expectationOf(before).words.map((token) =>
        token === edit.text ? reads : token
      );
      const has = expectationOf(after).words;
      return JSON.stringify(has) === JSON.stringify(wanted)
        ? undefined
        : `the tree reads ${has.join(" ")} where ${wanted.join(" ")} was wanted`;
    }
    case "node-saved": {
      if (!placedNodes(before).some(({ node }) => itemOrRowReading(node, edit.text))) {
        return `the tree before holds no list item or row reading ${edit.text}`;
      }
      const difference = firstDifference(shapeOf(after), shapeOf(before));
      return difference === undefined
        ? undefined
        : `keeping a copy changed the tree: ${difference}`;
    }
    case "saved-node-inserted": {
      const pasted = placedNodes(after).filter(({ node }) => itemOrRowReading(node, edit.text));
      const [only] = pasted;
      if (only === undefined || pasted.length > 1) {
        return `the tree holds ${pasted.length} items or rows reading ${edit.text} where one was wanted`;
      }
      const siblings = only.above.at(-1)?.content ?? [];
      const previous = siblings[siblings.indexOf(only.node) - 1];
      if (
        previous === undefined ||
        previous.type !== only.node.type ||
        !itemOrRowReading(previous, edit.after)
      ) {
        return `the ${only.node.type} reading ${edit.text} does not stand right after the one reading ${edit.after}`;
      }
      const rest = withoutFirst(after, (node) => node === only.node);
      const difference =
        rest === undefined
          ? "the pasted node is not in the tree"
          : firstDifference(shapeOf(rest), shapeOf(before));
      return difference === undefined
        ? undefined
        : `the tree less the pasted ${only.node.type} is not the one before: ${difference}`;
    }
    case "item-restored": {
      const reading = (tree: DocumentJSON) =>
        placedNodes(tree).filter(
          ({ node }) => node.type === "list_item" && textOf(node.content?.[0]) === edit.text
        ).length;
      // Both trees are the run's recorded documents, fixed once it ended, so one reading answers.
      const [held, count] = [reading(before), reading(after)];
      if (held > 0) return `the tree before already holds an item reading ${edit.text}`;
      return count === 1
        ? undefined
        : `the tree holds ${count} items reading ${edit.text} where one was wanted`;
    }
    case "table-removed":
      return tablesOf(after).length === tablesOf(before).length - 1
        ? undefined
        : "the whole table was not removed";
    // Each of these deletes every word of what it removes, which the words already show, or is
    // an agent's write, which no page's tree shows.
    case "item-removed":
    case "list-removed":
    case "paragraph-inserted":
    case "document-replaced":
      return undefined;
  }
}

/** Why `after`, a page writer's own tree once a producer of `step` ran over `before`, does not
 *  show the step's edit, or undefined where it does. */
export function editShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  return wordsShown(step, before, after) ?? editShapeShown(step, before, after);
}

/** An API read-back can already include the page's released edit. Check the API's target, not
 *  equality with its earlier whole tree. Preservation belongs to the final judge, which accounts
 *  for both writers' intended deletions and records any other missing content as a loss. */
export function apiEditShown(
  step: WitnessStep,
  before: DocumentJSON,
  after: DocumentJSON
): string | undefined {
  const why = stepWordsShown(step, expectationOf(after).words);
  if (why !== undefined) return why;
  // An agent's read-back may hold a page's replacement of the element it typed into, made since.
  if (step.edit.kind === "typed") return typedWordsShown(step.edit, before, after);
  if (step.edit.kind !== "paragraph-removed") return editShapeShown(step, before, after);
  const { text } = step.edit;
  const id = blockIdOf(paragraphReading(before, text), text);
  return placedNodes(after).some(({ node }) => node.attrs?.blockId === id)
    ? `the paragraph reading ${text} still has its element`
    : undefined;
}
