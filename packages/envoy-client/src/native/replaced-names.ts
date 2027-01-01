import type { SessionReplaced } from "@legion/contracts/envoy-native";
import { pause } from "./wait";

/** @internal What became of a replaced session's mail, in the service's own word. `by` is the session to which a `held` one's went. */
export interface ReplacedAnswer {
  readonly session: string;
  readonly answer: string;
  readonly by?: string;
}

/** @internal A session that this one replaced, with the answer that the host has saved, if there is one. */
export type ReplacedSession = Pick<ReplacedAnswer, "session"> & Partial<ReplacedAnswer>;

export interface ReplacedNames {
  /** @internal The newest first. */
  readonly sessions: readonly ReplacedSession[];
  /** @internal The sessions whose answer was `try_again`, and when each goes again. */
  readonly waits: ReadonlyMap<string, number>;
  /** @internal Until when such a session holds the own mail back, from the first `stored` of this start. */
  readonly holdsUntil?: number;
}

const MOST_NAMES = 1_000;
const HOLD_MS = 60_000;

export const newNames = (sessions: readonly ReplacedSession[] = []): ReplacedNames => ({
  sessions: sessions.slice(0, MOST_NAMES),
  waits: new Map(),
});

/** @internal The names for a list with a sign-in: each without an answer. */
export const namesForStart = ({ sessions, waits }: ReplacedNames): readonly string[] =>
  sessions
    .filter(({ session, answer }) => answer === undefined || waits.has(session))
    .map(({ session }) => session);

/** @internal The names that go again in a list of their own. */
export const namesDue = ({ sessions, waits }: ReplacedNames, now: number): readonly string[] =>
  sessions
    .filter(({ session }) => now >= (waits.get(session) ?? Infinity))
    .map(({ session }) => session);

export const nextNameAt = ({ waits }: ReplacedNames): number | undefined =>
  waits.size === 0 ? undefined : Math.min(...waits.values());

/** @internal Until when the own mail waits for a name without an answer, whose mail would come before it. */
export const ownMailHeldUntil = ({ holdsUntil, waits }: ReplacedNames): number | undefined =>
  waits.size === 0 ? undefined : holdsUntil;

const isSame = (one: ReplacedSession, other: ReplacedAnswer): boolean =>
  one.answer === other.answer && one.by === other.by;

/** @internal A list is stored. `news` are the answers that the host has not saved yet. */
export function namesAnswered(
  state: ReplacedNames,
  answers: ReadonlyMap<string, SessionReplaced>,
  now: number,
  random: () => number
): { readonly names: ReplacedNames; readonly news: readonly ReplacedAnswer[] } {
  const waits = new Map(state.waits);
  const news: ReplacedAnswer[] = [];
  const sessions = state.sessions.map((before) => {
    const { session } = before;
    const word = answers.get(session);
    if (word === undefined) return before;
    const { status, by, retry_after_ms: ms = 0 } = word;
    if (status === "try_again") {
      waits.set(session, pause(ms, now, random).until);
      return before;
    }
    waits.delete(session);
    const next = { session, answer: status, ...(by === undefined ? {} : { by }) };
    if (isSame(before, next)) return before;
    news.push(next);
    return next;
  });
  return { names: { holdsUntil: now + HOLD_MS, ...state, sessions, waits }, news };
}
