import type { DocumentJSON, DocumentMarkJSON } from "@legion/proof-editor";

export interface Highlight {
  by: string;
  id: string;
  quote: string;
}

const COMMENT_MARK = "proofComment";

interface Search {
  found: number;
  readonly mark: DocumentMarkJSON;
  readonly quote: string;
}

function markRow(row: readonly DocumentJSON[], search: Search): readonly DocumentJSON[] {
  const text = row.map((node) => node.text ?? "").join("");
  let at = text.indexOf(search.quote);
  if (at === -1) return row;
  const from = search.found === 0 ? at : -1;
  while (at !== -1) {
    search.found += 1;
    at = text.indexOf(search.quote, at + 1);
  }
  if (from === -1) return row;

  const to = from + search.quote.length;
  const marked: DocumentJSON[] = [];
  let start = 0;
  for (const node of row) {
    const own = node.text ?? "";
    const quoteFrom = Math.max(from - start, 0);
    const quoteTo = Math.min(to - start, own.length);
    start += own.length;
    if (quoteTo <= quoteFrom) {
      marked.push(node);
      continue;
    }
    if (quoteFrom > 0) marked.push({ ...node, text: own.slice(0, quoteFrom) });
    marked.push({
      ...node,
      marks: [...(node.marks ?? []), search.mark],
      text: own.slice(quoteFrom, quoteTo),
    });
    if (quoteTo < own.length) marked.push({ ...node, text: own.slice(quoteTo) });
  }
  return marked;
}

function markNode(node: DocumentJSON, search: Search): DocumentJSON {
  const children = node.content;
  if (children === undefined) return node;
  const content: DocumentJSON[] = [];
  let changed = false;
  let row: DocumentJSON[] = [];
  const closeRow = () => {
    if (row.length === 0) return;
    const marked = markRow(row, search);
    if (marked !== row) changed = true;
    content.push(...marked);
    row = [];
  };
  for (const child of children) {
    if (child.type === "text") {
      row.push(child);
      continue;
    }
    closeRow();
    const next = markNode(child, search);
    if (next !== child) changed = true;
    content.push(next);
  }
  closeRow();
  return changed ? { ...node, content } : node;
}

export function embedHighlight(tree: DocumentJSON, highlight: Highlight): DocumentJSON | undefined {
  const search: Search = {
    found: 0,
    mark: { attrs: { by: highlight.by, id: highlight.id }, type: COMMENT_MARK },
    quote: highlight.quote,
  };
  const marked = markNode(tree, search);
  return search.found === 1 ? marked : undefined;
}
