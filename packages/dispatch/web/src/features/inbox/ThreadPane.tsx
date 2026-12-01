/**
 * The Inbox's reading column for a Reply or an Agent row: one body per shape the thread comes
 * in, each marked `data-inbox-pane-body`.
 *
 * A thread that needs no document is drawn whole under the frame's head (`ThreadBodyPane`); a
 * thread whose document the column can open is drawn in that document, at the block it belongs
 * to (`ThreadDocumentBody`) - the anchored comment thread below its block, a decision block's
 * ask in the block itself. A document that cannot be opened, and an anchor that cannot be
 * placed, fall back to the thread alone with the text it is anchored to.
 */

import { inboxThreadRow } from "@legion/contracts";
import { useQuery } from "@tanstack/react-query";
import type { ReactNode } from "react";

import { askThreadQuery } from "../../api/queries";
import type { MyReplyRow, MyReplyThreadRow } from "../../api/types";
import type { ProofDocumentProps } from "../doc/ProofDocument";
import { AskCard } from "./AskCard";
import { isDecisionAsk } from "./ask-decision";
import { DocumentPane, PaneFrame } from "./PaneDocument";
import { type QuestionDocument, ThreadPaneHead } from "./ReadingPaneHead";
import { ThreadBody } from "./ThreadBody";

/** Which of the column's four thread bodies this is, as the pane marks it. */
type ThreadPaneBody = "agent" | "ask" | "document" | "issue";

/** What a thread body is drawn from, whether it is a pane of its own or the document body's
 *  fall-back. */
interface ThreadBodyProps {
  body: ThreadPaneBody;
  /** Whether this is the document body falling back to the thread alone. */
  fallback?: boolean;
  quote: boolean;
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
function ThreadBodyContent({ body, fallback = false, quote, thread }: ThreadBodyProps): ReactNode {
  return (
    <div data-inbox-pane-body={body} data-inbox-pane-fallback={fallback ? "" : undefined}>
      <ThreadBody openAtFirstUnread quote={quote} thread={thread} />
    </div>
  );
}

/** A thread that needs no document: a comment thread on an issue, an issue message
 *  conversation, an ask that is not a decision block, and a thread whose document the column
 *  could not open, which shows the quote the thread is anchored to in place of it. */
function ThreadBodyPane(pane: ThreadBodyProps): ReactNode {
  return (
    <PaneFrame head={<ThreadPaneHead thread={pane.thread} />} label="Selected thread">
      <ThreadBodyContent {...pane} />
    </PaneFrame>
  );
}

/**
 * A thread drawn in its own document: the live document, opened at the section that holds the
 * thread's block, with the quote highlighted.
 *
 * The two shapes differ in what the block carries. A comment thread anchored in a project
 * document is drawn inside the document column directly below its block, through the node
 * view's own slot (`anchoredThread`); a decision block's ask needs none, because the block
 * draws the question, its answer and its thread itself (`AskBlockCard`).
 *
 * It falls back to the thread alone, with its quote, when the document cannot be opened - and,
 * for a thread the column must place itself, when the document holds no such block: an orphaned
 * anchor, or one naming a block that has gone, leaves the thread nowhere to be drawn.
 */
function ThreadDocumentBody({
  anchoredThread,
  around,
  artifactId,
  blockId,
  body,
  hostedBlockId,
  issueKey,
  questionDocument,
  thread,
}: {
  anchoredThread: ProofDocumentProps["anchoredThread"];
  /** What the column draws around the document: the ask's card for a decision block's ask,
   *  which holds its question and answers it (`PaneDocument`'s `around`). */
  around?: (document: ReactNode) => ReactNode;
  artifactId: string;
  blockId: string;
  body: Extract<ThreadPaneBody, "ask" | "document">;
  /** The block whose card this column draws around the document, so the block draws none of
   *  its own. */
  hostedBlockId?: string;
  issueKey: string | null;
  /** The issue document of a decision block's ask, which the head's **Open page** opens once
   *  the column shows it; undefined for every other thread. */
  questionDocument: QuestionDocument | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  return (
    <DocumentPane
      anchoredThread={anchoredThread}
      around={around}
      artifactId={artifactId}
      blockId={blockId}
      fallback={<ThreadBodyContent body={body} fallback quote thread={thread} />}
      hostedBlockId={hostedBlockId}
      head={(document) => (
        <ThreadPaneHead
          questionDocument={document.showsDocument ? questionDocument : undefined}
          sectionBlockId={document.sectionBlockId}
          thread={thread}
        />
      )}
      issueKey={issueKey}
      item={thread.thread_id}
      label="Selected thread"
      loadingName={thread.document?.name ?? "the document"}
      onAskAnswered={noAnswer}
      paneBody={body}
    />
  );
}

/** The thread of an ask. A decision block's ask opens its document at its section, inside the
 *  ask's own card, which draws the question and answers it, so the block in that document
 *  draws neither a second time (`hostedBlockId`; dispatch://INFRA-6758, the design's Part 2,
 *  9.6 row 3); every other ask shows its thread with its quote. */
function AskThreadPane({ thread }: { thread: MyReplyThreadRow }): ReactNode {
  // The card's own key, so the card below reads no second copy of the same thread.
  const read = useQuery(askThreadQuery(thread.thread_id));
  const ask = read.data?.ask;
  if (ask !== undefined && isDecisionAsk(ask)) {
    return (
      <ThreadDocumentBody
        anchoredThread={undefined}
        around={(document) => (
          <AskCard
            ask={ask}
            documentPanel={document}
            head={{ issueLine: true }}
            key={ask.id}
            variant="full"
          />
        )}
        artifactId={ask.block_artifact.id}
        blockId={ask.block_id}
        body="ask"
        hostedBlockId={ask.block_id}
        issueKey={ask.issue_key}
        questionDocument={
          ask.issue_key === null
            ? undefined
            : { blockId: ask.block_id, document: ask.block_artifact, issueKey: ask.issue_key }
        }
        thread={thread}
      />
    );
  }
  return <ThreadBodyPane body="ask" quote={false} thread={thread} />;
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
  const inDocument = row.kind === "comment" && row.document !== undefined;
  if (
    inDocument &&
    anchor !== undefined &&
    !anchor.orphaned &&
    blockId !== null &&
    blockId !== undefined
  ) {
    return (
      <ThreadDocumentBody
        anchoredThread={{
          blockId,
          // The column this thread is drawn in is the document's, which the pane places at the
          // anchored block. So this thread does not open at its first unread message: bounded,
          // the later of two writers would win, and the opening of the row would be decided by
          // when its replies are drawn. A thread the pane shows on its own, and the fall-back
          // it draws where the document holds no such block, open at theirs as they do today
          // (`ThreadBodyContent`).
          children: <ThreadBody thread={thread} />,
          markId: anchor.mark_id,
        }}
        artifactId={anchor.artifact_id}
        blockId={blockId}
        body="document"
        issueKey={null}
        questionDocument={undefined}
        thread={row}
      />
    );
  }
  // A thread in a document whose anchor cannot be placed - orphaned, or naming no block - is the
  // document body falling back to the thread alone, with its quote.
  return (
    <ThreadBodyPane
      body={inDocument ? "document" : "issue"}
      fallback={inDocument}
      quote={inDocument}
      thread={row}
    />
  );
}

/** A thread's document answers nothing of the column's: an ask answered in one of its blocks is
 *  the block's own business, and the list reads its rows again on the event. */
function noAnswer(): void {}
