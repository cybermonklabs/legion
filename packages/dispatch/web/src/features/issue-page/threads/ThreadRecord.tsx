import { type MutationKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useId, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import type { CommentWithTrees, IssueDetails, MessageWithTrees } from "../../../api/types";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { useFocusHandOff } from "../../../hooks/useFocusHandOff";
import { useSending } from "../../../hooks/useSending";
import { compareTimestamps } from "../../../lib/timestamps";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { newestAttempt } from "../../agents/exchange-delivery";
import { deliveryMode } from "../../conversation/delivery";
import { DashboardAskBody } from "../../dashboard/DashboardAskBody";
import { placeInView } from "../../doc/readers-place";
import { isViewer } from "../../refs/actor";
import { postDeletion } from "../../refs/post-marks";
import { EVENT_FRESH } from "../../refs/reference-target";
import { takesText } from "../../shell/keymap";
import { quoteInto, useQuoteTargetRef } from "../../threads/quote-reply";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { ROW_LINK } from "../row-references";
import { CommentBox, CommentEditBox } from "./CommentBox";
import { type MessageAddress, MessageBox } from "./MessageBox";
import { depthStyle, ENTRY_CONTROL, ENTRY_INDENT, ReadMarkFoot, RecordEntry } from "./RecordEntry";
import { useRowNames } from "./ThreadList";
import { KindWords } from "./ThreadRow";
import { nodeLink, type ThreadRecord } from "./thread-records";
import { nameOf, threadRow } from "./thread-row";

/** Entry `id`'s control in `record` that `mark` marks, as the record draws it now: the entry's
 *  Reply (`data-entry-reply`) or its Edit (`data-entry-edit`). */
function entryControl(
  record: HTMLElement | null,
  mark: "data-entry-edit" | "data-entry-reply",
  id: string | undefined
): HTMLElement | null {
  return record?.querySelector<HTMLElement>(`[${mark}="${id}"]`) ?? null;
}

type Post = CommentWithTrees | MessageWithTrees;

interface Placed {
  readonly post: Post;
  readonly depth: number;
}

function placedEntries(record: ThreadRecord): readonly Placed[] {
  const rootId = record.root.id;
  const ids = new Set([rootId, ...record.replies.map((post) => post.id)]);
  const children = new Map<string, Post[]>();
  for (const post of record.replies) {
    const parent = "in_reply_to" in post ? post.in_reply_to : post.answers;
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

function messageThread(
  record: ThreadRecord & { readonly kind: "message" },
  thread: readonly ThreadRecord[]
): MessageAddress["thread"] {
  const messages = thread.flatMap((one) =>
    one.kind === "message" ? [one.root, ...one.replies] : []
  );
  const root = messages.find((message) => message.id === record.thread) ?? record.root;
  const target = root.target;
  if (target === null) return undefined;
  const last = newestAttempt(messages.length === 0 ? [record.root, ...record.replies] : messages);
  return { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target };
}

type OpenBox = { readonly kind: "reply" | "edit"; readonly id: string };

export function OpenedRecord({
  addressActs,
  focus,
  issue,
  record,
  thread,
}: {
  readonly addressActs?: RefObject<AbortController | undefined>;
  readonly focus?: string;
  readonly issue: IssueDetails;
  readonly record: ThreadRecord;
  readonly thread: readonly ThreadRecord[];
}): ReactNode {
  const names = useRowNames(issue.project, [record]);
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const [open, setOpen] = useState<OpenBox>();
  const article = useRef<HTMLElement>(null);
  const focused = useRef<HTMLLIElement>(null);
  useEffect(() => {
    if (addressActs?.current?.signal.aborted === true) return;
    if (article.current !== null) placeInView(article.current, { block: "nearest" });
    focused.current?.focus();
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
  // A reply box's own close - Cancel reply, Escape - takes it from under the entry it answers: the
  // focus goes back to that entry's Reply, an entry's or the ask's. A send that lands hands the
  // focus on itself (its held Send), so only the reader's own close is noted.
  const replyClosed = useRef(false);
  const replyBoxLeft = useFocusHandOff(
    (left) => entryControl(article.current, "data-entry-reply", left.dataset.threadBox),
    replyClosed
  );
  const leaveReply = (byReader: boolean) => {
    replyClosed.current = byReader;
    leave();
  };
  // The edit box's own close - Escape, Discard - draws the entry again with its Edit, which takes
  // the focus. A closed issue draws no Edit, and the entry's Reply takes the focus then: an entry
  // draws it whenever it is neither deleted nor edited. A save that lands hands the focus on
  // itself, and the post deleted in another session takes the box away too, which no press of the
  // reader's did, so only the reader's own close is noted.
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
  const messageTarget = record.kind === "message" ? messageThread(record, thread) : undefined;
  const link = nodeLink(record, issue.key);
  const footKey = useMemo<MutationKey>(
    () =>
      record.kind === "message"
        ? ["threads-message", record.id, "foot"]
        : ["threads-reply", record.id, "foot"],
    [record.id, record.kind]
  );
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
      ref={record.kind === "message" ? undefined : replyBoxLeft}
      style={depthStyle(depth + 1)}
      {...(record.kind === "message" ? {} : authorText)}
    >
      {record.kind === "message" ? (
        <MessageBox
          address={{ inReplyTo: post.id, thread: messageTarget }}
          autoFocus
          issueKey={issue.key}
          label={CONTROL_LABELS.reply}
          onLeave={leave}
          onSent={leave}
          sendKey={["threads-message", record.id, post.id]}
        />
      ) : (
        <CommentBox
          closed={closed}
          issueKey={issue.key}
          onLeave={leaveReply}
          parent={post}
          parentKind="comment"
          sendKey={["threads-reply", record.id, post.id]}
        />
      )}
    </li>
  );

  const entries = placedEntries(record).flatMap(({ depth, post }) => {
    const own =
      record.kind !== "message" &&
      !closed &&
      postDeletion(post) === null &&
      isViewer(post.author, viewer);
    const editing = open?.kind === "edit" && open.id === post.id;
    const drawn = (
      <RecordEntry
        author={nameOf(post.author, names)}
        depth={depth}
        {...(editing
          ? {
              edit: (
                <div {...authorText} data-thread-edit={post.id} ref={editBoxLeft}>
                  <CommentEditBox
                    body={post.body}
                    id={post.id}
                    inAsk={record.kind === "ask" || ("ask_id" in post && post.ask_id !== null)}
                    issueKey={issue.key}
                    onLeave={leaveEdit}
                  />
                </div>
              ),
            }
          : {})}
        {...(focus === post.id ? { focusRef: focused } : {})}
        key={post.id}
        kind={record.kind === "message" ? "message" : "comment"}
        {...(newest.id === post.id ? { markRef } : {})}
        {...(own ? { onEdit: () => setOpen({ id: post.id, kind: "edit" }) } : {})}
        onQuote={quoteEntry}
        onReply={() => setOpen({ id: post.id, kind: "reply" })}
        post={post}
      />
    );
    return open?.kind === "reply" && open.id === post.id ? [drawn, replyBox(post, depth)] : [drawn];
  });

  const foot: ReactNode =
    record.kind === "message" ? (
      <MessageBox
        address={{ inReplyTo: record.root.id, thread: messageTarget }}
        issueKey={issue.key}
        label={CONTROL_LABELS.reply}
        sendKey={footKey}
      />
    ) : askOpen ? null : (
      <div {...authorText}>
        <CommentBox
          closed={closed}
          issueKey={issue.key}
          parent={record.root}
          parentKind={record.kind}
          sendKey={footKey}
        />
      </div>
    );

  return (
    <article
      className="min-w-0 space-y-3"
      data-thread-record={record.id}
      onKeyDown={(event) => {
        // A `MentionComposer` box takes Escape on its own form and marks it handled, so the
        // page's keys never hear it: the record takes the caret out here, and marks the press
        // handled so the page's Escape does not close the record on it as well. A field holds
        // the caret where it takes typed text as the page's keys read it (`takesText`), so
        // Escape on a checkbox or a button is the page's. A reply box's Escape ends the reply and
        // takes the box away, whose close hands the caret on to the entry's Reply
        // (`replyBoxLeft`), so the caret stays in the box for that.
        if (event.key !== "Escape" || inputMethodKey(event)) return;
        if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
        event.preventDefault();
        if (
          open?.kind === "reply" &&
          record.kind !== "message" &&
          event.target.closest(`[data-thread-box="${open.id}"]`) !== null
        ) {
          return;
        }
        event.target.blur();
      }}
      ref={article}
    >
      <h2 className={`text-[15px] font-semibold ${pageInkText}`} {...pageChrome}>
        <KindWords text={threadRow(record, names)} />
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
              <p className="flex gap-2 text-xs">
                <button
                  className={ENTRY_CONTROL}
                  data-entry-reply={record.root.id}
                  onClick={() => setOpen({ id: record.root.id, kind: "reply" })}
                  type="button"
                  {...pageChrome}
                >
                  {CONTROL_LABELS.reply}
                </button>
              </p>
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
