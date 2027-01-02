import type { SessionMailCopy, SessionMailRequest } from "@legion/contracts/envoy-native";
import type { Facts, NumberedCopy } from "./facts";
import type { Host } from "./host";
import { readingOf } from "./reading";

/** @internal A copy that a page or a live message which counted has shown. `link` is the connection that has shown it last, and
 * `isPutOff` holds from a "not now" that drops it from memory until it is shown again, `isPast` from another mailbox on, and
 * `isBefore` from a page from the start that ends below it: that begins the present reading, which has not shown it. */
export interface ObservedCopy {
  readonly store: string;
  readonly copy: SessionMailCopy;
  readonly call: number | undefined;
  readonly link: number;
  readonly signIn: number;
  readonly isPutOff: boolean;
  readonly isPast: boolean;
  readonly isBefore: boolean;
}

/** @internal What a copy says of itself while the present reading shows it. */
export const UNTOUCHED = { isPutOff: false, isPast: false, isBefore: false };

interface Shown extends NumberedCopy {
  readonly id: string;
  readonly isLoose?: boolean;
  /** @internal A live copy has gone over a number under which another message is known that is not finished. */
  readonly isOfTwo?: boolean;
}

/** @internal The id of a message of which a damaged live copy has shown only the mailbox and the number. */
export const UNNAMED = "";

/** @internal A message that a dropped copy has shown, live or on a page, and the newest call of that moment. The place may
 * pass a loose one, and need not: the host has the message open from another mailbox, and a page of this one has gone over the
 * number without it. `isAway` says that another mailbox was the present one then. `isFinished` says that the message is over and
 * that the library may have forgotten it: then it may hold the place until one read from the start, or hold nothing. */
export interface Dropped extends Shown {
  readonly at: number;
  readonly isLoose: boolean;
  readonly isAway: boolean;
  readonly isFinished: boolean;
}

const nameOf = ({ store, seq, id }: NumberedCopy & Partial<Pick<Shown, "id">>): string =>
  id === UNNAMED ? `${store}/${seq}/unnamed` : `${store}/${seq}`;

/** @internal A message that this reading has shown and that is not put off is on its way to the host, and no read brings it
 * sooner. */
export const isOnItsWay = (
  { copies, forgottenThrough, heard, link }: Facts,
  { id, store }: Pick<Shown, "id" | "store">,
  seq?: bigint
): boolean =>
  (heard.get(id)?.call ?? 0) >= forgottenThrough &&
  copies.some(
    (one) =>
      one.link === link &&
      !one.isPutOff &&
      !one.isPast &&
      one.store === store &&
      (seq === undefined || one.copy.seq === seq) &&
      one.copy.message_id === id
  );

/** @internal A word on a number under which the message is on its way holds nothing: that copy holds the place by itself. One on a
 * number that the service has said is settled holds it like any other, since the service's records can have gone back. */
export function shownIn(facts: Facts, copies: readonly Shown[]): Facts["dropped"] {
  const { newest, store, taken } = facts;
  const next = new Map(facts.dropped);
  for (const copy of copies)
    if (!isOnItsWay(facts, copy, copy.seq))
      next.set(nameOf(copy), {
        ...copy,
        at: newest,
        isLoose: copy.isLoose ?? false,
        isAway: store !== "" && copy.store !== store,
        isFinished: taken.get(copy.id)?.confirmed === "over",
      });
  return next;
}

export const without = (dropped: Facts["dropped"], copy: NumberedCopy): Facts["dropped"] =>
  new Map([...dropped].filter(([name]) => name !== nameOf(copy)));

/** @internal The page of a read from after the word settles each number that it goes over: the copy is hidden or gone. What any
 * page that counts shows is on its way to the host. A message that the host has open from this mailbox holds its numbers on,
 * whatever a page goes over. `open` names the mailbox of each. */
export const goneOver = (
  dropped: Facts["dropped"],
  page: {
    readonly store: string;
    readonly call: number;
    readonly after: bigint;
    readonly through: bigint;
    readonly shown: ReadonlySet<string>;
    readonly open: ReadonlyMap<string, string | undefined>;
  }
): Facts["dropped"] =>
  new Map(
    [...dropped].flatMap(([name, one]) => {
      const { id, store, seq, at } = one;
      if (store !== page.store) return [[name, one]];
      if (page.shown.has(id)) return [];
      if (page.call <= at || seq <= page.after || seq > page.through) return [[name, one]];
      if (!page.open.has(id)) return [];
      return [[name, { ...one, isLoose: page.open.get(id) !== store }]];
    })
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

/** @internal Those that hold it in each library, whatever it has forgotten. Where this mailbox has shown a copy under the number of
 * a word without a name, the library can take the two for one message, and need not hold it. */
export const holdingSurely = (facts: Facts): readonly Dropped[] =>
  holding(facts).filter(
    ({ id, isFinished, isLoose, isOfTwo, seq, store }) =>
      !isFinished &&
      !isLoose &&
      (isOfTwo ||
        !(
          id === UNNAMED && facts.copies.some((one) => one.store === store && one.copy.seq === seq)
        ))
  );

const missed = (facts: Facts, { open, refused }: Host): readonly Dropped[] =>
  facts.had.store === facts.store
    ? holdingSurely(facts).filter(
        ({ at, id, isAway, seq, store }) =>
          !(isAway && (facts.page?.call ?? 0) > at) &&
          seq <= facts.had.seq &&
          !isOnItsWay(facts, { id, store }) &&
          !refused.has(id) &&
          !open.some(({ name }) => name === id)
      )
    : [];

/** @internal A dropped copy at or below the library's own number needs a read from the start. One above it is reached by the next
 * ordinary read. */
export const isReadingHeld = (facts: Facts, host: Host): boolean => missed(facts, host).length > 0;

/** @internal The number that the read for such copies has to name as `reach`, so that a service which is a moment behind does not
 * answer that there is nothing. A word from another mailbox's time names none. */
export const highestMissed = (facts: Facts, host: Host): bigint =>
  missed(facts, host).reduce(
    (highest, { isAway, seq }) => (isAway || seq < highest ? highest : seq),
    0n
  );

/** @internal A word that came after the last page's read went out, on a number that this page did not reach, needs one read
 * more. The page of that read ends it, wherever it ends. */
export function isNumberAhead(facts: Facts): boolean {
  const { page } = facts;
  const reading = readingOf(facts);
  return (
    page !== undefined &&
    reading !== undefined &&
    holding(facts).some(
      ({ at, isFinished, seq }) => !isFinished && at >= page.call && seq > reading.seq
    )
  );
}

/** @internal The same read once more, where nothing has come since the last one but its page, and that page said all it had. A copy
 * of another mailbox than the present one asks for a read of its own, whatever its number. */
export function isReadAgain(
  facts: Facts,
  { reach }: Pick<SessionMailRequest, "reach">,
  text: string
): boolean {
  const { causes, open, page, progress, sent } = facts;
  const last = sent.get("mail");
  const reading = readingOf(facts);
  const isAskedFromAway = [...facts.dropped.values()].some(
    ({ at, isAway }) => isAway && page !== undefined && at >= page.call
  );
  return (
    page !== undefined &&
    reading !== undefined &&
    !isAskedFromAway &&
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
