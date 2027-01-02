import type { SessionTopicsLater } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import { type Host, newestOf } from "./host";
import type { ListRequest } from "./types";
import { longestUntil, waitUntil } from "./waits";

type Change = Exclude<ListRequest, { readonly end: true }>;

/** @internal The earliest and the latest time at which each topic goes again that the service could not judge. Of two waits the newer one
 * is the earliest time, and the longer one the latest. A topic waits until a later try of it is `stored` or refused, since
 * `changed` settles no topic, or until a save tells its removal and ends its follow. The wait `isOver` then, as it is once a whole
 * list with the topic is stored, and what the host asks for after that may wait out the time or go at once. */
export type Deferred = ReadonlyMap<
  string,
  { readonly from: number; readonly until: number; readonly isOver: boolean }
>;

export const isDeferred = (deferred: Deferred, topic: string): boolean =>
  deferred.get(topic)?.isOver === false;

export const endedWith = (
  deferred: Deferred,
  removed: ReadonlySet<string>,
  { changes }: Host
): Deferred =>
  new Map(
    [...deferred].map(([topic, one]) => [
      topic,
      {
        ...one,
        isOver:
          one.isOver ||
          (removed.has(topic) &&
            !changes.some((one) => one.topic === topic && one.kind === "follow")),
      },
    ])
  );

export function deferredAfter(
  deferred: Deferred,
  { add, remove, whole }: Change,
  later: SessionTopicsLater | undefined,
  now: number
): Deferred {
  const tried = new Set([...add, ...remove]);
  const next = new Map(
    [...deferred].flatMap(([topic, one]) => {
      if (!tried.has(topic)) return [[topic, one] as const];
      return whole ? [[topic, { ...one, isOver: true }] as const] : [];
    })
  );
  for (const topic of later?.topics ?? []) {
    const wait = { at: now, ms: later?.retry_after_ms ?? 0 };
    const before = isDeferred(deferred, topic) ? deferred.get(topic)?.until : undefined;
    const until = Math.max(longestUntil(wait), before ?? 0);
    next.set(topic, { from: waitUntil(wait), until, isOver: false });
  }
  return next;
}

/** @internal A whole list names each topic of the host, whatever waits. An end that the host has said since ends the wait. */
export function deferralFaults(
  deferred: Deferred,
  { add, whole }: Change,
  { changes }: Host,
  now: number
): readonly string[] {
  const isEarly = add.some(
    (topic) =>
      isDeferred(deferred, topic) &&
      (deferred.get(topic)?.from ?? 0) > now &&
      !changes.some((one) => one.topic === topic && one.kind === "unfollow")
  );
  return isEarly && !whole
    ? ["follows: a follow of a topic that has to wait goes out before its time"]
    : [];
}

/** @internal The caller knows that a list can go now. */
export function deferralDemands(
  { deferred, refusals }: Facts,
  { changes }: Host,
  now: number
): readonly string[] {
  const open = changes.filter(({ id }) => !refusals.settled.has(id));
  const isHeld = [...newestOf(open)].some(
    ([topic, kind]) => kind === "unfollow" && (deferred.get(topic)?.until ?? 0) > now
  );
  return isHeld ? ["follows: the end of a topic that has to wait does not go at once"] : [];
}
