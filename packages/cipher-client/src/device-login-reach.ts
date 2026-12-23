import type { DeviceAuthorizationResponse } from "openid-client";

export const DEFAULT_POLL_SECONDS = 5;
export const LEAST_POLL_SECONDS = 1;

export const MOST_LIFETIME_SECONDS = 3600;

export function seconds(value: number): string {
  const [mantissa = "", exponent] = String(value).split("e");
  if (exponent === undefined) return mantissa;
  const [whole = "", fraction = ""] = mantissa.split(".");
  const point = whole.length + Number(exponent);
  const digits = whole + fraction;
  return point <= 0 ? `0.${"0".repeat(-point)}${digits}` : digits.padEnd(point, "0");
}

export function wholeMillisecondsOf(value: number): number {
  const [whole = "", fraction = ""] = seconds(value).split(".");
  return Number(`${whole}${fraction.slice(0, 3).padEnd(3, "0")}`);
}

export function waitMillisecondsOf(value: number): number {
  return wholeMillisecondsOf(value) + (pastTheMillisecond(value) ? 1 : 0);
}

export function pastTheMillisecond(value: number): boolean {
  return /\.\d{3}\d*[1-9]/.test(seconds(value));
}

export function codeLeft(
  expiresAt: Date,
  intervalSeconds: number,
  now: number
): { readonly named: number; readonly left: number; readonly reached: boolean } {
  const named = expiresAt.getTime() - now;
  const left = Math.min(named, MOST_LIFETIME_SECONDS * 1000);
  return { named, left, reached: waitMillisecondsOf(intervalSeconds) < left };
}

function unpollableRemedy(
  named: number | undefined,
  intervalSeconds: number,
  lifetimeSeconds: number,
  left: number
): string {
  const outlivesLeast = left > LEAST_POLL_SECONDS * 1000;
  const wait = waitMillisecondsOf(intervalSeconds);
  const pastWait = pastTheMillisecond(intervalSeconds)
    ? `${seconds(wait / 1000)} s, its poll interval counted up to a whole millisecond`
    : "its poll interval";
  const underEnd = pastTheMillisecond(lifetimeSeconds)
    ? `${seconds(left / 1000)} s, its codes' lifetime counted down to a whole millisecond`
    : "its codes' lifetime";
  if (named === undefined) {
    return outlivesLeast
      ? `it names a poll interval a millisecond or more shorter than ${underEnd}, or its codes live a millisecond or more longer than ${DEFAULT_POLL_SECONDS} s`
      : `its codes live a millisecond or more longer than ${DEFAULT_POLL_SECONDS} s, or a millisecond or more longer than both ${LEAST_POLL_SECONDS} s and a poll interval it names, counted up to a whole millisecond`;
  }
  if (wait === LEAST_POLL_SECONDS * 1000) {
    return `its codes live a millisecond or more longer than ${LEAST_POLL_SECONDS} s, the least poll interval this machine keeps`;
  }
  if (outlivesLeast) return `its poll interval is a millisecond or more shorter than ${underEnd}`;
  return wait >= MOST_LIFETIME_SECONDS * 1000
    ? `its poll interval is a millisecond or more shorter than an hour and its codes live a millisecond or more longer than both ${LEAST_POLL_SECONDS} s and that interval, counted up to a whole millisecond`
    : `its codes live a millisecond or more longer than ${pastWait}`;
}

export function unpollableAnswer(
  answered: DeviceAuthorizationResponse,
  intervalSeconds: number,
  lifetimeSeconds: number,
  left: number
): string {
  const named = answered.interval;
  const interval =
    named === undefined
      ? `no poll interval, so one of ${DEFAULT_POLL_SECONDS} s`
      : named < intervalSeconds
        ? `a poll interval of ${seconds(named)} s, so one of ${LEAST_POLL_SECONDS} s`
        : `a poll interval of ${seconds(named)} s`;
  const lapses = "the code would lapse before its first poll";
  const verdict = "no device login works at that broker until";
  const hour = lifetimeSeconds < answered.expires_in;
  const remedy = hour
    ? "its poll interval is a millisecond or more shorter than an hour"
    : unpollableRemedy(named, intervalSeconds, lifetimeSeconds, left);
  if (lifetimeSeconds <= 0) {
    return `a device code that had already lapsed, with ${interval}; ${verdict} ${remedy}`;
  }
  const answer = hour
    ? `${interval}, and this machine polls a device code for an hour at most`
    : `a device code that lives ${seconds(lifetimeSeconds)} s, with ${interval}`;
  if (intervalSeconds < lifetimeSeconds) {
    return `${answer}, under two milliseconds apart: ${lapses}, as this machine counts a poll's wait up and a code's end down to a whole millisecond; ${verdict} ${remedy}`;
  }
  return `${answer}: ${lapses}; ${verdict} ${remedy}`;
}
