import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import {
  type Context,
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { useReadBound } from "../../api/read-bound";
import {
  causedByReader,
  focusableIn,
  focusLost,
  focusOwnStop,
  landFirstInSight,
  type WritePress,
} from "../../components/focus-place";
import { useHeldSendOutcomes, useHeldSendsUnder } from "../conversation/held-sends";
import { takesText } from "../shell/keymap";
import { type AskPress, useInboxWrites } from "./ask-writes";
import {
  INBOX_PANE_SELECTOR,
  INBOX_THREAD_SEND,
  inboxThreadSentBy,
  LIST_ATTRIBUTE,
  ROW_ATTRIBUTE,
  ROW_SELECTOR,
} from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  type OutstandingAnswerWrites,
} from "./outstanding-answers";
import type { PlacedRow } from "./pane-selection";

interface InboxOwnSend {
  readonly canLand: (form: HTMLFormElement) => boolean;
  /** Whether `press`, the reader's own Inbox Send, still keeps its pane/form: its write or its
   *  read of the Inbox has not settled here yet, or the list does not draw that read yet. A later
   *  live press keeps its own refusal. */
  readonly settling: (press: AskPress) => boolean;
  /** `takesRow`: the write takes its row out of the Inbox, as an Answer does; a Reply keeps it. */
  readonly onAskSendStart: (press: AskPress, takesRow: boolean) => void;
  readonly onAskSendRefused: (press: AskPress) => void;
  readonly onAskSendLanded: (press: AskPress, readBack: Promise<void>) => void;
  /** The press the reader's own composer Send on `thread` went out under (`HeldSend.focus`) while
   *  the Inbox keeps it live (`useInboxComposerHold`), else undefined. */
  readonly composerHold: (thread: string) => WritePress | undefined;
  /** The page's own focus stop as the page draws it now, which a form that the reader's own Send
   *  took away with no row around it reads (`landAfterOwnSend`): below the split width the
   *  reading view's scroller, beside the list null while the reading column is drawn, and the
   *  list wherever the page draws neither. */
  readonly viewStop: () => HTMLElement | null;
}

export const InboxOwnSendContext = createContext<InboxOwnSend | null>(null);

/** Only a form in the Inbox's own row or pane, under its send owner, uses its read hold. */
export function useInboxAskForm() {
  const host = useContext(InboxOwnSendContext);
  const [inInbox, setInInbox] = useState(false);
  return {
    host,
    inInbox,
    onAttach: (form: HTMLFormElement) =>
      setInInbox(host !== null && form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null),
  };
}

/**
 * The press the reader's own composer Send on `thread` went out under, while the Inbox keeps that
 * Send (`keepsSend` in `useInboxOwnSend` says until when, and why): undefined outside an Inbox,
 * for no thread, and from then on. The composer holds the press through that time
 * (`useHeldThroughAnswer`), as an Answer's or a Reply's form is kept (`InboxOwnSend.settling`).
 */
export function useInboxComposerHold(thread: string | undefined): WritePress | undefined {
  const host = useContext(InboxOwnSendContext);
  return thread === undefined ? undefined : host?.composerHold(thread);
}

/** Answer and Reply both refresh the Inbox. Only the control that started a read shows its hold. */
export function askSendReadKey(action: "answer" | "reply", askId: string) {
  return ["inbox-ask-send", action, askId] as const;
}

/** How an Inbox form's Answer or Reply shows the Inbox's write of its kind of one ask
 *  (`useInboxSendHold`). */
interface InboxSendHold {
  /** Whether the form is held: the write is out, or the read of the Inbox after an Inbox Send of
   *  it is (`holdReadThrough`, under `askSendReadKey`), or the Inbox still keeps the send's form
   *  (`settling`). */
  readonly pending: boolean;
  /** Why that read has not settled, once its bound ended the hold, until it settles. */
  readonly unsettled: string | undefined;
  /** Whether the write itself is out: the one time the form says "Answering…" or "Replying…". */
  readonly writing: boolean;
}

/**
 * What an Answer or a Reply drawn for `askId` shows of the Inbox's write of its kind (`writes`),
 * as every form of the ask in the Inbox reads it; undefined outside an Inbox, where the form's
 * own write holds it. The form is held from the press through the read of the Inbox after an
 * Inbox Send, and through the Inbox's own wait to hand on the selection (`settling`), which ends
 * a little after that read, once the list draws it, even where the list row left before the
 * write's response. A later live press keeps the form and refusal instead. It says its busy word
 * only while the write is out, which the Inbox's writes keep by ask, so a form drawn again while
 * the write is out says it too, and nothing after the landing says it again. The read's bound
 * (`REQUEST_DEADLINE_MS`) ends the hold with the reason the read has not settled.
 */
export function useInboxSendHold(
  writes: Context<OutstandingAnswerWrites | undefined>,
  action: "answer" | "reply",
  askId: string
): InboxSendHold | undefined {
  const inbox = useContext(writes);
  const host = useContext(InboxOwnSendContext);
  const [unsettled, , readHolding] = useReadBound(askSendReadKey(action, askId));
  if (inbox === undefined) return undefined;
  const { isPending, variables } = inbox.of(askId);
  return {
    pending:
      isPending || readHolding || (variables !== undefined && host?.settling(variables) === true),
    unsettled,
    writing: isPending,
  };
}

interface AskSendMark {
  readonly id: string;
  readonly press: AskPress | undefined;
  /** The newest attempt of this ask when Send was pressed, across the Inbox's write kinds.
   *  A later Retry has a higher order even with the same values (`AskPressState.order`). */
  readonly through: number;
}

interface SendMark {
  readonly ask: AskSendMark | undefined;
  /** The press a composer Send went out under (`HeldSend.focus`), null where none was armed;
   *  undefined for an ask's Answer or Reply, whose form keeps its own press
   *  (`AskSendMark.press`). */
  readonly press?: WritePress;
  /** Whether the write takes its row out of the Inbox: an Answer or a decline does, a Reply keeps
   *  its thread. */
  readonly takesRow: boolean;
  settledAt: number | undefined;
}

/** The list rows a composer send on `thread` is sent from: its row of each thread kind, its reply
 *  row and its agent row, by the id `rowId` gives each (`list-row.ts`). */
function composerRows(thread: string): readonly string[] {
  return INBOX_THREAD_KINDS.map((kind) => `${kind}:${thread}`);
}

/** The id `rowId` gives the Reply row of ask `askId` (`list-row.ts`). */
function askReplyRow(askId: string): string {
  return `reply:${askId}`;
}

/** The key `pendingAsks` holds row `id`'s ask under: the id after `reply:`, else `id`; a row of no
 *  ask gives a key no ask has. */
function askOfRow(id: string): string {
  return id.startsWith("reply:") ? id.slice("reply:".length) : id;
}

/** Keeps the Inbox's own writes by the row they are sent from, which an answer or a decline takes
 *  out of the Inbox and a reply keeps, even when their controls unmount. */
export function useInboxOwnSend({
  inInbox,
  presented,
  readsAdopted,
  release,
  renders,
  retained,
  shownId,
  threads,
  viewStop,
}: {
  inInbox: (id: string) => boolean;
  presented: RefObject<readonly PlacedRow[]>;
  readsAdopted: boolean;
  release: () => void;
  renders: RefObject<number>;
  retained: () => InboxListRow | undefined;
  shownId: string | undefined;
  threads: readonly InboxListRow[];
  /** The host's `InboxOwnSend.viewStop`. */
  viewStop: () => HTMLElement | null;
}) {
  const pendingAsks = useRef(
    new Map<string, { ask: AskSendMark; rows: readonly string[]; takesRow: boolean }>()
  );
  const sentHere = useRef(new Map<string, SendMark>());
  /** The rows whose ask Send of the reader's Dispatch refused, until their next press: an ask's
   *  Reply or Answer leaves its words in the card's own box, which the row must keep to show
   *  them with the refusal (`replyUnderWay` in `Inbox.tsx`). */
  const refusedHere = useRef(new Set<string>());
  /** The rows of the reader's own Send still out that the list has held past a live read that
   *  left them out (`holdPastRead`). */
  const heldPastRead = useRef(new Set<string>());
  const composerSends = useHeldSendsUnder([INBOX_THREAD_SEND]);
  const thisRender = renders.current;
  // The Inbox's writes of the reader's own presses of an ask (`InboxAskWrites`): its answers,
  // declines, questions back and replies.
  const askWrites = [
    useInboxWrites(AskAnswerWritesContext),
    useInboxWrites(AskDeclineWritesContext),
    useInboxWrites(AskClarificationWritesContext),
    useInboxWrites(AskReplyWritesContext),
  ];
  const markAsk = (id: string, press?: AskPress): AskSendMark => {
    let through = 0;
    for (const writes of askWrites) through = Math.max(through, writes.of(id).order ?? 0);
    return { id, press, through };
  };
  const noNewerPress = (ask: AskSendMark | undefined): boolean =>
    ask === undefined ||
    askWrites.every((writes) => {
      const { isPending, isError, order, variables } = writes.of(ask.id);
      return (
        (!isPending && !isError) ||
        variables === ask.press ||
        (order !== undefined && order <= ask.through)
      );
    });
  /** Whether `mark`, the reader's own Send on row `id`, still keeps its Send: an Answer's or a
   *  Reply's form (`settling`), or a composer Send's press (`composerHold`). It keeps it while the
   *  read its write's answer brought is out, while a newer press of the ask has overtaken it, for
   *  that press's own refusal (a composer's mark has no ask, so no press overtakes it), and while
   *  either the row is in the Inbox read the list draws, whatever its filters narrow it to
   *  (`inInbox`), or it is open in the reading pane (`id === shownId`), and the list does not draw
   *  the newest read yet (`readsAdopted`). The open pane stays kept while `!readsAdopted` holds
   *  back selection hand-off. A read can settle while a pointer's travel or press over the list
   *  still draws the older one or holds back the first read (`useMotionHold`): the form or the
   *  composer's box goes in the commit that hands selection on, while its press is still live
   *  (`useHeldThroughAnswer`), and where its Send took the row, its hand-off finds the row gone
   *  (`landAfterOwnSend`). The
   *  composer's press is kept from the answer on, not only once the
   *  read settles: a hold begun then would begin in that commit's passive effects, which can run
   *  after the read's own hold has let the press end (`after-components.ts`'s `afterComponents`). A
   *  mark that keeps nothing goes a commit later (`afterSelection`). */
  const keepsSend = (id: string, mark: SendMark): boolean =>
    mark.settledAt === undefined ||
    !noNewerPress(mark.ask) ||
    (!readsAdopted && (inInbox(id) || id === shownId));

  const markSent = (
    id: string,
    readBack: Promise<void>,
    takesRow: boolean,
    ask?: AskSendMark,
    press?: WritePress
  ) => {
    const mark: SendMark = { ask, press, settledAt: undefined, takesRow };
    sentHere.current.set(id, mark);
    const settled = () => {
      if (sentHere.current.get(id) !== mark) return;
      mark.settledAt = renders.current;
      release();
    };
    void readBack.then(settled, settled);
  };
  const activeComposer = (id: string) =>
    composerSends.find((send) => {
      const thread = inboxThreadSentBy(send.mutationKey);
      return thread !== undefined && composerRows(thread).includes(id);
    });
  const landed = (id: string): boolean => {
    const mark = sentHere.current.get(id);
    if (mark?.settledAt === undefined || activeComposer(id) !== undefined) return false;
    return noNewerPress(mark.ask);
  };
  const held = (row: InboxListRow): boolean => {
    const id = rowId(row);
    const askId =
      row.kind === "ask"
        ? row.ask.id
        : row.kind === "answered"
          ? row.answered.id
          : row.thread.kind === "ask"
            ? row.thread.thread_id
            : undefined;
    if (askId !== undefined && pendingAsks.current.has(askId)) return true;
    const send =
      row.kind === "thread" && row.thread.kind !== "ask" ? activeComposer(id) : undefined;
    if (send !== undefined) return send.status !== "refused";
    const mark = sentHere.current.get(id);
    return mark !== undefined && (mark.settledAt === undefined || !readsAdopted);
  };

  const onAskSendStart = (press: AskPress, takesRow: boolean) => {
    const { id } = press.ask;
    refusedHere.current.delete(id);
    refusedHere.current.delete(askReplyRow(id));
    const subject = retained();
    const rows: string[] = [];
    const askThread = (row: InboxListRow | undefined) =>
      row?.kind === "thread" && row.thread.kind === "ask" && row.thread.thread_id === id;
    if (
      (subject?.kind === "ask" && subject.ask.id === id) ||
      presented.current.some(({ row }) => rowId(row) === id)
    ) {
      rows.push(id);
    }
    if (askThread(subject) || threads.some(askThread)) rows.push(askReplyRow(id));
    // Done's answered row can change its id while this send is out, so its landing must reach
    // both the ask's id and its dismissed thread's id, including one not listed at the press.
    const answered = (row: InboxListRow | undefined) =>
      row?.kind === "answered" && row.answered.id === id;
    if (
      answered(subject) ||
      threads.some(answered) ||
      presented.current.some(({ row }) => answered(row))
    ) {
      if (!rows.includes(id)) rows.push(id);
      const reply = askReplyRow(id);
      if (!rows.includes(reply)) rows.push(reply);
    }
    if (rows.length === 0) return;
    // The earlier pending press this one replaces no longer reaches its rows when it answers.
    for (const row of pendingAsks.current.get(id)?.rows ?? []) heldPastRead.current.delete(row);
    pendingAsks.current.set(id, { ask: markAsk(id, press), rows, takesRow });
    for (const row of rows) {
      sentHere.current.delete(row);
      heldPastRead.current.delete(row);
    }
  };
  // An ask's press ends once, refused or landed: it gives up its pending rows, each row's hold
  // past the read goes, and `settle` says what the row keeps of the press.
  const endAskSend = (
    press: AskPress,
    settle: (row: string, pending: { ask: AskSendMark; takesRow: boolean }) => void
  ) => {
    const pending = pendingAsks.current.get(press.ask.id);
    if (pending?.ask.press !== press) return;
    pendingAsks.current.delete(press.ask.id);
    for (const row of pending.rows) {
      heldPastRead.current.delete(row);
      settle(row, pending);
    }
    release();
  };
  const onAskSendRefused = (press: AskPress) =>
    endAskSend(press, (row) => refusedHere.current.add(row));
  const onAskSendLanded = (press: AskPress, readBack: Promise<void>) =>
    endAskSend(press, (row, pending) => markSent(row, readBack, pending.takesRow, pending.ask));

  useHeldSendOutcomes((outcome) => {
    const id = inboxThreadSentBy(outcome.send.mutationKey);
    if (id === undefined) return;
    for (const row of composerRows(id)) heldPastRead.current.delete(row);
    if (outcome.kind !== "landed" || outcome.readBack === undefined) return;
    const { readBack } = outcome;
    const subject = retained();
    const matches = (row: InboxListRow | undefined) =>
      row?.kind === "thread" && row.thread.kind !== "ask" && row.thread.thread_id === id;
    const row = matches(subject)
      ? subject
      : (threads.find(matches) ?? presented.current.find(({ row }) => matches(row))?.row);
    if (row === undefined) return;
    markSent(rowId(row), readBack, false, undefined, outcome.send.focus ?? null);
    release();
  });

  /** Whether the reader's own Send for row `id` is out: true while an Answer or Reply on an ask
   *  is out for the row and no newer press of the ask has overtaken it, else for a composer send
   *  whether it is not refused, else undefined while the row has no such send. */
  const ownSendOut = (id: string): boolean | undefined => {
    const askId = askOfRow(id);
    const pending = pendingAsks.current.get(askId);
    if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) return true;
    const composer = activeComposer(id);
    return composer === undefined ? undefined : composer.status !== "refused";
  };
  /** Row `id`'s own Send as the list reads it, from one lookup of each record: whether the row
   *  may follow a read that leaves it out (`leaving`), and whether it does because that Send takes
   *  its row out of the Inbox (`took`). A Reply keeps its thread, so a read that leaves the thread
   *  out while its Reply is out comes from another write, such as a Dismiss in another tab, and
   *  is no loss of the reader's. A composer send takes no row while it is active. */
  const sendOf = (id: string): { readonly leaving: boolean; readonly took: boolean } => {
    const shown = !heldPastRead.current.has(id) && shownId === id;
    const pending = pendingAsks.current.get(askOfRow(id));
    if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) {
      return { leaving: shown, took: shown && pending.takesRow };
    }
    const composer = activeComposer(id);
    if (composer !== undefined) {
      return { leaving: shown && composer.status !== "refused", took: false };
    }
    const mark = sentHere.current.get(id);
    const marked = mark !== undefined && noNewerPress(mark.ask);
    return { leaving: marked, took: marked && mark?.takesRow === true };
  };
  const leaving = (id: string): boolean => sendOf(id).leaving;
  /** Whether the read that leaves row `id` out is its own Send's doing (`sendOf`). */
  const tookRow = (id: string): boolean => sendOf(id).took;
  /** Whether a Reply of the reader's is out on row `id`: a Send that keeps its row, as an ask's
   *  Reply still pending or a composer's send still active and not refused. A read that leaves the
   *  row out meanwhile is another write's doing, such as a Dismiss in another tab. */
  const replyOut = (id: string): boolean => {
    const pending = pendingAsks.current.get(askOfRow(id));
    if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) return !pending.takesRow;
    const composer = activeComposer(id);
    return composer !== undefined && composer.status !== "refused";
  };
  /** Whether the last ask Send of the reader's on row `id` was refused and no press of theirs has
   *  followed it (`refusedHere`). The ask's card holds the words it handed back. */
  const askSendRefused = (id: string): boolean => refusedHere.current.has(id);
  /** Whether a composer Send of the reader's on row `id` has landed here (`markSent`, whose mark
   *  names no ask): a composer its landing closes takes its own form away, while an Answer's or a
   *  Reply's form goes with its own answer only where the Send took the row (`tookRow`). */
  const composerLanded = (id: string): boolean => {
    const mark = sentHere.current.get(id);
    return mark !== undefined && mark.ask === undefined;
  };
  return {
    /** Decline and pane-head review move the selection at the write answer, not at a read. */
    markOtherAnswer: (id: string) => {
      sentHere.current.set(id, {
        ask: markAsk(id),
        settledAt: renders.current,
        takesRow: true,
      });
      release();
    },
    held,
    landed,
    /** A later live press has its own pending control or refusal. Its focused pane keeps the
     *  listed row just as a focus inside that row does, rather than taking the earlier success. */
    hasNewerPress: (id: string): boolean => {
      const askId = askOfRow(id);
      return !noNewerPress(pendingAsks.current.get(askId)?.ask ?? sentHere.current.get(id)?.ask);
    },
    /** During a write, only the pane or view keeping its form lets the list row follow a live
     *  read, and only while the list has not held that row past a read (`heldPastRead`). */
    leaving,
    askSendRefused,
    replyOut,
    tookRow,
    /** The list holds row `id` though the read no longer lists it. While the row's own Send is
     *  out, that Send no longer lets the row follow a read until the write answers
     *  (`heldPastRead`). */
    holdPastRead: (id: string) => {
      if (ownSendOut(id) === true) heldPastRead.current.add(id);
    },
    contextFor: (subject: InboxListRow | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : rowId(subject);
      return {
        canLand: (form) => {
          const id = form.closest(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE) ?? paneId;
          if (id === undefined) return false;
          const send = sendOf(id);
          return send.took || (send.leaving && inInbox(id) && composerLanded(id));
        },
        // The form stays while its mark keeps its Send (`keepsSend`).
        settling: (press) => {
          if (pendingAsks.current.get(press.ask.id)?.ask.press === press) return true;
          for (const [id, mark] of sentHere.current) {
            if (mark.ask?.press === press && keepsSend(id, mark)) return true;
          }
          return false;
        },
        onAskSendStart,
        onAskSendRefused,
        onAskSendLanded,
        // The composer's press stays live while its mark keeps its Send (`keepsSend`,
        // `useInboxComposerHold`).
        composerHold: (thread) => {
          for (const id of composerRows(thread)) {
            const mark = sentHere.current.get(id);
            if (mark?.press !== undefined && keepsSend(id, mark)) return mark.press;
          }
          return undefined;
        },
        viewStop,
      };
    },
    // Give the selection one commit to attribute the departed row to the write before dropping
    // its mark, once the mark keeps its Send no longer (`keepsSend`). The focus an own Send took
    // lands as `landAfterOwnSend` says.
    afterSelection: () => {
      for (const [id, mark] of sentHere.current) {
        if (mark.settledAt !== undefined && mark.settledAt < thisRender && !keepsSend(id, mark)) {
          sentHere.current.delete(id);
        }
      }
    },
  };
}

/** Where `row` stands among the rows of `list`, the place `landWhereRowStood` lands by: -1 where
 *  either is missing or `list` holds no such row. */
export function placeAmongRows(list: Element | null, row: Element | null): number {
  return list === null || row === null ? -1 : [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
}

/** Lands the focus that a row of `list` took away with it, by the row's place among the list's
 *  rows before the commit that took it (`ordinal`): on the row now at that place, else on each
 *  row before it, walking back, the first the reader can see taking it, else on the list's own
 *  stop. An ordinal below 0, a row whose place is not known, lands on the list's own stop. The
 *  browser scrolls nothing on focus; a candidate cut at the edge of sight is scrolled whole into
 *  it (`landFirstInSight`). A focus on a row itself lands on such a row's own stop (`rows`): the
 *  Inbox's hand-off of a focused short row its own Send took away below the split width
 *  (`Inbox.tsx`). A focus in a row's form lands on such a row's controls that take no typed text
 *  (`controls`): the first of the row at the place, else the last of each row before it
 *  (`landAfterOwnSend`). */
export function landWhereRowStood(
  list: HTMLElement,
  ordinal: number,
  stops: "controls" | "rows"
): void {
  if (ordinal < 0) {
    focusOwnStop(list);
    return;
  }
  const remaining = [...list.querySelectorAll<HTMLElement>(ROW_SELECTOR)];
  const next = remaining[ordinal];
  const earlier = remaining.slice(0, ordinal).reverse();
  const walk = next === undefined ? earlier : [next, ...earlier];
  const candidates =
    stops === "rows"
      ? walk
      : walk.flatMap((candidate) => {
          const controls = focusableIn(candidate).filter((control) => !takesText(control));
          return candidate === next ? controls : controls.reverse();
        });
  if (!landFirstInSight(candidates)) focusOwnStop(list);
}

/** The one rule for a focus that a leave took with what held it, once the commit that takes the
 *  row away draws neither a reading column nor a reading view stop and the list holds no row.
 *  Where a recorded act of the reader's took the row (`readerLoss`) and the focus is lost
 *  (`focusLost`), it lands on the list's own stop, the last place `landWhereRowStood` lands on.
 *  The records are the reader's own Answer, whose record stays from the press until the first
 *  read after its write is adopted (`useInboxOwnSend`'s `tookRow`), and their Dismiss, Move to
 *  Inbox, snooze, Assign to me, hand-on, question back or review while it is out or once it
 *  landed (`takenByReader` in `Inbox.tsx`). A Reply keeps its row, and a refused write takes
 *  none, so a row that another write takes away while either is out is no loss of the reader's,
 *  whatever press of theirs is live: a press is no record. Such a loss, as a live read that takes
 *  the last row away, leaves the focus on the body and scrolls nothing (`focus-place.ts`). Its
 *  hand-offs: a form an own Send took away with no row around it (`landAfterOwnSend`), the
 *  reading column's or view's own hand-off, and the hand-off of a focused list row (both in
 *  `Inbox.tsx`). */
export function focusEmptyList(list: HTMLElement | null, readerLoss: boolean): void {
  if (list !== null && focusLost() && readerLoss && list.querySelector(ROW_SELECTOR) === null) {
    focusOwnStop(list);
  }
}

/** Includes controls whose native `form` attribute associates them with this form. */
export function formOwnsControl(form: HTMLElement, control: Element): boolean {
  return form.contains(control) || (control instanceof HTMLInputElement && control.form === form);
}

/** Lands, once the commit is in, the focus the reader's own Send took away with its form
 *  (`canLand`): where that Send took the row (`tookRow`), or, while the row stays in the Inbox,
 *  where a composer Send of theirs has landed, whose landing can close its composer
 *  (`composerLanded`). A Reply keeps its form, so a Reply's form that goes while the Reply is out
 *  went for another reason, such as another session reopening the ask, and its loss moves nothing.
 *  A focus already placed elsewhere is never taken back. A form in a list's row hands it to its
 *  own row while that row stays, else where the row stood (`landWhereRowStood`), by the list's old
 *  ordinal. A form with no row around it, in the reading view or the reading column, reads the page
 *  as it is drawn then (`viewStop`):
 *
 *  - below the split width, a reading view drawn then takes it at its own stop: the commit that
 *    takes the open row off the list draws no view, and where the selection is handed on to
 *    another row, that row's view is drawn in the same task;
 *  - beside the list, while the reading column is drawn or the list holds a row, the column's own
 *    hand-off (`Inbox.tsx`) places it;
 *  - where the page draws neither a column nor a view and the list holds no row, below the split
 *    width or beside the list, it lands on the list's own stop (`focusEmptyList`). */
function landAfterOwnSend(
  form: HTMLElement,
  oldOrdinal: number | undefined,
  viewStop: () => HTMLElement | null
): void {
  const lost = document.activeElement;
  if (lost === null || !formOwnsControl(form, lost) || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  if (row === null) {
    queueMicrotask(() => {
      if (!focusLost()) return;
      const stop = viewStop();
      if (stop?.matches(`[${LIST_ATTRIBUTE}]`)) focusEmptyList(stop, true);
      else stop?.focus({ preventScroll: true });
    });
    return;
  }
  const list = row.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (list === null) return;
  const ordinal = oldOrdinal ?? placeAmongRows(list, row);
  const own = form.parentElement?.closest<HTMLElement>("[tabindex]");
  queueMicrotask(() => {
    if (!focusLost()) return;
    if (row.isConnected) {
      own?.focus({ preventScroll: true });
      return;
    }
    if (list.isConnected) landWhereRowStood(list, ordinal, "controls");
  });
}

/** The ref detaches before the form disappears. Changing callbacks must not detach it. */
export function useSendFormRef({
  onAttach,
  onOtherRemoval,
}: {
  onAttach?: (form: HTMLFormElement) => void;
  onOtherRemoval?: (form: HTMLFormElement) => void;
} = {}) {
  const host = useContext(InboxOwnSendContext);
  const formRef = useRef<HTMLFormElement>(null);
  const ordinal = useRef<number | undefined>(undefined);
  // Ref cleanup can run after React has already removed an earlier sibling from the list.
  useLayoutEffect(() => {
    const form = formRef.current;
    const active = document.activeElement;
    if (form === null || active === null || !formOwnsControl(form, active)) return;
    const row = form.closest(ROW_SELECTOR);
    if (row === null) return;
    const list = row.closest(`[${LIST_ATTRIBUTE}]`);
    if (list !== null) ordinal.current = placeAmongRows(list, row);
  });
  const latest = useRef({ host, onAttach, onOtherRemoval });
  latest.current = { host, onAttach, onOtherRemoval };
  const landFocus = useCallback((form: HTMLFormElement) => {
    const { host, onOtherRemoval } = latest.current;
    if (host?.canLand(form)) {
      landAfterOwnSend(form, ordinal.current, host.viewStop);
    } else {
      onOtherRemoval?.(form);
    }
  }, []);
  const track = useCallback(
    (form: HTMLFormElement | null) => {
      formRef.current = form;
      if (form === null) return;
      latest.current.onAttach?.(form);
      return () => {
        landFocus(form);
        formRef.current = null;
        ordinal.current = undefined;
      };
    },
    [landFocus]
  );
  return [formRef, track, landFocus] as const;
}
