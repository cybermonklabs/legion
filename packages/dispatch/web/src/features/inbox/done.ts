import {
  type DispatchFeedbackSources,
  feedbackActor,
} from "../../../../../../skills/owner-proxy/scripts/lib/dispatch-feedback-act";
import type { ActorAct, MyAnswerRow, MyAnswerToken, MyReplyRow } from "../../api/types";
import { compareTimestamps } from "../../lib/timestamps";
import type { InboxAnsweredBy } from "../refs/routes";
import { DONE_WORDS } from "./done-words";
import { type AnsweredAsk, type InboxListRow, rowId, rowLastActivityAt } from "./list-row";

export const REQUEST_CHANGES = "Request changes";

function orderId(row: InboxListRow): string {
  if (row.kind === "thread") return row.thread.thread_id;
  return row.kind === "answered" ? row.answered.id : row.ask.id;
}

export type DoneRead = "answers" | "dismissed";

export interface DoneRows {
  readonly behind: DoneRead | undefined;
  readonly rows: readonly InboxListRow[];
}

export function newestAnswer(entries: readonly MyAnswerRow[]): MyAnswerRow | undefined {
  return entries.find((entry) => entry.kind === "answer");
}

export function answerAgent(entry: MyAnswerRow | undefined): MyAnswerToken | undefined {
  const act = entry?.answer?.act;
  const token = entry?.through_token;
  if (act == null) return token ?? undefined;
  return {
    scopes: act.scopes ?? token?.scopes ?? null,
    session: act.session ?? token?.session,
    token_name: act.token_name ?? token?.token_name,
  };
}

export function answeredBy(answered: AnsweredAsk): "agent" | "you" | undefined {
  const answer = newestAnswer(answered.entries);
  if (answer === undefined) return undefined;
  return answerAgent(answer) === undefined ? "you" : "agent";
}

export function answerSources(entry: MyAnswerRow): readonly InboxAnsweredBy[] {
  return actSources(entry.kind === "answer" ? entry.answer?.act : undefined);
}

export function dismissalSources(thread: MyReplyRow | undefined): readonly InboxAnsweredBy[] {
  return actSources(thread?.dismissal?.act);
}

function actSources(act: ActorAct | null | undefined): readonly InboxAnsweredBy[] {
  if (act == null) return [];
  const sources: InboxAnsweredBy[] = [];
  if (act.session_proven === true && act.session) sources.push(`session:${act.session}`);
  if (act.token_id) sources.push(`token:${act.token_id}`);
  return sources;
}

function dismissalChoices(thread: MyReplyRow | undefined): readonly InboxAnsweredBy[] {
  const dismissal = thread?.dismissal;
  if (dismissal == null) return [];
  return dismissal.act == null ? ["you"] : ["agent", ...dismissalSources(thread)];
}

export function doneActorChoices(
  row: InboxListRow,
  proxySources?: DispatchFeedbackSources
): readonly InboxAnsweredBy[] {
  if (row.kind === "ask") return [];
  const thread = row.kind === "thread" ? row.thread : row.answered.thread;
  const sources = [...dismissalChoices(thread)];
  const dismissal = thread?.dismissal;
  if (
    proxySources !== undefined &&
    dismissal?.event_id !== undefined &&
    feedbackActor(proxySources.owner, dismissal.act ?? null, proxySources, {
      eventId: dismissal.event_id,
    }) === "proxy"
  ) {
    sources.push("proxy");
  }
  if (row.kind === "thread") return sources;
  const by = answeredBy(row.answered);
  if (by !== undefined) sources.push(by);
  for (const entry of row.answered.entries) {
    sources.push(...answerSources(entry));
    if (
      proxySources !== undefined &&
      entry.kind === "answer" &&
      entry.event_id !== undefined &&
      feedbackActor(entry.answer?.user, entry.answer?.act ?? null, proxySources, {
        eventId: entry.event_id,
      }) === "proxy"
    ) {
      sources.push("proxy");
    }
  }
  return sources;
}

export function inAnsweredByFilter(
  row: InboxListRow,
  chosen: readonly InboxAnsweredBy[] | undefined,
  proxySources?: DispatchFeedbackSources
): boolean {
  if (chosen === undefined || chosen.length === 0) return true;
  return doneActorChoices(row, proxySources).some((source) => chosen.includes(source));
}

export function handledWord(answered: AnsweredAsk): string {
  const words = DONE_WORDS.handled;
  const [newest] = answered.entries;
  const dismissedAt = answered.thread?.dismissed_at;
  if (
    dismissedAt !== undefined &&
    dismissedAt !== null &&
    compareTimestamps(dismissedAt, newest.at) > 0
  ) {
    return words.dismissed;
  }
  if (newest.kind === "reply") return words.replied;
  if (newest.ask_kind === "approval") {
    return (newest.answer?.selected ?? []).includes(REQUEST_CHANGES)
      ? words.changes
      : words.approved;
  }
  const changedHere =
    answered.keptAt !== undefined && compareTimestamps(newest.at, answered.keptAt) > 0;
  return changedHere || answered.entries.slice(1).some((earlier) => earlier.kind === "answer")
    ? words.changed
    : words.answered;
}

export function unchangeableReason(entry: MyAnswerRow): string | undefined {
  const words = DONE_WORDS.unchangeable;
  if (entry.ask_kind === "approval" && answerAgent(entry) === undefined) return words.approval;
  if (entry.ask_state === "resolved") return words.closed;
  if (entry.ask_state !== "answered") return words.reopened;
  if (!entry.current) return words.changed;
  return undefined;
}

function newer(left: string, right: string): string {
  return compareTimestamps(left, right) >= 0 ? left : right;
}

export function doneRows({
  answers,
  dismissed,
  keptAt,
  more,
}: {
  answers: readonly MyAnswerRow[];
  dismissed: readonly MyReplyRow[];
  keptAt: ReadonlyMap<string, string>;
  more: { readonly answers: boolean; readonly dismissed: boolean };
}): DoneRows {
  const grouped = new Map<string, MyAnswerRow[]>();
  for (const entry of answers) {
    const entries = grouped.get(entry.ask_id);
    if (entries === undefined) grouped.set(entry.ask_id, [entry]);
    else entries.push(entry);
  }
  const threadOfAsk = new Map<string, MyReplyRow>();
  const rows: InboxListRow[] = [];
  for (const thread of dismissed) {
    if (thread.kind === "ask" && grouped.has(thread.thread_id)) {
      threadOfAsk.set(thread.thread_id, thread);
    } else {
      rows.push({ kind: "thread", thread });
    }
  }
  for (const [id, [newest, ...rest]] of grouped) {
    if (newest === undefined) continue;
    const thread = threadOfAsk.get(id);
    const dismissedAt = thread?.dismissed_at;
    rows.push({
      answered: {
        entries: [newest, ...rest],
        handledAt:
          dismissedAt === undefined || dismissedAt === null
            ? newest.at
            : newer(newest.at, dismissedAt),
        id,
        keptAt: keptAt.get(id),
        thread,
      },
      kind: "answered",
    });
  }
  const actedAt = (row: InboxListRow): string =>
    row.kind === "thread"
      ? (row.thread.dismissed_at ?? row.thread.reply.created_at)
      : rowLastActivityAt(row);
  const placedAt = (row: InboxListRow): string =>
    (row.kind === "answered" ? row.answered.keptAt : undefined) ?? actedAt(row);
  const bounds: { at: string; read: DoneRead }[] = [];
  const oldestDismissed = dismissed.at(-1);
  if (more.dismissed && oldestDismissed !== undefined) {
    bounds.push({
      at: oldestDismissed.dismissed_at ?? oldestDismissed.reply.created_at,
      read: "dismissed",
    });
  }
  const oldestAnswer = answers.at(-1);
  if (more.answers && oldestAnswer !== undefined) {
    bounds.push({ at: oldestAnswer.at, read: "answers" });
  }
  const bound = bounds.reduce<{ at: string; read: DoneRead } | undefined>(
    (kept, next) => (kept === undefined || newer(next.at, kept.at) === next.at ? next : kept),
    undefined
  );
  const drawn = rows
    .filter((row) => bound === undefined || compareTimestamps(actedAt(row), bound.at) >= 0)
    .sort((left, right) => {
      const byTime = compareTimestamps(placedAt(right), placedAt(left));
      if (byTime !== 0) return byTime;
      const leftId = orderId(left);
      const rightId = orderId(right);
      if (leftId !== rightId) return leftId < rightId ? 1 : -1;
      const leftRow = rowId(left);
      const rightRow = rowId(right);
      return leftRow < rightRow ? 1 : leftRow > rightRow ? -1 : 0;
    });
  return {
    behind: bound?.read ?? (more.dismissed ? "dismissed" : more.answers ? "answers" : undefined),
    rows: drawn,
  };
}
