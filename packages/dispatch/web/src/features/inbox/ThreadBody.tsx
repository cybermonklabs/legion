import type {
  Actor,
  Artifact,
  CommentWithTrees,
  DisplayTree,
  MyReplyAgentRow,
  MyReplyRow,
  MyReplyThreadRow,
  OpenAskOwner,
} from "@legion/contracts";
import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import {
  type QueryClient,
  type UseQueryResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  type ComponentProps,
  createContext,
  lazy,
  memo,
  type ReactNode,
  Suspense,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { issueCheckInQuery, threadRemindersQuery } from "../../api/check-ins";
import { api } from "../../api/client";
import { keepItemRefusals } from "../../api/item-refusals";
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
import { type PageRead, usePageRead } from "../../api/page-error";
import { agentMessagesQuery, askThreadQuery, issueQuery } from "../../api/queries";
=======
import { agentCommentsQuery, issueQuery } from "../../api/queries";
import { useFailedRead } from "../../api/query-client";
import type { AgentComment, AgentCommentRow } from "../../api/read-shapes";
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
import { afterComponents } from "../../components/after-components";
import { dsHeight, dsMinHeight } from "../../components/design-controls";
import { ownStopOf } from "../../components/focus-place";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { usePaintMark } from "../../components/list/paint-mark";
import { PANE_SCROLLER_SELECTOR } from "../../components/list-pane/ReadingView";
import { PageError } from "../../components/PageError";
import { QueryError } from "../../components/QueryError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { stopUnlessPressed, useFocusHandOff } from "../../hooks/useFocusHandOff";
import { useSending } from "../../hooks/useSending";
import { useNearCards } from "../../lib/near-cards";
import { placeInView } from "../../lib/readers-place";
import { compareTimestamps } from "../../lib/timestamps";
import {
  badgePrimary,
  inlineWarningText,
  quoteAccentBorder,
  quoteBodyText,
  textMutedOnCanvas,
  textPrimaryOnSurfaceMuted,
} from "../../theme/classes";
import {
  borderDefault,
  dangerText,
  linkHoverText,
  linkText,
  pageInkText,
  pageQuietText,
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { AgentMessageComposer } from "../agents/AgentMessageComposer";
import { failedSend, withdrawnFromSession } from "../agents/attempts";
import {
  agentReplyTo,
  answeredId,
  rowPosts,
  unreadAgentReplyTo,
} from "../agents/exchange-delivery";
import { useMarkShownRepliesRead } from "../agents/unread";
import type { AskFrame } from "../ask-body/AskCompletionCard";
import { BYLINE_NAME } from "../ask-body/ask-agent";
import { HeldFoot, HeldFootBox, usePaneHoldsFoot } from "../ask-body/held-foot";
import { HeadingQuestion, SUBJECT_HEADING } from "../ask-body/question-heading";
import {
  agentThreadOf,
  type ComposerOwner,
  type ReplyParent,
} from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import {
  acceptedTurnText,
  answeredTurnText,
  deliveryCapabilities,
  failedMentions,
  noDeliveryLine,
} from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { HeldUntilNear } from "../conversation/held-until-near";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { StoredReplies } from "../conversation/reply-delivery";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import { projectArtifactQuery, useProjectArtifact } from "../document/useProjectArtifact";
import { TurnSuggestion } from "../margin/SuggestionDiff";
import { AgentName, Avatar } from "../refs/AgentName";
import { type AgentRow, registeredAgent, useAgentStates } from "../refs/agent-registry";
import { agentsQuery } from "../refs/agent-registry-data";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildAgentLivePath, type ProjectDocumentRoute } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { ReadTogether } from "../refs/reference-reads-together";
import { commentQuery } from "../refs/reference-target";
import { EMPTY_CUT, WHOLE_TEXT } from "../refs/task-comments";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { EarlierReplies } from "../threads/EarlierReplies";
import { FootConversation, FootLineRoom } from "../threads/FootConversation";
import { quoteInto } from "../threads/quote-reply";
import { RepliesHead } from "../threads/RepliesHead";
import { QuotableText } from "../threads/SelectedWordsBar";
import { unreadWrites, useSteadyThreadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import {
  askRepliesOwner,
  newestAskWrite,
  type RepliesOwner,
  useMarkThreadRead,
} from "../threads/useMarkThreadRead";
import { ReadHoldContext, ReadLandingContext } from "../writes/read-hold";
import { AskCard, type AskCardHead } from "./AskCard";
import { AskCardHeadFrame } from "./AskCardHeadFrame";
import { answerDraft } from "./answer-drafts";
import {
  type CheckInLines,
  checkInLinesByTurn,
  NO_CHECK_IN_LINES,
} from "./check-ins/check-in-lines";
import { type FirstRead, firstRead, firstReadOfItem } from "./first-read";
import { useInboxAskRead, useInboxOpenRead, useInboxOpenResult } from "./inbox-open-timing";
import { INBOX_THREAD_SEND } from "./inbox-row";
import { rowApprovalGate, threadDocument, threadOwner } from "./list-row";
import { ListedReadContext } from "./listed-read";
import { PaneCardColumn } from "./pane-card-column";
import { PANE_FILL, usePaneScroll } from "./pane-scroll";
import { ApprovalLines } from "./ReadingPaneHead";
import { replyDraft } from "./reply-drafts";
import { threadMentionFailures } from "./ThreadMentionFailures";
import { ThreadOn } from "./ThreadOn";
import { ThreadLine, threadSubjectSource } from "./ThreadTitle";
import { UnreadDot } from "./UnreadDot";

const CheckInDivider = lazy(() =>
  import("./check-ins/CheckInDivider").then((module) => ({ default: module.CheckInDivider }))
);

const CheckInFoot = lazy(() =>
  import("./check-ins/CheckInFoot").then((module) => ({ default: module.CheckInFoot }))
);

interface TurnNote {
  readonly comment: CommentWithTrees | AgentComment;
  readonly failed: Parameters<typeof threadMentionFailures>[1];
  readonly live: ComponentProps<typeof LiveTurnNote> | undefined;
}

export interface ThreadTurn {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly issue: string | null;
  readonly questionDocument: string | null | undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly tree?: DisplayTree;
  readonly note?: TurnNote;
}

export type TurnActions = (turn: ThreadTurn) => ReactNode;

interface SubjectTurn {
  readonly id: string;
  readonly author: Actor | undefined;
  readonly body: string;
  readonly created_at: undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly piece: boolean;
  readonly source: TextSource | undefined;
  readonly tree: DisplayTree | undefined;
}

type RootTurn = ThreadTurn | SubjectTurn;

function subjectTurn(thread: MyReplyRow): SubjectTurn {
  return {
    author: thread.root_author,
    body: thread.subject,
    created_at: undefined,
    deleted: postDeletion(thread),
    edited: thread.edited_at ?? null,
    id: thread.thread_id,
    piece: thread.subject_piece === true,
    source: threadSubjectSource(thread),
    tree: thread.subject_tree,
  };
}

function isRead(turn: RootTurn): turn is ThreadTurn {
  return turn.created_at !== undefined;
}

function ThreadQuote({ thread }: { thread: MyReplyRow }): ReactNode {
  if (thread.kind === "agent") return null;
  const quote = thread.anchor?.quote;
  if (quote === undefined || quote === "") return null;
  return (
    <blockquote
      className={`mt-2 border-l-2 pl-2 text-sm ${quoteAccentBorder} ${quoteBodyText}`}
      data-inbox-thread-quote=""
    >
      {}
      {quote}
    </blockquote>
  );
}

export const FramedThread = createContext(false);

export const ThreadFrameHead = createContext<ReactNode>(null);

export const ColumnThread = createContext(false);

export const HeadedThread = createContext<MyReplyRow | undefined>(undefined);

export function SubjectHeading(): ReactNode {
  const thread = useContext(HeadedThread);
  return thread === undefined ? null : (
    <h2 className="sr-only" data-inbox-thread-subject="">
      <ThreadLine thread={thread}>{(line) => line ?? thread.subject}</ThreadLine>
    </h2>
  );
}

const STARTS_A_PARAGRAPH = /^\p{L}/u;

function useWordsAreTheSubject(words: string): boolean {
  const thread = useContext(HeadedThread);
  return (
    thread !== undefined && words.trim() === thread.subject && STARTS_A_PARAGRAPH.test(words.trim())
  );
}

function RootWords({
  children,
  className,
  turn,
}: {
  children: ReactNode;
  className: string;
  turn: RootTurn;
}): ReactNode {
  const headed = useContext(HeadedThread) !== undefined;
  const wordsAreTheSubject = useWordsAreTheSubject(turn.body);
  const isHeading = headed && (turn.deleted !== null || wordsAreTheSubject);
  return (
    <div className={`relative ${className}`} {...(isHeading ? SUBJECT_HEADING : undefined)}>
      {isHeading ? null : <SubjectHeading />}
      {children}
    </div>
  );
}

export function HeadedQuestion({
  children,
  question,
  threadId,
}: {
  children: ReactNode;
  question: string | undefined;
  threadId: string;
}): ReactNode {
  const isHeading = useWordsAreTheSubject(question ?? "");
  return (
    <>
      {isHeading ? null : <SubjectHeading />}
      <HeadingQuestion value={isHeading ? threadId : undefined}>{children}</HeadingQuestion>
    </>
  );
}

const ThreadTurnView = memo(function ThreadTurnView({
  elementTiming,
  first,
  place = false,
  root,
  threadOn,
  turn,
  turnActions,
  unread,
}: {
  elementTiming: string | undefined;
  first?: boolean;
  place?: boolean;
  root: boolean;
  threadOn: OpenAskOwner | null;
  turn: RootTurn;
  turnActions: TurnActions | undefined;
  unread: boolean;
}): ReactNode {
  const read = isRead(turn);
  const actions = read ? turnActions?.(turn) : undefined;
  const note = read ? turn.note : undefined;
  const drawnNote = note === undefined ? undefined : <CommentTurnNote {...note} />;
  const whole = read || !turn.piece;
  const framed = useContext(FramedThread);
  const post = (
    <PostBody
      taskComments={whole ? WHOLE_TEXT : EMPTY_CUT}
      deleted={turn.deleted}
      elementTiming={elementTiming}
      markdown={turn.body}
      preservePaintedNodes
      source={
        read
          ? textSourceOf("comment", turn.id, turn.issue, turn.questionDocument, turn.author.kind)
          : turn.source
      }
      surface="inbox-thread-turn"
      tree={turn.tree}
      wholeText={whole}
    />
  );
  const wordsClass = framed ? `col-start-2 mt-1 ${pageInkText}` : textPrimaryOnSurfaceMuted;
  const words = root ? (
    <RootWords className={wordsClass} turn={turn}>
      {post}
    </RootWords>
  ) : (
    <div className={wordsClass}>{post}</div>
  );
  const name = (className?: string): ReactNode =>
    turn.author === undefined ? null : (
      <AgentName actor={turn.author} className={className} inline />
    );
  const facts = (
    <>
      {turn.author === undefined ? null : <ThreadOn owner={threadOn} />}
      {read ? (
        <>
          {" · "}
          <Timestamp at={turn.created_at} />
        </>
      ) : null}
      <EditedMark at={turn.edited} deleted={turn.deleted} />
    </>
  );
  if (framed) {
    return (
      <div
        className="grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2 text-sm"
        data-focus-place={place ? "" : undefined}
        data-inbox-thread-first-unread={first === true ? "" : undefined}
        data-inbox-thread-turn={turn.id}
        data-inbox-thread-unread={unread ? "" : undefined}
      >
        <p
          className={`col-span-2 flex min-h-7 min-w-0 items-center gap-2 text-xs ${pageQuietText}`}
        >
          {turn.author === undefined ? null : <Avatar actor={turn.author} size="small" />}
          <span className="flex min-w-0 items-center whitespace-nowrap" data-reply-byline="">
            {name(BYLINE_NAME)}
            <span className="shrink-0 whitespace-pre">{facts}</span>
          </span>
          {unread ? <UnreadDot /> : null}
          {actions == null ? null : (
            <span
              className="relative ml-auto flex shrink-0 items-center gap-1"
              data-inbox-turn-actions=""
            >
              {actions}
            </span>
          )}
        </p>
        {words}
        <div className="col-start-2">{drawnNote}</div>
      </div>
    );
  }
  return (
    <div
      className={`rounded-lg p-2 text-sm ${surfaceMutedBg}`}
      data-focus-place={place ? "" : undefined}
      data-inbox-thread-first-unread={first === true ? "" : undefined}
      data-inbox-thread-turn={turn.id}
      data-inbox-thread-unread={unread ? "" : undefined}
    >
      <p
        className={`mb-1 flex min-h-4 flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurfaceMuted}`}
      >
        <span>
          {name()}
          {facts}
        </span>
        {unread ? (
          <span
            className={`rounded-full px-2 text-xs font-semibold ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            New
          </span>
        ) : null}
        {actions == null ? null : (
          <span
            className="relative ml-auto flex shrink-0 items-center gap-1"
            data-inbox-turn-actions=""
          >
            {actions}
          </span>
        )}
      </p>
      {words}
      {drawnNote}
    </div>
  );
});

const EARLIER_REPLIES_PER_FRAME = 16;

function ThreadEarlierReplies({
  children,
  folded,
}: {
  children: (turn: ThreadTurn) => ReactNode;
  folded: readonly ThreadTurn[];
}): ReactNode {
  const framed = useContext(FramedThread);
  const [drawn, setDrawn] = useState<number | null>(null);
  const [list, setList] = useState<HTMLDivElement | null>(null);
  const cards = useNearCards(list, {
    attribute: "data-inbox-reply",
    root: list?.closest(PANE_SCROLLER_SELECTOR) ?? null,
  });
  const total = folded.length;
  useEffect(() => {
    if (drawn === null || drawn >= total) return;
    return afterComponents(() => {
      setDrawn((current) =>
        current === drawn ? Math.min(drawn + EARLIER_REPLIES_PER_FRAME, total) : current
      );
    });
  }, [drawn, total]);
  return (
    <EarlierReplies
      count={total}
      framed={framed}
      onToggle={() => setDrawn((current) => (current === null ? 0 : null))}
      open={drawn !== null}
    >
      {(id) => (
        <ReadTogether interactive waiting={false}>
          <div
            aria-busy={(drawn ?? 0) < total}
            className={framed ? "space-y-4" : "space-y-2"}
            id={id}
            ref={setList}
          >
            {folded.slice(0, drawn ?? 0).map((turn) => (
              <HeldUntilNear cards={cards} id={turn.id} key={turn.id}>
                {children(turn)}
              </HeldUntilNear>
            ))}
          </div>
        </ReadTogether>
      )}
    </EarlierReplies>
  );
}

function ReadNote({ children }: { children: ReactNode }): ReactNode {
  const framed = useContext(FramedThread);
  return (
    <div className={framed ? "grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2" : undefined}>
      <div className={framed ? "col-start-2" : undefined}>{children}</div>
    </div>
  );
}

function FirstReadNote({ noun, read }: { noun: string; read: FirstRead }): ReactNode {
  const message = `Could not load this ${noun}.`;
  return (
    <ReadNote>
      {!read.failed ? (
        <LoadingSkeleton label={`Opening the ${noun}`} />
      ) : read.reads.some(({ replaced }) => replaced) ? (
        <PageError message={message} reads={read.reads} />
      ) : (
        <QueryError
          message={message}
          onRetry={() => {
            for (const one of read.reads) void one.refetch();
          }}
          reads={read.reads}
        />
      )}
    </ReadNote>
  );
}

interface StaleRead {
  readonly reads: readonly PageRead[];
  readonly what: string;
}

function ReplyBoxRoom(): ReactNode {
  return (
    <div aria-hidden="true" className="flex flex-col gap-2 pt-1" data-reply-box-room="">
      <div className="h-11" />
      <div className={dsHeight} />
    </div>
  );
}

const BOX_BEFORE_READ = "data-reply-box-before-read";

function ThreadTurns({
  boxBeforeRead = false,
  checkInFoot,
  checkInLines = NO_CHECK_IN_LINES,
  children,
  marked,
  onQuote,
  opening,
  stale,
  openAtFirstUnread,
  replies,
  root,
  thread,
  turnActions,
  unread,
}: {
  boxBeforeRead?: boolean;
  checkInFoot?: ComponentProps<typeof CheckInFoot> | undefined;
  checkInLines?: CheckInLines;
  children?: ReactNode;
  marked?: { readonly id: string | undefined; readonly ref: DwellRef };
  onQuote?: ((blocks: readonly string[]) => void) | undefined;
  opening: FirstRead | undefined;
  stale?: StaleRead | undefined;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: RootTurn;
  thread: MyReplyRow;
  turnActions: TurnActions | undefined;
  unread: ReadonlySet<string>;
}): ReactNode {
  const composer = children ?? null;
  const threadId = thread.thread_id;
  const threadOn = thread.kind === "agent" ? null : threadOwner(thread);
  const framed = useContext(FramedThread);
  const columnThread = useContext(ColumnThread);
  const held = usePaneHoldsFoot() && (framed || columnThread);
  const [order, setOrder] = useThreadOrder();
  const mark = usePaintMark();
  const turns = useRef<HTMLDivElement>(null);
  const firstTurn = () => turns.current?.querySelector<HTMLElement>("[data-inbox-thread-turn]");
  const readNoteLeft = useFocusHandOff((left) => stopUnlessPressed(left, firstTurn()));
  const replyBoxLeft = useFocusHandOff((left) => {
    const turn = left.hasAttribute(BOX_BEFORE_READ) ? firstTurn() : null;
    return turn == null ? undefined : ownStopOf(turn);
  });
  const checkInLeft = useFocusHandOff(() => {
    const pane = turns.current?.closest<HTMLElement>("[data-inbox-thread-card]") ?? turns.current;
    return pane === null ? undefined : ownStopOf(pane);
  });
  const firstUnread = useRef<HTMLDivElement>(null);
  const { composerFirst, folded, shown } = useSteadyThreadLayout(held, threadId, {
    collapse: true,
    order,
    replies,
    unread,
  });
  const openedIn = useRef({ order, threadId });
  if (openedIn.current.threadId !== threadId) openedIn.current = { order, threadId };
  const openAt =
    opening === undefined && openAtFirstUnread && !held && openedIn.current.order === "oldest"
      ? threadId
      : undefined;
  useEffect(() => {
    if (openAt === undefined) return;
    const unreadFrom = firstUnread.current;
    if (unreadFrom !== null) placeInView(unreadFrom, { block: "start" });
  }, [openAt]);
  const firstUnreadId = [...(held ? [] : [root]), ...shown].find((turn) => unread.has(turn.id))?.id;
  const turnView = (turn: RootTurn): ReactNode => {
    const after = checkInLines.get(turn.id);
    const above = composerFirst && turn !== root;
    const newest = marked !== undefined && turn.id === marked.id;
    const lines =
      after === undefined ? null : (
        <Suspense fallback={null}>
          <CheckInDivider ref={checkInLeft} reminders={after} unanswered={newest} />
        </Suspense>
      );
    return (
      <div
        data-inbox-reply={turn.id}
        key={turn.id}
        ref={turn.id === firstUnreadId ? firstUnread : undefined}
      >
        {above ? lines : null}
        <div ref={newest ? marked.ref : undefined}>
          <ThreadTurnView
            elementTiming={turn === root ? mark : undefined}
            first={turn.id === firstUnreadId}
            place={held && turn === root}
            root={turn === root}
            threadOn={threadOn}
            turn={turn}
            turnActions={turnActions}
            unread={unread.has(turn.id)}
          />
        </div>
        {above ? null : lines}
      </div>
    );
  };
  const fold = (
    <ThreadEarlierReplies folded={folded} key={`earlier-replies:${threadId}`}>
      {turnView}
    </ThreadEarlierReplies>
  );
  const box =
    composer === null ? null : (
      <div
        data-reply-box-before-read={boxBeforeRead ? "" : undefined}
        key={`reply-box:${threadId}`}
        ref={replyBoxLeft}
      >
        {composer}
      </div>
    );
  const foot =
    checkInFoot === undefined ? null : (
      <Suspense fallback={null}>
        {held ? (
          <div className="px-4 pt-2 max-md:px-3">
            <CheckInFoot {...checkInFoot} ref={checkInLeft} />
          </div>
        ) : (
          <CheckInFoot {...checkInFoot} ref={checkInLeft} />
        )}
      </Suspense>
    );
  const awaitsReplyBox = columnThread && opening?.failed === false && root.deleted === null;
  const staleNote =
    stale === undefined ? null : (
      <RefreshFailed
        {...(framed ? { className: "pl-6" } : {})}
        drawn={opening === undefined}
        reads={stale.reads}
        ref={readNoteLeft}
        retryWhat={stale.what}
        what={stale.what}
      />
    );
  const openingNote =
    opening === undefined ? null : (
      <div ref={readNoteLeft}>
        <FirstReadNote noun={thread.kind === "agent" ? "conversation" : "thread"} read={opening} />
      </div>
    );
  if (held) {
    const newest = replies.at(-1);
    return (
      <div
        className={framed ? "space-y-4" : "mt-2 space-y-2"}
        data-inbox-thread={threadId}
        ref={turns}
      >
        {staleNote}
        {turnView(root)}
        {openingNote}
        {newest === undefined && box === null && !awaitsReplyBox && foot === null ? null : (
          <HeldFoot held>
            {newest === undefined ? (
              awaitsReplyBox && thread.reply.id !== threadId ? (
                <FootLineRoom />
              ) : null
            ) : (
              <FootConversation
                count={replies.length}
                key={threadId}
                newest={{
                  author: newest.author,
                  body: newest.body,
                  created_at: newest.created_at,
                  deleted: newest.deleted,
                  id: newest.id,
                  tree: newest.tree,
                }}
                order={order}
                threadId={threadId}
                unread={unread.has(newest.id)}
              >
                <FramedThread value={true}>
                  <QuotableText onQuote={onQuote}>
                    <div className="space-y-4">
                      {composerFirst ? null : fold}
                      {shown.map(turnView)}
                      {composerFirst ? fold : null}
                    </div>
                  </QuotableText>
                </FramedThread>
              </FootConversation>
            )}
            {foot}
            <HeldFootBox>{box ?? (awaitsReplyBox ? <ReplyBoxRoom /> : null)}</HeldFootBox>
          </HeldFoot>
        )}
      </div>
    );
  }
  return (
    <div
      className={framed ? "space-y-4" : "mt-2 space-y-2"}
      data-inbox-thread={threadId}
      ref={turns}
    >
      {framed && thread.kind !== "ask" && (replies.length > 0 || thread.reply.id !== threadId) ? (
        <div className={`flex items-center ${dsMinHeight}`}>
          <RepliesHead count={replies.length} onOrderChange={setOrder} order={order} />
        </div>
      ) : null}
      {staleNote}
      {turnView(root)}
      {openingNote}
      {composerFirst ? box : fold}
      {composerFirst ? foot : null}
      {shown.length === 0 ? null : (
        <div className={framed ? "space-y-4" : "space-y-2"}>{shown.map(turnView)}</div>
      )}
      {composerFirst ? null : foot}
      {composerFirst ? fold : box}
    </div>
  );
}

type ThreadOwner = Extract<ComposerOwner, { kind: "issue" } | { kind: "artifact" }>;

export function threadSendKey(threadId: string): readonly unknown[] {
  return [INBOX_THREAD_SEND, threadId];
}

export function askReplyWritten(askId: string): boolean {
  return replyDraft(askId) !== "" || answerDraft(askId) !== "";
}

export function threadSendRefused(client: QueryClient, thread: MyReplyRow): boolean {
  return (
    thread.kind !== "ask" &&
    heldSends(client).get(threadSendKey(thread.thread_id))?.status === "refused"
  );
}

export function threadReplyWritten(client: QueryClient, thread: MyReplyRow): boolean {
  if (thread.kind === "ask") {
    return askReplyWritten(thread.thread_id);
  }
  const sendKey = threadSendKey(thread.thread_id);
  const held = heldSends(client).get(sendKey);
  if (held !== undefined) return held.status === "refused";
  return (unsentDraftsOf(client).read(composerNameOf(sendKey))?.body ?? "") !== "";
}

function drawsUnread(thread: MyReplyThreadRow, newestDrawnAt: string | undefined): boolean {
  return (
    thread.unread &&
    newestDrawnAt !== undefined &&
    compareTimestamps(newestDrawnAt, thread.read_through) > 0
  );
}

function useThreadRead(
  thread: MyReplyThreadRow,
  owner: RepliesOwner | undefined,
  newestDrawnAt: string | undefined
): DwellRef {
  return useMarkThreadRead({
    enabled: drawsUnread(thread, newestDrawnAt),
    newestShownAt: newestDrawnAt,
    owner,
    threadId: thread.thread_id,
  }).ref;
}

const NO_COMMENTS: readonly CommentWithTrees[] = [];

const NO_REPLIES: readonly AgentComment[] = [];

const NO_TURNS: readonly ThreadTurn[] = [];

function useAgentThreadRead(thread: MyReplyAgentRow, replies: readonly AgentComment[]): DwellRef {
  const unreadIds = thread.unread_reply_ids;
  const shown = replies.filter((reply) => unreadIds.includes(reply.id));
  const seen = `${thread.thread_id} ${shown.map((reply) => reply.id).join(" ")}`;
  const [read, setRead] = useState<string | undefined>(undefined);
  const ref = useDwell({
    enabled: thread.unread && shown.length > 0,
    onDwell: () => setRead(seen),
    resetKey: seen,
  });
  useMarkShownRepliesRead(thread.session.id, read === seen ? shown : NO_REPLIES);
  return ref;
}

function QuotableReplyThread({
  checkInFoot,
  checkInLines,
  children,
  opening,
  openAtFirstUnread,
  owner,
  replies,
  root,
  sending,
  stale,
  thread,
  turnActions,
}: {
  checkInFoot?: ComponentProps<typeof CheckInFoot> | undefined;
  checkInLines?: CheckInLines;
  children: ReactNode;
  opening: FirstRead | undefined;
  openAtFirstUnread: boolean;
  owner: ThreadOwner | undefined;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  sending: boolean;
  stale?: StaleRead | undefined;
  thread: MyReplyThreadRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  const newest = replies.at(-1) ?? root;
  const markNewest = useThreadRead(
    thread,
    owner === undefined
      ? undefined
      : owner.kind === "issue"
        ? { issue: owner.issueKey }
        : { artifact: owner.artifactId },
    newest?.created_at
  );
  const onQuote =
    root === undefined || root.deleted !== null || sending
      ? undefined
      : (blocks: readonly string[]) => quoteInto(threadSendKey(thread.thread_id), blocks);
  return (
    <QuotableText onQuote={onQuote}>
      <ThreadTurns
        boxBeforeRead={root === undefined}
        checkInFoot={checkInFoot}
        checkInLines={checkInLines}
        marked={{ id: newest?.id, ref: markNewest }}
        onQuote={onQuote}
        opening={opening}
        stale={stale}
        openAtFirstUnread={openAtFirstUnread}
        replies={replies}
        root={root ?? subjectTurn(thread)}
        thread={thread}
        turnActions={turnActions}
        unread={unreadWrites(thread, [...(root === undefined ? [] : [root]), ...replies])}
      >
        {children}
      </ThreadTurns>
    </QuotableText>
  );
}

function CommentThreadBody({
  document,
  documentRoute,
  openAtFirstUnread,
  owner,
  thread,
  turnActions,
}: {
  document: UseQueryResult<Artifact>;
  documentRoute: ProjectDocumentRoute | undefined;
  openAtFirstUnread: boolean;
  owner: ThreadOwner | undefined;
  thread: MyReplyThreadRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  const issueKey = owner?.kind === "issue" ? owner.issueKey : undefined;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  const commentsKey = commentQuery(thread.thread_id).queryKey;
  const timing = useInboxOpenRead(commentsKey, DISPATCH_TIMING_GET_ROUTES.comment);
  const comments = useQuery({
    queryKey: commentsKey,
    queryFn: ({ signal }) =>
      timing.read((press) => api.getComment(thread.thread_id, press, signal)),
  });
  const shown = usePageRead(commentsKey, comments);
  const documentRead = usePageRead(projectArtifactQuery(documentRoute).queryKey, document);
  const opening = owner === undefined ? firstRead(shown, documentRead) : firstRead(shown);
  const read = opening === undefined ? comments.data : undefined;
  useInboxOpenResult(timing.open, read, thread.thread_id);
  const posts = read?.replies ?? NO_COMMENTS;
  const replies = useMemo(
    () => posts.map((reply) => issueTurn(reply, thread.thread_id, posts)),
    [posts, thread.thread_id]
  );
  const root = read?.comment;
  const known = root ?? (shown.kind === "refused" ? undefined : rootOfRow(thread));
  const { data: checkInAnswer } = useQuery({
    ...issueCheckInQuery(issueKey ?? ""),
    enabled: issueKey !== undefined && thread.check_in !== undefined,
  });
  const checkIn = shown.kind === "refused" ? undefined : checkInAnswer?.check_in;
  const hereCheckIn = checkIn?.thread_id === thread.thread_id ? checkIn : undefined;
  const reminders = useQuery({
    ...threadRemindersQuery(issueKey ?? "", thread.thread_id),
    enabled: issueKey !== undefined && hereCheckIn !== undefined,
  }).data;
  const checkInLines = useMemo(
    () =>
      root === undefined || hereCheckIn === undefined || reminders === undefined
        ? NO_CHECK_IN_LINES
        : checkInLinesByTurn([root, ...(read?.replies ?? [])], reminders),
    [hereCheckIn, read?.replies, reminders, root]
  );
  return (
    <QuotableReplyThread
      checkInFoot={
        issueKey === undefined || hereCheckIn === undefined
          ? undefined
          : { checkIn: hereCheckIn, issueKey }
      }
      checkInLines={checkInLines}
      opening={opening}
      openAtFirstUnread={openAtFirstUnread}
      owner={owner}
      replies={replies}
      root={root === undefined ? undefined : issueTurn(root, thread.thread_id, posts)}
      sending={sending}
      stale={{ reads: [shown], what: "this thread" }}
      thread={thread}
      turnActions={turnActions}
    >
      {known === undefined || owner === undefined ? null : postDeletion(known) !== null ? (
        <KeptReplyToDeleted
          actor={known.author}
          landing={PANE_SCROLLER_SELECTOR}
          mutationKey={threadSendKey(thread.thread_id)}
          parentKind="comment"
        />
      ) : (
        <StoredReplies key={`composer:${thread.thread_id}`} value={posts}>
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            kind="comment"
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={owner}
            readPending={root === undefined}
            replyParent={known}
            replyTo={{
              actor: known.author,
              excerpt: "",
              id: known.id,
              parentKind: "comment",
              thread: root === undefined ? undefined : agentThreadOf(root, [root, ...posts]),
              questionDocument: known.question_document,
            }}
            standing
          />
        </StoredReplies>
      )}
    </QuotableReplyThread>
  );
}

function CommentTurnNote({ comment, failed, live }: TurnNote): ReactNode {
  return (
    <>
      {live === undefined ? null : <LiveTurnNote {...live} />}
      {comment.suggestion === null ? null : <TurnSuggestion comment={comment} />}
      {threadMentionFailures(comment, failed)}
    </>
  );
}

type RootOfRow = ReplyParent & {
  readonly author: Actor;
  readonly id: string;
  readonly question_document: string | null;
};

function rootOfRow(thread: MyReplyThreadRow): RootOfRow | undefined {
  const author = thread.root_author;
  if (author === undefined) return undefined;
  return {
    author,
    deleted_at: thread.deleted_at,
    deleted_by: thread.deleted_by,
    edited_at: thread.edited_at,
    id: thread.thread_id,
    question_document: thread.question_document ?? null,
  };
}

function issueTurn(
  comment: CommentWithTrees,
  threadId: string,
  posts: readonly CommentWithTrees[]
): ThreadTurn {
  return commentTurn(comment, { reads: [commentQuery(threadId).queryKey], thread: posts });
}

function commentTurn(
  comment: CommentWithTrees | AgentComment,
  failed: TurnNote["failed"],
  live?: TurnNote["live"]
): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: postDeletion(comment),
    edited: comment.edited_at,
    id: comment.id,
    issue: comment.issue_key,
    questionDocument: comment.question_document,
    tree: comment.body_tree,
    note: { comment, failed, live },
  };
}

<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
function messageTurn(message: MessageWithTrees, note?: LiveNote): ThreadTurn {
  return {
    author: message.author,
    body: message.body,
    created_at: message.created_at,
    deleted: postDeletion(message),
    edited: message.edited_at,
    id: message.id,
    issue: message.issue_key,
    kind: "message",
    questionDocument: message.question_document,
    tree: message.body_tree,
    ...(note === undefined ? {} : { note }),
  };
}

function MessageThreadBody({
  issueKey,
  openAtFirstUnread,
  thread,
  turnActions,
}: {
  issueKey: string;
  openAtFirstUnread: boolean;
  thread: MyReplyThreadRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  const issue = useQuery(issueQuery(issueKey));
  const messageKey = messageQuery(issueKey, thread.thread_id).queryKey;
  const timing = useInboxOpenRead(messageKey, DISPATCH_TIMING_GET_ROUTES.issueMessage);
  const messages = useQuery({
    queryKey: messageKey,
    queryFn: ({ signal }) =>
      timing.read((press) => api.getMessage(issueKey, thread.thread_id, press, signal)),
  });
  const shown = usePageRead(messageKey, messages);
  useInboxOpenResult(timing.open, messages.data, thread.thread_id);
  const opening = firstRead(shown);
  const read = opening === undefined ? messages.data : undefined;
  const root = read?.message;
  const known = root ?? (shown.kind === "refused" ? undefined : rootOfRow(thread));
  const replies = read?.replies ?? NO_REPLIES;
  const last = root === undefined ? undefined : newestAttempt([root, ...replies]);
  return (
    <QuotableReplyThread
      opening={opening}
      openAtFirstUnread={openAtFirstUnread}
      owner={{ issueKey, kind: "issue" }}
      replies={replies.map((message) => messageTurn(message))}
      root={root === undefined ? undefined : messageTurn(root)}
      sending={sending}
      stale={{ reads: [shown], what: "this thread" }}
      thread={thread}
      turnActions={turnActions}
    >
      {known === undefined ? null : postDeletion(known) !== null ? (
        <KeptReplyToDeleted
          actor={known.author}
          landing={PANE_SCROLLER_SELECTOR}
          mutationKey={threadSendKey(thread.thread_id)}
          parentKind="message"
        />
      ) : (
        <StoredReplies key={`composer:${thread.thread_id}`} value={replies}>
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={{ issueKey, kind: "issue" }}
            readPending={root === undefined}
            replyParent={known}
            replyTo={{
              actor: known.author,
              excerpt: "",
              id: known.id,
              parentKind: "message",
              questionDocument: known.question_document,
              ...(root === undefined || root.target === null
                ? {}
                : {
                    thread: {
                      delivery: deliveryMode(last?.delivery ?? "") ?? "steer",
                      target: root.target,
                    },
                  }),
            }}
            standing
          />
        </StoredReplies>
      )}
    </QuotableReplyThread>
  );
}

=======
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
export function useReplyAskIssueHead(
  thread: MyReplyThreadRow
): Pick<AskCardHead, "issue" | "priority"> {
  const elementTiming = usePaintMark("inbox-content");
  if (thread.issue === undefined) return {};
  return {
    issue: { ...thread.issue, status: thread.issue_status, elementTiming },
    priority: {
      priority: thread.priority ?? null,
      priority_from: thread.priority_from ?? null,
      resolved_priority: thread.resolved_priority ?? null,
    },
  };
}

function AskThreadBody({
  frame,
  head,
  thread,
}: {
  frame: AskFrame | undefined;
  head: AskCardHead | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  const refused = keepItemRefusals(useQueryClient()).askRefused(thread.thread_id);
  const { open, thread: read } = useInboxAskRead(thread.thread_id, !refused);
  const listed = useContext(ListedReadContext) ?? {
    data: read.data,
    hold: undefined,
    landing: 0,
  };
  const drawn = listed.data;
  const newestWrite =
    drawn === undefined ? undefined : newestAskWrite(drawn.ask, drawn.replies ?? []);
  const newestDrawnAt = newestWrite?.at;
  const markQuestion = useThreadRead(
    thread,
    read.data === undefined ? undefined : askRepliesOwner(read.data.ask),
    read.data === undefined || newestWrite !== undefined ? undefined : read.data.ask.created_at
  );
  const shown = usePageRead(askThreadQuery(thread.thread_id).queryKey, read);
  const document = threadDocument(thread);
  const issueHead = useReplyAskIssueHead(thread);
  const pane = usePaneScroll();
  useInboxOpenResult(
    open,
    read.isSuccess && read.data.ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id
  );
  const opening = listed.hold === undefined ? firstRead(shown) : undefined;
  if (opening?.failed) {
    return (
      <ThreadTurns
        opening={opening}
        openAtFirstUnread={false}
        replies={NO_TURNS}
        root={subjectTurn(thread)}
        thread={thread}
        turnActions={undefined}
        unread={unreadWrites(undefined, undefined)}
      />
    );
  }
  if (drawn === undefined) {
    return (
      <div className="relative">
        <SubjectHeading />
        <LoadingSkeleton label="Opening the thread" />
      </div>
    );
  }
  const provisional = listed.hold !== undefined;
  return (
    <div
      className={pane === null ? "mt-2" : PANE_FILL}
      data-inbox-thread={thread.thread_id}
      ref={markQuestion}
    >
      {provisional && shown.kind === "failed" ? (
        <FirstReadNote
          noun="thread"
          read={{ failed: true, reads: [{ ...shown, replaced: false }] }}
        />
      ) : null}
      <RefreshFailed className="mb-3" reads={[shown]} what="this thread" />
      <HeadedQuestion question={drawn.ask.question} threadId={thread.thread_id}>
        {}
        <ReadLandingContext value={listed.landing}>
          <ReadHoldContext value={listed.hold}>
            <AskCard
              approvalState={
                head === undefined ? undefined : (
                  <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
                )
              }
              ask={document === undefined ? drawn.ask : { ...drawn.ask, document }}
              frame={frame}
              headFrame={AskCardHeadFrame}
              head={head ?? issueHead}
              initialThread={read.data}
              key={drawn.ask.id}
              listedThread={provisional ? drawn : undefined}
              markRead={!provisional && drawsUnread(thread, newestDrawnAt)}
              owner={document}
              thread="inline"
              threadOn={threadOwner(thread)}
              unread={unreadWrites(thread, drawn.replies ?? [])}
              variant="full"
            />
          </ReadHoldContext>
        </ReadLandingContext>
      </HeadedQuestion>
    </div>
  );
}

const ENDED_SESSION_LINE = "Not in the live session list — it may have ended.";

function LiveTurnNote({
  answered,
  refused,
  sessionId,
  withdrawn,
}: {
  answered: boolean;
  refused: string | undefined;
  sessionId: string;
  withdrawn: boolean;
}): ReactNode {
  return (
    <p className={`mt-1 flex flex-wrap items-center gap-x-1 text-xs ${textMutedOnSurfaceMuted}`}>
      {withdrawn ? (
        <span data-testid="agent-reply-withdrawn">A stop withdrew this message before it ran.</span>
      ) : refused !== undefined ? (
        <span data-testid="agent-reply-refused">{refused}</span>
      ) : (
        <span data-testid="agent-reply-accepted">
          {answered ? answeredTurnText : acceptedTurnText}
        </span>
      )}
      <WorkspaceLink
        className={`${linkText} ${linkHoverText}`}
        to={buildAgentLivePath({ left: sessionId, right: null })}
      >
        Live view
      </WorkspaceLink>
    </p>
  );
}

function useKnownAgent(sessionId: string): {
  readonly agent: AgentRow | undefined;
  readonly isPending: boolean;
} {
  const live = useAgentStates({ sessions: [sessionId] });
  const { data: list, dataUpdatedAt: listAt } = useQuery({ ...agentsQuery(), enabled: false });
  const listed = registeredAgent(live.agents, sessionId);
  const last = useRef({ agent: listed, listAt });
  const gone = live.current && (live.agents !== list || listAt > last.current.listAt);
  if (listed !== undefined || gone) last.current = { agent: listed, listAt };
  const { agent } = last.current;
  return {
    agent: agent?.session_id === sessionId ? agent : undefined,
    isPending: live.isPending,
  };
}

function AgentThreadBody({
  openAtFirstUnread,
  thread,
  turnActions,
}: {
  openAtFirstUnread: boolean;
  thread: MyReplyAgentRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  const sessionId = thread.session.id;
  const options = agentCommentsQuery(sessionId);
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const messages = useQuery({
    ...options,
    queryFn: () => timing.read((press) => api.listAgentComments(sessionId, press)),
  });
  const shown = usePageRead(options.queryKey, messages);
  const { agent, isPending } = useKnownAgent(sessionId);
  const sendKey = threadSendKey(thread.thread_id);
  const hold = useSending(sendKey);
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const read: MessageRead | undefined = shown.replaced
    ? undefined
    : messages.data?.find((candidate) => candidate.message.id === thread.thread_id);
=======
  const read: AgentCommentRow | undefined = messages.data?.find(
    (candidate) => candidate.id === thread.thread_id
  );
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  useInboxOpenResult(
    timing.open,
    messages.isSuccess && read !== undefined ? messages.data : undefined,
    thread.thread_id
  );
  const markNewest = useAgentThreadRead(thread, read?.replies ?? NO_REPLIES);
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
  const opening = firstReadOfItem(shown, read !== undefined);
  const newest = read === undefined ? undefined : ((read.replies ?? []).at(-1) ?? read.message);
=======
  const opening = firstReadOfItem(messages, read !== undefined);
  const newest = read === undefined ? undefined : ((read.replies ?? []).at(-1) ?? read);
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
  const replies = read?.replies ?? NO_REPLIES;
  const replyTo =
    agent === undefined
      ? undefined
      : read !== undefined && newest !== undefined
<<<<<<< 0a8ae54a4482e5d8e377eecf16a1e59e3ff3fe1f
        ? agentReplyTo(agent, read, newest)
        : opening !== undefined && shown.kind !== "refused"
=======
        ? (agentReplyTo(agent, read, newest) ?? null)
        : opening !== undefined && !gone
>>>>>>> 1fa43df4aac76f2b7f6b3053e8e7335e5fea6238
          ? unreadAgentReplyTo(agent, thread.reply)
          : undefined;
  const turn = (post: AgentComment): ThreadTurn => {
    const withdrawn = withdrawnFromSession(post.deliveries, sessionId);
    const taken = post.deliveries
      ?.filter((tried) => tried.accepted_as === "user_turn" && tried.session_id === sessionId)
      .at(-1);
    const refused = taken === undefined ? undefined : failedSend(post, taken);
    const noted = withdrawn || taken !== undefined || refused !== undefined;
    const answered =
      post.deliveries?.some((tried) => tried.session_id === sessionId && tried.reply_id != null) ===
        true ||
      replies.some(
        (reply) =>
          answeredId(reply) === post.id &&
          reply.author.kind === "session" &&
          reply.author.id === sessionId
      );
    return commentTurn(
      post,
      {
        attempts: failedMentions(post.deliveries ?? []).filter(
          (attempt) => attempt.accepted_as !== "user_turn" && attempt.withdrawn_at == null
        ),
        reads: [options.queryKey],
        thread: replies,
      },
      noted ? { answered, refused, sessionId, withdrawn } : undefined
    );
  };
  const turns = read === undefined ? [] : rowPosts(read).map(turn);
  const noDelivery = noDeliveryLine(agent === undefined ? [] : deliveryCapabilities(agent));
  const onQuote =
    agent === undefined ||
    read === undefined ||
    newest === undefined ||
    noDelivery !== undefined ||
    hold.sending
      ? undefined
      : (blocks: readonly string[]) => {
          if (hold.sendingNow()) return;
          quoteInto(sendKey, blocks);
        };
  return (
    <>
      <QuotableText onQuote={onQuote}>
        <ThreadTurns
          boxBeforeRead={read === undefined}
          marked={{ id: newest?.id, ref: markNewest }}
          onQuote={onQuote}
          opening={opening}
          openAtFirstUnread={openAtFirstUnread}
          replies={turns.slice(1)}
          root={turns[0] ?? subjectTurn(thread)}
          stale={{ reads: [shown], what: "this conversation" }}
          thread={thread}
          turnActions={turnActions}
          unread={unreadWrites(thread, turns)}
        >
          {agent === undefined || replyTo === undefined ? null : (
            <div data-inbox-agent-composer="" key={`composer:${thread.thread_id}`}>
              {noDelivery !== undefined ? (
                <>
                  <p className={`mt-2 text-xs ${textMutedOnCanvas}`}>Takes no messages</p>
                  <p className={`mt-1 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
                    {noDelivery}
                  </p>
                </>
              ) : null}
              {}
              <StoredReplies value={replies}>
                <AgentMessageComposer
                  agent={agent}
                  hold={hold}
                  onCancelReply={noReturn}
                  onClose={noReturn}
                  readPending={read === undefined}
                  replyParent={newest ?? thread.reply}
                  replyTo={replyTo}
                  sendKey={sendKey}
                  standing
                  thread={new Set(turns.map((shown) => shown.id))}
                />
              </StoredReplies>
            </div>
          )}
        </ThreadTurns>
      </QuotableText>
      {}
      {opening === undefined && agent === undefined && !isPending ? (
        <p className={`mt-2 text-xs ${textMutedOnCanvas}`} data-testid="agent-session-ended">
          {ENDED_SESSION_LINE}
        </p>
      ) : null}
    </>
  );
}

function noReturn(): void {}

export interface ThreadBodyProps {
  approvalLines?: boolean;
  askFrame?: AskFrame;
  askHead?: AskCardHead;
  openAtFirstUnread?: boolean;
  quote?: boolean;
  textChanged?: boolean;
  thread: MyReplyRow;
  turnActions?: TurnActions;
}

export function ThreadBody({
  approvalLines = false,
  askFrame,
  askHead,
  openAtFirstUnread = false,
  quote = false,
  textChanged = false,
  thread,
  turnActions,
}: ThreadBodyProps): ReactNode {
  const row = inboxThreadRow(thread);
  const document = row.kind === "agent" ? undefined : row.document;
  const anchor = row.kind === "agent" ? undefined : row.anchor;
  const documentRoute =
    document === undefined || anchor !== undefined
      ? undefined
      : ({ kind: "document", project: document.project, slug: document.slug } as const);
  const artifact = useProjectArtifact(documentRoute);
  const artifactId = anchor?.artifact_id ?? artifact.data?.id;
  const framed = useContext(FramedThread);
  const frameHead = useContext(ThreadFrameHead);
  const pane = usePaneScroll();
  const lead = (
    <>
      {approvalLines ? <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} /> : null}
      {textChanged ? (
        <p className={`mt-2 text-xs font-medium ${inlineWarningText}`}>{CHANGED_TEXT_SENTENCE}</p>
      ) : null}
    </>
  );
  const body = (): ReactNode => {
    if (row.kind === "agent") {
      return (
        <AgentThreadBody
          openAtFirstUnread={openAtFirstUnread}
          thread={row}
          turnActions={turnActions}
        />
      );
    }
    if (row.kind === "ask") {
      return <AskThreadBody frame={askFrame} head={askHead} thread={row} />;
    }
    const issueKey = row.issue?.key;
    return (
      <CommentThreadBody
        document={artifact}
        documentRoute={documentRoute}
        openAtFirstUnread={openAtFirstUnread}
        owner={
          issueKey !== undefined
            ? { issueKey, kind: "issue" }
            : document === undefined || artifactId === undefined
              ? undefined
              : { artifactId, kind: "artifact", project: document.project }
        }
        thread={row}
        turnActions={turnActions}
      />
    );
  };
  const attributes = {
    "data-inbox-thread-body": thread.kind,
    "data-testid": `inbox-thread-${thread.kind}`,
  };
  if (pane !== null && framed) {
    return (
      <div className={PANE_FILL} {...attributes}>
        <PaneCardColumn pane={pane}>
          {frameHead}
          <div className="px-4 pt-3 pb-4 max-md:px-3">
            {lead}
            <div className="pt-1">
              {quote ? <ThreadQuote thread={thread} /> : null}
              {body()}
            </div>
          </div>
        </PaneCardColumn>
      </div>
    );
  }
  return (
    <div
      className={
        pane !== null
          ? PANE_FILL
          : row.kind === "ask" && askHead !== undefined
            ? ""
            : framed
              ? "pt-1"
              : `border-t pt-2 ${borderDefault}`
      }
      {...attributes}
    >
      {lead}
      {quote ? <ThreadQuote thread={thread} /> : null}
      {body()}
    </div>
  );
}
