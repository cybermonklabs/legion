import type { Host } from "./host";
import type { ListRequest } from "./types";

type Change = Exclude<ListRequest, { readonly end: true }>;

/** @internal A list call that was too long. `isUntouched` holds until one of its changes has an answer, and each of its
 * follows stays until its own. `wishes` are the changes that waited at the host when it went out: a newer one on the same topic
 * is another wish, and a topic without a change at the host has none. */
export interface TooLarge {
  readonly add: readonly string[];
  readonly remove: readonly string[];
  readonly saved: readonly string[];
  readonly isUntouched: boolean;
  readonly wishes: readonly string[];
}

/** @internal The follow that a refusal of this call answers: it has to have gone alone, with no saved notice beside it. */
export function loneFollow({ add, remove, saved, whole }: Change): string | undefined {
  return !whole && add.length === 1 && remove.length === 0 && saved.length === 0
    ? add[0]
    : undefined;
}

export function answeredIn(
  calls: readonly TooLarge[],
  { add, remove }: Pick<Change, "add" | "remove">
): readonly TooLarge[] {
  const answered = new Set([...add, ...remove]);
  return calls
    .map((one) => ({
      ...one,
      add: one.add.filter((topic) => !answered.has(topic)),
      isUntouched:
        one.isUntouched && ![...one.add, ...one.remove].some((topic) => answered.has(topic)),
    }))
    .filter(({ add: left, isUntouched }) => isUntouched || left.length > 0);
}

export function refusedIn(
  calls: readonly TooLarge[],
  request: Change,
  open: Host["changes"]
): readonly TooLarge[] {
  if (request.whole) return calls;
  if (loneFollow(request) !== undefined) return answeredIn(calls, request);
  const { add, remove, saved } = request;
  return add.length + remove.length + saved.length > 1
    ? [...calls, { add, remove, saved, isUntouched: true, wishes: open.map(({ id }) => id) }]
    : calls;
}

export function tooLargeFaults(
  calls: readonly TooLarge[],
  { add, remove, saved, whole }: Change,
  { changes }: Pick<Host, "changes">
): readonly string[] {
  if (whole) return [];
  const newest = new Map(changes.map(({ id, topic }) => [topic, id]));
  const isSame = ({ wishes }: TooLarge, topic: string) => {
    const id = newest.get(topic);
    return id === undefined || wishes.includes(id);
  };
  const faults: string[] = [];
  const holds = (names: readonly string[], others: readonly string[]) =>
    others.every((name) => names.includes(name));
  if (
    calls.some(
      (one) =>
        one.isUntouched &&
        [...one.add, ...one.remove].every((topic) => isSame(one, topic)) &&
        holds(add, one.add) &&
        holds(remove, one.remove) &&
        holds(saved, one.saved)
    )
  )
    faults.push("follows: a call that was too long goes out again with all that it had");
  if (
    add.length + remove.length > 1 &&
    calls.some((one) => one.add.some((topic) => add.includes(topic) && isSame(one, topic)))
  )
    faults.push("follows: a follow of a call that was too long does not go alone");
  return faults;
}
