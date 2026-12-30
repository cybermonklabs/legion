import { capturedEventObjects } from "./captured-lookups";
import { type ListedBlock, ListedTable, type ParsedText } from "./dispatch-blocks";
import { isJson, type Json, text, tokenOf } from "./replay-values";

export function capturedListed(markdown: string, withBlocks: unknown): ListedBlock[] {
  if (
    !isJson(withBlocks) ||
    text(withBlocks.markdown) !== markdown ||
    !Array.isArray(withBlocks.blocks)
  )
    return [];
  return withBlocks.blocks.filter(isJson).flatMap(({ id, type, from, to, table }) => {
    if (
      typeof id !== "string" ||
      typeof type !== "string" ||
      typeof from !== "number" ||
      typeof to !== "number"
    )
      return [];
    const rows = ListedTable.safeParse(table);
    return [{ id, type, from, to, ...(rows.success ? { table: rows.data } : {}) }];
  });
}

export function anchorOf(row: Json): { document: unknown; block: string } | undefined {
  const anchor = isJson(row.anchor) ? row.anchor : undefined;
  const block = text(anchor?.block_id);
  return anchor !== undefined && block !== undefined && block !== ""
    ? { document: anchor.artifact_id, block }
    : undefined;
}

export function countAnchor(
  counts: Map<string, Map<string, number>>,
  document: string,
  block: string
): void {
  const blocks = counts.get(document) ?? new Map<string, number>();
  blocks.set(block, (blocks.get(block) ?? 0) + 1);
  counts.set(document, blocks);
}

export function anchoredTo(
  block: { readonly id: string; readonly descendants?: readonly string[] },
  counts: ReadonlyMap<string, number> | undefined
): number {
  return (block.descendants ?? []).reduce(
    (sum, descendant) => sum + (counts?.get(descendant) ?? 0),
    counts?.get(block.id) ?? 0
  );
}

export function capturedAnchoredComments(
  paths: Iterable<string>,
  captured: (path: string) => unknown
): Map<string, Map<string, number>> {
  const blockOf = new Map<string, { document: unknown; block: string }>();
  const remember = (comment: unknown) => {
    if (!isJson(comment)) return;
    const anchor = anchorOf(comment);
    if (anchor !== undefined) blockOf.set(String(comment.id), anchor);
    else blockOf.delete(String(comment.id));
  };
  const all = [...paths];
  capturedEventObjects(all, captured, "comment").forEach(remember);
  for (const path of all) {
    const list = /^\/api\/v1\/issues\/[^/?]+\/comments$/.test(path);
    if (!list && !/^\/api\/v1\/comments\/[^/?]+$/.test(path)) continue;
    const body = captured(path);
    const comments = list
      ? Array.isArray(body)
        ? body
        : []
      : isJson(body)
        ? [body.comment, ...(Array.isArray(body.replies) ? body.replies : [])]
        : [];
    comments.forEach(remember);
  }
  const anchored = new Map<string, Map<string, number>>();
  for (const { document, block } of blockOf.values())
    countAnchor(anchored, String(document), block);
  return anchored;
}

export function capturedAnchoredAsks(rows: readonly Json[]): Map<string, Map<string, number>> {
  const counts = new Map<string, Map<string, number>>();
  for (const ask of rows) {
    const anchor = anchorOf(ask);
    const document = text(anchor?.document);
    if (anchor !== undefined && document !== undefined) countAnchor(counts, document, anchor.block);
  }
  return counts;
}

export function blocksOf(
  text: Pick<ParsedText, "blocks">,
  comments: ReadonlyMap<string, number>,
  asks: ReadonlyMap<string, number>
) {
  return text.blocks.map((block) => ({
    from: block.from,
    id: block.id,
    references: { asks: anchoredTo(block, asks), comments: anchoredTo(block, comments) },
    to: block.to,
    token: tokenOf(block.markdown),
    type: block.type,
    ...(block.attributes === undefined ? {} : { attributes: block.attributes }),
    ...(block.table === undefined ? {} : { table: block.table }),
  }));
}
