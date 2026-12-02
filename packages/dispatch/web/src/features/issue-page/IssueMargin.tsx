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
 * The margin's own cards on the issue page: the threads anchored in an open document and its
 * composer, in the wrapper the page draws them in.
 *
 * Whether the margin keeps a column of its own is read here as the slot reads it
 * (`margin-slot.tsx`), so the wrapper answers one change of it in one commit. No panel of the
 * page's properties is moved into this host any more: they stand in the sidebar's groups, which
 * always show (the design's 11.2 and 11.7).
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
