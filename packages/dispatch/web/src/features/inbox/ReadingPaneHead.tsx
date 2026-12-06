import { useQuery } from "@tanstack/react-query";
import { createContext, type ReactNode, useContext } from "react";

import { issueQuery } from "../../api/queries";
import type { Artifact, AskBlockArtifact, InboxRow, MyReplyRow } from "../../api/types";
import { issueProject } from "../../lib/issue-key";
import { dsCardHead } from "../../theme/classes";
import { pageInkText } from "../../theme/shell-classes";
import { ApprovalChip } from "../doc/ApprovalChip";
import { StatusIcon } from "../issue/StatusIcon";
import { blockFragment } from "../refs/block-reference";
import { buildIssuePath } from "../refs/page-routes";
import { buildDispatchReference, buildReferencePath, documentRoute } from "../refs/routes";
import { awaitsReview, RequestAwaits, useRequestDocuments } from "./ApprovalRequestReview";
import { AskMoreMenu } from "./AskFrameHead";
import { ThreadOwnerLine } from "./AskOwnerLink";
import { askIssueKey } from "./ask-name";
import { DismissControl } from "./DismissControl";
import { threadReferenceRoute } from "./list-row";
import { ThreadKindLabel } from "./RowMarks";
import { PaneHead, ReadingViewSlotsContext } from "./reading-view-slots";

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

export interface ReadingPaneHeadProps {
  /** The document the column shows, once it is read; undefined for a question in no document
   *  and while the read is out. It is what the phone's strip mark is drawn from
   *  (`RequestAwaits`, `ApprovalChip`). */
  artifact: Artifact | undefined;
  ask: InboxRow;
}

/**
 * The reading column's head: nothing above the card, and on a phone the one mark its strip
 * carries.
 *
 * Everything this head drew is the card's frame head's now: the issue with its status mark and
 * its priority, Assign to me, Snooze, and the "⋯" menu with Open page and Copy reference (the
 * design's Part 2, 9.4, "The reading pane's own head line | The frame carries all of it"; step
 * 9's review, fix 5). The way back to a decision block and the step to the next change stand in
 * the document's own head inside the card (9.6 row 3), and an approval's state, its Approve and
 * its request for changes under that document (9.6 row 4).
 *
 * With the column on, `h`, `o` and `y` look inside the column rather than inside the selected
 * row (`hand()` returns the column in `Inbox.tsx`): they find Snooze, Open page and the copy
 * control in the card's head, which draws its "⋯" menu closed as `hidden` rather than unmounted
 * so each is there to be found (`AskFrameHead`).
 *
 * What is left is the phone's strip mark, which the view draws over the card: while a document
 * of an approval request waits on the reader, which one (`RequestAwaits`), never the first
 * document's chip alone, which read "Approved v1" for a request whose Verification document
 * waits, and never the whole chip, which the strip's one line cut (INFRA-5200). The chip itself
 * stands under the question, in the card (`ApprovalRequestReview.tsx`'s `ApprovalState`), where
 * it wraps.
 */
export function ReadingPaneHead({ artifact, ask }: ReadingPaneHeadProps): ReactNode {
  const approval = ask.kind === "approval" ? ask.approval : undefined;
  // Each document the request covers, read once the column has read the first of them: the
  // strip says which of them waits on the reader, and the chip the request's own state where
  // none does.
  const requestDocuments = useRequestDocuments(approval, artifact !== undefined);
  return (
    <PaneHead
      mark={
        artifact === undefined || approval === undefined ? undefined : awaitsReview(
            requestDocuments
          ) ? (
          <RequestAwaits documents={requestDocuments} />
        ) : (
          <ApprovalChip artifact={artifact} size="compact" />
        )
      }
    />
  );
}

/** The page a thread row's **Open page** opens: the thread's own, which the server names in the
 *  row's `ref`, at the section the column is opened at. The Reply thread of a decision block in
 *  an issue document is the one exception, once the column shows that document: its `ref` is the
 *  ask's page, which sends the reader to the document at the block and drops the section, so it
 *  opens that document at the section instead (`questionDocument`). */
export function threadPagePath({
  questionDocument,
  sectionBlockId,
  thread,
}: {
  questionDocument?: QuestionDocument | undefined;
  sectionBlockId?: string | undefined;
  thread: Pick<MyReplyRow, "ref">;
}): string {
  return questionDocument === undefined
    ? atBlock(thread.ref, sectionBlockId)
    : atBlock(
        issueDocumentPath(questionDocument.issueKey, questionDocument.document),
        sectionBlockId ?? questionDocument.blockId
      );
}

/**
 * A Reply or an Agent row's card frame head (the design's Part 2, 10.3 row 1): the kind, the
 * issue line with its status mark - or the project document, or an Agent row's session name -
 * then **Dismiss**, which in the Dismissed view reads **Move to Inbox** (`DismissControl`), and
 * the "⋯" menu with **Copy reference** and **Open page**.
 *
 * It is the card's own head, drawn with the card's head classes inside the column's scroller,
 * and no line stands over the card any more: "Open page ⧉ Dismiss" on a loose line was the
 * pane's own head, which 9.4 takes away ("The frame carries all of it"; step 9's review,
 * fix 5).
 *
 * **Open page** is the thread's own page, which the server names in the row's `ref`: the
 * document with the thread open, the issue's conversation, or `/agents/<id>/live` for an Agent
 * row. The Reply thread of a decision block in an issue document is the one exception, once the
 * column shows that document: its `ref` is the ask's page, which sends the reader to the
 * document at the block and drops the section, so **Open page** is that document at the section
 * the column is opened at (`questionDocument`). It is what `o` follows (`data-inbox-owner`),
 * whichever page it is: the key opens the thread, never the issue it happens to sit on, and it
 * opens an Agent row's live view. The menu is drawn closed as `hidden`, so `o` and `y` find
 * both without opening it (`AskMoreMenu`).
 *
 * An Agent row has no **Copy reference**: Dispatch's reference grammar has no form for an
 * issue-less message (`dispatch://KEY/message/<id>` needs an issue key, and `dispatch://agent/`
 * covers only artifacts), which is why `y` does nothing on such a row either. Priority,
 * **Assign to me** and **Snooze** are a question's controls and show for no thread row at all.
 */
export function ThreadFrameHead({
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
  const page = threadPagePath({ questionDocument, sectionBlockId, thread });
  // The issue's status as its one compact icon before the key, as a question's head draws it
  // (R2). A thread row carries the issue's key and title alone, so the status comes from the
  // issue's own read, which the column's other bodies already hold (`ThreadBody`).
  const issueKey = thread.kind === "agent" ? undefined : thread.issue?.key;
  const status = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined }).data
    ?.status;
  // Whether the head stands inside a phone's reading view, whose strip names the open item
  // (`reading-view-slots.tsx`: the context is that view's alone).
  const inStrip = useContext(ReadingViewSlotsContext) !== null;
  return (
    <div
      className={`flex flex-wrap items-center gap-x-2 gap-y-1 rounded-t-lg px-4 py-2 max-md:gap-y-2 max-md:px-3 ${dsCardHead}`}
      data-ask-card-head=""
      data-ask-copy={reference === undefined ? undefined : buildDispatchReference(reference)}
    >
      <ThreadKindLabel type={thread.kind === "agent" ? "agent" : "reply"} />
      {/* Inside a phone's reading view the strip over the card already names the issue, so the
          head draws it no second time: "◔ INFRA-1196 Dispatch'…" stood in the strip and
          "↩ Reply ◔ INFRA-1196 Dispatch's is…" in the head under it
          (`inbox-reply-thread-390x844.png`; c-fixes row 16, "the issue stands in the strip or
          on the head's one line"). Everywhere else the head names it, as a question's frame
          head does. */}
      {inStrip ? null : (
        <span className="flex min-w-0 flex-1 basis-40 items-center gap-2">
          {status === undefined ? null : <StatusIcon status={status} />}
          {/* The head's own ink, as the issue unit of a question's frame head draws it: the
              head's ground is the card's (`dsCardHead`), not the page's canvas. */}
          <ThreadOwnerLine
            className={`min-w-0 truncate text-sm font-semibold ${pageInkText}`}
            thread={thread}
          />
        </span>
      )}
      <span className="ml-auto flex items-center gap-2 max-md:gap-3">
        <DismissControl shown thread={thread} />
        <AskMoreMenu
          assign={null}
          label=""
          namesQuestion={false}
          openPage={page}
          reference={reference}
          sessionAuthor={undefined}
        />
      </span>
    </div>
  );
}
