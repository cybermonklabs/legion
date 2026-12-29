import { ask, isDue, pause, recall, type Wait } from "./wait";

export interface Pace {
  readonly wait?: Wait;
  readonly blockedAt?: number;
}

export function sent(before: Pace, call: number, now: number, random: () => number, most = 30_000): Pace {
  return { wait: ask(call, now, random, before.wait, most) };
}

export function named(before: Pace, ms: number, now: number, random: () => number): Pace {
  return { wait: pause(ms, now, random, before.wait) };
}

export function unanswered(before: Pace): Pace {
  if (before.wait === undefined) return before;
  const { call, ...wait } = before.wait;
  return { ...before, wait };
}

export function answered(): Pace {
  return {};
}

export function blocked(before: Pace, now: number): Pace {
  return { ...unanswered(before), blockedAt: before.blockedAt ?? now };
}

export function regular(before: Pace, now: number): Pace {
  if (before.blockedAt === undefined) return before;
  return before.wait === undefined ? {} : { wait: { ...before.wait, tries: 0, until: now } };
}

export function reconnect(before: Pace, now: number): Pace {
  return { ...before, ...(before.wait === undefined ? {} : { wait: recall(before.wait, now) }) };
}

export function canGo(before: Pace, now: number): boolean {
  return before.blockedAt === undefined && (before.wait === undefined || isDue(before.wait, now));
}
