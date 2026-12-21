/**
 * The kind icon and the approval mark of an Inbox row. Priority and urgency are the shared forms
 * in `components/list/priority.tsx` and `components/list/urgency.tsx`. The marks do not shrink;
 * row titles are cut and their owner groups wrap when they no longer fit.
 */

import type { ReactNode } from "react";

import type { ApprovalGateLine, ArtifactApproval, InboxThreadType } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { badgeMed } from "../../theme/classes";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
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

/** What the row is, at the left edge of its first line. The glyph is decoration; the name is
 *  the image's own label, so a reader who cannot see it is told the kind just the same. */
export function RowKindIcon({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[type]}
      className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">{TYPE_GLYPHS[type]}</span>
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
  wordsOnly = false,
}: {
  gate: readonly ApprovalGateLine[] | undefined;
  wordsOnly?: boolean;
}): ReactNode {
  if (gate === undefined) return null;
  const line = gate.find((line) => line.approval?.state !== "approved") ?? gate.at(-1);
  if (line === undefined) return null;
  const state = line.approval?.state ?? "draft";
  const step = gate.length > 1 ? gateStepLabel(line.step) : undefined;
  const words = gateLineWords(line.approval, false);
  return (
    <span
      className={`${wordsOnly ? "text-xs font-medium" : approvalPillClassName(state, "compact")} shrink-0 whitespace-nowrap`}
      data-inbox-approval={gateLineState(state)}
    >
      {step === undefined ? words : `${step} · ${words}`}
    </span>
  );
}
