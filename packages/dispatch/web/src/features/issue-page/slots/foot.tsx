import { memo, type ReactNode, useRef } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import { useFootInset } from "../../../hooks/useFootInset";
import { type BoxPlace, IssueComposer, useComposerShown } from "../IssueComposer";
import { IssueReadMark } from "../IssueReadMark";
import { issueAddress } from "../issue-address";
import { useOutlineReads } from "../outline-reads";
import type { SlotProps } from "../slot-props";

/** Where the box stands, read off the page's address: both slots read it, so the box and the
 *  read mark agree on where the conversation's outline ends. */
function useBoxPlace({ issue, route }: SlotProps): BoxPlace & { readonly threads: boolean } {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  return {
    documentOpen: address.document !== undefined,
    threads: address.preset === "threads",
    viewOn: address.preset !== "conversation",
  };
}

/**
 * The end of the new issue page's outline, which reads the issue once the reader has seen it
 * (`IssueReadMark`, R9).
 *
 * The mark stands in the flow directly after the stage, at `order: 0`, before what references
 * the issue and so before the spacer of the column's end room (`FootSlot`): 12 px under the
 * outline's last row (the tree's own `mb-3`, `IssueTree.tsx`), with no height of its own in the
 * flow, so the room above Referenced by is still the tree's 12 px and its own. It is moved down
 * by the box's height less those 12 px (`--issue-composer-height`, `FOOT_HEIGHT_PROPERTY` of
 * `identity-block.ts`) and by the room the column holds above the box (the column's
 * `--foot-clearance`, which the mark's wrapper takes by `inherit`, since `styles.css` registers
 * it as not inherited), which moves its box and not the layout. So it stands where the last
 * row's bottom edge would stand if it were the box's height and the room lower: the dwell reads
 * where it is moved to, so it reaches the screen exactly once the last row is clear of the box,
 * and 1rem clear of the floats above it while they show (`End` leaves that row 8 px above the
 * box), and on an outline shorter than the screen at once. It is drawn while the address names
 * Conversation and no document, the one place the conversation's outline ends: a view,
 * Dashboard among them, draws no outline.
 */
export function OutlineEndSlot({ issue, route }: SlotProps): ReactNode {
  const { documentOpen, viewOn } = useBoxPlace({ issue, route });
  // Threads is a view as well, so it draws no mark either: the mark would move the issue's last
  // read while the reader reads the list, which clears the marks of its rows (R7).
  return viewOn || documentOpen ? null : (
    <div className="relative top-[calc(var(--issue-composer-height,0px)_-_0.75rem_+_var(--foot-clearance,0px))] h-0 [--foot-clearance:inherit]">
      <IssueReadMark issueKey={issue.key} />
    </div>
  );
}

/**
 * The box to write in on the new issue page, held at the foot of the screen (`IssueComposer`,
 * R1). The column the root draws the stage and both slots in is at least the screen's height
 * (`IssueOutlinePage.tsx`), so the box's wrapper stands at the screen's foot however short the
 * outline is, and stays there while a long one scrolls under it.
 *
 * The wrapper is the outline's measure, at most 1,000 px in the middle of the column. At 760 px
 * and below it stands 10 px from each side of the screen: the column's own inset there is 16 px
 * (`PAGE_INSET`'s `px-4`), so the wrapper reaches 6 px past it on each side (`-mx-1.5`). It
 * draws no padding: the 8 px under the box and the fade above it are the box's own section
 * (`pageComposer.foot`), so nothing of the box shows while it is hidden. Its layer is over the
 * outline's rows and under the view row and Details. It is an element of the foot's page layer
 * (`useFootInset`), so the shell's floats - the update banner, the status corner - keep clear
 * of it while it has a box on the screen, riding above it.
 *
 * The wrapper is the column's last item, at `order: 1`, so the spacer that `styles.css` draws at
 * `order: 0` in a column holding end room lands above it. While a float lies over the outline,
 * the column takes that room for it above the box, not under it (`FOOT_LAYERS`, "Why the room
 * goes above an element sticky to the document's foot"): the box stays at the foot, the floats
 * above it stay where they are, and where the column's end reaches the foot of the screen, what
 * the column draws above the box ends 1rem above the highest of them.
 */
export function FootSlot({ issue, route }: SlotProps): ReactNode {
  const { documentOpen, threads, viewOn } = useBoxPlace({ issue, route });
  return (
    <FootContents documentOpen={documentOpen} issue={issue} threads={threads} viewOn={viewOn} />
  );
}

/** Address changes reach the tree reads and the box only when the footer mode changes. */
const FootContents = memo(function FootContents({
  documentOpen,
  issue,
  threads,
  viewOn,
}: Pick<SlotProps, "issue"> & BoxPlace & { readonly threads: boolean }): ReactNode {
  const place: BoxPlace = { documentOpen, viewOn };
  // The issue's one tree, read as the outline reads it (`useOutlineReads`, as the view row does),
  // so it costs no request: the box reads off it which entries and statements a draft it keeps
  // can go back to. Until every read the tree is built from holds its answer and its names are
  // held, the tree may lack a row that is there, so the box is handed none and draws no draft as
  // gone meanwhile.
  const { namesHeld, readsHeld, root } = useOutlineReads(issue);
  const shown = useComposerShown(place);
  // Threads draws no box, at rest or with a held target (R16): a record opened there has a box
  // of its own. A held target still draws the box under every other view (`useComposerShown`),
  // so under Threads the slot mounts no box at all.
  const wrapper = useRef<HTMLDivElement>(null);
  useFootInset(wrapper, shown && !threads, "page");
  return threads ? null : (
    <div
      className="sticky bottom-0 z-[15] order-1 mx-auto mt-auto w-full max-w-[1000px] min-w-0 max-[761px]:-mx-1.5 max-[761px]:w-auto"
      ref={wrapper}
    >
      <IssueComposer
        documentOpen={place.documentOpen}
        isClosed={issue.closed_at !== null}
        issueKey={issue.key}
        tree={readsHeld && namesHeld ? root : undefined}
        viewOn={place.viewOn}
      />
    </div>
  );
});
