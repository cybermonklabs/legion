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
import { answerFormOf } from "./answer-form-element";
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
import type { PlacedRow } from "./selection-place";

interface InboxOwnSend {
  readonly canLand: (form: HTMLFormElement) => boolean;
  readonly settling: (press: AskPress) => boolean;
  readonly onAskSendStart: (press: AskPress, takesRow: boolean) => void;
  readonly onAskSendRefused: (press: AskPress) => void;
  readonly onAskSendLanded: (press: AskPress, readBack: Promise<void>) => void;
  /** An Inbox Send the Inbox hands on at the write's answer rather than at the read that follows
   *  it: an approval's Request changes, which is a review and no answer the reader may still be
   *  writing. The send ends with no mark of its own, so the card lets its form go, the column
   *  lets its subject go, and the hand-off lands at once; the row stays listed, as the write
   *  leaves it in the Inbox's reading, until that read drops it (`reviewLanded`). */
  readonly onAskSendHandedOn: (press: AskPress) => void;
  readonly composerHold: (thread: string) => WritePress | undefined;
  readonly viewStop: () => HTMLElement | null;
}

export const InboxOwnSendContext = createContext<InboxOwnSend | null>(null);

export function useInboxAskForm() {
  const host = useContext(InboxOwnSendContext);
  const [inInbox, setInInbox] = useState(false);
  return {
    host,
    inInbox,
    onAttach: (form: HTMLFormElement) =>
      setInInbox(form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null),
  };
}

export function useInboxComposerHold(thread: string | undefined): WritePress | undefined {
  const host = useContext(InboxOwnSendContext);
  return thread === undefined ? undefined : host?.composerHold(thread);
}

export function askSendReadKey(action: "answer" | "reply" | "review", askId: string) {
  return ["inbox-ask-send", action, askId] as const;
}

interface InboxSendHold {
  readonly pending: boolean;
  readonly unsettled: string | undefined;
  readonly writing: boolean;
}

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
  readonly through: number;
}

interface SendMark {
  readonly ask: AskSendMark | undefined;
  readonly press?: WritePress;
  readonly takesRow: boolean;
  settledAt: number | undefined;
}

function composerRows(thread: string): readonly string[] {
  return INBOX_THREAD_KINDS.map((kind) => `${kind}:${thread}`);
}

function askReplyRow(askId: string): string {
  return `reply:${askId}`;
}

function askOfRow(id: string): string {
  return id.startsWith("reply:") ? id.slice("reply:".length) : id;
}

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
  viewStop: () => HTMLElement | null;
}) {
  const pendingAsks = useRef(
    new Map<string, { ask: AskSendMark; rows: readonly string[]; takesRow: boolean }>()
  );
  const sentHere = useRef(new Map<string, SendMark>());
  const refusedHere = useRef(new Set<string>());
  const heldPastRead = useRef(new Set<string>());
  /** The rows an approval's Request changes has reviewed: the Inbox handed on at the write's
   *  answer, and the row keeps its name here until the page no longer draws it
   *  (`forgetReviewsOutside`), since the read that drops it comes after the review lands. */
  const reviewedHere = useRef(new Set<string>());
  const composerSends = useHeldSendsUnder([INBOX_THREAD_SEND]);
  const thisRender = renders.current;
  const renderedHost = useRef<InboxOwnSend | null>(null);
  const committedHost = useRef<InboxOwnSend | null>(null);
  useLayoutEffect(() => {
    committedHost.current = renderedHost.current;
  });
  const keptHost = useRef<{ readonly host: InboxOwnSend; readonly state: string } | null>(null);
  const objectIds = useRef({ next: 1, of: new WeakMap<object, number>() });
  const objectId = (value: object | undefined): number => {
    if (value === undefined) return 0;
    const ids = objectIds.current;
    const known = ids.of.get(value);
    if (known !== undefined) return known;
    const id = ids.next;
    ids.next += 1;
    ids.of.set(value, id);
    return id;
  };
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
    for (const row of pendingAsks.current.get(id)?.rows ?? []) heldPastRead.current.delete(row);
    pendingAsks.current.set(id, { ask: markAsk(id, press), rows, takesRow });
    for (const row of rows) {
      sentHere.current.delete(row);
      heldPastRead.current.delete(row);
      reviewedHere.current.delete(row);
    }
  };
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
  /** The Inbox hands on at a review's answer, so its send ends with no mark of its own: the row
   *  is named here instead, and the read that follows takes it off the list. */
  const onAskSendHandedOn = (press: AskPress) => {
    reviewedHere.current.add(press.ask.id);
    endAskSend(press, (row) => reviewedHere.current.add(row));
    release();
  };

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

  const ownSendOut = (id: string): boolean | undefined => {
    const askId = askOfRow(id);
    const pending = pendingAsks.current.get(askId);
    if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) return true;
    const composer = activeComposer(id);
    return composer === undefined ? undefined : composer.status !== "refused";
  };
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
  const tookRow = (id: string): boolean => sendOf(id).took;
  const replyOut = (id: string): boolean => {
    const pending = pendingAsks.current.get(askOfRow(id));
    if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) return !pending.takesRow;
    const composer = activeComposer(id);
    return composer !== undefined && composer.status !== "refused";
  };
  const askSendRefused = (id: string): boolean => refusedHere.current.has(id);
  const composerLanded = (id: string): boolean => {
    const mark = sentHere.current.get(id);
    return mark !== undefined && mark.ask === undefined;
  };
  return {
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
    hasNewerPress: (id: string): boolean => {
      const askId = askOfRow(id);
      return !noNewerPress(pendingAsks.current.get(askId)?.ask ?? sentHere.current.get(id)?.ask);
    },
    leaving,
    askSendRefused,
    replyOut,
    tookRow,
    holdPastRead: (id: string) => {
      if (ownSendOut(id) === true) heldPastRead.current.add(id);
    },
    /** Whether an approval's Request changes reviewed this row and the Inbox has handed on
     *  (`onAskSendHandedOn`): the read that drops the row has not drawn yet, so the row is
     *  listed and the reader's act, not the server's, is taking it. */
    reviewLanded: (id: string): boolean => reviewedHere.current.has(id),
    forgetReviewsOutside: (drawn: ReadonlySet<string>) => {
      for (const id of reviewedHere.current) {
        if (!drawn.has(id)) reviewedHere.current.delete(id);
      }
    },
    contextFor: (subject: InboxListRow | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : rowId(subject);
      renderedHost.current = {
        canLand: (form) => {
          const id = form.closest(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE) ?? paneId;
          if (id === undefined) return false;
          const send = sendOf(id);
          return send.took || (send.leaving && inInbox(id) && composerLanded(id));
        },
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
        onAskSendHandedOn,
        composerHold: (thread) => {
          for (const id of composerRows(thread)) {
            const mark = sentHere.current.get(id);
            if (mark?.press !== undefined && keepsSend(id, mark)) return mark.press;
          }
          return undefined;
        },
        viewStop,
      };
      const pending = [...pendingAsks.current].map(
        ([askId, { ask }]) => `${askId}:${objectId(ask.press)}`
      );
      const marks = [...sentHere.current].map(
        ([id, mark]) =>
          `${id}:${objectId(mark)}:${mark.settledAt ?? "-"}:${keepsSend(id, mark) ? 1 : 0}`
      );
      const reviews = [...reviewedHere.current];
      const state = [paneId ?? "", ...pending, "|", ...marks, "|", ...reviews].join(" ");
      const kept = keptHost.current;
      if (kept !== null && kept.state === state) return kept.host;
      const rendered = () => renderedHost.current as InboxOwnSend;
      const committed = () => (committedHost.current ?? renderedHost.current) as InboxOwnSend;
      const host: InboxOwnSend = {
        canLand: (form) => committed().canLand(form),
        settling: (press) => rendered().settling(press),
        onAskSendStart: (press, takesRow) => committed().onAskSendStart(press, takesRow),
        onAskSendRefused: (press) => committed().onAskSendRefused(press),
        onAskSendLanded: (press, readBack) => committed().onAskSendLanded(press, readBack),
        onAskSendHandedOn: (press) => committed().onAskSendHandedOn(press),
        composerHold: (thread) => rendered().composerHold(thread),
        viewStop: () => committed().viewStop(),
      };
      keptHost.current = { host, state };
      return host;
    },
    afterSelection: () => {
      for (const [id, mark] of sentHere.current) {
        if (mark.settledAt !== undefined && mark.settledAt < thisRender && !keepsSend(id, mark)) {
          sentHere.current.delete(id);
        }
      }
    },
  };
}

export function placeAmongRows(list: Element | null, row: Element | null): number {
  return list === null || row === null ? -1 : [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
}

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

export function focusEmptyList(list: HTMLElement | null, readerLoss: boolean): void {
  if (list !== null && focusLost() && readerLoss && list.querySelector(ROW_SELECTOR) === null) {
    focusOwnStop(list);
  }
}

function landAfterOwnSend(
  form: HTMLElement,
  oldOrdinal: number | undefined,
  viewStop: () => HTMLElement | null
): void {
  const lost = document.activeElement;
  if (lost === null || answerFormOf(lost) !== form || !causedByReader(lost)) return;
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
  useLayoutEffect(() => {
    const form = formRef.current;
    if (form === null || answerFormOf(document.activeElement) !== form) return;
    const row = form.closest(ROW_SELECTOR);
    if (row === null) return;
    const list = row.closest(`[${LIST_ATTRIBUTE}]`);
    if (list !== null) ordinal.current = placeAmongRows(list, row);
  });
  const latest = useRef({ host, onAttach, onOtherRemoval });
  latest.current = { host, onAttach, onOtherRemoval };
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return;
    latest.current.onAttach?.(form);
    return () => {
      const { host, onOtherRemoval } = latest.current;
      if (host?.canLand(form)) {
        landAfterOwnSend(form, ordinal.current, host.viewStop);
      } else {
        onOtherRemoval?.(form);
      }
      formRef.current = null;
      ordinal.current = undefined;
    };
  }, []);
  return [formRef, track] as const;
}
