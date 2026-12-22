/** bun e2e/witness/measure-merge-base.ts <merge-base records dir>... > e2e/witness/merge-base-results.ts,
 *  then `bunx biome check --write e2e/witness/merge-base-results.ts`.
 *
 *  Writes `main`'s measured result (`MeasuredResult`) for each case and order of the merge base's
 *  records that asserts main's own result: the losses every surface shows, where the case's text
 *  stands, read from the stored tree in the shape of the case's own placement for that order, with
 *  the whole document around a list item, and whether main's server refused the API's write. A row
 *  of such a case then asserts that result at the merge base, single-build and cross-build alike,
 *  and so does a row of a limit that gives main's result (`rowExpectation`, `expectations.ts`).
 *  For a case `knownLoss` lists, which names no placement, it writes the losses, the duplicates
 *  and the extras every surface shows, an empty list included, and every row of that case, at the
 *  head too, asserts exactly those. A case that names no placement and is no known loss asserts no
 *  result of main's, so it writes none for it.
 *  It refuses a case and order whose records disagree,
 *  across surfaces, topologies, process counts or builds, since one result per order must hold for
 *  every one of them, and it reads each record back through `placementOf` before it writes. */

import { readFileSync } from "node:fs";

import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { type MeasuredResult, type OrderId, witnessCases } from "./cases";
import { textBlockOf } from "./judge";
import { knownLoss } from "./known-losses";
import {
  type DocumentBlock,
  type ItemShape,
  LISTS,
  type ListShape,
  type PlacedWord,
  type PlacementExpectation,
  placementOf,
  ROWS,
  type TableShape,
} from "./placement";
import type { WitnessRecord } from "./record";
import { recordFiles } from "./report";

/** Marks a placement does not compare (`placement.ts`). */
const PROVENANCE: Readonly<Partial<Record<string, true>>> = { proofAuthored: true };

/** The words of a text block: its runs of characters that are no whitespace and carry the same
 *  marks, so a word typed against another with other marks is a word of its own. */
export function wordsOf(block: DocumentJSON): PlacedWord[] {
  const { marks, text } = textBlockOf(block);
  const words: PlacedWord[] = [];
  let word = "";
  let held: string[] = [];
  const close = () => {
    if (word !== "") words.push({ marks: held, word });
    word = "";
  };
  for (let at = 0; at < text.length; at += 1) {
    const character = text[at] ?? "";
    if (/\s/u.test(character)) {
      close();
      continue;
    }
    const here = (marks[at] ?? []).filter((mark) => !PROVENANCE[mark]).sort();
    if (word !== "" && here.join(" ") !== held.join(" ")) close();
    if (word === "") held = here;
    word += character;
  }
  close();
  return words;
}

function firstParagraphText(item: DocumentJSON): string {
  const paragraph = item.content?.[0];
  return paragraph === undefined ? "" : textBlockOf(paragraph).text;
}

function shapeOfList(list: DocumentJSON): ListShape {
  const items = (list.content ?? []).map((item): ItemShape => {
    const checked = item.attrs?.checked;
    const nested = (item.content ?? []).find((child) => LISTS[child.type]);
    return {
      checked: typeof checked === "boolean" ? checked : null,
      text: firstParagraphText(item),
      ...(nested === undefined ? {} : { list: shapeOfList(nested) }),
    };
  });
  return { items, type: list.type as ListShape["type"] };
}

/** The list items of `tree` whose first paragraph starts with `start`, each with the outermost
 *  list that holds it. */
function itemsStarting(
  tree: DocumentJSON,
  start: string
): { item: DocumentJSON; outer: DocumentJSON }[] {
  const found: { item: DocumentJSON; outer: DocumentJSON }[] = [];
  const visit = (node: DocumentJSON, outer: DocumentJSON | undefined) => {
    const holder = outer ?? (LISTS[node.type] ? node : undefined);
    if (node.type === "list_item" && holder !== undefined) {
      if (firstParagraphText(node).startsWith(start)) found.push({ item: node, outer: holder });
    }
    for (const child of node.content ?? []) visit(child, holder);
  };
  visit(tree, undefined);
  return found;
}

function topLevelBlocks(tree: DocumentJSON): DocumentBlock[] {
  return (tree.content ?? []).map((block) =>
    LISTS[block.type] ? shapeOfList(block) : textBlockOf(block).text
  );
}

function tableOf(tree: DocumentJSON): DocumentJSON {
  const tables: DocumentJSON[] = [];
  const visit = (node: DocumentJSON) => {
    if (node.type === "table") tables.push(node);
    for (const child of node.content ?? []) visit(child);
  };
  visit(tree);
  const [table, ...more] = tables;
  if (table === undefined || more.length > 0)
    throw new Error(`the tree holds ${tables.length} tables`);
  return table;
}

/** Where the case's text stands in `tree`, in the shape of `head`, the case's placement at the
 *  head: the same target, read as `tree` holds it, and only those of `head`'s deliberately
 *  deleted words that no text of `tree` holds. */
export function measuredPlacement(
  tree: DocumentJSON,
  head: PlacementExpectation
): PlacementExpectation {
  const text = JSON.stringify(tree);
  const deleted = (head.deleted ?? []).filter((word) => !text.includes(word));
  const withDeleted = deleted.length > 0 ? { deleted } : {};
  if ("item" in head) {
    const [only, ...more] = itemsStarting(tree, head.item);
    if (only === undefined || more.length > 0) {
      throw new Error(
        `the tree holds ${more.length + (only === undefined ? 0 : 1)} items starting ${head.item}`
      );
    }
    const paragraph = only.item.content?.[0];
    if (paragraph === undefined)
      throw new Error(`the item starting ${head.item} holds no paragraph`);
    return {
      document: topLevelBlocks(tree),
      item: head.item,
      list: shapeOfList(only.outer),
      words: wordsOf(paragraph),
      ...withDeleted,
    };
  }
  if ("paragraph" in head) {
    const blocks = (tree.content ?? []).map((block) => textBlockOf(block).text);
    const found = (tree.content ?? []).filter(
      (block) => block.type === "paragraph" && textBlockOf(block).text.startsWith(head.paragraph)
    );
    const [paragraph, ...more] = found;
    if (paragraph === undefined || more.length > 0) {
      throw new Error(`the tree holds ${found.length} paragraphs starting ${head.paragraph}`);
    }
    return { blocks, paragraph: head.paragraph, words: wordsOf(paragraph), ...withDeleted };
  }
  const table = tableOf(tree);
  const rows = (table.content ?? []).filter((row) => ROWS[row.type]);
  const shape: TableShape = {
    headerRows:
      rows.findIndex((row) => row.type !== "table_header_row") < 0
        ? rows.length
        : rows.findIndex((row) => row.type !== "table_header_row"),
    rows: rows.map((row) =>
      (row.content ?? []).map((cell) => textBlockOf(cell.content?.[0] ?? cell).text)
    ),
  };
  const cell = rows[head.cell.row]?.content?.[head.cell.column];
  const block = cell?.content?.[0];
  if (block === undefined)
    throw new Error(`the table holds no cell at ${head.cell.row}, ${head.cell.column}`);
  return { cell: head.cell, table: shape, words: wordsOf(block), ...withDeleted };
}

/** The losses every surface of `record` shows, each `<kind> <what>`; refused where surfaces differ. */
export function measuredLosses(record: WitnessRecord): string[] {
  const judgement = record.judgement;
  if (judgement === null || judgement.verdict === "not producible") {
    throw new Error("the record has no content judgement");
  }
  const by = new Map<string, Set<string>>();
  for (const surface of judgement.surfaces) by.set(surface, new Set());
  for (const loss of judgement.lost) by.get(loss.surface)?.add(`${loss.kind} ${loss.what}`);
  const sets = [...by.values()].map((set) => [...set].sort().join("\n"));
  if (new Set(sets).size !== 1) throw new Error("the surfaces show different losses");
  return [...(by.values().next().value ?? [])].sort();
}

/** The entries of the judgement's `list`, its duplicates or its extras, that every surface of
 *  `record` shows, each `<kind> <text> within <text>`; refused where surfaces differ. */
export function measuredTexts(record: WitnessRecord, list: "duplicated" | "extra"): string[] {
  const judgement = record.judgement;
  if (judgement === null || judgement.verdict === "not producible") {
    throw new Error("the record has no content judgement");
  }
  const by = new Map<string, string[]>();
  for (const surface of judgement.surfaces) by.set(surface, []);
  for (const { kind, surface, text, within } of judgement[list]) {
    by.get(surface)?.push(`${kind} ${text} within ${within}`);
  }
  const sets = [...by.values()].map((each) => [...each].sort().join("\n"));
  if (new Set(sets).size !== 1) throw new Error(`the surfaces show different ${list} lists`);
  return [...(by.values().next().value ?? [])].sort();
}

/** Every recorded tree of `record`: the stored final one, each page's before and after its
 *  reload, each reader's, and after a rollback the stored one, which b's reads left. */
function recordedTrees(record: WitnessRecord): [string, DocumentJSON][] {
  const trees: [string, DocumentJSON][] = [];
  if (record.stored.final !== null) trees.push(["stored", record.stored.final.tree]);
  const reads = [
    ...Object.entries(record.live?.pages ?? {}).map(
      ([name, read]) => [`page:${name}`, read] as const
    ),
    ...Object.entries(record.reloaded.pages).map(
      ([name, read]) => [`reloaded:${name}`, read] as const
    ),
    ...Object.entries(record.reloaded.readers).map(
      ([name, read]) => [`reader:${name}`, read] as const
    ),
  ];
  for (const [name, read] of reads) if (read?.tree) trees.push([name, read.tree]);
  if (record.rollback !== undefined) trees.push(["rollback:stored", record.rollback.stored.tree]);
  return trees;
}

/** The classes whose rows assert a result other than main's own: the same delete as with the
 *  change, the doubled header, the schema result. */
const notMain: Readonly<Partial<Record<string, true>>> = {
  "deletion control": true,
  "doubled header": true,
  "not producible": true,
};

/** A record `measureMergeBase` reads main's result from, with its order and its case's placement
 *  at the head for that order, where the case names one. */
interface MeasuredRecord {
  readonly record: WitnessRecord;
  readonly order: OrderId;
  readonly head?: PlacementExpectation;
}

/** The records of `records` that measure main's own result: a row of a class that asserts it,
 *  no control, no error, and a case and order that names no result of its own at main: a case
 *  that names where its text stands, or one `knownLoss` lists, which names no placement. */
function measuredRecords(records: readonly WitnessRecord[]): MeasuredRecord[] {
  return records.flatMap((record) => {
    const rowClass = record.expectation?.class;
    if (rowClass === undefined || notMain[rowClass] || record.case.control !== null) return [];
    // A row that met an error measured nothing.
    if (record.errors.length > 0) return [];
    const witnessCase = witnessCases.find((candidate) => candidate.id === record.case.id);
    const order = record.order.id as OrderId;
    if (witnessCase !== undefined && witnessCase.placement === undefined) {
      return knownLoss.has(witnessCase.id) ? [{ order, record }] : [];
    }
    const head = witnessCase?.placement?.[order];
    if (witnessCase === undefined || head === undefined) {
      throw new Error(`${record.case.id} ${order}: no placement at the head to read main's in`);
    }
    // The case names main's result itself where it holds more than this reads.
    if (witnessCase.atMergeBase?.[order] !== undefined) return [];
    return [{ head, order, record }];
  });
}

/** `main`'s result for each case and order of `records`, keyed `<case> <order>`, read back from
 *  every record through `placementOf` where it names a placement. */
export function measureMergeBase(records: readonly WitnessRecord[]): Map<string, MeasuredResult> {
  const results = new Map<string, { result: MeasuredResult; key: string }>();
  for (const { head, order, record } of measuredRecords(records)) {
    const tree = record.stored.final?.tree;
    if (tree === undefined) throw new Error(`${record.case.id} ${order}: no stored tree`);
    const refused = record.order.events.some(
      ({ what }) => what === "the server refused the API write"
    );
    const duplicated = measuredTexts(record, "duplicated");
    const placement = head === undefined ? undefined : measuredPlacement(tree, head);
    // A known loss names no placement to say which words stand, so its result names main's
    // duplicates and extras whole, none included.
    const texts =
      head === undefined
        ? { duplicated, extra: measuredTexts(record, "extra") }
        : duplicated.length > 0
          ? { duplicated }
          : {};
    const result: MeasuredResult = {
      lost: measuredLosses(record),
      ...texts,
      ...(placement === undefined ? {} : { placement }),
      ...(refused ? { refused: true as const } : {}),
    };
    const id = `${record.case.id} ${order}`;
    const key = JSON.stringify(result);
    const known = results.get(id);
    if (known !== undefined && known.key !== key) {
      throw new Error(`${id}: two records disagree on main's result:\n${known.key}\n${key}`);
    }
    if (placement !== undefined) {
      for (const [name, recorded] of recordedTrees(record)) {
        const failures = placementOf(recorded, placement);
        if (failures.length > 0) {
          throw new Error(`${id} ${name}: ${JSON.stringify(failures)}`);
        }
      }
    }
    results.set(id, { key, result });
  }
  return new Map(
    [...results].sort(([a], [b]) => a.localeCompare(b)).map(([id, { result }]) => [id, result])
  );
}

/** The lines of the generated file's header that name what it was measured from: the merge base,
 *  the build process a served in the records measured, and how many of those records name each
 *  set of commits (`WitnessRecord.commits`). */
function measuredFrom(records: readonly WitnessRecord[]): string[] {
  const measured = measuredRecords(records).map(({ record }) => record.commits);
  const named = (commit: string | null | undefined) => commit ?? "unrecorded";
  const mergeBases = [...new Set(measured.map(({ processes }) => named(processes.a?.commit)))];
  const groups = new Map<string, number>();
  for (const { harness, processes, source } of measured) {
    const commits = [
      `source ${named(source)}`,
      `harness ${named(harness)}`,
      ...Object.entries(processes)
        .sort(([a], [b]) => a.localeCompare(b))
        .map(([process, build]) => `process ${process} ${named(build?.commit)}`),
    ].join(",\n *    ");
    groups.set(commits, (groups.get(commits) ?? 0) + 1);
  }
  return [
    ` *  The merge base: ${mergeBases.sort().join(", ")}, the build process a`,
    " *  served in the records measured.",
    ` *  Measured from ${measured.length} records, by the commits each names:`,
    ...[...groups]
      .sort(([a], [b]) => a.localeCompare(b))
      .map(([commits, count]) => ` *  - ${count} records: ${commits}`),
  ];
}

if (import.meta.main) {
  const directories = process.argv.slice(2);
  if (directories.length === 0) {
    console.error("usage: bun e2e/witness/measure-merge-base.ts <merge-base records dir>...");
    process.exit(2);
  }
  const records = directories.flatMap((directory) =>
    recordFiles(directory).map((file) => JSON.parse(readFileSync(file, "utf8")) as WitnessRecord)
  );
  const results = measureMergeBase(records);
  const entries = [...results].map(
    ([id, result]) => `  [${JSON.stringify(id)}, ${JSON.stringify(result)}],`
  );
  process.stdout.write(
    [
      "/** `main`'s measured result for each case and order: written by",
      " *  `bun e2e/witness/measure-merge-base.ts` from the merge base's records, single-build and",
      " *  cross-build, which agree on each.",
      " *",
      ...measuredFrom(records),
      " */",
      'import type { MeasuredResult } from "./cases";',
      "",
      "export const measuredAtMergeBase: ReadonlyMap<string, MeasuredResult> = new Map([",
      ...entries,
      "]);",
      "",
    ].join("\n")
  );
}
