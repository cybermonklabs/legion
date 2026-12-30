import type { Facts, NumberedCopy } from "./facts";

interface Shown extends NumberedCopy {
  readonly id: string;
}

/** @internal A message that a dropped copy has shown, live or on a page, and the newest call of that moment. */
export interface Dropped extends Shown {
  readonly at: number;
}

const nameOf = ({ store, seq }: NumberedCopy): string => `${store}/${seq}`;

/** @internal A word on a number that the service has said is settled holds nothing. A page that takes the answered place back
 * does so before its own copies count. */
export function shownIn(
  { confirmedPlace, dropped, newest, store }: Facts,
  copies: readonly Shown[]
): Facts["dropped"] {
  const next = new Map(dropped);
  for (const copy of copies)
    if (copy.store !== store || copy.seq > confirmedPlace)
      next.set(nameOf(copy), { ...copy, at: newest });
  return next;
}

export const without = (dropped: Facts["dropped"], copy: NumberedCopy): Facts["dropped"] =>
  new Map([...dropped].filter(([name]) => name !== nameOf(copy)));

/** @internal The page of a read from after the word settles each number that it goes over: the copy is hidden or gone. What any
 * page that counts shows is on its way to the host. */
export const goneOver = (
  dropped: Facts["dropped"],
  page: {
    readonly store: string;
    readonly call: number;
    readonly after: bigint;
    readonly through: bigint;
    readonly shown: ReadonlySet<string>;
  }
): Facts["dropped"] =>
  new Map(
    [...dropped].filter(
      ([, { id, store, seq, at }]) =>
        store !== page.store ||
        (!page.shown.has(id) && (page.call <= at || seq <= page.after || seq > page.through))
    )
  );

/** @internal The messages of the present mailbox that hold the place so, as long as they are not finished. */
export const holding = ({
  completed,
  dropped,
  refusing,
  settled,
  store: present,
}: Facts): readonly Dropped[] =>
  [...dropped.values()].filter(
    ({ id, store }) =>
      store === present && ![completed, refusing, settled].some((done) => done.has(id))
  );
