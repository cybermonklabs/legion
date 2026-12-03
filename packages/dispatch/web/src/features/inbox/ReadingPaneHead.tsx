import { type ReactNode, useCallback, useContext, useState } from "react";
import { Link } from "react-router-dom";

import type {
  ApprovalGateLine,
  Artifact,
  AskBlockArtifact,
  InboxRow,
  MyReplyRow,
} from "../../api/types";
import { approvalPillClassName } from "../../components/Pill";
import { issueProject } from "../../lib/issue-key";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, secondaryButtonCompact } from "../../theme/shell-classes";
import { EarlierApproval } from "../ask-body/EarlierApproval";
import { ApprovalChip } from "../doc/ApprovalChip";
import { gateStepLabel } from "../issue/gated-steps";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl } from "../issue/PriorityControl";
import { blockFragment } from "../refs/block-reference";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute, itemRoute } from "../refs/routes";
import {
  ApprovalRequestReview,
  requestDocumentsApproved,
  useRequestDocuments,
} from "./ApprovalRequestReview";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { AssignToMe } from "./AssignToMe";
import { askIssueKey } from "./ask-name";
import { DismissControl } from "./DismissControl";
import { rowApprovalGate, threadReferenceRoute } from "./list-row";
import { gateLineState, gateLineWords } from "./RowMarks";
import { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";
import { useControlName } from "./useControlName";

/** One line per step, unless the gate is absent. A review chip replaces its document's pill. */
function ApprovalLines({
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

export interface ReadingPaneHeadProps {
  /** The document the column shows, once it is read; undefined for a question in no document and
   *  while the read is out. The approval chip and Request changes are this document's; Approve is
   *  the request's own (`ApprovalRequestReview`). */
  artifact: Artifact | undefined;
  ask: InboxRow;
  /** The reader's own answer or review landed. */
  onAnswered: (askId: string) => void;
  /** The reader's own Assign to me from this head started (`live`), or has stopped being in
   *  flight or refused: the Inbox counts the row leaving its filter while the write is out, and
   *  on the render after it ends, as the reader's own move, not as a row that left on its own. */
  onAssignWrite: (askId: string, live: boolean) => void;
  /** Moves the column to the next block marked as changed; undefined when nothing is marked. */
  onNextChange: (() => void) | undefined;
  /** Moves the column to the decision block; undefined when the question is not one. */
  onSkipToAnswer: (() => void) | undefined;
  /** Registers the question while this head's Snooze write is in flight or failed, exactly as
   *  a row's own control registers its own: the Inbox keeps a live row listed, so the control
   *  holding `Snoozing…`, a refusal and its Retry is not unmounted by the fold the optimistic
   *  snooze causes - the column follows that row, so the fold would take this head with it. */
  onSnoozeLive: (askId: string, live: boolean) => void;
  /** The heading of the section the column is opened at, once the block has drawn. */
  sectionBlockId: string | undefined;
  viewer: string | undefined;
}

/**
 * The reading column's head: what the selected question is and the controls that act on it.
 *
 * An issue question carries the issue key and title, "Open page", the issue's priority, "Assign
 * to me" while nobody holds the issue, Snooze and Copy ref. A question in a project document
 * carries the project key and the document name, "Open page", Snooze and Copy ref — a project
 * document has no assignee and no priority, so neither control applies to it. "Open page" opens
 * the page `openPagePath` names. Issue rows show their gate lines. An approval request also lists
 * its documents with their versions and states and offers Approve for the whole request
 * (`ApprovalRequestReview`). The lead document's chip and Request changes take the place of its
 * gate pill when the line names that document.
 *
 * With the column on, `h`, `o` and `y` look inside the column rather than inside the selected
 * row (`hand()` returns the column in `Inbox.tsx`), and the short row beside it draws no Snooze
 * and no copy-ref control at all. So this head draws the same three controls the card row draws
 * — `[data-inbox-snooze]`, `[data-inbox-owner]` and the copy-ref control — and the keys find
 * them here.
 */
export function ReadingPaneHead({
  artifact,
  ask,
  onAnswered,
  onAssignWrite,
  onNextChange,
  onSkipToAnswer,
  onSnoozeLive,
  sectionBlockId,
  viewer,
}: ReadingPaneHeadProps): ReactNode {
  // The Inbox row keeps "Assign to me" mounted while its write is in flight or failed, so
  // `Assigning…` and a refusal are shown by the instance that wrote rather than lost to the
  // optimistic update that takes the issue out of `isUnassigned`. The head does the same.
  const [assignLive, setAssignLive] = useState(false);
  const onAssignLive = useCallback(
    (askId: string, live: boolean) => {
      onAssignWrite(askId, live);
      setAssignLive(live);
    },
    [onAssignWrite]
  );
  const { name, reads } = useControlName(ask, undefined);
  // On a phone the two controls that move the reader in the item close More, which lies over it.
  const slots = useContext(ReadingViewSlotsContext);
  const page = openPagePath(ask, sectionBlockId);
  const reference = itemRoute("ask", ask, ask.document);
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  const requestDocuments = useRequestDocuments(approval, artifact !== undefined);
  const allApproved = requestDocumentsApproved(requestDocuments);
  const lead = approval === undefined ? undefined : artifact;
  const gate = rowApprovalGate({ ask, kind: "ask" });
  const leadChip =
    lead === undefined ? undefined : (
      <ApprovalChip
        approve={false}
        artifact={lead}
        onReviewed={() => onAnswered(ask.id)}
        variant="header"
      />
    );
  // A draft has no chip. Keep its gate pill, and show the chip on its own if no line names it.
  const reviewDocument =
    lead?.approval !== undefined &&
    lead.approval.state !== "draft" &&
    gate?.some((line) => line.artifact_id === lead.id)
      ? lead.id
      : undefined;

  return (
    <PaneHead>
      <InboxOwnerLink ask={ask} rowOwner />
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
      (isUnassigned({ ask, kind: "ask" }) || assignLive) ? (
        <AssignToMe askId={ask.id} issueKey={ask.issue_key} onLive={onAssignLive} viewer={viewer} />
      ) : null}
      {reads}
      <SnoozeControl
        askId={ask.id}
        label={name}
        onLive={onSnoozeLive}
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
        />
      )}
      {reviewDocument === undefined ? leadChip : null}
      <ApprovalLines gate={gate} review={leadChip} reviewDocument={reviewDocument} />
      {lead !== undefined && approval !== undefined && allApproved ? (
        <EarlierApproval approval={approval} />
      ) : null}
    </PaneHead>
  );
}

/**
 * The reading column's head for a Reply or an Agent row: who the thread belongs to, **Open
 * page** - the thread's own page, which the server names in the row's `ref`: the document with
 * the thread open, the issue's conversation, or `/agents/<id>/live` for an Agent row - **Copy
 * ref**, and the **Dismiss** that takes the row out of the Inbox, which in the Dismissed view
 * reads **Move to Inbox** (`DismissControl`).
 *
 * The Reply thread of a decision block in an issue document is the one exception, once the
 * column shows that document: its `ref` is the ask's page, which sends the reader to the
 * document at the block and drops the section, so **Open page** is that document at the
 * section the column is opened at (`questionDocument`), as a question's own head opens it.
 *
 * **Open page** is what `o` follows here (`data-inbox-owner`), whichever page it is, as the
 * card's **Open** is below this column's width: the key opens the thread, never the issue it
 * happens to sit on, and it opens an Agent row's live view, which has no owner link to fall back
 * to. The owner beside it is a link a reader can still follow by hand.
 *
 * An Agent row has no **Copy ref**: Dispatch's reference grammar has no form for an issue-less
 * message (`dispatch://KEY/message/<id>` needs an issue key, and `dispatch://agent/` covers only
 * artifacts), which is why `y` does nothing on such a row either. Priority, **Assign to me** and
 * **Snooze** are a question's controls and show for no thread row at all.
 */
export function ThreadPaneHead({
  questionDocument,
  sectionBlockId,
  thread,
}: {
  /** The issue document of a decision block's Reply thread, given only while the column shows
   *  that document: **Open page** opens it rather than the row's `ref`. */
  questionDocument?: QuestionDocument | undefined;
  /** The heading of the section the column is opened at, where the column shows a document:
   *  the page opens there rather than at the document's top. */
  sectionBlockId?: string | undefined;
  thread: MyReplyRow;
}): ReactNode {
  const reference = threadReferenceRoute(thread);
  const page =
    questionDocument === undefined
      ? atBlock(thread.ref, sectionBlockId)
      : atBlock(
          issueDocumentPath(questionDocument.issueKey, questionDocument.document),
          sectionBlockId ?? questionDocument.blockId
        );
  return (
    <PaneHead>
      <ThreadOwnerLine
        className={`min-w-0 truncate text-sm font-semibold ${textMutedOnCanvas}`}
        thread={thread}
      />
      <Link className={`text-sm ${linkText} ${linkHoverText}`} data-inbox-owner="" to={page}>
        Open page
      </Link>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      <DismissControl shown thread={thread} />
      <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
    </PaneHead>
  );
}
