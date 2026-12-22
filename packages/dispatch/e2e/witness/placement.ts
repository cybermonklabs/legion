/** Where the witness requires text to stand once a structural edit replaced or moved the block it
 *  was typed in, read from one surface's tree: the cell, list item or top-level paragraph that
 *  must hold it, that block's exact text, the marks of each of its words, an item's box, and the
 *  shape of the table, list or document around it (`PlacementExpectation`).
 *
 *  The judge (`judge.ts`) holds a surface to every word, mark and box state wherever it stands, so
 *  a word carried into the wrong cell, text whose words changed places, or the header two
 *  promotions both wrote (`AA1`) is no loss there. `placementOf` names each way a tree misplaces
 *  what its expectation names (`PlacementFailure`). A case gives one expectation for each order it
 *  runs in (`WitnessCase.placement`, `cases.ts`), since one order of a case can delete on purpose
 *  what another keeps, and `witnessRow` (`rows.ts`) holds each surface a row records to its
 *  order's expectation once the judge's verdict holds.
 *
 *  Everything here is pure over its arguments, so the unit rows of
 *  `e2e/__tests__/witness-judge.test.ts` read it with no browser. */

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { isTextBlock, type TextBlock, textBlockOf } from "./judge";

/** A word of the target's text, with the formatting marks each of its characters carries: no
 *  more, no fewer (`PROVENANCE_MARKS` are not compared). */
export interface PlacedWord {
  readonly word: string;
  readonly marks: readonly string[];
}

/** A list's type, as its node names it. */
export type ListType = "bullet_list" | "ordered_list";

/** A list's shape: its type and its items, in order. */
export interface ListShape {
  readonly type: ListType;
  readonly items: readonly ItemShape[];
}

/** One item of a list's shape: the exact text of its first paragraph, its box (`null` for a plain
 *  item), and the list nested after that paragraph where it holds one. It holds no other block. */
export interface ItemShape {
  readonly text: string;
  readonly checked: boolean | null;
  readonly list?: ListShape;
}

/** A table's shape: how many of its rows, from the first, are header rows, and the exact text of
 *  each cell, row by row. */
export interface TableShape {
  readonly headerRows: number;
  readonly rows: readonly (readonly string[])[];
}

/** What every placement names besides its target. */
interface PlacedText {
  /** The words of the target's text in order, which together hold each of its characters but
   *  whitespace. */
  readonly words: readonly PlacedWord[];
  /** Words a writer deletes on purpose in this order, as a later write replaces the text that held
   *  them: no text of the tree may hold one. The judge, which holds every surface to every word a
   *  step adds, records each as lost on every surface, and `witnessRow` expects exactly that. */
  readonly deleted?: readonly string[];
}

/** The cell at `cell` of the document's one table, its row counted from 0, the first row; its
 *  exact text is `table`'s at that place. */
export interface CellPlacement extends PlacedText {
  readonly cell: { readonly row: number; readonly column: number };
  readonly table: TableShape;
}

/** A top-level block of a document as a placement names it: a paragraph's exact text, or a list's
 *  shape. */
export type DocumentBlock = string | ListShape;

/** The list item whose first paragraph's text starts with `item`, text of the item that no step
 *  changes. Its exact text and box are those of the one item of `list` whose text starts so, and
 *  `list` is the outermost list that holds it. */
export interface ItemPlacement extends PlacedText {
  readonly item: string;
  readonly list: ListShape;
  /** Where it names them, the document's top-level blocks in order, `list` among them: every
   *  other list's items with their text and boxes, and every other block's text. */
  readonly document?: readonly DocumentBlock[];
  /** Where it names them, other items of `list` whose first paragraph's words and marks must
   *  read exactly so, each named by the text its first paragraph starts with. */
  readonly others?: readonly { readonly item: string; readonly words: readonly PlacedWord[] }[];
}

/** The top-level paragraph whose text starts with `paragraph`, text of it that no step changes.
 *  Its exact text is the one entry of `blocks` that starts so, and `blocks` is the text of each
 *  top-level block of the document, in order. */
export interface ParagraphPlacement extends PlacedText {
  readonly paragraph: string;
  readonly blocks: readonly string[];
}

/** Where a case's text must stand on every surface once its run in one order has ended. */
export type PlacementExpectation = CellPlacement | ItemPlacement | ParagraphPlacement;

/** How a tree misplaces what a placement names:
 *
 *  - `missing target`: no block the target names (no table, no cell at its place, no item whose
 *    first paragraph starts with its words, no top-level paragraph that starts so);
 *  - `duplicated target`: more than one (two tables, two such items or paragraphs);
 *  - `wrong target`: a word of the target's text stands in another block and not in the target;
 *  - `order`: the target holds the words of its text in another order;
 *  - `text`: the target's text differs otherwise;
 *  - `mark`: a character of a word of the target carries other marks than the word names;
 *  - `checked`: the item's box differs;
 *  - `header rows`: the table's header rows differ in number, or do not come first;
 *  - `table shape`: another cell reads other text, or the table has other rows or cells;
 *  - `list shape`: the list around the item differs in its type, its items' text, boxes or
 *    nesting, or the item's place in it;
 *  - `document shape`: another top-level block reads other text, or the document has other
 *    top-level blocks, or the paragraph stands elsewhere among them; for an item placement that
 *    names its document, another list differs in its type, its items' text or boxes, too;
 *  - `duplicate`: a word the placement names stands in the tree more often than in its table,
 *    list or document;
 *  - `deleted word kept`: a word the order deletes on purpose stands in the tree. */
export type PlacementFailureKind =
  | "missing target"
  | "duplicated target"
  | "wrong target"
  | "order"
  | "text"
  | "mark"
  | "checked"
  | "header rows"
  | "table shape"
  | "list shape"
  | "document shape"
  | "duplicate"
  | "deleted word kept";

export interface PlacementFailure {
  readonly kind: PlacementFailureKind;
  readonly detail: string;
}

/** The list types, the row types of a table and its cell types, header ones included. */
export const LISTS: Readonly<Partial<Record<string, true>>> = {
  bullet_list: true,
  ordered_list: true,
};
export const ROWS: Readonly<Partial<Record<string, true>>> = {
  table_header_row: true,
  table_row: true,
};
export const CELLS: Readonly<Partial<Record<string, true>>> = {
  table_cell: true,
  table_header: true,
};
/** How a shape's sentence writes the target, whose text and box are judged on their own. */
const TARGET = "‹target›";
const EMPTY: TextBlock = { marks: [], text: "" };

function failure(kind: PlacementFailureKind, detail: string): PlacementFailure {
  return { detail, kind };
}

/** A node of a tree with the nodes above it, outermost first. */
interface Placed {
  readonly node: DocumentJSON;
  readonly above: readonly DocumentJSON[];
}

/** Each node of `tree` that `wanted` takes, `tree` included, with the nodes above it, in document
 *  order; the inline children of a text block are not read. */
function placedNodes(tree: DocumentJSON, wanted: (node: DocumentJSON) => boolean): Placed[] {
  const found: Placed[] = [];
  const visit = (node: DocumentJSON, above: readonly DocumentJSON[]) => {
    if (wanted(node)) found.push({ above, node });
    if (isTextBlock(node)) return;
    for (const child of node.content ?? []) visit(child, [...above, node]);
  };
  visit(tree, []);
  return found;
}

/** The text of each text block of `node`, `node` itself where it is one, joined by a space. */
function textWithin(node: DocumentJSON): TextBlock {
  let text = "";
  const marks: (readonly string[])[] = [];
  for (const [index, { node: block }] of placedNodes(node, isTextBlock).entries()) {
    const read = textBlockOf(block);
    if (index > 0) {
      text += " ";
      marks.push([]);
    }
    text += read.text;
    marks.push(...read.marks);
  }
  return { marks, text };
}

/** An item's first paragraph, which a placement names the item by. */
function paragraphOf(item: DocumentJSON): DocumentJSON | undefined {
  const first = item.content?.[0];
  return first?.type === "paragraph" ? first : undefined;
}

function itemText(item: DocumentJSON): TextBlock {
  const paragraph = paragraphOf(item);
  return paragraph === undefined ? EMPTY : textWithin(paragraph);
}

function checkedOf(item: DocumentJSON): boolean | null {
  const checked = item.attrs?.checked;
  return typeof checked === "boolean" ? checked : null;
}

function boxName(checked: boolean | null): string {
  return checked === null ? "a plain item" : checked ? "checked" : "unchecked";
}

/** The rows of `table`, the header rows first. */
export function rowsOf(table: DocumentJSON): DocumentJSON[] {
  return (table.content ?? []).filter((row) => Object.hasOwn(ROWS, row.type));
}

function cellName(row: number, column: number): string {
  return `the cell at row ${row}, column ${column}`;
}

/** Where the text block `placed` stands, for a failure's sentence: its cell, else its item, else
 *  the block itself. */
function whereIs({ above, node }: Placed): string {
  for (let at = above.length - 1; at >= 0; at -= 1) {
    const parent = above[at];
    if (parent === undefined) continue;
    if (Object.hasOwn(CELLS, parent.type)) {
      const row = above[at - 1];
      const table = above[at - 2];
      const rowAt = table === undefined || row === undefined ? -1 : rowsOf(table).indexOf(row);
      return cellName(rowAt, (row?.content ?? []).indexOf(parent));
    }
    if (parent.type === "list_item") return `the item ${JSON.stringify(itemText(parent).text)}`;
  }
  return `the ${node.type} ${JSON.stringify(textBlockOf(node).text)}`;
}

/** The block a placement names, found in a tree. */
interface Target {
  /** The cell, the item, or the paragraph. */
  readonly node: DocumentJSON;
  /** The table, the outermost list that holds the item, or the document. */
  readonly container: DocumentJSON;
  /** The text blocks that hold the target's text: the cell's, the item's first paragraph, or the
   *  paragraph itself. */
  readonly blocks: ReadonlySet<DocumentJSON>;
  readonly text: TextBlock;
  readonly name: string;
}

function cellTarget(tree: DocumentJSON, placement: CellPlacement): Target | PlacementFailure {
  const tables = placedNodes(tree, (node) => node.type === "table");
  const [only] = tables;
  if (only === undefined) return failure("missing target", "the tree holds no table");
  if (tables.length > 1) {
    const read = `the tree holds ${tables.length} tables where one was wanted`;
    return failure("duplicated target", read);
  }
  const { column, row } = placement.cell;
  const name = cellName(row, column);
  const cell = rowsOf(only.node)[row]?.content?.[column];
  if (cell === undefined) return failure("missing target", `the table holds no ${name}`);
  const blocks = placedNodes(cell, isTextBlock).map((placed) => placed.node);
  return {
    blocks: new Set(blocks),
    container: only.node,
    name,
    node: cell,
    text: textWithin(cell),
  };
}

function itemTarget(tree: DocumentJSON, placement: ItemPlacement): Target | PlacementFailure {
  const all = placedNodes(tree, (node) => node.type === "list_item");
  const items = all.filter(({ node }) => itemText(node).text.startsWith(placement.item));
  const [only] = items;
  const read = (found: readonly Placed[]) =>
    found.map(({ node }) => JSON.stringify(itemText(node).text)).join(", ") || "none";
  const start = JSON.stringify(placement.item);
  if (only === undefined) {
    const detail = `no list item's first paragraph starts with ${start}; the items read ${read(all)}`;
    return failure("missing target", detail);
  }
  if (items.length > 1) {
    const detail = `${items.length} list items start with ${start} where one was wanted: ${read(items)}`;
    return failure("duplicated target", detail);
  }
  const name = `the item ${JSON.stringify(itemText(only.node).text)}`;
  const container = only.above.find((node) => Object.hasOwn(LISTS, node.type));
  if (container === undefined) return failure("missing target", `${name} stands in no list`);
  const paragraph = paragraphOf(only.node);
  const blocks = paragraph === undefined ? [] : placedNodes(paragraph, isTextBlock);
  return {
    blocks: new Set(blocks.map((placed) => placed.node)),
    container,
    name,
    node: only.node,
    text: itemText(only.node),
  };
}

function paragraphTarget(
  tree: DocumentJSON,
  placement: ParagraphPlacement
): Target | PlacementFailure {
  const all = (tree.content ?? []).filter((node) => node.type === "paragraph");
  const paragraphs = all.filter((node) => textWithin(node).text.startsWith(placement.paragraph));
  const [only] = paragraphs;
  const read = (found: readonly DocumentJSON[]) =>
    found.map((node) => JSON.stringify(textWithin(node).text)).join(", ") || "none";
  const start = JSON.stringify(placement.paragraph);
  if (only === undefined) {
    const detail = `no top-level paragraph starts with ${start}; the paragraphs read ${read(all)}`;
    return failure("missing target", detail);
  }
  if (paragraphs.length > 1) {
    const detail = `${paragraphs.length} top-level paragraphs start with ${start} where one was wanted: ${read(paragraphs)}`;
    return failure("duplicated target", detail);
  }
  const text = textWithin(only);
  return {
    blocks: new Set([only]),
    container: tree,
    name: `the paragraph ${JSON.stringify(text.text)}`,
    node: only,
    text,
  };
}

/** Every item of `list`, the items nested in each after it. */
function itemsOf(list: ListShape): ItemShape[] {
  return list.items.flatMap((item) => [
    item,
    ...(item.list === undefined ? [] : itemsOf(item.list)),
  ]);
}

/** The one item of `list` whose text starts with `start`. A placement whose list holds none, or
 *  more than one, names no target and is refused. */
function wantedItem(list: ListShape, start: string): ItemShape {
  const found = itemsOf(list).filter((item) => item.text.startsWith(start));
  const [only] = found;
  if (only === undefined || found.length > 1) {
    const count = `${found.length} items starting with ${JSON.stringify(start)}`;
    throw new Error(`the placement's list holds ${count}, not one`);
  }
  return only;
}

/** The one entry of `blocks` that starts with `start`. A placement whose blocks hold none, or more
 *  than one, names no target and is refused. */
function wantedBlock(blocks: readonly string[], start: string): number {
  const found = blocks.flatMap((text, index) => (text.startsWith(start) ? [index] : []));
  const [only] = found;
  if (only === undefined || found.length > 1) {
    const count = `${found.length} blocks starting with ${JSON.stringify(start)}`;
    throw new Error(`the placement's document holds ${count}, not one`);
  }
  return only;
}

/** The exact text the placement's target must read. A placement whose table has no cell at its
 *  place names no target and is refused. */
function wantedText(placement: PlacementExpectation): string {
  if ("item" in placement) return wantedItem(placement.list, placement.item).text;
  if ("paragraph" in placement) {
    return placement.blocks[wantedBlock(placement.blocks, placement.paragraph)] ?? "";
  }
  const { column, row } = placement.cell;
  const text = placement.table.rows[row]?.[column];
  if (text === undefined) {
    throw new Error(`the placement's table holds no ${cellName(row, column)}`);
  }
  return text;
}

/** Where each of `words` starts in `text`, which they make up in order, whitespace aside. A
 *  placement whose words do not make up its target's text is refused. */
function wordStarts(text: string, words: readonly PlacedWord[]): number[] {
  const named = words.map(({ word }) => word).join(" ");
  const refused = `the placement's words ${named} do not make up its text ${JSON.stringify(text)}`;
  const starts: number[] = [];
  let from = 0;
  for (const { word } of words) {
    while (from < text.length && /\s/u.test(text.charAt(from))) from += 1;
    if (word === "" || !text.startsWith(word, from)) throw new Error(refused);
    starts.push(from);
    from += word.length;
  }
  if (text.slice(from).trim() !== "") throw new Error(refused);
  return starts;
}

/** Whether `actual` holds `words` and nothing else but whitespace, in another order than theirs. */
function reordered(actual: string, words: readonly PlacedWord[]): boolean {
  let rest = actual;
  const at = new Map<PlacedWord, number>();
  for (const placed of [...words].sort((a, b) => b.word.length - a.word.length)) {
    const found = rest.indexOf(placed.word);
    if (found < 0) return false;
    at.set(placed, found);
    const end = found + placed.word.length;
    rest = `${rest.slice(0, found)}${" ".repeat(placed.word.length)}${rest.slice(end)}`;
  }
  if (rest.trim() !== "") return false;
  return words.some((placed, index) => {
    const before = words[index - 1];
    return before !== undefined && (at.get(placed) ?? 0) < (at.get(before) ?? 0);
  });
}

function textFailures(
  target: Target,
  wanted: string,
  words: readonly PlacedWord[],
  blocks: readonly Placed[]
): PlacementFailure[] {
  const actual = target.text.text;
  if (actual === wanted) return [];
  const elsewhere = blocks.filter(({ node }) => !target.blocks.has(node));
  const misplaced = words.flatMap(({ word }) => {
    if (actual.includes(word)) return [];
    const holders = elsewhere.filter(({ node }) => textBlockOf(node).text.includes(word));
    if (holders.length === 0) return [];
    const where = holders.map(whereIs).join(", ");
    return [failure("wrong target", `${word} stands in ${where}, not in ${target.name}`)];
  });
  if (misplaced.length > 0) return misplaced;
  const read = `${target.name} reads ${JSON.stringify(actual)} where ${JSON.stringify(wanted)} was wanted`;
  return reordered(actual, words)
    ? [failure("order", `${read}: the same words in another order`)]
    : [failure("text", read)];
}

/** Marks that record who wrote a character, not how it reads: the editor puts `proofAuthored` on
 *  what a person types, and the stored Markdown does not write it
 *  (`web/src/features/issue-page/own-act.ts`), so the Markdown surfaces never carry it. A
 *  placement compares formatting marks alone. */
const PROVENANCE_MARKS: Readonly<Partial<Record<string, true>>> = { proofAuthored: true };

/** The formatting marks of a character as one name, `em+strong` for two. */
function markSet(marks: readonly string[]): string {
  return [...new Set(marks)]
    .filter((mark) => !Object.hasOwn(PROVENANCE_MARKS, mark))
    .sort()
    .join("+");
}

function markFailures(
  target: Target,
  wanted: string,
  words: readonly PlacedWord[],
  starts: readonly number[]
): PlacementFailure[] {
  const { marks, text } = target.text;
  return words.flatMap(({ marks: named, word }, index) => {
    const at = text === wanted ? (starts[index] ?? -1) : text.indexOf(word);
    if (at < 0) return [];
    const want = markSet(named);
    const carried = Array.from({ length: word.length }, (_, offset) =>
      markSet(marks[at + offset] ?? [])
    );
    if (carried.every((set) => set === want)) return [];
    const each = carried.map((set, offset) => `${word.charAt(offset)} ${set || "no mark"}`);
    const detail = `${word} in ${target.name} carries ${each.join(", ")}, where each character was wanted with ${want || "no mark"}`;
    return [failure("mark", detail)];
  });
}

function tableFailures(target: Target, placement: CellPlacement): PlacementFailure[] {
  const failures: PlacementFailure[] = [];
  const rows = rowsOf(target.container);
  const header = rows.map((row) => row.type === "table_header_row");
  const count = header.filter((isHeader) => isHeader).length;
  const { headerRows } = placement.table;
  if (count !== headerRows || header.slice(0, count).includes(false)) {
    const kinds = header.map((isHeader) => (isHeader ? "header" : "body")).join(", ");
    const detail = `the table's rows read ${kinds} where its first ${headerRows} row(s), and no other, were wanted as header rows`;
    failures.push(failure("header rows", detail));
  }
  const { column, row } = placement.cell;
  const mask = (texts: readonly (readonly string[])[]) =>
    texts.map((cells, rowAt) =>
      cells.map((text, columnAt) => (rowAt === row && columnAt === column ? TARGET : text))
    );
  const read = rows.map((each) => (each.content ?? []).map((cell) => textWithin(cell).text));
  const actual = JSON.stringify(mask(read));
  const wanted = JSON.stringify(mask(placement.table.rows));
  if (actual !== wanted) {
    failures.push(failure("table shape", `the table reads ${actual} where ${wanted} was wanted`));
  }
  return failures;
}

function boxMark(checked: boolean | null): string {
  return checked === null ? "" : checked ? "[x] " : "[ ] ";
}

/** `list` as a placement compares it: its type, then each item's box and text and each block after
 *  its first paragraph, a list as a list is read, with the target written `‹target›`. */
function listRead(list: DocumentJSON, target: DocumentJSON): string {
  const block = (node: DocumentJSON): string =>
    Object.hasOwn(LISTS, node.type)
      ? listRead(node, target)
      : `${node.type}(${JSON.stringify(textWithin(node).text)})`;
  const items = (list.content ?? []).map((item) => {
    if (item.type !== "list_item") return block(item);
    const paragraph = paragraphOf(item);
    const after = (item.content ?? []).filter((child) => child !== paragraph).map(block);
    const text = JSON.stringify(itemText(item).text);
    const head = item === target ? TARGET : `${boxMark(checkedOf(item))}${text}`;
    return [head, ...after].join(" ");
  });
  return `${list.type}[${items.join(", ")}]`;
}

/** `list` read as `listRead` reads a list of a tree. */
function shapeRead(list: ListShape, target: ItemShape): string {
  const items = list.items.map((item) => {
    const head = item === target ? TARGET : `${boxMark(item.checked)}${JSON.stringify(item.text)}`;
    return item.list === undefined ? head : `${head} ${shapeRead(item.list, target)}`;
  });
  return `${list.type}[${items.join(", ")}]`;
}

/** Each way the other items `placement` names read otherwise than their words and marks. */
function otherItemFailures(tree: DocumentJSON, placement: ItemPlacement): PlacementFailure[] {
  const blocks = placedNodes(tree, isTextBlock);
  return (placement.others ?? []).flatMap(({ item, words }) => {
    const other: ItemPlacement = { item, list: placement.list, words };
    const target = itemTarget(tree, other);
    if ("kind" in target) return [target];
    const wanted = wantedText(other);
    return [
      ...textFailures(target, wanted, words, blocks),
      ...markFailures(target, wanted, words, wordStarts(wanted, words)),
    ];
  });
}

function itemFailures(
  target: Target,
  placement: ItemPlacement,
  tree: DocumentJSON
): PlacementFailure[] {
  const wanted = wantedItem(placement.list, placement.item);
  const failures: PlacementFailure[] = [...otherItemFailures(tree, placement)];
  const checked = checkedOf(target.node);
  if (checked !== wanted.checked) {
    const detail = `${target.name} reads ${boxName(checked)} where ${boxName(wanted.checked)} was wanted`;
    failures.push(failure("checked", detail));
  }
  const actual = listRead(target.container, target.node);
  const shape = shapeRead(placement.list, wanted);
  if (actual !== shape) {
    failures.push(failure("list shape", `the list reads ${actual} where ${shape} was wanted`));
  }
  const { document } = placement;
  if (document === undefined) return failures;
  const list = JSON.stringify(placement.list);
  if (!document.some((block) => typeof block !== "string" && JSON.stringify(block) === list)) {
    throw new Error("the placement's document does not hold its list");
  }
  const read = (tree.content ?? []).map((node) =>
    Object.hasOwn(LISTS, node.type)
      ? listRead(node, target.node)
      : JSON.stringify(textWithin(node).text)
  );
  // The target is found by identity in `placement.list`, which a document read from JSON holds
  // as an equal copy.
  const named = document.map((block) =>
    typeof block === "string"
      ? JSON.stringify(block)
      : shapeRead(JSON.stringify(block) === list ? placement.list : block, wanted)
  );
  if (JSON.stringify(read) !== JSON.stringify(named)) {
    const detail = `the document's top-level blocks read ${read.join(" | ")} where ${named.join(" | ")} was wanted`;
    failures.push(failure("document shape", detail));
  }
  return failures;
}

/** The document's top-level blocks, each read as the text of its text blocks (`textWithin`), the
 *  target written `‹target›`, against the placement's `blocks`. */
function documentFailures(target: Target, placement: ParagraphPlacement): PlacementFailure[] {
  const at = wantedBlock(placement.blocks, placement.paragraph);
  const wanted = placement.blocks.map((text, index) =>
    index === at ? TARGET : JSON.stringify(text)
  );
  const actual = (target.container.content ?? []).map((node) =>
    node === target.node ? TARGET : JSON.stringify(textWithin(node).text)
  );
  if (JSON.stringify(actual) === JSON.stringify(wanted)) return [];
  const detail = `the document's top-level blocks read ${actual.join(" | ")} where ${wanted.join(" | ")} was wanted`;
  return [failure("document shape", detail)];
}

function occurrences(text: string, word: string): number {
  let count = 0;
  for (let at = text.indexOf(word); at >= 0; at = text.indexOf(word, at + word.length)) count += 1;
  return count;
}

/** Each of `words` that the tree's text blocks hold more often than `texts`, the texts of the
 *  placement's table, list or document, hold it. */
function duplicateFailures(
  blocks: readonly Placed[],
  words: readonly string[],
  texts: readonly string[]
): PlacementFailure[] {
  return words.flatMap((word) => {
    const wanted = texts.reduce((sum, text) => sum + occurrences(text, word), 0);
    const counts = blocks.map(({ node }) => occurrences(textBlockOf(node).text, word));
    const held = counts.reduce((sum, count) => sum + count, 0);
    if (held <= wanted) return [];
    const holders = blocks.filter((_, index) => (counts[index] ?? 0) > 0);
    const where = holders.map(whereIs).join(", ");
    const detail = `${word} stands ${held} times where ${wanted} was wanted: in ${where}`;
    return [failure("duplicate", detail)];
  });
}

function deletedFailures(
  blocks: readonly Placed[],
  deleted: readonly string[]
): PlacementFailure[] {
  return deleted.flatMap((word) => {
    const holders = blocks.filter(({ node }) => textBlockOf(node).text.includes(word));
    if (holders.length === 0) return [];
    const where = holders.map(whereIs).join(", ");
    const detail = `${word}, which this order deletes on purpose, stands in ${where}`;
    return [failure("deleted word kept", detail)];
  });
}

/** The failures of `tree` against `placement`: its target found by `find`, the shape around it
 *  read by `around`, and `texts`, every text of the placement's table, list or document. */
function placementFailures<Of extends PlacementExpectation>(
  tree: DocumentJSON,
  placement: Of,
  texts: readonly string[],
  find: (tree: DocumentJSON, placement: Of) => Target | PlacementFailure,
  around: (target: Target, placement: Of, tree: DocumentJSON) => PlacementFailure[]
): PlacementFailure[] {
  const wanted = wantedText(placement);
  const starts = wordStarts(wanted, placement.words);
  const blocks = placedNodes(tree, isTextBlock);
  const deleted = deletedFailures(blocks, placement.deleted ?? []);
  const target = find(tree, placement);
  if ("kind" in target) return [target, ...deleted];
  const words = texts.flatMap((text) => text.split(/\s+/u).filter((token) => token !== ""));
  const named = [...new Set([...placement.words.map(({ word }) => word), ...words])];
  return [
    ...textFailures(target, wanted, placement.words, blocks),
    ...markFailures(target, wanted, placement.words, starts),
    ...around(target, placement, tree),
    ...duplicateFailures(blocks, named, texts),
    ...deleted,
  ];
}

/** Each way `tree` misplaces what `placement` names, none where it holds it as named: the target
 *  found once, its exact text, each word's marks, an item's box, the shape around it, no word it
 *  names more often than that shape holds it, and no word the order deletes. A placement that
 *  names no target of its own shape, or whose words do not make up its target's text, is refused
 *  with an error, never read as a tree's failure. */
export function placementOf(
  tree: DocumentJSON,
  placement: PlacementExpectation
): PlacementFailure[] {
  if ("item" in placement) {
    const blocks = placement.document ?? [placement.list];
    const texts = blocks.flatMap((block) =>
      typeof block === "string" ? [block] : itemsOf(block).map((item) => item.text)
    );
    return placementFailures(tree, placement, texts, itemTarget, itemFailures);
  }
  if ("paragraph" in placement) {
    return placementFailures(tree, placement, placement.blocks, paragraphTarget, documentFailures);
  }
  const texts = placement.table.rows.flat();
  return placementFailures(tree, placement, texts, cellTarget, tableFailures);
}
