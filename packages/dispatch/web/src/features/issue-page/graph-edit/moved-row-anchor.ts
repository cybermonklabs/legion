import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { abortOnReaderAct } from "../useNodeEditing";
import { nodeBusy, readsForPlace } from "./node-writes";
import { changesOf } from "./pending-changes";

/**
 * Keeps the row of a move drawn past the loaded pages at its place in the viewport (this issue's
 * R1). Such a move - one whose place the page reads the next pages for from its press
 * (`node-writes.ts`' `readsForPlace`) - is drawn after the last row the outline draws, and the
 * rows of those pages are drawn before it, which would push it down the page while the window
 * stays where it is. From the commit that draws the press, the row's top on the screen is held:
 * each commit of the outline after it that moves that top scrolls the window by as much, in its
 * layout effect, before the browser paints. The row is found by its node's read id wherever the
 * move draws it, and on the row that holds the focus where the node has more than one. A scroll
 * between two commits - the outline bringing the row on screen, the browser's own scroll
 * anchoring - is the page's own, and the row is held where it stands after it.
 *
 * The hold ends at the reader's first act (`READER_ACTS`: a key, a press, a turn of the wheel, a
 * touch), with which they scroll too, and in the first commit after the move's answer and the
 * pages read for its place: once the node has no change pending and its chain reads no page for
 * it (`node-writes.ts`' `nodeBusy`), after that commit's own scroll, since the last page read is
 * drawn in the commit after its chain has ended. A later press of such a move holds its own row in
 * place of the one held. `issue` is the key of the issue Graph's outline draws; undefined, in
 * Conversation and every filter, it holds nothing. `tree` is the outline's element.
 */
export function useMovedRowAnchor(
  issue: string | undefined,
  tree: RefObject<HTMLElement | null>
): void {
  const client = useQueryClient();
  const held = useRef<RowHold | undefined>(undefined);
  // The newest pending change a commit has read, so each press is held once.
  const seen = useRef(0);
  useEffect(() => () => held.current?.stop.abort(), []);
  useLayoutEffect(() => {
    if (issue === undefined) return;
    const { pending } = changesOf(client, issue);
    const pressed = pending
      .filter((change) => change.id > seen.current && readsForPlace(client, issue, change.id))
      .at(-1);
    seen.current = Math.max(seen.current, ...pending.map((change) => change.id));
    if (pressed !== undefined) {
      held.current?.stop.abort();
      held.current = holdRow(tree, pressed.node);
    }
    const hold = held.current;
    if (hold === undefined) return;
    // A hold started in this effect measured its row just now, with nothing drawn since.
    if (pressed === undefined && !hold.stop.signal.aborted) hold.follow();
    if (
      hold.stop.signal.aborted ||
      (!pending.some((change) => change.node === hold.node) && !nodeBusy(client, issue, hold.node))
    ) {
      hold.stop.abort();
      held.current = undefined;
    }
  });
}

/** The hold of one row's top on the screen (`holdRow`): its node's read id, what each commit runs
 *  to keep the row there, and what ends it, which the reader's first act aborts. */
interface RowHold {
  readonly node: string;
  readonly follow: () => void;
  readonly stop: AbortController;
}

/**
 * Holds the top of the row of the node of read id `node` in `tree` where it stands on the screen
 * now: each `follow` scrolls the window by as much as that top moved since it was last held, and a
 * scroll of the window between two of them holds the row where it stands after it.
 */
function holdRow(tree: RefObject<HTMLElement | null>, node: string): RowHold {
  const topOf = (): number | undefined => {
    const rows = [
      ...(tree.current?.querySelectorAll<HTMLElement>(
        `[data-node-row][data-node-read-id="${CSS.escape(node)}"]`
      ) ?? []),
    ];
    const row = rows.find((each) => each.contains(document.activeElement)) ?? rows[0];
    return row?.getBoundingClientRect().top;
  };
  let top = topOf();
  const stop = abortOnReaderAct();
  window.addEventListener(
    "scroll",
    () => {
      top = topOf() ?? top;
    },
    { passive: true, signal: stop.signal }
  );
  const follow = () => {
    const now = topOf();
    if (now === undefined) return;
    if (top !== undefined && now !== top) {
      window.scrollBy({ behavior: "instant", top: now - top });
      top = topOf() ?? now;
      return;
    }
    top = now;
  };
  return { follow, node, stop };
}
