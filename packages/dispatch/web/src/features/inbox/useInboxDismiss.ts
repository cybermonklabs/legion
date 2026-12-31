import {
  INBOX_DISMISS_ROW_PREFIXES,
  inboxThreadRow,
} from "@legion/contracts/dispatch-api-constants";
import type {
  InboxThreadFilters,
  MarkItemV2,
  MarkSetV2,
  MarkUpdatesV2,
  MeInboxCounts,
} from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { inboxDismissByTypeRequest, inboxMarksRequest, isThreadGone } from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesKey,
  userAgentStateQuery,
} from "../../api/queries";
import type {
  InboxDismissResponse,
  InboxTypedDismissRequest,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { inboxThreadsWritten } from "../../api/write-events";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxShow } from "../refs/routes";
import type { KeptNote } from "../writes/KeptWriteNotice";
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { type KeptSurfaceWrite, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { withUnreadTaken } from "./one-read";
import { inboxWriteScope, inWriteScope } from "./write-scope";

type DismissMark = Extract<MarkItemV2, { kind: "message" | "thread" }>;

export interface InboxDismissRow {
  readonly id: string;
  readonly mark: DismissMark;
}

export function dismissThreadRow(thread: MyReplyRow): InboxDismissRow {
  const row = inboxThreadRow(thread);
  return {
    id: rowId({ kind: "thread", thread }),
    mark:
      row.kind === "agent"
        ? {
            dismissed: true,
            id: row.thread_id,
            kind: "message",
            newest_reply: row.reply.id,
            unread_replies: row.unread_reply_ids,
          }
        : { dismissed: true, id: row.thread_id, kind: "thread", version: row.version },
  };
}

export function dismissRow(row: InboxListRow): InboxDismissRow | undefined {
  const thread =
    row.kind === "thread" ? row.thread : row.kind === "answered" ? row.answered.thread : undefined;
  if (thread === undefined) return undefined;
  const named = dismissThreadRow(thread);
  const prefixes = Object.values(INBOX_DISMISS_ROW_PREFIXES);
  return prefixes.some((prefix) => named.id.startsWith(prefix)) ? named : undefined;
}

export type InboxDismissInput =
  | { readonly restore?: boolean; readonly rows: readonly InboxDismissRow[] }
  | { readonly filters: InboxFilters; readonly restore?: boolean; readonly through: string };

export type InboxDismissBody =
  | InboxTypedDismissRequest
  | { readonly items: DismissMark[] }
  | { readonly filter: InboxThreadFilters; readonly set: MarkSetV2 };

export function inboxDismissBody(input: InboxDismissInput): InboxDismissBody {
  const restoring = input.restore === true;
  if ("rows" in input) {
    return {
      items: input.rows.map(({ mark }) =>
        restoring ? { dismissed: false, id: mark.id, kind: mark.kind } : mark
      ),
    };
  }
  const scope = inboxWriteScope(input.filters);
  if (scope.type !== undefined) {
    return {
      ...scope,
      dismiss_through: input.through,
      ...(restoring ? { restore: true } : {}),
    };
  }
  return {
    filter: scope,
    set: { dismissed_through: input.through, ...(restoring ? { dismissed: false } : {}) },
  };
}

export function dismissesThread(thread: MyReplyRow, input: InboxDismissInput): boolean {
  if ("rows" in input) {
    const id = rowId({ kind: "thread", thread });
    return input.rows.some((row) => row.id === id);
  }
  const at =
    input.restore === true
      ? (thread.dismissed_at ?? thread.reply.created_at)
      : thread.reply.created_at;
  if (compareTimestamps(at, input.through) > 0) return false;
  return inWriteScope(thread, inboxWriteScope(input.filters));
}

function threadsOf(count: number): string {
  return `${count} ${count === 1 ? "thread" : "threads"}`;
}

export function dismissRefusalText(count: number, restore: boolean, reason: string): string {
  const what = restore
    ? `move ${threadsOf(count)} back to the Inbox`
    : `dismiss ${threadsOf(count)}`;
  return `Could not ${what}: ${reason.replace(/\.$/u, "")}.`;
}

const DISMISS_MADE = "made";

function dismissalOf(count: number | undefined, restore: boolean): string {
  if (count === undefined) return "the move of every selected thread back to the Inbox";
  return restore
    ? `the move of ${threadsOf(count)} back to the Inbox`
    : `the dismissal of ${threadsOf(count)}`;
}

export function dismissStoppedText(
  count: number | undefined,
  restore: boolean,
  stopped: SendStoppedError
): string {
  const them = count === 1 ? "it" : "them";
  return stoppedWriteNote(dismissalOf(count, restore), DISMISS_MADE, {
    anew: restore
      ? `Moving ${them} back again sends a new write.`
      : `Dismissing ${them} again sends a new write.`,
    stopped,
  });
}

interface KeptDismissBody {
  readonly items?: readonly Pick<DismissMark, "dismissed">[];
  readonly restore?: boolean;
  readonly set?: MarkSetV2;
  readonly threads?: readonly string[];
}

export function dismissKeptText(
  body: KeptDismissBody | undefined,
  kept: Pick<KeptSurfaceWrite, "method" | "refusal" | "refused">
): string {
  const rows = body?.items ?? body?.threads;
  const restore = body?.restore === true || (body?.set ?? body?.items?.[0])?.dismissed === false;
  return keptNote(kept, dismissalOf(rows?.length, restore), DISMISS_MADE);
}

function dismissSubject(restore: boolean): string {
  return restore ? "dismiss:dismissed" : "dismiss:inbox";
}

interface DroppedRow {
  readonly at: number;
  readonly row: MyReplyRow;
}

function withoutRows(
  answer: MyRepliesResponse,
  input: InboxDismissInput
): { answer: MyRepliesResponse; dropped: readonly DroppedRow[] } {
  const dropped: DroppedRow[] = [];
  const rows = (answer.rows ?? []).filter((row, at) => {
    if (!dismissesThread(row, input)) return true;
    dropped.push({ at, row });
    return false;
  });
  if (dropped.length === 0) return { answer, dropped };
  return {
    answer: { ...answer, rows, total: Math.max(0, answer.total - dropped.length) },
    dropped,
  };
}

function withRows(answer: MyRepliesResponse, dropped: readonly DroppedRow[]): MyRepliesResponse {
  if (dropped.length === 0) return answer;
  const rows = [...(answer.rows ?? [])];
  const here = new Set(rows.map((row) => rowId({ kind: "thread", thread: row })));
  let back = 0;
  for (const { at, row } of [...dropped].sort((left, right) => left.at - right.at)) {
    const id = rowId({ kind: "thread", thread: row });
    if (here.has(id)) continue;
    here.add(id);
    rows.splice(Math.min(at, rows.length), 0, row);
    back += 1;
  }
  return back === 0 ? answer : { ...answer, rows, total: answer.total + back };
}

interface DismissRollback {
  readonly count: MeInboxCounts | undefined;
  readonly inbox: readonly DroppedRow[];
  readonly dismissed: readonly (readonly DroppedRow[])[];
}

function droppedRows(rollback: DismissRollback | undefined): readonly DroppedRow[] {
  return [...(rollback?.inbox ?? []), ...(rollback?.dismissed ?? []).flat()];
}

interface DismissedPages {
  readonly pageParams: readonly unknown[];
  readonly pages: readonly MyRepliesResponse[];
}

export interface InboxDismiss {
  readonly pending: ReadonlySet<string>;
  readonly refusal: string | undefined;
  readonly kept: KeptNote | undefined;
  readonly submit: (input: InboxDismissInput) => void;
}

export function useInboxDismiss({
  onSettled,
  show,
}: {
  readonly onSettled?: (ids: readonly string[], refused: boolean) => void;
  readonly show?: InboxShow;
} = {}): InboxDismiss {
  const queryClient = useQueryClient();
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const inboxKey = inboxThreadsQuery().queryKey;
  const dismissedKey = dismissedThreadsQuery().queryKey;
  const countKey = myInboxCountQuery().queryKey;

  const live = (rows: readonly string[], out: boolean) => {
    setPending((current) => {
      const next = new Set(current);
      for (const id of rows) {
        if (out) next.add(id);
        else next.delete(id);
      }
      return next;
    });
  };

  const write = useKeyedWrite<
    InboxDismissResponse | MarkUpdatesV2,
    InboxDismissInput,
    DismissRollback
  >({
    drawnFor: show === undefined ? undefined : dismissSubject(show === "done"),
    holds: () => ({ endsOn: inboxThreadsWritten, keys: [inboxKey, dismissedKey, countKey] }),
    inline: true,
    label: (input) => (input.restore === true ? "Threads moved to the Inbox" : "Threads dismissed"),
    made: DISMISS_MADE,
    onError: (error, input, rollback) => {
      const named = "rows" in input ? input.rows.length : undefined;
      setRefusal(
        error instanceof SendStoppedError
          ? dismissStoppedText(named, input.restore === true, error)
          : dismissRefusalText(
              named ?? droppedRows(rollback).length,
              input.restore === true,
              error.message
            )
      );
      if (isThreadGone(error)) void queryClient.invalidateQueries({ queryKey: myRepliesKey });
      if (rollback === undefined) return;
      queryClient.setQueryData<MyRepliesResponse>(inboxKey, (current) =>
        current === undefined ? current : withRows(current, rollback.inbox)
      );
      queryClient.setQueryData<DismissedPages>(dismissedKey, (current) =>
        current === undefined
          ? current
          : {
              ...current,
              pages: current.pages.map((page, index) =>
                withRows(page, rollback.dismissed[index] ?? [])
              ),
            }
      );
      if (rollback.count !== undefined) queryClient.setQueryData(countKey, rollback.count);
    },
    onMutate: async (input) => {
      setRefusal(undefined);
      await Promise.all(
        [inboxKey, dismissedKey, countKey].map((queryKey) =>
          queryClient.cancelQueries({ queryKey })
        )
      );
      const restoring = input.restore === true;
      let inbox: readonly DroppedRow[] = [];
      let dismissed: readonly (readonly DroppedRow[])[] = [];
      if (restoring) {
        const pages = queryClient.getQueryData<DismissedPages>(dismissedKey);
        if (pages !== undefined) {
          const applied = pages.pages.map((page) => withoutRows(page, input));
          dismissed = applied.map(({ dropped }) => dropped);
          queryClient.setQueryData<DismissedPages>(dismissedKey, {
            ...pages,
            pages: applied.map(({ answer }) => answer),
          });
        }
      } else {
        const answer = queryClient.getQueryData<MyRepliesResponse>(inboxKey);
        if (answer !== undefined) {
          const applied = withoutRows(answer, input);
          inbox = applied.dropped;
          queryClient.setQueryData(inboxKey, applied.answer);
        }
      }
      const count = queryClient.getQueryData(countKey);
      const unread = inbox.filter(({ row }) => row.unread).length;
      if (count !== undefined && unread > 0) {
        queryClient.setQueryData(countKey, withUnreadTaken(count, unread));
      }
      return { count: unread > 0 ? count : undefined, dismissed, inbox };
    },
    onSuccess: () => {
      void queryClient.invalidateQueries({ queryKey: myRepliesKey });
      void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
    },
    onSettled: (_data, error, input, context) => {
      const refused = error !== null;
      if ("rows" in input) {
        const ids = input.rows.map(({ id }) => id);
        live(ids, false);
        onSettled?.(ids, refused);
        return;
      }
      onSettled?.(
        droppedRows(context).map(({ row }) => rowId({ kind: "thread", thread: row })),
        refused
      );
    },
    request: (input) => {
      const body = inboxDismissBody(input);
      return "items" in body || "filter" in body
        ? inboxMarksRequest(body)
        : inboxDismissByTypeRequest(body);
    },
    subject: (input) => dismissSubject(input.restore === true),
    target: () => "inbox:dismiss",
  });
  const { kept } = write;

  return {
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: dismissKeptText(kept.body as KeptDismissBody | undefined, kept),
            retry: kept.retry,
          },
    pending,
    refusal,
    submit: (input) => {
      if ("rows" in input) {
        if (input.rows.length === 0) return;
        live(
          input.rows.map(({ id }) => id),
          true
        );
      }
      write.mutate(input);
    },
  };
}
