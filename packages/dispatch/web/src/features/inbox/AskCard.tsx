import type { MutationKey } from "@tanstack/react-query";
import {
  createContext,
  memo,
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
import { markdownText } from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import {
  buildDispatchReference,
  type DocumentOwner,
  itemRoute,
  type PagedReferenceRoute,
} from "../refs/routes";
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
import { useAskAnswerForm } from "./useAskAnswerForm";

export interface AskCardProps {
  artifactSlug?: string;
  ask: OwnedAsk;
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  variant?: "compact" | "full";
  frame?: AskFrame;
  getAskThread?: (id: string) => Promise<AskRead>;
  initialThread?: AskRead;
  initialThreadUpdatedAt?: number;
  documentLink?: boolean;
  onAnswered?: AskAnswered;
  mode?: "answer" | "change";
  takeInitialChangeFocus?: () => boolean;
  onChangeEnd?: () => void;
  markRead?: boolean;
  unread?: ReadonlySet<string>;
  currentReplyId?: string;
  threadOn?: OpenAskOwner | null;
}

const PAGE_URGENCY_ACCENT: Record<AskUrgency, string> = {
  blocking: "border-l-page-failed",
  high: "border-l-page-waiting",
  low: "border-l-page-hair",
  med: "border-l-page-question",
};

const ReferencedByCount = createContext<number | undefined>(undefined);

function sameAskBesidesCount(previous: object, next: object): boolean {
  if (previous === next) return true;
  const before = previous as unknown as Record<string, unknown>;
  const after = next as unknown as Record<string, unknown>;
  for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
    if (key !== "referenced_by_count" && !Object.is(before[key], after[key])) return false;
  }
  return true;
}

function sameSeedBesidesCount(previous: AskRead | undefined, next: AskRead | undefined): boolean {
  if (previous === next) return true;
  if (previous === undefined || next === undefined) return false;
  const before = previous as unknown as Record<string, unknown>;
  const after = next as unknown as Record<string, unknown>;
  for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
    const same =
      key === "ask"
        ? sameAskBesidesCount(previous.ask, next.ask)
        : Object.is(before[key], after[key]);
    if (!same) return false;
  }
  return true;
}

function sameCardBesidesCount(previous: AskCardProps, next: AskCardProps): boolean {
  const before = previous as unknown as Record<string, unknown>;
  const after = next as unknown as Record<string, unknown>;
  const sameSeed = sameSeedBesidesCount(previous.initialThread, next.initialThread);
  for (const key of new Set([...Object.keys(before), ...Object.keys(after)])) {
    const same =
      key === "ask"
        ? sameAskBesidesCount(previous.ask, next.ask)
        : key === "initialThread"
          ? sameSeed
          : key === "initialThreadUpdatedAt"
            ? sameSeed || Object.is(before[key], after[key])
            : Object.is(before[key], after[key]);
    if (!same) return false;
  }
  return true;
}

export function AskCard(props: AskCardProps): ReactNode {
  return (
    <ReferencedByCount.Provider value={props.ask.referenced_by_count ?? undefined}>
      <DrawnAskCard {...props} />
    </ReferencedByCount.Provider>
  );
}

function AskReferences({
  fallback,
  reference,
  threadCount,
}: {
  fallback: number;
  reference: PagedReferenceRoute | undefined;
  threadCount: number | undefined;
}): ReactNode {
  const listed = useContext(ReferencedByCount);
  const count =
    threadCount === undefined ? (listed ?? fallback) : Math.max(listed ?? 0, threadCount);
  const [open, setOpen] = useState(false);
  const panelId = useId();
  if (reference === undefined || count === 0) return null;
  return (
    <div className="mt-3">
      <ReferencedByToggle
        controls={panelId}
        count={count}
        expanded={open}
        onToggle={() => setOpen((shown) => !shown)}
      />
      {open ? (
        <ReferencedBy
          className="mt-2"
          reference={buildDispatchReference(reference)}
          toggle={{ id: panelId }}
        />
      ) : null}
    </div>
  );
}

const DrawnAskCard = memo(function DrawnAskCard({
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
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  const inBlock = frame === "block";
  const askOwner = ask.document ?? owner;
  const reference = itemRoute("ask", displayedAsk, askOwner);
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const tooltips = useTooltips();
  const urgency = askUrgency(displayedAsk.urgency);
  const dense = useContext(ReadingViewSlotsContext) !== null;
  const [article, setArticle] = useState<HTMLElement | null>(null);
  const [roomAbove, setRoomAbove] = useState<HTMLDivElement | null>(null);
  const [roomBelow, setRoomBelow] = useState<HTMLDivElement | null>(null);
  const keepsAnswer = !inBlock && article?.closest(PANE_SCROLLER_SELECTOR) != null;
  useEffect(() => {
    if (!article || !roomAbove || !roomBelow) return;
    return keepAnswerPlace(article, { above: roomAbove, below: roomBelow });
  }, [article, roomAbove, roomBelow]);
  useEffect(() => nearRef(article), [article, nearRef]);
  const currentAsk = completed ?? displayedAsk;
  const newestReply = (threadQuery.data?.replies ?? []).at(-1);
  const recordedAnswer = completed?.state === "answered" ? completed.answer : null;
  const answerIsNewest =
    recordedAnswer !== null &&
    (newestReply === undefined || compareTimestamps(recordedAnswer.at, newestReply.created_at) > 0);
  const threadRead = useMarkThreadRead({
    enabled: markRead,
    newestShownAt: answerIsNewest ? recordedAnswer?.at : newestReply?.created_at,
    owner: askRepliesOwner(displayedAsk),
    threadId: displayedAsk.id,
    writes: threadQuery.data?.replies ?? undefined,
  });
  const markNewest = threadRead.ref;
  const unreadReplies = unread ?? threadRead.unread;
  const [threadOrder] = useThreadOrder();
  const answerFirst = composerFirst(threadOrder);
  const referencedByNode = (
    <AskReferences
      fallback={displayedAsk.referenced_by_count ?? 0}
      reference={reference}
      threadCount={displayedAsk === ask ? undefined : (displayedAsk.referenced_by_count ?? 0)}
    />
  );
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
  // jscpd:ignore-start: the collapsed disclosure and inline thread have separate composer controls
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
        data-ask-card={displayedAsk.id}
        data-testid={`ask-${displayedAsk.id}`}
        ref={setArticle}
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {questionReads}
        {body}
        {readNotice}
        {}
        {displayedAsk.rewrite?.state === "rewritten" ? null : (
          <AskEditHistory ask={displayedAsk} edits={edits} renderText={markdownText} />
        )}
        {referencedByNode}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
}, sameCardBesidesCount);
