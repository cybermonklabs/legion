import type { ReactNode } from "react";
import { useLocation } from "react-router-dom";

import { primarySpec } from "../../../api/issue-cache";
import type { IssueDetails } from "../../../api/types";
import { pageHeaderControl } from "../../../theme/classes";
import { resolveGraphAddress } from "../graph-view/graph-model";
import { issueAddress } from "../issue-address";
import type { CanonicalOutline } from "../outline/outline-client";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, STATE_LINES } from "../page-words";
import type { SlotProps } from "../slot-props";
import { FailedReadLine } from "./failed-read-line";

/** Every view resolves a legacy block fragment against this answer, never another kind read. */
export function useCanonicalTarget(
  issue: IssueDetails,
  route: SlotProps["route"],
  outline: CanonicalOutline
): string | undefined {
  const { hash, search } = useLocation();
  const address = issueAddress(route, search, hash, primarySpec(issue)?.slug);
  const target = address.target;
  if (route.kind === "graph" && route.node !== undefined) return route.node;
  if (target?.kind !== "block" && target?.kind !== "item") return undefined;
  return outline.source === undefined ? undefined : resolveGraphAddress(outline.source, target);
}

/** A failed refresh keeps held rows and exposes the same read's Retry. Paging is a press,
 * including the separate older-comment window and a server-provided 413 continuation. */
export function CanonicalOutlineControls({
  outline,
  failureMessage,
  pageNext = true,
}: {
  readonly outline: CanonicalOutline;
  readonly failureMessage?: string;
  readonly pageNext?: boolean;
}): ReactNode {
  const { failure, fetching, requestPage, source } = outline;
  const remaining = source?.pages.at(-1)?.remaining;
  const focused = outline.state?.focusedNodeId;
  const missing =
    failure === undefined &&
    source !== undefined &&
    source.nextCursor === null &&
    source.nextCommentsBefore === null &&
    focused !== undefined &&
    !source.nodes.has(focused);
  return (
    <>
      {missing ? <p {...pageChrome}>{STATE_LINES.canonical_target_missing}</p> : null}
      {failure === undefined ? null : (
        <FailedReadLine
          failure={failure.failure}
          message={failureMessage ?? failure.message}
          onRetry={failure.retry}
          retrying={failure.retrying}
        />
      )}
      {!pageNext || source?.nextCursor == null ? null : (
        <button
          className={pageHeaderControl}
          disabled={fetching}
          onClick={() => requestPage("press")}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.show_more}
          {remaining == null ? null : (
            <>
              {" · "}
              <span {...authorText}>{remaining}</span> {CONTROL_LABELS.show_more_left}
            </>
          )}
        </button>
      )}
      {source?.nextCursor != null || source?.nextCommentsBefore == null ? null : (
        <button
          className={pageHeaderControl}
          disabled={fetching}
          onClick={() => requestPage("older-comments")}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.canonical_load_older}
        </button>
      )}
      {failure?.continuation === undefined ? null : (
        <button
          className={pageHeaderControl}
          disabled={fetching}
          onClick={() => requestPage("continuation")}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.show_more}
        </button>
      )}
    </>
  );
}
