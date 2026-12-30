import type { ReactNode } from "react";

import { badgeSelectBadge } from "../../features/issue/badge-select";
import type { PriorityView } from "../../features/issue/issue-priority";
import { ReferenceLink } from "../../features/refs/ReferenceLink";
import { buildDispatchReference } from "../../features/refs/routes";
import { priorityBadge } from "../../theme/classes";
import { pageInkText, pageQuietText, textMutedOnSurface } from "../../theme/shell-classes";
import { usePageWords } from "../tooltips";

export function PrioritySource({
  className = "",
  from,
}: {
  className?: string;
  from: string | null;
}): ReactNode {
  const page = usePageWords();
  if (from === null) return null;
  const reference = buildDispatchReference({ key: from, kind: "issue" });
  return (
    <span
      className={`${className} ${page === null ? textMutedOnSurface : pageQuietText}`}
      {...page?.pageChrome}
    >
      {" · "}
      {page?.CONTROL_LABELS.priority_from ?? "from"}{" "}
      {page === null ? (
        <ReferenceLink reference={reference} />
      ) : (
        <span {...page.authorText}>
          <ReferenceLink
            className={`dispatch-inline-link underline ${pageInkText} [overflow-wrap:anywhere]`}
            reference={reference}
          />
        </span>
      )}
    </span>
  );
}

export function PriorityBadge({
  linkedSource = false,
  priority,
}: {
  linkedSource?: boolean;
  priority: PriorityView;
}): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const tone = priorityBadge[level];
  const singleBadge = linkedSource && from === null;
  const face = linkedSource
    ? badgeSelectBadge
    : "inline-flex h-5 shrink-0 items-center rounded-md px-1 text-xs font-semibold whitespace-nowrap";
  const badge = (
    <span
      className={`${face} ${tone.bg} ${tone.text}`}
      data-list-part={singleBadge ? "priority" : undefined}
      data-list-form={singleBadge ? "badge" : undefined}
    >
      P{level}
    </span>
  );
  if (singleBadge) return badge;
  return (
    <span
      className="inline-flex flex-wrap items-baseline"
      data-list-part="priority"
      data-list-form="badge"
    >
      {badge}
      {from === null ? null : linkedSource ? (
        <PrioritySource className="ml-1 text-xs" from={from} />
      ) : (
        <span className={`ml-1 text-xs ${textMutedOnSurface}`}>{` · from ${from}`}</span>
      )}
    </span>
  );
}
