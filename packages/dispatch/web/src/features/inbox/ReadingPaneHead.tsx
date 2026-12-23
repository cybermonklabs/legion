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

/** One line per step, unless the gate is absent. A review chip replaces its document's pill. */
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

/** What names an issue document in an address: its slug, and whether it is the issue's primary
 *  document, which opens as its spec. Each document field of an ask row carries both. */
type IssueDocument = Pick<AskBlockArtifact, "primary" | "slug">;

/** The issue document a Reply thread's decision block sits in: the issue, the document, and the
 *  block the question was written as. */
export interface QuestionDocument {
  blockId: string;
  document: IssueDocument;
  issueKey: string;
}

/** The page of an issue's document: its spec for the primary document, else the artifact.
 *  `documentRoute` reads `kind` only for a primary document, which is always a `doc` (the
 *  database's `artifacts_primary_is_doc`), and reads no project for an issue document, so
 *  neither filled value changes the address. */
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

/** `path` opened at the block `blockId`, or at its top where there is no block. */
function atBlock(path: string, blockId: string | null | undefined): string {
  return blockId === undefined || blockId === null ? path : `${path}${blockFragment(blockId)}`;
}

/** The issue document a question is about, picked by its kind in the order the column picks what
 *  it shows (`subjectOf` in `ReadingPane.tsx`): an approval request's document, a decision
 *  block's, the one a quote was taken from. Undefined for a question in no document, and for a
 *  row that does not name the document of its kind: another field's document is not this
 *  question's. */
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

/** The page "Open page" opens: the document the question is about (`issueDocumentOf`) at the
 *  section the column is scrolled to, or the issue page where the row names no document. A
 *  question in a project document, which has no issue page, opens that document at the section.
 *  The section is the heading the pane found; before the document has drawn, the question's own
 *  block, and for an anchored question the block its quote sits in. An approval request has
 *  neither, so it opens its document at the top. */
export function openPagePath(
  ask: InboxRow,
  sectionBlockId: string | undefined
): string | undefined {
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

/** What the Inbox around the reading column hears of a review its head's approval chip sends, by
 *  the approval request it is of: the reader's press (`ApprovalChip`'s `onReviewSent`), and its
 *  refusal or the reader's stop (`onReviewFailed`). Its landing reaches the Inbox as an answer's
 *  does, through the head's `onAnswered`. The head goes when the reader moves the selection and
 *  the review's write goes on, so the Inbox holds what it hears (`Inbox.tsx`'s `reviewedHere`). */
export interface HeadReviews {
  readonly failed: (askId: string) => void;
  readonly sent: (askId: string) => void;
}

/** The `HeadReviews` of the Inbox that draws the reading column; undefined where no Inbox draws
 *  the head, and nothing there listens. */
export const HeadReviewsContext = createContext<HeadReviews | undefined>(undefined);
