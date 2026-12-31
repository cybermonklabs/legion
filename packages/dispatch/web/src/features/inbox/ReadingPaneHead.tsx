import type { QueryKey } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext } from "react";
import { Link } from "react-router-dom";

import { useRefusedReads } from "../../api/page-error";
import type { Artifact, AskBlockArtifact, InboxRow, MyReplyRow } from "../../api/types";
import { PriorityControl } from "../../components/list/priority";
import { approvalPillClassName } from "../../components/Pill";
import { focusGoesTo } from "../../components/press-focus";
import { issueProject } from "../../lib/issue-key";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, secondaryButtonCompact } from "../../theme/shell-classes";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { ApprovalChip } from "../doc/ApprovalChip";
import type { VersionTextState } from "../doc/VersionView";
import { gateStepLabel } from "../issue/gated-steps";
import { issuePriority } from "../issue/issue-priority";
import { blockFragment } from "../refs/block-reference";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute, itemRoute } from "../refs/routes";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import {
  ApprovalRequestReview,
  requestDocumentsApproved,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { AssignToMe, useAskAssign } from "./AssignToMe";
import { askIssueKey } from "./ask-name";
import { DismissControl } from "./DismissControl";
import {
  askDocumentReadKeys,
  type InboxListRow,
  readableApprovalGate,
  rowApprovalGate,
  threadReferenceRoute,
} from "./list-row";
import { artifactQueryOptions } from "./PaneDocument";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { gateLineState, gateLineWords } from "./RowMarks";
import { useRedactedApprovalQuestion } from "./readable-approval";
import { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";
import { useControlName } from "./useControlName";
import { useWithinIssue } from "./within-issue";

function ApprovalLines({
  row,
  review,
  reviewDocument,
}: {
  row: InboxListRow;
  review?: ReactNode;
  reviewDocument?: string | undefined;
}): ReactNode {
  const refused = useRefusedReads();
  const visible = readableApprovalGate(row, refused);
  const lines = rowApprovalGate(row)?.filter(
    (line) =>
      visible?.includes(line) ||
      (reviewDocument !== undefined && reviewDocument === line.artifact_id)
  );
  if (lines === undefined || lines.length === 0) return null;
  return (
    <ul
      aria-label="Approvals"
      className="flex w-full min-w-0 flex-col gap-1"
      data-inbox-approval-lines=""
    >
      {lines.map((line) => {
        const readable = visible?.includes(line) === true;
        const step = readable ? gateStepLabel(line.step) : undefined;
        const state = line.approval?.state ?? "draft";
        return (
          <li
            className="flex min-w-0 flex-wrap items-center gap-2"
            data-inbox-approval-line={readable ? (line.step ?? "") : undefined}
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

function openPagePath(ask: InboxRow, sectionBlockId: string | undefined): string | undefined {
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

export interface ReadingPaneHeadProps {
  artifact: Artifact | undefined;
  ask: InboxRow;
  onAnswered: (askId: string) => void;
  onNextChange: (() => void) | undefined;
  onSkipToAnswer: (() => void) | undefined;
  text?: VersionTextState;
  textRead?: QueryKey;
  sectionBlockId: string | undefined;
  viewer: string | undefined;
}

export function ReadingPaneHead({
  artifact,
  ask,
  onAnswered,
  onNextChange,
  onSkipToAnswer,
  sectionBlockId,
  text = "loading",
  textRead,
  viewer,
}: ReadingPaneHeadProps): ReactNode {
  const assign = useAskAssign(ask.id);
  const redacted = useRedactedApprovalQuestion(ask);
  const { name, reads } = useControlName(ask, undefined, redacted);
  const slots = useContext(ReadingViewSlotsContext);
  const page = openPagePath(ask, sectionBlockId);
  const reference = itemRoute("ask", ask, ask.document);
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  const requestDocuments = useRequestDocuments(ask, artifact !== undefined);
  const allApproved = requestDocumentsApproved(requestDocuments);
  const reviews = useContext(HeadReviewsContext);
  const lead = approval === undefined ? undefined : artifact;
  const refused = useRefusedReads();
  const gate = rowApprovalGate({ ask, kind: "ask" });
  const leadChip =
    lead === undefined ? undefined : (
      <ApprovalChip
        alsoReads={[
          ...requestDocuments
            .filter(({ document }) => document.artifact_id !== lead.id)
            .map(({ document }) => artifactQueryOptions(document.artifact_id).queryKey),
          ...(textRead === undefined ? [] : [textRead]),
        ]}
        approve={false}
        artifact={lead}
        documentRefused={() => refused(askDocumentReadKeys(ask, lead.id))}
        heldText={text === "drawn" ? undefined : text}
        onReviewFailed={() => reviews?.failed(ask.id)}
        onReviewSent={() => reviews?.sent(ask.id)}
        onReviewed={() => onAnswered(ask.id)}
        read={artifactQueryOptions(lead.id).queryKey}
        requestedVersion={
          requestDocuments.find(({ document }) => document.artifact_id === lead.id)?.document
            .version
        }
        variant="header"
      />
    );
  const reviewDocument =
    lead?.approval !== undefined &&
    lead.approval.state !== "draft" &&
    gate?.some((line) => line.artifact_id === lead.id)
      ? lead.id
      : undefined;

  return (
    <PaneHead>
      {}
      <InboxOwnerLink ask={ask} elementTiming="inbox-content" rowOwner />
      {page === undefined ? null : (
        <Link className={`text-sm ${linkText} ${linkHoverText}`} to={page}>
          Open page
        </Link>
      )}
      {ask.issue_key === null ? null : (
        <PriorityControl issueKey={ask.issue_key} priority={issuePriority(ask)} />
      )}
      {ask.issue_key !== null &&
      viewer !== undefined &&
      (isUnassigned({ ask, kind: "ask" }) || assign.pending || assign.failed) ? (
        <AssignToMe askId={ask.id} issueKey={ask.issue_key} viewer={viewer} />
      ) : null}
      {}
      {reads}
      <SnoozeControl
        askId={ask.id}
        label={name}
        snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
      />
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      {onSkipToAnswer === undefined ? null : (
        <button
          className={secondaryButtonCompact}
          onClick={() => {
            onSkipToAnswer();
            slots?.closeMenu();
          }}
          type="button"
          {...focusGoesTo(PANE_SCROLLER_SELECTOR)}
        >
          Skip to the answer
        </button>
      )}
      {onNextChange === undefined ? null : (
        <button
          className={secondaryButtonCompact}
          onClick={() => {
            onNextChange();
            slots?.closeMenu();
          }}
          type="button"
          {...focusGoesTo(PANE_SCROLLER_SELECTOR)}
        >
          Next change
        </button>
      )}
      {lead === undefined ? null : (
        <ApprovalRequestReview
          artifact={lead}
          ask={ask}
          documents={requestDocuments}
          onAnswered={onAnswered}
          text={text}
          textRead={textRead}
        />
      )}
      {reviewDocument === undefined ? leadChip : null}
      <ApprovalLines review={leadChip} reviewDocument={reviewDocument} row={{ ask, kind: "ask" }} />
      {lead !== undefined && approval !== undefined && allApproved ? (
        <EarlierApproval approval={approval} />
      ) : null}
    </PaneHead>
  );
}

export function ThreadPaneHead({
  questionDocument,
  sectionBlockId,
  thread,
}: {
  questionDocument?: QuestionDocument | undefined;
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}): ReactNode {
  const reference = threadReferenceRoute(thread);
  const within = useWithinIssue(thread.issue?.key);
  const page =
    questionDocument === undefined
      ? atBlock(thread.ref, sectionBlockId)
      : atBlock(
          issueDocumentPath(questionDocument.issueKey, questionDocument.document),
          sectionBlockId ?? questionDocument.blockId
        );
  return (
    <PaneHead key={thread.thread_id}>
      {}
      {within ? null : (
        <ThreadOwnerLine
          className={`min-w-0 truncate text-sm font-semibold ${textMutedOnCanvas}`}
          elementTiming="inbox-content"
          thread={thread}
        />
      )}
      <WorkspaceLink
        className={`text-sm ${linkText} ${linkHoverText}`}
        data-inbox-owner=""
        to={page}
      >
        Open page
      </WorkspaceLink>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      <DismissControl shown thread={thread} />
      <ApprovalLines row={{ kind: "thread", thread }} />
    </PaneHead>
  );
}
