import type { SessionReplaced } from "@legion/contracts/envoy-native";
import { pause } from "./wait";

/** What became of a replaced session's mail: it comes here, now or later, it went to `by`, or the service cannot say. */
export interface ReplacedAnswer {
  readonly session: string;
  readonly answer: "taken" | "later" | "held" | "unknown";
  readonly by?: string;
}

/** A session that this one replaced, with the answer that the host has saved, if there is one. `went-back` is what the host has saved
 * of a gap that says so. */
export interface ReplacedSession {
  readonly session: string;
  readonly answer?: ReplacedAnswer["answer"] | "went-back";
  readonly by?: string;
}

export interface ReplacedNames {
  /** @internal The newest first. */
  readonly sessions: readonly ReplacedSession[];
  /** @internal The sessions whose answer was `try_again`, and when each goes again. */
  readonly waits: ReadonlyMap<string, number>;
  /** @internal Until when such a session holds the own mail back, from the first `stored` of this start. */
  readonly holdsUntil?: number;
  /** @internal The service has asked for the names, and no sign-in with all of them has been stored since. */
  readonly isAllWanted: boolean;
}

const MOST_NAMES = 1_000;
const HOLD_MS = 60_000;

export const newNames = (sessions: readonly ReplacedSession[] = []): ReplacedNames => ({
  sessions: sessions.slice(0, MOST_NAMES),
  waits: new Map(),
  isAllWanted: false,
});

/** @internal The names for a list with a sign-in, or for a whole one. An empty list of names answers the service's question for them. */
export function namesForStart(
  { isAllWanted, sessions, waits }: ReplacedNames,
  isWhole: boolean
): readonly string[] | undefined {
  const names = sessions
    .filter(
      ({ session, answer }) =>
        isAllWanted || isWhole || answer === undefined || waits.has(session)
    )
    .map(({ session }) => session);
  return names.length === 0 && !isAllWanted ? undefined : names;
}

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

/** @internal A word of a later release says nothing that this one can pass on, so the mail counts as one that may no longer come. */
const answerOf = (status: string): ReplacedAnswer["answer"] =>
  status === "taken" || status === "later" || status === "held" ? status : "unknown";

/** @internal A list is stored. `news` are the answers that the host has not saved yet. */
export function namesAnswered(
  state: ReplacedNames,
  { replaces: sent, start }: { readonly replaces?: readonly string[]; readonly start: boolean },
  answers: ReadonlyMap<string, SessionReplaced> | undefined,
  now: number,
  random: () => number
): { readonly names: ReplacedNames; readonly news: readonly ReplacedAnswer[] } {
  const isAllSent =
    start && sent !== undefined && state.sessions.every(({ session }) => sent.includes(session));
  const isAllWanted = state.isAllWanted && !isAllSent;
  if (answers === undefined) return { names: { ...state, isAllWanted }, news: [] };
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
    const next = { session, answer: answerOf(status), ...(by === undefined ? {} : { by }) };
    if (isSame(before, next)) return before;
    news.push(next);
    return next;
  });
  return { names: { holdsUntil: now + HOLD_MS, ...state, isAllWanted, sessions, waits }, news };
}
