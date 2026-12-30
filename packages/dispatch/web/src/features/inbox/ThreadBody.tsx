import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type QueryClient, useQuery } from "@tanstack/react-query";
import {
  createContext,
  memo,
  type ReactNode,
  useContext,
  useEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { api } from "../../api/client";
import { agentMessagesQuery, issueQuery } from "../../api/queries";
import type {
  Actor,
  CommentWithTrees,
  DisplayTree,
  MessageRead,
  MessageWithTrees,
  MyReplyAgentRow,
  MyReplyRow,
  MyReplyThreadRow,
  OpenAskOwner,
} from "../../api/types";
import { afterComponents } from "../../components/after-components";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { usePaintMark } from "../../components/list/paint-mark";
import { QueryError } from "../../components/QueryError";
import { useSending } from "../../hooks/useSending";
import { useNearCards } from "../../lib/near-cards";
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
import { withdrawnFromSession } from "../agents/attempts";
import { agentReplyTo, newestAttempt } from "../agents/exchange-delivery";
import { useMarkShownRepliesRead } from "../agents/unread";
import type { AskFrame } from "../ask-body/AskCompletionCard";
import { AskAvatar, BYLINE_NAME } from "../ask-body/ask-agent";
import { HeldFoot, HeldFootBox, usePaneHoldsFoot } from "../ask-body/held-foot";
import type { ComposerOwner } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { deliveryMode, noDeliveryLine } from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { HeldUntilNear } from "../conversation/held-until-near";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { CHANGED_TEXT_SENTENCE } from "../doc/changed-text";
import { placeInView } from "../doc/readers-place";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { AgentName } from "../refs/AgentName";
import { registeredAgent, useAgentStates } from "../refs/agent-registry";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildAgentLivePath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { ReadTogether } from "../refs/reference-reads-together";
import { commentQuery, messageQuery } from "../refs/reference-target";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { EarlierReplies } from "../threads/EarlierReplies";
import { FootConversation } from "../threads/FootConversation";
import { quoteInto } from "../threads/quote-reply";
import { RepliesHead } from "../threads/RepliesHead";
import { QuotableText } from "../threads/SelectedWordsBar";
import { unreadWrites, useSteadyThreadLayout } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { type RepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { AskCard, type AskCardHead } from "./AskCard";
import { answerDraft } from "./answer-drafts";
import { useInboxAskRead, useInboxOpenRead, useInboxOpenResult } from "./inbox-open-timing";
import { INBOX_THREAD_SEND } from "./inbox-row";
import { rowApprovalGate, threadDocument, threadOwner } from "./list-row";
import { PANE_FILL, PaneCardColumn, usePaneScroll } from "./pane-scroll";
import { ApprovalLines } from "./ReadingPaneHead";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { replyDraft } from "./reply-drafts";
import { ThreadOn } from "./ThreadOn";
import { UnreadDot } from "./UnreadDot";

export interface ThreadTurn {
  readonly id: string;
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly kind: "comment" | "message";
  readonly issue: string | null;
  readonly questionDocument: string | null | undefined;
  readonly deleted: PostDeletion | null;
  readonly edited: string | null;
  readonly tree?: DisplayTree;
  readonly note?: ReactNode;
}

export type TurnActions = (turn: ThreadTurn) => ReactNode;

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

const ThreadTurnView = memo(function ThreadTurnView({
  elementTiming,
  first,
  threadOn,
  turn,
  turnActions,
  unread,
}: {
  elementTiming: string | undefined;
  first?: boolean;
  threadOn: OpenAskOwner | null;
  turn: ThreadTurn;
  turnActions: TurnActions | undefined;
  unread: boolean;
}): ReactNode {
  const actions = turnActions?.(turn);
  const framed = useContext(FramedThread);
  const words = (
    <PostBody
      taskComments={WHOLE_TEXT}
      deleted={turn.deleted}
      elementTiming={elementTiming}
      markdown={turn.body}
      preservePaintedNodes
      source={textSourceOf(turn.kind, turn.id, turn.issue, turn.questionDocument)}
      surface="inbox-thread-turn"
      tree={turn.tree}
      wholeText
    />
  );
  if (framed) {
    return (
      <div
        className="grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2 text-sm"
        data-inbox-thread-first-unread={first === true ? "" : undefined}
        data-inbox-thread-turn={turn.id}
        data-inbox-thread-unread={unread ? "" : undefined}
      >
        <p
          className={`col-span-2 flex min-h-7 min-w-0 items-center gap-2 text-xs ${pageQuietText}`}
        >
          <AskAvatar actor={turn.author} />
          <span className="flex min-w-0 items-center whitespace-nowrap" data-reply-byline="">
            <AgentName actor={turn.author} className={BYLINE_NAME} inline />
            <span className="shrink-0 whitespace-pre">
              <ThreadOn owner={threadOn} /> · <Timestamp at={turn.created_at} />
              <EditedMark at={turn.edited} deleted={turn.deleted} />
            </span>
          </span>
          {unread ? <UnreadDot /> : null}
          {actions == null ? null : (
            <span className="ml-auto flex shrink-0 items-center gap-1" data-inbox-turn-actions="">
              {actions}
            </span>
          )}
        </p>
        <div className={`col-start-2 mt-1 ${pageInkText}`}>{words}</div>
        <div className="col-start-2">{turn.note}</div>
      </div>
    );
  }
  return (
    <div
      className={`rounded-lg p-2 text-sm ${surfaceMutedBg}`}
      data-inbox-thread-first-unread={first === true ? "" : undefined}
      data-inbox-thread-turn={turn.id}
      data-inbox-thread-unread={unread ? "" : undefined}
    >
      <p className={`mb-1 flex flex-wrap items-center gap-x-2 text-xs ${textMutedOnSurfaceMuted}`}>
        <span>
          <AgentName actor={turn.author} inline />
          <ThreadOn owner={threadOn} /> · <Timestamp at={turn.created_at} />
          <EditedMark at={turn.edited} deleted={turn.deleted} />
        </span>
        {unread ? (
          <span
            className={`rounded-full px-1.5 py-0.5 text-[10px] font-semibold uppercase ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            New
          </span>
        ) : null}
        {actions == null ? null : (
          <span className="ml-auto flex shrink-0 items-center gap-1" data-inbox-turn-actions="">
            {actions}
          </span>
        )}
      </p>
      <div className={textPrimaryOnSurfaceMuted}>{words}</div>
      {turn.note}
    </div>
  );
});

const EARLIER_REPLIES_PER_FRAME = 16;

function ThreadEarlierReplies({
  folded,
  turnView,
}: {
  folded: readonly ThreadTurn[];
  turnView: (turn: ThreadTurn) => ReactNode;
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
      replies={(id) => (
        <ReadTogether interactive waiting={false}>
          <div
            aria-busy={(drawn ?? 0) < total}
            className={framed ? "space-y-4" : "space-y-2"}
            id={id}
            ref={setList}
          >
            {folded.slice(0, drawn ?? 0).map((turn) => (
              <HeldUntilNear cards={cards} id={turn.id} key={turn.id}>
                {turnView(turn)}
              </HeldUntilNear>
            ))}
          </div>
        </ReadTogether>
      )}
    />
  );
}

function ThreadTurns({
  composer,
  markNewest,
  onQuote,
  openAtFirstUnread,
  replies,
  root,
  threadId,
  threadOn,
  turnActions,
  unread,
}: {
  composer: ReactNode;
  markNewest: DwellRef;
  onQuote: ((blocks: readonly string[]) => void) | undefined;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  threadId: string;
  threadOn: OpenAskOwner | null;
  turnActions: TurnActions | undefined;
  unread: ReadonlySet<string>;
}): ReactNode {
  const framed = useContext(FramedThread);
  const columnThread = useContext(ColumnThread);
  const held = usePaneHoldsFoot() && (framed || columnThread);
  const [order, setOrder] = useThreadOrder();
  const mark = usePaintMark();
  const firstUnread = useRef<HTMLDivElement>(null);
  const { composerFirst, folded, shown } = useSteadyThreadLayout(held, threadId, {
    collapse: true,
    order: held ? "oldest" : order,
    replies,
    unread,
  });
  const openedIn = useRef({ order, threadId });
  if (openedIn.current.threadId !== threadId) openedIn.current = { order, threadId };
  const openAt =
    openAtFirstUnread && !held && openedIn.current.order === "oldest" ? threadId : undefined;
  useEffect(() => {
    if (openAt === undefined) return;
    const unreadFrom = firstUnread.current;
    if (unreadFrom !== null) placeInView(unreadFrom, { block: "start" });
  }, [openAt]);
  const firstUnreadId = [...(held || root === undefined ? [] : [root]), ...shown].find((turn) =>
    unread.has(turn.id)
  )?.id;
  const newestId = (replies.at(-1) ?? root)?.id;
  const turnView = (turn: ThreadTurn): ReactNode => (
    <div
      data-inbox-reply={turn.id}
      key={turn.id}
      ref={turn.id === firstUnreadId ? firstUnread : undefined}
    >
      <div ref={turn.id === newestId ? markNewest : undefined}>
        <ThreadTurnView
          elementTiming={turn === root ? mark : undefined}
          first={turn.id === firstUnreadId}
          threadOn={threadOn}
          turn={turn}
          turnActions={turnActions}
          unread={unread.has(turn.id)}
        />
      </div>
    </div>
  );
  const fold = (
    <ThreadEarlierReplies folded={folded} key={`earlier-replies:${threadId}`} turnView={turnView} />
  );
  if (held) {
    const newest = replies.at(-1);
    return (
      <div className={framed ? "space-y-4" : "mt-2 space-y-2"} data-inbox-thread={threadId}>
        {root === undefined ? null : (
          <QuotableText onQuote={onQuote}>{turnView(root)}</QuotableText>
        )}
        <HeldFoot held>
          {newest === undefined ? null : (
            <FootConversation
              count={replies.length}
              key={threadId}
              newest={{
                author: newest.author,
                body: newest.body,
                created_at: newest.created_at,
                id: newest.id,
                tree: newest.tree,
              }}
              threadId={threadId}
              unread={unread.has(newest.id)}
            >
              <FramedThread value={true}>
                <QuotableText onQuote={onQuote}>
                  <div className="space-y-4">
                    {fold}
                    {shown.map(turnView)}
                  </div>
                </QuotableText>
              </FramedThread>
            </FootConversation>
          )}
          <HeldFootBox>{composer}</HeldFootBox>
        </HeldFoot>
      </div>
    );
  }
  return (
    <QuotableText onQuote={onQuote}>
      <div className={framed ? "space-y-4" : "mt-2 space-y-2"} data-inbox-thread={threadId}>
        {framed ? (
          <RepliesHead count={replies.length} onOrderChange={setOrder} order={order} />
        ) : null}
        {root === undefined ? null : turnView(root)}
        {composerFirst ? composer : fold}
        {shown.length === 0 ? null : (
          <div className={framed ? "space-y-4" : "space-y-2"}>{shown.map(turnView)}</div>
        )}
        {composerFirst ? fold : composer}
      </div>
    </QuotableText>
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

function useThreadRead(thread: MyReplyThreadRow, owner: RepliesOwner | undefined): DwellRef {
  return useMarkThreadRead({
    enabled: thread.unread,
    newestShownAt: thread.reply.created_at,
    owner,
    threadId: thread.thread_id,
  }).ref;
}

const NO_REPLIES: readonly MessageWithTrees[] = [];

function useAgentThreadRead(
  thread: MyReplyAgentRow,
  replies: readonly MessageWithTrees[]
): DwellRef {
  const unreadIds = thread.unread_reply_ids;
  const seen = `${thread.thread_id} ${unreadIds.join(" ")}`;
  const [read, setRead] = useState<string | undefined>(undefined);
  const ref = useDwell({
    enabled: thread.unread && unreadIds.length > 0,
    onDwell: () => setRead(seen),
    resetKey: seen,
  });
  useMarkShownRepliesRead(
    thread.session.id,
    read === seen ? replies.filter((reply) => unreadIds.includes(reply.id)) : NO_REPLIES
  );
  return ref;
}

function QuotableReplyThread({
  composer,
  markNewest,
  openAtFirstUnread,
  replies,
  root,
  sending,
  thread,
  turnActions,
}: {
  composer: ReactNode;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  sending: boolean;
  thread: MyReplyThreadRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  return (
    <ThreadTurns
      composer={composer}
      markNewest={markNewest}
      onQuote={
        root === undefined || root.deleted !== null || sending
          ? undefined
          : (blocks) => quoteInto(threadSendKey(thread.thread_id), blocks)
      }
      openAtFirstUnread={openAtFirstUnread}
      replies={replies}
      root={root}
      threadId={thread.thread_id}
      threadOn={threadOwner(thread)}
      turnActions={turnActions}
      unread={unreadWrites(thread, [...(root === undefined ? [] : [root]), ...replies])}
    />
  );
}

function CommentThreadBody({
  openAtFirstUnread,
  owner,
  thread,
  turnActions,
}: {
  openAtFirstUnread: boolean;
  owner: ThreadOwner;
  thread: MyReplyThreadRow;
  turnActions: TurnActions | undefined;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  const markNewest = useThreadRead(
    thread,
    owner.kind === "issue" ? { issue: owner.issueKey } : { artifact: owner.artifactId }
  );
  const issueKey = owner.kind === "issue" ? owner.issueKey : undefined;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  const commentsKey = commentQuery(thread.thread_id).queryKey;
  const timing = useInboxOpenRead(commentsKey, DISPATCH_TIMING_GET_ROUTES.comment);
  const comments = useQuery({
    queryKey: commentsKey,
    queryFn: ({ signal }) =>
      timing.read((press) => api.getComment(thread.thread_id, press, signal)),
  });
  useInboxOpenResult(timing.open, comments.data, thread.thread_id);
  const replies = useMemo(
    () => (comments.data?.replies ?? []).map(commentTurn),
    [comments.data?.replies]
  );
  if (comments.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (comments.isLoadingError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  const root = comments.data.comment;
  return (
    <QuotableReplyThread
      composer={
        postDeletion(root) !== null ? (
          <KeptReplyToDeleted
            actor={root.author}
            mutationKey={threadSendKey(thread.thread_id)}
            parentKind="comment"
          />
        ) : (
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            kind="comment"
            key={`composer:${thread.thread_id}`}
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={owner}
            replyParent={root}
            replyTo={{
              actor: root.author,
              excerpt: "",
              id: root.id,
              parentKind: "comment",
              questionDocument: root.question_document,
            }}
            standing
          />
        )
      }
      turnActions={turnActions}
      {...issueThreadTurns(
        thread,
        commentTurn(root),
        replies,
        markNewest,
        openAtFirstUnread,
        sending
      )}
    />
  );
}

function issueThreadTurns(
  thread: MyReplyThreadRow,
  rootTurn: ThreadTurn | undefined,
  replies: readonly ThreadTurn[],
  markNewest: DwellRef,
  openAtFirstUnread: boolean,
  sending: boolean
): Omit<Parameters<typeof QuotableReplyThread>[0], "composer" | "turnActions"> {
  return {
    markNewest,
    openAtFirstUnread,
    replies,
    root: rootTurn,
    sending,
    thread,
  };
}

function commentTurn(comment: CommentWithTrees): ThreadTurn {
  return {
    author: comment.author,
    body: comment.body,
    created_at: comment.created_at,
    deleted: postDeletion(comment),
    edited: comment.edited_at,
    id: comment.id,
    issue: comment.issue_key,
    kind: "comment",
    questionDocument: comment.question_document,
    tree: comment.body_tree,
  };
}

function messageTurn(message: MessageWithTrees, note?: ReactNode): ThreadTurn {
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
  const markNewest = useThreadRead(thread, { issue: issueKey });
  const issue = useQuery(issueQuery(issueKey));
  const messageKey = messageQuery(issueKey, thread.thread_id).queryKey;
  const timing = useInboxOpenRead(messageKey, DISPATCH_TIMING_GET_ROUTES.issueMessage);
  const messages = useQuery({
    queryKey: messageKey,
    queryFn: ({ signal }) =>
      timing.read((press) => api.getMessage(issueKey, thread.thread_id, press, signal)),
  });
  useInboxOpenResult(timing.open, messages.data, thread.thread_id);
  if (messages.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (messages.isLoadingError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  const read = messages.data;
  const root = read.message;
  const rootTurn = messageTurn(root);
  const replies = (read.replies ?? []).map((message) => messageTurn(message));
  const last = newestAttempt([read.message, ...(read.replies ?? [])]);
  const target = root.target;
  return (
    <QuotableReplyThread
      composer={
        postDeletion(root) !== null ? (
          <KeptReplyToDeleted
            actor={root.author}
            mutationKey={threadSendKey(thread.thread_id)}
            parentKind="message"
          />
        ) : (
          <MentionComposer
            box="inbox-thread-reply"
            closed={issue.data !== undefined && issue.data.closed_at !== null}
            frame="mt-2"
            inline
            key={`composer:${thread.thread_id}`}
            mutationKey={threadSendKey(thread.thread_id)}
            onClose={noReturn}
            onSent={noReturn}
            owner={{ issueKey, kind: "issue" }}
            replyParent={root}
            replyTo={{
              actor: root.author,
              excerpt: "",
              id: root.id,
              parentKind: "message",
              questionDocument: root.question_document,
              ...(target === null
                ? {}
                : {
                    thread: { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target },
                  }),
            }}
            standing
          />
        )
      }
      turnActions={turnActions}
      {...issueThreadTurns(thread, rootTurn, replies, markNewest, openAtFirstUnread, sending)}
    />
  );
}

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
  artifactId,
  frame,
  head,
  thread,
}: {
  artifactId: string | undefined;
  frame: AskFrame | undefined;
  head: AskCardHead | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  const issueKey = thread.issue?.key;
  const markNewest = useThreadRead(
    thread,
    issueKey !== undefined
      ? { issue: issueKey }
      : artifactId === undefined
        ? undefined
        : { artifact: artifactId }
  );
  const { open, thread: read } = useInboxAskRead(thread.thread_id);
  const document = threadDocument(thread);
  const issueHead = useReplyAskIssueHead(thread);
  const pane = usePaneScroll();
  useInboxOpenResult(
    open,
    read.isSuccess && read.data.ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id
  );
  if (read.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (read.isLoadingError) {
    return (
      <div className="mt-2">
        <QueryError
          message="Could not load this thread."
          onRetry={() => void read.refetch()}
          retrying={read.isFetching}
        />
      </div>
    );
  }
  return (
    <div
      className={pane === null ? "mt-2" : PANE_FILL}
      data-inbox-thread={thread.thread_id}
      ref={pane === null ? markNewest : undefined}
    >
      {}
      <AskCard
        approvalState={
          head === undefined ? undefined : (
            <ApprovalLines gate={rowApprovalGate({ kind: "thread", thread })} />
          )
        }
        ask={document === undefined ? read.data.ask : { ...read.data.ask, document }}
        frame={frame}
        head={head ?? issueHead}
        initialThread={read.data}
        key={read.data.ask.id}
        markRead={pane !== null}
        owner={document}
        thread="inline"
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, read.data.replies ?? [])}
        variant="full"
      />
    </div>
  );
}

const ENDED_SESSION_LINE = "Not in the live session list — it may have ended.";

function LiveTurnNote({
  sessionId,
  withdrawn,
}: {
  sessionId: string;
  withdrawn: boolean;
}): ReactNode {
  return (
    <p className={`mt-1 flex flex-wrap items-center gap-x-1 text-xs ${textMutedOnSurfaceMuted}`}>
      {withdrawn ? (
        <span data-testid="agent-reply-withdrawn">A stop withdrew this message before it ran.</span>
      ) : (
        <span data-testid="agent-reply-accepted">Taken as a turn of the live conversation.</span>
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
  const options = agentMessagesQuery(sessionId);
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const messages = useQuery({
    ...options,
    queryFn: () => timing.read((press) => api.listAgentMessages(sessionId, press)),
  });
  const live = useAgentStates({ sessions: [sessionId] });
  const agent = registeredAgent(live.agents, sessionId);
  const sendKey = threadSendKey(thread.thread_id);
  const hold = useSending(sendKey);
  const read: MessageRead | undefined = messages.data?.find(
    (candidate) => candidate.message.id === thread.thread_id
  );
  useInboxOpenResult(
    timing.open,
    messages.isSuccess && read !== undefined ? messages.data : undefined,
    thread.thread_id
  );
  const markNewest = useAgentThreadRead(thread, read?.replies ?? NO_REPLIES);
  if (messages.isPending) return <LoadingSkeleton label="Opening the conversation" />;
  if (messages.isLoadingError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this conversation.</p>;
  }
  const newest = read === undefined ? undefined : ((read.replies ?? []).at(-1) ?? read.message);
  const turn = (message: MessageWithTrees): ThreadTurn => {
    const withdrawn = withdrawnFromSession(message.deliveries, sessionId);
    const accepted = message.deliveries?.some((attempt) => attempt.accepted_as === "user_turn");
    return messageTurn(
      message,
      withdrawn || accepted ? (
        <LiveTurnNote sessionId={sessionId} withdrawn={withdrawn} />
      ) : undefined
    );
  };
  const turns = read === undefined ? [] : [read.message, ...(read.replies ?? [])].map(turn);
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  return (
    <>
      <ThreadTurns
        composer={
          agent === undefined || read === undefined || newest === undefined ? null : (
            <div data-inbox-agent-composer="">
              {noDelivery !== undefined ? (
                <>
                  <p className={`mt-2 text-xs ${textMutedOnCanvas}`}>Takes no messages</p>
                  <p className={`mt-1 text-sm ${dangerText}`} data-testid="agent-takes-no-messages">
                    {noDelivery}
                  </p>
                </>
              ) : null}
              {}
              <AgentMessageComposer
                agent={agent}
                hold={hold}
                key={`composer:${thread.thread_id}`}
                onCancelReply={noReturn}
                onClose={noReturn}
                replyParent={newest}
                replyTo={agentReplyTo(agent, read, newest)}
                sendKey={sendKey}
                standing
                thread={new Set(turns.map((shown) => shown.id))}
              />
            </div>
          )
        }
        markNewest={markNewest}
        onQuote={
          agent === undefined ||
          read === undefined ||
          newest === undefined ||
          noDelivery !== undefined ||
          hold.sending
            ? undefined
            : (blocks) => {
                if (hold.sendingNow()) return;
                quoteInto(sendKey, blocks);
              }
        }
        openAtFirstUnread={openAtFirstUnread}
        replies={turns.slice(1)}
        root={turns[0]}
        threadId={thread.thread_id}
        threadOn={null}
        turnActions={turnActions}
        unread={unreadWrites(thread, turns)}
      />
      {}
      {agent === undefined && !live.isPending ? (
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
  const artifact = useProjectArtifact(
    document === undefined || anchor !== undefined
      ? undefined
      : { kind: "document", project: document.project, slug: document.slug }
  );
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
      return <AskThreadBody artifactId={artifactId} frame={askFrame} head={askHead} thread={row} />;
    }
    const issueKey = row.issue?.key;
    if (row.kind === "message") {
      return issueKey === undefined ? null : (
        <MessageThreadBody
          issueKey={issueKey}
          openAtFirstUnread={openAtFirstUnread}
          thread={row}
          turnActions={turnActions}
        />
      );
    }
    if (issueKey !== undefined) {
      return (
        <CommentThreadBody
          openAtFirstUnread={openAtFirstUnread}
          owner={{ issueKey, kind: "issue" }}
          thread={row}
          turnActions={turnActions}
        />
      );
    }
    if (document === undefined || artifactId === undefined) {
      return artifact.isPending ? <LoadingSkeleton label="Opening the thread" /> : null;
    }
    return (
      <CommentThreadBody
        openAtFirstUnread={openAtFirstUnread}
        owner={{ artifactId, kind: "artifact", project: document.project }}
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
