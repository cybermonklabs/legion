/**
 * The Inbox's reading column for a Reply or an Agent row: one body per shape the thread comes
 * in, each marked `data-inbox-pane-body`.
 *
 * A thread that needs no document is drawn whole in its card, under the frame's head
 * (`ThreadBodyPane`); a thread whose document the column can open is drawn in that document, at
 * the block it belongs to (`ThreadDocumentBody`) - a comment thread anchored to text of a
 * document, an issue's or a project's, below its block, a decision block's ask in the block
 * itself. A document that cannot be opened, and an anchor that cannot be placed, fall back to the
 * thread alone in that same card, with the text it is anchored to, in the column the document
 * stood in.
 */

import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import type { ReactNode } from "react";

import type { AskRead, MyReplyRow, MyReplyThreadRow } from "../../api/types";
import { inlineWarningText } from "../../theme/classes";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import type { ProofDocumentProps } from "../doc/ProofDocument";
import { ASK_CARD_FRAME, AskCard } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { DismissControl } from "./DismissControl";
import { useInboxAskRead, useInboxOpenResult } from "./inbox-open-timing";
import { rowApprovalGate } from "./list-row";
import { type DocumentAtBlock, DocumentPane, PaneFrame } from "./PaneDocument";
import {
  ApprovalLines,
  type QuestionDocument,
  ThreadFrameHead,
  threadPagePath,
} from "./ReadingPaneHead";
import { ThreadBody } from "./ThreadBody";

/** Which of the column's four thread bodies this is, as the pane marks it. */
type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

/** What a thread body is drawn from, whether it is a pane of its own or the document body's
 *  fall-back. */
interface ThreadBodyProps {
  body: ThreadPaneBody;
  /** Whether the body draws the ask's own card, which carries the frame head: an ask's thread
   *  whose read has landed (`ThreadBody.tsx`'s `AskThreadBody`). Until it has, and where it
   *  failed, there is no card, and the column draws its own head as every other body does. */
  carded?: boolean;
  /** Whether this is the document body falling back to the thread alone. */
  fallback?: boolean;
  quote: boolean;
  /** Whether the text the thread is anchored to is gone from its document, which the fall-back
   *  says above the quote in the document page's words. */
  textChanged?: boolean;
  thread: MyReplyRow;
}

/** What a thread body is: the thread itself, marked as the column's own body. The document
 *  body draws this in its place where it falls back.
 *
 *  No line stands over the thread: the bold subject line that used to open it drew the root's
 *  own words, which the thread draws again as its first message, so a reader read the same
 *  words twice (c-fixes row 19; PreviewSmoke's
 *  dispatch://INFRA-1196/artifact/smoke-inbox-thread-card-no-kind-1440-png). What the thread
 *  is about is the frame's head: its kind and the issue or session it belongs to (the design's
 *  Part 2, 10.3 row 1). */
function ThreadBodyContent({
  body,
  fallback = false,
  quote,
  textChanged = false,
  thread,
}: ThreadBodyProps): ReactNode {
  return (
    <div data-inbox-pane-body={body} data-inbox-pane-fallback={fallback ? "" : undefined}>
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
      <ThreadBody elementTiming="inbox-content" openAtFirstUnread quote={quote} thread={thread} />
    </div>
  );
}

/** The thread's own card: its frame head - the kind, the issue line, **Dismiss** and the "⋯"
 *  menu with **Open page** - over the thread, in the card's frame (the design's Part 2, 10.3
 *  rows 1 and 2). */
function ThreadPaneCard({
  children,
  thread,
}: {
  children: ReactNode;
  thread: MyReplyRow;
}): ReactNode {
  return (
    <article className={ASK_CARD_FRAME}>
      <ThreadFrameHead thread={thread} />
      <div className="px-4 pt-3 pb-4 max-md:px-3">{children}</div>
    </article>
  );
}

/** A thread that needs no document: a comment thread on an issue anchored to no text, an issue
 *  message conversation, an ask that is not a decision block, an Agent row's thread, and a
 *  project document's thread anchored to no text.
 *
 *  The thread stands in its card (`ThreadPaneCard`), and nothing stands above that card: the
 *  loose "Open page ⧉ Dismiss" line the column drew was the pane's own head, which 9.4 takes
 *  away (step 9's review, fix 5). An ask's thread is the ask's own card, which carries its frame
 *  already, so this draws no second frame around it. */
function ThreadBodyPane(pane: ThreadBodyProps): ReactNode {
  const body = <ThreadBodyContent {...pane} />;
  // An ask's thread is the ask's own card, which carries the frame and its head already, with
  // Dismiss in it (`ThreadBody.tsx`'s `AskThreadBody`): this draws no second head over it.
  // Until that read lands, and where it failed, the body is a skeleton or a line of its own
  // with no card to carry a head, so the column draws the thread's card around it: Open page
  // and Dismiss stand there at every other body (the design's Part 2, 10.3 row 1).
  return (
    <PaneFrame head={null} label="Selected thread">
      {pane.carded === true ? body : <ThreadPaneCard thread={pane.thread}>{body}</ThreadPaneCard>}
    </PaneFrame>
  );
}

/**
 * A thread drawn in its own document: the live document, opened at the section that holds the
 * thread's block, with the quote highlighted.
 *
 * The two shapes differ in what the block carries. A comment thread anchored to text of a
 * document, an issue's or a project's, is drawn inside the document column directly below its
 * block, through the node view's own slot (`anchoredThread`); a decision block's ask needs none,
 * because the block draws the question, its answer and its thread itself (`AskBlockCard`).
 *
 * It falls back to the thread alone, with its quote, when the document cannot be opened - and,
 * for a thread the column must place itself, when the document holds no such block: one naming
 * a block that has gone leaves the thread nowhere to be drawn. An anchor that names no block at
 * all - orphaned, or a selection across blocks - reads no document and is that fall-back from
 * the start (`blockId` undefined). A comment thread's fall-back is the thread's own card, frame
 * head and all (`ThreadPaneCard`), drawn in the column the document stood in, so the reader keeps
 * Dismiss and Open page over the thread. Both shapes are this one body, so a row that comes to
 * say its anchor is orphaned while the reader reads the fall-back keeps the column, the card and
 * the thread where they stand: React swaps nothing, and the thread does not open a second time.
 */
function ThreadDocumentBody({
  anchoredThread,
  around,
  artifactId,
  blockId,
  body,
  hostedBlockId,
  issueKey,
  loadingName,
  questionDocument,
  textChanged = false,
  thread,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  /** What the column draws around the document: the ask's card for a decision block's ask,
   *  which holds its question and answers it (`PaneDocument`'s `around`). */
  around?: (document: ReactNode, at: DocumentAtBlock) => ReactNode;
  artifactId: string;
  /** The block the column opens the document at; undefined where the anchor names none the
   *  column can place the thread at, and the body is then its fall-back from the start. */
  blockId: string | undefined;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  /** The block whose card this column draws around the document, so the block draws none of
   *  its own. */
  hostedBlockId?: string;
  issueKey: string | null;
  /** The document the skeleton says it is opening. */
  loadingName: string;
  /** The issue document of a decision block's ask, which the head's **Open page** opens once
   *  the column shows it; undefined for every other thread. */
  questionDocument: QuestionDocument | undefined;
  /** Whether the text the thread is anchored to is gone from its document, which the fall-back
   *  says above the quote. */
  textChanged?: boolean;
  thread: MyReplyThreadRow;
}): ReactNode {
  const alone = (
    <ThreadBodyContent body={body} fallback quote textChanged={textChanged} thread={thread} />
  );
  return (
    <DocumentPane
      anchoredThread={anchoredThread}
      // The thread's frame head stands inside the column, over what it holds, and nothing
      // stands above the card (the design's Part 2, 10.3 row 1; step 9's review, fix 5). The
      // open-page link lands at the section only where the row's own page is the document's:
      // an issue comment's page is the comment's, whose `#b-` would name a block of its body.
      around={(document, at) =>
        around === undefined ? (
          <>
            <ThreadFrameHead
              questionDocument={at.showsDocument ? questionDocument : undefined}
              sectionBlockId={
                thread.kind === "comment" && thread.document === undefined
                  ? undefined
                  : at.sectionBlockId
              }
              thread={thread}
            />
            {document}
          </>
        ) : (
          around(document, at)
        )
      }
      artifactId={artifactId}
      blockId={blockId}
      // A decision block's ask has landed its read (`AskThreadPane`), so its body is the ask's
      // own card and carries its head; a comment thread's is drawn in the thread's card.
      fallback={body === "ask" ? alone : <ThreadPaneCard thread={thread}>{alone}</ThreadPaneCard>}
      head={null}
      hostedBlockId={hostedBlockId}
      issueKey={issueKey}
      item={thread.thread_id}
      label="Selected thread"
      loadingName={loadingName}
      paneBody={body}
    />
  );
}

/** The issue document a decision block's ask was written in, which the column opens and which
 *  **Open page** opens at the section the column is scrolled to (`threadPagePath`). None for an
 *  ask on a project document, whose row names its own page. */
function questionDocumentOf(ask: AskRead["ask"]): QuestionDocument | undefined {
  return ask.issue_key === null || ask.block_id === null || ask.block_artifact === undefined
    ? undefined
    : { blockId: ask.block_id, document: ask.block_artifact, issueKey: ask.issue_key };
}

/** The thread of an ask. A decision block's ask opens its document at its section, inside the
 *  ask's own card, which draws the question and answers it, so the block in that document
 *  draws neither a second time (`hostedBlockId`; dispatch://INFRA-6758, the design's Part 2,
 *  9.6 row 3); every other ask shows its thread with its quote. */
function AskThreadPane({ thread }: { thread: MyReplyThreadRow }): ReactNode {
  // The card's own key, so the card below reads no second copy of the same thread.
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  const ask = read.data?.ask;
  const decision = ask !== undefined && isDecisionAsk(ask);
  useInboxOpenResult(
    open,
    read.isSuccess && decision && ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id,
    "ask"
  );
  if (decision) {
    return (
      <ThreadDocumentBody
        anchoredThread={undefined}
        around={(document, at) => (
          <AskCard
            ask={thread.document === undefined ? ask : { ...ask, document: thread.document }}
            approvalState={<ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />}
            documentPanel={document}
            head={{
              elementTiming: "inbox-content",
              issueLine: true,
              // The thread's own page: the document the block stands in, at the section the
              // column is opened at, as the column's head opened it before the frame's "⋯"
              // took it over (step 9's review, fix 5).
              openPage: threadPagePath({
                questionDocument: at.showsDocument ? questionDocumentOf(ask) : undefined,
                sectionBlockId: at.sectionBlockId,
                thread,
              }),
              trail: <DismissControl shown thread={thread} />,
            }}
            key={ask.id}
            variant="full"
          />
        )}
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        body="ask"
        hostedBlockId={ask.block_id}
        issueKey={ask.issue_key}
        loadingName={thread.document?.name ?? "the document"}
        questionDocument={questionDocumentOf(ask)}
        thread={thread}
      />
    );
  }
  // The card is drawn from the ask's own read: until it lands, and where it failed, the body
  // is a skeleton or a line, and the column draws the thread's frame head over it.
  return <ThreadBodyPane body="ask" carded={ask !== undefined} quote={false} thread={thread} />;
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
  // A comment anchored to text of a document opens in that document, whether the document is an
  // issue's (the row carries `issue`) or a project's (the row carries `document`).
  if (row.kind === "comment" && anchor !== undefined) {
    // The block the column places the thread at. An anchor that names none - orphaned, a live
    // selection across top-level blocks, or a legacy anchor waiting for its block backfill - is
    // the document body falling back to the thread alone, with its quote, and reads no document.
    // Only an orphaned anchor also gets the document page's sentence that the text changed, as
    // the margin's card says "Text changed." only over one (`margin/ThreadCard.tsx`): the others'
    // text still exists. Both are this one body, so a row read again that now says its anchor is
    // orphaned changes what the fall-back the reader is reading says, and swaps no column for
    // another.
    const placed = anchor.orphaned || anchor.block_id === null ? undefined : anchor.block_id;
    return (
      <ThreadDocumentBody
        anchoredThread={
          placed === undefined
            ? undefined
            : {
                blockId: placed,
                // The column this thread is drawn in is the document's, which the pane places at
                // the anchored block. So this thread does not open at its first unread message:
                // bounded, the later of two writers would win, and the opening of the row would
                // be decided by when its replies are drawn. A thread the pane shows on its own,
                // and the fall-back it draws where the document holds no such block, open at
                // theirs as they do today (`ThreadBodyContent`).
                children: <ThreadBody thread={thread} />,
                markId: anchor.mark_id,
              }
        }
        artifactId={anchor.artifact_id}
        blockId={placed}
        body="document"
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
        textChanged={anchor.orphaned}
        thread={row}
      />
    );
  }
  // A project document's thread anchored to no text is drawn as the document body's fall-back,
  // with no quote and no sentence, since no text of it changed; a comment on an issue anchored
  // to no text, and an issue message conversation, are the issue's own.
  const ofDocument = row.document !== undefined;
  return (
    <ThreadBodyPane
      body={ofDocument ? "document" : "issue"}
      fallback={ofDocument}
      quote={false}
      thread={row}
    />
  );
}
