import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useEffect, useLayoutEffect, useRef } from "react";

import { rowSelectorOf } from "../tree-focus";
import { abortOnReaderAct } from "../useNodeEditing";
import type { LateRow } from "./late-children";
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
 * A row drawn after a page control uses its row key instead. That hold ends after the commit
 * that draws the children before it, even if the write is still pending.
 */
export function useMovedRowAnchor(
  issue: string | undefined,
  tree: RefObject<HTMLElement | null>,
  late: LateRow | undefined
): void {
  const client = useQueryClient();
  const held = useRef<RowHold | undefined>(undefined);
  // The newest pending change a commit has read, so each press is held once.
  const seen = useRef(0);
  const seenLate = useRef<LateRow["press"] | undefined>(undefined);
  useEffect(() => () => held.current?.stop.abort(), []);
  useLayoutEffect(() => {
    if (issue === undefined) return;
    const { pending } = changesOf(client, issue);
    const pressed = pending
      .filter((change) => change.id > seen.current && readsForPlace(client, issue, change.id))
      .at(-1);
    seen.current = Math.max(seen.current, ...pending.map((change) => change.id));
    const newLate = late !== undefined && late.press !== seenLate.current;
    seenLate.current = late?.press;
    const hold = held.current;
    const loading = pressed?.node ?? (hold?.stop.signal.aborted ? undefined : hold?.node);
    if (newLate && (loading === undefined || loading !== late.readId)) {
      hold?.stop.abort();
      held.current = { ...holdRow(tree, rowSelectorOf(late.key), true), lateKey: late.key };
      return;
    }
    if (pressed !== undefined) {
      hold?.stop.abort();
      held.current = {
        ...holdRow(
          tree,
          `[data-node-read-id="${CSS.escape(pressed.node)}"][data-node-row]`,
          late?.readId === pressed.node
        ),
        node: pressed.node,
      };
      return;
    }
    if (hold === undefined) return;
    if (!hold.stop.signal.aborted) hold.follow();
    if (
      hold.stop.signal.aborted ||
      (hold.node === undefined
        ? hold.lateKey !== late?.key
        : late?.readId !== hold.node &&
          !pending.some((change) => change.node === hold.node) &&
          !nodeBusy(client, issue, hold.node))
    ) {
      hold.stop.abort();
      held.current = undefined;
    }
  });
}

/** A hold either follows a move while pages load, or a row while its preceding children wait. */
interface RowHold {
  readonly node?: string;
  readonly lateKey?: string;
  readonly follow: () => void;
  readonly stop: AbortController;
}

/**
 * Keeps a row's top on screen. Each `follow` scrolls by the change in that top. A scroll
 * between commits sets the top to preserve from then on.
 */
function holdRow(
  tree: RefObject<HTMLElement | null>,
  selector: string,
  afterLayout = false
): Omit<RowHold, "node" | "lateKey"> {
  const topOf = (): number | undefined => {
    const rows = [...(tree.current?.querySelectorAll<HTMLElement>(selector) ?? [])];
    const row = rows.find((each) => each.contains(document.activeElement)) ?? rows[0];
    return row?.getBoundingClientRect().top;
  };
  let ready = !afterLayout;
  let top = ready ? topOf() : undefined;
  const stop = abortOnReaderAct();
  if (afterLayout) {
    // Read the box in a frame, not during the commit at the press.
    const frame = requestAnimationFrame(() => {
      ready = true;
      top = topOf();
    });
    stop.signal.addEventListener("abort", () => cancelAnimationFrame(frame), { once: true });
  }
  window.addEventListener(
    "scroll",
    () => {
      if (ready) top = topOf() ?? top;
    },
    { passive: true, signal: stop.signal }
  );
  const follow = () => {
    if (!ready) return;
    const now = topOf();
    if (now === undefined) return;
    if (top !== undefined && now !== top) {
      window.scrollBy({ behavior: "instant", top: now - top });
      top = topOf() ?? now;
      return;
    }
    top = now;
  };
  return { follow, stop };
}
