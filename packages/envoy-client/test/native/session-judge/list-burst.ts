import type { Facts } from "./facts";
import type { ListRequest } from "./types";

type Change = Exclude<ListRequest, { readonly end: true }>;

/** Six steps of a row go at once, after the list that begins it. One more is left for a call from before the instant. */
const LISTS_AT_ONCE = 8;

/** @internal The calls of one instant. `lists` counts those that follow one another because of the answers to lists alone: a new
 * wish, connection, heartbeat or live copy, and an answer to a read, begin that count anew. `carried` are the changes that have
 * gone out in it, and `parts` the topics in `saved` of a list that was too long: a shorter list brings each of them once more. */
export interface Burst {
  readonly at: number;
  readonly causes: number;
  readonly calls: number;
  readonly lists: number;
  readonly carried: ReadonlySet<string>;
  readonly parts: ReadonlySet<string>;
}

export const NO_BURST: Burst = {
  at: 0,
  causes: 0,
  calls: 0,
  lists: 0,
  carried: new Set(),
  parts: new Set(),
};

export function burstWith({ burst, causes }: Facts, list: Change | undefined, now: number): Burst {
  const before = burst.at === now ? burst : { ...NO_BURST, at: now };
  const next = { ...before, causes, calls: before.calls + 1 };
  if (list === undefined) return next;
  const { add, remove, saved } = list;
  const changes = [...add, ...remove];
  const isWish =
    changes.some((topic) => !before.carried.has(topic)) ||
    saved.some((topic) => before.parts.has(topic));
  const lists = before.causes === causes ? before.lists : 0;
  return {
    ...next,
    lists: lists + (isWish ? 0 : 1),
    carried: new Set([...before.carried, ...changes]),
    parts: new Set([...before.parts].filter((topic) => !saved.includes(topic))),
  };
}

export const burstFaults = ({ lists }: Burst): readonly string[] =>
  lists > LISTS_AT_ONCE ? ["calls: lists go round without a pause"] : [];

export const burstAfterTooLarge = (burst: Burst, { add, remove, saved }: Change): Burst => ({
  ...burst,
  carried: new Set([...burst.carried].filter((topic) => ![...add, ...remove].includes(topic))),
  parts: new Set([...burst.parts, ...saved]),
});

export const burstAfterRead = (burst: Burst): Burst => ({ ...burst, lists: 0 });
