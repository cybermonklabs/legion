import { later, type Session, type SessionEvent, type Turn, update } from "./session-state";

const MOST_IN_A_ROW = 64;
const STEP_MS = 60_000 / 24;

export interface CallBound {
  readonly spentTo: number;
  readonly through: ReadonlySet<string>;
  readonly isTold?: true;
}

export const NEW_BOUND: CallBound = { spentTo: -Infinity, through: new Set() };

export function bounded(turn: Turn, call: (turn: Turn) => void): void {
  const next: Turn = { ...turn, acts: [], due: [] };
  call(next);
  const { bound, calls, end } = turn.state;
  const isSent = next.state.calls > calls;
  const until = bound.spentTo - (MOST_IN_A_ROW - 1) * STEP_MS;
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
  if (isSent)
    update(turn, { bound: { ...bound, spentTo: Math.max(bound.spentTo, turn.now) + STEP_MS } });
}

export function settle(turn: Turn, before: Session, event: SessionEvent): void {
  if (turn.state.version !== before.version) {
    update(turn, { bound: NEW_BOUND });
    return;
  }
  const { bound } = turn.state;
  const found = settled(before, turn.state, event).filter((one) => !bound.through.has(one));
  const isPaced = event.kind === "answer" && namesWait(before, event);
  const own = event.kind === "answer" ? ownWishes(before, turn.state) : [];
  if (found.length === 0 && !isPaced && own.length === 0) return;
  const isBack = found.length > 0 || isPaced;
  update(turn, {
    bound: {
      ...bound,
      spentTo: bound.spentTo - (isBack ? STEP_MS : 0),
      through: new Set([...bound.through, ...found, ...own]),
    },
  });
}

type Answer = Extract<SessionEvent, { kind: "answer" }>;

function namesWait(before: Session, { call, answer }: Answer): boolean {
  return (
    "refusal" in answer &&
    answer.refusal.retry_after_ms !== undefined &&
    before.attempts.some((attempt) => attempt.call === call)
  );
}

const newsSince = (before: Session, { follows }: Session) =>
  follows.news.filter(({ id }) => id > before.follows.newsCount).map(({ news }) => news);

const ownWishes = (before: Session, after: Session): readonly string[] =>
  newsSince(before, after).flatMap(({ changes = [] }) => changes.map(({ id }) => `wish ${id}`));

function settled(before: Session, after: Session, event: SessionEvent): readonly string[] {
  switch (event.kind) {
    case "answer":
      return [
        ...newsSince(before, after).flatMap(({ answered }) => answered.map((id) => `wish ${id}`)),
        ...[...before.refusals.pending.keys()]
          .filter((id) => !after.refusals.pending.has(id))
          .map((id) => `refused ${id}`),
        ...shown(before, event),
      ];
    case "word":
      return event.word === "not-now"
        ? []
        : before.row.entries
            .filter(({ place }) => place.kind === "open" && place.call === event.call)
            .map(({ key }) => `done ${key}`);
    case "saved":
      return before.follows.news
        .filter(({ id }) => id === event.id)
        .flatMap(({ news: { gap } }) => (gap === undefined ? [] : [`done ${gap.gap_id}`]));
    default:
      return [];
  }
}

function shown(before: Session, { call, answer }: Answer): readonly string[] {
  if (!("result" in answer) || !("copies" in answer.result)) return [];
  if (!before.attempts.some((attempt) => attempt.call === call)) return [];
  const { copies, gaps } = answer.result;
  return [
    ...copies.map(({ message_id }) => `shown ${message_id}`),
    ...gaps.map(({ gap_id }) => `shown ${gap_id}`),
  ];
}
