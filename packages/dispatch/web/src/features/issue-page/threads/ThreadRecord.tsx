import type { CommentWithTrees, IssueDetails } from "@legion/contracts";
import { type MutationKey, type QueryKey, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";
import { readAfterOwnEdit } from "../../../api/corrected-post";
import { askThreadQuery, whoAmIQuery } from "../../../api/queries";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { takesText } from "../../../hooks/keymap";
import { useFocusHandOff } from "../../../hooks/useFocusHandOff";
import { useSending } from "../../../hooks/useSending";
import { placeInView } from "../../../lib/readers-place";
import { compareTimestamps } from "../../../lib/timestamps";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { CommentEditor } from "../../conversation/CommentEdit";
import { agentThreadOf, type ReplyTarget } from "../../conversation/composer-model";
import { DashboardAskBody } from "../../dashboard/DashboardAskBody";
import { threadMentionFailures } from "../../inbox/ThreadMentionFailures";
import { isViewer } from "../../refs/actor";
import { postDeletion } from "../../refs/post-marks";
import { EVENT_FRESH } from "../../refs/reference-queries";
import { askQuery, commentQuery } from "../../refs/reference-target";
import { quoteInto, useQuoteTargetRef } from "../../threads/quote-reply";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { authorText, pageChrome } from "../page-structure";
import { THREADS_WORDS } from "../page-words";
import { ROW_LINK } from "../row-references";
import { CommentBox } from "./CommentBox";
import { depthStyle, ENTRY_INDENT, EntryActs, ReadMarkFoot, RecordEntry } from "./RecordEntry";
import { useRowNames } from "./ThreadList";
import { nodeLink, type ThreadRecord } from "./thread-records";
import { nameOf, threadRow } from "./thread-row";

function entryControl(
  record: HTMLElement | null,
  mark: "data-entry-edit" | "data-entry-reply",
  id: string | undefined
): HTMLElement | null {
  return record?.querySelector<HTMLElement>(`[${mark}="${id}"]`) ?? null;
}

type Post = CommentWithTrees;

interface Placed {
  readonly post: Post;
  readonly depth: number;
}

function placedEntries(record: ThreadRecord): readonly Placed[] {
  const rootId = record.root.id;
  const ids = new Set([rootId, ...record.replies.map((post) => post.id)]);
  const children = new Map<string, Post[]>();
  for (const post of record.replies) {
    const parent = post.answers;
    const under = parent !== null && parent !== undefined && ids.has(parent) ? parent : rootId;
    children.set(under, [...(children.get(under) ?? []), post]);
  }
  const placed: Placed[] = [];
  const walk = (id: string, depth: number): void => {
    for (const post of children.get(id) ?? []) {
      placed.push({ depth, post });
      walk(post.id, depth + 1);
    }
  };
  if (record.kind !== "ask") placed.push({ depth: 0, post: record.root });
  walk(rootId, 1);
  return placed;
}

function threadMention(
  record: ThreadRecord,
  thread: readonly ThreadRecord[]
): ReplyTarget["thread"] {
  if (record.kind !== "comment") return undefined;
  const posts = [record, ...thread].flatMap((one) =>
    one.kind === "comment" ? [one.root, ...one.replies] : []
  );
  const root = posts.find((post) => post.id === record.thread);
  return root === undefined ? undefined : agentThreadOf(root, posts);
}

type OpenBox = { readonly kind: "reply" | "edit"; readonly id: string };

export function OpenedRecord({
  addressActs,
  issue,
  record,
  thread,
}: {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly issue: IssueDetails;
  readonly record: ThreadRecord;
  readonly thread: readonly ThreadRecord[];
}): ReactNode {
  const names = useRowNames(issue.project, [record]);
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const queryClient = useQueryClient();
  const [open, setOpen] = useState<OpenBox>();
  const article = useRef<HTMLElement>(null);
  useEffect(() => {
    if (addressActs?.current?.signal.aborted === true) return;
    if (article.current !== null) placeInView(article.current, { block: "nearest" });
  }, [addressActs]);
  const closed = issue.closed_at !== null;
  const newest = record.writes.reduce(
    (latest, write) => (compareTimestamps(write.at, latest.at) > 0 ? write : latest),
    record.writes[0] ?? { at: record.lastActivity, author: record.root.author, id: record.root.id }
  );
  const { ref: markRef } = useMarkThreadRead({
    enabled: true,
    freshness: EVENT_FRESH,
    newestShownAt: newest.at,
    owner: { issue: issue.key },
    threadId: record.thread,
  });
  const leave = () => setOpen(undefined);
  const replyClosed = useRef(false);
  const replyBoxLeft = useFocusHandOff(
    (left) => entryControl(article.current, "data-entry-reply", left.dataset.threadBox),
    replyClosed
  );
  const leaveReply = (byReader: boolean) => {
    replyClosed.current = byReader;
    leave();
  };
  const editClosed = useRef(false);
  const editBoxLeft = useFocusHandOff((left) => {
    const id = left.dataset.threadEdit;
    return (
      entryControl(article.current, "data-entry-edit", id) ??
      entryControl(article.current, "data-entry-reply", id)
    );
  }, editClosed);
  const leaveEdit = (byReader: boolean) => {
    editClosed.current = byReader;
    leave();
  };
  const askOpen = record.kind === "ask" && record.root.state === "open";
  const mention = threadMention(record, thread);
  const link = nodeLink(record, issue.key);
  const footKey = useMemo<MutationKey>(() => ["threads-reply", record.id, "foot"], [record.id]);
  const { sending: footSending } = useSending(footKey);
  const quoteInstance = useId();
  const answerQuoteKey = useMemo<MutationKey>(
    () => ["ask-answer-quote", record.root.id, quoteInstance],
    [quoteInstance, record.root.id]
  );
  const quoteEntry = askOpen
    ? (blocks: readonly string[]) => quoteInto(answerQuoteKey, blocks)
    : footSending
      ? undefined
      : (blocks: readonly string[]) => quoteInto(footKey, blocks);
  const recordQuoteRef = useQuoteTargetRef(
    record.kind === "ask" && !askOpen && !footSending
      ? { quote: (blocks) => quoteInto(footKey, blocks) }
      : null
  );

  const replyBox = (post: Post, depth: number): ReactNode => (
    <li
      className={`min-w-0 ${ENTRY_INDENT}`}
      data-thread-box={post.id}
      key={`box-${post.id}`}
      ref={replyBoxLeft}
      style={depthStyle(depth + 1)}
      {...authorText}
    >
      <CommentBox
        closed={closed}
        issueKey={issue.key}
        onLeave={leaveReply}
        parent={post}
        parentKind="comment"
        sendKey={["threads-reply", record.id, post.id]}
        thread={mention}
      />
    </li>
  );

  const mentionReads: readonly QueryKey[] = [
    ["asks", issue.key, "threads"],
    ["comments", issue.key, "threads"],
    askQuery(record.thread).queryKey,
    askThreadQuery(record.thread).queryKey,
    commentQuery(record.thread).queryKey,
  ];
  const entries = placedEntries(record).flatMap(({ depth, post }) => {
    const own = !closed && postDeletion(post) === null && isViewer(post.author, viewer);
    const editing = open?.kind === "edit" && open.id === post.id;
    const drawn = (
      <RecordEntry
        author={nameOf(post.author, names)}
        depth={depth}
        {...(editing
          ? {
              edit: (
                <div {...authorText} data-thread-edit={post.id} ref={editBoxLeft}>
                  <CommentEditor
                    body={post.body}
                    box="threads-comment-edit"
                    id={post.id}
                    onLeave={leaveEdit}
                    owner={{ issueKey: issue.key, kind: "issue" }}
                    palette="page"
                    saveEdit={async (comment, save) => {
                      const saved = await save();
                      await readAfterOwnEdit(queryClient, ["comments", issue.key], comment);
                      if (record.kind === "ask" || ("ask_id" in post && post.ask_id !== null))
                        await queryClient.invalidateQueries({ queryKey: ["asks", issue.key] });
                      return saved;
                    }}
                  />
                </div>
              ),
            }
          : {})}
        key={post.id}
        {...(newest.id === post.id ? { markRef } : {})}
        {...(own ? { onEdit: () => setOpen({ id: post.id, kind: "edit" }) } : {})}
        onQuote={quoteEntry}
        onReply={() => setOpen({ id: post.id, kind: "reply" })}
        post={post}
      >
        {"suggestion" in post
          ? threadMentionFailures(post, {
              fit: "line",
              reads: mentionReads,
              thread: record.threadPosts,
            })
          : null}
      </RecordEntry>
    );
    return open?.kind === "reply" && open.id === post.id ? [drawn, replyBox(post, depth)] : [drawn];
  });

  const foot: ReactNode = askOpen ? null : (
    <div {...authorText}>
      <CommentBox
        closed={closed}
        issueKey={issue.key}
        parent={record.root}
        parentKind={record.kind}
        sendKey={footKey}
        thread={mention}
      />
    </div>
  );

  return (
    <article
      className="min-w-0 space-y-3"
      data-thread-record={record.id}
      onKeyDown={(event) => {
        if (event.key !== "Escape" || inputMethodKey(event)) return;
        if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
        if (!event.currentTarget.contains(event.target)) return;
        event.preventDefault();
        if (
          open?.kind === "reply" &&
          event.target.closest(`[data-thread-box="${open.id}"]`) !== null
        ) {
          return;
        }
        event.target.blur();
      }}
      ref={article}
    >
      <h2 className={`text-[15px] font-semibold ${pageInkText}`} {...pageChrome}>
        {threadRow(record, names).kind}
      </h2>
      {record.onText && record.quote !== undefined ? (
        <blockquote
          className={`border-l-2 pl-2 text-sm ${pageQuietText}`}
          data-thread-quote=""
          {...authorText}
        >
          {}
          {}
          {record.quote}
        </blockquote>
      ) : null}
      {link === undefined ? null : (
        <p>
          <Link
            className={`text-sm ${ROW_LINK} ${pageMutedText}`}
            data-thread-node-link=""
            to={link}
            {...pageChrome}
          >
            {THREADS_WORDS.open_in_conversation}
          </Link>
        </p>
      )}
      <ol className="min-w-0 space-y-3">
        {record.kind === "ask" ? (
          <li className="min-w-0 space-y-1" data-depth={0} data-thread-entry={record.root.id}>
            <DashboardAskBody
              ask={record.root}
              palette="page"
              quote={{ answer: answerQuoteKey, record: recordQuoteRef }}
            />
            {askOpen ? null : (
              <EntryActs
                id={record.root.id}
                onReply={() => setOpen({ id: record.root.id, kind: "reply" })}
              />
            )}
            {newest.id === record.root.id ? <ReadMarkFoot markRef={markRef} /> : null}
          </li>
        ) : null}
        {record.kind === "ask" && open?.kind === "reply" && open.id === record.root.id ? (
          <li
            className={`min-w-0 ${ENTRY_INDENT}`}
            data-thread-box={record.root.id}
            ref={replyBoxLeft}
            style={depthStyle(1)}
            {...authorText}
          >
            <CommentBox
              closed={closed}
              issueKey={issue.key}
              onLeave={leaveReply}
              parent={record.root}
              parentKind="ask"
              sendKey={["threads-reply", record.id, record.root.id]}
            />
          </li>
        ) : null}
        {entries}
      </ol>
      {foot === null ? null : <div data-thread-box="foot">{foot}</div>}
    </article>
  );
}
