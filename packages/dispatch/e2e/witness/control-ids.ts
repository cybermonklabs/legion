/** The IDs a single-writer list retype must keep, read against that run's own stored seed.
 *  IDs are random per seed, so the head/base comparison masks them; this check does not. */
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { textBlockOf } from "./judge";
import type { WitnessRecord } from "./record";

/** A tree with block IDs masked, and every other attribute, mark and character unchanged. */
export function maskBlockIds(tree: DocumentJSON): DocumentJSON {
  const attrs = tree.attrs;
  return {
    ...tree,
    ...(attrs === undefined
      ? {}
      : {
          attrs: { ...attrs, ...(Object.hasOwn(attrs, "blockId") ? { blockId: "<blockId>" } : {}) },
        }),
    ...(tree.content === undefined ? {} : { content: tree.content.map(maskBlockIds) }),
  };
}

const containers: Readonly<Record<string, true>> = {
  bullet_list: true,
  ordered_list: true,
  list_item: true,
  blockquote: true,
  footnote_definition: true,
  table: true,
  table_header_row: true,
  table_row: true,
  table_header: true,
  table_cell: true,
};

/** Whether this control's writer retypes a list, by a page or through the API. A typist-alone
 *  control of the same case does not retype anything. */
export function isRetypeControl(record: WitnessRecord): boolean {
  return (
    record.case.control !== null &&
    Object.values(record.case.edits).some(
      (edit) =>
        edit?.kind === "document-replaced" ||
        edit?.kind === "list-retyped" ||
        edit?.kind === "list-retyped-in-turn"
    )
  );
}

/** A kept item is identified by its unchanged first paragraph, not by its ID (the thing being
 *  checked). These controls do not move items while retyping. Descendants are paired in place:
 *  an unchanged descendant keeps its ID, and a changed same-kind untyped container keeps its
 *  own ID and pairs its children, the carryKept rule of pmdoc/carry_block_ids.go. */
export function keptRetypeIdFailures(record: WitnessRecord): string[] {
  if (!isRetypeControl(record)) return [];
  const seed = record.stored.seed?.tree;
  const final = record.stored.final?.tree;
  if (seed === undefined || final === undefined)
    return ["the retype control has no seed/final tree"];
  const items = (tree: DocumentJSON) => {
    const found = new Map<string, { node: DocumentJSON; path: string }[]>();
    const visit = (node: DocumentJSON, path: string) => {
      if (node.type === "list_item") {
        const paragraph = node.content?.[0];
        const text = paragraph === undefined ? "" : textBlockOf(paragraph).text;
        found.set(text, [...(found.get(text) ?? []), { node, path }]);
      }
      for (const [index, child] of (node.content ?? []).entries()) visit(child, `${path}/${index}`);
    };
    visit(tree, "doc");
    return found;
  };
  const after = items(final);
  const failures: string[] = [];
  let paired = 0;
  const check = (before: DocumentJSON, next: DocumentJSON, path: string, item = false) => {
    if (before.type !== next.type) return;
    if (!item && !containers[before.type]) {
      const unchanged = JSON.stringify(maskBlockIds(before)) === JSON.stringify(maskBlockIds(next));
      if (!unchanged) return;
    }
    const id = before.attrs?.blockId;
    if (typeof id === "string") {
      paired += 1;
      if (next.attrs?.blockId !== id) {
        failures.push(`${path}: kept blockId ${id} became ${String(next.attrs?.blockId)}`);
      }
    }
    for (const [index, child] of (before.content ?? []).entries()) {
      const nextChild = next.content?.[index];
      if (nextChild !== undefined) check(child, nextChild, `${path}/${index}`);
    }
  };
  for (const [text, before] of items(seed)) {
    const next = after.get(text) ?? [];
    if (before.length !== 1 || next.length !== 1) continue;
    const own = before[0];
    const kept = next[0];
    if (own !== undefined && kept !== undefined) check(own.node, kept.node, own.path, true);
  }
  if (paired === 0) failures.push("the retype control paired no kept block ID with its seed");
  return failures;
}

/** Whether a concurrent row's API retypes the list through a Markdown write, which keeps the block
 *  IDs of the items it pairs (spec v21's retype IDs), so the row's kept target holds its seed ID. */
export function isApiRetypeRow(record: WitnessRecord): boolean {
  const edit = record.case.edits.api;
  return (
    record.case.control === null &&
    (edit?.kind === "document-replaced" || edit?.kind === "list-retyped-in-turn")
  );
}

/** Why the stored document's item whose first paragraph starts with `item` does not keep the
 *  block ID, and its paragraph's, of the one seed item whose first paragraph starts so: the kept
 *  item a retype carries the typed word into, named by text its steps leave. */
export function keptTargetIdFailures(record: WitnessRecord, item: string): string[] {
  const seed = record.stored.seed?.tree;
  const final = record.stored.final?.tree;
  if (seed === undefined || final === undefined) return ["the row has no seed/final tree"];
  const starting = (tree: DocumentJSON) => {
    const found: DocumentJSON[] = [];
    const visit = (node: DocumentJSON) => {
      if (node.type === "list_item") {
        const paragraph = node.content?.[0];
        if (paragraph !== undefined && textBlockOf(paragraph).text.startsWith(item)) {
          found.push(node);
        }
      }
      for (const child of node.content ?? []) visit(child);
    };
    visit(tree);
    return found;
  };
  const [before, ...moreBefore] = starting(seed);
  const [after, ...moreAfter] = starting(final);
  if (before === undefined || moreBefore.length > 0) {
    return [
      `the seed holds ${moreBefore.length + (before === undefined ? 0 : 1)} items starting ${item}`,
    ];
  }
  if (after === undefined || moreAfter.length > 0) {
    return [
      `the stored document holds ${moreAfter.length + (after === undefined ? 0 : 1)} items starting ${item}`,
    ];
  }
  const failures: string[] = [];
  const pairs: [string, DocumentJSON | undefined, DocumentJSON | undefined][] = [
    ["item", before, after],
    ["its paragraph", before.content?.[0], after.content?.[0]],
  ];
  for (const [what, was, is] of pairs) {
    const id = was?.attrs?.blockId;
    if (typeof id !== "string") failures.push(`the seed's ${what} ${item} has no block ID`);
    else if (is?.attrs?.blockId !== id) {
      failures.push(`${what} ${item}: kept blockId ${id} became ${String(is?.attrs?.blockId)}`);
    }
  }
  return failures;
}
