import { later, type Session, type SessionEvent, type Turn, update } from "./session-state";

const MOST_IN_A_ROW = 64;
const STEP_MS = 60_000 / 24;

export type CallKind = "list" | "mail" | "receipt" | "refuse";

export interface CallBound {
  readonly spentTo: Readonly<Partial<Record<CallKind, number>>>;
  readonly through: ReadonlySet<string>;
  readonly isTold?: true;
}

export const NEW_BOUND: CallBound = { spentTo: {}, through: new Set() };

export function bounded(turn: Turn, kind: CallKind, call: (turn: Turn) => void): void {
  const next: Turn = { ...turn, acts: [], due: [] };
  call(next);
  const { bound, calls, end } = turn.state;
  const isSent = next.state.calls > calls;
  const { [kind]: spentTo = -Infinity } = bound.spentTo;
  const until = spentTo - (MOST_IN_A_ROW - 1) * STEP_MS;
  if (isSent && end === undefined && until > turn.now) {
    later(turn, until);
    if (bound.isTold) return;
    update(turn, { bound: { ...bound, isTold: true } });
    const what = "the service's answers settle nothing, and calls go slower";
    turn.acts.push({ kind: "line", what, since: turn.now });
    return;
  }
  turn.state = next.state;
  turn.acts.push(...next.acts);
  turn.due.push(...next.due);
  if (isSent) spend(turn, kind, Math.max(spentTo, turn.now) + STEP_MS);
}

function spend(turn: Turn, kind: CallKind, to: number): void {
  const { bound } = turn.state;
  update(turn, { bound: { ...bound, spentTo: { ...bound.spentTo, [kind]: to } } });
}

export function settle(turn: Turn, before: Session, event: SessionEvent): void {
  if (turn.state.version !== before.version) {
    update(turn, { bound: NEW_BOUND });
    return;
  }
  const { through } = turn.state.bound;
  const found = settled(before, turn.state, event).filter(({ what }) => !through.has(what));
  const own = event.kind === "answer" ? ownWishes(before, turn.state) : [];
  const paced = event.kind === "answer" ? pacedBy(before, event) : [];
  for (const kind of new Set([...found.map((one) => one.kind), ...paced])) {
    const spentTo = turn.state.bound.spentTo[kind];
    if (spentTo !== undefined) spend(turn, kind, spentTo - STEP_MS);
  }
  if (found.length + own.length === 0) return;
  const { bound } = turn.state;
  const all = new Set([...through, ...found.map(({ what }) => what), ...own]);
  update(turn, { bound: { ...bound, through: all } });
}

interface Settled {
  readonly kind: CallKind;
  readonly what: string;
}

type Answer = Extract<SessionEvent, { kind: "answer" }>;

function pacedBy(before: Session, { call, answer }: Answer): readonly CallKind[] {
  if (!("refusal" in answer) || answer.refusal.retry_after_ms === undefined) return [];
  return before.attempts.flatMap((attempt) =>
    attempt.call === call && attempt.kind !== "end" ? [attempt.kind] : []
  );
}

const newsSince = (before: Session, { follows }: Session) =>
  follows.news.filter(({ id }) => id > before.follows.newsCount).map(({ news }) => news);

const ownWishes = (before: Session, after: Session): readonly string[] =>
  newsSince(before, after).flatMap(({ changes = [] }) => changes.map(({ id }) => `wish ${id}`));

function settled(before: Session, after: Session, event: SessionEvent): readonly Settled[] {
  switch (event.kind) {
    case "answer":
      return [
        ...newsSince(before, after).flatMap(({ answered }) =>
          answered.map((id): Settled => ({ kind: "list", what: `wish ${id}` }))
        ),
        ...[...before.refusals.pending.keys()]
          .filter((id) => !after.refusals.pending.has(id))
          .map((id): Settled => ({ kind: "refuse", what: `refused ${id}` })),
        ...shown(before, event),
      ];
    case "word":
      return event.word === "not-now"
        ? []
        : before.row.entries
            .filter(({ place }) => place.kind === "open" && place.call === event.call)
            .map(({ key }) => ({ kind: "receipt", what: `done ${key}` }));
    case "saved":
      return before.follows.news
        .filter(({ id }) => id === event.id)
        .flatMap(({ news: { gap } }) =>
          gap === undefined ? [] : [{ kind: "receipt", what: `done ${gap.gap_id}` }]
        );
    default:
      return [];
  }
}

function shown(before: Session, { call, answer }: Answer): readonly Settled[] {
  if (!("result" in answer) || !("copies" in answer.result)) return [];
  if (!before.attempts.some((attempt) => attempt.call === call)) return [];
  const { copies, gaps } = answer.result;
  return [...copies.map(({ message_id }) => message_id), ...gaps.map(({ gap_id }) => gap_id)].map(
    (id) => ({ kind: "mail", what: `shown ${id}` })
  );
}
