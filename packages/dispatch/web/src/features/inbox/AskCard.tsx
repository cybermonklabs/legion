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

import { askThreadQuery } from "../../api/queries";
import type { AskRead, InboxRow, OpenAskOwner } from "../../api/types";
import { askUrgency, urgencyAccent, urgencyMarks } from "../../components/list/urgency-words";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { dsCardFrame, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { type ApprovalFootPress, AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_APPROVAL_WORDS, ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import { markdownText } from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { usePaneHoldsFoot } from "../ask-body/held-foot";
import type { AskBlockSlots } from "../doc/typed-block-drawing";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { type QuoteRef, quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type AskCardHead, AskFrameHead } from "./AskFrameHead";
import { AskThread, askUploadOwner } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { keepAnswerPlace } from "./answer-place";
import type { OwnedAsk } from "./ask-name";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import type { DocumentFailure } from "./PaneDocument";
import { PANE_FILL, PaneCardColumn, usePaneScroll } from "./pane-scroll";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useAskAnswerForm } from "./useAskAnswerForm";
import { useAskSnoozeState } from "./useAskSnooze";

export type { AskCardHead } from "./AskFrameHead";

export const ASK_CARD_FRAME = `relative w-full rounded-lg border ${dsCardFrame}`;

interface DecisionDocument {
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card holds as its own content
  readonly drawn: ReactNode;
  readonly slots: AskBlockSlots | undefined;
}

export interface AskCardProps {
  artifactSlug?: string;
  ask: OwnedAsk & Partial<Pick<InboxRow, "snoozed_until">>;
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  variant?: "compact" | "full";
  frame?: AskFrame;
  head?: AskCardHead;
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  decisionDocument?: DecisionDocument;
  documentFailure?: DocumentFailure;
  // biome-ignore lint/plugin/free-element-prop: the tabs, the version and the document of an approval, which the Inbox draws and the card places below the conversation
  documents?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: Approve and Request changes, which the Inbox draws and the card holds at its foot
  approvalFoot?: (foot: { held: boolean; note: () => string }) => ReactNode;
  approvalNamesVersion?: boolean;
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
  children?: ReactNode;
}

export const AskCard = memo(function AskCard({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
  head,
  approvalState,
  approvalAwaits,
  decisionDocument,
  documentFailure,
  documents,
  approvalFoot,
  approvalNamesVersion = false,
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
  children,
}: AskCardProps): ReactNode {
  const [nearScreen, nearRef] = useQueriesOnScreen([askThreadQuery(ask.id).queryKey]);
  const blockSlots = decisionDocument?.slots;
  const awaitsBlock = decisionDocument !== undefined && blockSlots === undefined;
  const form = useAskAnswerForm({
    ask,
    findingsSend: approvalFoot === undefined ? undefined : ASK_APPROVAL_WORDS.send_changes,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    onAnswered,
    onChangeEnd,
    readThread: nearScreen && !awaitsBlock,
    takeInitialChangeFocus,
  });
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  const [referencesOpen, setReferencesOpen] = useState(false);
  const referencesPanelId = useId();
  const outline = frame === "outline";
  const inBlock = frame === "block" || outline;
  const inset = frame === "inset";
  const askOwner = ask.document ?? owner;
  const reference = itemRoute("ask", displayedAsk, askOwner);
  const uploadOwner = askUploadOwner(displayedAsk, askOwner);
  const snoozeState = useAskSnoozeState(
    ask.id,
    head?.actions?.snoozes === true && completed === null && displayedAsk.state === "open",
    ask.snoozed_until
  );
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
        framed={head !== undefined}
        thread={threadQuery}
        threadOn={threadOn}
        unread={unreadReplies}
        uploadOwner={uploadOwner}
      />
    );
  // jscpd:ignore-end
  const threadInBody = completed === null || documents !== undefined;
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );
  const editHistory =
    completed === null && displayedAsk.rewrite?.state !== "rewritten" ? (
      <AskEditHistory ask={displayedAsk} edits={edits} renderText={markdownText} />
    ) : null;
  const body = (
    <AskBody
      agentNames="live"
      answerFirst={answerFirst}
      artifactSlug={artifactSlug}
      ask={ask}
      approvalAwaits={approvalAwaits}
      approvalState={approvalState}
      blockEnd={
        blockSlots === undefined ? undefined : (
          <>
            {readNotice}
            {editHistory}
            {referencedByNode}
          </>
        )
      }
      blockSlots={blockSlots}
      documents={documents}
      approvalFoot={approvalFoot}
      approvalNamesVersion={approvalNamesVersion}
      holdsFoot={
        paneHoldsFoot &&
        head !== undefined &&
        completed === null &&
        (displayedAsk.state === "open" || form.changing || form.answerOut)
      }
      documentLink={documentLink}
      form={form}
      frame={frame}
      framed={head !== undefined}
      kindWords={false}
      markRecord={answerIsNewest ? markNewest : undefined}
      onAnswered={onAnswered}
      owner={askOwner}
      quote={{ answer: answerQuoteKey, record: settledRef }}
      renderText={markdownText}
      rewrite={rewriteAsk}
      showHighUrgency={showHighUrgency}
      /** In the outline the rows under the question are the thread, so the card draws none of it:
          open or answered, the words of a reply stand once, in their own row. */
      thread={threadInBody && !outline ? threadNode : undefined}
    />
  );

  if (head === undefined) {
    if (completed !== null) {
      return outline ? (
        <>
          {body}
          {readNotice}
          {children}
        </>
      ) : (
        <>
          {questionReads}
          {body}
          {readNotice}
          {referencedByNode}
          {threadInBody ? null : threadNode}
          {children}
        </>
      );
    }
    return (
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
          tabIndex={
            article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined
          }
        >
          {questionReads}
          {body}
          {readNotice}
          {editHistory}
          {referencedByNode}
          {children}
        </article>
        {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
      </>
    );
  }

  const content =
    decisionDocument !== undefined ? (
      <>
        <div data-ask-documents="">{decisionDocument.drawn}</div>
        {blockSlots === undefined ? null : (
          <>
            {questionReads}
            {body}
            {threadInBody ? null : threadNode}
            {children}
          </>
        )}
      </>
    ) : (
      <>
        {documentFailure === undefined ? null : (
          <div className="mb-3 max-md:mb-5">
            <QueryError
              message={documentFailure.reason}
              onRetry={documentFailure.retry}
              retrying={documentFailure.retrying}
            />
          </div>
        )}
        {questionReads}
        {body}
        {readNotice}
        {editHistory}
        {threadInBody ? null : threadNode}
        {referencedByNode}
        {children}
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
                ? `${ASK_CARD_FRAME} ${PANE_FILL}`
                : ASK_CARD_FRAME
        }
        data-ask-card={displayedAsk.id}
        data-ask-options-pending={awaitsBlock ? "" : undefined}
        data-testid={completed === null ? `ask-${displayedAsk.id}` : undefined}
        ref={setArticle}
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {inBlock || inset ? (
          content
        ) : scrolls ? (
          <PaneCardColumn pane={pane}>{framedContent}</PaneCardColumn>
        ) : (
          framedContent
        )}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
});
