import { type ReactNode, useCallback, useContext, useState } from "react";
import { Link } from "react-router-dom";

import type { Artifact, AskBlockArtifact, InboxRow, MyReplyRow } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { textMutedOnCanvas } from "../../theme/classes";
import { linkHoverText, linkText, secondaryButtonCompact } from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { issuePriority } from "../issue/issue-priority";
import { PriorityControl } from "../issue/PriorityControl";
import { blockFragment } from "../refs/block-reference";
import { CopyRefButton } from "../refs/CopyRefButton";
import { buildIssuePath } from "../refs/page-routes";
import { buildReferencePath, documentRoute, itemRoute } from "../refs/routes";
import { awaitsReview, RequestAwaits, useRequestDocuments } from "./ApprovalRequestReview";
import { InboxOwnerLink, ThreadOwnerLine } from "./AskOwnerLink";
import { AssignToMe } from "./AssignToMe";
import { askIssueKey } from "./ask-name";
import { DismissControl } from "./DismissControl";
import { threadReferenceRoute } from "./list-row";
import { ThreadKindLabel } from "./RowMarks";
import { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";
import { SnoozeControl } from "./SnoozeControl";
import { isUnassigned } from "./sections";
import { isSnoozed } from "./snooze";
import { useControlName } from "./useControlName";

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

export interface ReadingPaneHeadProps {
  /** The card under the head draws the question's own head and its controls - its priority,
   *  Assign to me and Snooze - and a phone's strip draws its title: this head then holds Open
   *  page and the copy handles alone, and repeats neither (dispatch://INFRA-6758; the owner's
   *  finding of 2026-11-30 01:39Z, item 4). */
  actionsInCard?: boolean;
  /** The document the column shows, once it is read; undefined for a question in no document
   *  and while the read is out. It is what the phone's strip mark is drawn from
   *  (`RequestAwaits`, `ApprovalChip`). */
  artifact: Artifact | undefined;
  ask: InboxRow;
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
 * the page `openPagePath` names. An approval request's state, its Approve and its request for
 * changes stand in the card under the document, never here (the design's Part 2, 9.4): this
 * head draws the request's strip mark alone, which a phone shows over the card.
 *
 * With the column on, `h`, `o` and `y` look inside the column rather than inside the selected
 * row (`hand()` returns the column in `Inbox.tsx`), and the short row beside it draws no Snooze
 * and no copy-ref control at all. So this head draws the same three controls the card row draws
 * — `[data-inbox-snooze]`, `[data-inbox-owner]` and the copy-ref control — and the keys find
 * them here.
 */
export function ReadingPaneHead({
  actionsInCard = false,
  artifact,
  ask,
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
  // Each document the request covers, read once the column has read the first of them: the head
  // draws them with their states, and Approve while any of them waits on the reader. Where none
  // does, the head says which approval this request follows instead.
  const requestDocuments = useRequestDocuments(approval, artifact !== undefined);
  const approveDrawn = awaitsReview(requestDocuments);

  return (
    <PaneHead
      // A phone's strip: while a document of the request waits on the reader, which one
      // (`RequestAwaits`), never the first document's chip alone, which read "Approved v1" for a
      // request whose Verification document waits, and never the whole chip, which the strip's
      // one line cut (INFRA-5200): the chip itself stands under the question, in the card
      // (`ReadingPane.tsx`'s `ApprovalState`), where it wraps.
      mark={
        artifact === undefined || approval === undefined ? undefined : approveDrawn ? (
          <RequestAwaits documents={requestDocuments} />
        ) : (
          <ApprovalChip artifact={artifact} size="compact" />
        )
      }
    >
      {actionsInCard ? null : <InboxOwnerLink ask={ask} rowOwner />}
      {page === undefined ? null : (
        <Link
          className={`text-sm ${linkText} ${linkHoverText}`}
          // `o` follows the owner link the head draws, or Open page where it draws none.
          data-inbox-owner={actionsInCard ? "" : undefined}
          to={page}
        >
          Open page
        </Link>
      )}
      {actionsInCard || ask.issue_key === null ? null : (
        <PriorityControl issueKey={ask.issue_key} priority={issuePriority(ask)} />
      )}
      {!actionsInCard &&
      ask.issue_key !== null &&
      viewer !== undefined &&
      (isUnassigned({ ask, kind: "ask" }) || assignLive) ? (
        <AssignToMe askId={ask.id} issueKey={ask.issue_key} onLive={onAssignLive} viewer={viewer} />
      ) : null}
      {reads}
      {actionsInCard ? null : (
        <SnoozeControl
          askId={ask.id}
          label={name}
          onLive={onSnoozeLive}
          snoozedUntil={isSnoozed(ask) ? ask.snoozed_until : null}
        />
      )}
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
      {/* The request's state, its Approve and its request for changes stand in the card, under
          the document and beside the newest reply, never here (dispatch://INFRA-6758; the
          design's Part 2, 9.4 and 9.6 row 4; INFRA-6758's architect,
          dispatch://INFRA-6758/comment/788d895d-8660-4435-8d28-570471f8f84e). This head keeps
          the request's strip mark alone, which a phone draws over the card. */}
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
  // The card's kind, which the head draws first and the phone's strip carries over the card,
  // where the card's kind stands below the split width (Verification v25): the head itself is
  // in the reading view's More there, so the strip is where the reader sees it (c-fixes row
  // 19; the design's Part 2, 10.3 row 1).
  const kind = <ThreadKindLabel type={thread.kind === "agent" ? "agent" : "reply"} />;
  const page =
    questionDocument === undefined
      ? atBlock(thread.ref, sectionBlockId)
      : atBlock(
          issueDocumentPath(questionDocument.issueKey, questionDocument.document),
          sectionBlockId ?? questionDocument.blockId
        );
  return (
    <PaneHead mark={kind}>
      {kind}
      <ThreadOwnerLine
        className={`min-w-0 truncate text-sm font-semibold ${textMutedOnCanvas}`}
        thread={thread}
      />
      <Link className={`text-sm ${linkText} ${linkHoverText}`} data-inbox-owner="" to={page}>
        Open page
      </Link>
      {reference === undefined ? null : <CopyRefButton route={reference} />}
      <DismissControl shown thread={thread} />
    </PaneHead>
  );
}
