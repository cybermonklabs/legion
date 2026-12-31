import { KindGlyph } from "@legion/design/ui";
import { type ReactNode, useContext } from "react";

import type { ArtifactApproval, InboxThreadType } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { badgeMed } from "../../theme/classes";
import { APPROVAL_NOT_REQUESTED_LABEL, approvalLabel } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { inboxFilterType } from "../refs/routes";
import { TYPE_LABELS } from "./grouping";
import { type InboxListRow, readableApprovalGate, rowApprovalGate } from "./list-row";
import { InboxRefusedReads } from "./readable-approval";

export function RowKindIcon({ type }: { type: InboxThreadType }): ReactNode {
  return (
    <span
      aria-label={TYPE_LABELS[inboxFilterType(type)]}
      className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${badgeMed.bg} ${badgeMed.text}`}
      data-inbox-kind={type}
      role="img"
    >
      <span aria-hidden="true">
        <KindGlyph kind={type} />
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

export function RowApprovalMark({ row }: { row: InboxListRow }): ReactNode {
  const refused = useContext(InboxRefusedReads);
  const gate = refused === undefined ? rowApprovalGate(row) : readableApprovalGate(row, refused);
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
