/**
 * The Inbox's **Dismiss**, and the **Move to Inbox** that puts a thread back: what one press
 * sends, what it takes off the page before the server answers, and what the page says when the
 * server refuses it.
 *
 * Reading a thread, including **Mark all read**, and replying in it leave it where it is.
 * **Dismiss** takes it out explicitly; an own answer, review or decline of an ask takes the ask's
 * thread out as part of that write. **Mute** is the same press over named rows sent to `POST
 * /api/v1/me/inbox/mute` (`inboxMuteRequest`): the thread leaves as a dismissed one does, and a
 * later write by somebody else leaves it out and read rather than bringing it back. It is a route
 * of its own, not a member of the Dismiss body, because a server of a build without Mute ignores
 * a member it does not know and would dismiss the thread instead, where it answers 404 for a
 * route it does not serve: the client sends that again for about 7 s (`retryNoRoute`), and a press
 * no attempt of which reached a server that has it is refused with the message that a release is
 * in progress, never written as a plain dismissal. In the Dismissed view the same **Dismiss**
 * write with `restore` puts it back, and ends its mute.
 *
 * One press is one `POST /api/v1/me/inbox/dismiss` (`inboxDismissRequest`), naming either the row
 * ids it changes with what the page drew in each of them - which is every press made over a
 * list the reader has whole, a **Select all** of the unpaged Inbox read included - or, where the
 * list pages at the server and the ids are not all loaded, the narrowing it is under with
 * `dismiss_through`, that list read's own `as_of`, where the server draws the rows itself. Under a
 * Type filter that narrows the threads, that narrowing goes to `POST
 * /api/v1/me/inbox/dismiss-by-type` instead (`inboxDismissByTypeRequest`, `inboxWriteScope`). The
 * press is applied here first, because the reader pressed it: the rows leave the view
 * they were in and the unread count every badge shares drops by the unread ones among them. A
 * refused press puts each row back where it stood and the page says so (`dismissRefusalText`),
 * which an old server with no such route is one way of causing. A row somebody wrote in since
 * the page drew it is no refusal: the server leaves that one row where it is, and the read the
 * answer triggers draws it again, unread.
 */

import {
  INBOX_DISMISS_ROW_PREFIXES,
  inboxThreadRow,
} from "@legion/contracts/dispatch-api-constants";
import { useQueryClient } from "@tanstack/react-query";
import { useState } from "react";

import { inboxDismissByTypeRequest, inboxDismissRequest, inboxMuteRequest } from "../../api/client";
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
import { SendStoppedError, stoppedWriteNote } from "../writes/keyed-write";
import { type KeptSurfaceWrite, keptNote, useKeyedWrite } from "../writes/useKeyedWrite";
import type { InboxFilters } from "./grouping";
import { type InboxListRow, rowId } from "./list-row";
import { type InboxWriteScope, inboxWriteScope, inWriteScope } from "./write-scope";

/** One row a press names, and what the page drew in it. The server writes a row's mark only
 *  while the row still holds what the page drew, so a press buries no write this page never
 *  drew; why no comparison of times can stand in for that check is written once, on the
 *  increment in `20261105093501_user_threads_record_dismissed.up.sql`. */
export interface InboxDismissRow {
  /** The id `POST /api/v1/me/inbox/dismiss` names the row by. */
  readonly id: string;
  /** What the page drew in the row, as the body carries it (`seen_replies`). */
  readonly seen: InboxDismissSeen;
}

/** What a press names `thread` as, read off the row the page is drawing: a press carries what
 *  the reader was shown, never anything looked up again when the request is built. A Reply row
 *  carries its own version; an Agent row has none of its own, so it carries the newest session
 *  reply it showed and the ids it drew as unread. */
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

/** The row `POST /api/v1/me/inbox/dismiss` names `row` as, or undefined for a row it cannot name:
 *  an Ask row has no Dismiss at all, and naming `ask:<id>` is refused. A thread row's own `rowId`
 *  is already that id - a Reply row is `reply:<thread id>` and an Agent row
 *  `agent:<root message id>` - and this is the one place the list's two spellings are held to the
 *  contract's (`INBOX_DISMISS_ROW_PREFIXES`). */
export function dismissRow(row: InboxListRow): InboxDismissRow | undefined {
  if (row.kind !== "thread") return undefined;
  const named = dismissThreadRow(row.thread);
  const prefixes = Object.values(INBOX_DISMISS_ROW_PREFIXES);
  return prefixes.some((prefix) => named.id.startsWith(prefix)) ? named : undefined;
}

/** What one press changes: the rows it names, each with what the page drew in it - a
 *  row's own Dismiss or Mute, a picked selection, and a **Select all** of a list the reader has
 *  whole - or the whole group under the list's own narrowing, which only the paged Dismissed view
 *  needs: there the ids behind **Show more** are not loaded, so the request names the narrowing
 *  and the list's read mark instead, and the server draws the rows itself. `restore` puts the
 *  threads back in the Inbox rather than taking them out; `mute` takes named rows out for good,
 *  until a restore, so no press is both: a restore ends a mute rather than writing one. */
export type InboxDismissInput =
  | {
      readonly mute?: false;
      readonly restore?: boolean;
      readonly rows: readonly InboxDismissRow[];
    }
  | { readonly mute: true; readonly restore?: false; readonly rows: readonly InboxDismissRow[] }
  | { readonly filters: InboxFilters; readonly restore?: boolean; readonly through: string };

/** What a row's own press says beside its rows: `mute` makes its Dismiss a Mute. */
export interface DismissPress {
  readonly mute?: boolean;
}

/** Which way one press moves its threads, in the words the page says it in. */
export type DismissMove = "dismiss" | "mute" | "restore";

/** Which way a press, or the body it was kept as, moves its threads. A restore is a restore
 *  whatever else it carries, as its body is (`inboxDismissBody`). */
export function dismissMoveOf(input: {
  readonly mute?: boolean | undefined;
  readonly restore?: boolean | undefined;
}): DismissMove {
  if (input.restore === true) return "restore";
  return input.mute === true ? "mute" : "dismiss";
}

/** The body one press sends: the rows it names, by id, on the dismiss route or - a Mute's - the
 *  mute route, or the list's narrowing (`InboxWriteScope`) with the mark it was read at, on the
 *  route that narrowing names. */
export type InboxDismissBody =
  | (Pick<InboxDismissRequest, "restore" | "seen_replies" | "threads"> & {
      readonly type?: undefined;
    })
  | (InboxWriteScope & { readonly dismiss_through: string; readonly restore?: boolean });

/** The path a Mute press is sent to, which is what tells a kept Mute from a kept Dismissal: the
 *  two bodies are alike (`dismissKeptText`). */
const INBOX_MUTE_PATH = "/api/v1/me/inbox/mute";

/** The body one press sends. A dismissal or a Mute that names its rows carries one entry per row
 *  with them; the two forms that carry none are the ones the route refuses them on - a restore,
 *  which draws the rows back rather than burying anything, and the narrowing, where the server
 *  draws the rows itself. */
export function inboxDismissBody(input: InboxDismissInput): InboxDismissBody {
  if (!("rows" in input)) {
    const restore = input.restore === true ? { restore: true } : {};
    return { ...inboxWriteScope(input.filters), dismiss_through: input.through, ...restore };
  }
  const threads = input.rows.map(({ id }) => id);
  if (input.restore === true) return { restore: true, threads };
  return namedRowsBody(input.rows);
}

/** The body of a dismissal or a Mute that names its rows: each row's id, with what the page drew
 *  in it. */
function namedRowsBody(rows: readonly InboxDismissRow[]) {
  return {
    seen_replies: Object.fromEntries(rows.map(({ id, seen }) => [id, seen])),
    threads: rows.map(({ id }) => id),
  };
}

/**
 * Whether one press changes `thread`: the row ids it names, or - under the narrowing - the
 * server's own rule, which is every thread the list answers under it whose newest reply, or whose
 * dismissal, is at or before the mark (`inWriteScope`).
 */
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

/** `count` threads, in the words the page says a press over them in. */
function threadsOf(count: number): string {
  return `${count} ${count === 1 ? "thread" : "threads"}`;
}

/** What the page says about a press the server refused: the rows are back, so it says what did
 *  not happen and the reason the server gave, as a refused bulk snooze does (`snoozeRefusalText`
 *  in `useInboxSelection.ts`). */
export function dismissRefusalText(count: number, move: DismissMove, reason: string): string {
  const what =
    move === "restore"
      ? `move ${threadsOf(count)} back to the Inbox`
      : `${move} ${threadsOf(count)}`;
  return `Could not ${what}: ${reason}.`;
}

/** What a press does once it lands, in the reader's words (`WriteSpec.made`). */
const DISMISS_MADE = "made";

/**
 * What one press is called where the page says it ended without Dispatch's verdict
 * (`stoppedWriteNote`): the dismissal or the muting of the `count` threads it names, or their move
 * back to the Inbox. A press that names no thread (`count` undefined) is the paged Dismissed
 * view's **Select all** (`dismissPick`), which moves every thread its narrowing holds back to the
 * Inbox and so has no count the page could say: the move of every selected thread back.
 */
function dismissalOf(count: number | undefined, move: DismissMove): string {
  if (count === undefined) return "the move of every selected thread back to the Inbox";
  const threads = threadsOf(count);
  if (move === "restore") return `the move of ${threads} back to the Inbox`;
  return move === "mute" ? `the muting of ${threads}` : `the dismissal of ${threads}`;
}

/** What a press of each way is called while it is under way: on its control while its write is
 *  out (`DismissControl`), and in the note on a stopped one, as what the reader does again. */
export const DISMISS_DOING: Record<DismissMove, string> = {
  dismiss: "Dismissing",
  mute: "Muting",
  restore: "Moving",
};

/** What the page says about a press the reader stopped (`SendStoppedError`): the rows are back,
 *  as after a refusal, but Dispatch may have made it, and the next press is one of its own, under
 *  a key of its own. The error's own words are a composer's, of a message and its Retry. `count`
 *  is how many threads the press names, undefined for one under the narrowing (`dismissalOf`). */
export function dismissStoppedText(
  count: number | undefined,
  move: DismissMove,
  stopped: SendStoppedError
): string {
  const them = count === 1 ? "it" : "them";
  const back = move === "restore" ? " back" : "";
  return stoppedWriteNote(dismissalOf(count, move), DISMISS_MADE, {
    anew: `${DISMISS_DOING[move]} ${them}${back} again sends a new write.`,
    stopped,
  });
}

/** What the page says about a press a reload ended without Dispatch's verdict, read back from
 *  the request it was kept as - its `path`, which says whether it is a Mute, and its body
 *  (`undefined` where it names none) - as `keptNote` says it: that it was not sent, or that
 *  Dispatch has not confirmed it and it may have been made, and what its Retry does, by its
 *  `method` and `refusal`; or, where Dispatch refused the list's own Retry of it (`refused`),
 *  Dispatch's words of why. */
export function dismissKeptText(
  body: Partial<InboxDismissRequest> | undefined,
  kept: Pick<KeptSurfaceWrite, "method" | "path" | "refusal" | "refused">
): string {
  const move = kept.path === INBOX_MUTE_PATH ? "mute" : dismissMoveOf(body ?? {});
  return keptNote(kept, dismissalOf(body?.threads?.length, move), DISMISS_MADE);
}

/** The subject a press of the view `show` is of (`WriteSpec.subject`): a dismissal the Inbox's,
 *  a move back the Dismissed view's, which the list drawn for that view takes a kept one up by. */
function dismissSubject(show: InboxShow): string {
  return `dismiss:${show}`;
}

/** One row a press took out of a cached read, and where it stood in it, so a refusal puts it back
 *  where the reader saw it rather than at the end of the list. */
interface DroppedRow {
  readonly at: number;
  readonly row: MyReplyRow;
}

/** `answer` without the rows the press takes, and what it took. */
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

/** `answer` with the rows a refused press took put back where each stood, less any the answer
 *  already holds: a read landing between the press and the refusal brings the rows back on its
 *  own, and splicing them in again would draw each of them twice. */
function withRows(answer: MyRepliesResponse, dropped: readonly DroppedRow[]): MyRepliesResponse {
  if (dropped.length === 0) return answer;
  const rows = [...(answer.rows ?? [])];
  const here = new Set(rows.map((row) => rowId({ kind: "thread", thread: row })));
  let back = 0;
  // Oldest index first, so each row lands at the place it held before any of them left.
  for (const { at, row } of [...dropped].sort((left, right) => left.at - right.at)) {
    const id = rowId({ kind: "thread", thread: row });
    if (here.has(id)) continue;
    here.add(id);
    rows.splice(Math.min(at, rows.length), 0, row);
    back += 1;
  }
  return back === 0 ? answer : { ...answer, rows, total: answer.total + back };
}

/** What a press rolls back to: the unread count as it stood, and the rows it took out of the view
 *  it was made in, with the place each held. Only one of the two views loses rows: a dismiss is
 *  made in the Inbox, a restore in the Dismissed view. A Mute made in the Dismissed view takes no
 *  row out of it: it draws its rows Muted where they stand (`muted`). */
interface DismissRollback {
  readonly count: number | undefined;
  /** What left the Inbox's own read. */
  readonly inbox: readonly DroppedRow[];
  /** What left each page of the Dismissed read, by page. */
  readonly dismissed: readonly (readonly DroppedRow[])[];
  /** The ids of the Dismissed read's rows a Mute drew Muted, each of them not muted before. */
  readonly muted: ReadonlySet<string>;
}

/** `answer` with each row `ids` names drawn `muted`, and the ids of the rows that changed. */
function withMuted(
  answer: MyRepliesResponse,
  ids: ReadonlySet<string>,
  muted: boolean
): { answer: MyRepliesResponse; changed: readonly string[] } {
  const changed: string[] = [];
  const rows = (answer.rows ?? []).map((row) => {
    const id = rowId({ kind: "thread", thread: row });
    if (!ids.has(id) || row.muted === muted) return row;
    changed.push(id);
    return { ...row, muted };
  });
  return changed.length === 0 ? { answer, changed } : { answer: { ...answer, rows }, changed };
}

/** Every row a press took out of the views it was applied to, both sides at once: a dismiss
 *  takes them out of the Inbox's own read and a restore out of the Dismissed read's pages, so a
 *  press that names no row knows what it moved only from these. One rule for the count a refusal
 *  names and for the ids `onSettled` hands back, so the two can never disagree. */
function droppedRows(rollback: DismissRollback | undefined): readonly DroppedRow[] {
  return [...(rollback?.inbox ?? []), ...(rollback?.dismissed ?? []).flat()];
}

/** The pages of the Dismissed read, as the infinite query holds them. */
interface DismissedPages {
  readonly pageParams: readonly unknown[];
  readonly pages: readonly MyRepliesResponse[];
}

/** What the page says a press of each way is, once Dispatch has it (`WriteSpec.label`). */
const MOVE_LABELS: Record<DismissMove, string> = {
  dismiss: "Threads dismissed",
  mute: "Threads muted",
  restore: "Threads moved to the Inbox",
};

export interface InboxDismiss {
  /** The row ids whose own press is still out, each with which way it moves the row, so each
   *  control says what it is doing. Empty for a press made under the narrowing, which names no
   *  row. */
  readonly pending: ReadonlyMap<string, DismissMove>;
  /** What the reader is told about the last refused press, until the next one starts. */
  readonly refusal: string | undefined;
  /** A press of this list's view a reload ended without Dispatch's verdict, which the list shows
   *  while it is drawn, as Pending changes does too (`KeyedWriteResult.kept`): what it says - not
   *  sent, not confirmed, or Dispatch's refusal of the list's own Retry of it - and its Retry and
   *  Discard; `undefined` while none is kept. */
  readonly kept: KeptNote | undefined;
  /** Dismisses, or restores, the rows one press names, which are `pending` from the press until
   *  Dispatch has decided it. No press is dropped: one made while another of the list's presses,
   *  or a kept one a Retry or a reload made again, is out waits behind it in the one line every
   *  dismissal goes out in (`target`), and goes out once that one ends. */
  readonly submit: (input: InboxDismissInput) => void;
}

/**
 * The Inbox's one dismiss write, for one list: its own optimistic apply, its own rollback and its
 * own refusal. The Inbox owns it rather than each control, because the write takes the row - and
 * with it every control drawn on it - off the page, so a refusal owned by the row would be
 * unmounted before it arrived. The drawer mounts its own Inbox, so it gets its own.
 *
 * `onSettled` is told the rows one press named once Dispatch has decided it, whether it refused
 * them, and the press itself, as `submit` was handed it: a row the rollback put back is an
 * ordinary row again at once, and a row Dispatch took is still leaving until the page no longer
 * draws it.
 *
 * Each press is the view's it was made in (`dismiss:inbox` for a dismissal, `dismiss:dismissed`
 * for a move back, and either for a Mute, which a reader presses in both): a list drawn for that
 * view (`show`) takes up a press of it a reload ended without Dispatch's verdict, says it was not
 * sent, or that Dispatch has not confirmed it, and offers Retry and Discard (`kept`). A list
 * drawn for no view takes none.
 */
export function useInboxDismiss({
  onSettled,
  show,
}: {
  readonly onSettled?: (ids: readonly string[], refused: boolean, input: InboxDismissInput) => void;
  /** The view the list this write is drawn for shows (`InboxShow`). */
  readonly show?: InboxShow;
} = {}): InboxDismiss {
  const queryClient = useQueryClient();
  const [pending, setPending] = useState<ReadonlyMap<string, DismissMove>>(() => new Map());
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const inboxKey = inboxThreadsQuery().queryKey;
  const dismissedKey = dismissedThreadsQuery().queryKey;
  const countKey = myRepliesCountQuery().queryKey;

  const live = (rows: readonly string[], move: DismissMove | undefined) => {
    setPending((current) => {
      const next = new Map(current);
      for (const id of rows) {
        if (move === undefined) next.delete(id);
        else next.set(id, move);
      }
      return next;
    });
  };

  const write = useKeyedWrite<InboxDismissResponse, InboxDismissInput, DismissRollback>({
    drawnFor: show === undefined ? undefined : dismissSubject(show),
    // A read of either view or the count asked while the press is out waits until Dispatch has
    // taken it (its answer or its thread-state event): Dispatch can answer it before, with the
    // rows it took out still in.
    holds: () => ({ endsOn: inboxThreadsWritten, keys: [inboxKey, dismissedKey, countKey] }),
    inline: true,
    label: (input) => MOVE_LABELS[dismissMoveOf(input)],
    made: DISMISS_MADE,
    onError: (error, input, rollback) => {
      // What the press did not do, which is what the reader is told. A press under the
      // narrowing names no row, and a restore's rows come out of the Dismissed read rather than
      // the Inbox's, so the count a refusal names is every row the optimistic apply took out,
      // either side. One the reader stopped may have been made, and by the server's own count,
      // which the page cannot know: it names every selected thread instead (`dismissalOf`).
      const named = "rows" in input ? input.rows.length : undefined;
      const move = dismissMoveOf(input);
      setRefusal(
        error instanceof SendStoppedError
          ? dismissStoppedText(named, move, error)
          : dismissRefusalText(named ?? droppedRows(rollback).length, move, error.message)
      );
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
      if (rollback.muted.size > 0) {
        queryClient.setQueryData<DismissedPages>(dismissedKey, (current) =>
          current === undefined
            ? current
            : {
                ...current,
                pages: current.pages.map((page) => withMuted(page, rollback.muted, false).answer),
              }
        );
      }
    },
    onMutate: async (input) => {
      setRefusal(undefined);
      // A read already out can land after this press's own apply and put every row it took back
      // on the page, where the refusal below would then draw each of them twice. Cancel the
      // reads this press writes first, as every optimistic write here does.
      await Promise.all(
        [inboxKey, dismissedKey, countKey].map((queryKey) =>
          queryClient.cancelQueries({ queryKey })
        )
      );
      const body = inboxDismissBody(input);
      const restoring = input.restore === true;
      // A dismiss takes its rows out of the Inbox's own read; a restore takes them out of the
      // Dismissed read's pages. The other view is read again when the answer lands, so a press
      // never has to guess what the row looks like on the far side of it.
      let inbox: readonly DroppedRow[] = [];
      let dismissed: readonly (readonly DroppedRow[])[] = [];
      const muted = new Set<string>();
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
      } else {
        const answer = queryClient.getQueryData<MyRepliesResponse>(inboxKey);
        if (answer !== undefined) {
          const applied = withoutRows(answer, body);
          inbox = applied.dropped;
          queryClient.setQueryData(inboxKey, applied.answer);
        }
        // A Mute of a row the Dismissed view draws keeps it there and draws it Muted at once: the
        // server keeps its dismissal and adds the mute.
        const pages = queryClient.getQueryData<DismissedPages>(dismissedKey);
        if (dismissMoveOf(input) === "mute" && pages !== undefined && "threads" in body) {
          const ids = new Set(body.threads ?? []);
          const applied = pages.pages.map((page) => withMuted(page, ids, true));
          for (const { changed } of applied) for (const id of changed) muted.add(id);
          if (muted.size > 0) {
            queryClient.setQueryData<DismissedPages>(dismissedKey, {
              ...pages,
              pages: applied.map(({ answer }) => answer),
            });
          }
        }
      }
      // The count every badge shares drops by the unread rows this press takes out, clamped at
      // zero. A restored thread was marked read by the dismiss that took it out, so putting it
      // back counts for nothing.
      const count = queryClient.getQueryData<number>(countKey);
      const unread = inbox.filter(({ row }) => row.unread).length;
      if (count !== undefined && unread > 0) {
        queryClient.setQueryData(countKey, Math.max(0, count - unread));
      }
      return { count: unread > 0 ? count : undefined, dismissed, inbox, muted };
    },
    onSuccess: () => {
      // What the server changed is read again from the server: both views, the counts, and the
      // per-session agent state the Agents page's **New replies** badge counts, since a dismiss
      // marks its threads read as well.
      void queryClient.invalidateQueries({ queryKey: myRepliesKey });
      void queryClient.invalidateQueries({ queryKey: userAgentStateQuery().queryKey });
    },
    onSettled: (_data, error, input, context) => {
      const refused = error !== null;
      if ("rows" in input) {
        const ids = input.rows.map(({ id }) => id);
        live(ids, undefined);
        onSettled?.(ids, refused, input);
        return;
      }
      // A press under the narrowing names no row, so the rows it settles are the ones its own
      // optimistic apply took out of the view.
      onSettled?.(
        droppedRows(context).map(({ row }) => rowId({ kind: "thread", thread: row })),
        refused,
        input
      );
    },
    request: (input) => {
      if ("rows" in input && dismissMoveOf(input) === "mute") {
        return inboxMuteRequest(namedRowsBody(input.rows));
      }
      const body = inboxDismissBody(input);
      return body.type === undefined ? inboxDismissRequest(body) : inboxDismissByTypeRequest(body);
    },
    // A Mute is the view's it was pressed in: the Dismissed view's draws its rows Muted there.
    subject: (input) =>
      dismissSubject(
        input.restore === true || (dismissMoveOf(input) === "mute" && show === "dismissed")
          ? "dismissed"
          : "inbox"
      ),
    target: () => "inbox:dismiss",
  });
  const { kept } = write;

  return {
    // A kept press is read back as the request it was kept as, which says how many threads it
    // names and which way it moves them.
    kept:
      kept === undefined
        ? undefined
        : {
            alert: kept.alert,
            discard: kept.discard,
            note: dismissKeptText(kept.body as Partial<InboxDismissRequest> | undefined, kept),
            retry: kept.retry,
          },
    pending,
    refusal,
    submit: (input) => {
      if ("rows" in input) {
        if (input.rows.length === 0) return;
        live(
          input.rows.map(({ id }) => id),
          dismissMoveOf(input)
        );
      }
      write.mutate(input);
    },
  };
}
