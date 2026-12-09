import type { MutationKey } from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useMemo, useState } from "react";

import type { DeclineAskInput, ReplyPageQuery, WriteBounds } from "../../api/client";
import type {
  AnswerAskInput,
  Ask,
  AskRead,
  Comment,
  CommentWithTrees,
  CreateCommentInput,
  OpenAskOwner,
} from "../../api/types";
import { QueryError } from "../../components/QueryError";
import { usePageWords, useTooltips } from "../../components/tooltips";
import { useSending } from "../../hooks/useSending";
import { compareTimestamps } from "../../lib/timestamps";
import { dsCardFrame } from "../../theme/classes";
import { AskBody, answerTakesQuote } from "../ask-body/AskBody";
import { AskEditHistory, type AskFrame } from "../ask-body/AskCompletionCard";
import { ASK_CARD_WORDS, ASK_SHARED_WORDS } from "../ask-body/ask-body-words";
import { markdownText } from "../ask-body/ask-text";
import {
  type AskAnswered,
  answerAsk,
  createReply,
  declineAsk,
  getAskThread,
  rewriteAsk,
} from "../ask-body/ask-writes";
import type { PictureRuns } from "../refs/DispatchPicture";
import { ReferencedBy, ReferencedByToggle } from "../refs/ReferencedBy";
import { type ReferenceStyle, ReferenceStyleContext } from "../refs/reference-style";
import { buildDispatchReference, type DocumentOwner, itemRoute } from "../refs/routes";
import { quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { useEarlierReplyPages } from "../threads/reply-pages";
import { useThreadOrder } from "../threads/thread-order";
import { askRepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { type AskCardHead, AskFrameHead } from "./AskFrameHead";
import { AskRecipients } from "./AskRecipients";
import { AskThread, type AskThreadEarlier, askUploadOwner } from "./AskThread";
import { AskThreadDisclosure } from "./AskThreadDisclosure";
import type { OwnedAsk } from "./ask-name";
import { askUrgency } from "./ask-urgency";
import { INBOX_NOT_REFRESHED } from "./inbox-read-back";
import { ReadingViewSlotsContext } from "./reading-view-slots";
import { useAskAnswerForm } from "./useAskAnswerForm";

export type { AskCardHead } from "./AskFrameHead";

/** The card's frame: the whole width of its column, its border and its ground. A thread's card
 *  in the reading column stands in the same frame (`ThreadPane`'s `ThreadPaneCard`). */
export const ASK_CARD_FRAME = `relative w-full rounded-lg border ${dsCardFrame}`;

export interface AskCardProps {
  artifactSlug?: string;
  ask: OwnedAsk;
  /** The project document that owns an ask whose read lacks `document` (only Inbox rows carry
   *  it), so the card can still name the ask's `dispatch://` reference. */
  owner?: DocumentOwner;
  thread?: "inline" | "collapsed";
  /** `compact` (the margin, a decision block and the Conversation) takes tighter padding.
   *  Nothing else depends on the variant: the answer box stands in place in both. */
  variant?: "compact" | "full";
  /** `card` (the default) draws the card: its frame with its head, the question, and the link to
   *  a block ask's document. `block` is the card hosted inside its own decision block
   *  (`features/doc/AskBlockCard.tsx`): the block shell already draws the frame, the editor
   *  shows the question, the block names its kind, and the block is the link's target, so the
   *  card renders only what the block lacks — who asked and when, the exchange, and the composer
   *  or the record. */
  frame?: AskFrame;
  /** What the frame's head draws beside the kind and the urgency (`AskFrameHead`): the Inbox's
   *  hosts draw the issue's line and its controls; every other host draws the head without them,
   *  since the page it stands on names the issue already. */
  head?: AskCardHead;
  answerAsk?: (id: string, input: AnswerAskInput, bounds: WriteBounds) => Promise<Ask>;
  declineAsk?: (id: string, input: DeclineAskInput, bounds: WriteBounds) => Promise<Ask>;
  /** Reply-thread fetch/write seams for tests; default to the real API. */
  getAskThread?: (id: string, page?: ReplyPageQuery) => Promise<AskRead>;
  /** Data the Inbox response already hydrated for the first card render. */
  initialThread?: AskRead;
  /** Timestamp of the Inbox snapshot that supplied initialThread. */
  initialThreadUpdatedAt?: number;
  /** The options the card's answer form opens with picked, by their labels
   *  (`useAskAnswerForm`'s `initiallySelected`): the new issue page's row hands on a pick the
   *  reader made on the row before Answer opened the card. */
  initialSelected?: readonly string[];
  createReply?: (
    issueKey: string,
    input: CreateCommentInput,
    bounds: WriteBounds
  ) => Promise<Comment>;
  /** Whether an approval ask's label also links its document and version. Default `true`: the
   *  Inbox, the drawer and the Conversation name it. The margin passes `false` — the reader is
   *  already on that document, so the link would point at the page under it. */
  documentLink?: boolean;
  /** Called once the server has recorded the reader's answer from this card. */
  onAnswered?: AskAnswered;
  /** Called when this card's change form closes, saved, cancelled or refused. */
  onChangeClosed?: () => void;
  /** `change` opens the seeded form when the viewer may replace the current answer. */
  mode?: "answer" | "change";
  /** The pressed row's one chance to give its focus to the form opened in `change` mode. */
  takeInitialChangeFocus?: () => boolean;
  /** Marks the ask's thread read through the shared thread read mark (`useMarkThreadRead`) once
   *  its newest write (the newest reply, or an answer given after every reply) has been on
   *  screen. Set only on the ask's own pages - its Conversation turn, its margin card, its
   *  decision block - so the Inbox, its drawer and the Answers page start no unread-set reads. */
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
  /** The approval's state, which stands under the question and over the approval it follows
   *  (the design's Part 2, 9.6 row 2): the Inbox's reading column draws it for an approval
   *  request, and no other host draws one. */
  approvalState?: ReactNode;
  /** Whether a document of an approval request still waits on the reader's review
   *  (`ask-body/AskBody.tsx`'s `approvalAwaits`): the card answers the request itself only
   *  while one does, since the state above carries those controls once none waits. */
  approvalAwaits?: boolean;
  /** The document the card holds inside it, between the question and the thread: an approval's
   *  panel with its tabs, its version control and its marking line, and a block ask's document
   *  opened at its block (`ReadingPane.tsx`; the design's Part 2, 9.6 row 3). */
  documentPanel?: ReactNode;
  /** The test id on the question's own words (`AskBodyProps.questionTestId`): the Inbox's
   *  reading column marks an approval request's question. */
  questionTestId?: string;
  /** How a run of pictures stands in the ask's words - its question, open, answered or
   *  resolved, and its replies (`MarkdownBody`'s `pictureRuns`): each under the last where
   *  unset, as every host of today draws it, or `side-by-side`, in rows, which Threads' opened
   *  record alone hands (dispatch://INFRA-6935, content REC-19 and O2). The inline thread takes
   *  it; the collapsed one draws its replies as ever. */
  pictureRuns?: PictureRuns;
  /** Threads' full references. The default preserves every other host's compact references. */
  referenceStyle?: ReferenceStyle;
  /** Done's record of the reader's answers and replies on the ask (`DoneRecord.tsx`; the panels
   *  design, 6.5), drawn between the question and the thread in every state of the card. With it
   *  the card draws neither its own Change answer nor its earlier answers' fold, which the
   *  record holds. Every other host draws none. */
  record?: ReactNode;
  /** The page the card's thread reads its replies in (dispatch://INFRA-6935, S10; the
   *  architect's ruling dispatch://INFRA-6935/comment/93ab8745-d00b-4586-94f0-44693e6985f2):
   *  unset, the card reads every reply, as every host of today reads it; set, it reads the newest
   *  `repliesPage` of them, its fold names every earlier reply, read or not, and each press of the
   *  control over the replies not yet read reads `repliesPage` more. Threads' opened record alone
   *  sets it, to 200 (`threads/reply-pages.ts`). */
  repliesPage?: number;
}

/**
 * One ask on every surface, in the design the owner reviewed (dispatch://INFRA-6758; the
 * design's Parts 2 to 5): a frame in the card grey inside a hairline rule, whose head carries the
 * kind, the urgency word, the issue's priority beside it and, in the Inbox, the issue as one unit
 * and the Inbox's controls (`AskFrameHead`); under it the ask body (`ask-body/AskBody.tsx`): who
 * asked, the question, its options, then the thread with the box the reader answers in standing
 * next to its newest reply, in both thread orders (c-fixes row 12). A settled ask keeps the
 * frame and its head, with its record in place of the answer box, so a question that closes
 * under the reader stays the card it was. The head replaces the urgency tab over the card's edge
 * and the coloured edge, and the copy handles that stood on a line of their own are in its "⋯"
 * menu.
 *
 * An approval request and a question written in a document's block hold that document inside the
 * card, between the question and the thread (`documentPanel`), with the approval's state over it
 * (`approvalState`): the Inbox's reading column draws both (`ReadingPane.tsx`; the design's Part
 * 2, 9.6).
 *
 * In the Inbox's phone reading view the card draws the same head as one 36 px line, so the
 * priority and Snooze stand where they stand at every other width (the owner's finding of
 * 2026-11-30 16:03Z, c-fixes row 15); the strip over the card carries the issue, the card's own
 * "⋯" holds Assign to me, and the view's More the pane's copy handles.
 *
 * It also holds the form that holds the ask's state (`useAskAnswerForm`), which reads the ask's
 * thread.
 */
export function AskCard(props: AskCardProps): ReactNode {
  return (
    <ReferenceStyleContext.Provider value={props.referenceStyle ?? "compact"}>
      <AskCardContent {...props} />
    </ReferenceStyleContext.Provider>
  );
}

function AskCardContent({
  artifactSlug,
  ask,
  owner,
  thread = "inline",
  variant = "full",
  frame = "card",
  head = { issueLine: false },
  answerAsk: answer = answerAsk,
  createReply: reply = createReply,
  declineAsk: decline = declineAsk,
  getAskThread: getThread = getAskThread,
  initialThread,
  initialThreadUpdatedAt,
  initialSelected,
  documentLink = true,
  onAnswered,
  onChangeClosed,
  mode = "answer",
  takeInitialChangeFocus,
  markRead = false,
  unread,
  currentReplyId,
  threadOn,
  approvalState,
  approvalAwaits,
  documentPanel,
  questionTestId,
  pictureRuns,
  record,
  repliesPage,
}: AskCardProps): ReactNode {
  const form = useAskAnswerForm({
    answer,
    ask,
    createReply: reply,
    getAskThread: getThread,
    initialThread,
    initialThreadUpdatedAt,
    initiallyChanging: mode === "change",
    initiallySelected: initialSelected,
    onAnswered,
    onChangeClosed,
    repliesPage,
    takeInitialChangeFocus,
  });
  const { completed, displayedAsk, edits, questionReads, threadQuery } = form;
  // The earlier pages of a paged thread, each read on the reader's press, none without
  // `repliesPage` (`useEarlierReplyPages` reads nothing without a first page).
  const pages = useEarlierReplyPages<CommentWithTrees>(
    repliesPage === undefined ? undefined : threadQuery.data,
    (before) => ({
      queryFn: () => getThread(ask.id, { replies_before: before, replies_limit: repliesPage }),
      queryKey: ["ask-thread", ask.id, "replies", repliesPage, before],
      staleTime: Number.POSITIVE_INFINITY,
    })
  );
  const earlier: AskThreadEarlier | undefined =
    repliesPage === undefined
      ? undefined
      : {
          count: pages.remaining,
          onRead: pages.read,
          reading: pages.reading,
          replies: pages.replies,
        };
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
  const urgency = askUrgency(displayedAsk.urgency);
  // In a phone's reading view the strip above the card carries the item's title, and Open page
  // and the copy handles stand in its More panel, so the card takes the tighter padding of that
  // width.
  const dense = useContext(ReadingViewSlotsContext) !== null;
  // The card's children - its options, its record, Decline to answer and the approval it
  // follows - take the page's colours wherever the card is drawn inside `NoTooltips` (the new
  // issue page's rows, `issue-page/AskRowCard.tsx`), and `main`'s everywhere else: no host of
  // the card hands a palette, so the card reads the one the surface it stands on is drawn in.
  const palette = useTooltips() ? "main" : "page";
  // Inside `NoTooltips` the card stands on the issue page, whose reader of words takes each
  // text by its mark - the page's own words, or a value somebody wrote (R21,
  // `issue-page/page-structure.ts`). The body marks what it draws with that page's two marks,
  // as Dashboard's other parts do, and with none on every other surface. The card reads them
  // from the surface, as it reads the palette: no host hands them.
  const marks = usePageWords() ?? undefined;
  const [article, setArticle] = useState<HTMLElement | null>(null);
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
  const firstReplies = threadQuery.data?.replies;
  const newestReply = (firstReplies ?? []).at(-1);
  const recordedAnswer = completed?.state === "answered" ? completed.answer : null;
  const answerIsNewest =
    recordedAnswer !== null &&
    (newestReply === undefined || compareTimestamps(recordedAnswer.at, newestReply.created_at) > 0);
  // Every reply the card holds, the earlier pages' first: one list while those pages' arrays stay
  // the same, so the mark's own memo of it holds.
  const earlierReplies = earlier?.replies;
  const writes = useMemo(
    () =>
      earlierReplies === undefined
        ? (firstReplies ?? undefined)
        : [...earlierReplies, ...(firstReplies ?? [])],
    [earlierReplies, firstReplies]
  );
  // The mark the card makes, and with it which of the replies on screen are still unread: an
  // unread reply is never folded away. A card that marks nothing read reads nothing, so it takes
  // what its host passes, and folds by count alone where the host passes none.
  const threadRead = useMarkThreadRead({
    enabled: markRead,
    newestShownAt: answerIsNewest ? recordedAnswer?.at : newestReply?.created_at,
    owner: askRepliesOwner(displayedAsk),
    threadId: displayedAsk.id,
    writes,
  });
  const markNewest = threadRead.ref;
  const unreadReplies = unread ?? threadRead.unread;
  // The one order every thread reads in, the reader's own (`threads/thread-order.ts`). The
  // thread's head changes it through this same instance, so the card redraws at once.
  const [threadOrder, setThreadOrder] = useThreadOrder();
  // "Referenced by (N)" stands in one place on every ask: under the controls, 16 px under them as
  // every control under them stands, so each 44 px target is its own under a finger (the design's
  // Part 2, 9.2 row 11). An open ask's controls are its answer's, under its thread; a settled
  // ask's are its reply box's, under its thread too, where it stood over the replies and read as
  // their heading.
  const referencedByNode =
    reference === undefined || referencedByCount === 0 ? null : (
      <div className="mt-4">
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
  // The existing Reaches control stays at the left of the box's control line.
  const recipients = (
    <AskRecipients
      askId={displayedAsk.id}
      claimant={threadQuery.data?.claimant ?? null}
      followers={threadQuery.data?.followers ?? []}
      owner={displayedAsk}
      route={threadQuery.data?.route ?? null}
      routeHolder={threadQuery.data?.route_holder ?? null}
      routeStatus={threadQuery.data?.route_status ?? null}
    />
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
  const threadQuote = {
    key: replyQuoteKey,
    ref: completed === null ? openThreadQuoteRef : answeredQuoteRef,
  };
  // The two mounts share no spread, because the composer census reads each mount's address
  // props as they are written here (`__tests__/composer-census`).
  // jscpd:ignore-start: the composer census reads each mount's props as they are written
  const threadWithBox = (box: ReactNode, controls: ReactNode): ReactNode =>
    thread === "collapsed" ? (
      // The collapsed thread keeps the space the card's body gave it, which the inline thread
      // now carries itself (`AskThread`'s own `mt-4`, so its pinned foot spans the card).
      <div className="mt-4">
        <AskThreadDisclosure
          answerBox={box}
          answerControls={controls}
          ask={currentAsk}
          createReply={reply}
          currentReplyId={currentReplyId}
          markNewest={answerIsNewest ? undefined : markNewest}
          onOrderChange={setThreadOrder}
          order={threadOrder}
          owner={askOwner}
          quote={threadQuote}
          thread={threadQuery}
          unread={unreadReplies}
          uploadOwner={uploadOwner}
        />
      </div>
    ) : (
      <AskThread
        answerBox={box}
        answerControls={controls}
        ask={currentAsk}
        createReply={reply}
        currentReplyId={currentReplyId}
        earlier={earlier}
        markNewest={answerIsNewest ? undefined : markNewest}
        onOrderChange={setThreadOrder}
        order={threadOrder}
        owner={askOwner}
        pictureRuns={pictureRuns}
        // The card that holds a document pins what answers it at the foot of its column, so a
        // reader at the top of a long document reaches it without scrolling (the design's Part
        // 4, 9.6 row 4): with no reply the box and the controls, with replies the jump to them.
        pinAnswer={documentPanel !== undefined}
        recipients={recipients}
        quote={threadQuote}
        thread={threadQuery}
        threadOn={threadOn}
        unread={unreadReplies}
        uploadOwner={uploadOwner}
      />
    );
  // jscpd:ignore-end
  const threadNode = threadWithBox(undefined, undefined);
  const body = (
    <AskBody
      agentNames="live"
      approvalAwaits={approvalAwaits}
      approvalState={approvalState}
      artifactSlug={artifactSlug}
      ask={ask}
      decline={decline}
      documentLink={documentLink}
      documentPanel={documentPanel}
      form={form}
      frame={frame}
      framed
      kindWords={false}
      markRecord={answerIsNewest ? markNewest : undefined}
      marks={marks}
      onAnswered={onAnswered}
      owner={askOwner}
      palette={palette}
      pictureRuns={pictureRuns}
      questionTestId={questionTestId}
      recipients={recipients}
      record={record}
      quote={{ answer: answerQuoteKey, record: answeredQuoteRef }}
      renderText={markdownText}
      rewrite={rewriteAsk}
      threadWithBox={completed === null ? threadWithBox : undefined}
    />
  );
  const readNotice =
    form.unsettled === undefined ? null : (
      <QueryError message={`${INBOX_NOT_REFRESHED} ${form.unsettled}.`} />
    );

  // The card draws its thread in one place in both thread orders: the body hands the box to the
  // thread (`threadWithBox`), and a pick of order moves the box and the fold between the
  // thread's own ends (`AskThread`'s three slots), never the thread past the answer. So a pick
  // in the Inbox's View menu draws no thread again and the fold stays as the reader left it
  // (#6626; `AskCard.test.tsx`, "an open ask's thread keeps its fold and its element when the
  // thread order changes").
  const content =
    completed !== null ? (
      <>
        {questionReads}
        {body}
        {readNotice}
        {threadNode}
        {referencedByNode}
      </>
    ) : (
      <>
        {questionReads}
        {body}
        {readNotice}
        {displayedAsk.rewrite?.state === "rewritten" ? null : (
          <AskEditHistory ask={displayedAsk} edits={edits} renderText={markdownText} />
        )}
        {referencedByNode}
      </>
    );

  // A settled ask's record, then its thread and its references under it. Inside its decision
  // block the block's frame stands around them.
  if (completed !== null && inBlock) return content;

  const label = `${ASK_CARD_WORDS.urgency} ${ASK_SHARED_WORDS.urgency[urgency]}`;
  if (inBlock) {
    return (
      <article
        aria-label={label}
        className="relative mt-3"
        data-ask-card={displayedAsk.id}
        data-testid={`ask-${displayedAsk.id}`}
      >
        {content}
        {readNotice}
      </article>
    );
  }

  // The card takes the whole width of the column it stands in, inside that column's own padding,
  // on every surface: no column of the app chooses a width of its own for it (the owner's words
  // of 2026-11-30 19:45Z and 20:04Z; INFRA-6758's architect, Verification v26 row 10, which
  // takes away Part 5's rule 8 for the card). The columns' own widths are dispatch://INFRA-6938's.
  return (
    <article
      aria-label={label}
      className={ASK_CARD_FRAME}
      // The one handle on a card as a whole, carrying the question the card draws: a page-level
      // key that must not fire while the reader is answering an ask (the issue page's priority
      // digits, beside this card's own options) matches the bare attribute, and the Inbox's
      // answer keys find the selected question's own card by its value (`answerHand` in
      // `Inbox.tsx`). Neither asks for a test id.
      data-ask-card={displayedAsk.id}
      data-testid={completed === null ? `ask-${displayedAsk.id}` : undefined}
      ref={setArticle}
      tabIndex={article !== null && article.closest("[data-inbox-row]") === null ? -1 : undefined}
    >
      {/* The head stands over the question at every width, the phone's reading view included:
          there it is one 36 px line of controls, with the issue in the strip over the card and
          Assign to me in the card's own "⋯" (`AskFrameHead`; c-fixes row 15, Verification
          v25). It names the state of a settled ask (CR-1), so it reads the state of the
          thread's own ask, which a question answered or closed under the reader carries before
          the host's row does. */}
      <AskFrameHead ask={{ ...ask, ...currentAsk }} head={head} reference={reference} />
      {/* In the phone's reading view the body starts 8 px under the head's foot, so the item's
          words stand within the 92 px the 44 px strip and the 36 px head line leave above them
          (c-fixes row 1 at 390 px, `inbox-phone.e2e.ts`; Verification v25).

          The body's side padding is the head's own at each width - 16 px from 768 px up, 12 px
          below it - so the head's words and the body's stand on one content edge whatever
          shape the card is drawn in (`AskFrameHead`'s `px-4 max-md:px-3`; the design's Part 5,
          21.2 rule 1; the triage's item 33, which read a compact card's body 4 px inside its
          head). That padding is handed on as `--ask-card-pad`: the pinned answer's ground
          paints across it (`AskThread.tsx`'s `pinnedBlock`), and a ground wider than the
          padding reaches past the card and makes the column it stands in scroll sideways -
          4 px of it at the reading view's wider windows, where the body was `px-3` under a
          `px-4` head (c-fixes row 26 at 1022 px). One pair of values says both. */}
      <div
        className={`px-4 max-md:px-3 [--ask-card-pad:16px] max-md:[--ask-card-pad:12px] ${
          dense ? "pt-2 pb-3" : variant === "compact" ? "pt-3 pb-3" : "pt-3 pb-4"
        }`}
      >
        {content}
      </div>
    </article>
  );
}
