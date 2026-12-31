import { inboxThreadRow } from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import { type QueryClient, useQuery } from "@tanstack/react-query";
import { memo, type ReactNode, useEffect, useMemo, useRef, useState } from "react";

import { api } from "../../api/client";
import { type PageRead, usePageRead } from "../../api/page-error";
import { agentMessagesQuery, askThreadQuery, issueQuery } from "../../api/queries";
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
import { PageError } from "../../components/PageError";
import { RefreshFailed } from "../../components/RefreshFailed";
import { useSending } from "../../hooks/useSending";
import { useNearCards } from "../../lib/near-cards";
import {
  badgePrimary,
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
  surfaceMutedBg,
  textMutedOnSurfaceMuted,
} from "../../theme/shell-classes";
import { AgentMessageComposer } from "../agents/AgentMessageComposer";
import { withdrawnFromSession } from "../agents/attempts";
import { agentReplyTo, newestAttempt } from "../agents/exchange-delivery";
import { useMarkShownRepliesRead } from "../agents/unread";
import type { ComposerOwner } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import {
  acceptedAttemptFailure,
  acceptedTurnText,
  answeredTurnText,
  deliveryMode,
  noDeliveryLine,
} from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { HeldUntilNear } from "../conversation/held-until-near";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { placeInView } from "../doc/readers-place";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { TurnSuggestion } from "../margin/SuggestionDiff";
import { AgentName } from "../refs/AgentName";
import { type AgentRow, registeredAgent, useAgentStates } from "../refs/agent-registry";
import { agentsQuery } from "../refs/agent-registry-data";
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
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { threadLayout, unreadWrites } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { type RepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { AskCard } from "./AskCard";
import { answerDraft } from "./answer-drafts";
import { useInboxAskRead, useInboxOpenRead, useInboxOpenResult } from "./inbox-open-timing";
import { INBOX_THREAD_SEND } from "./inbox-row";
import { threadDocument, threadOwner } from "./list-row";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { replyDraft } from "./reply-drafts";
import { ThreadOn } from "./ThreadOn";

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

const ThreadTurnView = memo(function ThreadTurnView({
  first,
  threadOn,
  turn,
  turnActions,
  unread,
}: {
  first?: boolean;
  threadOn: OpenAskOwner | null;
  turn: ThreadTurn;
  turnActions: TurnActions | undefined;
  unread: boolean;
}): ReactNode {
  const actions = turnActions?.(turn);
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
      <div className={textPrimaryOnSurfaceMuted}>
        <PostBody
          taskComments={WHOLE_TEXT}
          deleted={turn.deleted}
          markdown={turn.body}
          preservePaintedNodes
          source={textSourceOf(turn.kind, turn.id, turn.issue, turn.questionDocument)}
          surface="inbox-thread-turn"
          tree={turn.tree}
          wholeText
        />
      </div>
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
      onToggle={() => setDrawn((current) => (current === null ? 0 : null))}
      open={drawn !== null}
      replies={(id) => (
        <ReadTogether interactive waiting={false}>
          <div aria-busy={(drawn ?? 0) < total} className="space-y-2" id={id} ref={setList}>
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
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  threadId: string;
  threadOn: OpenAskOwner | null;
  turnActions: TurnActions | undefined;
  unread: ReadonlySet<string>;
}): ReactNode {
  const [order] = useThreadOrder();
  const firstUnread = useRef<HTMLDivElement>(null);
  const { composerFirst, folded, shown } = threadLayout({
    collapse: true,
    order,
    replies,
    unread,
  });
  const openedIn = useRef({ order, threadId });
  if (openedIn.current.threadId !== threadId) openedIn.current = { order, threadId };
  const openAt = openAtFirstUnread && openedIn.current.order === "oldest" ? threadId : undefined;
  useEffect(() => {
    if (openAt === undefined) return;
    const unreadFrom = firstUnread.current;
    if (unreadFrom !== null) placeInView(unreadFrom, { block: "start" });
  }, [openAt]);
  const firstUnreadId = [...(root === undefined ? [] : [root]), ...shown].find((turn) =>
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
  return (
    <div className="mt-2 space-y-2" data-inbox-thread={threadId}>
      {root === undefined ? null : turnView(root)}
      {composerFirst ? composer : fold}
      {shown.length === 0 ? null : <div className="space-y-2">{shown.map(turnView)}</div>}
      {composerFirst ? fold : composer}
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
    <QuotableText
      onQuote={
        root === undefined || root.deleted !== null || sending
          ? undefined
          : (blocks) => quoteInto(threadSendKey(thread.thread_id), blocks)
      }
    >
      <ThreadTurns
        composer={composer}
        markNewest={markNewest}
        openAtFirstUnread={openAtFirstUnread}
        replies={replies}
        root={root}
        threadId={thread.thread_id}
        threadOn={threadOwner(thread)}
        turnActions={turnActions}
        unread={unreadWrites(thread, [...(root === undefined ? [] : [root]), ...replies])}
      />
    </QuotableText>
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
  const shown = usePageRead(commentsKey, comments);
  useInboxOpenResult(timing.open, comments.data, thread.thread_id);
  const replies = useMemo(
    () => (comments.data?.replies ?? []).map(commentTurn),
    [comments.data?.replies]
  );
  if (shown.replaced) {
    return <ThreadLoadError read={shown} what="thread" />;
  }
  if (comments.data === undefined) return <LoadingSkeleton label="Opening the thread" />;
  const root = comments.data.comment;
  return (
    <>
      <RefreshFailed className="mt-2" reads={[shown]} what="this thread" />
      <QuotableReplyThread
        composer={
          postDeletion(root) !== null ? (
            <KeptReplyToDeleted
              actor={root.author}
              landing={PANE_SCROLLER_SELECTOR}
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
    </>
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
    ...(comment.suggestion === null ? {} : { note: <TurnSuggestion comment={comment} /> }),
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
  const shown = usePageRead(messageKey, messages);
  useInboxOpenResult(timing.open, messages.data, thread.thread_id);
  if (shown.replaced) {
    return <ThreadLoadError read={shown} what="thread" />;
  }
  if (messages.data === undefined) return <LoadingSkeleton label="Opening the thread" />;
  const read = messages.data;
  const root = read.message;
  const rootTurn = messageTurn(root);
  const replies = (read.replies ?? []).map((message) => messageTurn(message));
  const last = newestAttempt([read.message, ...(read.replies ?? [])]);
  const target = root.target;
  return (
    <>
      <RefreshFailed className="mt-2" reads={[shown]} what="this thread" />
      <QuotableReplyThread
        composer={
          postDeletion(root) !== null ? (
            <KeptReplyToDeleted
              actor={root.author}
              landing={PANE_SCROLLER_SELECTOR}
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
    </>
  );
}

function AskThreadBody({
  artifactId,
  thread,
}: {
  artifactId: string | undefined;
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
  const shown = usePageRead(askThreadQuery(thread.thread_id).queryKey, read);
  useInboxOpenResult(
    open,
    read.isSuccess && read.data.ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id
  );
  if (shown.replaced) {
    return <ThreadLoadError read={shown} what="thread" />;
  }
  if (read.data === undefined) return <LoadingSkeleton label="Opening the thread" />;
  return (
    <div className="mt-2" data-inbox-thread={thread.thread_id} ref={markNewest}>
      <RefreshFailed reads={[shown]} what="this thread" />
      {}
      <AskCard
        ask={read.data.ask}
        initialThread={read.data}
        key={read.data.ask.id}
        owner={threadDocument(thread)}
        thread="inline"
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, read.data.replies ?? [])}
        variant="full"
      />
    </div>
  );
}

function ThreadLoadError({
  read,
  what,
}: {
  readonly read: PageRead;
  readonly what: string;
}): ReactNode {
  return (
    <div className="mt-2">
      <PageError message={`Could not load this ${what}.`} reads={[read]} />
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
  const options = agentMessagesQuery(sessionId);
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const messages = useQuery({
    ...options,
    queryFn: () => timing.read((press) => api.listAgentMessages(sessionId, press)),
  });
  const shown = usePageRead(options.queryKey, messages);
  const { agent, isPending } = useKnownAgent(sessionId);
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
  if (shown.replaced) {
    return <ThreadLoadError read={shown} what="conversation" />;
  }
  if (messages.data === undefined) return <LoadingSkeleton label="Opening the conversation" />;
  const newest = read === undefined ? undefined : ((read.replies ?? []).at(-1) ?? read.message);
  const replies = read?.replies ?? NO_REPLIES;
  const turn = (message: MessageWithTrees): ThreadTurn => {
    const withdrawn = withdrawnFromSession(message.deliveries, sessionId);
    const taken = message.deliveries?.filter((attempt) => attempt.accepted_as === "user_turn");
    const accepted = taken !== undefined && taken.length > 0;
    const latest = taken?.at(-1);
    const refused = latest === undefined ? undefined : acceptedAttemptFailure(latest);
    const answered =
      message.deliveries?.some((attempt) => attempt.reply_id != null) === true ||
      replies.some(
        (reply) =>
          reply.in_reply_to === message.id &&
          reply.author.kind === "session" &&
          reply.author.id === sessionId
      );
    return messageTurn(
      message,
      withdrawn || accepted ? (
        <LiveTurnNote
          answered={answered}
          refused={refused}
          sessionId={sessionId}
          withdrawn={withdrawn}
        />
      ) : undefined
    );
  };
  const turns = read === undefined ? [] : [read.message, ...(read.replies ?? [])].map(turn);
  const noDelivery = noDeliveryLine(agent?.capabilities ?? []);
  return (
    <>
      <RefreshFailed className="mt-2" reads={[shown]} what="this conversation" />
      <QuotableText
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
      >
        <ThreadTurns
          composer={
            agent === undefined || read === undefined || newest === undefined ? null : (
              <div data-inbox-agent-composer="">
                {noDelivery !== undefined ? (
                  <>
                    <p className={`mt-2 text-xs ${textMutedOnCanvas}`}>Takes no messages</p>
                    <p
                      className={`mt-1 text-sm ${dangerText}`}
                      data-testid="agent-takes-no-messages"
                    >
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
          openAtFirstUnread={openAtFirstUnread}
          replies={turns.slice(1)}
          root={turns[0]}
          threadId={thread.thread_id}
          threadOn={null}
          turnActions={turnActions}
          unread={unreadWrites(thread, turns)}
        />
      </QuotableText>
      {}
      {agent === undefined && !isPending ? (
        <p className={`mt-2 text-xs ${textMutedOnCanvas}`} data-testid="agent-session-ended">
          {ENDED_SESSION_LINE}
        </p>
      ) : null}
    </>
  );
}

function noReturn(): void {}

export interface ThreadBodyProps {
  openAtFirstUnread?: boolean;
  quote?: boolean;
  thread: MyReplyRow;
  turnActions?: TurnActions;
}

export function ThreadBody({
  openAtFirstUnread = false,
  quote = false,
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
      return <AskThreadBody artifactId={artifactId} thread={row} />;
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
  return (
    <div
      className={`border-t pt-2 ${borderDefault}`}
      data-inbox-thread-body={thread.kind}
      data-testid={`inbox-thread-${thread.kind}`}
    >
      {quote ? <ThreadQuote thread={thread} /> : null}
      {body()}
    </div>
  );
}
