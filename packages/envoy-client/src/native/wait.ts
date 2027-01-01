export const REPEAT_FIRST_MS = 5_000;
const REPEAT_MAX_MS = 24_000;
const CLAIM_MAX_MS = 60_000;
const QUIET_MS = 60_000;
export const NAMED_MIN_MS = 1_000;
const NAMED_MAX_MS = 24 * 60 * 60_000;

export interface Wait {
  readonly call?: number;
  readonly since: number;
  readonly missingSince: number;
  readonly tries: number;
  readonly until: number;
}

export interface Streak {
  readonly length: number;
  readonly at: number;
}

export const NO_STREAK: Streak = { length: 0, at: Number.NEGATIVE_INFINITY };

export function ask(
  call: number,
  now: number,
  random: () => number,
  before?: Wait,
  most = REPEAT_MAX_MS
): Wait {
  const tries = (before?.tries ?? 0) + 1;
  const until = now + repeatPause(tries, random, most);
  const { since = now, missingSince = now } = before ?? {};
  return { call, since, missingSince, tries, until };
}

export function pause(ms: number, now: number, random: () => number, before?: Wait): Wait {
  const until = now + Math.min(longer(Math.max(ms, NAMED_MIN_MS), random), NAMED_MAX_MS);
  return { since: before?.since ?? now, missingSince: until, tries: 0, until };
}

export function recall(wait: Wait, now: number): Wait {
  const { call, ...rest } = wait;
  return call === undefined ? wait : { ...rest, tries: 0, until: now };
}

export function hurried(wait: Wait, now: number): Wait {
  return wait.tries > 1 ? recall(wait, now) : wait;
}

export function saidNothing(wait: Wait, now: number): Wait {
  return { ...wait, missingSince: now };
}

export function startAgain(wait: Wait, now: number): Wait {
  return { ...wait, since: now, missingSince: Math.max(wait.missingSince, now) };
}

export function isDue(wait: Wait, now: number): boolean {
  return now >= wait.until;
}

export function claimPause(nth: number, random: () => number): number {
  return repeatPause(nth, random, CLAIM_MAX_MS);
}

export function streakAt(streak: Streak, now: number): Streak {
  return now - streak.at >= QUIET_MS ? NO_STREAK : streak;
}

export function streakPause({ length }: Streak, random: () => number): number {
  return length === 0 ? 0 : claimPause(length, random);
}

export function repeatPause(nth: number, random: () => number, most = 30_000): number {
  return longer(Math.min(REPEAT_FIRST_MS * 2 ** (nth - 1), most), random);
}

function longer(ms: number, random: () => number): number {
  return ms + Math.floor((ms / 4) * random());
}
