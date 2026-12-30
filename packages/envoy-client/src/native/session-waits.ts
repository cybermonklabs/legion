import { ask, isDue, pause, recall, startAgain, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  readonly blockedAt?: number;
  /** Until when the service has closed the lane. The pause of a newer try can run longer, and other rules can end that. */
  readonly closedUntil?: number;
  /** The last receipt is answered with a lower place than was ever sent, so the wait only spaces out its repeat. */
  readonly isRepair?: true;
  /** The last receipt is answered with a mailbox that was left, so the wait ends with the page that says which one stands. */
  readonly isElsewhere?: true;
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
  const wait = ask(call, now, random, before.wait, most);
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
  const { blockedAt, closedUntil = wait.until } = before;
  const until = Math.max(wait.until, closedUntil);
  return {
    wait: { ...wait, missingSince: until, until },
    closedUntil: until,
    ...(blockedAt === undefined ? {} : { blockedAt }),
  };
}

export function longer({ wait }: Pace, other: Pace): Pace {
  return wait !== undefined && wait.until > (other.wait?.until ?? -Infinity)
    ? { ...other, wait }
    : other;
}

export function blocked(before: Pace, now: number): Pace {
  return { ...before, blockedAt: before.blockedAt ?? now };
}

export function regular(before: Pace, now: number): Pace {
  const { blockedAt, refused, ...rest } = before;
  if (blockedAt === undefined) return before;
  if (rest.wait === undefined) return opened(rest, now);
  const until = Math.max(now, rest.closedUntil ?? now);
  return { ...rest, wait: cutTo({ ...rest.wait, tries: 0 }, until) };
}

/** The call goes again at once, unless the service has named a wait. */
export function reconnect(before: Pace, now: number): Pace {
  if (before.wait === undefined) return before;
  const { refused, ...rest } = before;
  const wait = recall(before.wait, now);
  return { ...rest, wait: cutTo(wait, Math.max(wait.until, before.closedUntil ?? now)) };
}

/** The wait ends then, and a silence that was to begin at its end begins with it. */
function cutTo(wait: Wait, until: number): Wait {
  const since = Math.min(wait.since, until);
  return { ...wait, since, missingSince: Math.min(wait.missingSince, until), until };
}

/** After an answer that settles the call: of its pauses only a wait that the service has named is left. */
export function opened(before: Pace, now: number): Pace {
  const { blockedAt, closedUntil } = before;
  if (blockedAt !== undefined) return before;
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

/** @internal After the nth list in a row that has to go again: the first retry goes at once, and the next ones wait. */
export function overtaken(
  before: Pace,
  nth: number,
  call: number,
  now: number,
  random: () => number
): Pace {
  if (nth < 2 || before.blockedAt !== undefined) return before;
  const { until } = ask(
    call,
    now,
    random,
    { since: now, missingSince: now, tries: nth - 2, until: now },
    30_000
  );
  const pause = { call, since: now, missingSince: now, tries: 0, until };
  return { ...before, wait: { ...pause, until: Math.max(until, before.closedUntil ?? now) } };
}

/** After an answer that leaves a later try of the same call open: the next silence begins now. */
export function answered({ wait }: Pace, now: number): Pace {
  return wait === undefined ? {} : { wait: { ...startAgain(wait, now), tries: 0 } };
}

/** @internal After an answer that brings nothing: the call goes again as after any other, and the standstill goes on. */
export function unmoved({ wait }: Pace, after: Pace, now: number): Pace {
  if (wait === undefined) return after;
  const again = after.wait ?? { missingSince: now, tries: 0, until: now };
  return { ...after, wait: { ...again, since: wait.since } };
}

/** While nothing asks for the call: a running wait goes on, and a silence can begin only where it ends. */
export function idle(before: Pace, now: number): Pace {
  const { wait, ...rest } = before;
  if (wait === undefined) return before;
  if (rest.blockedAt !== undefined) return rest;
  if (isDue(wait, now)) return {};
  const { until } = wait;
  return wait.since === until
    ? before
    : { ...before, wait: { ...wait, since: until, missingSince: until, tries: 0 } };
}

/** Something asks again for a call that the service refuses: its silence begins now. */
export function wanted(before: Pace, now: number): Pace {
  return before.blockedAt === undefined || before.wait !== undefined
    ? before
    : { ...before, wait: { since: now, missingSince: now, tries: 0, until: now } };
}

/** The service has closed the lane for a time. */
export function isClosed({ blockedAt, closedUntil = -Infinity }: Pace, now: number): boolean {
  return blockedAt !== undefined || now < closedUntil;
}

export function canGo(before: Pace, now: number): boolean {
  return before.blockedAt === undefined && (before.wait === undefined || isDue(before.wait, now));
}
