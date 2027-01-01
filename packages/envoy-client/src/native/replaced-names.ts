import {
  isNativeSessionId,
  type SessionList,
  type SessionReplaced,
} from "@legion/contracts/envoy-native";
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

/** How many replaced sessions the service no longer follows, and when the newest of them was replaced. Their mail does not come here. */
export interface LeftOutSessions {
  readonly count: number;
  readonly since: number;
}

export interface ReplacedNames {
  /** @internal The newest first. */
  readonly sessions: readonly ReplacedSession[];
  /** @internal Names that no list can hold, until the host is told that nothing is known of their mail. */
  readonly unfit: readonly ReplacedAnswer[];
  /** @internal The sessions whose answer was `try_again` or that a sign-in left out, and when each goes alone. */
  readonly waits: ReadonlyMap<string, number>;
  /** @internal Until when such a session holds the own mail back, from the first `stored` of this start. */
  readonly holdsUntil?: number;
  /** @internal The service has asked for the names, and no sign-in with all of them has been stored since. */
  readonly isAllWanted: boolean;
  /** @internal The newest that the host was told. */
  readonly leftOut?: LeftOutSessions;
}

const MOST_NAMES = 1_000;
const HOLD_MS = 60_000;

export function newNames(given: readonly ReplacedSession[] = []): ReplacedNames {
  const unfit = given.filter(({ session }) => !isNativeSessionId(session));
  return {
    sessions: given.filter((one) => !unfit.includes(one)).slice(0, MOST_NAMES),
    unfit: unfit
      .filter(({ answer }) => answer === undefined)
      .map(({ session }) => ({ session, answer: "unknown" })),
    waits: new Map(),
    isAllWanted: false,
  };
}

/** @internal The names for a list with a sign-in, or for a whole one. After a sign-in with names, or with an empty list of them, the
 * service asks no more, and after the first one of a new session it never does. So one that would not name all says nothing of them, and
 * `isAll` holds for a whole list and for a new session. */
export function namesForStart(
  { isAllWanted, sessions, waits }: ReplacedNames,
  isAll: boolean
): readonly string[] | undefined {
  const named = sessions.filter(
    ({ session, answer }) => isAllWanted || isAll || answer === undefined || waits.has(session)
  );
  if (named.length < sessions.length) return undefined;
  return named.map(({ session }) => session);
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

/** @internal What a list says of the sessions that were left out, if the host has not heard it yet. */
export function newLeftOut(
  { leftOut }: ReplacedNames,
  { left_out: count = 0n, left_out_since: since }: SessionList
): LeftOutSessions | undefined {
  if (count === 0n || since === undefined) return undefined;
  const isTold = leftOut?.count === Number(count) && leftOut.since === since;
  return isTold ? undefined : { count: Number(count), since };
}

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
  const news = [...state.unfit];
  if (answers === undefined) {
    const owed =
      start && sent === undefined
        ? state.sessions.filter(({ answer }) => answer === undefined)
        : [];
    const names = { ...state, isAllWanted, unfit: [] };
    if (owed.length === 0) return { names, news };
    const waits = new Map([...owed.map(({ session }) => [session, now] as const), ...state.waits]);
    return { names: { holdsUntil: now + HOLD_MS, ...names, waits }, news };
  }
  const waits = new Map(state.waits);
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
  return {
    names: { holdsUntil: now + HOLD_MS, ...state, isAllWanted, unfit: [], sessions, waits },
    news,
  };
}
