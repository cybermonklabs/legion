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

import { askThreadQuery } from "../../api/queries";
import type { AskRead, AskUrgency, OpenAskOwner } from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { askUrgencyAccent, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import { useAskHeaderAsker } from "../ask-body/ask-header-names";
import { markdownText } from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { type QuoteRef, quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { AskThread, askUploadOwner } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { keepAnswerPlace } from "./answer-place";
import type { OwnedAsk } from "./ask-name";
import { askUrgency } from "./ask-urgency";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { type AskAnswerForm, useAskAnswerForm } from "./useAskAnswerForm";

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
  /** `card` (the default) draws the card: frame, urgency accent, the question, and the link to
   *  a block ask's document. `block` is the card hosted inside its own decision block
   *  (`features/doc/AskBlockCard.tsx`): the block shell already draws the frame and accent, the
   *  editor shows the question, the block names its kind, and the block is the link's target,
   *  so the card renders only what the block lacks — who asked and when, the exchange, and the
   *  composer or the record. */
  frame?: AskFrame;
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
}

/** The card's urgency accent inside `NoTooltips`, in the new issue page's colours: blocking
 *  the failed red, high the waiting orange, med the questions' blue, low the hairline grey. */
const PAGE_URGENCY_ACCENT: Record<AskUrgency, string> = {
  blocking: "border-l-page-failed",
  high: "border-l-page-waiting",
  low: "border-l-page-hair",
  med: "border-l-page-question",
};

/**
 * One ask on every surface: the ask body (`ask-body/AskBody.tsx`), which draws the ask's
 * question, options and answer parts, its split button and its settled record, and the ask's one
 * header on their first line (`ask-body/AskHeader.tsx`), inside the card's own frame. The card
 * holds what its surfaces alone draw - the urgency accent, the edit history, the references and
 * the ask's thread - and draws the edit history and the references below the body. The thread
 * goes under a settled ask's record; an ask that takes an answer, open or with its answer being
 * changed, hands its thread to the body (`AskBodyProps.thread`), which draws it under the
 * question, as every thread draws its root first, on the side of the options and the answer box
 * the reader's thread order puts a reply box (`AskBodyProps.answerFirst`): above them in Oldest
 * first, below them in Newest first. The urgency is the card's coloured edge alone, and its name
 * for a screen reader: no label on the card repeats it, in a phone's reading view either. It also
 * holds the form that holds the ask's state (`useAskAnswerForm`), which reads the ask's thread
 * while the card stands on screen or near it (`useQueriesOnScreen`).
 */
export function AskCard({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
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
}: AskCardProps): ReactNode {
  // Only a card on screen or near it reads its thread, so a refresh of every query (an
  // incomplete replay's) asks nothing for the cards a long page holds out of sight. Such a card
  // keeps the thread it holds, which the refresh marks stale, and reads it once it comes near.
  // The card reports its thread where it stands, so that refresh reads the threads of the cards
  // the reader sees before every other read it owes.
  const [nearScreen, nearRef] = useQueriesOnScreen([askThreadQuery(ask.id).queryKey]);
  const form = useAskAnswerForm({
    ask,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    onAnswered,
    onChangeEnd,
    readThread: nearScreen,
    takeInitialChangeFocus,
  });
  const { answerIsNewest, threadRead } = useAskCardMark(form, markRead);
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
  const tooltips = useTooltips();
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
  // The mark the card makes (`useAskCardMark`), and with it which of the replies on screen are
  // still unread: an unread reply is never folded away. A card that marks nothing read reads
  // nothing, so it takes what its host passes, and folds by count alone where the host passes
  // none.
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
        quote={threadQuote}
        thread={threadQuery}
        threadOn={threadOn}
        unread={unreadReplies}
        uploadOwner={uploadOwner}
      />
    );
  // jscpd:ignore-end
  const body = (
    <AskBody
      agentNames="live"
      answerFirst={answerFirst}
      artifactSlug={artifactSlug}
      ask={ask}
      documentLink={documentLink}
      form={form}
      frame={frame}
      kindWords={false}
      markRecord={answerIsNewest ? markNewest : undefined}
      onAnswered={onAnswered}
      owner={askOwner}
      quote={{ answer: answerQuoteKey, record: settledRef }}
      renderText={markdownText}
      rewrite={rewriteAsk}
      thread={completed === null ? threadNode : undefined}
    />
  );
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );

  // A settled ask's record, then its references and its thread under it.
  if (completed !== null) {
    return (
      <>
        {questionReads}
        {body}
        {readNotice}
        {referencedByNode}
        {threadNode}
      </>
    );
  }

  return (
    <>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomAbove} /> : null}
      <article
        aria-label={`${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`}
        className={
          inBlock
            ? "relative mt-3"
            : `relative rounded-xl border-l-4 shadow-sm ${variant === "compact" ? "px-3 pt-3 pb-3" : dense ? "px-3 pt-2 pb-3" : "px-4 pt-4 pb-4"} ${tooltips ? `${card} ${askUrgencyAccent[urgency]}` : `${pageHairBorder} ${pagePaperBg} ${PAGE_URGENCY_ACCENT[urgency]}`}`
        }
        // The one handle on a card as a whole, carrying the question the card draws: a page-level
        // key that must not fire while the reader is answering an ask (the issue page's priority
        // digits, beside this card's own options) matches the bare attribute, and the Inbox's
        // answer keys find the selected question's own card by its value (`answerHand` in
        // `Inbox.tsx`). Neither asks for a test id.
        data-ask-card={displayedAsk.id}
        data-testid={`ask-${displayedAsk.id}`}
        ref={setArticle}
        // The card in hand (`AskBody`'s keys): a press on its own text, not on a control, gives the
        // card itself the focus, so its Enter puts the cursor in the answer box
        // (`askCardLeadKeys`). Out of the Tab order: its controls are the stops. Inside an Inbox
        // row the press is the row's, which is the Inbox's own hand (`cardHand` in `Inbox.tsx`).
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {questionReads}
        {body}
        {readNotice}
        {/* A rewrite is an edit of the ask, which its badge already marks. */}
        {displayedAsk.rewrite?.state === "rewritten" ? null : (
          <AskEditHistory ask={displayedAsk} edits={edits} renderText={markdownText} />
        )}
        {referencedByNode}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
}

/** What an ask's record says of its answer, as the card's read mark reads it. */
interface RecordedAsk {
  readonly answer: { readonly at: string } | null;
  readonly state: string;
}

/**
 * The newest write an ask's card shows, which the card's read mark watches (`useAskCardMark`):
 * the newest of `replies`, the ask's thread as the card holds it, unless the answer `recorded`
 * holds came after it - an answer is a write like a reply. `recorded` is the ask as the card's
 * form holds its record (`AskAnswerForm.completed`): null while the ask is open, while its answer
 * is being changed, and while the Inbox holds an answer's send. Only an ask whose state is
 * `answered` holds a recorded answer here, so an open ask reads as null does. `at` is undefined
 * where the card shows no write, which the mark then does not watch, and `answerIsNewest` says
 * the answer is the write the card shows newest. What reads the Conversation's cards ahead of its
 * code (`ConversationTabReads`) reads a card's mark by it too.
 */
export function askNewestWrite(
  recorded: RecordedAsk | null,
  replies: readonly { readonly created_at: string }[] | null | undefined
): { readonly answerIsNewest: boolean; readonly at: string | undefined } {
  const newestReply = (replies ?? []).at(-1);
  const recordedAnswer = recorded?.state === "answered" ? recorded.answer : null;
  const answerIsNewest =
    recordedAnswer !== null &&
    (newestReply === undefined || compareTimestamps(recordedAnswer.at, newestReply.created_at) > 0);
  return { answerIsNewest, at: answerIsNewest ? recordedAnswer?.at : newestReply?.created_at };
}

/**
 * The card's read mark: the shared thread read mark (`useMarkThreadRead`) on the thread's newest
 * write the card shows (`askNewestWrite`) - the newest reply, unless the record's answer came
 * after it - from the form that holds the card's ask's state (`useAskAnswerForm`), which reads the
 * owner's unread set where `markRead` asks for it. The card (`AskCard`) and what reads its reads
 * ahead of its page's code (`AskCardReads`) both take it from here, so the two make the same
 * reads.
 */
function useAskCardMark(
  {
    completed,
    displayedAsk,
    threadQuery,
  }: Pick<AskAnswerForm, "completed" | "displayedAsk" | "threadQuery">,
  markRead: boolean
) {
  const newest = askNewestWrite(completed, threadQuery.data?.replies);
  const threadRead = useMarkThreadRead({
    enabled: markRead,
    newestShownAt: newest.at,
    owner: askRepliesOwner(displayedAsk),
    threadId: displayedAsk.id,
    writes: threadQuery.data?.replies ?? undefined,
  });
  return { answerIsNewest: newest.answerIsNewest, threadRead };
}

/**
 * The reads a card makes as it mounts through its form (`useAskAnswerForm`), which reads the
 * ask's thread and the names in the line its writes are named by (`questionReads`, mounted here
 * as the card mounts it), and its read mark (`useAskCardMark`), made by an element that draws
 * nothing, for a card whose page's code is still on its way
 * (`features/conversation/ConversationTabReads.tsx`, `features/margin/MarginCardReads.tsx`):
 * handed what that page hands the card, which takes the real writes and opens no change of
 * answer, it reads what the card reads that way, under the same keys, so the card mounted later
 * finds each answered or still out and sends none of its own.
 */
export function AskCardReads({
  ask,
  initialThread,
  initialThreadUpdatedAt,
  markRead = false,
}: Pick<AskCardProps, "ask" | "initialThread" | "initialThreadUpdatedAt" | "markRead">): ReactNode {
  const form = useAskAnswerForm({
    ask,
    getAskThread,
    initialThread,
    initialThreadUpdatedAt,
  });
  useAskCardMark(form, markRead);
  useAskHeaderAsker(form.displayedAsk);
  return form.questionReads;
}
