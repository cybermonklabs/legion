import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import {
  type Context,
  type RefObject,
  useContext,
  useInsertionEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";

import { useReadBound } from "../../api/read-bound";
import { useHeldSendOutcomes, useHeldSendsUnder } from "../../features/conversation/held-sends";
import { type AskPress, useInboxWrites } from "../../features/inbox/ask-writes";
import {
  INBOX_PANE_SELECTOR,
  INBOX_THREAD_SEND,
  inboxThreadSentBy,
  ROW_ATTRIBUTE,
  ROW_SELECTOR,
} from "../../features/inbox/inbox-row";
import { inboxRowOf } from "../../features/inbox/list-row";
import {
  AskAnswerWritesContext,
  AskClarificationWritesContext,
  AskDeclineWritesContext,
  AskReplyWritesContext,
  type OutstandingAnswerWrites,
} from "../../features/inbox/outstanding-answers";
import { type InboxOwnSend, InboxOwnSendContext } from "../../features/inbox/send-form-landing";
import type { WritePress } from "../focus-place";
import type { ListRow, PlacedRow } from "./selection-place";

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

export function useDrawnThroughOwnAnswer<T>(
  askId: string,
  value: T,
  sameDrawing: (drawn: T, next: T) => boolean
): T {
  const held = useInboxSendHold(AskAnswerWritesContext, "answer", askId)?.pending === true;
  const [drawn, setDrawn] = useState({ askId, value });
  const sameAsk = drawn.askId === askId;
  if ((!held || !sameAsk) && !(sameAsk && sameDrawing(drawn.value, value))) {
    setDrawn({ askId, value });
  }
  return held && sameAsk ? drawn.value : value;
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

export function useInboxOwnSend<Row extends ListRow>({
  idOf,
  inInbox,
  presented,
  readsAdopted,
  release,
  retained,
  shownId,
  threads,
  viewStop,
}: {
  idOf: (row: Row) => string;
  inInbox: (id: string) => boolean;
  presented: RefObject<readonly PlacedRow<Row>[]>;
  readsAdopted: boolean;
  release: () => void;
  retained: () => Row | undefined;
  shownId: string | undefined;
  threads: readonly Row[];
  viewStop: () => HTMLElement | null;
}) {
  const pendingAsks = useRef(
    new Map<string, { ask: AskSendMark; rows: readonly string[]; takesRow: boolean }>()
  );
  const sentHere = useRef(new Map<string, SendMark>());
  const refusedHere = useRef(new Set<string>());
  const heldPastRead = useRef(new Set<string>());
  const reviewedHere = useRef(new Set<string>());
  const composerSends = useHeldSendsUnder([INBOX_THREAD_SEND]);
  /** Which commit of the list's this is, counted as each commit begins: a mark settled after one
   *  commit is dropped at a later one (`afterSelection`). */
  const commits = useRef(0);
  useInsertionEffect(() => {
    commits.current += 1;
  });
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
      mark.settledAt = commits.current;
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
  const held = (row: Row): boolean => {
    const id = idOf(row);
    const inbox = inboxRowOf(row);
    const askId =
      inbox === undefined
        ? undefined
        : inbox.kind === "ask"
          ? inbox.ask.id
          : inbox.kind === "answered"
            ? inbox.answered.id
            : inbox.thread.kind === "ask"
              ? inbox.thread.thread_id
              : undefined;
    if (askId !== undefined && pendingAsks.current.has(askId)) return true;
    const send =
      inbox?.kind === "thread" && inbox.thread.kind !== "ask" ? activeComposer(id) : undefined;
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
    const askThread = (row: Row | undefined) => {
      const inbox = inboxRowOf(row);
      return (
        inbox?.kind === "thread" && inbox.thread.kind === "ask" && inbox.thread.thread_id === id
      );
    };
    const subjectRow = inboxRowOf(subject);
    if (
      (subjectRow?.kind === "ask" && subjectRow.ask.id === id) ||
      presented.current.some(({ row }) => idOf(row) === id)
    ) {
      rows.push(id);
    }
    if (askThread(subject) || threads.some(askThread)) rows.push(askReplyRow(id));
    const answered = (row: Row | undefined) => {
      const inbox = inboxRowOf(row);
      return inbox?.kind === "answered" && inbox.answered.id === id;
    };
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
    const matches = (row: Row | undefined) => {
      const inbox = inboxRowOf(row);
      return (
        inbox?.kind === "thread" && inbox.thread.kind !== "ask" && inbox.thread.thread_id === id
      );
    };
    const row = matches(subject)
      ? subject
      : (threads.find(matches) ?? presented.current.find(({ row }) => matches(row))?.row);
    if (row === undefined) return;
    markSent(idOf(row), readBack, false, undefined, outcome.send.focus ?? null);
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
        settledAt: commits.current,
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
    reviewLanded: (id: string): boolean => reviewedHere.current.has(id),
    forgetReviewsOutside: (drawn: ReadonlySet<string>) => {
      for (const id of reviewedHere.current) {
        if (!drawn.has(id)) reviewedHere.current.delete(id);
      }
    },
    contextFor: (subject: Row | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : idOf(subject);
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
        if (
          mark.settledAt !== undefined &&
          mark.settledAt < commits.current &&
          !keepsSend(id, mark)
        ) {
          sentHere.current.delete(id);
        }
      }
    },
  };
}

export type OwnSendHold<Row extends ListRow> = ReturnType<typeof useInboxOwnSend<Row>>;
