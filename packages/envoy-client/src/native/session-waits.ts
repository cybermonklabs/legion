import { ask, isDue, pause, recall, startAgain, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  readonly blockedAt?: number;
  /** The last receipt is answered with a lower place than was ever sent, so the wait only spaces out its repeat. */
  readonly isRepair?: true;
}

export function sent(
  before: Pace,
  call: number,
  now: number,
  random: () => number,
  most = 30_000
): Pace {
  return { wait: ask(call, now, random, before.wait, most) };
}

export function named(before: Pace, ms: number, now: number, random: () => number): Pace {
  return { wait: pause(ms, now, random, before.wait) };
}

export function longer(running: Pace, other: Pace): Pace {
  const { until = -Infinity } = running.wait ?? {};
  return until > (other.wait?.until ?? -Infinity) ? running : other;
}

export function blocked(before: Pace, now: number): Pace {
  return { ...before, blockedAt: before.blockedAt ?? now };
}

export function regular(before: Pace, now: number): Pace {
  if (before.blockedAt === undefined) return before;
  return before.wait === undefined ? {} : { wait: { ...before.wait, tries: 0, until: now } };
}

export function reconnect(before: Pace, now: number): Pace {
  return { ...before, ...(before.wait === undefined ? {} : { wait: recall(before.wait, now) }) };
}

/** After an answer that leaves the call owed: the next silence begins now, and the pauses go on growing. */
export function heard(pace: Pace, now: number): Pace {
  return pace.wait === undefined ? pace : { ...pace, wait: startAgain(pace.wait, now) };
}

/** After an answer that leaves a later try of the same call open: the next silence begins now. */
export function answered({ wait }: Pace, now: number): Pace {
  return wait === undefined ? {} : { wait: { ...startAgain(wait, now), tries: 0 } };
}

/** While nothing asks for the call: a running wait goes on, and a silence can begin only where it ends. */
export function idle(before: Pace, now: number): Pace {
  const { wait, blockedAt } = before;
  if (wait === undefined || blockedAt !== undefined) return before;
  if (isDue(wait, now)) return {};
  const { until } = wait;
  return wait.since === until
    ? before
    : { ...before, wait: { ...wait, since: until, missingSince: until, tries: 0 } };
}

/** The service has closed the lane for a time. No try went out since, so an answer that comes now is one to an older try. */
export function isClosed({ wait, blockedAt }: Pace, now: number): boolean {
  return (
    blockedAt !== undefined || (wait !== undefined && wait.call === undefined && !isDue(wait, now))
  );
}

export function canGo(before: Pace, now: number): boolean {
  return before.blockedAt === undefined && (before.wait === undefined || isDue(before.wait, now));
}
