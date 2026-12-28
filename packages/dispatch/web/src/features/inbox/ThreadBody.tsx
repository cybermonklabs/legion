import {
  inboxThreadRow,
  NO_ROUTE_ROLLING_RELEASE_MESSAGE,
} from "@legion/contracts/dispatch-api-constants";
import { DISPATCH_TIMING_GET_ROUTES } from "@legion/contracts/dispatch-api-limits";
import {
  type QueryClient,
  type QueryKey,
  type QueryObserverResult,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import {
  memo,
  type ReactNode,
  use,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
  useSyncExternalStore,
} from "react";

import { api, isNotOfferedYet } from "../../api/client";
import { agentConversationQuery, issueQuery } from "../../api/queries";
import { fetchOrder, trackQueryFetches } from "../../api/query-refresh";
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
  UserAgentStateInput,
} from "../../api/types";
import { afterComponents } from "../../components/after-components";
import { InboxOpenTextBox } from "../../components/InboxOpenTextBox";
import { LoadingSkeleton } from "../../components/LoadingSkeleton";
import { Timestamp } from "../../components/list/age";
import { useSending } from "../../hooks/useSending";
import { useE2EDrawnValue } from "../../lib/e2e-delay";
import { useInboxOpenElementTiming } from "../../lib/inbox-open-paint";
import { useNearCards } from "../../lib/near-cards";
import { INBOX_OPEN_NAMING_ATTRIBUTE } from "../../lib/timing-contract";
import { compareTimestamps } from "../../lib/timestamps";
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
import { type ComposerOwner, commentListKey } from "../conversation/composer-model";
import { composerNameOf } from "../conversation/composer-names";
import { rootOf } from "../conversation/conversation-model";
import { deliveryMode, noDeliveryLine } from "../conversation/delivery";
import { heldSends } from "../conversation/held-sends";
import { HeldUntilNear } from "../conversation/held-until-near";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { unsentDraftsOf } from "../conversation/unsent-drafts";
import { placeInView } from "../doc/readers-place";
import { useProjectArtifact } from "../document/useProjectArtifact";
import { AgentName } from "../refs/AgentName";
import {
  type AgentList,
  type AgentRow,
  registeredAgent,
  useAgentStates,
  useRegistrySettled,
} from "../refs/agent-registry";
import { PostBody } from "../refs/PostBody";
import { EditedMark } from "../refs/PostMarks";
import { buildAgentLivePath } from "../refs/page-routes";
import { type PostDeletion, postDeletion } from "../refs/post-marks";
import { ReadTogether } from "../refs/reference-reads-together";
import { WHOLE_TEXT } from "../refs/task-comments";
import { textSourceOf } from "../refs/text-references";
import { WorkspaceLink } from "../refs/WorkspaceLink";
import { type DwellRef, useDwell } from "../shell/useDwell";
import { useQueriesOnScreen } from "../shell/useQueriesOnScreen";
import { EarlierReplies } from "../threads/EarlierReplies";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { LaterReplies, useStagedReplies } from "../threads/staged-replies";
import { threadLayout, unreadWrites } from "../threads/thread-layout";
import { useThreadOrder } from "../threads/thread-order";
import { type RepliesOwner, useMarkThreadRead } from "../threads/useMarkThreadRead";
import { useWrites } from "../writes/write-store";
import { AskCard } from "./AskCard";
import { answerDraft } from "./answer-drafts";
import { DocumentThreadPlacementContext } from "./document-thread-placement";
import { useInboxOpenRead, useInboxOpenResult } from "./inbox-open-timing";
import { INBOX_THREAD_SEND } from "./inbox-row";
import {
  inboxAgentQuery,
  inboxCommentQuery,
  inboxMessageQuery,
  useInboxAskRead,
} from "./inbox-row-reads";
import { threadDocument, threadOwner } from "./list-row";
import { holdTheOpeningTurn } from "./opening-turn";
import { PANE_SCROLLER_SELECTOR } from "./ReadingView";
import { replyDraft } from "./reply-drafts";
import { ThreadOn } from "./ThreadOn";

interface ThreadTurn {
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
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  readonly note?: ReactNode;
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
      {quote}
    </blockquote>
  );
}

const ThreadTurnView = memo(function ThreadTurnView({
  first,
  threadOn,
  turn,
  unread,
}: {
  first?: boolean;
  threadOn: OpenAskOwner | null;
  turn: ThreadTurn;
  unread: boolean;
}): ReactNode {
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
            // biome-ignore lint/plugin/literal-style: INFRA-8370 R4 legacy: main's class, kept as is so LINUX-3826 draws nothing differently outside the Inbox open
            className={`rounded-full px-1.5 py-0.5 text-[10px] font-semibold uppercase ${badgePrimary.bg} ${badgePrimary.text}`}
          >
            New
          </span>
        ) : null}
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
  onOpen,
  turnView,
}: {
  folded: readonly ThreadTurn[];
  onOpen: () => void;
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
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
      onToggle={() => {
        if (drawn === null) onOpen();
        setDrawn((current) => (current === null ? 0 : null));
      }}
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
  composerWaits = false,
  dataAt,
  markNewest,
  openAtFirstUnread,
  replies,
  root,
  threadId,
  threadOn,
  unread,
}: {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  composer: ReactNode;
  composerWaits?: boolean;
  dataAt: number;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  threadId: string;
  threadOn: OpenAskOwner | null;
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
  const openedOldestFirst = openedIn.current.order === "oldest";
  const openAt = openAtFirstUnread && openedOldestFirst ? threadId : undefined;
  const placement = use(DocumentThreadPlacementContext);
  useLayoutEffect(() => {
    if (placement !== undefined) {
      placement.opened(threadId, openedOldestFirst ? firstUnread.current : null);
      return;
    }
    if (openAt === undefined) return;
    const unreadFrom = firstUnread.current;
    if (unreadFrom === null) return;
    placeInView(unreadFrom, { block: "start" });
    return holdTheOpeningTurn(unreadFrom);
  }, [openAt, openAtFirstUnread, openedOldestFirst, placement, threadId]);
  const firstUnreadId = [...(root === undefined ? [] : [root]), ...shown].find((turn) =>
    unread.has(turn.id)
  )?.id;
  const newestId = (replies.at(-1) ?? root)?.id;
  const later = useRef<HTMLDivElement>(null);
  const { drawn, finish } = useStagedReplies(
    shown,
    openAt !== undefined || (placement !== undefined && openedOldestFirst)
      ? firstUnreadId
      : undefined,
    threadId,
    dataAt,
    later
  );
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
          unread={unread.has(turn.id)}
        />
      </div>
    </div>
  );
  const fold = (
    <ThreadEarlierReplies
      folded={folded}
      key={`earlier-replies:${threadId}`}
      onOpen={finish}
      turnView={turnView}
    />
  );
  return (
    <div
      className="mt-2 space-y-2"
      data-inbox-thread={threadId}
      {...{ [INBOX_OPEN_NAMING_ATTRIBUTE]: composerWaits ? "" : undefined }}
    >
      {root === undefined ? null : turnView(root)}
      {composerFirst ? composer : fold}
      {shown.length === 0 ? null : (
        <>
          <div className="space-y-2">{drawn.map(turnView)}</div>
          <LaterReplies count={shown.length - drawn.length} place={later} />
        </>
      )}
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

const LIST_PROPS_READ: (keyof QueryObserverResult)[] = [
  "data",
  "dataUpdatedAt",
  "isError",
  "isPending",
  "isSuccess",
];

function useAgentThreadRead(
  thread: MyReplyAgentRow,
  replies: readonly MessageWithTrees[],
  onReadMark: () => void
): DwellRef {
  const writes = useWrites();
  const latest = useRef({ replies, onReadMark });
  latest.current = { replies, onReadMark };
  useEffect(
    () =>
      writes.onOutcome((outcome) => {
        if (
          outcome.kind !== "landed" ||
          outcome.write.target !== `read:agent:${thread.session.id}`
        ) {
          return;
        }
        const body = outcome.request?.body as UserAgentStateInput | undefined;
        const ids = body?.read_replies;
        if (
          Array.isArray(ids) &&
          ids.some((id) => latest.current.replies.some((reply) => reply.id === id))
        ) {
          latest.current.onReadMark();
        }
      }),
    [writes, thread.session.id]
  );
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
  dataAt,
  markNewest,
  openAtFirstUnread,
  replies,
  root,
  sending,
  thread,
}: {
  // biome-ignore lint/plugin/free-element-prop: INFRA-8370 R4 legacy: main's element prop; a typed design place would change this component's callers outside LINUX-3826
  composer: ReactNode;
  dataAt: number;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  replies: readonly ThreadTurn[];
  root: ThreadTurn | undefined;
  sending: boolean;
  thread: MyReplyThreadRow;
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
        dataAt={dataAt}
        markNewest={markNewest}
        openAtFirstUnread={openAtFirstUnread}
        replies={replies}
        root={root}
        threadId={thread.thread_id}
        threadOn={threadOwner(thread)}
        unread={unreadWrites(thread, [...(root === undefined ? [] : [root]), ...replies])}
      />
    </QuotableText>
  );
}

function CommentThreadBody({
  documentProject,
  openAtFirstUnread,
  owner: given,
  thread,
}: {
  documentProject?: string;
  openAtFirstUnread: boolean;
  owner: ThreadOwner | undefined;
  thread: MyReplyThreadRow;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  // Control: the owner's whole comment list, read and filtered to this thread as `main` does.
  const listOwner = given;
  const focusedKey = inboxCommentQuery(thread.thread_id).queryKey;
  const controlKey =
    listOwner === undefined
      ? focusedKey
      : [...commentListKey(listOwner), "owner-wide-control", thread.thread_id];
  const timing = useInboxOpenRead(
    controlKey,
    listOwner === undefined
      ? DISPATCH_TIMING_GET_ROUTES.comment
      : listOwner.kind === "issue"
        ? DISPATCH_TIMING_GET_ROUTES.issueComments
        : DISPATCH_TIMING_GET_ROUTES.artifactComments
  );
  type Focused = Awaited<ReturnType<typeof api.getComment>>;
  const comments = useQuery({
    queryKey: controlKey,
    queryFn: (): Promise<Focused> =>
      listOwner === undefined
        ? timing.read((press) => api.getComment(thread.thread_id, press))
        : timing
            .read((press) =>
              listOwner.kind === "issue"
                ? api.listComments(listOwner.issueKey, undefined, press)
                : api.listArtifactComments(listOwner.artifactId, press)
            )
            .then((list) => {
              const byId = new Map(list.map((comment) => [comment.id, comment]));
              const root = byId.get(thread.thread_id);
              if (root === undefined) throw new Error("the thread's root is not in its owner list");
              const replies = list
                .filter((c) => c.id !== root.id && rootOf(byId, c).id === root.id)
                .sort(
                  (left, right) =>
                    compareTimestamps(left.created_at, right.created_at) ||
                    left.id.localeCompare(right.id)
                );
              return { comment: root, replies } as unknown as Focused;
            }),
  });
  const rootArtifact = comments.data?.comment.artifact_id ?? null;
  const owner: ThreadOwner | undefined =
    given ??
    (documentProject === undefined || rootArtifact === null
      ? undefined
      : { artifactId: rootArtifact, kind: "artifact", project: documentProject });
  const markNewest = useThreadRead(
    thread,
    owner === undefined
      ? undefined
      : owner.kind === "issue"
        ? { issue: owner.issueKey }
        : { artifact: owner.artifactId }
  );
  const issueKey = owner?.kind === "issue" ? owner.issueKey : undefined;
  const issue = useQuery({ ...issueQuery(issueKey), enabled: issueKey !== undefined });
  useInboxOpenResult(timing.open, comments.data, thread.thread_id);
  const replies = useMemo(
    () => (comments.data?.replies ?? []).map(commentTurn),
    [comments.data?.replies]
  );
  const placement = use(DocumentThreadPlacementContext);
  const gaveUp = comments.isError;
  const out = comments.isPending;
  useEffect(() => {
    if (gaveUp) placement?.failed(thread.thread_id);
  }, [gaveUp, placement, thread.thread_id]);
  useEffect(
    () => (out ? placement?.reading(thread.thread_id) : undefined),
    [out, placement, thread.thread_id]
  );
  if (comments.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (comments.isError) {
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
        ) : owner === undefined ? null : (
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
      dataAt={comments.dataUpdatedAt}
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
  rootTurn: ThreadTurn,
  replies: readonly ThreadTurn[],
  markNewest: DwellRef,
  openAtFirstUnread: boolean,
  sending: boolean
): Omit<Parameters<typeof QuotableReplyThread>[0], "composer" | "dataAt"> {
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
}: {
  issueKey: string;
  openAtFirstUnread: boolean;
  thread: MyReplyThreadRow;
}): ReactNode {
  const { sending } = useSending(threadSendKey(thread.thread_id));
  const markNewest = useThreadRead(thread, { issue: issueKey });
  const issue = useQuery(issueQuery(issueKey));
  const options = inboxMessageQuery(issueKey, thread.thread_id);
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.issueMessage);
  const messages = useQuery(inboxMessageQuery(issueKey, thread.thread_id, timing.read));
  useInboxOpenResult(timing.open, messages.data, thread.thread_id);
  if (messages.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (messages.isError) {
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
      dataAt={messages.dataUpdatedAt}
      {...issueThreadTurns(thread, rootTurn, replies, markNewest, openAtFirstUnread, sending)}
    />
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
  useInboxOpenResult(
    open,
    read.isSuccess && read.data.ask.id === thread.thread_id ? read.data : undefined,
    thread.thread_id
  );
  if (read.isPending) return <LoadingSkeleton label="Opening the thread" />;
  if (read.isError) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this thread.</p>;
  }
  return (
    <div className="mt-2" data-inbox-thread={thread.thread_id} ref={markNewest}>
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

const AgentThreadView = memo(function AgentThreadView({
  dataAt,
  live,
  markNewest,
  openAtFirstUnread,
  read: answered,
  thread,
}: {
  dataAt: number;
  live: AgentList<AgentRow>;
  markNewest: DwellRef;
  openAtFirstUnread: boolean;
  read: MessageRead | undefined;
  thread: MyReplyAgentRow;
}): ReactNode {
  const read = useE2EDrawnValue(answered);
  const sessionId = thread.session.id;
  const agent = registeredAgent(live.agents, sessionId);
  const endedBox = useInboxOpenElementTiming();
  const scoped = endedBox !== undefined;
  const names = useMemo(() => ({ sessions: [sessionId] }), [sessionId]);
  const { settled } = useRegistrySettled(names, scoped);
  const composerWaits = scoped && !settled && agent === undefined;
  const ended = agent === undefined && !live.isPending;
  const endedClass = `mt-2 text-xs ${textMutedOnCanvas}`;
  const sendKey = threadSendKey(thread.thread_id);
  const hold = useSending(sendKey);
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
          composerWaits={composerWaits}
          dataAt={dataAt}
          markNewest={markNewest}
          openAtFirstUnread={openAtFirstUnread}
          replies={turns.slice(1)}
          root={turns[0]}
          threadId={thread.thread_id}
          threadOn={null}
          unread={unreadWrites(thread, turns)}
        />
      </QuotableText>
      {!ended ? null : endedBox === undefined ? (
        <p className={endedClass} data-testid="agent-session-ended">
          {ENDED_SESSION_LINE}
        </p>
      ) : (
        <InboxOpenTextBox
          attributes={{
            "data-inbox-thread-ended": thread.thread_id,
            "data-testid": "agent-session-ended",
          }}
          className={endedClass}
          element="div"
          identifier={endedBox}
          shows={[ENDED_SESSION_LINE]}
        >
          {ENDED_SESSION_LINE}
        </InboxOpenTextBox>
      )}
    </>
  );
});

function AgentThreadBody({
  openAtFirstUnread,
  thread,
}: {
  openAtFirstUnread: boolean;
  thread: MyReplyAgentRow;
}): ReactNode {
  const sessionId = thread.session.id;
  const client = useQueryClient();
  useLayoutEffect(() => {
    trackQueryFetches(client);
  }, [client]);
  const options = inboxAgentQuery(sessionId);
  const focusedOptions = agentConversationQuery(sessionId, thread.thread_id);
  const listOrder = fetchOrder(client, options.queryKey).answered;
  const focusedOrder = fetchOrder(client, focusedOptions.queryKey);
  const rootId = thread.thread_id;
  const drewByRoot = useRef(false);
  const listDrawsNothing = useCallback(() => {
    const listKey = inboxAgentQuery(sessionId).queryKey;
    const list = client.getQueryState<readonly MessageRead[]>(listKey);
    return (
      drewByRoot.current &&
      list?.status === "success" &&
      list.data?.some((candidate) => candidate.message.id === rootId) === false &&
      fetchOrder(client, agentConversationQuery(sessionId, rootId).queryKey).started >
        fetchOrder(client, listKey).started
    );
  }, [client, rootId, sessionId]);
  const subscribe = useCallback(
    (onChange: () => void) =>
      client.getQueryCache().subscribe((event) => {
        if (event.type !== "updated") return;
        const key = event.query.queryKey;
        if (key[0] !== "agents" || key[1] !== sessionId || key[2] !== "messages") return;
        const action = event.action;
        if (action.type === "success" && key.length === 3 && listDrawsNothing()) return;
        if (action.type === "error" || (action.type === "success" && action.manual !== true)) {
          onChange();
        }
      }),
    [client, listDrawsNothing, sessionId]
  );
  useSyncExternalStore(subscribe, () =>
    Math.max(
      fetchOrder(client, options.queryKey).answered,
      fetchOrder(client, focusedOptions.queryKey).answered,
      fetchOrder(client, focusedOptions.queryKey).refused
    )
  );
  const timing = useInboxOpenRead(options.queryKey, DISPATCH_TIMING_GET_ROUTES.live);
  const messages = useQuery({
    ...inboxAgentQuery(sessionId, timing.read),
    notifyOnChangeProps: () => (listDrawsNothing() ? [] : LIST_PROPS_READ),
  });
  const live = useAgentStates({ sessions: [sessionId] });
  const listed = messages.data?.find((candidate) => candidate.message.id === thread.thread_id);
  const evicted = messages.isSuccess && listed === undefined;
  const byRoot = evicted || Math.max(focusedOrder.answered, focusedOrder.refused) > listOrder;
  const [readMark, setReadMark] = useState({ root: thread.thread_id, landed: false });
  if (readMark.root !== thread.thread_id) {
    setReadMark({ root: thread.thread_id, landed: false });
  }
  const marked = readMark.root === thread.thread_id && readMark.landed;
  const focused = useQuery({
    ...focusedOptions,
    enabled: byRoot || marked,
    staleTime: byRoot ? 0 : Number.POSITIVE_INFINITY,
  });
  useEffect(() => {
    if (marked && evicted && focusedOrder.started <= listOrder) {
      void focused.refetch({ cancelRefetch: false });
    }
  }, [marked, evicted, focusedOrder.started, listOrder, focused.refetch]);
  const held = useRef<
    | {
        readonly order: number;
        readonly at: number;
        readonly data: readonly MessageRead[];
        readonly read: MessageRead;
      }
    | undefined
  >(undefined);
  useEffect(() => {
    if (!byRoot && listed !== undefined && messages.data !== undefined) {
      held.current = {
        order: listOrder,
        at: messages.dataUpdatedAt,
        data: messages.data,
        read: listed,
      };
    }
  }, [byRoot, listed, messages.data, messages.dataUpdatedAt, listOrder]);
  const last = held.current?.read.message.id === thread.thread_id ? held.current : undefined;
  const since = listed === undefined ? (last?.order ?? 0) : listOrder;
  const answered = byRoot && focused.isSuccess && focusedOrder.answered > since;
  const refused = byRoot && focused.isError && focusedOrder.refused > since;
  const drawn = byRoot
    ? answered
      ? focused.data
      : refused
        ? undefined
        : last?.data
    : messages.data;
  const drawnAt = byRoot
    ? answered
      ? focused.dataUpdatedAt
      : (last?.at ?? 0)
    : messages.dataUpdatedAt;
  const read: MessageRead | undefined =
    byRoot && !answered
      ? last?.read
      : drawn?.find((candidate) => candidate.message.id === thread.thread_id);
  useInboxOpenResult(
    timing.open,
    messages.isSuccess && read !== undefined ? drawn : undefined,
    thread.thread_id
  );
  const markNewest = useAgentThreadRead(thread, read?.replies ?? NO_REPLIES, () => {
    if (!byRoot && listed !== undefined) {
      client.setQueryData(focusedOptions.queryKey, [listed]);
    }
    setReadMark({ root: thread.thread_id, landed: true });
  });
  const drawsByRoot =
    byRoot &&
    !messages.isPending &&
    !messages.isError &&
    !refused &&
    (answered || read !== undefined);
  useLayoutEffect(() => {
    drewByRoot.current = drawsByRoot;
  });
  if (messages.isPending || (byRoot && !answered && !refused && read === undefined)) {
    return <LoadingSkeleton label="Opening the conversation" />;
  }
  if (refused && isNotOfferedYet(focused.error)) {
    return (
      <p className={`mt-2 text-sm ${dangerText}`} role="status">
        {NO_ROUTE_ROLLING_RELEASE_MESSAGE}
      </p>
    );
  }
  if (messages.isError || refused) {
    return <p className={`mt-2 text-sm ${dangerText}`}>Could not load this conversation.</p>;
  }
  return (
    <AgentThreadView
      dataAt={drawnAt}
      live={live}
      markNewest={markNewest}
      openAtFirstUnread={openAtFirstUnread}
      read={read}
      thread={thread}
    />
  );
}

function noReturn(): void {}

export interface ThreadBodyProps {
  openAtFirstUnread?: boolean;
  quote?: boolean;
  thread: MyReplyRow;
}

function ownReads(row: MyReplyThreadRow | MyReplyAgentRow): readonly QueryKey[] {
  if (row.kind === "agent") {
    return [
      inboxAgentQuery(row.session.id).queryKey,
      agentConversationQuery(row.session.id, row.thread_id).queryKey,
    ];
  }
  if (row.kind === "ask") return [];
  if (row.kind === "message") {
    return row.issue === undefined
      ? []
      : [inboxMessageQuery(row.issue.key, row.thread_id).queryKey];
  }
  return [inboxCommentQuery(row.thread_id).queryKey];
}

export function ThreadBody({
  openAtFirstUnread = false,
  quote = false,
  thread,
}: ThreadBodyProps): ReactNode {
  const row = inboxThreadRow(thread);
  const [, ownReadsRef] = useQueriesOnScreen(ownReads(row));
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
      return <AgentThreadBody openAtFirstUnread={openAtFirstUnread} thread={row} />;
    }
    if (row.kind === "ask") {
      return <AskThreadBody artifactId={artifactId} thread={row} />;
    }
    const issueKey = row.issue?.key;
    if (row.kind === "message") {
      return issueKey === undefined ? null : (
        <MessageThreadBody issueKey={issueKey} openAtFirstUnread={openAtFirstUnread} thread={row} />
      );
    }
    if (issueKey !== undefined) {
      return (
        <CommentThreadBody
          openAtFirstUnread={openAtFirstUnread}
          owner={{ issueKey, kind: "issue" }}
          thread={row}
        />
      );
    }
    if (document === undefined || (artifactId === undefined && artifact.isError)) return null;
    return (
      <CommentThreadBody
        documentProject={document.project}
        openAtFirstUnread={openAtFirstUnread}
        owner={
          artifactId === undefined
            ? undefined
            : { artifactId, kind: "artifact", project: document.project }
        }
        thread={row}
      />
    );
  };
  return (
    <div
      ref={ownReadsRef}
      className={`border-t pt-2 ${borderDefault}`}
      data-inbox-thread-body={thread.kind}
      data-testid={`inbox-thread-${thread.kind}`}
    >
      {quote ? <ThreadQuote thread={thread} /> : null}
      {body()}
    </div>
  );
}
