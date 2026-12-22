import {
  type QueryKey,
  type QueryKeyWithDataTag,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import type { ReactNode } from "react";
import { Link } from "react-router-dom";

import { askThreadQuery, myRepliesKey } from "../../api/queries";
import type {
  Actor,
  AskRead,
  CommentRead,
  CommentWithTrees,
  DisplayTree,
  IssueDetails,
  MessageRead,
  MessageWithTrees,
  MyReplyRow,
} from "../../api/types";
import { Timestamp } from "../../components/list/age";
import { useSending } from "../../hooks/useSending";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { newestAttempt } from "../agents/exchange-delivery";
import type { AskPalette } from "../ask-body/ask-text";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode } from "../conversation/delivery";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { useApprovalCardState } from "../inbox/ApprovalRequestReview";
import { AskCard } from "../inbox/AskCard";
import { AskAssignWritesProvider } from "../inbox/AssignToMe";
import { AskSnoozeWritesProvider } from "../inbox/useAskSnooze";
import { useIssuePageChoice } from "../issue-page/choice";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { useAgentText } from "../refs/AgentName";
import { CachedNaming } from "../refs/agent-registry";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { unreadWrites } from "../threads/thread-layout";
import { rowText, textMarks } from "./row-text";

/**
 * A thread of what waits on the reader (dispatch://INFRA-5702/spec#b-r-in-place): a row of the
 * reader's unread `me/replies`, read through its thread's own route - the ask, the comment or the
 * message - and never through the issue's whole comments or messages list. It draws the thread's
 * first entry and each write the reader has not read, each whole, the reply control the Inbox
 * draws for that kind of thread, and a link to the whole thread at its own address. Drawing it
 * marks nothing read: a reply the reader sends moves their read mark as their own write does,
 * and the item leaves.
 */

/** The texts a thread's own read holds of what its item draws, which name what the thread cites:
 *  the root's body - an ask's question - and each reply's body. */
function threadTexts(
  root: string,
  replies: readonly { readonly body: string }[] | null | undefined
): readonly string[] {
  return [root, ...(replies ?? []).map((reply) => reply.body)];
}

const askTexts = (read: AskRead) => threadTexts(read.ask.question, read.replies);
const commentTexts = (read: CommentRead) => threadTexts(read.comment.body, read.replies);
const messageTexts = (read: MessageRead) => threadTexts(read.message.body, read.replies);

/** A thread's own read as `useQueries` takes it: `Read` under `Key`, selected into the thread's
 *  texts, its key tagged with what it holds as `queryOptions` tags one. */
type ThreadTextsRead<Read, Key extends QueryKey> = UseQueryOptions<
  Read,
  Error,
  readonly string[],
  Key
> &
  QueryKeyWithDataTag<Key, Read, Error>;

/** The read of a thread's own route, the one this item draws from, answering its texts
 *  (`threadTexts`) from that kind's own read, by the row's kind: Dashboard waits on it before it
 *  asks for the names those texts cite. Each `select` is one function for every render, so a read
 *  is selected again only when it changes, and a read that changes shape fails to type-check
 *  rather than answering no texts. Its type is written out, with the key type each kind's own
 *  query infers: the inferred type names a file inside TanStack Query's core, which this package
 *  does not depend on, so its declaration could not be written (TS2742). */
export function threadQuery(
  issueKey: string,
  row: Pick<MyReplyRow, "kind" | "thread_id">
):
  | ThreadTextsRead<AskRead, string[]>
  | ThreadTextsRead<MessageRead, (string | undefined)[]>
  | ThreadTextsRead<CommentRead, (string | undefined)[]> {
  switch (row.kind) {
    case "ask":
      return { ...askThreadQuery(row.thread_id), select: askTexts };
    case "message":
      return { ...messageQuery(issueKey, row.thread_id), ...EVENT_FRESH, select: messageTexts };
    default:
      return { ...commentQuery(row.thread_id), ...EVENT_FRESH, select: commentTexts };
  }
}

/** One write of a thread as the item draws it. */
interface Entry {
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly id: string;
  readonly tree?: DisplayTree;
}

/** The writes of `entries` the reader has not read: each the thread's row reads as unread
 *  (`unreadWrites`, the one rule every surface reads it by) that the reader did not write. */
function unreadEntries<Write extends Entry>(
  row: MyReplyRow,
  entries: readonly Write[],
  viewer: string | undefined
): readonly Write[] {
  const unread = unreadWrites(row, entries);
  return entries.filter(
    (entry) => unread.has(entry.id) && !(entry.author.kind === "user" && entry.author.id === viewer)
  );
}

function EntryView({ entry, source }: { entry: Entry; source: TextSource | undefined }): ReactNode {
  const text = useAgentText(entry.author);
  return (
    <li className="space-y-1" data-thread-entry={entry.id}>
      <p className={`text-xs ${pageQuietText}`} {...pageChrome}>
        <span className={`font-medium ${pageMutedText}`} {...authorText}>
          {text.author(entry.author)}
        </span>
        {" · "}
        <Timestamp at={entry.created_at} />
      </p>
      <div className={`text-sm ${pageInkText}`}>
        <RowText markdown={entry.body} source={source} tabStops tree={entry.tree} />
      </div>
    </li>
  );
}

function ThreadLink({ to }: { to: string }): ReactNode {
  // On the new page the link opens the thread's record in Threads, `/issues/<KEY>/threads/<id>`
  // with the key and the id of the thread's own address (dispatch://INFRA-5704/spec#b-r-addresses,
  // R12): a thread's record goes by its ask's, its first comment's or its root message's id. On
  // today's page it keeps the thread's own address.
  const [page] = useIssuePageChoice();
  const own = /^\/issues\/([^/]+)\/(?:asks|comments|messages)\/([^/?#]+)$/.exec(to);
  if (page === "outline" && own !== null) {
    const record = buildIssuePath({ key: own[1] ?? "", kind: "threads", record: own[2] ?? "" });
    return (
      <Link
        className={`text-xs font-medium underline ${pageMutedText}`}
        to={record}
        {...pageChrome}
      >
        {DASHBOARD_WORDS.thread_link}
      </Link>
    );
  }
  return (
    <Link className={`text-xs font-medium underline ${pageMutedText}`} to={to} {...pageChrome}>
      {DASHBOARD_WORDS.thread_link}
    </Link>
  );
}

/** Where a reply's send is held, by the thread it answers. */
export function replySendKey(threadId: string): readonly unknown[] {
  return ["dashboard-thread-reply", threadId];
}

const noReturn = (): void => {};

/** A comment's or a message's thread, from its own read (`CommentThread`, `MessageThread`): the
 *  root and each reply the reader has not read, the Inbox's reply control for the thread, in the
 *  palette of the page it is drawn on - or, where the root's author deleted it, the reply a draft
 *  kept for it - and the link to it. */
function ReplyThread({
  closed,
  issueKey,
  palette,
  parentKind,
  readQuery,
  replies,
  root,
  thread,
}: {
  closed: boolean;
  issueKey: string;
  palette: AskPalette;
  /** What the root is, which names each entry's source, the reply's parent and the address. */
  parentKind: "comment" | "message";
  /** The thread's own read (`commentQuery`, `messageQuery`), which a sent reply reads again. */
  readQuery: { readonly queryKey: QueryKey };
  /** The replies the reader has not read. */
  replies: readonly (CommentWithTrees | MessageWithTrees)[];
  root: CommentWithTrees | MessageWithTrees;
  /** How a reply into a targeted message's thread is delivered. */
  thread?: ReplyTarget["thread"];
}): ReactNode {
  const queryClient = useQueryClient();
  // Quote reply (`threads/quote-reply.ts`): the thread's words go into its reply
  // box, while the root takes a reply and none of the box's is out.
  const { sending } = useSending(replySendKey(root.id));
  const entry = (post: CommentWithTrees | MessageWithTrees) => (
    <EntryView
      entry={{ ...post, tree: post.body_tree }}
      key={post.id}
      source={textSourceOf(parentKind, post.id, post.issue_key, post.question_document)}
    />
  );
  return (
    // The thread's writes and the shared reply box are not the page's words, so the item wears
    // the mark of a value, as the margin's own cards do (`IssueMargin.tsx`); each entry's line
    // and the link mark the page's own words inside it (`EntryView`, `ThreadLink`).
    <div className="space-y-2" {...authorText}>
      <QuotableText
        onQuote={
          postDeletion(root) !== null || sending
            ? undefined
            : (blocks) => quoteInto(replySendKey(root.id), blocks)
        }
      >
        <ol className="space-y-2">
          {entry(root)}
          {replies.map(entry)}
        </ol>
      </QuotableText>
      {postDeletion(root) !== null ? (
        <KeptReplyToDeleted
          actor={root.author}
          agentNames="cache"
          mutationKey={replySendKey(root.id)}
          parentKind={parentKind}
        />
      ) : (
        <MentionComposer
          agentNames="cache"
          box="inbox-thread-reply"
          closed={closed}
          inline
          mutationKey={replySendKey(root.id)}
          onClose={noReturn}
          onSent={() => {
            void queryClient.invalidateQueries({ queryKey: readQuery.queryKey });
            void queryClient.invalidateQueries({ queryKey: myRepliesKey });
          }}
          owner={{ issueKey, kind: "issue" }}
          palette={palette}
          replyParent={root}
          replyTo={{
            actor: root.author,
            excerpt: "",
            id: root.id,
            parentKind,
            questionDocument: root.question_document,
            ...(thread === undefined ? {} : { thread }),
          }}
          standing
        />
      )}
      <ThreadLink to={buildIssuePath({ id: root.id, key: issueKey, kind: parentKind })} />
    </div>
  );
}

function CommentThread({
  closed,
  issueKey,
  palette,
  row,
  viewer,
}: {
  closed: boolean;
  issueKey: string;
  palette: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  const read = useQuery({ ...commentQuery(row.thread_id), ...EVENT_FRESH }).data;
  if (read === undefined) return null;
  const root = read.comment;
  return (
    <ReplyThread
      closed={closed}
      issueKey={issueKey}
      palette={palette}
      parentKind="comment"
      readQuery={commentQuery(root.id)}
      replies={unreadEntries(row, read.replies ?? [], viewer)}
      root={root}
    />
  );
}

function MessageThread({
  closed,
  issueKey,
  palette,
  row,
  viewer,
}: {
  closed: boolean;
  issueKey: string;
  palette: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  const read = useQuery({ ...messageQuery(issueKey, row.thread_id), ...EVENT_FRESH }).data;
  if (read === undefined) return null;
  const root = read.message;
  const all = read.replies ?? [];
  // A reply into a targeted thread is delivered as the thread's newest attempt was, which is how
  // the Inbox's thread addresses one.
  const last = newestAttempt([root, ...all]);
  const target = root.target;
  return (
    <ReplyThread
      closed={closed}
      issueKey={issueKey}
      palette={palette}
      parentKind="message"
      readQuery={messageQuery(issueKey, root.id)}
      replies={unreadEntries(row, all, viewer)}
      root={root}
      thread={
        target === null || target === undefined
          ? undefined
          : { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target }
      }
    />
  );
}

/** An ask's unread thread entries in the shared card, followed by its thread link. */
function AskThreadItem({
  issue,
  issueKey,
  palette,
  row,
  viewer,
}: {
  issue: IssueDetails | undefined;
  issueKey: string;
  palette: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  const read = useQuery(askThreadQuery(row.thread_id));
  const { approvalAwaits, approvalState } = useApprovalCardState(read.data?.ask, issue);
  if (read.data === undefined) return null;
  const { ask } = read.data;
  const replies = unreadEntries(row, read.data.replies ?? [], viewer);
  const replyIds = new Set(replies.map((reply) => reply.id));
  return (
    <div className="space-y-2" {...authorText}>
      <AskAssignWritesProvider>
        <AskSnoozeWritesProvider issueKey={issueKey}>
          <AskCard
            agentNames="cache"
            approvalAwaits={approvalAwaits}
            approvalState={approvalState}
            ask={ask}
            head={{
              issue: { key: issueKey, status: issue?.status, title: issue?.title },
              priority:
                issue === undefined
                  ? undefined
                  : {
                      priority: issue.priority,
                      priority_from: issue.priority_from,
                      resolved_priority: issue.resolved_priority,
                      urgentMark: palette === "page" ? "bars" : "square",
                    },
              actions: {
                assigns: issue !== undefined,
                openPage: buildIssuePath({ id: ask.id, key: issueKey, kind: "ask" }),
                snoozes: true,
                unassigned: issue?.assignee === null,
                viewer,
              },
            }}
            initialThread={read.data}
            initialThreadUpdatedAt={read.dataUpdatedAt}
            marks={textMarks}
            palette={palette}
            renderText={rowText}
            replyBody={(reply) => (
              <RowText
                markdown={reply.body}
                source={textSourceOf("comment", reply.id, reply.issue_key, reply.question_document)}
                tabStops
                tree={reply.body_tree}
              />
            )}
            replyIds={replyIds}
            unread={replyIds}
          />
        </AskSnoozeWritesProvider>
      </AskAssignWritesProvider>
      <ThreadLink to={buildIssuePath({ id: ask.id, key: issueKey, kind: "ask" })} />
    </div>
  );
}

/** One thread item, by its kind. A row of any other kind draws nothing here. Its text names,
 *  including its citations and reply quote, stay passive (`CachedNaming`), as Dashboard's
 *  `agentNames="cache"` convention requires. A draft's addressed parties still read their states. */
export function ThreadItem({
  closed,
  issue,
  issueKey,
  palette = "main",
  row,
  viewer,
}: {
  /** The issue is closed, which takes replies all the same; the composer says so itself. */
  closed: boolean;
  /** The issue facts supplied to an ask card's head. */
  issue?: IssueDetails;
  issueKey: string;
  /** The palette for the ask card or a comment or message's reply control. */
  palette?: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  let thread: ReactNode;
  switch (row.kind) {
    case "ask":
      thread = (
        <AskThreadItem
          issue={issue}
          issueKey={issueKey}
          palette={palette}
          row={row}
          viewer={viewer}
        />
      );
      break;
    case "comment":
      thread = (
        <CommentThread
          closed={closed}
          issueKey={issueKey}
          palette={palette}
          row={row}
          viewer={viewer}
        />
      );
      break;
    case "message":
      thread = (
        <MessageThread
          closed={closed}
          issueKey={issueKey}
          palette={palette}
          row={row}
          viewer={viewer}
        />
      );
      break;
    default:
      return null;
  }
  return <CachedNaming.Provider value={true}>{thread}</CachedNaming.Provider>;
}
