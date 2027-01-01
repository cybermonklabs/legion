import { ask, isDue, pause, recall, repeatPause, startAgain, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  readonly hold?: "blocked" | "repair";
  readonly closedUntil?: number;
  /** @internal The newest try whose answer has named the wait. */
  readonly namedTo?: number;
  readonly refused?: number;
}

export function sent(
  before: Pace,
  call: number,
  now: number,
  random: () => number,
  most = 30_000
): Pace {
  const { refused } = before;
  const { wait: last } = before.hold === "repair" ? heard(before, now) : before;
  const wait = ask(call, now, random, last, most);
  return { wait, ...(refused === undefined ? {} : { refused }) };
}

export function refusedAgain(before: Pace, call: number, now: number, random: () => number): Pace {
  const { wait, refused = 0, closedUntil = now } = before;
  const pause = ask(call, now, random, wait && { ...wait, tries: refused }, 30_000);
  const until = Math.max(Math.min(wait?.until ?? Infinity, pause.until), closedUntil);
  return { ...before, wait: { ...pause, until }, refused: pause.tries };
}

export function named(before: Pace, ms: number, now: number, random: () => number): Pace {
  const wait = pause(ms, now, random, before.wait);
  const { hold, closedUntil = wait.until } = before;
  const until = Math.max(wait.until, closedUntil);
  return {
    wait: { ...wait, missingSince: until, until },
    closedUntil: until,
    ...(hold === "blocked" ? { hold } : {}),
  };
}

export const namedTo = (
  call: number,
  before: Pace,
  ms: number,
  { now, random }: { readonly now: number; readonly random: () => number }
): Pace => ({
  ...named(before, ms, now, random),
  namedTo: Math.max(call, before.namedTo ?? 0),
});

/** @internal The page of a newer try ends the read, and with it the wait that an older try has heard. Where a try is still out
 * after that one (`open`), its usual pause holds the next one. */
export const withoutWaitOf = (
  before: Pace,
  call: number,
  open: number | undefined,
  { now, random }: { readonly now: number; readonly random: () => number }
): Pace => {
  if (before.namedTo === undefined || before.namedTo >= call) return before;
  return open === undefined ? {} : sent({}, open, now, random);
};

export function longer({ wait }: Pace, other: Pace): Pace {
  return wait !== undefined && wait.until > (other.wait?.until ?? -Infinity)
    ? { ...other, wait }
    : other;
}

export const blocked = (before: Pace): Pace => ({ ...before, hold: "blocked" });

export function regular(before: Pace, now: number): Pace {
  const { hold, refused, ...rest } = before;
  if (hold !== "blocked") return before;
  return rest.wait === undefined ? opened(rest, now) : reconnect(rest, now);
}

export function reconnect(before: Pace, now: number): Pace {
  if (before.wait === undefined) return before;
  const { refused, ...rest } = before;
  const wait = recall(before.wait, now);
  return { ...rest, wait: cutTo(wait, Math.max(wait.until, before.closedUntil ?? now)) };
}

export function endingBy(before: Pace, time: number): Pace {
  const { wait, closedUntil = time } = before;
  if (wait === undefined || wait.until <= time) return before;
  return { ...before, wait: cutTo(wait, Math.max(time, closedUntil)) };
}

function cutTo(wait: Wait, until: number): Wait {
  const since = Math.min(wait.since, until);
  return { ...wait, since, missingSince: Math.min(wait.missingSince, until), until };
}

export function notBefore({ wait, ...pace }: Pace, time: number): Pace {
  if (wait === undefined) return pace;
  const { since, missingSince } = wait;
  return {
    ...pace,
    wait: {
      ...wait,
      since: Math.max(since, time),
      missingSince: Math.max(missingSince, time),
    },
  };
}

export function opened(before: Pace, now: number): Pace {
  const { hold, closedUntil, namedTo } = before;
  if (hold === "blocked") return answered(before, now);
  if (closedUntil === undefined || now >= closedUntil) return {};
  const wait = { since: now, missingSince: closedUntil, tries: 0, until: closedUntil };
  return { wait, closedUntil, ...(namedTo === undefined ? {} : { namedTo }) };
}

export function heard(pace: Pace, now: number): Pace {
  return pace.wait === undefined ? pace : { wait: startAgain(pace.wait, now) };
}

/** @internal The pause of a read that found no list belongs to its mailbox, so with `isLeft` only the number of such reads counts on. */
export function readAtOnce(before: Pace, now: number, isLeft = false): Pace | undefined {
  const { refused } = before;
  if ((refused ?? 0) >= 2 && !isLeft) return undefined;
  const pace = unmoved(before, opened(before, now), now);
  if (refused === undefined || pace.wait === undefined) return pace;
  return { ...pace, refused, wait: { ...pace.wait, tries: refused } };
}

/** @internal After the nth list in a row that has to go again: the first retry goes at once, and the next ones wait. This pause names no call, so neither a new connection nor the regular heartbeat ends it. */
export function overtaken(before: Pace, nth: number, now: number, random: () => number): Pace {
  if (nth < 2) return before;
  const until = Math.max(now + repeatPause(nth - 1, random), before.closedUntil ?? now);
  return { ...before, wait: { since: now, missingSince: now, tries: 0, until } };
}

export function answered(before: Pace, now: number): Pace {
  const wait = before.wait && startAgain(before.wait, now);
  if (isClosed(before, now)) return wait === undefined ? before : { ...before, wait };
  return wait === undefined ? {} : { wait: { ...wait, tries: 0 } };
}

/** @internal After an answer that brings nothing: the call goes again as after any other, and the standstill goes on. */
export function unmoved({ wait }: Pace, after: Pace, now: number): Pace {
  if (wait === undefined) return after;
  const again = after.wait ?? { missingSince: now, tries: 0, until: now };
  return { ...after, wait: { ...again, since: wait.since } };
}

export function idle(before: Pace, now: number): Pace {
  const { wait, ...rest } = before;
  if (wait === undefined) return before;
  const { call, until } = wait;
  if (rest.hold === "blocked") {
    if (call !== undefined || until <= Math.max(now, rest.closedUntil ?? now)) return rest;
  } else if (isDue(wait, now)) return {};
  return wait.since === until
    ? before
    : { ...before, wait: { ...wait, since: until, missingSince: until, tries: 0 } };
}

/** @internal The call is wanted and waits for something else than its own pause. */
export function heldUp(before: Pace, now: number): Pace {
  const wait = { since: now, missingSince: now, tries: 0, until: now };
  return before.wait === undefined ? { ...before, wait } : before;
}

export function wanted(before: Pace, now: number): Pace {
  const { hold, wait } = before;
  if (hold !== "blocked" || (wait !== undefined && wait.since <= now)) return before;
  return {
    ...before,
    wait: { ...wait, since: now, missingSince: now, tries: 0, until: wait?.until ?? now },
  };
}

export function isClosed({ hold, closedUntil = -Infinity }: Pace, now: number): boolean {
  return hold === "blocked" || now < closedUntil;
}

export function canGo(before: Pace, now: number): boolean {
  return before.hold !== "blocked" && (before.wait === undefined || isDue(before.wait, now));
}
