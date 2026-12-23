import type { ReactNode } from "react";

import type {
  ApprovalGateLine,
  ArtifactApproval,
  AskUrgency,
  InboxThreadType,
} from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { badgeHigh, badgeLow, badgeMed, priorityBadge } from "../../theme/classes";
import { badgeBlocking } from "../../theme/shell-classes";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { inheritedPriorityWords, type PriorityView } from "../issue/issue-priority";
import { inboxFilterType } from "../refs/routes";
import { URGENCY_LABELS } from "./ask-urgency";
import { TYPE_LABELS } from "./grouping";

const TYPE_GLYPHS: Record<InboxThreadType, string> = {
  agent: "✦",
  approval: "✓",
  comment: "❝",
  decision: "◆",
  message: "✉\uFE0E",
  question: "?",
};

const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
};

export function RowKindIcon({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[inboxFilterType(type)]}
      className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">{TYPE_GLYPHS[type]}</span>
    </span>
  );
}

export function RowPriorityTag({ priority }: { priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const tone = priorityBadge[level];
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-sm px-1.5 py-0.5 text-xs font-semibold whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-priority={`P${level}`}
      {...(words === undefined ? {} : { "aria-label": words, role: "img", title: words })}
    >
      P{level}
    </span>
  );
}

export function RowUrgencyMark({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  const tone = URGENCY_BADGES[urgency];
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-0.5 text-xs font-medium whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-urgency={urgency}
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

export function gateLineWords(approval: ArtifactApproval | null, showScope = true): string {
  return approval === null || approval.state === "draft"
    ? APPROVAL_NOT_REQUESTED_LABEL
    : approvalLabel(approval, undefined, showScope);
}

export function gateLineState(state: ArtifactApproval["state"]): string {
  return state === "draft" ? "not_requested" : state;
}

export function RowApprovalMark({
  gate,
}: {
  gate: readonly ApprovalGateLine[] | undefined;
}): ReactNode {
  if (gate === undefined) return null;
  const line = gate.find((line) => line.approval?.state !== "approved") ?? gate.at(-1);
  if (line === undefined) return null;
  const state = line.approval?.state ?? "draft";
  const step = gate.length > 1 ? gateStepLabel(line.step) : undefined;
  const words = gateLineWords(line.approval, false);
  return (
    <span
      className={`${approvalPillClassName(state, "compact")} shrink-0 whitespace-nowrap`}
      data-inbox-approval={gateLineState(state)}
    >
      {step === undefined ? words : `${step} · ${words}`}
    </span>
  );
}
