import type { ReactNode } from "react";

import type { ApprovalGateLine, ArtifactApproval, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import { gateStepLabel } from "../issue/gated-steps";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { DocumentLine, type DocumentLineFacts } from "./ApprovalDocumentLine";
import {
  type RequestDocument,
  RequestDocumentList,
  requestAwaitsDecision,
} from "./ApprovalRequestReview";
import { askIssueKey } from "./ask-name";
import { gateLineState, gateLineWords } from "./RowMarks";

type DrawnLine = Pick<ApprovalGateLine, "artifact_id" | "step"> & {
  readonly approval: ArtifactApproval | null | "reading";
};

const AWAITING: ArtifactApproval = {
  carries_version: null,
  latest_version: 0,
  state: "awaiting",
};

function onlyDocumentLine(
  afterDocument: string | undefined,
  documents: readonly RequestDocument[] | undefined,
  gate: readonly ApprovalGateLine[] | undefined
): DrawnLine | undefined {
  const only = documents?.length === 1 ? documents[0] : undefined;
  if (afterDocument === undefined || only === undefined) return undefined;
  if (only.state === "failed") return undefined;
  if (gate?.some((line) => line.artifact_id === afterDocument)) return undefined;
  return {
    approval: only.artifact === undefined ? "reading" : (only.artifact.approval ?? null),
    artifact_id: afterDocument,
  };
}

export function waitingRequestLead(
  ask: Pick<InboxRow, "approval" | "state">,
  documents: readonly RequestDocument[]
): string | undefined {
  return ask.state === "open" && documents.length > 1 && requestAwaitsDecision(documents)
    ? ask.approval?.artifact_id
    : undefined;
}

export function ApprovalLines({
  afterDocument,
  documentLine,
  documents,
  gate,
  waitingLead,
}: {
  afterDocument?: string | undefined;
  documentLine?: DocumentLineFacts | undefined;
  documents?: readonly RequestDocument[] | undefined;
  gate: readonly ApprovalGateLine[] | undefined;
  waitingLead?: string | undefined;
}): ReactNode {
  const after =
    documentLine !== undefined ? (
      <DocumentLine {...documentLine} />
    ) : documents === undefined || documents.length === 0 ? null : (
      <RequestDocumentList documents={documents} />
    );
  const own = onlyDocumentLine(afterDocument, documents, gate);
  const lines: readonly DrawnLine[] = own === undefined ? (gate ?? []) : [...(gate ?? []), own];
  if (lines.length === 0) {
    return looseRow(after, "flex w-full min-w-0");
  }
  const at =
    afterDocument === undefined
      ? -1
      : lines.findIndex((line) => line.artifact_id === afterDocument);
  const listSaysStates = documentLine === undefined && (documents?.length ?? 0) > 1;
  return (
    <>
      <ul
        aria-label="Approvals"
        className="flex w-full min-w-0 flex-col gap-1"
        data-inbox-approval-lines=""
      >
        {lines.map((line, index) => {
          const step = gateStepLabel(line.step);
          const inTheList = step === undefined && index === at && listSaysStates;
          const approval =
            step === undefined &&
            line.artifact_id === waitingLead &&
            line.approval !== "reading" &&
            line.approval?.state === "approved"
              ? AWAITING
              : line.approval;
          return (
            <li
              className="flex min-w-0 flex-wrap items-center gap-2"
              data-inbox-approval-line={line.step ?? ""}
              key={line.step ?? (line === own ? "document" : "primary")}
            >
              {step === undefined ? null : (
                <span className={`text-xs font-medium ${textMutedOnCanvas}`}>{step}</span>
              )}
              {inTheList ? null : approval === "reading" ? (
                <span
                  aria-hidden="true"
                  className={`${approvalPillClassName(AWAITING.state)} invisible`}
                >
                  {gateLineWords(AWAITING)}
                </span>
              ) : (
                <span
                  className={approvalPillClassName(approval?.state ?? "draft")}
                  data-inbox-approval-state={gateLineState(approval?.state ?? "draft")}
                >
                  {gateLineWords(approval)}
                </span>
              )}
              {index === at ? after : null}
            </li>
          );
        })}
      </ul>
      {at >= 0 ? null : looseRow(after, "mt-1 flex w-full min-w-0")}
    </>
  );
}

function looseRow(after: ReactNode, className: string): ReactNode {
  return after == null ? null : <div className={className}>{after}</div>;
}

export function askPagePath(ask: InboxRow): string | undefined {
  if (ask.document !== undefined) {
    const { project, slug } = ask.document;
    return buildProjectPath({ item: { id: ask.id, kind: "ask" }, kind: "document", project, slug });
  }
  const key = askIssueKey(ask);
  return key === null ? undefined : buildIssuePath({ id: ask.id, key, kind: "ask" });
}
