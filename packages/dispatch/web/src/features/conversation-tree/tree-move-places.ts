import { type AssembledTree, isRemoved, type TreeRow, wroteBy } from "./assemble";
import { kindsUnder, placeAmong, underAddress } from "./tree-lines";
import type { NodeMove, NodePlace } from "./tree-node-acts";
import { TREE_WORDS } from "./tree-words";

/** The ways a row moves: in under the row above it, out to its parent's level, or one row up or
 *  down among the rows drawn beside it. */
export type MoveWay = "indent" | "outdent" | "up" | "down";

/** Where a row goes when it moves, and where it stood, to take the move back. */
export type MovePlaces = NodeMove;

/** What the tree lets a reader move, read when a row is to move. */
export interface MoveGround {
  readonly issueKey: string;
  readonly mayWrite: boolean;
  readonly reader: string;
  readonly tree: AssembledTree;
  readonly zoom: string | null;
}

/** The row a move places under: a question's answer row places under its question. */
function nodeAbove(tree: AssembledTree, id: string | null): string | null {
  const found = id === null ? null : tree.rows.get(id);
  return found?.kind === "answer" ? found.parent : id;
}

/** A row the reader may move: its address, and whether it may stand under a row (undefined, the
 *  issue). */
interface Mover {
  readonly address: string;
  readonly takes: (parent: TreeRow | undefined) => boolean;
}

function moverOf({ issueKey, mayWrite, reader, tree }: MoveGround, row: TreeRow): Mover | string {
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
  const takes = (parent: TreeRow | undefined): boolean => {
    if (kind !== "post") return kindsUnder(parent).includes(kind);
    if (parent === undefined) return true;
    const held = parent.node.kind;
    if (held !== "ask" && held !== "comment" && held !== "requirement" && held !== "check") {
      return false;
    }
    return parent.state !== "deleted";
  };
  return { address, takes };
}

/** Whether the reader may move the row, and it may stand under the row `parent` (null, the
 *  issue). */
export function mayStandUnder(ground: MoveGround, row: TreeRow, parent: string | null): boolean {
  const mover = moverOf(ground, row);
  return (
    typeof mover !== "string" &&
    mover.takes(parent === null ? undefined : ground.tree.rows.get(parent))
  );
}

/** The places a row moves between when it goes in under the row above it, out to its parent's
 *  level, or past the row drawn above or below it, or the words that say why it may not move that
 *  way. */
export function movePlaces(ground: MoveGround, row: TreeRow, way: MoveWay): MovePlaces | string {
  const { issueKey, tree, zoom } = ground;
  const mover = moverOf(ground, row);
  if (typeof mover === "string") return mover;
  const { address, takes } = mover;
  const siblingsOf = (parent: string | null): readonly string[] =>
    parent === null ? tree.roots : (tree.rows.get(parent)?.children ?? []);
  const placeIn = (parent: string | null, above: string | null): NodePlace | undefined =>
    placeAmong(issueKey, tree, parent, above);
  const standing = nodeAbove(tree, row.parent);
  if (!takes(standing === null ? undefined : tree.rows.get(standing))) {
    return TREE_WORDS.reports.standsNowhere;
  }
  const siblings = siblingsOf(row.parent);
  const at = siblings.indexOf(row.id);
  const above = at > 0 ? (siblings[at - 1] ?? null) : null;
  const back = placeIn(row.parent, above);
  if (back === undefined) return TREE_WORDS.reports.standsNowhere;
  if (way === "up" || way === "down") {
    const to = stepPlace(tree, row, way, siblings, placeIn);
    return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
  }
  if (way === "indent") {
    if (above === null) return TREE_WORDS.reports.firstUnderIt;
    const target = tree.rows.get(above);
    if (target === undefined || !takes(target)) return TREE_WORDS.reports.standsNowhere;
    const last = target.children.at(-1) ?? null;
    const to = placeIn(above, last);
    return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
  }
  const held = standing;
  if (held === null || held === nodeAbove(tree, zoom)) return TREE_WORDS.reports.topLevel;
  const parent = tree.rows.get(held);
  if (parent === undefined) return TREE_WORDS.reports.standsNowhere;
  const out = nodeAbove(tree, parent.parent);
  const over = out === null ? undefined : tree.rows.get(out);
  if (out !== null && over === undefined) return TREE_WORDS.reports.standsNowhere;
  if (!takes(over)) return TREE_WORDS.reports.standsNowhere;
  const to = placeIn(out, parent.id);
  return to === undefined ? TREE_WORDS.reports.standsNowhere : { address, back, to };
}

/** Where a row goes one step up or down among the rows drawn beside it, or undefined past the
 *  first or the last of them. A question's answer row stands last and is no node, so no row passes
 *  it; a requirement draws its checks first, so a check steps among checks and another row among
 *  the others. */
function stepPlace(
  tree: AssembledTree,
  row: TreeRow,
  way: "up" | "down",
  siblings: readonly string[],
  placeIn: (parent: string | null, above: string | null) => NodePlace | undefined
): NodePlace | undefined {
  const sorted = row.parent !== null && tree.rows.get(row.parent)?.kind === "requirement";
  const isCheck = (id: string) => tree.rows.get(id)?.kind === "check";
  const beside = siblings.filter(
    (id) => tree.rows.get(id)?.kind !== "answer" && (!sorted || isCheck(id) === isCheck(row.id))
  );
  const at = beside.indexOf(row.id);
  if (at === -1 || (way === "up" ? at === 0 : at === beside.length - 1)) return undefined;
  return placeIn(row.parent, way === "up" ? (beside[at - 2] ?? null) : (beside[at + 1] ?? null));
}

function checksFirst(
  tree: AssembledTree,
  row: TreeRow,
  under: string | null,
  above: string | null
): boolean {
  const parent = under === null ? undefined : tree.rows.get(under);
  if (parent?.kind !== "requirement") return true;
  const isCheck = (id: string) => tree.rows.get(id)?.kind === "check";
  const checks = parent.children.filter((id) => id !== row.id && isCheck(id));
  if (isCheck(row.id)) return above === null || isCheck(above);
  return above === null ? checks.length === 0 : !isCheck(above) || above === checks.at(-1);
}

export function dropPlaces(
  ground: MoveGround,
  row: TreeRow,
  parent: string | null,
  above: string | null
): MovePlaces | undefined {
  const { issueKey, tree } = ground;
  const mover = moverOf(ground, row);
  if (typeof mover === "string") return undefined;
  const under = nodeAbove(tree, parent);
  const holder = under === null ? undefined : tree.rows.get(under);
  if ((under !== null && holder === undefined) || !mover.takes(holder)) return undefined;
  if (above !== null && tree.rows.get(above)?.kind === "answer") return undefined;
  if (!checksFirst(tree, row, under, above)) return undefined;
  const beside = row.parent === null ? tree.roots : (tree.rows.get(row.parent)?.children ?? []);
  const at = beside.indexOf(row.id);
  const back = placeAmong(issueKey, tree, row.parent, at > 0 ? (beside[at - 1] ?? null) : null);
  const to = placeAmong(issueKey, tree, under, above);
  if (back === undefined || to === undefined) return undefined;
  if (to.under === back.under && to.after === back.after) return undefined;
  return { address: mover.address, back, to };
}
