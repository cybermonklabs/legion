import { useInfiniteQuery, useQuery, useQueryClient } from "@tanstack/react-query";
import { type ReactNode, useEffect, useState } from "react";
import { Link } from "react-router-dom";

import { api } from "../../../api/client";
import { inboxThreadsKey } from "../../../api/queries";
import type { MyReplyRow } from "../../../api/types";
import { MoreIcon } from "../../../components/design-controls";
import { PanelTrigger } from "../../../components/PanelTrigger";
import { useCopyFeedback } from "../../../hooks/useCopyFeedback";
import { dsCardHead, pageFailedText, pageMarkBg } from "../../../theme/classes";
import { pageInkText, pageMutedText } from "../../../theme/shell-classes";
import { dismissThreadRow, useInboxDismiss } from "../../inbox/useInboxDismiss";
import { useCommentActionQueue } from "../../margin/useCommentActionQueue";
import { isViewer } from "../../refs/actor";
import { CopyRefButton } from "../../refs/CopyRefButton";
import { EVENT_FRESH } from "../../refs/reference-target";
import { buildDispatchReference } from "../../refs/routes";
import { useKeymap } from "../../shell/keymap";
import { authorText, pageChrome } from "../page-structure";
import { ANSWER_LINES, CONTROL_LABELS, THREADS_WORDS } from "../page-words";
import { KindWords } from "./ThreadRow";
import { THREADS_CONTROL } from "./thread-controls";
import type { ThreadRecord } from "./thread-records";
import type { RowText } from "./thread-row";

/** Inbox state is read only for an opened record the reader wrote in. Dismissed pages are
 * cached by issue and advanced only until that record is found or the cursor chain ends.
 * The Inbox prefixes let its versioned write refresh these same reads. */
function RecordDismiss({
  issueKey,
  record,
  viewer,
}: {
  readonly issueKey: string;
  readonly record: ThreadRecord;
  readonly viewer: string | undefined;
}): ReactNode {
  const enabled =
    record.kind !== "ask" && record.threadWriters.some((actor) => isViewer(actor, viewer));
  // The Inbox's own two keys, narrowed to this issue. No Inbox query is spread into these reads:
  // its options would bring its own key's type, which this key is not.
  const inbox = useQuery({
    ...EVENT_FRESH,
    queryKey: [...inboxThreadsKey, "inbox", { issue: issueKey }],
    queryFn: () => api.listMyReplies({ issue: issueKey, state: "inbox" }),
    enabled,
  });
  const dismissed = useInfiniteQuery({
    ...EVENT_FRESH,
    queryKey: [...inboxThreadsKey, "dismissed", { issue: issueKey }],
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
    enabled,
  });
  const restored = dismissed.data?.pages.reduce<MyReplyRow | undefined>(
    (found, page) => found ?? (page.rows ?? []).find((row) => row.thread_id === record.thread),
    undefined
  );
  const row = restored ?? inbox.data?.rows?.find((one) => one.thread_id === record.thread);
  const cursor = dismissed.data?.pages.at(-1)?.next_cursor;
  // A repeated cursor is a failed read, not evidence that the target is absent.
  const repeatedCursor =
    row === undefined && cursor != null && dismissed.data?.pageParams.includes(cursor) === true;
  const searching =
    enabled &&
    inbox.isSuccess &&
    dismissed.isSuccess &&
    row === undefined &&
    dismissed.hasNextPage &&
    !repeatedCursor;
  const { fetchNextPage, isFetching } = dismissed;
  useEffect(() => {
    if (searching && !isFetching) void fetchNextPage({ cancelRefetch: false });
  }, [fetchNextPage, isFetching, searching]);
  const write = useInboxDismiss();
  if (!enabled) return null;
  if (inbox.isError || dismissed.isError || repeatedCursor)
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
  if (inbox.isPending || dismissed.isPending || searching)
    return (
      <span className={`text-xs ${pageMutedText}`} role="status" {...pageChrome}>
        {THREADS_WORDS.inbox_loading}
      </span>
    );
  if (row === undefined) return null;
  const named = dismissThreadRow(row);
  return (
    <>
      <button
        aria-disabled={write.pending.has(named.id) || undefined}
        className={THREADS_CONTROL}
        onClick={() => {
          if (!write.pending.has(named.id))
            write.submit({ restore: restored !== undefined, rows: [named] });
        }}
        type="button"
        {...pageChrome}
      >
        {restored === undefined ? THREADS_WORDS.dismiss : THREADS_WORDS.restore_inbox}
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
      <header
        className={`flex min-w-0 flex-wrap items-center gap-2 rounded-t-lg px-4 py-2 max-md:px-3 ${dsCardHead}`}
        data-thread-record-head=""
      >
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
