/** The IDs a single-writer list retype must keep, read against that run's own stored seed.
 *  IDs are random per seed, so the head/base comparison masks them; this check does not. */
import type { DocumentJSON } from "@legion/proof-editor/document-json";

import { isTextBlock, textBlockOf } from "./judge";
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
  const named = new Set<string>();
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
      named.add(id);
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
  // The API's replace that changes only a list's type keeps no other block ID of the list: the
  // new outer list, and anything the alignment does not pair, takes a fresh one (`d-retype-ids`).
  // A replace that also rewrites or deletes an item is no such replace.
  const replaced = Object.entries(record.case.edits).some(
    ([writer, edit]) =>
      writer === "api" &&
      (edit?.kind === "document-replaced" || edit?.kind === "list-retyped-in-turn")
  );
  const texts = (found: Map<string, unknown[]>) =>
    JSON.stringify([...found].map(([text, nodes]) => [text, nodes.length]).sort());
  if (replaced && texts(items(seed)) === texts(after)) {
    const seedIds = new Set<string>();
    const collect = (node: DocumentJSON) => {
      const id = node.attrs?.blockId;
      if (typeof id === "string") seedIds.add(id);
      for (const child of node.content ?? []) collect(child);
    };
    collect(seed);
    const unnamed = (node: DocumentJSON, path: string) => {
      const id = node.attrs?.blockId;
      if (typeof id === "string" && seedIds.has(id) && !named.has(id)) {
        failures.push(
          `${path}: the ${node.type} kept the seed's blockId ${id}, which no kept item names`
        );
      }
      for (const [index, child] of (node.content ?? []).entries())
        unnamed(child, `${path}/${index}`);
    };
    for (const [index, block] of (final.content ?? []).entries()) {
      if (block.type === "bullet_list" || block.type === "ordered_list")
        unnamed(block, `doc/${index}`);
    }
  }
  return failures;
}

/** The textblock of `tree` whose text holds `word`, with the list item or cell around it. */
function holderOf(
  tree: DocumentJSON,
  word: string
): { readonly block: DocumentJSON; readonly container?: DocumentJSON }[] {
  const found: { block: DocumentJSON; container?: DocumentJSON }[] = [];
  const visit = (node: DocumentJSON, container?: DocumentJSON) => {
    const around = Object.hasOwn(CONTAINERS, node.type) ? node : container;
    if (isTextBlock(node) && textBlockOf(node).text.includes(word)) {
      found.push(container === undefined ? { block: node } : { block: node, container });
    }
    for (const child of node.content ?? []) visit(child, around);
  };
  visit(tree);
  return found;
}

/** List items and table cells, the elements whose block ID a carried word's element keeps. */
const CONTAINERS: Readonly<Partial<Record<string, true>>> = {
  list_item: true,
  table_cell: true,
  table_header: true,
};

/** Why a tree surface's element holding a carried word does not hold the block ID of the seed's
 *  element the word was typed into: the carry writes the page's text into the element that holds
 *  the replaced element's block ID, so the textblock holding `carried` keeps the block ID of the
 *  seed textblock holding `anchor`, and a list item around it keeps the seed item's. A cell is
 *  held to its textblock alone, since a promotion changes the cell's type. */
export function carriedIdFailures(
  seed: DocumentJSON,
  surfaces: readonly { readonly name: string; readonly tree?: DocumentJSON }[],
  anchor: string,
  carried: string
): string[] {
  const [was, ...moreWas] = holderOf(seed, anchor);
  if (was === undefined || moreWas.length > 0) {
    return [`the seed holds ${moreWas.length + (was === undefined ? 0 : 1)} blocks with ${anchor}`];
  }
  const failures: string[] = [];
  for (const surface of surfaces) {
    if (surface.tree === undefined) continue;
    const [is, ...moreIs] = holderOf(surface.tree, carried);
    if (is === undefined || moreIs.length > 0) {
      failures.push(
        `${surface.name}: ${moreIs.length + (is === undefined ? 0 : 1)} blocks hold ${carried}`
      );
      continue;
    }
    const pairs: [string, DocumentJSON | undefined, DocumentJSON | undefined][] = [
      ["textblock", was.block, is.block],
    ];
    if (was.container?.type === "list_item") pairs.push(["list item", was.container, is.container]);
    for (const [what, before, after] of pairs) {
      const id = before?.attrs?.blockId;
      if (typeof id !== "string") failures.push(`the seed's ${what} holding ${anchor} has no ID`);
      else if (after?.attrs?.blockId !== id) {
        failures.push(
          `${surface.name}: the ${what} holding ${carried} has blockId ` +
            `${String(after?.attrs?.blockId)}, not ${id}`
        );
      }
    }
  }
  return failures;
}
