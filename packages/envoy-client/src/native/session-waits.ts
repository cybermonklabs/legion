import { ask, isDue, pause, recall, repeatPause, startAgain, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  /**
   * `blocked`: the service refuses the call, and only a regular heartbeat lets it go again. `repair`: the last receipt
   * was answered with a lower place than was ever sent, so the wait only spaces out its repeat.
   */
  readonly hold?: "blocked" | "repair";
  /** Until when the service has closed the lane. The pause of a newer try can run longer, and other rules can end that. */
  readonly closedUntil?: number;
  /** How many reads in a row have heard `no_list`. What sets the tries of the wait back sets this back too. */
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

/** After a read's `no_list`: the pause grows with each such answer in a row, and not with the calls that had none. */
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

/** The call goes again at once, but for a wait that the service has named and the pause of a list that was overtaken. */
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

/** The wait ends then, and a silence that was to begin at its end begins with it. */
function cutTo(wait: Wait, until: number): Wait {
  const since = Math.min(wait.since, until);
  return { ...wait, since, missingSince: Math.min(wait.missingSince, until), until };
}

/** The same wait, with no silence from before that time. */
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

/** After an answer that settles the call: of its pauses only a wait that the service has named is left. */
export function opened(before: Pace, now: number): Pace {
  const { hold, closedUntil } = before;
  if (hold === "blocked") return answered(before, now);
  if (closedUntil === undefined || now >= closedUntil) return {};
  const wait = { since: now, missingSince: closedUntil, tries: 0, until: closedUntil };
  return { wait, closedUntil };
}

/** After an answer that leaves the call owed: the next silence begins now, and the pauses go on growing. */
export function heard(pace: Pace, now: number): Pace {
  return pace.wait === undefined ? pace : { wait: startAgain(pace.wait, now) };
}

/**
 * After a list has heard `no_list`: the next read goes at once. Not from the second read in a row on that has heard it
 * too: list and read would run in a loop, so its pauses go on until a page comes.
 */
export function readAtOnce(before: Pace, now: number): Pace | undefined {
  const { refused } = before;
  if ((refused ?? 0) >= 2) return undefined;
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

/** After an answer that leaves a later try of the same call open: the next silence begins now. It opens no closed lane. */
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

/**
 * While nothing asks for the call: a running wait goes on, and a silence can begin only where it ends. Of a lane that the
 * service refuses, only the pause of a list that was overtaken goes on.
 */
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

/** Something asks again for a call that the service refuses: its silence begins now. */
export function wanted(before: Pace, now: number): Pace {
  const { hold, wait } = before;
  if (hold !== "blocked" || (wait !== undefined && wait.since <= now)) return before;
  return {
    ...before,
    wait: { ...wait, since: now, missingSince: now, tries: 0, until: wait?.until ?? now },
  };
}

/** The service has closed the lane for a time. */
export function isClosed({ hold, closedUntil = -Infinity }: Pace, now: number): boolean {
  return hold === "blocked" || now < closedUntil;
}

export function canGo(before: Pace, now: number): boolean {
  return before.hold !== "blocked" && (before.wait === undefined || isDue(before.wait, now));
}
