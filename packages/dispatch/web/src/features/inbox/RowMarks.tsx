/**
 * The shared Inbox row marks: kind, priority, urgency and approval. The marks do not shrink;
 * row titles are cut and their owner groups wrap when they no longer fit.
 */

import { Tooltip } from "@legion/design";
import { badgeHigh, badgeLow, badgeMed, priorityBadge } from "@legion/design/theme/classes";
import { badgeBlocking } from "@legion/design/theme/shell-classes";
import type { ReactNode } from "react";
import type {
  ApprovalGateLine,
  ArtifactApproval,
  AskUrgency,
  InboxThreadType,
} from "../../api/types";
import { approvalPillClassName } from "../../components/approval-pill";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { inheritedPriorityWords, type PriorityView } from "../issue/issue-priority";
import { URGENCY_LABELS } from "./ask-urgency";
import { TYPE_LABELS } from "./grouping";

/** The glyph a row's kind icon draws for each type (`RowKindIcon`), one character, which names
 *  the type to the eye; the icon's label names it in words. The message's envelope carries the
 *  text-presentation selector, so no platform draws it as a colour emoji. */
const TYPE_GLYPHS: Record<InboxThreadType, string> = {
  agent: "✦",
  approval: "✓",
  comment: "❝",
  decision: "◆",
  message: "✉\uFE0E",
  question: "?",
};

/** The badge tone of each urgency, on the canvas rather than on a decision block's tint, where
 *  `askBlockPill` lifts the same hues one step. */
const URGENCY_BADGES: Record<AskUrgency, { bg: string; text: string }> = {
  blocking: badgeBlocking,
  high: badgeHigh,
  low: badgeLow,
  med: badgeMed,
};

/** What the row is, at the left edge of its first line. The glyph is decoration; the name is
 *  the image's own label, so a reader who cannot see it is told the kind just the same. */
export function RowKindIcon({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[type]}
      className={`grid size-5 shrink-0 place-items-center rounded-control type-meta ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">{TYPE_GLYPHS[type]}</span>
    </span>
  );
}

/** The owning issue's priority, as the coloured tag the board and the issue header use; a row
 *  whose issue has none, and every row with no issue at all, wears nothing. The tag draws the
 *  level the issue works at. A row has no room for the link the board and the issue page draw
 *  beside an inherited one, so the tag says where it comes from in its name and its tooltip
 *  instead: "P0, from ACME-1" (`inheritedPriorityWords`). */
export function RowPriorityTag({ priority }: { priority: PriorityView }): ReactNode {
  const { from, level } = priority;
  if (level === null) return null;
  const tone = priorityBadge[level];
  const words = from === null ? undefined : inheritedPriorityWords(level, from);
  return (
    <Tooltip content={words}>
      <span
        className={`inline-flex shrink-0 items-center rounded-control px-2 py-1 type-meta font-semibold whitespace-nowrap ${tone.bg} ${tone.text}`}
        data-inbox-priority={`P${level}`}
        {...(words === undefined ? {} : { "aria-label": words, role: "img" })}
      >
        P{level}
      </span>
    </Tooltip>
  );
}

/** The ask's urgency, in its own colour and in its own word. A thread has no urgency, so its
 *  row wears no mark at all. */
export function RowUrgencyMark({ urgency }: { urgency: AskUrgency | null }): ReactNode {
  if (urgency === null) return null;
  const tone = URGENCY_BADGES[urgency];
  return (
    <span
      className={`inline-flex shrink-0 items-center rounded-full px-2 py-1 type-meta font-medium whitespace-nowrap ${tone.bg} ${tone.text}`}
      data-inbox-urgency={urgency}
    >
      {URGENCY_LABELS[urgency]}
    </span>
  );
}

/** A missing document and a draft both mean nobody has requested approval. */
export function gateLineWords(approval: ArtifactApproval | null, showScope = true): string {
  return approval === null || approval.state === "draft"
    ? APPROVAL_NOT_REQUESTED_LABEL
    : approvalLabel(approval, undefined, showScope);
}

export function gateLineState(state: ArtifactApproval["state"]): string {
  return state === "draft" ? "not_requested" : state;
}

/** The first step that is not currently approved, or the last when all are approved. */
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
