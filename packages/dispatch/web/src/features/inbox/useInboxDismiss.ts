import type { MyRepliesResponse, MyReplyRow } from "@legion/contracts";
import {
  INBOX_DISMISS_ROW_PREFIXES,
  inboxThreadRow,
} from "@legion/contracts/dispatch-api-constants";
import type {
  MarkItemV2,
  MarksPatchV2Input,
  MarkUpdatesV2,
  MeInboxCounts,
} from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";
import { dismissalsLeft, inboxMarksRequest, markItemsRequest } from "../../api/client";
import { withUnreadTaken } from "../../api/inbox-one-read";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesKey,
  userAgentStateQuery,
} from "../../api/queries";
import { inboxThreadsWritten } from "../../api/write-events";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxShow } from "../refs/routes";
import type { KeptNote } from "../writes/KeptWriteNotice";
import { doubtedNote, endedWithoutVerdict } from "../writes/keyed-write";
import { type KeptEnding, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { inboxWriteScope, inWriteScope } from "./write-scope";

export interface InboxDismissRow {
  readonly id: string;
  readonly mark: Extract<MarkItemV2, { kind: "message" | "thread" }>;
}

export function dismissThreadRow(thread: MyReplyRow): InboxDismissRow {
  const row = inboxThreadRow(thread);
  const id = row.thread_id;
  return {
    id: rowId({ kind: "thread", thread }),
    mark:
      row.kind === "agent"
        ? {
            dismissed: true,
            id,
            kind: "message",
            newest_reply: row.reply.id,
            unread_replies: row.unread_reply_ids,
          }
        : { dismissed: true, id, kind: "thread", version: row.version },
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

type NamedDismissal = Extract<InboxDismissInput, { readonly rows: readonly InboxDismissRow[] }>;

const itemsSent = new WeakMap<NamedDismissal, MarkItemV2[]>();

/** The same items at each call for one press, because `dismissalsLeft` knows them by identity. */
function itemsOf(input: NamedDismissal): MarkItemV2[] {
  const made = itemsSent.get(input);
  if (made !== undefined) return made;
  const items = input.rows.map(
    ({ mark }): MarkItemV2 =>
      input.restore === true ? { dismissed: false, id: mark.id, kind: mark.kind } : mark
  );
  itemsSent.set(input, items);
  return items;
}

function rowsLeft(input: NamedDismissal): readonly InboxDismissRow[] {
  const left = new Set(dismissalsLeft(itemsOf(input)).map(({ id }) => id));
  return input.rows.filter(({ mark }) => left.has(mark.id));
}

export function inboxDismissRequest(input: InboxDismissInput) {
  const restore = input.restore === true;
  if (!("rows" in input)) {
    return inboxMarksRequest(inboxWriteScope(input.filters), {
      dismissed_through: input.through,
      ...(restore ? { dismissed: false } : {}),
    });
  }
  return markItemsRequest(itemsOf(input));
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

function dismissDoubt(
  count: number | undefined,
  restore: boolean,
  refusal: Error
): string | undefined {
  const them = count === 1 ? "it" : "them";
  return doubtedNote(
    refusal,
    dismissalOf(count, restore),
    DISMISS_MADE,
    restore
      ? `Moving ${them} back again sends a new write.`
      : `Dismissing ${them} again sends a new write.`
  );
}

interface KeptDismissBody {
  readonly items?: readonly { readonly dismissed?: boolean | null; readonly id?: string }[] | null;
  readonly restore?: boolean;
  readonly set?: { readonly dismissed?: boolean | null } | null;
  readonly threads?: readonly string[];
}

export function dismissKeptText(body: KeptDismissBody | undefined, kept: KeptEnding): string {
  const items = body?.items as MarksPatchV2Input["items"];
  const count = items ? dismissalsLeft(items).length : body?.threads?.length;
  const restore = body?.restore === true || (body?.set ?? body?.items?.[0])?.dismissed === false;
  return keptNote(kept, dismissalOf(count, restore), DISMISS_MADE);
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

function unreadIn(dropped: readonly DroppedRow[]): number {
  return dropped.filter(({ row }) => row.unread).length;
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
  const readAgain = () => {
    void queryClient.invalidateQueries({ queryKey: myRepliesKey });
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  };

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

  const readAgain = () => {
    void queryClient.invalidateQueries({ queryKey: myRepliesKey });
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  };

  const write = useKeyedWrite<MarkUpdatesV2, InboxDismissInput, DismissRollback>({
    drawnFor: show === undefined ? undefined : dismissSubject(show === "done"),
    holds: () => ({ endsOn: inboxThreadsWritten, keys: [inboxKey, dismissedKey, countKey] }),
    inline: true,
    label: (input) => (input.restore === true ? "Threads moved to the Inbox" : "Threads dismissed"),
    made: DISMISS_MADE,
    onError: (error, input, rollback) => {
      const left = "rows" in input ? rowsLeft(input) : undefined;
      const count = left?.length ?? droppedRows(rollback).length;
      const restoring = input.restore === true;
      if ("rows" in input && count < input.rows.length) readAgain();
      setRefusal(
        dismissDoubt(left?.length, restoring, error) ??
          dismissRefusalText(count, restoring, error.message)
      );
      if (endedWithoutVerdict(error)) readAgain();
      if (rollback === undefined) return;
      const unwritten = (dropped: readonly DroppedRow[]) =>
        left === undefined
          ? dropped
          : dropped.filter(({ row }) => dismissesThread(row, { rows: left }));
      const inbox = unwritten(rollback.inbox);
      queryClient.setQueryData<MyRepliesResponse>(inboxKey, (current) =>
        current === undefined ? current : withRows(current, inbox)
      );
      queryClient.setQueryData<DismissedPages>(dismissedKey, (current) =>
        current === undefined
          ? current
          : {
              ...current,
              pages: current.pages.map((page, index) =>
                withRows(page, unwritten(rollback.dismissed[index] ?? []))
              ),
            }
      );
      if (rollback.count !== undefined) {
        const taken = unreadIn(rollback.inbox) - unreadIn(inbox);
        queryClient.setQueryData(countKey, withUnreadTaken(rollback.count, taken));
      }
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
      const unread = unreadIn(inbox);
      if (count !== undefined && unread > 0) {
        queryClient.setQueryData(countKey, withUnreadTaken(count, unread));
      }
      return { count: unread > 0 ? count : undefined, dismissed, inbox };
    },
    onSuccess: readAgain,
    onSettled: (_data, error, input, context) => {
      const refused = error !== null;
      if ("rows" in input) {
        const ids = input.rows.map(({ id }) => id);
        live(ids, false);
        const left = new Set(refused ? rowsLeft(input).map(({ id }) => id) : []);
        onSettled?.(
          ids.filter((id) => !left.has(id)),
          false
        );
        onSettled?.([...left], true);
        return;
      }
      onSettled?.(
        droppedRows(context).map(({ row }) => rowId({ kind: "thread", thread: row })),
        refused
      );
    },
    request: inboxDismissRequest,
    subject: (input) => dismissSubject(input.restore === true),
    target: () => "inbox:dismiss",
    wroteNothing: ({ updated }) => updated === 0,
  });
  const { kept } = write;

  return {
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: dismissKeptText(kept.body as Parameters<typeof dismissKeptText>[0], kept),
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
