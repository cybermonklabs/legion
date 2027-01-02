import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import { type RefObject, useLayoutEffect, useRef } from "react";

import type { WritePress } from "../focus-place";
import { ROW_ATTRIBUTE, ROW_SELECTOR } from "./list-types";
import type { ListRow, PlacedRow } from "./selection-place";

export interface SendPress {
  readonly ask: { readonly id: string };
}

export interface AskWritesRead {
  readonly of: (askId: string) => {
    readonly isError: boolean;
    readonly isPending: boolean;
    readonly order?: number | undefined;
    readonly variables?: SendPress | undefined;
  };
}

export interface ComposerSend {
  readonly focus?: WritePress | null | undefined;
  readonly mutationKey: readonly unknown[];
  readonly status: string;
}

export interface ComposerOutcome {
  readonly kind: string;
  readonly readBack?: Promise<void> | undefined;
  readonly send: ComposerSend;
}

export interface RowSend {
  readonly id: string;
  readonly kind: "answered" | "ask" | "ask-thread" | "composer";
}

export interface SendHoldInput<Row> {
  readonly askWrites: readonly AskWritesRead[];
  readonly composerSends: readonly ComposerSend[];
  readonly sendOf: (row: Row) => RowSend | undefined;
  readonly threadOfSend: (key: readonly unknown[]) => string | undefined;
}

export interface OwnSendHost {
  readonly canLand: (form: HTMLFormElement) => boolean;
  readonly settling: (press: SendPress) => boolean;
  readonly onAskSendStart: (press: SendPress, takesRow: boolean) => void;
  readonly onAskSendRefused: (press: SendPress) => void;
  readonly onAskSendLanded: (press: SendPress, readBack: Promise<void>) => void;
  readonly onAskSendHandedOn: (press: SendPress) => void;
  readonly composerHold: (thread: string) => WritePress | undefined;
  readonly viewStop: () => HTMLElement | null;
}

interface AskSendMark {
  readonly id: string;
  readonly press: SendPress | undefined;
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
  renders,
  retained,
  sendHold: { askWrites, composerSends, sendOf: rowSendOf, threadOfSend },
  shownId,
  threads,
  viewStop,
}: {
  idOf: (row: Row) => string;
  inInbox: (id: string) => boolean;
  presented: RefObject<readonly PlacedRow<Row>[]>;
  readsAdopted: boolean;
  release: () => void;
  renders: RefObject<number>;
  retained: () => Row | undefined;
  sendHold: SendHoldInput<Row>;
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
  const thisRender = renders.current;
  const renderedHost = useRef<OwnSendHost | null>(null);
  const committedHost = useRef<OwnSendHost | null>(null);
  useLayoutEffect(() => {
    committedHost.current = renderedHost.current;
  });
  const keptHost = useRef<{ readonly host: OwnSendHost; readonly state: string } | null>(null);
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
  const markAsk = (id: string, press?: SendPress): AskSendMark => {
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
      const thread = threadOfSend(send.mutationKey);
      return thread !== undefined && composerRows(thread).includes(id);
    });
  const landed = (id: string): boolean => {
    const mark = sentHere.current.get(id);
    if (mark?.settledAt === undefined || activeComposer(id) !== undefined) return false;
    return noNewerPress(mark.ask);
  };
  const held = (row: Row): boolean => {
    const id = idOf(row);
    const rowSend = rowSendOf(row);
    const askId = rowSend === undefined || rowSend.kind === "composer" ? undefined : rowSend.id;
    if (askId !== undefined && pendingAsks.current.has(askId)) return true;
    const send = rowSend?.kind === "composer" ? activeComposer(id) : undefined;
    if (send !== undefined) return send.status !== "refused";
    const mark = sentHere.current.get(id);
    return mark !== undefined && (mark.settledAt === undefined || !readsAdopted);
  };

  const sends = (row: Row | undefined, kind: RowSend["kind"], id: string): boolean => {
    const rowSend = row === undefined ? undefined : rowSendOf(row);
    return rowSend?.kind === kind && rowSend.id === id;
  };
  const onAskSendStart = (press: SendPress, takesRow: boolean) => {
    const { id } = press.ask;
    refusedHere.current.delete(id);
    refusedHere.current.delete(askReplyRow(id));
    const subject = retained();
    const rows: string[] = [];
    const askThread = (row: Row | undefined) => sends(row, "ask-thread", id);
    if (sends(subject, "ask", id) || presented.current.some(({ row }) => idOf(row) === id)) {
      rows.push(id);
    }
    if (askThread(subject) || threads.some(askThread)) rows.push(askReplyRow(id));
    const answered = (row: Row | undefined) => sends(row, "answered", id);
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
    press: SendPress,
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
  const onAskSendRefused = (press: SendPress) =>
    endAskSend(press, (row) => refusedHere.current.add(row));
  const onAskSendLanded = (press: SendPress, readBack: Promise<void>) =>
    endAskSend(press, (row, pending) => markSent(row, readBack, pending.takesRow, pending.ask));
  const onAskSendHandedOn = (press: SendPress) => {
    reviewedHere.current.add(press.ask.id);
    endAskSend(press, (row) => reviewedHere.current.add(row));
    release();
  };

  const onComposerOutcome = (outcome: ComposerOutcome) => {
    const id = threadOfSend(outcome.send.mutationKey);
    if (id === undefined) return;
    for (const row of composerRows(id)) heldPastRead.current.delete(row);
    if (outcome.kind !== "landed" || outcome.readBack === undefined) return;
    const { readBack } = outcome;
    const subject = retained();
    const matches = (row: Row | undefined) => sends(row, "composer", id);
    const row = matches(subject)
      ? subject
      : (threads.find(matches) ?? presented.current.find(({ row }) => matches(row))?.row);
    if (row === undefined) return;
    markSent(idOf(row), readBack, false, undefined, outcome.send.focus ?? null);
    release();
  };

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
  const formLands = (id: string): boolean => {
    const ask = sentHere.current.get(id)?.ask;
    const threadAnswered = id !== askOfRow(id) && ask !== undefined && ask.press === undefined;
    return leaving(id) && !threadAnswered;
  };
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
    isRowOfAsk: (row: string | undefined, id: string): boolean =>
      row === id || row === askReplyRow(id),
    markOtherAnswer: (id: string) => {
      for (const row of [id, askReplyRow(id)]) {
        sentHere.current.set(row, {
          ask: markAsk(id),
          settledAt: renders.current,
          takesRow: true,
        });
      }
      release();
    },
    held,
    landed,
    onComposerOutcome,
    hasNewerPress: (id: string): boolean => {
      const askId = askOfRow(id);
      return !noNewerPress(pendingAsks.current.get(askId)?.ask ?? sentHere.current.get(id)?.ask);
    },
    leaving,
    formLands,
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
    contextFor: (subject: Row | undefined): OwnSendHost => {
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
      const rendered = () => renderedHost.current as OwnSendHost;
      const committed = () => (committedHost.current ?? renderedHost.current) as OwnSendHost;
      const host: OwnSendHost = {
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

export type OwnSendHold<Row extends ListRow> = ReturnType<typeof useInboxOwnSend<Row>>;
