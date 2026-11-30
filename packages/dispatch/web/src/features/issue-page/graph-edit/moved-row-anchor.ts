import { useQueryClient } from "@tanstack/react-query";
import { type RefObject, useLayoutEffect, useRef } from "react";

import { rowSelectorOf } from "../tree-focus";
import { abortOnReaderAct } from "../useNodeEditing";
import type { LateRow } from "./late-children";
import { nodeBusy, readsForPlace } from "./node-writes";
import { changesOf } from "./pending-changes";

/** The hold that the rows' names follow: the newest hold until it ends. */
let namesHold: Pick<RowHold, "queueFollow" | "stop"> | undefined;

/** Tells the hold that a row drew other words for its references (`RowText`'s `onRedrawn`): a
 *  reference took the name that came to it. The rows take their names through a store, so the
 *  outline does not render for them. */
export function rowNamesRedrawn(): void {
  namesHold?.queueFollow();
}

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
 * anchoring - is the page's own, and the row is held where it stands after it. A row drawn after
 * a page control is found by its row key instead.
 *
 * The hold follows the outline's commits until it settles: in the first commit after the move's
 * answer and the pages read for its place, once the node has no change pending and its chain
 * reads no page for it (`node-writes.ts`' `nodeBusy`), after that commit's own scroll, since the
 * last page read is drawn in the commit after its chain has ended; for a row drawn after a page
 * control, after the commit that draws the children before it, even if the write is still
 * pending. A later commit of the outline is the page's own: the hold takes the row's top where it
 * stands after it and scrolls nothing.
 *
 * The names of the drawn rows are part of their drawing: a reference takes its name seconds after
 * its row is drawn, and the row grows above the moved row. So, from the press until the reader's
 * first act (`READER_ACTS`: a key, a press, a turn of the wheel, a touch), with which they scroll
 * too, each commit in which rows take their names (`rowNamesRedrawn`) scrolls the window by as
 * much as it moved the row's top, once for the commit, in a microtask after it and before the
 * browser paints. A later press of such a move holds its own row in place of the one held.
 * `issue` is the key of the issue Graph's outline draws; undefined, in Conversation and every
 * filter, it holds nothing. `tree` is the outline's element.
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
  useLayoutEffect(() => {
    if (issue === undefined) return;
    return () => held.current?.stop.abort();
  }, [issue]);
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
    const loading =
      pressed?.node ?? (hold?.settled || hold?.stop.signal.aborted ? undefined : hold?.node);
    if (newLate && (loading === undefined || loading !== late.readId)) {
      held.current = { ...holdRow(tree, rowSelectorOf(late.key), true), lateKey: late.key };
      return;
    }
    if (pressed !== undefined) {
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
    if (hold.stop.signal.aborted) {
      held.current = undefined;
      return;
    }
    if (hold.settled) {
      hold.update("remember");
      return;
    }
    hold.update("follow");
    hold.settled =
      hold.node === undefined
        ? hold.lateKey !== late?.key
        : late?.readId !== hold.node &&
          !pending.some((change) => change.node === hold.node) &&
          !nodeBusy(client, issue, hold.node);
  });
}

/** A hold of a move's row while its pages load, or of a row while the children before it wait.
 *  Once `settled`, it follows the rows' names alone; the reader's first act ends it whole. */
interface RowHold {
  readonly node?: string;
  readonly lateKey?: string;
  settled?: boolean;
  /** Reads the row's top: `follow` scrolls the window by its change, `remember` takes it. */
  readonly update: (mode: "follow" | "remember") => void;
  /** One `follow` after the commit that calls it, however many rows call it in that commit. */
  readonly queueFollow: () => void;
  readonly stop: AbortController;
}

/**
 * Keeps a row's top on screen, and makes it the hold the rows' names follow, which ends the one
 * before it. A scroll between commits sets the top to keep from then on.
 */
function holdRow(
  tree: RefObject<HTMLElement | null>,
  selector: string,
  afterLayout = false
): Omit<RowHold, "node" | "lateKey"> {
  namesHold?.stop.abort();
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
  let queued = false;
  const update: RowHold["update"] = (mode) => {
    queued = false;
    if (!ready) return;
    const now = topOf();
    if (now === undefined) return;
    if (mode === "follow" && top !== undefined && now !== top) {
      const before = window.scrollY;
      window.scrollBy({ behavior: "instant", top: now - top });
      // Use the actual scroll in case the window reached the end of its range.
      top = now - (window.scrollY - before);
    } else {
      top = now;
    }
  };
  window.addEventListener("scroll", () => update("remember"), {
    passive: true,
    signal: stop.signal,
  });
  const queueFollow = () => {
    if (queued) return;
    queued = true;
    // Wait for all the rows to draw before measuring the moved row.
    queueMicrotask(() => {
      if (queued && !stop.signal.aborted) update("follow");
    });
  };
  const hold = { queueFollow, stop, update };
  namesHold = hold;
  stop.signal.addEventListener(
    "abort",
    () => {
      namesHold = undefined;
    },
    { once: true }
  );
  return hold;
}
