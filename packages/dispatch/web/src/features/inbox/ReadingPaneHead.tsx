import { createContext, type ReactNode } from "react";

import type { ApprovalGateLine, AskBlockArtifact, InboxRow } from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { issueProject } from "../../lib/issue-key";
import { textMutedOnCanvas } from "../../theme/classes";
import { gateStepLabel } from "../issue/gated-steps";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute } from "../refs/routes";
import { askIssueKey } from "./ask-name";
import { gateLineState, gateLineWords } from "./RowMarks";

export function ApprovalLines({
  gate,
  review,
  reviewDocument,
}: {
  gate: readonly ApprovalGateLine[] | undefined;
  review?: ReactNode;
  reviewDocument?: string | undefined;
}): ReactNode {
  if (gate === undefined || gate.length === 0) return null;
  return (
    <ul
      aria-label="Approvals"
      className="flex w-full min-w-0 flex-col gap-1"
      data-inbox-approval-lines=""
    >
      {gate.map((line) => {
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
            {reviewDocument === line.artifact_id ? (
              review
            ) : (
              <span
                className={approvalPillClassName(state)}
                data-inbox-approval-state={gateLineState(state)}
              >
                {gateLineWords(line.approval)}
              </span>
            )}
          </li>
        );
      })}
    </ul>
  );
}

type IssueDocument = Pick<AskBlockArtifact, "primary" | "slug">;

export interface QuestionDocument {
  blockId: string;
  document: IssueDocument;
  issueKey: string;
}

function issueDocumentPath(issueKey: string, document: IssueDocument): string {
  return buildReferencePath(
    documentRoute({
      issue_key: issueKey,
      kind: "doc",
      primary: document.primary,
      project: issueProject(issueKey),
      session_id: null,
      slug: document.slug,
    })
  );
}

function atBlock(path: string, blockId: string | null | undefined): string {
  return blockId === undefined || blockId === null ? path : `${path}${blockFragment(blockId)}`;
}

function issueDocumentOf(ask: InboxRow): IssueDocument | undefined {
  if (ask.kind === "approval" && ask.approval !== undefined) {
    return ask.approval_artifact;
  }
  if (ask.block_id !== undefined && ask.block_id !== null) {
    return ask.block_artifact;
  }
  if (ask.anchor !== null) {
    return ask.anchor_artifact;
  }
  return undefined;
}

export function openPagePath(ask: InboxRow, sectionBlockId: string | undefined): string | undefined {
  const issueKey = askIssueKey(ask);
  const blockId = sectionBlockId ?? ask.block_id ?? ask.anchor?.block_id;
  if (issueKey !== null) {
    const document = issueDocumentOf(ask);
    return document === undefined
      ? buildIssuePath({ key: issueKey, kind: "issue" })
      : atBlock(issueDocumentPath(issueKey, document), blockId);
  }
  if (ask.document === undefined) {
    return undefined;
  }
  const route = documentRoute({
    issue_key: null,
    kind: "doc",
    primary: false,
    project: ask.document.project,
    session_id: null,
    slug: ask.document.slug,
  });
  return atBlock(buildReferencePath(route), blockId);
}

export interface HeadReviews {
  readonly failed: (askId: string) => void;
  readonly sent: (askId: string) => void;
}

export const HeadReviewsContext = createContext<HeadReviews | undefined>(undefined);
