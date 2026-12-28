const REPEAT_FIRST_MS = 5_000;
const REPEAT_MAX_MS = 5 * 60_000;
const CLAIM_MAX_MS = 60_000;
const NAMED_MIN_MS = 1_000;

/**
 * What one kind of call to the service waits for: the answer to `call`, or the end of a pause that
 * the service named, where `call` is absent. It cannot be made without the time that ends it.
 */
export interface Wait {
  readonly call?: number;
  /** When the call first went out without a definite answer. */
  readonly since: number;
  /** How many requests in a row had no answer. */
  readonly tries: number;
  readonly until: number;
}

/** A request goes out, for the first time or again after `before`. */
export function ask(call: number, now: number, random: () => number, before?: Wait): Wait {
  const tries = (before?.tries ?? 0) + 1;
  const until = now + doubled(REPEAT_FIRST_MS, tries, REPEAT_MAX_MS, random);
  return { call, since: before?.since ?? now, tries, until };
}

/** The service answered that it cannot decide now. */
export function pause(ms: number, now: number, random: () => number, before: Wait): Wait {
  return { since: before.since, tries: 0, until: now + longer(Math.max(ms, NAMED_MIN_MS), random) };
}

/** A request without an answer goes again at once on a new connection. A named pause speaks of the
 *  service and not of the connection, so it stays. */
export function reconnect(wait: Wait, now: number): Wait {
  return wait.call === undefined ? wait : { ...wait, until: now };
}

export function isDue(wait: Wait, now: number): boolean {
  return now >= wait.until;
}

/** The pause before the `nth` claim in a row that follows a lost lease or another live process. */
export function claimPause(nth: number, random: () => number): number {
  return doubled(REPEAT_FIRST_MS, nth, CLAIM_MAX_MS, random);
}

function doubled(first: number, nth: number, most: number, random: () => number): number {
  return longer(Math.min(first * 2 ** (nth - 1), most), random);
}

function longer(ms: number, random: () => number): number {
  return ms + Math.floor((ms / 4) * random());
}
