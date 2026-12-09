import { type MutationKey, useQuery, useQueryClient } from "@tanstack/react-query";
import {
  type KeyboardEvent,
  type ReactNode,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from "react";

import { issueMessagesQuery, whoAmIQuery } from "../../../api/queries";
import type { Actor, CommentWithTrees, IssueDetails, MessageWithTrees } from "../../../api/types";
import { ChevronDownIcon } from "../../../components/design-controls";
import { inputMethodKey } from "../../../hooks/inputMethodKey";
import { useSending } from "../../../hooks/useSending";
import { compareTimestamps } from "../../../lib/timestamps";
import { dsCardFrame, pageHairBorder, pagePaperBg } from "../../../theme/classes";
import { pageQuietText } from "../../../theme/shell-classes";
import { newestAttempt } from "../../agents/exchange-delivery";
import { AskAvatar } from "../../ask-body/ask-agent";
import { deliveryMode } from "../../conversation/delivery";
import { useAgents } from "../../conversation/useAgents";
import { moveTheBox, nearestScroll, placeInView, placingPort } from "../../doc/readers-place";
import { AskCard } from "../../inbox/AskCard";
import { AskSnoozeWritesProvider } from "../../inbox/useAskSnooze";
import { authorText, pageChrome } from "../../issue/text-marks";
import { useAgentText } from "../../refs/AgentName";
import { isViewer } from "../../refs/actor";
import { useAgentRegistry } from "../../refs/agent-registry";
import { postDeletion } from "../../refs/post-marks";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildReferencePath } from "../../refs/routes";
import { Timestamp } from "../../refs/Timestamp";
import { WorkspaceLink } from "../../refs/WorkspaceLink";
import { takesText } from "../../shell/keymap";
import { type EarlierPages, EarlierReplies } from "../../threads/EarlierReplies";
import { quoteInto } from "../../threads/quote-reply";
import { REPLIES_PAGE, useEarlierReplyPages } from "../../threads/reply-pages";
import { ThreadHead } from "../../threads/ThreadHead";
import { threadLayout } from "../../threads/thread-layout";
import { type ThreadOrder, useThreadOrder } from "../../threads/thread-order";
import { useMarkThreadRead } from "../../threads/useMarkThreadRead";
import { CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { scrollingAncestor } from "../scroll-box";
import { CommentBox, CommentEditBox } from "./CommentBox";
import { type MessageAddress, MessageBox } from "./MessageBox";
import {
  MessageRecipient,
  type RecipientNames,
  RecordAuthor,
  recipientActor,
  recordRecipient,
} from "./message-recipient";
import { messageRecordPage } from "./message-record-page";
import { depthStyle, ENTRY_INDENT, RecordEntry } from "./RecordEntry";
import { RecordHead } from "./RecordHead";
import {
  messagePageQuery,
  type RecordPage,
  recordEarlierPage,
  recordPageQuery,
} from "./record-reads";
import { recordDocument, ThreadQuote } from "./ThreadQuote";
import { POINTER_HEIGHT, THREADS_CONTROL, THREADS_CONTROL_START } from "./thread-controls";
import { type MarkReads, recordUnread } from "./thread-marks";
import { nodeLink, type ThreadRecord, threadRecords } from "./thread-records";
import { threadRow } from "./thread-row";

/** The record card's frame: its rounded border and its paper, as the opened record draws it
 *  (`OpenedRecord`) and as the record column draws it round its line while it has no record to
 *  draw (`ThreadsView`). */
export const RECORD_FRAME = `relative min-w-0 w-full rounded-lg border ${dsCardFrame}`;

/** A part of the card's body under its head band: its words on the card's content edges, 16 px
 *  inside the frame and 12 px on a phone, 12 px under the part above and 16 px over the next. */
export const RECORD_BODY = "px-4 pt-3 pb-4 max-md:px-3";

type Post = CommentWithTrees | MessageWithTrees;

/** Whether `post` is a message. */
function isMessage(post: Post): post is MessageWithTrees {
  return "in_reply_to" in post;
}

/** Whether `post` is a comment. */
function isComment(post: Post): post is CommentWithTrees {
  return !isMessage(post);
}

/** `page`, the newest page of a thread's replies (S10), with `earlier`, the replies of the
 *  earlier pages the reader has asked for, before its own, and `remaining`, the replies still
 *  before them, as the one source its records are made from (`threadRecords`). The joined
 *  `parents` names each parent no loaded page holds. */
function withEarlier(
  page: RecordPage,
  earlier: readonly Post[],
  remaining: number,
  parents: Readonly<Record<string, Actor>>
): RecordPage {
  return "message" in page
    ? {
        ...page,
        reply_parents: parents,
        replies: [...earlier.filter(isMessage), ...(page.replies ?? [])],
        replies_remaining: remaining,
      }
    : {
        ...page,
        reply_parents: parents,
        replies: [...earlier.filter(isComment), ...(page.replies ?? [])],
        replies_remaining: remaining,
      };
}

/** No entry unread, while the list's marks are still read. */
const NOTHING_UNREAD: ReadonlySet<string> = new Set();

/** `held` with each entry of `unread` it lacks, or `held` itself where it lacks none, so a render
 *  that adds no entry keeps the set it had. */
function withUnread(held: ReadonlySet<string>, unread: ReadonlySet<string>): ReadonlySet<string> {
  for (const id of unread) {
    if (!held.has(id)) return new Set([...held, ...unread]);
  }
  return held;
}

interface Placed {
  readonly post: Post;
  readonly depth: number;
  readonly parent?: Actor;
}

/** Visible parents precede their children. A folded parent is named on its reply, which starts
 * at the thread's first reply depth, and so is a parent no page read holds, by the author its
 * read names (`parents`, S10). Siblings follow the shared preference in either order. */
function placedEntries(
  record: ThreadRecord,
  replies: readonly Post[],
  order: ThreadOrder,
  parents: Readonly<Record<string, Actor>>
): readonly Placed[] {
  if (record.kind === "ask") return [];
  const shown = new Set(replies.map((post) => post.id));
  const all = new Map([record.root, ...record.replies].map((post) => [post.id, post]));
  const children = new Map<string, Placed[]>();
  for (const post of replies) {
    const parentId = "in_reply_to" in post ? post.in_reply_to : post.answers;
    const parentShown = parentId === record.root.id || (parentId != null && shown.has(parentId));
    const under = parentShown && parentId != null ? parentId : record.root.id;
    const sibling = children.get(under) ?? [];
    sibling.push({
      depth: 0,
      parent:
        parentShown || parentId == null
          ? undefined
          : (all.get(parentId)?.author ?? parents[parentId]),
      post,
    });
    children.set(under, sibling);
  }
  const placed: Placed[] = [];
  const walk = (id: string, depth: number) => {
    const siblings = children.get(id) ?? [];
    siblings.sort(
      (one, two) =>
        (order === "oldest" ? 1 : -1) * compareTimestamps(one.post.created_at, two.post.created_at)
    );
    for (const entry of siblings) {
      placed.push({ ...entry, depth });
      walk(entry.post.id, depth + 1);
    }
  };
  walk(record.root.id, 1);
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
  if (root.target === null) return undefined;
  const last = newestAttempt(messages.length === 0 ? [record.root, ...record.replies] : messages);
  return { delivery: deliveryMode(last?.delivery ?? "") ?? "steer", target: root.target };
}

type OpenBox = { readonly kind: "reply" | "edit"; readonly id: string };
function escapeTakesTheCaret(event: KeyboardEvent<HTMLElement>): void {
  if (event.key !== "Escape" || inputMethodKey(event)) return;
  if (!(event.target instanceof HTMLElement) || !takesText(event.target)) return;
  event.preventDefault();
  event.target.blur();
}

/** Participants are one group after the source line: five avatar/name pairs, then +N.
 * A phone keeps their avatars. Authors already named by the source are not repeated. */
function Participants({
  actors,
  project,
}: {
  readonly actors: readonly Actor[];
  readonly project: string;
}): ReactNode {
  const [all, setAll] = useState(false);
  if (actors.length === 0) return null;
  return (
    <div className="flex min-w-0 flex-wrap items-center gap-x-3 gap-y-1">
      <span className={`text-xs ${pageQuietText}`} {...pageChrome}>
        {THREADS_WORDS.in_thread}
      </span>
      {(all ? actors : actors.slice(0, 5)).map((actor) => (
        <span
          className="inline-flex min-w-0 items-center gap-2 text-sm"
          key={`${actor.kind}:${actor.id}`}
        >
          <AskAvatar actor={actor} tone="page" />
          <span className="max-md:hidden">
            <RecordAuthor actor={actor} project={project} />
          </span>
        </span>
      ))}
      {all || actors.length <= 5 ? null : (
        <button
          aria-expanded={all}
          className={THREADS_CONTROL}
          onClick={() => setAll(true)}
          type="button"
          {...authorText}
        >
          +{actors.length - 5}
        </button>
      )}
    </div>
  );
}

/** One frame per record. AskCard owns every ask state, its thread and its box. Other kinds
 * share a source, quote, whole root, shared reply head and fold, and one composer beside the
 * newest reply. The surrounding ThreadsView alone draws Back/Previous/Next. */
export function OpenedRecord({
  focus,
  issue,
  marks,
  record: given,
  thread: givenThread,
}: {
  readonly focus?: string;
  readonly issue: IssueDetails;
  /** What the list's row marks are read from (`useThreadLists`), undefined until each read has
   *  answered: the record's unread entries are the ones its row counts (`recordUnread`). */
  readonly marks: MarkReads | undefined;
  readonly record: ThreadRecord;
  readonly thread: readonly ThreadRecord[];
}): ReactNode {
  // The record's own read of its thread (dispatch://INFRA-6935, S10): its newest 200 replies, and
  // each earlier page of 200 only when the reader presses for it (`record-reads.ts`). A page row
  // holds the newest five replies alone (S9), so the record reads its thread where its row holds
  // part of it (`earlier`). A complete row stays drawn from `given` even if an older lookup is
  // cached. A partial row is drawn from `given` until the read answers under the lookup's shared
  // key. An ask's card reads its own thread.
  const paged = given.kind !== "ask" && given.earlier > 0;
  const queryClient = useQueryClient();
  // A quoted record's lookup was read by its record id, but answered its conversation's root.
  // Keep that bounded read active instead of sending the same page again by the root id.
  const lookupQuery = messagePageQuery(issue.key, given.id);
  const lookupPage =
    given.kind === "message"
      ? queryClient.getQueryData<RecordPage>(lookupQuery.queryKey)
      : undefined;
  const pageQuery =
    lookupPage !== undefined && "message" in lookupPage && lookupPage.message.id === given.thread
      ? lookupQuery
      : recordPageQuery(given, issue.key);
  const pageRead = useQuery({
    ...pageQuery,
    ...EVENT_FRESH,
    enabled: paged,
  });
  const page = paged ? pageRead.data : undefined;
  const pages = useEarlierReplyPages<CommentWithTrees | MessageWithTrees>(page, (before) =>
    recordEarlierPage(given, issue.key, before)
  );
  const conversation = useQuery({ ...issueMessagesQuery(issue.key), enabled: false });
  const read = useMemo(() => {
    if (page === undefined) return undefined;
    const source = withEarlier(page, pages.replies, pages.remaining, pages.parents);
    if ("message" in source) return messageRecordPage(source, conversation.data, focus);
    const thread = threadRecords(source);
    return { parents: pages.parents, records: thread, thread };
  }, [conversation.data, focus, page, pages.parents, pages.remaining, pages.replies]);
  const record = read?.records.find((one) => one.id === given.id) ?? given;
  const thread = read?.thread ?? givenThread;
  const text = useAgentText();
  const { agents } = useAgents(false);
  const named = threadRow(record, {
    author: text.author,
    project: issue.project,
    recipient: recordRecipient(agents, record),
  });
  const viewer = useQuery({ ...whoAmIQuery(), ...EVENT_FRESH }).data?.login;
  const [open, setOpen] = useState<OpenBox>();
  const [expanded, setExpanded] = useState(focus !== undefined);
  // Track address requests separately from the reader's fold choice. A new request may reveal a
  // folded reply without resetting the kept record or its composers.
  const [asked, setAsked] = useState({ entry: focus, revealed: false });
  const [order, setOrder] = useThreadOrder();
  const article = useRef<HTMLElement>(null);
  const focused = useRef<HTMLLIElement>(null);
  const focusedFor = useRef<string | undefined>(undefined);
  useLayoutEffect(() => {
    const element = article.current;
    // A split owns this scroll even before its height is measured and it first overflows.
    // Walking every scrollable box here would also move the page above that column.
    const scroller = element === null ? null : scrollingAncestor(element);
    if (element !== null) {
      if (scroller === null) placeInView(element, { block: "nearest" });
      else if (element.getClientRects().length > 0) {
        moveTheBox(scroller, nearestScroll(element.getBoundingClientRect(), placingPort(scroller)));
      }
      // The page's scroll padding knows its header, not Threads' strip. On this opening alone,
      // reveal the existing head by the same nearest rule, with the measured strip and 8 px clear.
      const strip =
        element.parentElement?.querySelector<HTMLElement>("[data-thread-strip]") ?? null;
      const head = element.querySelector<HTMLElement>(
        "[data-thread-record-head], [data-ask-card-head]"
      );
      if (strip !== null && head !== null && head.getClientRects().length > 0) {
        const port = placingPort(scroller);
        moveTheBox(
          scroller,
          nearestScroll(head.getBoundingClientRect(), {
            bottom: port.bottom,
            top: Math.max(port.top, strip.getBoundingClientRect().bottom + 8),
          })
        );
      }
    }
  }, []);
  // Focus each newly addressed entry, not every render or fold press. A split owns this scroll
  // before its height is measured, so native focus must leave the page still. ThreadsView places
  // the entry inside the column once its height is known.
  useLayoutEffect(() => {
    if (focusedFor.current === focus) return;
    focusedFor.current = undefined;
    if (focus === undefined || focused.current === null) return;
    focusedFor.current = focus;
    const element = article.current;
    const scroller = element === null ? null : scrollingAncestor(element);
    focused.current.focus(scroller === null ? undefined : { preventScroll: true });
  });
  const closed = issue.closed_at !== null;
  const newest = record.writes.reduce(
    (latest, write) => (compareTimestamps(write.at, latest.at) > 0 ? write : latest),
    record.writes[0] ?? { at: record.lastActivity, author: record.root.author, id: record.root.id }
  );
  const previousNewest = useRef(newest.id);
  const [jumpToNewest, setJumpToNewest] = useState(false);
  useLayoutEffect(() => {
    if (previousNewest.current === newest.id) return;
    previousNewest.current = newest.id;
    const entry = article.current?.querySelector<HTMLElement>(`[data-thread-entry="${newest.id}"]`);
    setJumpToNewest(
      entry !== undefined &&
        entry !== null &&
        entry.getBoundingClientRect().bottom > window.innerHeight
    );
  }, [newest.id]);
  const { ref: markRef } = useMarkThreadRead({
    enabled: record.kind !== "ask",
    freshness: EVENT_FRESH,
    newestShownAt: newest.at,
    owner: { issue: issue.key },
    threadId: record.thread,
  });
  // The unread entries by the rule the list's row counts its mark by, for a record the reader
  // wrote in and for one they never wrote in alike, so the dots and the fold the record opens
  // with agree with the row.
  const unread = useMemo(
    () => (marks === undefined ? NOTHING_UNREAD : recordUnread(record, marks)),
    [marks, record]
  );
  // Which replies the fold holds is read from every reply this record has drawn unread since it
  // opened, so a read mark that lands later folds nothing on screen: a node is folded only when
  // the reader folds it (root R6), and nothing moves under the reader (INFRA-1196's architect on
  // F004, dispatch://INFRA-6935/comment/f6c46cbf-cc0f-4d0d-a477-aae80161ac2b). A reply that
  // arrives unread joins them, and shows. The fold's count of unread replies reads the current
  // read state instead, as the dots do, so after a late read mark the fold names the replies it
  // holds and none of them new (`foldedUnread` below; the architect,
  // dispatch://INFRA-6935/comment/16ddf47f-9795-4bc3-a2e8-17b379494488). The reader's press on
  // the fold alone starts the set again from what is unread then; a reopen or another record
  // mounts this one anew (`ThreadsView` keys it by the record's id). The set grows during the
  // render, as `asked` changes below, so no frame draws the fold of a smaller set.
  const [seenUnread, setSeenUnread] = useState(unread);
  const foldUnread = withUnread(seenUnread, unread);
  if (foldUnread !== seenUnread) setSeenUnread(foldUnread);
  // The replies of the record's thread not read yet, which the fold names with those it holds
  // and its second control reads 200 at a time (`EarlierReplies`; the architect's ruling
  // dispatch://INFRA-6935/comment/93ab8745-d00b-4586-94f0-44693e6985f2). Until the record's own
  // read answers, they are what its row counted past the replies the row holds, and no press
  // reads them.
  const earlier: EarlierPages | undefined =
    record.earlier === 0
      ? undefined
      : {
          count: record.earlier,
          onRead: pages.read,
          reading: page === undefined || pages.reading,
        };
  const registry = useAgentRegistry(false);
  const target = useMemo(
    () => (record.kind === "message" ? messageThread(record, thread) : undefined),
    [record, thread]
  );
  // The head, the source and each box's To line name the recipient from the same held authors.
  const recipientNames: RecipientNames = { authors: record.authors };
  const recipient =
    target === undefined ? undefined : recipientActor(agents, target.target, record.authors);
  const link = nodeLink(record, issue.key);
  const leave = () => setOpen(undefined);
  // An entry quotes into the standing reply box while no reply from it is out. AskCard owns
  // the equivalent hand-off between an open ask's answer box and a settled ask's reply box.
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
    : (blocks: readonly string[]) => {
        setOpen(undefined);
        quoteInto(footKey, blocks);
      };
  const layout = threadLayout<Post>({
    collapse: true,
    order,
    replies: record.replies,
    unread: foldUnread,
  });
  // The replies the fold holds that are unread now, which its label counts as the dots mark them.
  const foldedUnread = layout.folded.filter((post) => unread.has(post.id)).length;
  // Reveal a newly addressed folded reply before committing. Both the focus effect and the
  // parent's split placement must find it in that commit. Unchanged requests leave manual folds
  // alone.
  const focusHeld =
    focus !== undefined &&
    (record.root.id === focus || record.replies.some((post) => post.id === focus));
  if (asked.entry !== focus || (!asked.revealed && focusHeld)) {
    setAsked({ entry: focus, revealed: focusHeld });
    if (focusHeld && !expanded && layout.folded.some((post) => post.id === focus)) {
      setExpanded(true);
    }
  }
  const visible = expanded ? [...layout.folded, ...layout.shown] : layout.shown;
  const placed = placedEntries(record, visible, order, read?.parents ?? pages.parents);
  const source =
    target === undefined ? undefined : (
      <>
        <span {...pageChrome}> {THREADS_WORDS.source_to} </span>
        <MessageRecipient names={recipientNames} target={target.target} />
        {recipient === undefined ? null : (
          <span {...pageChrome}>
            {" · "}
            {THREADS_WORDS.agent_states[registry.state(recipient.id)]}
          </span>
        )}
      </>
    );
  const drawEntry = ({ depth, parent, post }: Placed): ReactNode => {
    const own =
      record.kind !== "message" &&
      !closed &&
      postDeletion(post) === null &&
      isViewer(post.author, viewer);
    const editing = open?.kind === "edit" && open.id === post.id;
    return (
      <RecordEntry
        beforeWords={
          depth === 0 ? (
            <div className="mt-3 space-y-3">
              <Participants actors={people} project={issue.project} />
              <ThreadQuote conversation={link} issue={issue} record={record} />
            </div>
          ) : undefined
        }
        depth={depth}
        edit={
          !editing ? undefined : (
            <CommentEditBox
              body={post.body}
              id={post.id}
              inAsk={"ask_id" in post && post.ask_id !== null}
              issueKey={issue.key}
              onLeave={leave}
            />
          )
        }
        focusRef={focus === post.id ? focused : undefined}
        key={post.id}
        kind={record.kind === "message" ? "message" : "comment"}
        markRef={newest.id === post.id ? markRef : undefined}
        onEdit={own ? () => setOpen({ id: post.id, kind: "edit" }) : undefined}
        onQuote={quoteEntry}
        onReply={() => setOpen({ id: post.id, kind: "reply" })}
        parent={parent}
        post={post}
        project={issue.project}
        source={depth === 0 ? source : undefined}
        unread={unread.has(post.id)}
      />
    );
  };
  const replyBox = (post: Post, depth: number): ReactNode => (
    <li
      className={`min-w-0 ${ENTRY_INDENT}`}
      data-thread-box={post.id}
      key={`box-${post.id}`}
      style={depthStyle(depth + 1)}
    >
      {record.kind === "message" ? (
        <MessageBox
          address={{ inReplyTo: post.id, thread: target }}
          autoFocus
          issueKey={issue.key}
          label={CONTROL_LABELS.reply}
          onLeave={leave}
          onSent={leave}
          recipientNames={recipientNames}
          sendKey={["threads-message", record.id, post.id]}
        />
      ) : (
        <CommentBox
          closed={closed}
          issueKey={issue.key}
          onLeave={leave}
          parent={post}
          sendKey={["threads-reply", record.id, post.id]}
        />
      )}
    </li>
  );
  const drawEntries = (entries: readonly Placed[]) =>
    entries.flatMap((entry) =>
      open?.kind === "reply" && open.id === entry.post.id
        ? [drawEntry(entry), replyBox(entry.post, entry.depth)]
        : [drawEntry(entry)]
    );
  if (record.kind === "ask")
    return (
      <article
        className="min-w-0"
        data-thread-record={record.id}
        onKeyDown={escapeTakesTheCaret}
        ref={article}
      >
        {/* The card reads its own thread, 200 replies at a time (`repliesPage`, S10), from the
            ask the record holds: Threads reads no list of the issue's asks to open one. */}
        <AskSnoozeWritesProvider>
          <AskCard
            ask={record.root}
            head={{
              issueLine: false,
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
            markRead
            pictureRuns="side-by-side"
            referenceStyle="full"
            repliesPage={REPLIES_PAGE}
            variant="full"
          />
        </AskSnoozeWritesProvider>
      </article>
    );
  const foot =
    open !== undefined ? null : (
      <div className="mt-4" data-thread-box="foot">
        {record.kind === "message" ? (
          <MessageBox
            address={{ inReplyTo: record.root.id, thread: target }}
            issueKey={issue.key}
            label={CONTROL_LABELS.reply}
            recipientNames={recipientNames}
            sendKey={footKey}
          />
        ) : (
          <CommentBox closed={closed} issueKey={issue.key} parent={record.root} sendKey={footKey} />
        )}
      </div>
    );
  const root = { depth: 0, post: record.root };
  const rootReplying = open?.kind === "reply" && open.id === record.root.id;
  const known = new Set([
    `${record.root.author.kind}:${record.root.author.id}`,
    ...(recipient === undefined ? [] : [`${recipient.kind}:${recipient.id}`]),
  ]);
  const people = named.actors.filter((actor) => !known.has(`${actor.kind}:${actor.id}`));
  // The fold stands where it holds a reply or names one not read yet, and while it is open it
  // draws the replies in place of the list under it.
  const expandedFold = expanded && (layout.folded.length > 0 || earlier !== undefined);
  const fold = (
    <EarlierReplies
      controlClassName={THREADS_CONTROL_START}
      count={layout.folded.length}
      earlier={earlier}
      onToggle={() => {
        // The reader acts on the fold, so from this press it folds by what is unread now.
        setSeenUnread(unread);
        setExpanded((value) => !value);
      }}
      open={expanded}
      replies={(id) => (
        <>
          <ol className="min-w-0 space-y-4" id={id}>
            {drawEntries(placed)}
          </ol>
          {resolved}
        </>
      )}
      repliesBeforeControl={layout.composerFirst}
      unread={foldedUnread}
    />
  );
  const resolved =
    record.kind !== "comment" ||
    !record.root.resolved ||
    record.root.resolved_by === null ||
    record.root.resolved_at === null ? null : (
      <p className={`mt-4 text-xs ${pageQuietText}`}>
        <span {...pageChrome}>{THREADS_WORDS.resolved_by} </span>
        <RecordAuthor actor={record.root.resolved_by} project={issue.project} />
        <span {...pageChrome}>{" · "}</span>
        <Timestamp at={record.root.resolved_at} />
      </p>
    );
  return (
    <article
      className={RECORD_FRAME}
      data-thread-record={record.id}
      onKeyDown={escapeTakesTheCaret}
      ref={article}
    >
      <RecordHead
        conversation={link}
        document={recordDocument(record, issue).current}
        issueKey={issue.key}
        live={
          recipient === undefined ? undefined : (
            <WorkspaceLink
              className={THREADS_CONTROL}
              to={buildReferencePath({ kind: "agent-session", session: recipient.id })}
              {...pageChrome}
            >
              {THREADS_WORDS.open_live}
            </WorkspaceLink>
          )
        }
        record={record}
        text={named}
        viewer={viewer}
      />
      <div className={`min-w-0 space-y-3 ${RECORD_BODY}`}>
        <ol className="min-w-0 space-y-3">{drawEntry(root)}</ol>
        {rootReplying ? <ol>{replyBox(record.root, 0)}</ol> : null}
      </div>
      <section className={`min-w-0 space-y-3 border-t ${RECORD_BODY} ${pageHairBorder}`}>
        <ThreadHead
          controlHeight={POINTER_HEIGHT}
          count={record.replies.length + record.earlier}
          onOrderChange={setOrder}
          order={order}
        />
        {layout.composerFirst ? foot : fold}
        {expandedFold ? null : <ol className="min-w-0 space-y-4">{drawEntries(placed)}</ol>}
        {expandedFold ? null : resolved}
        {layout.composerFirst ? fold : foot}
      </section>
      {!jumpToNewest ? null : (
        <div className="pointer-events-none sticky bottom-4 flex justify-end px-4 pb-4">
          <button
            aria-label={THREADS_WORDS.newest_reply}
            className={`pointer-events-auto border shadow-sm ${THREADS_CONTROL} ${pagePaperBg} ${pageHairBorder}`}
            data-thread-jump=""
            onClick={() => {
              const entry = article.current?.querySelector<HTMLElement>(
                `[data-thread-entry="${newest.id}"]`
              );
              if (entry !== undefined && entry !== null) placeInView(entry, { block: "nearest" });
              setJumpToNewest(false);
            }}
            type="button"
          >
            <ChevronDownIcon />
          </button>
        </div>
      )}
    </article>
  );
}
