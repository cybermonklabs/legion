import { useSortable } from "@dnd-kit/sortable";
import { type CSSProperties, type ReactNode, useCallback } from "react";
import { Link } from "react-router-dom";

import type { IssueSummary } from "../../api/types";
import { PlannedChanges } from "../../features/going/page/Planned";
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

export function IssueCard({
  firstScreen,
  issue,
  unread,
}: {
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

  return (
    <article
      aria-label={`${issue.key} ${issue.title}`}
      // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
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
      {}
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
      <PlannedChanges item={issue.key} />
      <div className="mt-3 flex flex-wrap items-center gap-2">
        {unread ? <UnreadDot /> : null}
        <PriorityControl
          disabled={issue.status === "done"}
          issueKey={issue.key}
          priority={issuePriority(issue)}
        />
        <ClaimChip claim={issue.claim} liveness={issue.claim_liveness ?? undefined} />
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
