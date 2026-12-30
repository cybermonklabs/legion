import { callKey, type Facts } from "./facts";
import type { Seen } from "./judge";
import type { SessionAnswer } from "./types";

const STILL_MS = 2 * 60_000;

/** @internal Since when each kind of call, the heartbeat and each call of the host has had no answer that counts. */
export type Stands = ReadonlyMap<string, number>;

export const hostCall = (name: string): string => `host ${name}`;

/** @internal A connection owes a read, so without one the reads stand still from the connection on. */
export const CONNECTION = "connection";

const isReadOwed = ({ highestHeard, pageThrough, reached }: Facts): boolean =>
  pageThrough === undefined || highestHeard > reached;

/** @internal A call goes out. Where an earlier one of its kind still waits, the standstill has begun with that one. */
export const begins = (stands: Stands, key: string, now: number): Stands =>
  stands.has(key) ? stands : new Map(stands).set(key, now);

/** @internal The standstill is over, and where a later try is still out the next one begins now. */
export function moves(stands: Stands, key: string, isOut: boolean, now: number): Stands {
  const over = key === "mail" ? [key, CONNECTION] : [key];
  const rest = new Map([...stands].filter(([other]) => !over.includes(other)));
  return isOut ? rest.set(key, now) : rest;
}

/** @internal Any answer but "try again" moves the calls of its own kind, and those alone. */
export function movedBy(
  before: Facts,
  after: Facts,
  call: number,
  answer: SessionAnswer,
  now: number
): Facts {
  const asked = before.open.get(call);
  if (asked === undefined || after.open.has(call)) return after;
  const key = callKey(asked.request);
  const isPutOff =
    "refusal" in answer
      ? answer.refusal.code === "unavailable" || after.bad.has(key)
      : "retry_after_ms" in answer.result && answer.result.retry_after_ms !== undefined;
  if (isPutOff) return after;
  const isOut =
    (key !== "mail" || isReadOwed(after)) &&
    [...after.open].some(([other, { request }]) => other > call && callKey(request) === key);
  const isSignIn =
    asked.request.verb === "list" &&
    !("end" in asked.request.request) &&
    asked.request.request.start &&
    "result" in answer &&
    "status" in answer.result &&
    answer.result.status === "stored";
  return {
    ...after,
    stands: moves(after.stands, key, isOut, now),
    signedAt: isSignIn ? now : after.signedAt,
  };
}

/** @internal The host hears of a standstill only where something has stood still for two minutes. */
export function toldFaults({ stands }: Facts, { host, now }: Seen): readonly string[] {
  const names = new Set(host.open.map(({ name }) => hostCall(name)));
  const isStill = [...stands].some(
    ([key, since]) => now - since >= STILL_MS && (!key.startsWith("host ") || names.has(key))
  );
  return isStill
    ? []
    : ["silence: the host hears of a standstill, and nothing has stood still for two minutes"];
}

/** @internal Reads that bring nothing for two minutes are told, whatever else has an answer. */
export function silenceDemands(facts: Facts, now: number): readonly string[] {
  const since = facts.stands.get("mail");
  return !facts.isSilent &&
    isReadOwed(facts) &&
    since !== undefined &&
    now - Math.max(since, facts.signedAt) >= STILL_MS
    ? ["silence: the reads stand still for two minutes, and the host does not hear of it"]
    : [];
}
