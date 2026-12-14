import { type MutationKey, useQuery } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  type RefObject,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";
import { Link } from "react-router-dom";

import { whoAmIQuery } from "../../../api/queries";
import type { CommentWithTrees, IssueDetails, MessageWithTrees } from "../../../api/types";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { useSending } from "../../../hooks/useSending";
import { compareTimestamps } from "../../../lib/timestamps";
import { pageInkText, pageMutedText, pageQuietText } from "../../../theme/shell-classes";
import { newestAttempt } from "../../agents/exchange-delivery";
import { deliveryMode } from "../../conversation/delivery";
import { placeInView } from "../../doc/readers-place";
import { AskCard } from "../../inbox/AskCard";
import { AskSnoozeWritesProvider } from "../../inbox/useAskSnooze";
import { authorText, pageChrome } from "../../issue/text-marks";
import { isViewer } from "../../refs/actor";
import { postDeletion } from "../../refs/post-marks";
import { EVENT_FRESH } from "../../refs/reference-target";
import { takesText } from "../../shell/keymap";
import { quoteInto } from "../../threads/quote-reply";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { useIssueRowAsk } from "../AskRowCard";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { ROW_LINK } from "../row-references";
import { CommentBox, CommentEditBox } from "./CommentBox";
import { type MessageAddress, MessageBox } from "./MessageBox";
import { depthStyle, ENTRY_INDENT, EntryControls, ReadMarkFoot, RecordEntry } from "./RecordEntry";
import { useRowNames } from "./ThreadList";
import { KindWords } from "./ThreadRow";
import { nodeLink, type ThreadRecord } from "./thread-records";
import { nameOf, threadRow } from "./thread-row";

/** A comment or a message of a record. */
type Post = CommentWithTrees | MessageWithTrees;

/** One entry of a record where the record draws it: its post, and its depth under the root. */
interface Placed {
  readonly post: Post;
  readonly depth: number;
}

/**
 * The entries of `record` in the order an opened record draws them (R9): each reply under the
 * entry it answers, after that entry's earlier replies, at one depth more, to every depth the
 * record holds. A reply that answers an entry the record does not hold - a record a reply with a
 * quote begins, whose root answers its post - stands under the root.
 *
 * A question's record places none: it is the ask card, whose own thread draws every reply (the
 * design's 9.1), so no reply is drawn twice.
 */
function placedEntries(record: ThreadRecord): readonly Placed[] {
  if (record.kind === "ask") return [];
  const rootId = record.root.id;
  const ids = new Set([rootId, ...record.replies.map((post) => post.id)]);
  const children = new Map<string, Post[]>();
  for (const post of record.replies) {
    // A message answers its `in_reply_to`, and a comment its `answers`, which the server keeps
    // beside the thread's head in `reply_to`.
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
  placed.push({ depth: 0, post: record.root });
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
 * Escape with the caret in a box takes the caret out of it, and the record and the box's words
 * stay (R12): the page's Escape that closes the record waits for the next press, with no caret
 * in a box (`ThreadsView`).
 *
 * A `MentionComposer` box takes Escape on its own form and marks it handled, so the page's keys
 * never hear it: the record takes the caret out here, and marks the press handled so the page's
 * Escape does not close the record on it as well. A field holds the caret where it takes typed
 * text as the page's keys read it (`takesText`), so Escape on a checkbox or a button is
 * the page's.
 */
function escapeTakesTheCaret(event: KeyboardEvent<HTMLElement>): void {
  if (event.key !== "Escape" || inputMethodKey(event)) return;
  if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
  event.preventDefault();
  event.target.blur();
}

/**
 * The opened record (R9), in the main column.
 *
 * A question's record is the one ask card (`inbox/AskCard.tsx`, the design's 9.1 and 17.7) and
 * nothing else: its head holds the kind, the urgency, the issue's priority, Snooze and the "⋯"
 * menu, with no issue line, since the page is that issue; its body the question, what it is
 * about and its options; its thread "N replies", the order control, the fold and the replies;
 * then whose turn it is, Reaches and the answer controls. The card is handed the ask and its
 * thread from the page's one read of the issue's asks (`issue-page/AskRowCard.tsx`'s
 * `useRowAsk`), the read the new page's other hosts of the card draw from, so the record reads
 * nothing of its own and draws no reply twice. Each reply in the card's thread keeps the
 * record's own Reply and, on the reader's own reply, Edit, which the record hands the card to
 * draw in that reply (`AskCard`'s `replyBody`, `cardReplyBody` below), so no other host of the
 * card draws them.
 *
 * Every other record is its kind as its row names it, the words a record on text quotes above
 * its root and the link to its node where a view draws that node (R8, `nodeLink`), then each
 * entry whole in R9's order (`placedEntries`), siblings at their depths, then the box at its
 * foot.
 *
 * The box at the foot writes a reply to the record's root. A reply control opens a box under its
 * entry, which writes a reply to that entry and goes when it sends or the reader leaves it, and
 * Edit opens the reader's own comment in an editor in its words' place. One such box is open at a
 * time, so opening one closes the other, and the draft of the one that goes is kept under its send
 * name as the box keeps it (`CommentBox`, `MessageBox`). A question takes its answer, and a reply
 * to itself, in the card's own boxes, which write by the routes every other card writes by; a
 * reply of its thread takes a reply and an edit in the record's own boxes, as an entry does.
 *
 * The read mark: once the record's newest entry has stood on screen for a second, the page marks
 * the thread read through that entry's time (`useMarkThreadRead`, with the issue as owner and the
 * server's thread id), and for a question once the foot under its card has. Nothing else in
 * Threads writes a mark, and a row drawn writes none. A row the reader pressed far down the list
 * leaves the page scrolled past the top of the main column, where the record stands, so the
 * record is brought into view as it opens: its entries stand on screen, and the newest of them
 * can dwell (R9).
 *
 * A box that goes on Escape, one under an entry, goes as it does
 * (`escapeTakesTheCaret` says what Escape in a box does).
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
  // The ask a question's record is drawn as the card from, with its thread: the one read of the
  // issue's asks with their threads that every host of the card on this page shares
  // (`useIssueRowAsk`), so the card reads no thread of its own, and a record of any other kind
  // reads nothing here.
  const cardRead = useIssueRowAsk(issue.key, record.kind === "ask" ? record.root.id : undefined);
  const messageTarget = record.kind === "message" ? messageThread(record, thread) : undefined;
  const link = nodeLink(record, issue.key);
  // Quote reply (`threads/quote-reply.ts`): an entry's words and a settled ask's
  // record quote into the box at the record's foot, while no reply of it is out; an open ask's
  // entries quote into the ask body's answer box, the record's one box at rest, as its question
  // and options do.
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

  /** Whether the reader may edit `post`: a comment of their own, whose author's login is the
   *  reader's whatever its case (`isViewer`), not deleted, on an open issue. A message takes no
   *  edit. */
  const editable = (post: Post): boolean =>
    record.kind !== "message" &&
    !closed &&
    postDeletion(post) === null &&
    isViewer(post.author, viewer);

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

  /**
   * What the record draws in the body of each reply of a question's card (`AskReplyBody`), as it
   * draws an entry of every other record: the reply's words as the card draws them, or the
   * reader's own reply open to edit in their place; under them, unless the reply is deleted or
   * open to edit, its Reply and, where the reader may edit it, its Edit (`EntryControls`); then
   * the box its Reply opened, which writes a reply to that reply. The record's one open box
   * (`open`) holds the editor and the box, as it holds an entry's, and each writes under its own
   * send name, so a draft stays as in every other record. Each reads the question's asks and its
   * card's thread again as it lands, by the question's own id (`askId`). The record's own
   * controls and boxes stand out of a quote of the card's thread (`data-quote-skip`), and the
   * whole body carries the reply's id (`data-thread-reply`). Its Reply and Edit are drawn as the
   * card draws its own text actions (`look="card"`), at the card's control height.
   */
  const cardReplyBody = (post: CommentWithTrees, words: ReactNode): ReactNode => {
    const editing = open?.kind === "edit" && open.id === post.id;
    const replying = open?.kind === "reply" && open.id === post.id;
    return (
      <div data-thread-reply={post.id}>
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
          <div className="mt-1" data-quote-skip="">
            <EntryControls
              look="card"
              onEdit={editable(post) ? () => setOpen({ id: post.id, kind: "edit" }) : undefined}
              onReply={() => setOpen({ id: post.id, kind: "reply" })}
            />
          </div>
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

  const entries = placedEntries(record).flatMap(({ depth, post }) => {
    const own = editable(post);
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

  // A question's record is the one ask card and nothing above it (the design's 9.1 and 17.7):
  // the card's head names the kind the record's own head said, its body draws the quote of an
  // anchored question, and its thread the replies, each with the record's own Reply and Edit
  // (`cardReplyBody`). The card stands at the record's top, which is where the head of the card
  // in Threads is measured from, against the head of the same card in the Inbox (c-fixes row 1,
  // ruling 3). The 1 px foot under it is what the record's read mark watches (`ReadMarkFoot`),
  // as the newest entry's foot is in every other record.
  if (record.kind === "ask") {
    return (
      <article
        className="min-w-0"
        data-thread-record={record.id}
        onKeyDown={escapeTakesTheCaret}
        ref={article}
      >
        {cardRead === undefined ? null : (
          // Snooze is the Inbox's write, which the head draws for a host that provides it
          // (`AskSnoozeWritesProvider`, as `issue-page/AskRowCard.tsx` does): Threads lists one
          // card per ask and folds no row away, so nothing holds a snoozed row here.
          <AskSnoozeWritesProvider>
            <AskCard
              ask={cardRead.ask}
              // The head the Inbox's reading pane draws, without the issue line, since the page
              // is that issue (the design's 9.1): the kind, the urgency, the issue's priority,
              // Snooze and the "⋯" menu. The asks read carries no priority, so the page's issue
              // hands the head its own (`AskCardHead.priority`).
              head={{
                issueLine: false,
                // The record is the one question on this address, so its "⋯" is named "More"
                // and not after the question (`AskCardHead.oneQuestion`).
                oneQuestion: true,
                priority: {
                  priority: issue.priority,
                  priority_from: issue.priority_from,
                  resolved_priority: issue.resolved_priority,
                },
                snoozes: true,
                // Threads is a view of the new issue page alone, whose header draws P0 as bars.
                urgentMark: "bars",
              }}
              initialThread={{ ask: cardRead.ask, ...cardRead.ask.thread }}
              initialThreadUpdatedAt={cardRead.updatedAt}
              replyBody={cardReplyBody}
              variant="full"
            />
          </AskSnoozeWritesProvider>
        )}
        <ReadMarkFoot markRef={markRef} />
      </article>
    );
  }

  return (
    // 8 px between the record's parts, its head among them, where main put 12: the owner found
    // the thread view's head too tall, so a comment's words stand
    // nearer the record's top than on main.
    <article
      className="min-w-0 space-y-2"
      data-thread-record={record.id}
      onKeyDown={escapeTakesTheCaret}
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
          {/* The words quoted are the document's or the post's own, drawn as they stand. */}
          {/* anchor-quote */}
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
      <ol className="min-w-0 space-y-3">{entries}</ol>
      {foot === null ? null : <div data-thread-box="foot">{foot}</div>}
    </article>
  );
}
