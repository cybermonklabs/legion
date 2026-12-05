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
  /** Whether the Inbox still keeps a row for `press`, the reader's own Inbox Send: its write is
   *  out, or the read of the Inbox after it has not settled here yet (`held`). Its form stays
   *  drawn and held until then, so the row and the form leave in one commit, which `landed` reads
   *  as the send's doing. */
  readonly settling: (press: AskPress) => boolean;
  readonly onAskSendStart: (press: AskPress) => void;
  readonly onAskSendRefused: (press: AskPress) => void;
  readonly onAskSendLanded: (press: AskPress, readBack: Promise<void>) => void;
}

export const InboxOwnSendContext = createContext<InboxOwnSend | null>(null);

/** Only an ask form inside the Inbox's own row or pane uses the Inbox read hold. */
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

/** Answer and Reply both refresh the Inbox. Only the control that started a read shows its hold. */
export function askSendReadKey(action: "answer" | "reply", askId: string) {
  return ["inbox-ask-send", action, askId] as const;
}

/** How an Inbox form's Answer or Reply shows the Inbox's write of its kind of one ask
 *  (`useInboxSendHold`). */
interface InboxSendHold {
  /** Whether the form is held: the write is out, or the read of the Inbox after an Inbox Send of
   *  it is (`holdReadThrough`, under `askSendReadKey`), or the Inbox still keeps the send's row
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
 * Inbox Send, and through the Inbox's own wait for the row it keeps until then (`settling`),
 * which ends a little after that read: the form then leaves with that row, in the commit the
 * Inbox reads as the send's doing (`useSendFormRef`). It says its busy word only while the
 * write is out, which the Inbox's writes keep by ask, so a form drawn again while the write is
 * out says it too, and nothing after the landing says it again. The read's bound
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

interface SendMark {
  readonly askId?: string;
  readonly askPress?: AskPress;
  /** The presses of `askId` live in the Inbox's writes as the mark was made (`livePresses`): a
   *  press of the ask live since then is a newer one. */
  readonly livePresses?: ReadonlySet<AskPress>;
  settledAt: number | undefined;
}

/** Keeps the Inbox's own writes by the row they can remove, even when their controls unmount. */
export function useInboxOwnSend({
  inInbox,
  presented,
  readsAdopted,
  release,
  renders,
  retained,
  threads,
}: {
  inInbox: (id: string) => boolean;
  presented: RefObject<readonly PlacedRow[]>;
  readsAdopted: boolean;
  release: () => void;
  renders: RefObject<number>;
  retained: () => InboxListRow | undefined;
  threads: readonly InboxListRow[];
}) {
  const pendingAsks = useRef(new Map<string, { press: AskPress; rows: readonly string[] }>());
  const sentHere = useRef(new Map<string, SendMark>());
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
  /** The reader's presses of `askId` live in the Inbox's writes: out, or refused while a surface
   *  still shows the refusal. */
  const livePresses = (askId: string): AskPress[] =>
    askWrites.flatMap((writes) => {
      const { isError, isPending, variables } = writes.of(askId);
      return (isPending || isError) && variables !== undefined ? [variables] : [];
    });

  const markSent = (id: string, readBack: Promise<void>, askPress?: AskPress) => {
    const mark: SendMark = {
      askId: askPress?.ask.id,
      askPress,
      livePresses: askPress === undefined ? undefined : new Set(livePresses(askPress.ask.id)),
      settledAt: undefined,
    };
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
      return thread !== undefined && (id === `reply:${thread}` || id === `agent:${thread}`);
    });
  const landed = (id: string): boolean => {
    const mark = sentHere.current.get(id);
    if (mark?.settledAt === undefined || activeComposer(id) !== undefined) return false;
    // A newer press of the ask must not inherit the send's success.
    const { askId, livePresses: before } = mark;
    return askId === undefined || livePresses(askId).every((press) => before?.has(press) === true);
  };
  const held = (row: InboxListRow): boolean => {
    const id = rowId(row);
    const askId =
      row.kind === "ask"
        ? row.ask.id
        : row.thread.kind === "ask"
          ? row.thread.thread_id
          : undefined;
    if (askId !== undefined && pendingAsks.current.has(askId)) return true;
    const send =
      row.kind === "thread" && row.thread.kind !== "ask" ? activeComposer(id) : undefined;
    if (send !== undefined) return send.status !== "refused";
    const mark = sentHere.current.get(id);
    return mark !== undefined && mark.settledAt === undefined;
  };

  const onAskSendStart = (press: AskPress) => {
    const { id } = press.ask;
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
    if (askThread(subject) || threads.some(askThread)) rows.push(`reply:${id}`);
    if (rows.length === 0) return;
    pendingAsks.current.set(id, { press, rows });
    for (const row of rows) sentHere.current.delete(row);
  };
  const onAskSendRefused = (press: AskPress) => {
    if (pendingAsks.current.get(press.ask.id)?.press !== press) return;
    pendingAsks.current.delete(press.ask.id);
    release();
  };
  const onAskSendLanded = (press: AskPress, readBack: Promise<void>) => {
    const pending = pendingAsks.current.get(press.ask.id);
    if (pending?.press !== press) return;
    pendingAsks.current.delete(press.ask.id);
    for (const row of pending.rows) markSent(row, readBack, press);
    release();
  };

  useHeldSendOutcomes(({ kind, readBack, send }) => {
    if (kind !== "landed" || readBack === undefined) return;
    const id = inboxThreadSentBy(send.mutationKey);
    if (id === undefined) return;
    const subject = retained();
    const matches = (row: InboxListRow | undefined) =>
      row?.kind === "thread" && row.thread.kind !== "ask" && row.thread.thread_id === id;
    const row = matches(subject)
      ? subject
      : (threads.find(matches) ?? presented.current.find(({ row }) => matches(row))?.row);
    if (row === undefined) return;
    markSent(rowId(row), readBack);
    release();
  });

  return {
    /** Decline and pane-head review move the selection at the write answer, not at a read. */
    markOtherAnswer: (id: string) => {
      sentHere.current.set(id, {
        askId: id,
        livePresses: new Set(livePresses(id)),
        settledAt: renders.current,
      });
      release();
    },
    held,
    landed,
    /** Whether row `id` leaving the list is the reader's own Send's doing, for the list's anchor:
     *  the read after the send drops the row before that read has settled here, so a row whose
     *  mark has not settled yet leaves as the send's, as does one whose send has `landed`. */
    leaving: (id: string): boolean => {
      const mark = sentHere.current.get(id);
      return mark !== undefined && (mark.settledAt === undefined || landed(id));
    },
    contextFor: (subject: InboxListRow | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : rowId(subject);
      return {
        canLand: (form) => {
          const id = form.closest(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE) ?? paneId;
          return id !== undefined && landed(id);
        },
        settling: (press) =>
          pendingAsks.current.get(press.ask.id)?.press === press ||
          [...sentHere.current.values()].some(
            (mark) => mark.askPress === press && mark.settledAt === undefined
          ),
        onAskSendStart,
        onAskSendRefused,
        onAskSendLanded,
      };
    },
    // Give the selection one commit to attribute the departed row to the write before dropping
    // its mark. The reading column's own focus hand-off (`Inbox.tsx`) lands the focus after an
    // own Send from the column, as after every other way its question leaves.
    afterSelection: () => {
      for (const [id, mark] of sentHere.current) {
        if (
          mark.settledAt !== undefined &&
          mark.settledAt < thisRender &&
          (!inInbox(id) || readsAdopted)
        ) {
          sentHere.current.delete(id);
        }
      }
    },
  };
}

/** Use the list's old ordinal to find the row after the commit. A form in the reading column is
 * the column's own hand-off's (`Inbox.tsx`). A focus already placed elsewhere is never taken
 * back. */
function landAfterOwnSend(form: HTMLElement, oldOrdinal: number | undefined): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost) || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  const list = row?.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (row === null || list == null) return;
  const ordinal = oldOrdinal ?? [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
  const own = form.parentElement?.closest<HTMLElement>("[tabindex]");
  queueMicrotask(() => {
    if (!focusLost()) return;
    if (row.isConnected) {
      own?.focus({ preventScroll: true });
      return;
    }
    if (!list.isConnected) return;
    const remaining = [...list.querySelectorAll(ROW_SELECTOR)];
    const next = remaining[ordinal];
    const earlier = remaining.slice(0, ordinal).reverse();
    const candidates = [...(next === undefined ? earlier : [next, ...earlier])].flatMap(
      (candidate) => {
        const controls = focusableIn(candidate).filter((control) => !takesText(control));
        return candidate === next ? controls : controls.reverse();
      }
    );
    if (!landFirstInSight(candidates)) focusOwnStop(list);
  });
}

/** The ref detaches before the form disappears. Changing callbacks must not detach it. */
export function useSendFormRef({
  landed,
  onAttach,
  onOtherRemoval,
}: {
  landed: () => boolean;
  onAttach?: (form: HTMLFormElement) => void;
  onOtherRemoval?: (form: HTMLFormElement) => void;
}) {
  const host = useContext(InboxOwnSendContext);
  const formRef = useRef<HTMLFormElement>(null);
  const ordinal = useRef<number | undefined>(undefined);
  // Ref cleanup can run after React has already removed an earlier sibling from the list.
  useLayoutEffect(() => {
    const form = formRef.current;
    if (!form?.contains(document.activeElement)) return;
    const row = form.closest(ROW_SELECTOR);
    if (row === null) return;
    const list = row.closest(`[${LIST_ATTRIBUTE}]`);
    if (list !== null) ordinal.current = [...list.querySelectorAll(ROW_SELECTOR)].indexOf(row);
  });
  const latest = useRef({ landed, host, onAttach, onOtherRemoval });
  latest.current = { landed, host, onAttach, onOtherRemoval };
  const track = useCallback((form: HTMLFormElement | null) => {
    formRef.current = form;
    if (form === null) return;
    latest.current.onAttach?.(form);
    return () => {
      const { landed, host, onOtherRemoval } = latest.current;
      if (landed() && (host?.canLand(form) ?? true)) {
        landAfterOwnSend(form, ordinal.current);
      } else {
        onOtherRemoval?.(form);
      }
      formRef.current = null;
      ordinal.current = undefined;
    };
  }, []);
  return [formRef, track] as const;
}
