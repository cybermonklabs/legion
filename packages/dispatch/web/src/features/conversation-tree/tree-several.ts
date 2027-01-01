import type { AssembledTree, TreeRow } from "./assemble";
import { placeAmong, underAddress } from "./tree-lines";
import {
  type MoveGround,
  type MovePlaces,
  type MoveWay,
  mayStandUnder,
  movePlaces,
} from "./tree-move-places";
import { addressRow } from "./tree-placing";

/** The other end of the rows taken in with the first one, after Shift+ArrowDown (`by` 1) or
 *  Shift+ArrowUp (-1): one drawn row further, none when it comes back to the first row, and the
 *  same at the first or the last drawn row. */
export function reachStep(
  shown: readonly string[],
  first: string,
  reach: string | null,
  by: 1 | -1
): string | null {
  if (!shown.includes(first)) return null;
  const at = shown.indexOf(reach ?? first);
  const next = at === -1 ? undefined : shown[at + by];
  if (next === undefined) return reach;
  return next === first ? null : next;
}

/** The drawn rows from the first row to the other end, in the drawn order: the first row alone
 *  when there is no other end, or it is no longer drawn. */
export function rowsTaken(
  shown: readonly string[],
  first: string | null,
  reach: string | null
): readonly string[] {
  if (first === null) return [];
  const from = shown.indexOf(first);
  const to = reach === null ? -1 : shown.indexOf(reach);
  if (from === -1 || to === -1) return [first];
  return shown.slice(Math.min(from, to), Math.max(from, to) + 1);
}

/** The taken rows that no other taken row stands over: an act takes these, each with the rows
 *  under it. */
export function topRows(tree: AssembledTree, ids: readonly string[]): readonly string[] {
  const taken = new Set(ids);
  return ids.filter((id) => {
    let parent = tree.rows.get(id)?.parent ?? null;
    while (parent !== null) {
      if (taken.has(parent)) return false;
      parent = tree.rows.get(parent)?.parent ?? null;
    }
    return true;
  });
}

/** The moves that take rows standing one after another under one parent one way together: the
 *  first row goes where the way sends the rows, and each next row right after the row before it;
 *  each goes back the same way. Undefined when one of them may not go there: then none moves. */
export function blockMoves(
  ground: MoveGround,
  rows: readonly TreeRow[],
  way: MoveWay
): readonly MovePlaces[] | undefined {
  const first = rows[0];
  const last = rows.at(-1);
  if (first === undefined || last === undefined) return undefined;
  const { issueKey, tree } = ground;
  const parent = first.parent === null ? undefined : tree.rows.get(first.parent);
  const siblings = first.parent === null ? tree.roots : (parent?.children ?? []);
  const from = siblings.indexOf(first.id);
  if (from === -1 || rows.some((row, index) => siblings[from + index] !== row.id)) {
    return undefined;
  }
  const isCheck = (row: TreeRow) => row.kind === "check";
  if (parent?.kind === "requirement" && rows.some((row) => isCheck(row) !== isCheck(first))) {
    return undefined;
  }
  const lead = movePlaces(ground, way === "down" ? last : first, way);
  if (typeof lead === "string") return undefined;
  const under = addressRow(lead.to.under);
  if (!rows.every((row) => mayStandUnder(ground, row, under))) return undefined;
  const back = placeAmong(issueKey, tree, first.parent, siblings[from - 1] ?? null);
  if (back === undefined) return undefined;
  const moves: MovePlaces[] = [];
  for (const row of rows) {
    const address = underAddress(issueKey, row.id, tree);
    if (address === undefined) return undefined;
    const before = moves.at(-1)?.address;
    moves.push(
      before === undefined
        ? { address, back, to: lead.to }
        : {
            address,
            back: { after: before, under: back.under },
            to: { after: before, under: lead.to.under },
          }
    );
  }
  return moves;
}
