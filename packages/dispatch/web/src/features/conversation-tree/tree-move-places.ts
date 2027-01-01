import { type AssembledTree, isRemoved, type TreeRow, wroteBy } from "./assemble";
import { kindsUnder, placeAmong, underAddress } from "./tree-lines";
import { TREE_WORDS } from "./tree-words";
import type { NodePlace } from "./useNodeActs";

/** Where a row goes when it moves in or out a level, and where it stood, to take the move back. */
export interface MovePlaces {
  readonly address: string;
  readonly to: NodePlace;
  readonly back: NodePlace;
}

/** What the tree lets a reader move, read when a row is to move. */
export interface MoveGround {
  readonly issueKey: string;
  readonly mayWrite: boolean;
  readonly reader: string;
  readonly tree: AssembledTree;
  readonly zoom: string | null;
}

/** The places a row moves between when it goes in under the row above it or out to its parent's
 *  level, or the words that say why it may not move that way. */
export function movePlaces(
  { issueKey, mayWrite, reader, tree, zoom }: MoveGround,
  row: TreeRow,
  way: "indent" | "outdent"
): MovePlaces | string {
  const kind = row.kind;
  const writes = kind === "requirement" || kind === "check";
  if (!writes && kind !== "post" && kind !== "question") {
    return TREE_WORDS.reports.writeMoveHeld;
  }
  const address = underAddress(issueKey, row.id, tree);
  if (!mayWrite || isRemoved(row.state) || address === undefined) {
    return TREE_WORDS.reports.notYours;
  }
  if (!writes && !wroteBy(row, reader)) return TREE_WORDS.reports.notYours;
  const nodeAbove = (id: string | null): string | null => {
    const found = id === null ? null : tree.rows.get(id);
    return found?.kind === "answer" ? found.parent : id;
  };
  const takes = (parent: TreeRow | undefined): boolean => {
    if (kind !== "post") return kindsUnder(parent).includes(kind);
    if (parent === undefined) return true;
    const held = parent.node.kind;
    if (held !== "ask" && held !== "comment" && held !== "requirement" && held !== "check") {
      return false;
    }
    return parent.state !== "deleted";
  };
  const siblingsOf = (parent: string | null): readonly string[] =>
    parent === null ? tree.roots : (tree.rows.get(parent)?.children ?? []);
  const placeIn = (parent: string | null, above: string | null): NodePlace | undefined =>
    placeAmong(issueKey, tree, parent, above);
  const standing = nodeAbove(row.parent);
  if (!takes(standing === null ? undefined : tree.rows.get(standing))) {
    return TREE_WORDS.reports.standsNowhere;
  }
  const siblings = siblingsOf(row.parent);
  const at = siblings.indexOf(row.id);
  const above = at > 0 ? (siblings[at - 1] ?? null) : null;
  const back = placeIn(row.parent, above);
  if (back === undefined) return TREE_WORDS.reports.standsNowhere;
  if (way === "indent") {
    if (above === null) return TREE_WORDS.reports.firstUnderIt;
    const target = tree.rows.get(above);
    if (target === undefined || !takes(target)) return TREE_WORDS.reports.standsNowhere;
    const last = target.children.at(-1) ?? null;
    const to = placeIn(above, last);
    return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
  }
  const held = standing;
  if (held === null || held === nodeAbove(zoom)) return TREE_WORDS.reports.topLevel;
  const parent = tree.rows.get(held);
  if (parent === undefined) return TREE_WORDS.reports.standsNowhere;
  const out = nodeAbove(parent.parent);
  const over = out === null ? undefined : tree.rows.get(out);
  if (out !== null && over === undefined) return TREE_WORDS.reports.standsNowhere;
  if (!takes(over)) return TREE_WORDS.reports.standsNowhere;
  const to = placeIn(out, parent.id);
  return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
}
