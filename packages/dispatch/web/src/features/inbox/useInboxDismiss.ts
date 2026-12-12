/**
 * The Inbox's **Dismiss**, and the **Move to Inbox** that puts a thread back: what one press
 * sends, what it takes off the page before the server answers, and what the page says when the
 * server refuses it.
 *
 * Reading a thread, including **Mark all read**, and replying in it leave it where it is.
 * **Dismiss** takes it out explicitly; an own answer, review or decline of an ask takes the ask's
 * thread out as part of that write. In the Dismissed view the same **Dismiss** write with
 * `restore` puts it back.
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

import { inboxDismissByTypeRequest, inboxDismissRequest } from "../../api/client";
import {
  meInboxCountQuery,
  meInboxDismissedQuery,
  meInboxKey,
  meInboxQuery,
  userAgentStateQuery,
} from "../../api/queries";
import type {
  InboxDismissRequest,
  InboxDismissResponse,
  InboxDismissSeen,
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
import {
  cancelMeInbox,
  dropMeInboxThreads,
  type MeInboxDrop,
  undropMeInboxThreads,
} from "./one-read-cache";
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
 *  row's own Dismiss, a picked selection, and a **Select all** of a list the reader has whole -
 *  or the whole group under the list's own narrowing, which only the paged Dismissed view needs:
 *  there the ids behind **Show more** are not loaded, so the request names the narrowing and the
 *  list's read mark instead, and the server draws the rows itself. `restore` puts the
 *  threads back in the Inbox rather than taking them out. */
export type InboxDismissInput =
  | { readonly restore?: boolean; readonly rows: readonly InboxDismissRow[] }
  | { readonly filters: InboxFilters; readonly restore?: boolean; readonly through: string };

/** The body one press sends: the rows it names, by id, on the dismiss route, or the list's
 *  narrowing (`InboxWriteScope`) with the mark it was read at, on the route that narrowing names. */
export type InboxDismissBody =
  | (Pick<InboxDismissRequest, "restore" | "seen_replies" | "threads"> & {
      readonly type?: undefined;
    })
  | (InboxWriteScope & { readonly dismiss_through: string; readonly restore?: boolean });

/** The body one press sends. A dismissal that names its rows carries one entry per row with
 *  them; the two forms that carry none are the ones the route refuses it on - a restore, which
 *  draws the rows back rather than burying anything, and the narrowing, where the server draws
 *  the rows itself. */
export function inboxDismissBody(input: InboxDismissInput): InboxDismissBody {
  if (!("rows" in input)) {
    const restore = input.restore === true ? { restore: true } : {};
    return { ...inboxWriteScope(input.filters), dismiss_through: input.through, ...restore };
  }
  const threads = input.rows.map(({ id }) => id);
  if (input.restore === true) return { restore: true, threads };
  return {
    seen_replies: Object.fromEntries(input.rows.map(({ id, seen }) => [id, seen])),
    threads,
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
export function dismissRefusalText(count: number, restore: boolean, reason: string): string {
  const what = restore
    ? `move ${threadsOf(count)} back to the Inbox`
    : `dismiss ${threadsOf(count)}`;
  return `Could not ${what}: ${reason}.`;
}

/** What a press does once it lands, in the reader's words (`WriteSpec.made`). */
const DISMISS_MADE = "made";

/**
 * What one press is called where the page says it ended without Dispatch's verdict
 * (`stoppedWriteNote`): the dismissal of the `count` threads it names, or their move back to the
 * Inbox (`restore`). A press that names no thread (`count` undefined) is the paged Dismissed
 * view's **Select all** (`dismissPick`), which moves every thread its narrowing holds back to the
 * Inbox and so has no count the page could say: the move of every selected thread back.
 */
function dismissalOf(count: number | undefined, restore: boolean): string {
  if (count === undefined) return "the move of every selected thread back to the Inbox";
  return restore
    ? `the move of ${threadsOf(count)} back to the Inbox`
    : `the dismissal of ${threadsOf(count)}`;
}

/** What the page says about a press the reader stopped (`SendStoppedError`): the rows are back,
 *  as after a refusal, but Dispatch may have made it, and the next press is one of its own, under
 *  a key of its own. The error's own words are a composer's, of a message and its Retry. `count`
 *  is how many threads the press names, undefined for one under the narrowing (`dismissalOf`). */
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

/** What the page says about a press a reload ended without Dispatch's verdict, read back from
 *  the body of the request it was kept as (`body`, `undefined` where it names none), as
 *  `keptNote` says it: that it was not sent, or that Dispatch has not confirmed it and it may
 *  have been made, and what its Retry does, by its `method` and `refusal`; or, where Dispatch
 *  refused the list's own Retry of it (`refused`), Dispatch's words of why. */
export function dismissKeptText(
  body: Partial<InboxDismissRequest> | undefined,
  kept: Pick<KeptSurfaceWrite, "method" | "refusal" | "refused">
): string {
  return keptNote(kept, dismissalOf(body?.threads?.length, body?.restore === true), DISMISS_MADE);
}

/** The subject a press of the view `show` is of (`WriteSpec.subject`): a dismissal the Inbox's,
 *  a move back the Dismissed view's, which the list drawn for that view takes a kept one up by. */
function dismissSubject(show: InboxShow): string {
  return `dismiss:${show}`;
}

export interface InboxDismiss {
  /** The row ids whose own press is still out, so each control says what it is doing. Empty for
   *  a press made under the narrowing, which names no row. */
  readonly pending: ReadonlySet<string>;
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
 * `onSettled` is told the rows one press named once Dispatch has decided it, and whether it
 * refused them: a row the rollback put back is an ordinary row again at once, and a row Dispatch
 * took is still leaving until the page no longer draws it.
 *
 * Each press is the view's it was made in (`dismiss:inbox` for a dismissal, `dismiss:dismissed`
 * for a move back): a list drawn for that view (`show`) takes up a press of it a reload ended
 * without Dispatch's verdict, says it was not sent, or that Dispatch has not confirmed it, and
 * offers Retry and Discard (`kept`). A list drawn for no view takes none.
 */
export function useInboxDismiss({
  onSettled,
  show,
}: {
  readonly onSettled?: (ids: readonly string[], refused: boolean) => void;
  /** The view the list this write is drawn for shows (`InboxShow`). */
  readonly show?: InboxShow;
} = {}): InboxDismiss {
  const queryClient = useQueryClient();
  const [pending, setPending] = useState<ReadonlySet<string>>(() => new Set());
  const [refusal, setRefusal] = useState<string | undefined>(undefined);
  const heldKeys = [
    meInboxQuery().queryKey,
    meInboxDismissedQuery().queryKey,
    meInboxCountQuery().queryKey,
  ];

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

  const write = useKeyedWrite<InboxDismissResponse, InboxDismissInput, MeInboxDrop>({
    drawnFor: show === undefined ? undefined : dismissSubject(show),
    // A read of either view or the count asked while the press is out waits until Dispatch has
    // taken it (its answer or its thread-state event): Dispatch can answer it before, with the
    // rows it took out still in.
    holds: () => ({ endsOn: inboxThreadsWritten, keys: heldKeys }),
    inline: true,
    label: (input) => (input.restore === true ? "Threads moved to the Inbox" : "Threads dismissed"),
    made: DISMISS_MADE,
    onError: (error, input, rollback) => {
      // What the press did not do, which is what the reader is told. A press under the
      // narrowing names no row, so the count a refusal names is every row the optimistic apply
      // took out. One the reader stopped may have been made, and by the server's own count,
      // which the page cannot know: it names every selected thread instead (`dismissalOf`).
      const named = "rows" in input ? input.rows.length : undefined;
      setRefusal(
        error instanceof SendStoppedError
          ? dismissStoppedText(named, input.restore === true, error)
          : dismissRefusalText(
              named ?? rollback?.dropped.length ?? 0,
              input.restore === true,
              error.message
            )
      );
      if (rollback === undefined) return;
      undropMeInboxThreads(queryClient, rollback);
    },
    onMutate: async (input) => {
      setRefusal(undefined);
      // A read already out can land after this press's own apply and put every row it took back
      // on the page. Cancel the reads this press writes first, as every optimistic write here does.
      await cancelMeInbox(queryClient);
      const body = inboxDismissBody(input);
      // A dismiss takes its rows out of the Inbox answer, lowering the unread count by the unread
      // ones among them; a restore takes them out of the Dismissed pages, which counts for
      // nothing, since the dismiss that took a thread out marked it read. The other view is read
      // again when the answer lands, so a press never has to guess what the row looks like on the
      // far side of it. What it took, with each row's place, is what a refusal puts back.
      return dropMeInboxThreads(queryClient, input.restore === true, (thread) =>
        dismissesThread(thread, body)
      );
    },
    onSuccess: () => {
      // What the server changed is read again from the server: both views, the counts, and the
      // per-session agent state the Agents page's **New replies** badge counts, since a dismiss
      // marks its threads read as well.
      void queryClient.invalidateQueries({ queryKey: meInboxKey });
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
      // A press under the narrowing names no row, so the rows it settles are the ones its own
      // optimistic apply took out of the view.
      onSettled?.(
        (context?.dropped ?? []).map((thread) => rowId({ kind: "thread", thread })),
        refused
      );
    },
    request: (input) => {
      const body = inboxDismissBody(input);
      return body.type === undefined ? inboxDismissRequest(body) : inboxDismissByTypeRequest(body);
    },
    subject: (input) => dismissSubject(input.restore === true ? "dismissed" : "inbox"),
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
          true
        );
      }
      write.mutate(input);
    },
  };
}
