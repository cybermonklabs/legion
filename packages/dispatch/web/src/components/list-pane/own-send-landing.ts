import { INBOX_THREAD_KINDS } from "@legion/contracts/dispatch-api-constants";
import {
  type Context,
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
import type { DrawnRecords } from "./drawn-records";
import {
  type AskSendMark,
  changedMarks,
  NO_MARKS,
  newerMarks,
  type OwnMarks,
  type PendingAskSend,
  type SendMark,
  withPastRead,
} from "./own-marks";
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

function composerRows(thread: string): readonly string[] {
  return INBOX_THREAD_KINDS.map((kind) => `${kind}:${thread}`);
}

function askReplyRow(askId: string): string {
  return `reply:${askId}`;
}

function askOfRow(id: string): string {
  return id.startsWith("reply:") ? id.slice("reply:".length) : id;
}

function withoutAll<T>(values: ReadonlySet<T>, gone: Iterable<T>): ReadonlySet<T> {
  const left = new Set(values);
  for (const value of gone) left.delete(value);
  return left.size === values.size ? values : left;
}

/** What the reader's own sends say of a row, read against one record of the marks. */
export interface OwnSendFace<Row extends ListRow> {
  readonly askSendRefused: (id: string) => boolean;
  readonly hasNewerPress: (id: string) => boolean;
  readonly held: (row: Row) => boolean;
  readonly landed: (id: string) => boolean;
  readonly leaving: (id: string) => boolean;
  readonly replyOut: (id: string) => boolean;
  readonly reviewLanded: (id: string) => boolean;
  readonly tookRow: (id: string) => boolean;
}

export function useInboxOwnSend<Row extends ListRow>({
  drawn,
  idOf,
  inInbox,
  presented,
  readsAdopted,
  records,
  release,
  retained,
  shownId,
  threads,
  viewStop,
}: {
  /** The marks in the list's record as this render reads it (`useDrawnRecord`). */
  drawn: OwnMarks;
  idOf: (row: Row) => string;
  inInbox: (id: string) => boolean;
  presented: () => readonly PlacedRow<Row>[];
  readsAdopted: boolean;
  /** The list's record, which holds the marks as the last change left them. */
  records: DrawnRecords<Row>;
  release: () => void;
  retained: () => Row | undefined;
  shownId: string | undefined;
  threads: readonly Row[];
  viewStop: () => HTMLElement | null;
}) {
  /** The marks as the last press's or write's change left them: what this list renders next. A
   *  change a commit makes - a settled send dropped, a review forgotten, a row kept past a read -
   *  reaches render through the list's record instead (`drawn`), and render reads whichever of
   *  the two is newer. */
  const [changed, setChanged] = useState(NO_MARKS);
  const marks = newerMarks(changed, drawn);
  /** The marks now, for the effects and handlers: the record holds every change, a press's or a
   *  commit's, as it is made. */
  const latest = (): OwnMarks => records.committed().own;
  /** A press's or a write's change of the marks: written into the record at once, for the
   *  effects and handlers after it, and set for the render it asks for. */
  const change = (next: OwnMarks): void => {
    records.commit({ own: next });
    setChanged(next);
  };
  /** A commit's change of the marks: the record's alone, which the list's next render reads. */
  const commitChange = (next: OwnMarks): void => {
    records.commit({ own: next });
  };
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
  const activeComposer = (id: string) =>
    composerSends.find((send) => {
      const thread = inboxThreadSentBy(send.mutationKey);
      return thread !== undefined && composerRows(thread).includes(id);
    });

  /** What the sends say of a row under the marks `at`. */
  const readOf = (at: OwnMarks) => {
    const landed = (id: string): boolean => {
      const mark = at.sent.get(id);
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
      if (askId !== undefined && at.pending.has(askId)) return true;
      const send =
        inbox?.kind === "thread" && inbox.thread.kind !== "ask" ? activeComposer(id) : undefined;
      if (send !== undefined) return send.status !== "refused";
      const mark = at.sent.get(id);
      return mark !== undefined && (mark.settledAt === undefined || !readsAdopted);
    };
    const ownSendOut = (id: string): boolean | undefined => {
      const pending = at.pending.get(askOfRow(id));
      if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) return true;
      const composer = activeComposer(id);
      return composer === undefined ? undefined : composer.status !== "refused";
    };
    const sendOf = (id: string): { readonly leaving: boolean; readonly took: boolean } => {
      const shown = !at.pastRead.has(id) && shownId === id;
      const pending = at.pending.get(askOfRow(id));
      if (pending?.rows.includes(id) === true && noNewerPress(pending.ask)) {
        return { leaving: shown, took: shown && pending.takesRow };
      }
      const composer = activeComposer(id);
      if (composer !== undefined) {
        return { leaving: shown && composer.status !== "refused", took: false };
      }
      const mark = at.sent.get(id);
      const marked = mark !== undefined && noNewerPress(mark.ask);
      return { leaving: marked, took: marked && mark?.takesRow === true };
    };
    const replyOut = (id: string): boolean => {
      const pending = at.pending.get(askOfRow(id));
      if (pending?.rows.includes(id) === true && noNewerPress(pending.ask))
        return !pending.takesRow;
      const composer = activeComposer(id);
      return composer !== undefined && composer.status !== "refused";
    };
    const composerLanded = (id: string): boolean => {
      const mark = at.sent.get(id);
      return mark !== undefined && mark.ask === undefined;
    };
    const face: OwnSendFace<Row> = {
      askSendRefused: (id) => at.refused.has(id),
      hasNewerPress: (id) =>
        !noNewerPress(at.pending.get(askOfRow(id))?.ask ?? at.sent.get(id)?.ask),
      held,
      landed,
      leaving: (id) => sendOf(id).leaving,
      replyOut,
      reviewLanded: (id) => at.reviewed.has(id),
      tookRow: (id) => sendOf(id).took,
    };
    return {
      canLand: (id: string): boolean => {
        const send = sendOf(id);
        return send.took || (send.leaving && inInbox(id) && composerLanded(id));
      },
      composerHold: (thread: string): WritePress | undefined => {
        for (const id of composerRows(thread)) {
          const mark = at.sent.get(id);
          if (mark?.press !== undefined && keepsSend(id, mark)) return mark.press;
        }
        return undefined;
      },
      face,
      ownSendOut,
      settling: (press: AskPress): boolean => {
        if (at.pending.get(press.ask.id)?.ask.press === press) return true;
        for (const [id, mark] of at.sent) {
          if (mark.ask?.press === press && keepsSend(id, mark)) return true;
        }
        return false;
      },
    };
  };
  const drawnRead = readOf(marks);
  /** What the sends say now, for the effects, the handlers and the anchor's reads at a commit. */
  const now: OwnSendFace<Row> = {
    askSendRefused: (id) => readOf(latest()).face.askSendRefused(id),
    hasNewerPress: (id) => readOf(latest()).face.hasNewerPress(id),
    held: (row) => readOf(latest()).face.held(row),
    landed: (id) => readOf(latest()).face.landed(id),
    leaving: (id) => readOf(latest()).face.leaving(id),
    replyOut: (id) => readOf(latest()).face.replyOut(id),
    reviewLanded: (id) => readOf(latest()).face.reviewLanded(id),
    tookRow: (id) => readOf(latest()).face.tookRow(id),
  };

  const markSent = (
    id: string,
    readBack: Promise<void>,
    takesRow: boolean,
    ask?: AskSendMark,
    press?: WritePress
  ) => {
    const mark: SendMark = { ask, press, settledAt: undefined, takesRow };
    const before = latest();
    change(changedMarks(before, { sent: new Map(before.sent).set(id, mark) }));
    const settled = () => {
      const at = latest();
      if (at.sent.get(id) !== mark) return;
      change(
        changedMarks(at, {
          sent: new Map(at.sent).set(id, { ...mark, settledAt: commits.current }),
        })
      );
      release();
    };
    void readBack.then(settled, settled);
  };

  const onAskSendStart = (press: AskPress, takesRow: boolean) => {
    const { id } = press.ask;
    const before = latest();
    const refused = withoutAll(before.refused, [id, askReplyRow(id)]);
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
      presented().some(({ row }) => idOf(row) === id)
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
      presented().some(({ row }) => answered(row))
    ) {
      if (!rows.includes(id)) rows.push(id);
      const reply = askReplyRow(id);
      if (!rows.includes(reply)) rows.push(reply);
    }
    if (rows.length === 0) {
      if (refused !== before.refused) change(changedMarks(before, { refused }));
      return;
    }
    const sent = new Map(before.sent);
    for (const row of rows) sent.delete(row);
    change(
      changedMarks(before, {
        pastRead: withoutAll(before.pastRead, [...(before.pending.get(id)?.rows ?? []), ...rows]),
        pending: new Map(before.pending).set(id, { ask: markAsk(id, press), rows, takesRow }),
        refused,
        reviewed: withoutAll(before.reviewed, rows),
        sent,
      })
    );
  };
  const endAskSend = (press: AskPress, settle: (row: string, pending: PendingAskSend) => void) => {
    const before = latest();
    const pending = before.pending.get(press.ask.id);
    if (pending?.ask.press !== press) return;
    const left = new Map(before.pending);
    left.delete(press.ask.id);
    change(
      changedMarks(before, { pastRead: withoutAll(before.pastRead, pending.rows), pending: left })
    );
    for (const row of pending.rows) settle(row, pending);
    release();
  };
  const addRefused = (row: string) => {
    const before = latest();
    change(changedMarks(before, { refused: new Set(before.refused).add(row) }));
  };
  const addReviewed = (row: string) => {
    const before = latest();
    change(changedMarks(before, { reviewed: new Set(before.reviewed).add(row) }));
  };
  const onAskSendRefused = (press: AskPress) => endAskSend(press, addRefused);
  const onAskSendLanded = (press: AskPress, readBack: Promise<void>) =>
    endAskSend(press, (row, pending) => markSent(row, readBack, pending.takesRow, pending.ask));
  const onAskSendHandedOn = (press: AskPress) => {
    addReviewed(press.ask.id);
    endAskSend(press, addReviewed);
    release();
  };

  useHeldSendOutcomes((outcome) => {
    const id = inboxThreadSentBy(outcome.send.mutationKey);
    if (id === undefined) return;
    const before = latest();
    const pastRead = withoutAll(before.pastRead, composerRows(id));
    if (pastRead !== before.pastRead) change(changedMarks(before, { pastRead }));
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
      : (threads.find(matches) ?? presented().find(({ row }) => matches(row))?.row);
    if (row === undefined) return;
    markSent(idOf(row), readBack, false, undefined, outcome.send.focus ?? null);
    release();
  });

  return {
    ...now,
    /** What the sends say of a row as this render draws the list, before its hold of rows. */
    drawn: drawnRead.face,
    /** Whether the hold keeps the row with this id past a read that left it out, were the read
     *  to leave it out: its own send is out (`withPastRead`). */
    keepsPastRead: (id: string): boolean => drawnRead.ownSendOut(id) === true,
    /** What the sends say of a row as this render draws the list, once its hold has kept the rows
     *  `pastRead` past the read; the commit that draws it writes them into the record. */
    afterHold: (pastRead: readonly string[]): OwnSendFace<Row> =>
      readOf(withPastRead(marks, pastRead)).face,
    markOtherAnswer: (id: string) => {
      const before = latest();
      change(
        changedMarks(before, {
          sent: new Map(before.sent).set(id, {
            ask: markAsk(id),
            settledAt: commits.current,
            takesRow: true,
          }),
        })
      );
      release();
    },
    forgetReviewsOutside: (drawnIds: ReadonlySet<string>) => {
      const before = latest();
      const reviewed = withoutAll(
        before.reviewed,
        [...before.reviewed].filter((id) => !drawnIds.has(id))
      );
      if (reviewed !== before.reviewed) commitChange(changedMarks(before, { reviewed }));
    },
    contextFor: (subject: Row | undefined): InboxOwnSend => {
      const paneId = subject === undefined ? undefined : idOf(subject);
      renderedHost.current = {
        canLand: (form) => {
          const id = form.closest(ROW_SELECTOR)?.getAttribute(ROW_ATTRIBUTE) ?? paneId;
          return id !== undefined && readOf(latest()).canLand(id);
        },
        settling: drawnRead.settling,
        onAskSendStart,
        onAskSendRefused,
        onAskSendLanded,
        onAskSendHandedOn,
        composerHold: drawnRead.composerHold,
        viewStop,
      };
      const pending = [...marks.pending].map(
        ([askId, { ask }]) => `${askId}:${objectId(ask.press)}`
      );
      const sent = [...marks.sent].map(
        ([id, mark]) =>
          `${id}:${objectId(mark)}:${mark.settledAt ?? "-"}:${keepsSend(id, mark) ? 1 : 0}`
      );
      const reviews = [...marks.reviewed];
      const state = [paneId ?? "", ...pending, "|", ...sent, "|", ...reviews].join(" ");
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
      const before = latest();
      const count = commits.current;
      const gone = [...before.sent].filter(
        ([id, mark]) =>
          mark.settledAt !== undefined && mark.settledAt < count && !keepsSend(id, mark)
      );
      if (gone.length === 0) return;
      const sent = new Map(before.sent);
      for (const [id] of gone) sent.delete(id);
      commitChange(changedMarks(before, { sent }));
    },
  };
}

export type OwnSendHold<Row extends ListRow> = ReturnType<typeof useInboxOwnSend<Row>>;
