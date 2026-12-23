/**
 * The Inbox's reading column for a Reply or an Agent row: one body per shape the thread comes
 * in, each marked `data-inbox-pane-body`.
 *
 * A thread that needs no document is drawn whole under its subject line (`ThreadBodyPane`); a
 * thread whose document the column can open is drawn in that document, at the block it belongs
 * to (`ThreadDocumentBody`) - a comment thread anchored to text of a document, an issue's or a
 * project's, below its block, a decision block's ask in the block itself. A document that cannot
 * be opened, and an anchor that cannot be placed, fall back to the thread alone with the text it
 * is anchored to.
 */

import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { type ReactNode, useCallback, useMemo } from "react";

import type { Ask, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { InboxOpenPaintScope } from "../../lib/inbox-open-paint";
import { inlineWarningText } from "../../theme/classes";
import { textPrimaryOnCanvas } from "../../theme/shell-classes";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import { PostPreview } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { postDeletion } from "../refs/post-marks";
import { EMPTY_CUT } from "../refs/task-comments";
import { textSourceKind, textSourceOf } from "../refs/text-references";
import { isDecisionAsk } from "./ask-decision";
import type { InboxOpenTiming } from "./inbox-open-timing";
import { useInboxAskRead } from "./inbox-row-reads";
import { threadDocument } from "./list-row";
import { DocumentPane, type DocumentPaneProps, PaneFrame, type PaneThread } from "./PaneDocument";
import { type QuestionDocument, ThreadPaneHead } from "./ReadingPaneHead";
import { ThreadBody } from "./ThreadBody";

/** The subject line a thread body opens with: what the thread is about, in one line, drawn by
 *  the one renderer so it reads as the thread's root does - or the deleted line for a root its
 *  author deleted, whose subject the delete cleared - with the root's ` · edited` once its
 *  author edited it, on the line beside the clamped subject. */
function ThreadSubject({ thread }: { thread: MyReplyRow }): ReactNode {
  const deleted = postDeletion(thread);
  return (
    <h2
      className={`flex min-w-0 items-baseline gap-1 text-sm font-semibold ${textPrimaryOnCanvas}`}
      data-inbox-thread-subject=""
    >
      <PostPreview
        // api/replies.go reads the root's first line (refs.FirstLine), not its whole text.
        taskComments={EMPTY_CUT}
        className="min-w-0"
        deleted={deleted}
        lines={1}
        markdown={thread.subject}
        source={textSourceOf(textSourceKind(thread.kind), thread.thread_id, thread.issue?.key)}
        surface="my-reply-subject"
        tree={thread.subject_tree}
        wholeText={!thread.subject_piece}
      />
      <EditedMark at={thread.edited_at} className="shrink-0" deleted={deleted} />
    </h2>
  );
}

/** Which of the column's four thread bodies this is, as the pane marks it. */
type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

/** What a thread body is drawn from, whether it is a pane of its own or the document body's
 *  fall-back. */
interface ThreadBodyProps {
  body: ThreadPaneBody;
  /** Whether this is the document body falling back to the thread alone. */
  fallback?: boolean;
  quote: boolean;
  /** Whether the text the thread is anchored to is gone from its document, which the fall-back
   *  says above the quote in the document page's words. */
  textChanged?: boolean;
  thread: MyReplyRow;
}

/** The thread's subject line above what its body draws, marked as the column's own body: the
 *  document body's early stage (`early`) and fall-back (`fallback`) are this frame around the
 *  one thread `DocumentPane` draws, and a pane of its own is this frame around its thread. */
function ThreadAlone({
  body,
  children,
  early = false,
  fallback = false,
  textChanged = false,
  thread,
}: Omit<ThreadBodyProps, "quote"> & { children: ReactNode; early?: boolean }): ReactNode {
  return (
    <div
      data-inbox-pane-body={body}
      data-inbox-pane-early={early ? "" : undefined}
      data-inbox-pane-fallback={fallback ? "" : undefined}
    >
      <ThreadSubject thread={thread} />
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      {children}
    </div>
  );
}

/** What a thread body is: the thread's subject line and the thread itself, marked as the
 *  column's own body. */
function ThreadBodyContent({ quote, ...pane }: ThreadBodyProps): ReactNode {
  return (
    <ThreadAlone {...pane}>
      <InboxOpenPaintScope threadId={pane.thread.thread_id}>
        <ThreadBody openAtFirstUnread quote={quote} thread={pane.thread} />
      </InboxOpenPaintScope>
    </ThreadAlone>
  );
}

/** What Done draws around an ask's thread in place of the thread column's own (`DonePane.tsx`):
 *  its head, what the frame is of, and what stands under the thread - the reader's record of
 *  their answers and replies on the ask. */
export interface AskThreadFrame {
  readonly after: ReactNode;
  readonly head: ReactNode;
  readonly label: string;
}

/** A thread that needs no document: a comment thread anchored to no text, an issue message
 *  conversation, an ask that is not a decision block, and a thread whose document the column
 *  could not open, which shows the quote the thread is anchored to in place of it. */
function ThreadBodyPane({
  frame,
  ...pane
}: ThreadBodyProps & { frame?: AskThreadFrame }): ReactNode {
  return (
    <PaneFrame
      head={frame?.head ?? <ThreadPaneHead thread={pane.thread} />}
      label={frame?.label ?? "Selected thread"}
    >
      <ThreadBodyContent {...pane} />
      {frame?.after}
    </PaneFrame>
  );
}

/**
 * A thread drawn in its own document: the live document, opened at the section that holds the
 * thread's block, with the quote highlighted.
 *
 * The two shapes differ in what the block carries. A comment thread anchored to text of a
 * document, an issue's or a project's, is drawn at its press, alone while the document is read
 * and built (the early stage), and then inside the document column directly below its block,
 * through the node view's own slot (`thread`); a decision block's ask needs none, because the
 * block draws the question, its answer and its thread itself (`AskBlockCard`).
 *
 * Neither stage draws the quote: it is the document's own words, which come with the document,
 * highlighted where they stand. Under its block the thread opens at no unread message of its
 * own: the column is the document's, which places it, and an early stage the reader read keeps
 * the turn they read in the column, with the comment's mark brought into view beside it until the
 * reader acts (`DocumentPane`). The early stage opens at its first unread message as a thread the
 * pane shows on its own does, the scroll made by the column's one owner of it.
 *
 * It falls back to the thread alone, with its quote, when the document cannot be opened - and,
 * for a thread the column must place itself, when the document holds no such block: an orphaned
 * anchor, or one naming a block that has gone, leaves the thread nowhere to be drawn.
 */
function ThreadDocumentBody({
  anchor,
  artifactId,
  blockId,
  body,
  decision,
  frame,
  issueKey,
  loadingName,
  questionDocument,
  thread,
}: {
  anchor: { blockId: string; markId: string | null } | undefined;
  artifactId: string;
  blockId: string;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  /** The decision block's ask and the open its press timed, for a Reply row on one; undefined
   *  for a comment thread. */
  decision: { readonly ask: Ask; readonly open: InboxOpenTiming | undefined } | undefined;
  frame?: AskThreadFrame;
  issueKey: string | null;
  /** The document the skeleton says it is opening. */
  loadingName: string;
  /** The issue document of a decision block's ask, which the head's **Open page** opens once
   *  the column shows it; undefined for every other thread. */
  questionDocument: QuestionDocument | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  // The column's document draws again only for a change of what this hands it (`DocumentPane`),
  // so what is built here is kept while the row, the anchor and Done's frame it is built from
  // are.
  const fallback = useMemo(
    () => <ThreadBodyContent body={body} fallback quote thread={thread} />,
    [body, thread]
  );
  // The open-page link lands at the section only where the row's own page is the document's:
  // an issue comment's page is the comment's, whose `#b-` would name a block of its body.
  const frameHead = frame?.head;
  const head = useCallback<DocumentPaneProps["head"]>(
    (document) =>
      frameHead ?? (
        <ThreadPaneHead
          questionDocument={document.showsDocument ? questionDocument : undefined}
          sectionBlockId={
            thread.kind === "comment" && thread.document === undefined
              ? undefined
              : document.sectionBlockId
          }
          thread={thread}
        />
      ),
    [frameHead, questionDocument, thread]
  );
  const anchorBlockId = anchor?.blockId;
  const anchorMarkId = anchor?.markId;
  const paneThread = useMemo<PaneThread | undefined>(
    () =>
      anchorBlockId === undefined || anchorMarkId === undefined
        ? undefined
        : {
            alone: (host, fallback) => (
              <ThreadAlone body={body} early={!fallback} fallback={fallback} thread={thread}>
                {host}
              </ThreadAlone>
            ),
            blockId: anchorBlockId,
            body: (placed, fallback) => (
              <ThreadBody openAtFirstUnread={!placed} quote={fallback} thread={thread} />
            ),
            markId: anchorMarkId,
          },
    [anchorBlockId, anchorMarkId, body, thread]
  );
  const decisionAsk = decision?.ask;
  const decisionOpen = decision?.open;
  const decisionOwner = decision === undefined ? undefined : threadDocument(thread);
  const paneDecision = useMemo(
    () =>
      decisionAsk === undefined
        ? undefined
        : { ask: decisionAsk, initialThread: undefined, open: decisionOpen, owner: decisionOwner },
    [decisionAsk, decisionOpen, decisionOwner]
  );
  return (
    <DocumentPane
      after={frame?.after}
      artifactId={artifactId}
      blockId={blockId}
      decision={paneDecision}
      fallback={fallback}
      head={head}
      issueKey={issueKey}
      item={thread.thread_id}
      label={frame?.label ?? "Selected thread"}
      loadingName={loadingName}
      paneBody={body}
      thread={paneThread}
    />
  );
}

/** The thread of an ask. A decision block's ask opens its document at its section, where the
 *  block hosts its own answer form and exchange, as an open question's does; every other ask
 *  shows its card, with its answer and its thread. Done draws an answered ask whose thread the
 *  reader dismissed this way too, inside its own frame (`frame`). */
export function AskThreadPane({
  frame,
  thread,
}: {
  frame?: AskThreadFrame;
  thread: MyReplyThreadRow;
}): ReactNode {
  // The card's own key, so the card below reads no second copy of the same thread.
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  const ask = read.data?.ask;
  const questionDocument = useMemo<QuestionDocument | undefined>(
    () =>
      ask === undefined || !isDecisionAsk(ask) || ask.issue_key === null
        ? undefined
        : { blockId: ask.block_id, document: ask.block_artifact, issueKey: ask.issue_key },
    [ask]
  );
  // A decision's result is its early form, whose readiness only its document's owner knows, so
  // the owner watches for it; every other ask's card watches for its own (`AskThreadBody`).
  if (ask !== undefined && isDecisionAsk(ask) && ask.id === thread.thread_id) {
    return (
      <ThreadDocumentBody
        anchor={undefined}
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        body="ask"
        decision={{ ask, open }}
        frame={frame}
        issueKey={ask.issue_key}
        loadingName={thread.document?.name ?? "the document"}
        questionDocument={questionDocument}
        thread={thread}
      />
    );
  }
  return <ThreadBodyPane body="ask" frame={frame} quote={false} thread={thread} />;
}

/** The reading column for a Reply or an Agent row: one body per shape the thread comes in. */
export function ThreadPane({ thread }: { thread: MyReplyRow }): ReactNode {
  const row = inboxThreadRow(thread);
  if (row.kind === "agent") {
    return <ThreadBodyPane body="agent" quote={false} thread={row} />;
  }
  if (row.kind === "ask") {
    return <AskThreadPane thread={row} />;
  }
  const anchor = row.anchor;
  const blockId = anchor?.block_id;
  // A comment anchored to text of a document opens in that document, whether the document is an
  // issue's (the row carries `issue`) or a project's (the row carries `document`).
  const inDocument = row.kind === "comment" && anchor !== undefined;
  if (inDocument && !anchor.orphaned && blockId !== null && blockId !== undefined) {
    return (
      <ThreadDocumentBody
        anchor={{ blockId, markId: anchor.mark_id }}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        body="document"
        decision={undefined}
        // An issue's document is read with its issue, as the issue page reads it, so a closed
        // issue's document opens closed here too.
        issueKey={row.issue?.key ?? null}
        // A project document's row names its document; the anchor names none, so an issue's
        // document is named by its issue.
        loadingName={
          row.document?.name ??
          (row.issue === undefined ? "the document" : `${row.issue.key}'s document`)
        }
        questionDocument={undefined}
        thread={row}
      />
    );
  }
  // A thread in a document whose anchor cannot be placed - orphaned, or naming no block - is the
  // document body falling back to the thread alone, with its quote. It reads no document. Only an
  // orphaned anchor also gets the document page's sentence that the text changed, as the margin
  // says "Text changed." only over one (`ThreadCard`): an anchor that names no block and is not
  // orphaned is a live selection across top-level blocks, or a legacy anchor waiting for its
  // block backfill, whose text still exists. A project document's thread anchored to no text is
  // drawn as that fall-back too, with no quote and no sentence, since no text of it changed.
  const ofDocument = inDocument || row.document !== undefined;
  return (
    <ThreadBodyPane
      body={ofDocument ? "document" : "issue"}
      fallback={ofDocument}
      quote={inDocument}
      textChanged={inDocument && anchor.orphaned}
      thread={row}
    />
  );
}
