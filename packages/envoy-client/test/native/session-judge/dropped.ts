import type { SessionMailRequest } from "@legion/contracts/envoy-native";
import type { Facts, NumberedCopy } from "./facts";
import { readingOf } from "./reading";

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
 * page that counts shows is on its way to the host. A message that the host has open holds its numbers on, whatever a page
 * goes over. */
export const goneOver = (
  dropped: Facts["dropped"],
  page: {
    readonly store: string;
    readonly call: number;
    readonly after: bigint;
    readonly through: bigint;
    readonly shown: ReadonlySet<string>;
    readonly open: ReadonlySet<string>;
  }
): Facts["dropped"] =>
  new Map(
    [...dropped].filter(
      ([, { id, store, seq, at }]) =>
        store !== page.store ||
        (!page.shown.has(id) &&
          (page.open.has(id) || page.call <= at || seq <= page.after || seq > page.through))
    )
  );

/** @internal The numbers of the present mailbox that hold the place so, as long as their messages are not finished. */
export const holding = ({
  completed,
  dropped,
  settled,
  store: present,
}: Facts): readonly Dropped[] =>
  [...dropped.values()].filter(
    ({ id, store }) => store === present && !completed.has(id) && !settled.has(id)
  );

/** @internal A word that came after the last page's read went out, on a number that this page did not reach, needs one read
 * more. The page of that read ends it, wherever it ends. */
export function isNumberAhead(facts: Facts): boolean {
  const { page } = facts;
  const reading = readingOf(facts);
  return (
    page !== undefined &&
    reading !== undefined &&
    holding(facts).some(({ at, seq }) => at >= page.call && seq > reading.seq)
  );
}

/** @internal The same read once more, where nothing has come since the last one but its page, and that page said all it had. */
export function isReadAgain(
  facts: Facts,
  { reach }: Pick<SessionMailRequest, "reach">,
  text: string
): boolean {
  const { causes, open, page, progress, sent } = facts;
  const last = sent.get("mail");
  const reading = readingOf(facts);
  return (
    page !== undefined &&
    reading !== undefined &&
    !page.page.more &&
    page.page.retry_after_ms === undefined &&
    reach === undefined &&
    last?.text === text &&
    last.causes === causes &&
    last.progress + 1 === progress &&
    ![...open.values()].some(({ request }) => request.verb === "mail") &&
    holding(facts).some(({ at, seq }) => at < page.call && seq > reading.seq)
  );
}
