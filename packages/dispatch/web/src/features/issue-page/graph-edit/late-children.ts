import { useEffect, useLayoutEffect, useRef, useState } from "react";

import type { TreeNode } from "../issue-tree";
import { type DrawnRow, placeOf } from "../tree-fold";
import { placeOfRow, rowKeyOf } from "../tree-keys";
import type { NewRow } from "./new-rows";
import { ownPathWhere } from "./own-path";
import type { PendingChange } from "./pending-changes";

type Press = number | NewRow;

const NO_LATE: ReadonlyMap<string, Press> = new Map();

export interface LateRow {
  readonly key: string;
  readonly readId: string | undefined;
  readonly press: Press;
}

/** Draws a write before the siblings it follows, then draws those siblings after a paint. */
export function useLateChildren(
  root: TreeNode,
  pending: readonly PendingChange[],
  newRows: readonly NewRow[],
  draw: (late: ReadonlySet<string> | undefined, reached: readonly string[]) => DrawnRow[]
): { drawn: DrawnRow[]; lateRow: LateRow | undefined } {
  const seenMove = useRef(0);
  const seenRows = useRef<
    | {
        rows: readonly NewRow[];
        byId: ReadonlyMap<string, NewRow>;
      }
    | undefined
  >(undefined);
  const held = useRef(NO_LATE);
  const [reached, setReached] = useState<readonly string[]>([]);
  let lastMove = seenMove.current;
  let candidates: Map<string, Press> | undefined;
  const mark = (press: Press, match: (node: TreeNode) => boolean) => {
    const path = ownPathWhere(root, match);
    const node = path?.at(-1);
    if (path === undefined || node === undefined) return;
    candidates ??= new Map(held.current);
    const place = placeOf(
      path.slice(0, -1).map((ancestor) => ancestor.id),
      node.id
    );
    candidates.delete(place);
    candidates.set(place, press);
  };
  for (const change of pending) {
    if (change.id <= seenMove.current) continue;
    lastMove = Math.max(lastMove, change.id);
    // The act that made a new row was its pick, not the later PATCH placing it.
    if (change.kind === "place" && change.entry !== "new_below" && change.entry !== "new_under") {
      mark(change.id, (node) => node.readId === change.node);
    }
  }
  if (seenRows.current?.rows !== newRows) {
    for (const row of newRows) {
      const seen = seenRows.current?.byId.get(row.blockId);
      if (seen === undefined || (row.moved !== seen.moved && row.stage !== "unsent")) {
        mark(row, (node) => node.id === row.blockId);
      }
    }
  }

  const late = candidates ?? held.current;
  const drawn = draw(late.size === 0 ? undefined : new Set(late.keys()), reached);
  let committed: Map<string, Press> | undefined;
  let lateRow: LateRow | undefined;
  if (late.size > 0) {
    const byPlace = new Map(
      drawn.flatMap((row) => (row.kind === "node" && row.late ? [[placeOfRow(row), row]] : []))
    );
    for (const [place, press] of late) {
      const row = byPlace.get(place);
      if (row === undefined) continue;
      committed ??= new Map();
      committed.set(place, press);
      lateRow = { key: rowKeyOf(row), press, readId: row.node.readId };
    }
  }
  const frame = useRef<number | undefined>(undefined);
  useLayoutEffect(() => {
    seenMove.current = lastMove;
    if (seenRows.current?.rows !== newRows) {
      seenRows.current = { rows: newRows, byId: new Map(newRows.map((row) => [row.blockId, row])) };
    }
    const next = committed ?? NO_LATE;
    if (samePresses(next, held.current)) {
      return;
    }
    held.current = next;
    if (frame.current !== undefined) cancelAnimationFrame(frame.current);
    frame.current = undefined;
  });
  useEffect(() => {
    if (frame.current !== undefined || held.current.size === 0) return;
    // A passive effect for an input can run before paint. The first callback still runs before
    // a paint, so leave the row in place there and release it in the next frame.
    frame.current = requestAnimationFrame(() => {
      frame.current = requestAnimationFrame(() => {
        frame.current = undefined;
        const places = [...held.current.keys()];
        held.current = NO_LATE;
        setReached(places);
      });
    });
  });
  useEffect(
    () => () => {
      if (frame.current !== undefined) cancelAnimationFrame(frame.current);
      frame.current = undefined;
    },
    []
  );
  return { drawn, lateRow };
}

function samePresses(left: ReadonlyMap<string, Press>, right: ReadonlyMap<string, Press>): boolean {
  if (left.size !== right.size) return false;
  for (const [place, press] of left) if (right.get(place) !== press) return false;
  return true;
}
