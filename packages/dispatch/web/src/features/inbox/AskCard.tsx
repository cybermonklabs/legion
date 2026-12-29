import type { MutationKey } from "@tanstack/react-query";
import {
  memo,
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
import { askUrgency, urgencyAccent, urgencyMarks } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { dsCardFrame, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_APPROVAL_WORDS, ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import {
  type AskPalette,
  type AskTextRenderer,
  markdownText,
  type TextMarks,
} from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { usePaneHoldsFoot } from "../ask-body/held-foot";
import type { AgentNames } from "../conversation/CachedAuthor";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { type QuoteRef, quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type AskCardHead, AskFrameHead } from "./AskFrameHead";
import { type AskReplyBody, AskThread, askUploadOwner, type ReplyActions } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { keepAnswerPlace } from "./answer-place";
import type { OwnedAsk } from "./ask-name";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { PANE_CARD_COLUMN, PaneCardColumn, usePaneScroll } from "./pane-scroll";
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
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  variant?: "compact" | "full";
  frame?: AskFrame;
  bylineIn?: HTMLElement | null;
  headIn?: HTMLElement | null;
  head?: AskCardHead;
  marks?: TextMarks;
  palette?: AskPalette;
  agentNames?: AgentNames;
  renderText?: AskTextRenderer;
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  documentPanel?: ReactNode;
  documentLoading?: boolean;
  documents?: ReactNode;
  approvalFoot?: (foot: { held: boolean; note: () => string }) => ReactNode;
  changesRefusal?: string | null;
  questionTestId?: string;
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
  replyBody?: AskReplyBody;
  replyIds?: ReadonlySet<string>;
  turnActions?: ReplyActions;
}

export const AskCard = memo(function AskCard({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
  bylineIn,
  headIn,
  head,
  marks,
  palette = "main",
  agentNames = "live",
  renderText = markdownText,
  approvalState,
  approvalAwaits,
  documentPanel,
  documentLoading = false,
  documents,
  approvalFoot,
  changesRefusal,
  questionTestId,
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
  replyBody,
  replyIds,
  turnActions,
}: AskCardProps): ReactNode {
  const [nearScreen, nearRef] = useQueriesOnScreen([askThreadQuery(ask.id).queryKey]);
  const form = useAskAnswerForm({
    ask,
    changesRefusal,
    findingsSend: approvalFoot === undefined ? undefined : ASK_APPROVAL_WORDS.send_changes,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    onAnswered,
    onChangeEnd,
    readThread: nearScreen && !documentLoading,
    takeInitialChangeFocus,
  });
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  const [referencesOpen, setReferencesOpen] = useState(false);
  const referencesPanelId = useId();
  const inBlock = frame === "block";
  const inset = frame === "inset";
  const askOwner = ask.document ?? owner;
  const reference = itemRoute("ask", displayedAsk, askOwner);
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const row = ask as OwnedAsk & Partial<Pick<InboxRow, "snoozed_until">>;
  const snoozeState = useAskSnoozeState(
    ask.id,
    head?.actions?.snoozes === true && completed === null && displayedAsk.state === "open",
    row.snoozed_until
  );
  const snoozedUntil = snoozeState.state === "ready" ? snoozeState.until : row.snoozed_until;
  const tooltips = useTooltips();
  const urgency = askUrgency(displayedAsk.urgency);
  const dense = useContext(ReadingViewSlotsContext) !== null;
  const [article, setArticle] = useState<HTMLElement | null>(null);
  const [roomAbove, setRoomAbove] = useState<HTMLDivElement | null>(null);
  const [roomBelow, setRoomBelow] = useState<HTMLDivElement | null>(null);
  const pane = usePaneScroll();
  const scrolls = pane !== null && head !== undefined && !inBlock && !inset;
  const paneHoldsFoot = usePaneHoldsFoot() || scrolls;
  const keepsAnswer =
    !inBlock && !paneHoldsFoot && article?.closest(PANE_SCROLLER_SELECTOR) != null;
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
        replyBody={replyBody}
        replyIds={replyIds}
        thread={threadQuery}
        turnActions={turnActions}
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
        replyBody={replyBody}
        framed={head !== undefined}
        replyIds={replyIds}
        thread={threadQuery}
        threadOn={threadOn}
        turnActions={turnActions}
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
      documents={documents}
      approvalFoot={approvalFoot}
      holdsFoot={
        // While an answer is out, the foot stays held even if the thread read marks the ask
        // answered first. A Change answer starts on an answered ask whose foot is not held, so
        // its Save must not move the form into the foot (a remount that drops the focus).
        paneHoldsFoot &&
        head !== undefined &&
        completed === null &&
        (displayedAsk.state === "open" || (form.answerOut && !form.changing))
      }
      documentLink={documentLink}
      form={form}
      frame={frame}
      framed={head !== undefined}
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
      showHighUrgency={showHighUrgency}
      statusLine={head?.statusLine}
      thread={completed === null ? threadNode : undefined}
      time={head?.time}
      who={head?.who}
    />
  );
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );

  if (head === undefined) {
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
              : // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so the shared list parts draw nothing differently
                `relative rounded-xl border-l-4 shadow-sm ${variant === "compact" ? "px-3 pt-3 pb-3" : dense ? "px-3 pt-2 pb-3" : "px-4 pt-4 pb-4"} ${tooltips ? `${card} ${urgencyAccent(urgency, "main")}` : `${pageHairBorder} ${pagePaperBg} ${urgencyAccent(urgency, "page")}`}`
          }
          data-ask-card={displayedAsk.id}
          data-testid={`ask-${displayedAsk.id}`}
          {...(!inBlock ? urgencyMarks("accent") : {})}
          ref={setArticle}
          tabIndex={
            article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined
          }
        >
          {questionReads}
          {body}
          {readNotice}
          {displayedAsk.rewrite?.state === "rewritten" ? null : (
            <AskEditHistory ask={displayedAsk} edits={edits} renderText={renderText} />
          )}
          {referencedByNode}
        </article>
        {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
      </>
    );
  }

  const content = documentLoading ? (
    documentPanel
  ) : (
    <>
      {questionReads}
      {body}
      {readNotice}
      {completed === null && displayedAsk.rewrite?.state !== "rewritten" ? (
        <AskEditHistory ask={displayedAsk} edits={edits} renderText={renderText} />
      ) : null}
      {completed !== null ? threadNode : null}
      {referencedByNode}
    </>
  );

  const framedContent = (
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
        className={`px-4 max-md:px-3 ${
          dense
            ? "pt-2 pb-3"
            : variant === "compact"
              ? "pt-3 pb-3"
              : "pt-3 pb-4 pointer-coarse:pt-2"
        }`}
      >
        {content}
      </div>
    </>
  );
  return (
    <>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomAbove} /> : null}
      <article
        aria-label={`${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`}
        className={
          inBlock
            ? "relative mt-3"
            : inset
              ? "relative"
              : scrolls
                ? `${ASK_CARD_FRAME} ${PANE_CARD_COLUMN}`
                : ASK_CARD_FRAME
        }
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
        ) : inset ? (
          content
        ) : scrolls && pane !== null ? (
          <PaneCardColumn pane={pane}>{framedContent}</PaneCardColumn>
        ) : (
          framedContent
        )}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
});
