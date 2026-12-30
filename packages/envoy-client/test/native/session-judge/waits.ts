import type { Facts } from "./facts";
import type { Moment } from "./removals";

/** @internal A wait that the service has named, and which one of those that pages have named it was. */
export interface NamedWait {
  readonly call: number;
  readonly at: number;
  readonly ms: number;
  readonly nth?: number;
}

export function waitUntil({ at, ms }: Pick<NamedWait, "at" | "ms">): number {
  return at + Math.max(1_000, Math.min(86_400_000, ms));
}

/** @internal A named wait is at most a quarter longer. */
export const longestUntil = (wait: NamedWait): number =>
  wait.at + (waitUntil(wait) - wait.at) * 1.25;

/** @internal No answer and no new connection shortens a wait that the service has named, and the longest one counts. */
export function longestOf(waits: Facts["waits"], key: string, wait: NamedWait): Facts["waits"] {
  const before = waits.get(key);
  return before !== undefined && waitUntil(before) > waitUntil(wait)
    ? waits
    : new Map(waits).set(key, wait);
}

const PAGE = "page ";

/** @internal The key of the wait that a page has named for this mailbox. */
export const pageOf = (store: string): string => `${PAGE}${store}`;

/** @internal The key of a wait that the answer to an older try has named. It may count, or be lost like that answer. */
export const olderOf = (key: string): string => `older ${key}`;

/** @internal What may hold the calls with this key: the wait that the service named for them, also in the answer to an older try, and
 * for the reads each that a page has named. One of a page of another mailbox is kept only while that mailbox may be the present
 * one. */
export const waitsFor = ({ waits }: Pick<Facts, "waits">, of: string): readonly NamedWait[] =>
  [...waits].flatMap(([key, wait]) =>
    key === of || key === olderOf(of) || (of === "mail" && key.startsWith(PAGE)) ? [wait] : []
  );

/** @internal The library may go by the word that has named the present mailbox, and then only a page of a later read can hold the
 * reads with the wait of another one. */
export const surelyWaits = (facts: Facts): readonly NamedWait[] =>
  [...facts.waits].flatMap(([key, wait]) =>
    key === "mail" ||
    key === pageOf(facts.store) ||
    (key.startsWith(PAGE) && wait.call > facts.storeFrom)
      ? [wait]
      : []
  );

/** @internal Without the waits that pages have named for other mailboxes than this one. */
export const waitsAt = (waits: Facts["waits"], store: string): Facts["waits"] =>
  new Map([...waits].filter(([key]) => !key.startsWith(PAGE) || key === pageOf(store)));

/** @internal A heartbeat, or an answer `other_mailbox`, ends the wait of a page that had come before that call went out and that names
 * another mailbox. */
export function endsWaits(facts: Facts, store: string, sent: Moment): Facts {
  return {
    ...facts,
    waits: new Map(
      [...facts.waits].filter(
        ([key, { nth }]) =>
          !key.startsWith(PAGE) || key === pageOf(store) || nth === undefined || nth > sent.waits
      )
    ),
  };
}
