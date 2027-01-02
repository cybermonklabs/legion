import type { AskRead, InboxRow, OpenAskOwner } from "@legion/contracts";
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
import { askUrgency, urgencyAccent, urgencyMarks } from "../../components/list/urgency-words";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { QueryError } from "../../components/QueryError";
import { useTooltips } from "../../components/tooltips";
import { useQueriesOnScreen } from "../../hooks/useQueriesOnScreen";
import { useSending } from "../../hooks/useSending";
import { dsCardFrame, pageHairBorder, pagePaperBg } from "../../theme/classes";
import { card } from "../../theme/shell-classes";
import { type ApprovalFootPress, AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_APPROVAL_WORDS, ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import { markdownText } from "../ask-body/ask-text";
import { type AskAnswered, getAskThread, rewriteAsk } from "../ask-body/ask-writes";
import { BlockQuestionSlot } from "../ask-body/block-question";
import { usePaneHoldsFoot } from "../ask-body/held-foot";
import { QuestionScroll } from "../ask-body/question-scroll";
import type { AskBlockSlots } from "../doc/typed-block-drawing";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { type QuoteRef, quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { composerFirst } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, newestAskWrite, useMarkThreadRead } from "../threads/useMarkThreadRead";
import type { AskCardHeadFrameComponent } from "./AskCardHeadFrame";
import type { AskCardHead } from "./AskFrameHead";
import { AskThread, askUploadOwner } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import { keepAnswerPlace } from "./answer-place";
import type { OwnedAsk } from "./ask-name";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { PANE_FILL, usePaneScroll } from "./pane-scroll";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useAskAnswerForm } from "./useAskAnswerForm";
import type { VersionsRead } from "./version-hold";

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

export type { AskCardHead } from "./AskFrameHead";

export const ASK_CARD_FRAME = `relative w-full rounded-lg border ${dsCardFrame}`;

export interface DocumentFailure {
  readonly error: unknown;
  readonly reason: string;
  readonly retry: () => void;
  readonly retrying: boolean;
}

interface DecisionDocument {
  // biome-ignore lint/plugin/free-element-prop: the document of a decision, which the Inbox's PaneDocument draws and the card holds as its own content
  readonly drawn: ReactNode;
  readonly slots: AskBlockSlots | undefined;
}

interface AskCardParts {
  artifactSlug?: string;
  ask: OwnedAsk & Partial<Pick<InboxRow, "snoozed_until">>;
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  variant?: "compact" | "full";
  frame?: AskFrame;
  // biome-ignore lint/plugin/free-element-prop: the approval's state lines, which the Inbox draws from its own row and hands to the card
  approvalState?: ReactNode;
  approvalAwaits?: boolean;
  decisionDocument?: DecisionDocument;
  documentFailure?: DocumentFailure;
  // biome-ignore lint/plugin/free-element-prop: the tabs, the version and the document of an approval, which the Inbox draws and the card places below the conversation
  documents?: ReactNode;
  // biome-ignore lint/plugin/free-element-prop: Approve and Request changes, which the Inbox draws and the card holds at its foot
  approvalFoot?: (foot: ApprovalFootPress) => ReactNode;
  approvalRead?: VersionsRead | undefined;
  getAskThread?: (id: string) => Promise<AskRead>;
  initialThread?: AskRead;
  initialThreadUpdatedAt?: number;
  listedThread?: AskRead;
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

export type AskCardProps = AskCardParts &
  (
    | { head?: undefined; headFrame?: undefined }
    | { head: AskCardHead | undefined; headFrame: AskCardHeadFrameComponent }
  );

const HEAD_HELD =
  "[&_[data-ask-card-head]:not(:focus-within)]:pointer-events-none [&_[data-ask-card-head]:not(:focus-within)]:opacity-0";

export const AskCard = memo(function AskCard({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
  head,
  headFrame: HeadFrame,
  approvalState,
  approvalAwaits,
  decisionDocument,
  documentFailure,
  documents,
  approvalFoot,
  approvalRead,
  getAskThread: getThread = getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  listedThread,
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
  const [bodyDrawn, setBodyDrawn] = useState(false);
  if (!awaitsBlock && !bodyDrawn) setBodyDrawn(true);
  const form = useAskAnswerForm({
    ask,
    findingsSend: approvalFoot === undefined ? undefined : ASK_APPROVAL_WORDS.send_changes,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    listedThread,
    onAnswered,
    onChangeEnd,
    readThread: nearScreen && !awaitsBlock,
    takeInitialChangeFocus,
    versionsRead: approvalFoot === undefined ? undefined : approvalRead,
  });
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  const [referencesOpen, setReferencesOpen] = useState(false);
  const referencesPanelId = useId();
  const outline = frame === "outline";
  const inBlock = frame === "block" || outline;
  const inset = frame === "inset";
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
  const newestWrite = newestAskWrite(completed, threadQuery.data?.replies ?? []);
  const answerIsNewest = newestWrite?.kind === "answer";
  const threadRead = useMarkThreadRead({
    enabled: markRead,
    newestShownAt: newestWrite?.at,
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
      <div className={completed !== null && head !== undefined ? "mt-8" : "mt-3"}>
        <ReferencedByToggle
          controls={referencesPanelId}
          count={referencedByCount}
          expanded={referencesOpen}
          look={head === undefined ? "link" : "quiet"}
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
      awaitsBlock={awaitsBlock}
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
      holdsFoot={paneHoldsFoot && head !== undefined && completed === null}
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
      thread={threadInBody && !outline ? threadNode : undefined}
    />
  );

  if (head === undefined || HeadFrame === undefined) {
    const completedCard = outline ? (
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
          tabIndex={
            article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined
          }
        >
          {questionReads}
          {body}
          {readNotice}
          {outline ? null : editHistory}
          {outline ? null : referencedByNode}
          {children}
        </article>
        {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
      </>
    );
    const unframed = completed === null ? openCard : completedCard;
    if (!inBlock) return unframed;
    const questionSlot =
      completed === null && displayedAsk.state === "open"
        ? (blockQuestionSlot?.slot ?? null)
        : null;
    return (
      <DecisionQuestionPlace key={displayedAsk.id} slot={questionSlot}>
        {unframed}
      </DecisionQuestionPlace>
    );
  }

  const inDocument = decisionDocument !== undefined;
  const content = (
    <>
      {documentFailure === undefined ? null : (
        <div className="mb-3 max-md:mb-4">
          <QueryError
            error={documentFailure.error}
            message={documentFailure.reason}
            onRetry={documentFailure.retry}
            retrying={documentFailure.retrying}
          />
        </div>
      )}
      {inDocument ? <div data-ask-documents="">{decisionDocument.drawn}</div> : null}
      <BlockQuestionSlot.Provider
        value={blockSlots === undefined ? blockQuestionSlot : (blockSlots.question ?? null)}
      >
        {awaitsBlock ? null : questionReads}
        {awaitsBlock && !bodyDrawn ? null : body}
        {inDocument ? null : readNotice}
        {inDocument ? null : editHistory}
        {awaitsBlock || threadInBody ? null : threadNode}
        {inDocument ? null : referencedByNode}
        {awaitsBlock ? null : children}
      </BlockQuestionSlot.Provider>
    </>
  );

  return (
    <>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomAbove} /> : null}
      <article
        aria-label={`${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`}
        className={`${
          inBlock
            ? "relative mt-3"
            : inset
              ? "relative"
              : scrolls
                ? `${ASK_CARD_FRAME} ${PANE_FILL}`
                : ASK_CARD_FRAME
        }${dense && !bodyDrawn ? ` ${HEAD_HELD}` : ""}`}
        data-ask-card={displayedAsk.id}
        data-ask-options-pending={awaitsBlock ? "" : undefined}
        data-testid={completed === null ? `ask-${displayedAsk.id}` : undefined}
        ref={setArticle}
        tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
      >
        {inBlock || inset ? (
          content
        ) : (
          <HeadFrame
            ask={{ ...ask, ...currentAsk }}
            bodyClassName={`px-4 max-md:px-3 ${
              dense
                ? "pt-2 pb-3"
                : variant === "compact"
                  ? "pt-3 pb-3"
                  : "pt-3 pb-4 pointer-coarse:pt-2"
            }`}
            head={head}
            owner={askOwner}
            pane={pane}
            reference={reference}
            snooze={{
              askId: ask.id,
              on:
                head.actions?.snoozes === true &&
                completed === null &&
                displayedAsk.state === "open",
              until: ask.snoozed_until,
            }}
          >
            {content}
          </HeadFrame>
        )}
      </article>
      {keepsAnswer ? <div aria-hidden="true" ref={setRoomBelow} /> : null}
    </>
  );
});
