import {
  type QueryClient,
  type QueryKey,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
} from "@tanstack/react-query";
import { type ReactNode, useEffect, useRef, useState } from "react";
import { Link } from "react-router-dom";

import { api } from "../../../api/client";
import {
  dismissedThreadsQuery,
  inboxThreadsKey,
  inboxThreadsQuery,
  myRepliesOwnerQuery,
} from "../../../api/queries";
import type { MyReplyRow } from "../../../api/types";
import { MoreIcon } from "../../../components/design-controls";
import { PanelTrigger } from "../../../components/PanelTrigger";
import { useCopyFeedback } from "../../../hooks/useCopyFeedback";
import { dsCardHead, pageFailedText, pageMarkBg } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { dashboardRepliesQuery } from "../../dashboard/useWaitingItems";
import { dismissThreadRow, useInboxDismiss } from "../../inbox/useInboxDismiss";
import { authorText, pageChrome } from "../../issue/text-marks";
import { useCommentActionQueue } from "../../margin/useCommentActionQueue";
import { isViewer } from "../../refs/actor";
import { CopyRefButton } from "../../refs/CopyRefButton";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildDispatchReference } from "../../refs/routes";
import { useKeymap } from "../../shell/keymap";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { KindWords } from "./ThreadRow";
import { POINTER_HEIGHT, THREADS_CONTROL } from "./thread-controls";
import type { ThreadRecord } from "./thread-records";
import type { RowText } from "./thread-row";

/** The record card's head band: the card's head fill under its rounded top, its line 8 px from
 *  its top and its foot and on the card's content edges, 16 px inside the frame and 12 px on a
 *  phone. The opened record's head draws its groups in it (`RecordHead`), and the record column
 *  draws it empty while it has no record to draw (`EmptyRecordHead`). */
const RECORD_HEAD_BAND = `flex min-w-0 flex-wrap items-center gap-2 rounded-t-lg px-4 py-2 max-md:px-3 ${dsCardHead}`;

/**
 * The head band drawn empty, over the line the record column draws while it has no record to draw
 * (the layouts' `record-loading`, `record-missing`, `record-failed`). It holds no word and no
 * control: its line is a hidden box one Threads control tall (`THREADS_CONTROL`), 28 px, and
 * 36 px below 768 px or with a coarse pointer (`POINTER_HEIGHT`), so the band stands as tall as an
 * opened record's head, whose controls set its line.
 */
export function EmptyRecordHead(): ReactNode {
  return (
    <div className={RECORD_HEAD_BAND}>
      <span aria-hidden="true" className={`h-7 max-md:h-9 ${POINTER_HEIGHT}`} />
    </div>
  );
}

/** The record's Inbox state as one read answers it: the thread's row, which Dismiss names, and
 *  whether the thread is dismissed. */
interface InboxAnswer {
  readonly dismissed: boolean;
  readonly row: MyReplyRow;
}

/** The rows of `GET /api/v1/me/replies` the page holds, each list under the state its read
 *  names. */
interface HeldRows {
  readonly dismissed: readonly (readonly MyReplyRow[] | null | undefined)[];
  readonly inbox: readonly (readonly MyReplyRow[] | null | undefined)[];
  readonly unread: readonly (readonly MyReplyRow[] | null | undefined)[];
}

/** The Reply row of `thread` in `rows`. An Agent row is a session's conversation, never a record
 *  of Threads. */
function threadRowIn(
  rows: readonly MyReplyRow[] | null | undefined,
  thread: string
): MyReplyRow | undefined {
  return rows?.find((row) => row.kind !== "agent" && row.thread_id === thread);
}

/**
 * The record's Inbox state as a read the page holds answers it, or undefined where none does.
 * Each read answers by the server's own rule for the state it names
 * (`packages/envoy/internal/dispatch/api/replies.go`). The three states share one filter
 * (`myRepliesOwner`, :47-78), so a row that one of them lists is the caller's row in the others
 * too. A `state=dismissed` row is dismissed (`myRepliesDismissed`, :93), and a `state=inbox` row
 * is in the Inbox (`myRepliesInbox`, :92: `replied_at is not null and dismissed_at is null`).
 * "Dismissed" is exactly `dismissed_at is not null` (:88-89), and the row of every state carries
 * that mark (`p.dismissed_at`, :230). So an unread row (`myRepliesUnread`, :91) with the mark is
 * dismissed, and one without it is in the Inbox: an unread row has a reply, because `unread` is
 * `replied_at is not null and replied_at > read_through`
 * (`store/migrations/0095_user_threads.up.sql:30`). A thread that a read does not list answers
 * nothing: an unread read leaves out each thread the reader has read, and no state is inferred
 * from which threads are Inbox threads
 * (dispatch://INFRA-6935/comment/86d41ab4-8e3e-4c89-87ac-ce6fa4e84170).
 */
function heldAnswer(held: HeldRows, thread: string): InboxAnswer | undefined {
  for (const rows of held.dismissed) {
    const row = threadRowIn(rows, thread);
    if (row !== undefined) return { dismissed: true, row };
  }
  for (const rows of held.inbox) {
    const row = threadRowIn(rows, thread);
    if (row !== undefined) return { dismissed: false, row };
  }
  for (const rows of held.unread) {
    const row = threadRowIn(rows, thread);
    if (row !== undefined) return { dismissed: row.dismissed_at != null, row };
  }
  return undefined;
}

/** `data` while its read stands. A read that an event or a write marked stale (`isInvalidated`)
 *  answers nothing until its next answer lands, because that change can have moved the thread. */
function standing<T>(client: QueryClient, queryKey: QueryKey, data: T | undefined): T | undefined {
  return client.getQueryState(queryKey)?.isInvalidated === false ? data : undefined;
}

/** Dismiss, or "Move to Inbox" once dismissed (content REC-2), in the head of an opened record
 * the reader wrote in. The head takes the record's Inbox state from a read that the page already
 * holds where one answers it (`heldAnswer`), and then sends nothing: Waiting on me's unread read,
 * the read mark's, the Inbox's own two reads where the reader has been there, and the issue's two
 * below once they are read. Only where none answers does it read the issue's `state=inbox` and
 * `state=dismissed` lists, whose keys are by issue, so at most once per issue
 * (dispatch://INFRA-6935/comment/86d41ab4-8e3e-4c89-87ac-ce6fa4e84170). The head keeps the answer
 * for as long as the record stays open: the read mark's PUT takes the thread out of the unread
 * reads, but marking a thread read moves no Inbox state, so the head keeps what it read and does
 * not read again. A read that lists the thread again replaces the answer, and so does the head's
 * own press once Dispatch takes it. A dismissal made in another tab while the record stays open,
 * of a thread already read, reaches a held read only where the Inbox's own reads are live, and
 * otherwise the head draws it at the next open. Dismissed pages are advanced only until that
 * record is found or the cursor chain ends. The Inbox prefixes let its versioned write refresh
 * these same reads. */
function RecordDismiss({
  issueKey,
  record,
  viewer,
}: {
  readonly issueKey: string;
  readonly record: ThreadRecord;
  readonly viewer: string | undefined;
}): ReactNode {
  const client = useQueryClient();
  const writer =
    record.kind !== "ask" && record.threadWriters.some((actor) => isViewer(actor, viewer));
  // The reads the page already holds, watched here and never sent from here (`enabled: false`).
  const waitingRead = dashboardRepliesQuery(issueKey);
  const unreadRead = myRepliesOwnerQuery({ issue: issueKey });
  const inboxRead = inboxThreadsQuery();
  const dismissedRead = dismissedThreadsQuery();
  const waitingOnMe = useQuery({ ...waitingRead, enabled: false });
  const unreadSet = useQuery({ ...unreadRead, enabled: false });
  const inboxList = useQuery({ ...inboxRead, enabled: false });
  const dismissedList = useInfiniteQuery({ ...dismissedRead, enabled: false });
  // The Inbox's own two keys, narrowed to this issue. No Inbox query is spread into these reads:
  // its options would bring its own key's type, which this key is not. They are sent only once
  // nothing held answers (`reading`).
  const [reading, setReading] = useState(false);
  const issueInboxKey = [...inboxThreadsKey, "inbox", { issue: issueKey }] as const;
  const issueDismissedKey = [...inboxThreadsKey, "dismissed", { issue: issueKey }] as const;
  const inbox = useQuery({
    ...EVENT_FRESH,
    queryKey: issueInboxKey,
    queryFn: () => api.listMyReplies({ issue: issueKey, state: "inbox" }),
    enabled: writer && reading,
  });
  const dismissed = useInfiniteQuery({
    ...EVENT_FRESH,
    queryKey: issueDismissedKey,
    queryFn: ({ pageParam }) =>
      api.listMyReplies({
        issue: issueKey,
        state: "dismissed",
        ...(pageParam === undefined ? {} : { cursor: pageParam }),
      }),
    initialPageParam: undefined as string | undefined,
    getNextPageParam: (page, _pages, _last, cursors) => {
      const next = page.next_cursor;
      return next == null || cursors.includes(next) ? undefined : next;
    },
    enabled: writer && reading,
  });
  const issueRow =
    dismissed.data?.pages.reduce<MyReplyRow | undefined>(
      (found, page) => found ?? threadRowIn(page.rows, record.thread),
      undefined
    ) ?? threadRowIn(inbox.data?.rows, record.thread);
  const cursor = dismissed.data?.pages.at(-1)?.next_cursor;
  // A repeated cursor is a failed read, not evidence that the target is absent.
  const repeatedCursor =
    reading &&
    issueRow === undefined &&
    cursor != null &&
    dismissed.data?.pageParams.includes(cursor) === true;
  const searching =
    writer &&
    reading &&
    inbox.isSuccess &&
    dismissed.isSuccess &&
    issueRow === undefined &&
    dismissed.hasNextPage &&
    !repeatedCursor;
  const { fetchNextPage, isFetching } = dismissed;
  useEffect(() => {
    if (searching && !isFetching) void fetchNextPage({ cancelRefetch: false });
  }, [fetchNextPage, isFetching, searching]);
  const heldIssueInbox = standing(client, issueInboxKey, inbox.data);
  const heldIssueDismissed = standing(client, issueDismissedKey, dismissed.data);
  const held = writer
    ? heldAnswer(
        {
          dismissed: [
            ...(heldIssueDismissed?.pages ?? []),
            ...(standing(client, dismissedRead.queryKey, dismissedList.data)?.pages ?? []),
          ].map((page) => page.rows),
          inbox: [heldIssueInbox?.rows, standing(client, inboxRead.queryKey, inboxList.data)?.rows],
          unread: [
            standing(client, waitingRead.queryKey, waitingOnMe.data)?.rows,
            standing(client, unreadRead.queryKey, unreadSet.data)?.rows,
          ],
        },
        record.thread
      )
    : undefined;
  const [kept, setKept] = useState<InboxAnswer>();
  if (
    held !== undefined &&
    (kept === undefined || kept.row !== held.row || kept.dismissed !== held.dismissed)
  ) {
    setKept(held);
  }
  // The issue's two reads, read and standing, list the thread nowhere: what was kept is gone.
  const listedNowhere =
    reading &&
    held === undefined &&
    heldIssueInbox !== undefined &&
    heldIssueDismissed !== undefined &&
    !searching &&
    !repeatedCursor;
  const answer =
    held ?? (listedNowhere || kept?.row.thread_id !== record.thread ? undefined : kept);
  // Where nothing answers and no held read is out, read the issue's two lists. Each held read's
  // `isFetching` is read on every render, so its start and its answer draw the head again.
  const out = [
    waitingOnMe.isFetching,
    unreadSet.isFetching,
    inboxList.isFetching,
    dismissedList.isFetching,
  ];
  if (writer && !reading && answer === undefined && !out.includes(true)) setReading(true);
  const pressed = useRef<InboxAnswer | undefined>(undefined);
  const write = useInboxDismiss({
    onSettled: (_ids, refused) => {
      // Dispatch took the press: the head draws what it made until a read answers again.
      if (!refused && pressed.current !== undefined) setKept(pressed.current);
      pressed.current = undefined;
    },
  });
  if (!writer) return null;
  if (reading && (inbox.isError || dismissed.isError || repeatedCursor))
    return (
      <span className={`text-xs ${pageFailedText}`} role="alert">
        <span {...pageChrome}>{ANSWER_LINES.threads_inbox_unreadable}</span>{" "}
        <button
          className="underline"
          onClick={() => {
            void inbox.refetch();
            void dismissed.refetch();
          }}
          type="button"
          {...pageChrome}
        >
          {CONTROL_LABELS.retry}
        </button>
      </span>
    );
  if (answer === undefined)
    return reading && !inbox.isPending && !dismissed.isPending && !searching ? null : (
      <span className={`text-xs ${pageMutedText}`} role="status" {...pageChrome}>
        {THREADS_WORDS.inbox_loading}
      </span>
    );
  const named = dismissThreadRow(answer.row);
  return (
    <>
      <button
        aria-disabled={write.pending.has(named.id) || undefined}
        className={THREADS_CONTROL}
        onClick={() => {
          if (write.pending.has(named.id)) return;
          pressed.current = { dismissed: !answer.dismissed, row: answer.row };
          write.submit({ restore: answer.dismissed, rows: [named] });
        }}
        type="button"
        {...pageChrome}
      >
        {answer.dismissed ? THREADS_WORDS.restore_inbox : THREADS_WORDS.dismiss}
      </button>
      {write.refusal === undefined ? null : (
        <span className={`text-xs ${pageFailedText}`} role="alert" {...authorText}>
          {write.refusal}
        </span>
      )}
    </>
  );
}

/** Frame groups: Kind and State, then Actions (Dismiss and More). No navigation strip lives here. */
export function RecordHead({
  conversation,
  document,
  issueKey,
  live,
  record,
  text,
  viewer,
}: {
  readonly conversation: string | undefined;
  readonly document: string | undefined;
  readonly issueKey: string;
  readonly live?: ReactNode;
  readonly record: ThreadRecord;
  readonly text: RowText;
  readonly viewer: string | undefined;
}): ReactNode {
  const [open, setOpen] = useState(false);
  const client = useQueryClient();
  const copy = useCopyFeedback();
  const reference = { id: record.root.id, key: issueKey, kind: record.kind } as const;
  const action = useCommentActionQueue({
    issue: issueKey,
    onSuccess: () => {
      void client.invalidateQueries({ queryKey: ["comments", issueKey] });
    },
  });
  useKeymap("issue", [
    {
      effect: "moves the reader",
      id: "threads-copy-reference",
      keys: "y",
      label: THREADS_WORDS.copy_reference,
      palette: false,
      run: () => copy.copy(buildDispatchReference(reference)),
    },
  ]);
  const linkClass = `${THREADS_CONTROL} w-full text-left`;
  return (
    <>
      <header className={RECORD_HEAD_BAND} data-thread-record-head="">
        {/* The kind's glyph at the row's own 12 px in its 20 px square, as the list's row draws
            it (`ThreadRow`): the header sets no text size, so it took the page's 16 px, off the
            design's type sizes. */}
        <span
          aria-hidden="true"
          className={`grid size-5 shrink-0 place-items-center rounded text-xs leading-none ${pageMarkBg} ${pageMutedText}`}
        >
          {text.glyph}
        </span>
        <h2
          className={`min-w-0 text-sm font-semibold ${pageInkText}`}
          data-thread-kind=""
          {...pageChrome}
        >
          <KindWords text={text} />
        </h2>
        {text.state === undefined ? null : (
          <span
            className={`text-xs ${pageMutedText}`}
            data-thread-gone={text.state === THREADS_WORDS.row_states.deleted ? "" : undefined}
            data-thread-state=""
            {...pageChrome}
          >
            {text.state}
          </span>
        )}
        <div className="ml-auto flex min-w-0 flex-wrap items-center gap-2">
          <RecordDismiss issueKey={issueKey} record={record} viewer={viewer} />
          <PanelTrigger
            align="right"
            appearance={{ kind: "class", className: THREADS_CONTROL }}
            label={<MoreIcon />}
            onOpenChange={setOpen}
            open={open}
            title={THREADS_WORDS.more}
          >
            {(close) => (
              <div className="flex min-w-0 flex-col">
                <span className="flex items-center justify-between gap-2 px-2">
                  <span {...pageChrome}>{THREADS_WORDS.copy_reference}</span>
                  <CopyRefButton route={reference} />
                </span>
                {document === undefined ? null : (
                  <Link className={linkClass} onClick={close} to={document} {...pageChrome}>
                    {THREADS_WORDS.open_document}
                  </Link>
                )}
                {conversation === undefined ? null : (
                  <Link className={linkClass} onClick={close} to={conversation} {...pageChrome}>
                    {THREADS_WORDS.open_in_conversation}
                  </Link>
                )}
                {record.kind !== "comment" ? null : (
                  <button
                    aria-disabled={action.pendingActionIds.has(record.root.id) || undefined}
                    className={linkClass}
                    onClick={() => {
                      close();
                      if (!action.pendingActionIds.has(record.root.id))
                        action.mutateItem({
                          id: record.root.id,
                          kind: record.root.resolved ? "reopen" : "resolve",
                        });
                    }}
                    type="button"
                    {...pageChrome}
                  >
                    {record.root.resolved ? THREADS_WORDS.reopen : THREADS_WORDS.resolve}
                  </button>
                )}
                {live}
              </div>
            )}
          </PanelTrigger>
        </div>
      </header>
      {action.actionFailure === undefined ? null : (
        <p className={`px-4 text-sm ${pageFailedText}`} role="alert">
          <span {...authorText}>{action.actionFailure.message}</span>
          {!action.actionFailure.retryable ? null : (
            <button
              className={THREADS_CONTROL}
              onClick={action.retryItem}
              type="button"
              {...pageChrome}
            >
              {CONTROL_LABELS.retry}
            </button>
          )}
        </p>
      )}
    </>
  );
}
