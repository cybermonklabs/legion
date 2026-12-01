import type { ReactNode } from "react";

import { useMarginDrawsSlot } from "./margin-slot";
import { NoTooltips } from "./NoTooltips";
import { authorText } from "./page-structure";

/** The id of the Parent row's line that says why Dispatch refused a parent. */
export const PARENT_ERROR_ID = "issue-parent-error";

/** What a row of Details says where a names read of the issues it lists failed, as it draws those
 *  issues by their keys alone: Blocked by's and Blocks' alike. */
export const TITLES_READ_FAILED = "Could not read the titles of these issues.";

/**
 * The margin's own side of the issue page's panel: the margin's cards, and - where the margin
 * keeps a column for that panel - the host the panel is moved into, under them.
 *
 * The panel is drawn once, by the details slot, and appended to this host rather than drawn
 * afresh in it (`slots/details.tsx`): a reader who has typed a message, opened a blocked-by edit
 * or opened one of the panel's lists still has it when Details is closed and opened again.
 * Whether the margin keeps that column is read here as the slot reads it (`margin-slot.tsx`),
 * so the host answers one change of it in one commit.
 */
export function IssueMarginCards({
  conversation,
}: {
  /** The margin's own content, which this wraps where the page fills the margin's slot. */
  conversation?: ReactNode;
}): ReactNode {
  const drawsPanel = useMarginDrawsSlot();
  return (
    // The wrapper is the page's, wherever the shell mounts it, and the page draws no tooltips
    // (`NoTooltips.tsx`): the margin's own cards reach that reading through this wrapper,
    // because they are rendered inside it (`margin-slot.tsx`). It is the same element whether
    // or not the margin keeps a column of its own, on purpose: the margin holds the open
    // composer inside it, and a wrapper that changed shape as the margin collapsed would
    // remount that composer and lose an unsent comment (`features/margin/MarginSheet.tsx`).
    <NoTooltips>
      <div
        className={drawsPanel ? "flex min-w-0 flex-col gap-3" : "contents"}
        data-testid={drawsPanel ? "issue-margin" : undefined}
      >
        {/* The threads anchored in an open document and its composer, in the margin's words and
            the authors' own, and not the page's declared vocabulary (`page-structure.ts`). */}
        <div className="contents" {...authorText}>
          {conversation}
        </div>
      </div>
    </NoTooltips>
  );
}
