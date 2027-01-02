import type {
  InboxDismissRequest,
  InboxDismissResponse,
  MyRepliesResponse,
  MyReplyRow,
} from "@legion/contracts";
import {
  INBOX_DISMISS_ROW_PREFIXES,
  inboxThreadRow,
} from "@legion/contracts/dispatch-api-constants";
import type { MarkV2, MeInboxCounts } from "@legion/contracts/dispatch-api-v2";
import { useQueryClient } from "@tanstack/react-query";
import { useRef, useState } from "react";
import {
  conversationMuteRequest,
  inboxDismissByTypeRequest,
  inboxDismissRequest,
  isMute,
  type MuteMark,
  threadMuteRequest,
} from "../../api/client";
import { withUnreadTaken } from "../../api/inbox-one-read";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myInboxCountQuery,
  myRepliesKey,
  userAgentStateQuery,
} from "../../api/queries";
import { inboxThreadsWritten } from "../../api/write-events";
import type { InboxDismissRow } from "../../components/list-pane/list-types";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxShow } from "../refs/routes";
import type { KeptNote } from "../writes/KeptWriteNotice";
import {
  doubtedNote,
  endedWithoutVerdict,
  isExpiredMute,
  SendStoppedError,
} from "../writes/keyed-write";
import { type KeptEnding, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import { EXPIRED_MUTE_NOTE } from "../writes/write-words";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { type InboxWriteScope, inboxWriteScope, inWriteScope } from "./write-scope";

export type { InboxDismissRow };

export function dismissThreadRow(thread: MyReplyRow): InboxDismissRow {
  const row = inboxThreadRow(thread);
  return {
    id: rowId({ kind: "thread", thread }),
    seen:
      row.kind === "agent"
        ? { newest_reply: row.reply.id, unread_replies: row.unread_reply_ids }
        : { version: row.version },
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

export function offersMute(thread: MyReplyRow): boolean {
  const { id } = dismissThreadRow(thread);
  return (
    thread.muted === false &&
    (id.startsWith(INBOX_DISMISS_ROW_PREFIXES.reply) ||
      id.startsWith(INBOX_DISMISS_ROW_PREFIXES.agent))
  );
}

export function muteMarkOf(thread: MyReplyRow): MuteMark {
  return { id: thread.thread_id, kind: thread.kind === "agent" ? "message" : "thread" };
}

function muteRequestOf(rows: readonly InboxDismissRow[]) {
  const [row] = rows;
  if (rows.length !== 1 || row === undefined) return undefined;
  const { agent, reply } = INBOX_DISMISS_ROW_PREFIXES;
  if ("version" in row.seen && row.id.startsWith(reply)) {
    return threadMuteRequest(row.id.slice(reply.length), row.seen.version);
  }
  if ("newest_reply" in row.seen && row.id.startsWith(agent)) {
    return conversationMuteRequest(row.id.slice(agent.length), row.seen);
  }
  return undefined;
}

export type InboxDismissInput =
  | { readonly restore?: boolean; readonly rows: readonly InboxDismissRow[] }
  | {
      readonly mute: true;
      readonly restore?: never;
      readonly rows: readonly InboxDismissRow[];
      readonly fromDismissed: boolean;
    }
  | { readonly filters: InboxFilters; readonly restore?: boolean; readonly through: string };

export type InboxDismissBody =
  | (Pick<InboxDismissRequest, "restore" | "seen_replies" | "threads"> & {
      readonly type?: undefined;
    })
  | (InboxWriteScope & { readonly dismiss_through: string; readonly restore?: boolean });

export function inboxDismissBody(input: InboxDismissInput): InboxDismissBody {
  if (!("rows" in input)) {
    const restore = input.restore === true ? { restore: true } : {};
    return { ...inboxWriteScope(input.filters), dismiss_through: input.through, ...restore };
  }
  if (input.restore === true) return { restore: true, threads: input.rows.map(({ id }) => id) };
  return namedDismissBody(input.rows);
}

function namedDismissBody(rows: readonly InboxDismissRow[]) {
  return {
    seen_replies: Object.fromEntries(rows.map(({ id, seen }) => [id, seen])),
    threads: rows.map(({ id }) => id),
  };
}

export function dismissesThread(thread: MyReplyRow, body: InboxDismissBody): boolean {
  if (!("dismiss_through" in body)) {
    return (body.threads ?? []).includes(rowId({ kind: "thread", thread }));
  }
  const at =
    body.restore === true
      ? (thread.dismissed_at ?? thread.reply.created_at)
      : thread.reply.created_at;
  if (compareTimestamps(at, body.dismiss_through) > 0) return false;
  return inWriteScope(thread, body);
}

function threadsOf(count: number): string {
  return `${count} ${count === 1 ? "thread" : "threads"}`;
}

function muting(input: InboxDismissInput): input is Extract<InboxDismissInput, { mute: true }> {
  return "mute" in input && input.mute;
}

const MUTE_WHAT = "the mute of 1 thread";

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

export function dismissKeptText(
  body: Partial<InboxDismissRequest> | undefined,
  kept: KeptEnding
): string {
  return keptNote(kept, dismissalOf(body?.threads?.length, body?.restore === true), DISMISS_MADE);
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
  body: InboxDismissBody
): { answer: MyRepliesResponse; dropped: readonly DroppedRow[] } {
  const dropped: DroppedRow[] = [];
  const rows = (answer.rows ?? []).filter((row, at) => {
    if (!dismissesThread(row, body)) return true;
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

export interface PendingDismiss {
  readonly action: "dismiss" | "restore" | "mute";
  readonly takesRow: boolean;
}

export interface InboxDismiss {
  readonly canSubmitRows: (rows: readonly InboxDismissRow[]) => boolean;
  readonly pending: ReadonlyMap<string, PendingDismiss>;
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
  const [pending, setPending] = useState<ReadonlyMap<string, PendingDismiss>>(() => new Map());
  const pendingNow = useRef(pending);
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const inboxKey = inboxThreadsQuery().queryKey;
  const dismissedKey = dismissedThreadsQuery().queryKey;
  const countKey = myInboxCountQuery().queryKey;
  const readAgain = () => {
    void queryClient.invalidateQueries({ queryKey: myRepliesKey });
    void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
  };

  const canSubmitRows = (rows: readonly InboxDismissRow[]): boolean =>
    rows.length > 0 && rows.every(({ id }) => !pendingNow.current.has(id));

  const live = (rows: readonly string[], press?: PendingDismiss) => {
    const next = new Map(pendingNow.current);
    for (const id of rows) {
      if (press === undefined) next.delete(id);
      else next.set(id, press);
    }
    pendingNow.current = next;
    setPending(next);
  };

  const write = useKeyedWrite<InboxDismissResponse | MarkV2, InboxDismissInput, DismissRollback>({
    drawnFor: show === undefined ? undefined : dismissSubject(show === "done"),
    holds: () => ({ endsOn: inboxThreadsWritten, keys: [inboxKey, dismissedKey, countKey] }),
    inline: (input, error) => !muting(input) || !(error instanceof SendStoppedError),
    label: (input) =>
      muting(input)
        ? "Threads muted"
        : input.restore === true
          ? "Threads moved to the Inbox"
          : "Threads dismissed",
    made: DISMISS_MADE,
    onError: (error, input, rollback) => {
      const named = "rows" in input ? input.rows.length : undefined;
      if (!muting(input)) {
        setRefusal(
          dismissDoubt(named, input.restore === true, error) ??
            dismissRefusalText(
              named ?? droppedRows(rollback).length,
              input.restore === true,
              error.message
            )
        );
      } else if (!(error instanceof SendStoppedError)) {
        setRefusal(
          `Could not mute ${threadsOf(input.rows.length)}: ${error.message.replace(/\.$/u, "")}.`
        );
      }
      if (endedWithoutVerdict(error)) readAgain();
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
      const body = inboxDismissBody(input);
      const restoring = input.restore === true;
      let inbox: readonly DroppedRow[] = [];
      let dismissed: readonly (readonly DroppedRow[])[] = [];
      if (restoring) {
        const pages = queryClient.getQueryData<DismissedPages>(dismissedKey);
        if (pages !== undefined) {
          const applied = pages.pages.map((page) => withoutRows(page, body));
          dismissed = applied.map(({ dropped }) => dropped);
          queryClient.setQueryData<DismissedPages>(dismissedKey, {
            ...pages,
            pages: applied.map(({ answer }) => answer),
          });
        }
      } else if (!muting(input) || !input.fromDismissed) {
        const answer = queryClient.getQueryData<MyRepliesResponse>(inboxKey);
        if (answer !== undefined) {
          const applied = withoutRows(answer, body);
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
    onSuccess: readAgain,
    onSettled: (_data, error, input, context) => {
      const refused = error !== null;
      if ("rows" in input) {
        const ids = input.rows.map(({ id }) => id);
        live(ids);
        if (!muting(input) || !input.fromDismissed) onSettled?.(ids, refused);
        return;
      }
      onSettled?.(
        droppedRows(context).map(({ row }) => rowId({ kind: "thread", thread: row })),
        refused
      );
    },
    request: (input) => {
      if (muting(input)) {
        const request = muteRequestOf(input.rows);
        if (request === undefined) throw new Error("A mute names one thread.");
        return request;
      }
      const body = inboxDismissBody(input);
      return body.type === undefined ? inboxDismissRequest(body) : inboxDismissByTypeRequest(body);
    },
    subject: (input) =>
      dismissSubject(input.restore === true || (muting(input) && input.fromDismissed)),
    target: () => "inbox:dismiss",
  });
  const { kept } = write;
  const expiredMute = kept !== undefined && isExpiredMute(kept, kept.refusal);
  const keptBody = kept?.body as Partial<InboxDismissRequest> | undefined;

  return {
    canSubmitRows,
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: expiredMute
              ? EXPIRED_MUTE_NOTE
              : isMute(kept)
                ? keptNote(kept, MUTE_WHAT, DISMISS_MADE)
                : dismissKeptText(keptBody, kept),
            retry: expiredMute ? undefined : kept.retry,
          },
    pending,
    refusal,
    submit: (input) => {
      if ("rows" in input) {
        if (!canSubmitRows(input.rows)) return;
        if (muting(input) && muteRequestOf(input.rows) === undefined) return;
        const press: PendingDismiss = muting(input)
          ? { action: "mute", takesRow: !input.fromDismissed }
          : { action: input.restore === true ? "restore" : "dismiss", takesRow: true };
        live(
          input.rows.map(({ id }) => id),
          press
        );
      }
      write.mutate(input);
    },
  };
}
