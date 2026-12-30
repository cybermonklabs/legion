import type { MutationKey } from "@tanstack/react-query";
import {
  Component,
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
import type { AskRead, OpenAskOwner } from "../../api/types";
import { askUrgency, urgencyAccent, urgencyMarks } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { pageHairBorder, pagePaperBg } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import { markdownText } from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { BlockQuestionSlot } from "../ask-body/block-question";
import { QuestionScroll } from "../ask-body/question-scroll";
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
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useAskAnswerForm } from "./useAskAnswerForm";

interface DecisionQuestionPlaceProps {
  readonly slot: HTMLElement | null;
  readonly children: ReactNode;
}

class DecisionQuestionPlace extends Component<
  DecisionQuestionPlaceProps,
  object,
  HTMLElement | null
> {
  private readonly scroll = new QuestionScroll();

  getSnapshotBeforeUpdate({ slot }: DecisionQuestionPlaceProps): HTMLElement | null {
    const frame = slot?.parentElement;
    if (
      this.props.slot !== null ||
      !frame?.isConnected ||
      slot?.querySelector("[data-ask-question]") == null
    ) {
      return null;
    }
    this.scroll.capture(frame);
    return frame;
  }

  componentDidUpdate(
    _props: DecisionQuestionPlaceProps,
    _state: object,
    frame: HTMLElement | null
  ): void {
    if (frame === null) return;
    if (frame.isConnected) this.scroll.restore();
    else this.scroll.release();
  }

  componentWillUnmount(): void {
    this.scroll.release();
  }

  render(): ReactNode {
    return this.props.children;
  }
}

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
  showHighUrgency?: boolean;
  onAnswered?: AskAnswered;
  mode?: "answer" | "change";
  takeInitialChangeFocus?: () => boolean;
  onChangeEnd?: () => void;
  markRead?: boolean;
  unread?: ReadonlySet<string>;
  currentReplyId?: string;
  threadOn?: OpenAskOwner | null;
}

export const AskCard = memo(function AskCard({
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
  showHighUrgency = false,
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
  const [referencesOpen, setReferencesOpen] = useState(false);
  const referencesPanelId = useId();
  const outline = frame === "outline";
  const inBlock = frame !== "card";
  const blockQuestionSlot = useContext(BlockQuestionSlot);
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
  const referencedByCount = displayedAsk.referenced_by_count ?? 0;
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
      showHighUrgency={showHighUrgency}
      thread={completed === null && !outline ? threadNode : undefined}
    />
  );
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );

  const completedCard = outline ? (
    <>
      {body}
      {readNotice}
    </>
  ) : (
    <>
      {questionReads}
      {body}
      {readNotice}
      {referencedByNode}
      {threadNode}
    </>
  );
  const openCard = (
    <>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomAbove} /> : null}
      <article
        aria-label={`${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`}
        className={
          outline
            ? "relative"
            : inBlock
              ? "relative mt-3"
              : // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
                `relative rounded-xl border-l-4 shadow-sm ${variant === "compact" ? "px-3 pt-3 pb-3" : dense ? "px-3 pt-2 pb-3" : "px-4 pt-4 pb-4"} ${tooltips ? `${card} ${urgencyAccent(urgency, "main")}` : `${pageHairBorder} ${pagePaperBg} ${urgencyAccent(urgency, "page")}`}`
        }
        data-ask-card={displayedAsk.id}
        data-testid={`ask-${displayedAsk.id}`}
        {...(!inBlock ? urgencyMarks("accent") : {})}
        ref={setArticle}
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {questionReads}
        {body}
        {readNotice}
        {}
        {outline || displayedAsk.rewrite?.state === "rewritten" ? null : (
          <AskEditHistory ask={displayedAsk} edits={edits} renderText={markdownText} />
        )}
        {outline ? null : referencedByNode}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
  const content = completed === null ? openCard : completedCard;
  if (!inBlock) return content;
  const questionSlot =
    completed === null && displayedAsk.state === "open" ? (blockQuestionSlot?.slot ?? null) : null;
  return (
    <DecisionQuestionPlace key={displayedAsk.id} slot={questionSlot}>
      {content}
    </DecisionQuestionPlace>
  );
});
