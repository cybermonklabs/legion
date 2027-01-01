import { type AssembledTree, isRemoved, type TreeRow } from "./assemble";
import type { DrawnItem, Line } from "./tree-lines";

/** What Enter does where the caret stands in a row's words, once a selection is gone: at the end it
 *  opens a row below as before, at the start of words it opens an empty row above, and in the words
 *  it cuts them in two. `joint` is the space the cut took out between the two halves. */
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

/** The words of a row with the words of the row under it at their end, one space between, and where
 *  the caret stands: at the start of the words that came up. */
export function joinWords(
  above: string,
  below: string
): { readonly text: string; readonly caret: number } {
  const head = above.trimEnd();
  const tail = below.trimStart();
  const joint = head === "" || tail === "" ? "" : " ";
  return { caret: head.length + joint.length, text: `${head}${joint}${tail}` };
}

/** Whether a saved line's own words wait: a line cut from it holds the words it gave away and is
 *  not stored yet, so sending these words now could leave those words nowhere. */
export function waitsForItsHalf(line: Line, lines: readonly Line[]): boolean {
  return (
    line.stored !== undefined &&
    lines.some((each) => each.takenFrom === line.key && each.stored === undefined)
  );
}

/** The drawn item right above `id` at its own level, or null when it is the first under its
 *  parent: the place a row opened right above it takes. */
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

/** Whether a saved row may give its words to the row above and go: it is the reader's own to
 *  remove, a post or a requirement with no field, stands over nothing, and no row answers it. A
 *  question keeps its options and the people it asks, a check its field and what it serves, so
 *  neither goes this way. */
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

/** A tree without the rows named: rows whose words went up into the row above them and whose
 *  removal the server has still to answer. */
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
