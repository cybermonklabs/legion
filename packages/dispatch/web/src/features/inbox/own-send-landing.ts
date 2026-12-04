import {
  createContext,
  type RefObject,
  useCallback,
  useContext,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import {
  causedByReader,
  focusableIn,
  focusLost,
  focusOwnStop,
  landFirstInSight,
} from "../../components/focus-place";
import { useHeldSendOutcomes, useHeldSendsUnder } from "../conversation/held-sends";
import { takesText } from "../shell/keymap";
import {
  INBOX_PANE_SELECTOR,
  INBOX_THREAD_SEND,
  inboxThreadSentBy,
  LIST_ATTRIBUTE,
  ROW_ATTRIBUTE,
  ROW_SELECTOR,
} from "./inbox-row";
import { type InboxListRow, rowId } from "./list-row";
import { type AskPress, outstandingAnswerPress } from "./outstanding-answers";
import type { PlacedRow } from "./pane-selection";

interface InboxOwnSend {
  readonly canLand: (form: HTMLFormElement) => boolean;
  readonly onAskSendStart: (press: AskPress) => void;
  readonly onAskSendRefused: (press: AskPress) => void;
  readonly onAskSendLanded: (press: AskPress, readBack: Promise<void>) => void;
  readonly column: { readonly land: () => void } | undefined;
}

export const InboxOwnSendContext = createContext<InboxOwnSend | null>(null);

/** Only an ask form inside the Inbox's own row or pane uses the Inbox read hold. */
export function useInboxAskForm() {
  const host = useContext(InboxOwnSendContext);
  const [inInbox, setInInbox] = useState(false);
  return {
    host,
    inInbox,
    // An Inbox host is known before the form's ref checks its DOM location.
    inboxForm: inInbox || host !== null,
    onAttach: (form: HTMLFormElement) =>
      setInInbox(form.closest(`${ROW_SELECTOR}, ${INBOX_PANE_SELECTOR}`) !== null),
  };
}

/** Answer and Reply both refresh the Inbox. Only the control that started a read shows its hold. */
export function askSendReadKey(action: "answer" | "reply", askId: string) {
  return ["inbox-ask-send", action, askId] as const;
}

interface SendMark {
  readonly askId?: string;
  readonly askPress?: AskPress;
  settledAt: number | undefined;
}

/** Keeps the Inbox's own writes by the row they can remove, even when their controls unmount. */
export function useInboxOwnSend({
  columns,
  inInbox,
  paneScroller,
  presented,
  readsAdopted,
  release,
  renders,
  retained,
  threads,
}: {
  columns: boolean;
  inInbox: (id: string) => boolean;
  paneScroller: () => HTMLElement | null;
  presented: RefObject<readonly PlacedRow[]>;
  readsAdopted: boolean;
  release: () => void;
  renders: RefObject<number>;
  retained: () => InboxListRow | undefined;
  threads: readonly InboxListRow[];
}) {
  const pendingAsks = useRef(new Map<string, { press: AskPress; rows: readonly string[] }>());
  const sentHere = useRef(new Map<string, SendMark>());
  const sendPaneLanding = useRef<string | undefined>(undefined);
  const composerSends = useHeldSendsUnder([INBOX_THREAD_SEND]);
  const thisRender = renders.current;

  const markSent = (id: string, readBack: Promise<void>, askPress?: AskPress) => {
    const mark: SendMark = { askId: askPress?.ask.id, askPress, settledAt: undefined };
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
    const outstanding = mark.askId === undefined ? undefined : outstandingAnswerPress(mark.askId);
    return outstanding === undefined || outstanding === mark.askPress;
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
        askPress: outstandingAnswerPress(id),
        settledAt: renders.current,
      });
      release();
    },
    held,
    landed,
    contextFor: (subject: InboxListRow | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : rowId(subject);
      return {
        canLand: (form) => {
          const id = form.closest(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE) ?? paneId;
          return id !== undefined && landed(id);
        },
        column:
          columns && paneId !== undefined
            ? {
                land: () => {
                  sendPaneLanding.current = paneId;
                },
              }
            : undefined,
        onAskSendStart,
        onAskSendRefused,
        onAskSendLanded,
      };
    },
    // Give the selection one commit to attribute the departed row to the write before dropping
    // its mark. The form may leave a commit before the next pane has its focus stop.
    afterSelection: (selectedId: string | undefined) => {
      for (const [id, mark] of sentHere.current) {
        if (
          mark.settledAt !== undefined &&
          mark.settledAt < thisRender &&
          (!inInbox(id) || readsAdopted)
        ) {
          sentHere.current.delete(id);
        }
      }
      const from = sendPaneLanding.current;
      if (from === undefined) return;
      if (!columns || !focusLost()) {
        sendPaneLanding.current = undefined;
        return;
      }
      const stop = paneScroller();
      if (selectedId !== from && stop !== null) {
        sendPaneLanding.current = undefined;
        focusOwnStop(stop);
      } else if (
        presented.current.length === 0 ||
        (selectedId === from && stop !== null && inInbox(from) && !landed(from))
      ) {
        sendPaneLanding.current = undefined;
      }
    },
  };
}

/** Use the list's old ordinal to find the row after the commit. For a column, let Inbox wait
 * for the replacement pane. A focus already placed elsewhere is never taken back. */
function landAfterOwnSend(
  form: HTMLElement,
  landInColumn: (() => void) | undefined,
  oldOrdinal: number | undefined
): void {
  const lost = document.activeElement;
  if (lost === null || !form.contains(lost) || !causedByReader(lost)) return;
  const row = form.closest(ROW_SELECTOR);
  const list = row?.closest<HTMLElement>(`[${LIST_ATTRIBUTE}]`);
  if (row === null || list == null) {
    if (form.closest(INBOX_PANE_SELECTOR) !== null) landInColumn?.();
    return;
  }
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
        landAfterOwnSend(form, host?.column?.land, ordinal.current);
      } else {
        onOtherRemoval?.(form);
      }
      formRef.current = null;
      ordinal.current = undefined;
    };
  }, []);
  return [formRef, track] as const;
}
