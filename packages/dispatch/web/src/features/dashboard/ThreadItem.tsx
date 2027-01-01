import {
  type MutationKey,
  type QueryKey,
  type QueryKeyWithDataTag,
  type UseQueryOptions,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useContext, useId, useMemo } from "react";
import { Link, useLocation } from "react-router-dom";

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
import { Timestamp } from "../../components/list/age";
import { useSending } from "../../hooks/useSending";
import { pageInkText, pageMutedText, pageQuietText } from "../../theme/shell-classes";
import { newestAttempt } from "../agents/exchange-delivery";
import type { AskPalette } from "../ask-body/ask-text";
import type { ReplyTarget } from "../conversation/composer-model";
import { deliveryMode } from "../conversation/delivery";
import { KeptReplyToDeleted } from "../conversation/KeptDraftOffers";
import { MentionComposer } from "../conversation/MentionComposer";
import { AskReplyComposer, takesReply } from "../inbox/AskThread";
import { useThreadsSwitch } from "../issue/conversation-switch";
import type { ItemRoute } from "../issue/useItemLanding";
import { useIssuePageChoice } from "../issue-page/choice";
import { authorText, pageChrome } from "../issue-page/page-structure";
import { DASHBOARD_WORDS } from "../issue-page/page-words";
import { RowText } from "../issue-page/RowText";
import { useAgentText } from "../refs/AgentName";
import { CachedNaming } from "../refs/agent-registry";
import { buildIssuePath } from "../refs/page-routes";
import { postDeletion } from "../refs/post-marks";
import { EVENT_FRESH } from "../refs/reference-queries";
import { commentQuery, messageQuery } from "../refs/reference-target";
import { type TextSource, textSourceOf } from "../refs/text-references";
import { quoteInto, useQuoteTargetRef } from "../threads/quote-reply";
import { QuotableText } from "../threads/SelectedWordsBar";
import { unreadWrites } from "../threads/thread-layout";
import { DashboardAskBody } from "./DashboardAskBody";
import { DashboardReplyFocus, ReplyBox, ReplyRowBody, readableReply } from "./reply-focus";

function threadTexts(
  root: string,
  replies: readonly { readonly body: string }[] | null | undefined
): readonly string[] {
  return [root, ...(replies ?? []).map((reply) => reply.body)];
}

const askTexts = (read: AskRead) => threadTexts(read.ask.question, read.replies);
const commentTexts = (read: CommentRead) => threadTexts(read.comment.body, read.replies);
const messageTexts = (read: MessageRead) => threadTexts(read.message.body, read.replies);

type ThreadTextsRead<Read, Key extends QueryKey> = UseQueryOptions<
  Read,
  Error,
  readonly string[],
  Key
> &
  QueryKeyWithDataTag<Key, Read, Error>;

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

interface Entry {
  readonly author: Actor;
  readonly body: string;
  readonly created_at: string;
  readonly id: string;
  readonly tree?: DisplayTree;
}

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

function ThreadLink({
  id,
  issueKey,
  kind,
}: {
  readonly id: string;
  readonly issueKey: string;
  readonly kind: ItemRoute["kind"];
}): ReactNode {
  const [page] = useIssuePageChoice();
  const { pathname, search } = useLocation();
  const threads = useThreadsSwitch(pathname, search);
  const thread = buildIssuePath({ key: issueKey, kind: "threads", record: id });
  const to =
    page === "outline" || threads !== undefined
      ? `${thread}${threads ?? ""}`
      : buildIssuePath({ id, key: issueKey, kind });
  return (
    <Link className={`text-xs font-medium underline ${pageMutedText}`} to={to} {...pageChrome}>
      {DASHBOARD_WORDS.thread_link}
    </Link>
  );
}

export function replySendKey(threadId: string): readonly unknown[] {
  return ["dashboard-thread-reply", threadId];
}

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
  parentKind: "comment" | "message";
  readQuery: { readonly queryKey: QueryKey };
  replies: readonly (CommentWithTrees | MessageWithTrees)[];
  root: CommentWithTrees | MessageWithTrees;
  thread?: ReplyTarget["thread"];
}): ReactNode {
  const queryClient = useQueryClient();
  const focus = useContext(DashboardReplyFocus);
  const { sending } = useSending(replySendKey(root.id));
  const entry = (post: CommentWithTrees | MessageWithTrees) => (
    <EntryView
      entry={{ ...post, tree: post.body_tree }}
      key={post.id}
      source={textSourceOf(
        parentKind,
        post.id,
        post.issue_key,
        post.question_document,
        post.author.kind
      )}
    />
  );
  return (
    <ReplyRowBody>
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
        <ReplyBox>
          <MentionComposer
            agentNames="cache"
            box="inbox-thread-reply"
            closed={closed}
            inline
            mutationKey={replySendKey(root.id)}
            onClose={(byReader) => {
              if (byReader) focus?.finish();
            }}
            onSent={(_answer, byReader) => {
              if (byReader) focus?.finish();
              return Promise.all([
                queryClient.invalidateQueries({ queryKey: readQuery.queryKey }),
                queryClient.invalidateQueries({ queryKey: myRepliesKey }),
              ]);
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
        </ReplyBox>
      )}
      <ThreadLink id={root.id} issueKey={issueKey} kind={parentKind} />
    </ReplyRowBody>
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
  const read = readableReply(useQuery({ ...commentQuery(row.thread_id), ...EVENT_FRESH }));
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
  const read = readableReply(
    useQuery({ ...messageQuery(issueKey, row.thread_id), ...EVENT_FRESH })
  );
  if (read === undefined) return null;
  const root = read.message;
  const all = read.replies ?? [];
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

function AskThreadItem({
  issueKey,
  palette,
  row,
  viewer,
}: {
  issueKey: string;
  palette: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  const focus = useContext(DashboardReplyFocus);
  const quoteInstance = useId();
  const answerQuoteKey = useMemo<MutationKey>(
    () => ["ask-answer-quote", row.thread_id, quoteInstance],
    [quoteInstance, row.thread_id]
  );
  const replyQuoteKey = useMemo<MutationKey>(
    () => ["ask-reply-quote", row.thread_id, quoteInstance],
    [quoteInstance, row.thread_id]
  );
  const { sending: replySending } = useSending(["ask-reply", row.thread_id]);
  const read = readableReply(useQuery(askThreadQuery(row.thread_id)));
  const open = read?.ask.state === "open";
  const takesQuote = read !== undefined && !open && takesReply(read.ask) && !replySending;
  const recordQuoteRef = useQuoteTargetRef(
    takesQuote ? { quote: (blocks) => quoteInto(replyQuoteKey, blocks) } : null
  );
  if (read === undefined) return null;
  const ask = read.ask;
  const replies = unreadEntries(row, read.replies ?? [], viewer);
  return (
    <ReplyRowBody>
      <DashboardAskBody
        ask={ask}
        palette={palette}
        quote={{ answer: answerQuoteKey, record: recordQuoteRef }}
      />
      {replies.length === 0 ? null : (
        <QuotableText
          onQuote={
            open
              ? (blocks) => quoteInto(answerQuoteKey, blocks)
              : takesQuote
                ? (blocks) => quoteInto(replyQuoteKey, blocks)
                : undefined
          }
        >
          <ol className="space-y-2">
            {replies.map((reply) => (
              <EntryView
                entry={{ ...reply, tree: reply.body_tree }}
                key={reply.id}
                source={textSourceOf("comment", reply.id, reply.issue_key, reply.question_document)}
              />
            ))}
          </ol>
        </QuotableText>
      )}
      {takesReply(ask) ? (
        <ReplyBox>
          <AskReplyComposer
            ask={ask}
            onSent={focus?.finish}
            quoteKey={replyQuoteKey}
            uploadOwner={{ issue: issueKey }}
          />
        </ReplyBox>
      ) : null}
      <ThreadLink id={ask.id} issueKey={issueKey} kind="ask" />
    </ReplyRowBody>
  );
}

export function ThreadItem({
  closed,
  issueKey,
  palette = "main",
  row,
  viewer,
}: {
  closed: boolean;
  issueKey: string;
  palette?: AskPalette;
  row: MyReplyRow;
  viewer: string | undefined;
}): ReactNode {
  let thread: ReactNode;
  switch (row.kind) {
    case "ask":
      thread = <AskThreadItem issueKey={issueKey} palette={palette} row={row} viewer={viewer} />;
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
