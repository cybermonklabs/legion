import type { Mark, ProseMirrorNode } from "@legion/proof-editor/display";
import { buildDispatchReference, nodeRouteFromHref } from "../features/refs/routes";
import { readTextReferences } from "../features/refs/text-references";

const SCHEME = "dispatch://";

function bareReferences(text: string): string {
  if (!text.includes(":")) return text;
  let from = 0;
  let value = "";
  for (const found of readTextReferences(text).references) {
    if (found.form !== "address" || found.reference === undefined) continue;
    value += text.slice(from, found.start) + found.reference.replace(/^dispatch:\/\//, "");
    from = found.start + (found.named ?? found.text.length);
  }
  return value + text.slice(from);
}

export function cellText(cell: ProseMirrorNode): string {
  let value = "";
  let plain = "";
  let link: Mark | undefined;
  let linkedAddress = false;
  const flush = () => {
    if (plain === "") return;
    value += bareReferences(plain);
    plain = "";
  };
  cell.descendants((node) => {
    if (node.isText) {
      const words = node.text ?? "";
      const next = node.marks.find((mark) => mark.type.name === "link");
      if (next !== undefined) {
        flush();
        if (link === undefined || !next.eq(link)) {
          const href: unknown = next.attrs.href;
          const route = typeof href === "string" ? nodeRouteFromHref(href) : undefined;
          linkedAddress = route !== undefined;
          value += route === undefined ? words : buildDispatchReference(route).slice(SCHEME.length);
        } else if (!linkedAddress) value += words;
      } else if (node.marks.some((mark) => mark.type.spec.code === true)) {
        flush();
        value += words;
      } else plain += words;
      link = next;
      return false;
    }
    if (node.type.name === "hardbreak") {
      flush();
      if (link === undefined || !linkedAddress) value += " ";
      return false;
    }
    flush();
    link = undefined;
    if (node.type.name === "html") value += String(node.attrs.value ?? "");
    else if (node.isBlock || node.isLeaf) value += " ";
    return !node.isLeaf;
  });
  flush();
  return value.replace(/\s+/g, " ").trim();
}

export function tableColumnKey(cell: ProseMirrorNode, index: number, stable: boolean): string {
  const id: unknown = cell.attrs.blockId;
  return stable && typeof id === "string" && id !== "" ? `id:${id}` : `column:${index}`;
}

export interface MarkdownTableColumn {
  readonly key: string;
  readonly label: string;
}

export interface MarkdownTableRow {
  readonly index: number;
  readonly cells: readonly string[];
  readonly lower: readonly string[];
}

export interface MarkdownTableReading {
  readonly columns: readonly MarkdownTableColumn[];
  readonly rows: MarkdownTableRow[];
}

export function readMarkdownTable(table: ProseMirrorNode, stable: boolean): MarkdownTableReading {
  const columns: MarkdownTableColumn[] = [];
  table.firstChild?.forEach((cell, _offset, index) => {
    columns.push({
      key: tableColumnKey(cell, index, stable),
      label: cellText(cell) || `Column ${index + 1}`,
    });
  });
  const rows: MarkdownTableRow[] = [];
  for (let at = 1; at < table.childCount; at += 1) {
    const row = table.child(at);
    const cells = columns.map((_, index) => {
      const cell = row.maybeChild(index);
      return cell === null ? "" : cellText(cell);
    });
    rows.push({ index: at - 1, cells, lower: cells.map((cell) => cell.toLowerCase()) });
  }
  return { columns, rows };
}
