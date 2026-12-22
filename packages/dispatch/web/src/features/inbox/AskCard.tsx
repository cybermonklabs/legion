import type { MutationKey } from "@tanstack/react-query";
import {
  type ReactNode,
  useCallback,
  useContext,
  useEffect,
  useId,
  useMemo,
  useState,
} from "react";
import { createPortal } from "react-dom";

import { askThreadQuery } from "../../api/queries";
import type { AskRead, InboxRow, OpenAskOwner } from "../../api/types";
import { askUrgency } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { dsCardFrame } from "../../theme/classes";
import { AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  markdownText,
  type TextMarks,
} from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import type { AgentNames } from "../conversation/CachedAuthor";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { ReferenceReadsHeld } from "../refs/reference-reads-held";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { type QuoteRef, quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type AskCardHead, AskFrameHead } from "./AskFrameHead";
import { type AskReplyBody, AskThread, askUploadOwner, type PlacedAskReply } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { keepAnswerPlace } from "./answer-place";
import type { OwnedAsk } from "./ask-name";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { isSnoozed } from "./snooze";
import { useAskAnswerForm } from "./useAskAnswerForm";
import { useAskSnoozeState } from "./useAskSnooze";

export type { AskCardHead } from "./AskFrameHead";

export const ASK_CARD_FRAME = `relative w-full rounded-lg border ${dsCardFrame}`;

export interface AskCardProps {
  artifactSlug?: string;
  ask: OwnedAsk;
  /** The project document that owns an ask whose read lacks `document` (only Inbox rows carry
   *  it), so the card can still name the ask's `dispatch://` reference. */
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  /** `compact` (the margin, a decision block and the Conversation) takes tighter padding
   *  (`px-3 pt-3 pb-3` against `px-4 pt-4 pb-4`). Nothing else depends on the variant: the
   *  answer box stands in place in both. */
  variant?: "compact" | "full";
  /** `card` (the default) draws the card: its frame, the question, and the link to
   *  a block ask's document. `block` is the card hosted inside its own decision block
   *  (`features/doc/AskBlockCard.tsx`): the block shell already draws the frame and accent, the
   *  editor shows the question, the block names its kind, and the block is the link's target,
   *  so the card renders only what the block lacks — who asked and when, the exchange, and the
   *  composer or the record. */
  frame?: AskFrame;
  /** The element above an editor-held block question that holds the card's byline. */
  bylineIn?: HTMLElement | null;
  /** The editor block header that holds the card head. */
  headIn?: HTMLElement | null;
  /** Facts and actions for the card's named head places. */
  head?: AskCardHead;
  marks?: TextMarks;
  palette?: AskPalette;
  agentNames?: AgentNames;
  renderText?: AskTextRenderer;
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  documentPanel?: ReactNode;
  /** Keep the head but wait to draw answer controls while the document opens. */
  documentLoading?: boolean;
  /** An approval reading owns its question, exchange, document and review controls. */
  documentReading?: { content: ReactNode };
  questionTestId?: string;
  /** False for a host that draws the ask from its row, without a reply thread. */
  readThread?: boolean;
  /** The thread read's seam for tests; defaults to the real API. */
  getAskThread?: (id: string) => Promise<AskRead>;
  /** Data the Inbox response already hydrated for the first card render. */
  initialThread?: AskRead;
  /** Timestamp of the Inbox snapshot that supplied initialThread. */
  initialThreadUpdatedAt?: number;
  /** Whether an approval ask's label also links its document and version. Default `true`: the
   *  Inbox, the drawer and the Conversation name it. The margin passes `false` — the reader is
   *  already on that document, so the link would point at the page under it. */
  documentLink?: boolean;
  /** Called once the server has recorded the reader's answer from this card. */
  onAnswered?: AskAnswered;
  /** `change` opens the seeded form when the viewer may replace the current answer. */
  mode?: "answer" | "change";
  /** The pressed row's one chance to give its focus to the form opened in `change` mode. */
  takeInitialChangeFocus?: () => boolean;
  /** Told each time a change of the answer from this card is over (`useAskAnswerForm`): Done
   *  draws the change form in place of an ask's thread only while one is open. */
  onChangeEnd?: () => void;
  /** Marks the ask's thread read through the shared thread read mark (`useMarkThreadRead`) once
   *  its newest write (the newest reply, or an answer given after every reply) has been on
   *  screen. Set only on the ask's own pages - its Conversation turn, its margin card, its
   *  decision block - so the Inbox, Done among its views, and its drawer start no unread-set
   *  reads. */
  markRead?: boolean;
  /** The ids of the ask's replies the reader has not read, from a host that holds the fact
   *  itself: the Inbox, whose row carries the thread's read mark. Without it the card reads the
   *  set from the mark it makes under `markRead`, and a card that does neither folds by count
   *  alone. An unread reply is never folded away (`threads/thread-layout.ts`). */
  unread?: ReadonlySet<string>;
  /** The reply a deep link named: the Conversation marks that reply and opens the card's
   *  collapsed thread over it. No other surface lands on a reply. */
  currentReplyId?: string;
  /** What the ask's thread is on, which each reply's head names (`ThreadOn`): passed only by the
   *  Inbox's thread body, which draws the thread inline. Every other surface names nothing. */
  threadOn?: OpenAskOwner | null;
  /** An inline record can supply its replies in their own order and at their own depths. */
  placedReplies?: readonly PlacedAskReply[];
  replyBody?: AskReplyBody;
  replyIds?: ReadonlySet<string>;
}

/** The shared ask card and its question, answer, record and thread. */
export function AskCard({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
  bylineIn,
  headIn,
  head = {},
  marks,
  palette = "main",
  agentNames = "live",
  renderText = markdownText,
  approvalState,
  approvalAwaits,
  documentPanel,
  documentLoading = false,
  documentReading,
  questionTestId,
  readThread = true,
  getAskThread: getThread = getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  documentLink = true,
  onAnswered,
  mode = "answer",
  takeInitialChangeFocus,
  onChangeEnd,
  markRead = false,
  unread,
  currentReplyId,
  threadOn,
  placedReplies,
  replyBody,
  replyIds,
}: AskCardProps): ReactNode {
  // Only a card on screen or near it reads its thread, so a refresh of every query (an
  // incomplete replay's) asks nothing for the cards a long page holds out of sight. Such a card
  // keeps the thread it holds, which the refresh marks stale, and reads it once it comes near.
  // The card reports its thread where it stands, so that refresh reads the threads of the cards
  // the reader sees before every other read it owes.
  const [nearScreen, nearRef] = useQueriesOnScreen(
    readThread ? [askThreadQuery(ask.id).queryKey] : []
  );
  const readsHeld = useContext(ReferenceReadsHeld);
  const form = useAskAnswerForm({
    ask,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    onAnswered,
    onChangeEnd,
    readThread:
      readThread && nearScreen && !readsHeld && documentReading === undefined && !documentLoading,
    takeInitialChangeFocus,
  });
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  const [referencesOpen, setReferencesOpen] = useState(false);
  // One page can host the same ask twice (a decision block and the margin sheet), so the
  // panel each control names is this instance's.
  const referencesPanelId = useId();
  const inBlock = frame === "block";
  /** The project document this ask belongs to: the one it was asked on, else the one the host
   *  is showing it under. It names the ask's own reference, the replies' references, and where
   *  a file dropped into the box goes. `document` is the Inbox row's: the ask read carries no
   *  owner, so the fresher `displayedAsk` cannot name it and this card's own row is where it
   *  is read. */
  const askOwner = ask.document ?? owner;
  const reference = itemRoute("ask", displayedAsk, askOwner);
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const row = ask as OwnedAsk & Partial<Pick<InboxRow, "snoozed_until">>;
  const snoozeState = useAskSnoozeState(
    ask.id,
    head.actions?.snoozes === true && completed === null && displayedAsk.state === "open",
    row.snoozed_until,
    threadQuery,
    initialThread?.mark?.snoozed_until
  );
  const snoozedUntil = snoozeState.state === "ready" ? snoozeState.until : row.snoozed_until;
  const urgency = askUrgency(displayedAsk.urgency);
  // In a phone's reading view the card starts its question 8 px under its top edge, under the
  // view's strip.
  const dense = useContext(ReadingViewSlotsContext) !== null;
  // The card's element, which says whether an Inbox row stands around it (`tabIndex` below).
  const [article, setArticle] = useState<HTMLElement | null>(null);
  // The room the answer keeper grows on either side of the card (`keepAnswerPlace`), drawn only
  // for the Inbox's question card in the reading column: a decision block's card sits inside its
  // document, where room would open in the middle of the text.
  const [roomAbove, setRoomAbove] = useState<HTMLDivElement | null>(null);
  const [roomBelow, setRoomBelow] = useState<HTMLDivElement | null>(null);
  const keepsAnswer = !inBlock && article?.closest(PANE_SCROLLER_SELECTOR) != null;
  useEffect(() => {
    if (!article || !roomAbove || !roomBelow) return;
    return keepAnswerPlace(article, { above: roomAbove, below: roomBelow });
  }, [article, roomAbove, roomBelow]);
  // The elements whose places say whether the card is near the screen: an open card's own, and a
  // settled card's record and thread (`settledRef` below), since a settled card draws no element of
  // its own.
  useEffect(() => nearRef(article), [article, nearRef]);
  // The thread's own "still open?" wording must track the post-answer ask, not the possibly
  // stale prop passed to this instance: `completed` renders before an invalidated `ask` prop
  // round-trips down from the parent.
  const currentAsk = completed ?? displayedAsk;
  // The count comes from `displayedAsk`, never from `completed`: answering an ask does not move
  // a backlink count, and the answer response is the one ask shape that carries no count.
  const referencedByCount = displayedAsk.referenced_by_count ?? 0;
  // The thread's newest write the card shows, which the shared thread read mark watches and
  // reads through: the newest reply, unless the record's answer came after it (an answer is a
  // write like a reply).
  const newestReply = (threadQuery.data?.replies ?? []).at(-1);
  const recordedAnswer = completed?.state === "answered" ? completed.answer : null;
  const answerIsNewest =
    recordedAnswer !== null &&
    (newestReply === undefined || compareTimestamps(recordedAnswer.at, newestReply.created_at) > 0);
  // The mark the card makes, and with it which of the replies on screen are still unread: an
  // unread reply is never folded away. A card that marks nothing read reads nothing, so it takes
  // what its host passes, and folds by count alone where the host passes none.
  const threadRead = useMarkThreadRead({
    enabled: markRead,
    newestShownAt: answerIsNewest ? recordedAnswer?.at : newestReply?.created_at,
    owner: askRepliesOwner(displayedAsk),
    threadId: displayedAsk.id,
    writes: threadQuery.data?.replies ?? undefined,
  });
  const markNewest = threadRead.ref;
  const unreadReplies = unread ?? threadRead.unread;
  // The one order every thread reads in, the reader's own (`threads/thread-order.ts`): it places
  // the replies, this card's options and answer box, and the thread's reply composer. Where the
  // box goes is the layout's own rule, which this card reads rather than works out again.
  const [threadOrder] = useThreadOrder();
  const answerFirst = composerFirst(threadOrder);
  const referencedByNode =
    reference === undefined || referencedByCount === 0 ? null : (
      <div className="mt-3">
        <ReferencedByToggle
          controls={referencesPanelId}
          count={referencedByCount}
          expanded={referencesOpen}
          onToggle={() => setReferencesOpen((open) => !open)}
        />
        {referencesOpen ? (
          <ReferencedBy
            className="mt-2"
            reference={buildDispatchReference(reference)}
            toggle={{ id: referencesPanelId }}
          />
        ) : null}
      </div>
    );
  // Quote reply (`threads/quote-reply.ts`). An open ask's thread quotes into the body's answer box
  // while the box takes a quote (`answerTakesQuote`); an answered or resolved ask quotes into the
  // reply box of its thread (`AskReplyComposer`), from its record and its replies, while a reply
  // is not out. Each box is named for this card alone, since the margin can draw another card of
  // the same ask beside it, and a decision block's card offers no Quote reply.
  const cardInstance = useId();
  const answerQuoteKey = useMemo<MutationKey>(
    () => ["ask-answer-quote", displayedAsk.id, cardInstance],
    [cardInstance, displayedAsk.id]
  );
  const replyQuoteKey = useMemo<MutationKey>(
    () => ["ask-reply-quote", displayedAsk.id, cardInstance],
    [cardInstance, displayedAsk.id]
  );
  const { sending: replySending } = useSending(["ask-reply", displayedAsk.id]);
  const openThreadQuoteRef = useQuoteTargetRef(
    answerTakesQuote(form, frame) ? { quote: (blocks) => quoteInto(answerQuoteKey, blocks) } : null
  );
  const answeredQuoteRef = useQuoteTargetRef(
    completed !== null && !inBlock && !replySending
      ? { quote: (blocks) => quoteInto(replyQuoteKey, blocks) }
      : null
  );
  // The Quote reply ref of a settled card's record and of its thread, which the body and the
  // thread put on their elements, and with it the card's watch of where each stands: a long
  // thread can stand on screen while its record stands far above it.
  const settledRef = useCallback<QuoteRef>(
    (element) => {
      const unwatch = nearRef(element);
      const unquote = answeredQuoteRef(element);
      return () => {
        unwatch?.();
        unquote();
      };
    },
    [answeredQuoteRef, nearRef]
  );
  const threadQuote = {
    key: replyQuoteKey,
    ref: completed === null ? openThreadQuoteRef : settledRef,
  };
  // The two mounts share no spread, because the composer census reads each mount's address
  // props as they are written here (`__tests__/composer-census`).
  // jscpd:ignore-start: the composer census reads each mount's props as they are written
  const threadNode =
    thread === "collapsed" ? (
      <AskThreadDisclosure
        ask={currentAsk}
        currentReplyId={currentReplyId}
        embedded={completed === null}
        markNewest={answerIsNewest ? undefined : markNewest}
        order={threadOrder}
        owner={askOwner}
        quote={threadQuote}
        replyBody={replyBody}
        replyIds={replyIds}
        thread={threadQuery}
        unread={unreadReplies}
        uploadOwner={uploadOwner}
      />
    ) : (
      <AskThread
        ask={currentAsk}
        currentReplyId={currentReplyId}
        embedded={completed === null}
        markNewest={answerIsNewest ? undefined : markNewest}
        order={threadOrder}
        owner={askOwner}
        placedReplies={placedReplies}
        quote={threadQuote}
        replyBody={replyBody}
        replyIds={replyIds}
        thread={threadQuery}
        threadOn={threadOn}
        unread={unreadReplies}
        uploadOwner={uploadOwner}
      />
    );
  // jscpd:ignore-end
  const body = (
    <AskBody
      agentNames={agentNames}
      answerFirst={answerFirst}
      artifactSlug={artifactSlug}
      ask={ask}
      approvalAwaits={approvalAwaits}
      approvalState={approvalState}
      bylineIn={bylineIn}
      documentPanel={documentPanel}
      documentReading={documentReading}
      documentLink={documentLink}
      form={form}
      frame={frame}
      framed
      kindWords={false}
      markRecord={answerIsNewest ? markNewest : undefined}
      marks={marks}
      onAnswered={onAnswered}
      owner={askOwner}
      palette={palette}
      questionTestId={questionTestId}
      quote={{ answer: answerQuoteKey, record: settledRef }}
      renderText={renderText}
      rewrite={rewriteAsk}
      snoozedUntil={isSnoozed({ snoozed_until: snoozedUntil }) ? snoozedUntil : null}
      statusLine={head.statusLine}
      thread={readThread && completed === null ? threadNode : undefined}
      time={head.time}
      who={head.who}
    />
  );
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );

  const content = documentLoading ? (
    documentPanel
  ) : documentReading !== undefined ? (
    body
  ) : (
    <>
      {questionReads}
      {body}
      {readNotice}
      {readThread && completed === null && displayedAsk.rewrite?.state !== "rewritten" ? (
        <AskEditHistory ask={displayedAsk} edits={edits} renderText={renderText} />
      ) : null}
      {readThread && completed !== null ? threadNode : null}
      {referencedByNode}
    </>
  );

  return (
    <>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomAbove} /> : null}
      <article
        aria-label={`${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`}
        className={inBlock ? "relative mt-3" : ASK_CARD_FRAME}
        data-ask-card={displayedAsk.id}
        data-ask-options-pending={documentLoading ? "" : undefined}
        data-testid={completed === null ? `ask-${displayedAsk.id}` : undefined}
        ref={setArticle}
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {inBlock ? (
          <>
            {headIn == null
              ? null
              : createPortal(
                  <AskFrameHead
                    ask={{ ...ask, ...currentAsk }}
                    head={head}
                    owner={askOwner}
                    reference={reference}
                    snoozeState={snoozeState}
                  />,
                  headIn
                )}
            {content}
          </>
        ) : (
          <>
            <AskFrameHead
              ask={{ ...ask, ...currentAsk }}
              key={displayedAsk.id}
              head={head}
              owner={askOwner}
              reference={reference}
              snoozeState={snoozeState}
            />
            <div
              className={`px-4 max-md:px-3 [--ask-card-pad:16px] max-md:[--ask-card-pad:12px] ${
                dense
                  ? "pt-2 pb-3"
                  : variant === "compact"
                    ? "pt-3 pb-3"
                    : `pt-3 pb-4 pointer-coarse:pt-2 ${head.issue?.placement === "host" ? "max-md:pt-2" : ""}`
              }`}
            >
              {content}
            </div>
          </>
        )}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
}
