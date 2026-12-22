import { type MutationKey, useQuery } from "@tanstack/react-query";
import { type ReactNode, type RefObject, useEffect, useMemo, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import type { CommentWithTrees, IssueDetails, MessageWithTrees } from "../../../api/types";
import { dsTextAction } from "../../../components/design-controls";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { useSending } from "../../../hooks/useSending";
import { compareTimestamps } from "../../../lib/timestamps";
import {
  focusVisibleRing,
  pageInkText,
  pageMutedText,
  pageQuietText,
} from "../../../theme/shell-classes";
import { newestAttempt } from "../../agents/exchange-delivery";
import { deliveryMode } from "../../conversation/delivery";
import { rowText, textMarks } from "../../dashboard/row-text";
import { placeInView } from "../../doc/readers-place";
import { AskCard } from "../../inbox/AskCard";
import type { PlacedAskReply } from "../../inbox/AskThread";
import { ApprovalLines } from "../../inbox/ReadingPaneHead";
import { AskSnoozeWritesProvider } from "../../inbox/useAskSnooze";
import { isViewer } from "../../refs/actor";
import { CachedNaming } from "../../refs/agent-registry";
import { postDeletion } from "../../refs/post-marks";
import { EVENT_FRESH } from "../../refs/reference-target";
import { takesText } from "../../shell/keymap";
import { quoteInto } from "../../threads/quote-reply";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { authorText, pageChrome } from "../page-structure";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { ROW_LINK } from "../row-references";
import { CommentBox, CommentEditBox } from "./CommentBox";
import { type MessageAddress, MessageBox } from "./MessageBox";
import { depthStyle, ENTRY_INDENT, ReadMarkFoot, RecordEntry } from "./RecordEntry";
import { useRowNames } from "./ThreadList";
import { KindWords } from "./ThreadRow";
import { nodeLink, type ThreadRecord } from "./thread-records";
import { nameOf, threadRow } from "./thread-row";

const CARD_ENTRY_CONTROL = `${dsTextAction} rounded-md px-1 ${focusVisibleRing}`;

/** A comment or a message of a record. */
type Post = CommentWithTrees | MessageWithTrees;

/** A reply's place in the record: its post, and its depth under the root. */
interface Placed<PostType extends Post> {
  readonly post: PostType;
  readonly depth: number;
}

/**
 * The replies of a record in the order it draws them (R9): each reply under the entry it
 * answers, after that entry's earlier replies, at one depth more, to every depth the record
 * holds. A reply that answers an entry outside the record stands under the root.
 */
function placedEntries<PostType extends Post>(
  rootId: string,
  replies: readonly PostType[]
): readonly Placed<PostType>[] {
  const ids = new Set([rootId, ...replies.map((post) => post.id)]);
  const children = new Map<string, PostType[]>();
  for (const post of replies) {
    // A message answers its `in_reply_to`, and a comment its `answers`, which the server keeps
    // beside the thread's head in `reply_to`.
    const parent = "in_reply_to" in post ? post.in_reply_to : post.answers;
    const under = parent !== null && parent !== undefined && ids.has(parent) ? parent : rootId;
    const siblings = children.get(under);
    if (siblings === undefined) children.set(under, [post]);
    else siblings.push(post);
  }
  const placed: Placed<PostType>[] = [];
  const walk = (id: string, depth: number): void => {
    for (const post of children.get(id) ?? []) {
      placed.push({ depth, post });
      walk(post.id, depth + 1);
    }
  };
  walk(rootId, 1);
  return placed;
}

/** Where a message thread's replies go (R9, `conversation/send-request.ts`): the target of the
 *  thread's root, in the mode of the thread's newest delivery attempt, as Dashboard's thread item
 *  and the Inbox address one. A thread whose root names no target sends neither. */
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

/** The box a reader opened in the record: a reply under an entry, or the reader's own comment
 *  open to edit. One stands open at a time (R9). */
type OpenBox = { readonly kind: "reply" | "edit"; readonly id: string };

/**
 * The opened record (dispatch://INFRA-5704/spec#b-r-open, R9), in the main column: its kind as
 * its row names it, the words a record on text quotes above its root and the link to its node
 * where a view draws that node (R8, `nodeLink`), then each entry whole in R9's order
 * (`placedEntries`), siblings at their depths, then the box at its foot.
 *
 * An ask is drawn as the shared card, with its issue named by the page rather than repeated in
 * the head. The card owns the question, answer and thread; the record supplies the replies'
 * placement and their reply and edit controls.
 *
 * The box at the foot writes a reply to the record's root. A reply control opens a box under its
 * entry, which writes a reply to that entry and goes when it sends or the reader leaves it, and
 * Edit opens the reader's own comment in an editor in its words' place. One such box is open at a
 * time, so opening one closes the other, and the draft of the one that goes is kept under its send
 * name as the box keeps it (`CommentBox`, `MessageBox`).
 *
 * The read mark: once the record's newest entry has stood on screen for a second, the page marks
 * the thread read through that entry's time (`useMarkThreadRead`, with the issue as owner and the
 * server's thread id). Nothing else in Threads writes a mark, and a row drawn writes none. A row
 * the reader pressed far down the list leaves the page scrolled past the top of the main column,
 * where the record stands, so the record is brought into view as it opens: its entries stand on
 * screen, and the newest of them can dwell (R9).
 *
 * Escape with the caret in a box takes the caret out of it, and the record and the box's words
 * stay (R12): the page's Escape that closes the record waits for the next press, with no caret in
 * a box (`ThreadsView`). A box that goes on Escape, one under an entry, goes as it does.
 *
 * `thread` is every record the view holds of the record's thread on the server, which a record a
 * reply with a quote begins reads its thread's target from. `focus` is the entry the address the
 * record opened at focuses, a message `/messages/<id>` named (R12), which the record focuses as it
 * opens.
 */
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
  // The record reads the following's acts after its layout watch has started, before focusing
  // or scrolling on mount; see the module doc of `components/focus-place.ts`.
  useEffect(() => {
    if (addressActs?.current?.signal.aborted === true) return;
    if (article.current !== null) placeInView(article.current, { block: "nearest" });
    focused.current?.focus();
  }, [addressActs]);
  const closed = issue.closed_at !== null;
  // The record's newest write, which the read mark reads through (R9): an entry, or an ask's
  // answer or resolution, which the ask's own entry draws.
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
  const placedReplies = useMemo<readonly PlacedAskReply[]>(
    () =>
      record.kind === "ask"
        ? placedEntries(record.root.id, record.replies).map(({ depth, post }) => ({
            comment: post,
            depth,
            className: `${ENTRY_INDENT}${focus === post.id ? ` ${focusVisibleRing}` : ""}`,
            focusRef: focus === post.id ? focused : undefined,
            style: depthStyle(depth),
          }))
        : [],
    [focus, record]
  );
  const messageTarget = record.kind === "message" ? messageThread(record, thread) : undefined;
  const link = nodeLink(record, issue.key);
  // A non-ask entry quotes into the record's foot. AskCard owns its own quote targets.
  const footKey = useMemo<MutationKey>(
    () =>
      record.kind === "message"
        ? ["threads-message", record.id, "foot"]
        : ["threads-reply", record.id, "foot"],
    [record.id, record.kind]
  );
  const { sending: footSending } = useSending(footKey);
  const quoteEntry = footSending
    ? undefined
    : (blocks: readonly string[]) => quoteInto(footKey, blocks);

  /** The box a reply control opens under `post`, at one depth more than it. */
  const replyBox = (post: Post, depth: number): ReactNode => (
    <li
      className={`min-w-0 ${ENTRY_INDENT}`}
      data-thread-box={post.id}
      key={`box-${post.id}`}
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
          onLeave={leave}
          parent={post}
          parentKind="comment"
          sendKey={["threads-reply", record.id, post.id]}
        />
      )}
    </li>
  );

  const cardReplyBody = (post: CommentWithTrees, words: ReactNode): ReactNode => {
    const editing = open?.kind === "edit" && open.id === post.id;
    const replying = open?.kind === "reply" && open.id === post.id;
    const editable = !closed && postDeletion(post) === null && isViewer(post.author, viewer);
    return (
      <div>
        {editing ? (
          <div data-quote-skip="" {...authorText}>
            <CommentEditBox
              askId={record.root.id}
              body={post.body}
              id={post.id}
              issueKey={issue.key}
              onLeave={leave}
            />
          </div>
        ) : (
          words
        )}
        {editing || postDeletion(post) !== null ? null : (
          <p className="mt-1 flex gap-2 text-xs" data-quote-skip="">
            <button
              className={CARD_ENTRY_CONTROL}
              onClick={() => setOpen({ id: post.id, kind: "reply" })}
              type="button"
              {...pageChrome}
            >
              {CONTROL_LABELS.reply}
            </button>
            {editable ? (
              <button
                className={CARD_ENTRY_CONTROL}
                onClick={() => setOpen({ id: post.id, kind: "edit" })}
                type="button"
                {...pageChrome}
              >
                {CONTROL_LABELS.edit}
              </button>
            ) : null}
          </p>
        )}
        {replying ? (
          <div className="mt-2" data-quote-skip="" data-thread-box={post.id} {...authorText}>
            <CommentBox
              askId={record.root.id}
              closed={closed}
              issueKey={issue.key}
              onLeave={leave}
              parent={post}
              parentKind="comment"
              sendKey={["threads-reply", record.id, post.id]}
            />
          </div>
        ) : null}
      </div>
    );
  };

  const entries = (
    record.kind === "ask"
      ? []
      : [{ depth: 0, post: record.root }, ...placedEntries<Post>(record.root.id, record.replies)]
  ).flatMap(
    ({ depth, post }) => {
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
                  <div {...authorText}>
                    <CommentEditBox
                      body={post.body}
                      id={post.id}
                      inAsk={record.kind === "ask" || ("ask_id" in post && post.ask_id !== null)}
                      issueKey={issue.key}
                      onLeave={leave}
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
      return open?.kind === "reply" && open.id === post.id
        ? [drawn, replyBox(post, depth)]
        : [drawn];
    }
  );

  const foot: ReactNode =
    record.kind === "message" ? (
      <MessageBox
        address={{ inReplyTo: record.root.id, thread: messageTarget }}
        issueKey={issue.key}
        label={CONTROL_LABELS.reply}
        sendKey={footKey}
      />
    ) : record.kind === "ask" ? null : (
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
        // Escape on a checkbox or a button is the page's.
        if (event.key !== "Escape" || inputMethodKey(event)) return;
        if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
        event.preventDefault();
        event.target.blur();
      }}
      ref={article}
    >
      {record.kind === "ask" ? null : (
        <h2 className={`text-[15px] font-semibold ${pageInkText}`} {...pageChrome}>
          <KindWords text={threadRow(record, names)} />
        </h2>
      )}
      {record.kind !== "ask" && record.onText && record.quote !== undefined ? (
        <blockquote
          className={`border-l-2 pl-2 text-sm ${pageQuietText}`}
          data-thread-quote=""
          {...authorText}
        >
          {/* The words quoted are the document's or the post's own, drawn as they stand. */}
          {/* anchor-quote */}
          {record.quote}
        </blockquote>
      ) : null}
      {record.kind === "ask" || link === undefined ? null : (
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
            <CachedNaming.Provider value={true}>
              <AskSnoozeWritesProvider>
                <AskCard
                  agentNames="cache"
                  approvalState={
                    issue.approval_gate?.length ? (
                      <ApprovalLines gate={issue.approval_gate} />
                    ) : undefined
                  }
                  ask={record.root}
                  head={{
                    issue: {
                      key: issue.key,
                      title: issue.title,
                      status: issue.status,
                      placement: "host",
                    },
                    priority: {
                      priority: issue.priority,
                      priority_from: issue.priority_from,
                      resolved_priority: issue.resolved_priority,
                      urgentMark: "bars",
                    },
                    actions: { oneQuestion: true, snoozes: true },
                  }}
                  initialThread={record.askRead}
                  marks={textMarks}
                  palette="page"
                  placedReplies={placedReplies}
                  renderText={rowText}
                  replyBody={cardReplyBody}
                />
              </AskSnoozeWritesProvider>
            </CachedNaming.Provider>
            <ReadMarkFoot markRef={markRef} />
          </li>
        ) : null}
        {entries}
      </ol>
      {foot === null ? null : <div data-thread-box="foot">{foot}</div>}
    </article>
  );
}
