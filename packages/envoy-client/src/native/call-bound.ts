import { entriesOf, stretchOf } from "./given-again";
import type { HostWord } from "./host";
import type { Entry } from "./row";
import { later, type Session, type SessionEvent, type Turn, update } from "./session-state";

const MOST_IN_A_ROW = 64;
const STEP_MS = 60_000 / 24;

export type CallKind = "list" | "mail" | "receipt" | "refuse";

export interface CallBound {
  readonly spentTo: Readonly<Partial<Record<CallKind, number>>>;
  readonly through: ReadonlySet<string>;
  readonly furthest: ReadonlyMap<string, bigint>;
  readonly isTold?: true;
}

export const NEW_BOUND: CallBound = {
  spentTo: {},
  through: new Set(),
  furthest: new Map(),
};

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
  const { through, furthest } = turn.state.bound;
  const found = settled(before, turn.state, event).filter(({ what }) => !through.has(what));
  const own = event.kind === "answer" ? ownWishes(before, turn.state) : [];
  const paced = event.kind === "answer" ? pacedBy(before, event) : [];
  const reached = event.kind === "answer" ? reachedBy(before, event) : [];
  const further = reached.filter(({ what, seq }) => seq > (furthest.get(what) ?? seq));
  const settling = [...found, ...further.filter(({ settles }) => settles)].map(({ kind }) => kind);
  for (const kind of new Set([...settling, ...paced])) {
    const spentTo = turn.state.bound.spentTo[kind];
    if (spentTo !== undefined) spend(turn, kind, spentTo - STEP_MS);
  }
  const first = reached.filter(({ what }) => !furthest.has(what));
  if (found.length + own.length + further.length + first.length === 0) return;
  update(turn, {
    bound: {
      ...turn.state.bound,
      through: new Set([...through, ...found.map(({ what }) => what), ...own]),
      furthest: new Map([
        ...furthest,
        ...[...first, ...further].map(({ what, seq }) => [what, seq] as const),
      ]),
    },
  });
}

interface Settled {
  readonly kind: CallKind;
  readonly what: string;
}

interface Reached extends Settled {
  readonly seq: bigint;
  readonly settles: boolean;
}

type Answer = Extract<SessionEvent, { kind: "answer" }>;

function reachedBy(before: Session, { call, answer }: Answer): readonly Reached[] {
  if (!("result" in answer) || !before.attempts.some((attempt) => attempt.call === call)) return [];
  const { result } = answer;
  if ("places" in result)
    return [...result.places].map(([session, { seq }]) => ({
      kind: "receipt",
      what: `place ${result.mailbox_id} ${session}`,
      seq,
      settles: true,
    }));
  if (!("copies" in result)) return [];
  const given = result.given_again.map(
    (copy): Reached => ({
      kind: "mail",
      what: `given ${stretchOf(copy)}`,
      seq: copy.seq,
      settles: true,
    })
  );
  const pages = [...result.through].map(
    ([session, { seq }]): Reached => ({
      kind: "mail",
      what: `page ${result.mailbox_id} ${session}`,
      seq,
      settles: result.more,
    })
  );
  return [...pages, ...given];
}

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

const openOf = (entries: readonly Entry<unknown>[], call: number): readonly string[] =>
  entries.flatMap(({ key, place }) => (place.kind === "open" && place.call === call ? [key] : []));

const isHandled = (word: HostWord): boolean => word === "handled" || word === "handled-before";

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
        : [
            ...openOf(before.row.entries, event.call).flatMap((key): readonly Settled[] => [
              { kind: "receipt", what: `done ${key}` },
              ...(isHandled(event.word)
                ? []
                : [{ kind: "refuse" as const, what: `turned away ${key}` }]),
            ]),
            ...openOf(entriesOf(before.again), event.call).map(
              (key): Settled => ({ kind: "receipt", what: `done ${key}` })
            ),
          ];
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
