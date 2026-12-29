import type { ReactNode } from "react";

import type { ApprovalGateLine, AskBlockArtifact, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { textMutedOnCanvas } from "../../theme/classes";
import { gateStepLabel } from "../issue/gated-steps";
import { buildIssuePath, buildProjectPath } from "../refs/page-routes";
import { type RequestDocument, RequestDocumentList } from "./ApprovalRequestReview";
import { askIssueKey } from "./ask-name";
import { gateLineState, gateLineWords } from "./RowMarks";

export function ApprovalLines({
  afterDocument,
  documents,
  gate,
}: {
  afterDocument?: string | undefined;
  documents?: readonly RequestDocument[] | undefined;
  gate: readonly ApprovalGateLine[] | undefined;
}): ReactNode {
  const after =
    documents === undefined || documents.length === 0 ? null : (
      <RequestDocumentList documents={documents} />
    );
  if (gate === undefined || gate.length === 0) {
    return looseRow(after, "flex w-full min-w-0");
  }
  const at =
    afterDocument === undefined ? -1 : gate.findIndex((line) => line.artifact_id === afterDocument);
  return (
    <>
      <ul
        aria-label="Approvals"
        className="flex w-full min-w-0 flex-col gap-1"
        data-inbox-approval-lines=""
      >
        {gate.map((line, index) => {
          const step = gateStepLabel(line.step);
          const state = line.approval?.state ?? "draft";
          return (
            <li
              className="flex min-w-0 flex-wrap items-center gap-2"
              data-inbox-approval-line={line.step ?? ""}
              key={line.step ?? "primary"}
            >
              {step === undefined ? null : (
                <span className={`text-xs font-medium ${textMutedOnCanvas}`}>{step}</span>
              )}
              <span
                className={approvalPillClassName(state)}
                data-inbox-approval-state={gateLineState(state)}
              >
                {gateLineWords(line.approval)}
              </span>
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

type IssueDocument = Pick<AskBlockArtifact, "primary" | "slug">;

export interface QuestionDocument {
  blockId: string;
  document: IssueDocument;
  issueKey: string;
}

export function askPagePath(ask: InboxRow): string | undefined {
  if (ask.document !== undefined) {
    const { project, slug } = ask.document;
    return buildProjectPath({ item: { id: ask.id, kind: "ask" }, kind: "document", project, slug });
  }
  const key = askIssueKey(ask);
  return key === null ? undefined : buildIssuePath({ id: ask.id, key, kind: "ask" });
}
