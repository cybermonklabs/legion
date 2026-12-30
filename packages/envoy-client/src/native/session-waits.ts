import { ask, isDue, pause, recall, startAgain, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  readonly blockedAt?: number;
  readonly closedUntil?: number;
  readonly isRepair?: true;
  readonly isElsewhere?: true;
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

export function reconnect(before: Pace, now: number): Pace {
  if (before.wait === undefined) return before;
  const { refused, ...rest } = before;
  const wait = recall(before.wait, now);
  return { ...rest, wait: cutTo(wait, Math.max(wait.until, before.closedUntil ?? now)) };
}

function cutTo(wait: Wait, until: number): Wait {
  const since = Math.min(wait.since, until);
  return { ...wait, since, missingSince: Math.min(wait.missingSince, until), until };
}

export function opened(before: Pace, now: number): Pace {
  const { blockedAt, closedUntil } = before;
  if (blockedAt !== undefined) return before;
  if (closedUntil === undefined || now >= closedUntil) return {};
  const wait = { since: now, missingSince: closedUntil, tries: 0, until: closedUntil };
  return { wait, closedUntil };
}

export function heard(pace: Pace, now: number): Pace {
  return pace.wait === undefined ? pace : { wait: startAgain(pace.wait, now) };
}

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

export function answered({ wait }: Pace, now: number): Pace {
  return wait === undefined ? {} : { wait: { ...startAgain(wait, now), tries: 0 } };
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
  if (rest.blockedAt !== undefined) return rest;
  if (isDue(wait, now)) return {};
  const { until } = wait;
  return wait.since === until
    ? before
    : { ...before, wait: { ...wait, since: until, missingSince: until, tries: 0 } };
}

export function wanted(before: Pace, now: number): Pace {
  return before.blockedAt === undefined || before.wait !== undefined
    ? before
    : { ...before, wait: { since: now, missingSince: now, tries: 0, until: now } };
}

export function isClosed({ blockedAt, closedUntil = -Infinity }: Pace, now: number): boolean {
  return blockedAt !== undefined || now < closedUntil;
}

export function canGo(before: Pace, now: number): boolean {
  return before.blockedAt === undefined && (before.wait === undefined || isDue(before.wait, now));
}
