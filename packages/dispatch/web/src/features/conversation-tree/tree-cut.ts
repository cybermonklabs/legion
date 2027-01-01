import { type AssembledTree, isRemoved, type TreeRow } from "./assemble";
import type { DrawnItem, Line } from "./tree-lines";

export type EnterCut =
  | { readonly at: "end"; readonly text: string }
  | { readonly at: "start"; readonly text: string }
  | {
      readonly at: "words";
      readonly first: string;
      readonly second: string;
      readonly joint: string;
    };

export function enterCut(text: string, start: number, end: number): EnterCut {
  const before = text.slice(0, start);
  const after = text.slice(end);
  const kept = start === end ? text : `${before}${after}`;
  if (after.trim() === "") return { at: "end", text: kept };
  if (before.trim() === "") return { at: "start", text: kept };
  const first = before.trimEnd();
  const second = after.trimStart();
  return { at: "words", first, joint: kept.slice(first.length, -second.length), second };
}

export function joinWords(
  above: string,
  below: string
): { readonly text: string; readonly caret: number } {
  const head = above.trimEnd();
  const tail = below.trimStart();
  const joint = head === "" || tail === "" ? "" : " ";
  return { caret: head.length + joint.length, text: `${head}${joint}${tail}` };
}

export function waitsForItsHalf(line: Line, lines: readonly Line[]): boolean {
  return (
    line.stored !== undefined &&
    lines.some((each) => each.takenFrom === line.key && each.stored === undefined)
  );
}

export function placeAbove(items: readonly DrawnItem[], id: string): string | null {
  const at = items.findIndex((item) => item.id === id);
  const self = items[at];
  if (self === undefined) return null;
  for (let index = at - 1; index >= 0; index -= 1) {
    const item = items[index];
    if (item === undefined || item.depth < self.depth) return null;
    if (item.depth === self.depth && item.parent === self.parent) return item.id;
  }
  return null;
}

export function mayGoUp(tree: AssembledTree, row: TreeRow, mayDelete: boolean): boolean {
  if (!mayDelete || row.children.length > 0 || isRemoved(row.state)) return false;
  if (row.state === "settled") return false;
  if (row.kind === "requirement") return Object.keys(row.node.attributes).length === 0;
  if (row.node.kind !== "comment") return false;
  const address = `/comment/${row.node.id}`;
  for (const other of tree.rows.values()) {
    if (other.node.responds_to?.endsWith(address) === true) return false;
  }
  return true;
}

export function withoutRows(tree: AssembledTree, gone: ReadonlySet<string>): AssembledTree {
  if (gone.size === 0 || ![...gone].some((id) => tree.rows.has(id))) return tree;
  const kept = (ids: readonly string[]) => ids.filter((id) => !gone.has(id));
  const rows = new Map<string, TreeRow>();
  for (const [id, row] of tree.rows) {
    if (!gone.has(id)) rows.set(id, { ...row, children: kept(row.children) });
  }
  const byAddress = new Map([...tree.byAddress].filter(([, id]) => !gone.has(id)));
  return { byAddress, order: kept(tree.order), roots: kept(tree.roots), rows };
}
