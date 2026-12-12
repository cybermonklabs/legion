import {
  type QueryKey,
  type QueryKeyWithDataTag,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type FieldsetHTMLAttributes, type ReactNode, useState } from "react";
import { Link } from "react-router-dom";

import { askThreadQuery, myRepliesKey } from "../../api/queries";
import type {
  Actor,
  AskRead,
  CommentRead,
  CommentWithTrees,
  DisplayTree,
  MessageRead,
  MessageWithTrees,
  MyReplyRow,
} from "../../api/types";
import { useSending } from "../../hooks/useSending";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { newestAttempt } from "../agents/exchange-delivery";
import { AskAvatar } from "../ask-body/ask-agent";
import type { AskPalette } from "../ask-body/ask-text";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode } from "../conversation/delivery";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import type { AskCardHead } from "../inbox/AskCard";
import { authorText, pageChrome } from "../issue/text-marks";
import { AskRowCard, useIssueRowAsk } from "../issue-page/AskRowCard";
import { useIssuePageChoice } from "../issue-page/choice";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { useAgentText } from "../refs/AgentName";
import { agentsQuery, EMPTY_AGENTS } from "../refs/agent-registry";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { commentQuery, EVENT_FRESH, messageQuery } from "../refs/reference-target";
import { Timestamp } from "../refs/Timestamp";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { quoteInto } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { unreadWrites } from "../threads/thread-layout";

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

/** One write of a thread on Dashboard: its author's avatar and name, when it was written, and
 *  its words under them, laid on the design's named indent - a 20 px mark, 8 px, then the words
 *  - exactly as a reply of the card is (`inbox/AskThread.tsx`'s reply; the design's Part 5,
 *  21.2 rules 1 and 5, "A person or agent is the avatar and the name"; the triage's item 45). */
function EntryView({
  entry,
  palette,
  source,
}: {
  entry: Entry;
  /** The palette the item is drawn in, which its avatar's tile takes. */
  palette: AskPalette;
  source: TextSource | undefined;
}): ReactNode {
  const text = useAgentText();
  return (
    <li className="grid grid-cols-[1.25rem_minmax(0,1fr)] gap-x-2" data-thread-entry={entry.id}>
      <p className={`col-span-2 flex min-w-0 items-center gap-2 text-xs ${pageQuietText}`}>
        <AskAvatar actor={entry.author} tone={palette} />
        {/* The name, the "·" and the time are one run of words, so the line's own gaps never
            stand in place of the spaces they hold (the triage's item 24). */}
        <span className="min-w-0" {...pageChrome}>
          <span className={`font-medium ${pageMutedText}`} {...authorText}>
            {text.author(entry.author)}
          </span>
          {" · "}
          <Timestamp at={entry.created_at} />
        </span>
      </p>
      <div className={`col-start-2 mt-1 text-sm ${pageInkText}`}>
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

/** What a reply box takes as the reader reaching for it (`useReachedAgents`): its focus, a pointer
 *  that moves over it, and a touch. */
type ReachHandlers = Pick<
  FieldsetHTMLAttributes<HTMLFieldSetElement>,
  "onFocus" | "onPointerMove" | "onTouchStart"
>;

/** The agents a reply's mentions offer, from the client's cache of `GET /api/v1/agents`: the read
 *  is enabled only once the reader reaches for the reply control - by focus, a pointer moved over
 *  it, or touch (`reachedBy`, on the box around the control) - so drawing it sends none (R8). A
 *  pointer the box is drawn under has not reached for it: where an opened record takes the place
 *  of the list row the reader pressed, the record's reply box can stand where the row stood, and
 *  the browser sends `pointerenter` to it as it lays the record out under the still pointer, but
 *  `pointermove` only once the pointer itself moves. */
function useReachedAgents(): { agents: typeof EMPTY_AGENTS; reachedBy: ReachHandlers } {
  const [reached, setReached] = useState(false);
  const agents = useQuery({ ...agentsQuery(), enabled: reached }).data ?? EMPTY_AGENTS;
  const reach = () => setReached(true);
  return { agents, reachedBy: { onFocus: reach, onPointerMove: reach, onTouchStart: reach } };
}

export { useReachedAgents };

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
  const { agents, reachedBy } = useReachedAgents();
  // Quote reply (`threads/quote-reply.ts`): the thread's words go into its reply
  // box, while the root takes a reply and none of the box's is out.
  const { sending } = useSending(replySendKey(root.id));
  const entry = (post: CommentWithTrees | MessageWithTrees) => (
    <EntryView
      entry={{ ...post, tree: post.body_tree }}
      key={post.id}
      palette={palette}
      source={textSourceOf(parentKind, post.id, post.issue_key)}
    />
  );
  return (
    // The thread's writes and the shared reply box are not the page's words, so the item wears
    // the mark of a value, as the margin's own cards do (`IssueMargin.tsx`); each entry's line
    // and the link mark the page's own words inside it (`EntryView`, `ThreadLink`).
    <div className="space-y-3" {...authorText}>
      <QuotableText
        onQuote={
          postDeletion(root) !== null || sending
            ? undefined
            : (blocks) => quoteInto(replySendKey(root.id), blocks)
        }
      >
        <ol className="space-y-4">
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
        <fieldset className="m-0 min-w-0 border-0 p-0" {...reachedBy}>
          <MentionComposer
            agentNames="cache"
            agents={agents}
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
              ...(thread === undefined ? {} : { thread }),
            }}
            standing
          />
        </fieldset>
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

/**
 * An ask's thread on Dashboard's list, as the one ask card (`issue-page/AskRowCard`, the
 * design's 9.1 and 17.7): the card draws the ask, its head with the kind and the state, its
 * thread and the box the reader writes in, so this list rebuilds none of them and every host of
 * the card on the page draws the same one. A settled ask the reader took part in reaches the
 * list as a thread row, and the card draws its record and its state there (rows 22 and 23).
 *
 * The card is seeded from the one read of the issue's asks with their threads that every host
 * on the page shares (`useIssueRowAsk`), so it reads no thread of its own; until that read
 * answers the item draws nothing.
 */
function AskThreadItem({
  issueKey,
  priority,
  row,
  unassigned,
  urgentMark,
}: {
  issueKey: string;
  /** The issue's priority, which the card's head draws beside the kind: the asks read carries
   *  none, so the list hands its own. */
  priority: AskCardHead["priority"] | undefined;
  row: MyReplyRow;
  /** Whether nobody holds the issue, for the head's Assign to me. */
  unassigned: boolean | undefined;
  /** P0's mark in the head's priority, which the list names for its page. */
  urgentMark: AskCardHead["urgentMark"];
}): ReactNode {
  const read = useIssueRowAsk(issueKey, row.thread_id);
  return (
    <AskRowCard
      {...(priority === undefined ? {} : { priority })}
      read={read}
      {...(unassigned === undefined ? {} : { unassigned })}
      urgentMark={urgentMark}
    />
  );
}

/** One thread item, by its kind. A row of any other kind draws nothing here. */
export function ThreadItem({
  closed,
  issueKey,
  palette = "main",
  priority,
  row,
  unassigned,
  urgentMark,
  viewer,
}: {
  /** The issue is closed, which takes replies all the same; the composer says so itself. */
  closed: boolean;
  issueKey: string;
  /** The palette a comment's or a message's reply control draws in (`MentionComposer`):
   *  `main`'s unless the list hands the page's. An ask draws the card, which takes the page's
   *  words from the provider it stands in. */
  palette?: AskPalette;
  /** The issue's priority, for the card's head under an ask row (`AskRowCard`). */
  priority?: AskCardHead["priority"];
  row: MyReplyRow;
  /** Whether nobody holds the issue, for the card's Assign to me under an ask row. */
  unassigned?: boolean;
  /** P0's mark in the card's head under an ask row (`AskCardHead.urgentMark`): the list's
   *  page's, as `palette` is. */
  urgentMark?: AskCardHead["urgentMark"];
  viewer: string | undefined;
}): ReactNode {
  switch (row.kind) {
    case "ask":
      return (
        <AskThreadItem
          issueKey={issueKey}
          priority={priority}
          row={row}
          unassigned={unassigned}
          urgentMark={urgentMark}
        />
      );
    case "comment":
      return (
        <CommentThread
          closed={closed}
          issueKey={issueKey}
          palette={palette}
          row={row}
          viewer={viewer}
        />
      );
    case "message":
      return (
        <MessageThread
          closed={closed}
          issueKey={issueKey}
          palette={palette}
          row={row}
          viewer={viewer}
        />
      );
    default:
      return null;
  }
}
