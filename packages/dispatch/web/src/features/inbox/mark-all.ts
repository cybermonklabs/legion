import type { MeInboxCounts } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";

import { markInboxReadByTypeRequest, markInboxReadRequest } from "../../api/client";
import {
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesKey,
  userAgentStateQuery,
} from "../../api/queries";
import { replaceQueryData } from "../../api/query-client";
import type { InboxReadResponse, MyRepliesResponse, MyReplyRow } from "../../api/types";
import { inboxThreadsWritten } from "../../api/write-events";
import { compareTimestamps } from "../../lib/timestamps";
import { doubtedNote, endedWithoutVerdict } from "../writes/keyed-write";
import { useKeyedWrite, useRefusalOfSubject } from "../writes/useKeyedWrite";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { withUnreadTaken } from "./one-read";
import { type InboxWriteScope, inboxWriteScope, inWriteScope, sameWriteScope } from "./write-scope";

export const MARK_ALL_REFUSED_TEXT = "Nothing was marked read.";

function markAllDoubt(refusal: unknown): string | undefined {
  return doubtedNote(
    refusal,
    "the read mark",
    "saved",
    "The Inbox is read again from Dispatch, and Mark all read sends a new mark for any thread still unread."
  );
}

export type MarkAllReadBody = InboxWriteScope & { readonly read_through: string };

export function markAllReadBody(filters: InboxFilters, readThrough: string): MarkAllReadBody {
  return { ...inboxWriteScope(filters), read_through: readThrough };
}

export function marksThread(thread: MyReplyRow, body: MarkAllReadBody): boolean {
  if (!thread.unread) return false;
  if (compareTimestamps(thread.reply.created_at, body.read_through) > 0) return false;
  return inWriteScope(thread, body);
}

export function readRow(thread: MyReplyRow, readThrough: string): MyReplyRow {
  if (thread.kind === "agent") {
    return { ...thread, unread: false, unread_count: 0, unread_reply_ids: [] };
  }
  return { ...thread, read_through: readThrough, unread: false, unread_count: 0 };
}

export function applyMarkAll(
  answer: MyRepliesResponse,
  marked: ReadonlySet<string>,
  readThrough: string
): MyRepliesResponse {
  if (marked.size === 0) return answer;
  return {
    ...answer,
    rows: (answer.rows ?? []).map((row) =>
      marked.has(rowId({ kind: "thread", thread: row })) ? readRow(row, readThrough) : row
    ),
  };
}

interface MarkAllRollback {
  readonly count: MeInboxCounts | undefined;
  readonly threads: MyRepliesResponse | undefined;
}

export interface MarkAllRead {
  readonly doubt: string | undefined;
  readonly markAll: () => void;
  readonly failure: "refused" | "stopped" | undefined;
  readonly offered: boolean;
}

export function useMarkAllRead({
  asOf,
  filters,
  rows,
}: {
  readonly asOf: string | undefined;
  readonly filters: InboxFilters;
  readonly rows: readonly InboxListRow[];
}): MarkAllRead {
  const queryClient = useQueryClient();
  const threadsKey = inboxThreadsQuery().queryKey;
  const countKey = myInboxCountQuery().queryKey;
  const scope = inboxWriteScope(filters);
  const body = asOf === undefined ? undefined : markAllReadBody(filters, asOf);
  const readAgain = () => {
    void queryClient.invalidateQueries({ queryKey: myRepliesKey });
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  };
  const offered =
    body !== undefined &&
    rows.some((row) => row.kind === "thread" && marksThread(row.thread, body));

  const write = useKeyedWrite<InboxReadResponse, MarkAllReadBody, MarkAllRollback>({
    holds: () => ({ endsOn: inboxThreadsWritten, keys: [threadsKey, countKey] }),
    inline: true,
    label: () => "Inbox marked read",
    onError: (error, _input, rollback) => {
      if (endedWithoutVerdict(error)) {
        readAgain();
        return;
      }
      if (rollback === undefined) return;
      queryClient.setQueryData(threadsKey, rollback.threads);
      queryClient.setQueryData(countKey, rollback.count);
    },
    onMutate: (input) => {
      const threads = queryClient.getQueryData<MyRepliesResponse>(threadsKey);
      const count = queryClient.getQueryData(countKey);
      const marked = new Set(
        (threads?.rows ?? [])
          .filter((thread) => marksThread(thread, input))
          .map((thread) => rowId({ kind: "thread", thread }))
      );
      if (threads !== undefined) {
        replaceQueryData(
          queryClient,
          threadsKey,
          applyMarkAll(threads, marked, input.read_through)
        );
      }
      if (count !== undefined) {
        replaceQueryData(queryClient, countKey, withUnreadTaken(count, marked.size));
      }
      return { count, threads };
    },
    onSuccess: readAgain,
    request: (input) =>
      input.type === undefined ? markInboxReadRequest(input) : markInboxReadByTypeRequest(input),
    target: () => "inbox:read",
  });
  const failed = useRefusalOfSubject(write, (input) => sameWriteScope(input, scope));

  const doubt = failed ? markAllDoubt(write.error) : undefined;

  return {
    doubt,
    failure: doubt !== undefined ? "stopped" : failed ? "refused" : undefined,
    markAll: () => {
      if (body !== undefined) write.mutate(body);
    },
    offered,
  };
}
