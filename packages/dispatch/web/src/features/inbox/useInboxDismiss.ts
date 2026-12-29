import {
  INBOX_DISMISS_ROW_PREFIXES,
  inboxThreadRow,
} from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { useLayoutEffect, useMemo, useRef, useState } from "react";

import {
  INBOX_MUTE_PATH,
  inboxDismissByTypeRequest,
  inboxDismissRequest,
  inboxMuteRequest,
} from "../../api/client";
import {
  dismissedThreadsQuery,
  inboxThreadsQuery,
  myRepliesCountQuery,
  myRepliesKey,
  userAgentStateQuery,
} from "../../api/queries";
import type {
  InboxDismissRequest,
  InboxDismissResponse,
  InboxDismissSeen,
  MyRepliesResponse,
  MyReplyRow,
} from "../../api/types";
import { inboxThreadsWritten } from "../../api/write-events";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxShow } from "../refs/routes";
import type { KeptNote } from "../writes/KeptWriteNotice";
import {
  EXPIRED_INBOX_MUTE_NOTE,
  isExpiredInboxMute,
  SendStoppedError,
  stoppedWriteNote,
} from "../writes/keyed-write";
import { type KeptSurfaceWrite, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { type InboxWriteScope, inboxWriteScope, inWriteScope } from "./write-scope";

export interface InboxDismissRow {
  readonly id: string;
  readonly seen: InboxDismissSeen;
  readonly muted?: boolean;
}

/** A mute Dispatch refused, named for the card heads of the threads it covers: each draws the
 *  note in its own head (`DismissControl`), and the Inbox says it under the bar where no head
 *  took it. */
export interface MuteRefusal {
  readonly ids: readonly string[];
  readonly note: string;
  readonly retry: () => void;
}

interface RefusedMute {
  readonly ids: readonly string[];
  readonly input: Extract<InboxDismissInput, { mute: true }>;
  readonly note: string;
}

export function dismissThreadRow(thread: MyReplyRow): InboxDismissRow {
  const row = inboxThreadRow(thread);
  return {
    id: rowId({ kind: "thread", thread }),
    ...(row.muted === true ? { muted: true } : {}),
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

function muteWhat(count: number | undefined): string {
  return `the mute of ${threadsOf(count ?? 1)}`;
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

export function dismissKeptText(
  body: Partial<InboxDismissRequest> | undefined,
  kept: Pick<KeptSurfaceWrite, "method" | "refusal" | "refused">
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
  readonly count: number | undefined;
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
  readonly muteRefusal: MuteRefusal | undefined;
  readonly pending: ReadonlyMap<string, PendingDismiss>;
  readonly refusal: string | undefined;
  readonly kept: KeptNote<(() => void) | undefined> | undefined;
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
  const [muteRefused, setMuteRefused] = useState<RefusedMute | undefined>(undefined);
  const submitNow = useRef<(input: InboxDismissInput) => void>(() => {});
  const inboxKey = inboxThreadsQuery().queryKey;
  const dismissedKey = dismissedThreadsQuery().queryKey;
  const countKey = myRepliesCountQuery().queryKey;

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

  const write = useKeyedWrite<InboxDismissResponse, InboxDismissInput, DismissRollback>({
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
      if (muting(input)) {
        if (!(error instanceof SendStoppedError)) {
          setMuteRefused({
            ids: input.rows.map(({ id }) => id),
            input,
            note: `Could not mute ${threadsOf(input.rows.length)}: ${error.message}.`,
          });
        }
      } else {
        setRefusal(
          error instanceof SendStoppedError
            ? dismissStoppedText(named, input.restore === true, error)
            : dismissRefusalText(
                named ?? droppedRows(rollback).length,
                input.restore === true,
                error.message
              )
        );
      }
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
      setMuteRefused(undefined);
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
      const count = queryClient.getQueryData<number>(countKey);
      const unread = inbox.filter(({ row }) => row.unread).length;
      if (count !== undefined && unread > 0) {
        queryClient.setQueryData(countKey, Math.max(0, count - unread));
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
      if (muting(input)) return inboxMuteRequest(namedDismissBody(input.rows));
      const body = inboxDismissBody(input);
      return body.type === undefined ? inboxDismissRequest(body) : inboxDismissByTypeRequest(body);
    },
    subject: (input) =>
      dismissSubject(input.restore === true || (muting(input) && input.fromDismissed)),
    target: () => "inbox:dismiss",
  });
  const { kept } = write;
  const expiredMute = kept !== undefined && isExpiredInboxMute(kept.path, kept.refusal);
  const muteRefusal = useMemo<MuteRefusal | undefined>(
    () =>
      muteRefused === undefined
        ? undefined
        : {
            ids: muteRefused.ids,
            note: muteRefused.note,
            retry: () => submitNow.current(muteRefused.input),
          },
    [muteRefused]
  );
  const submit = (input: InboxDismissInput) => {
    if ("rows" in input) {
      if (!canSubmitRows(input.rows)) return;
      const press: PendingDismiss = muting(input)
        ? { action: "mute", takesRow: !input.fromDismissed }
        : { action: input.restore === true ? "restore" : "dismiss", takesRow: true };
      live(
        input.rows.map(({ id }) => id),
        press
      );
    }
    write.mutate(input);
  };
  useLayoutEffect(() => {
    submitNow.current = submit;
  });

  return {
    canSubmitRows,
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: expiredMute
              ? EXPIRED_INBOX_MUTE_NOTE
              : kept.path === INBOX_MUTE_PATH
                ? keptNote(
                    kept,
                    muteWhat(
                      (kept.body as Partial<InboxDismissRequest> | undefined)?.threads?.length
                    ),
                    DISMISS_MADE
                  )
                : dismissKeptText(kept.body as Partial<InboxDismissRequest> | undefined, kept),
            retry: expiredMute ? undefined : kept.retry,
          },
    muteRefusal,
    pending,
    refusal,
    submit,
  };
}
