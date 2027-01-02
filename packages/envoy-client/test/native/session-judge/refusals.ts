import type { SessionListResult, SessionTopicRefusal } from "@legion/contracts/envoy-native";
import type { ListRequest, TopicChange } from "./types";

type Stored = Extract<SessionListResult, { readonly status: "stored" }>;

/** @internal `due` are the refusals of the answers that count, until a save tells them. `settled` are the changes of the host
 * that such an answer has settled, until they are saved. */
export interface Refusals {
  readonly due: readonly SessionTopicRefusal[];
  readonly settled: ReadonlySet<string>;
}

export const NO_REFUSALS: Refusals = { due: [], settled: new Set() };

const isSame = (one: SessionTopicRefusal, other: SessionTopicRefusal): boolean =>
  one.topic === other.topic && one.reason === other.reason && one.instead === other.instead;

/** @internal The same refusal is told once while it waits for its save, except to a change of its own. */
export function refusalsAfter(
  { due, settled }: Refusals,
  request: Exclude<ListRequest, { readonly end: true }>,
  { refused, later }: Stored,
  open: readonly TopicChange[]
): Refusals {
  const isRemembered = request.whole && request.base !== null;
  const own = isRemembered ? [] : open.filter(({ id }) => !settled.has(id));
  const next = [...due];
  for (const refusal of refused)
    if (
      own.some(({ topic }) => topic === refusal.topic) ||
      !due.some((one) => isSame(one, refusal))
    )
      next.push(refusal);
  const carried = new Set([...request.add, ...request.remove]);
  const waits = new Set(later?.topics);
  return {
    due: next,
    settled: new Set([
      ...settled,
      ...own.flatMap(({ id, topic }) => (carried.has(topic) && !waits.has(topic) ? [id] : [])),
    ]),
  };
}

/** @internal A follow that is too long by itself is answered: its refusal is told, and each word on its topic is settled. */
export function refusedAlone(
  { due, settled }: Refusals,
  topic: string,
  open: readonly TopicChange[]
): Refusals {
  return {
    due: [...due, { topic, reason: "list_too_large" }],
    settled: new Set([...settled, ...open.flatMap((one) => (one.topic === topic ? [one.id] : []))]),
  };
}

export function tellsRefusals(
  refusals: Refusals,
  refused: readonly SessionTopicRefusal[],
  answered: readonly string[]
): { readonly refusals: Refusals; readonly faults: readonly string[] } {
  const due = [...refusals.due];
  let isUnsaid = false;
  for (const refusal of refused) {
    const at = due.findIndex((one) => isSame(one, refusal));
    if (at === -1) isUnsaid = true;
    else due.splice(at, 1);
  }
  return {
    refusals: {
      due,
      settled: new Set([...refusals.settled].filter((id) => !answered.includes(id))),
    },
    faults: isUnsaid
      ? ["follows: the host hears a refusal that the service did not say to it"]
      : [],
  };
}
