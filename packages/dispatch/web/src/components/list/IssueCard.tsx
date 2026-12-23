import { useSortable } from "@dnd-kit/sortable";
import { type CSSProperties, type ReactNode, useCallback } from "react";
import { Link } from "react-router-dom";

import type { IssueSummary } from "../../api/types";
import { issuePriority } from "../../features/issue/issue-priority";
import { ProgressChips } from "../../features/issue/ProgressChips";
import { UnreachableRouteMarker } from "../../features/issue/RouteReach";
import { UnreadDot } from "../../features/project/UnreadDot";
import { buildIssuePath } from "../../features/refs/page-routes";
import { referenceTriggerProps } from "../../features/refs/reference-trigger";
import { cardHoverBorder, textPrimaryOnSurface } from "../../theme/classes";
import { card, linkHoverText, linkText, listFocusRing } from "../../theme/shell-classes";
import { AttentionBadge } from "../Badge";
import { ClaimChip } from "./holder";
import { LabelsGroup } from "./labels";
import { PriorityControl } from "./priority";

/**
 * The whole card is the drag activator: press and move 8 px (mouse) or hold 150 ms (touch)
 * anywhere on it to lift it, so a plain click on the title still follows the link and a
 * vertical swipe still scrolls. Mouse and touch are separate sensors on purpose: a pointer
 * sensor would also see a finger's first pointermove and lift the card for an instant before
 * the browser's pan cancels it. The keyboard never lifts a card: the board's registry rows
 * (`j`/`k`/`h`/`l` rove focus, `Shift+J/K/H/L` move through `moveCard`) are the accessible path,
 * so the card is `tabIndex={-1}` - reached by those keys, not by Tab - and `data-board-card`
 * names it for them. dnd-kit's default drag attributes would make the card a `button`; it stays
 * an `article` so nothing interactive is nested in a control.
 *
 * Under its key and title, the card's row has these groups, in this order: Unread (the dot),
 * Priority, Claim, Progress (its task and child counts, together), Route (the mark of a route
 * nobody holds), Labels (the first ten, then "+N" for the rest, wrapping inside their own box)
 * and Asks (the open-asks count). Each is one flex item, so a card too narrow for them moves the
 * last group that does not fit to the next line whole. Which cards' labels the reader opened is
 * the board's (`OpenedLabelsContext`), so a card drawn again in another column keeps them open.
 */
export function IssueCard({
  firstScreen,
  issue,
  unread,
}: {
  /** The first card in its column marks the Board's first screen. */
  firstScreen: boolean;
  issue: IssueSummary;
  unread: boolean;
}): ReactNode {
  const {
    attributes,
    isDragging,
    listeners,
    setActivatorNodeRef,
    setNodeRef,
    transform,
    transition,
  } = useSortable({
    attributes: { role: "article", roleDescription: "card", tabIndex: -1 },
    id: issue.key,
  });
  const setCardRef = useCallback(
    (node: HTMLElement | null) => {
      setNodeRef(node);
      setActivatorNodeRef(node);
    },
    [setActivatorNodeRef, setNodeRef]
  );
  const style: CSSProperties = {
    transform:
      transform === null ? undefined : `translate3d(${transform.x}px, ${transform.y}px, 0)`,
    transition,
  };

  // `relative` is load-bearing: a marker's `sr-only` words (`UnreachableRouteMarker`) are
  // absolutely positioned, and without a positioned ancestor inside the lane's scroll box their
  // containing block is the page, so a card far along the lanes widened the page past the
  // viewport instead of being clipped by its lane.
  return (
    <article
      aria-label={`${issue.key} ${issue.title}`}
      className={`relative cursor-grab rounded-xl border p-3 ${card} ${cardHoverBorder} ${listFocusRing} ${
        isDragging ? "opacity-50" : ""
      }`}
      data-board-card={issue.key}
      data-list-part="issue-card"
      ref={setCardRef}
      style={style}
      {...attributes}
      {...listeners}
    >
      {/* Below 1280 px, where a pointer of the device is coarse, the 44 px touch rule in
          `styles.css` makes the link `inline-flex` with centred items. The key and title are
          stacked and start-aligned explicitly and bounded to the card, so even an unbroken
          title wraps inside the card rather than past it. */}
      <Link
        className={`flex max-w-full flex-col text-sm ${linkText} ${linkHoverText}`}
        data-issue-link
        to={buildIssuePath({ key: issue.key, kind: "issue" })}
        {...referenceTriggerProps({ key: issue.key, kind: "issue" })}
      >
        <span
          className="max-w-full self-start font-semibold [overflow-wrap:anywhere]"
          {...{ elementtiming: firstScreen ? "board-card" : undefined }}
        >
          {issue.key}
        </span>
        <span
          className={`mt-1 max-w-full self-start [overflow-wrap:anywhere] ${textPrimaryOnSurface}`}
        >
          {issue.title}
        </span>
      </Link>
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {unread ? <UnreadDot /> : null}
        <PriorityControl
          disabled={issue.status === "done"}
          issueKey={issue.key}
          priority={issuePriority(issue)}
        />
        <ClaimChip claim={issue.claim} />
        <span className="flex flex-wrap items-center gap-2 empty:hidden">
          <ProgressChips progress={issue.progress} />
        </span>
        <UnreachableRouteMarker issue={issue} />
        <LabelsGroup
          className="flex min-w-0 max-w-full flex-wrap items-center gap-2"
          issue={issue}
        />
        {issue.open_asks === 0 ? null : (
          <span title={`${issue.open_asks} open asks`}>
            <AttentionBadge count={issue.open_asks} />
          </span>
        )}
      </div>
    </article>
  );
}
