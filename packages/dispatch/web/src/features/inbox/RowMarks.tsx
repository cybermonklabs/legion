import { Sign, type SignProps } from "@legion/design/forms";
import type { ReactNode } from "react";

import type { ApprovalGateLine, ArtifactApproval, InboxThreadType } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { badgeMed } from "../../theme/classes";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { inboxFilterType } from "../refs/routes";
import { TYPE_LABELS } from "./grouping";

export function threadSign(type: InboxThreadType): SignProps["sign"] {
  return type === "check-in" ? "comment" : type;
}

export function RowKindIcon({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[inboxFilterType(type)]}
      className={`grid size-5 shrink-0 place-items-center rounded-md text-xs ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true" className="grid">
        <Sign sign={threadSign(type)} />
      </span>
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
