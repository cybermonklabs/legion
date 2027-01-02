import type { SessionMailPage } from "@legion/contracts/envoy-native";
import type { Facts } from "./facts";
import type { Moment } from "./removals";

/** @internal A wait that the service has named, and which one of those that pages have named it was. */
export interface NamedWait {
  readonly call: number;
  readonly at: number;
  readonly ms: number;
  readonly nth?: number;
  /** @internal The message of a refusal: its wait belongs to no mailbox. */
  readonly target?: string | undefined;
  /** @internal The library had gone by another mailbox when the page came or since, which ends this wait. */
  readonly isPast?: boolean;
}

export function waitUntil({ at, ms }: Pick<NamedWait, "at" | "ms">): number {
  return at + Math.max(1_000, Math.min(86_400_000, ms));
}

/** @internal A named wait is at most a quarter longer. */
export const longestUntil = (wait: Pick<NamedWait, "at" | "ms">): number =>
  wait.at + (waitUntil(wait) - wait.at) * 1.25;

/** @internal No answer and no new connection shortens a wait that the service has named, and the longest one counts. */
export function longestOf(waits: Facts["waits"], key: string, wait: NamedWait): Facts["waits"] {
  const before = waits.get(key);
  return before !== undefined && waitUntil(before) > waitUntil(wait)
    ? waits
    : new Map(waits).set(key, wait);
}

const PAGE = "page ";

const isPageOf = (key: string, store: string): boolean => key.startsWith(`${PAGE}${store}/`);

/** @internal The name of a wait without the running number of its page. */
export const waitName = (key: string): string =>
  key.startsWith(PAGE) ? key.slice(0, key.lastIndexOf("/")) : key;

/** @internal Each page names a wait of its own for its mailbox. One that is over before that of a newer page says nothing more. */
export function withPage(waits: Facts["waits"], store: string, wait: NamedWait): Facts["waits"] {
  const kept = [...waits].filter(
    ([key, one]) => !isPageOf(key, store) || waitUntil(one) > waitUntil(wait)
  );
  return new Map([...kept, [`${PAGE}${store}/${wait.nth}`, wait]]);
}

export const isPageWaiting = ({ store, waits }: Pick<Facts, "store" | "waits">, now: number) =>
  [...waits].some(([key, wait]) => isPageOf(key, store) && waitUntil(wait) > now);

/** @internal The last page has said that it is not the end of the mail, so the next one is owed. Until that has come the library hands on
 * no live copy, also where the wait of the page is over and a sign-in holds the read. */
export const isPageOpen = ({ fullOn, page }: Pick<Facts, "fullOn" | "page">): boolean =>
  fullOn !== undefined ||
  (page?.page.more === true && page.page.isShort !== true) ||
  page?.page.retry_after_ms !== undefined;

/** @internal The key of a wait that the answer to an older try has named. It may count, or be lost like that answer. */
export const olderOf = (key: string): string => `older ${key}`;

/** @internal What surely holds this call: the wait that the service has named for it, and for a refusal also one that it has named
 * for its message under another mailbox. */
export const waitsOfCall = (
  { waits }: Pick<Facts, "waits">,
  of: string,
  target: string | undefined
): readonly NamedWait[] =>
  [...waits].flatMap(([key, wait]) =>
    key === of || (target !== undefined && wait.target === target) ? [wait] : []
  );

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
    (isPageOf(key, facts.store) && wait.isPast !== true) ||
    (key.startsWith(PAGE) && wait.call > facts.storeFrom)
      ? [wait]
      : []
  );

/** @internal Without the waits that pages have named for other mailboxes than this one. */
export const waitsAt = (waits: Facts["waits"], store: string, isPast = false): Facts["waits"] =>
  new Map(
    [...waits].flatMap(([key, wait]) => {
      if (!key.startsWith(PAGE)) return [[key, wait]];
      return isPageOf(key, store) ? [[key, isPast ? { ...wait, isPast } : wait]] : [];
    })
  );

/** @internal A page ends the waits that its own read has waited out, and those of other mailboxes. One that this mailbox has named since that
 * read went out holds the next read all the same. */
export const waitsStill = (waits: Facts["waits"], store: string, sent: Moment): Facts["waits"] =>
  new Map(
    [...waits].filter(
      ([key, { isPast, nth = 0 }]) =>
        !key.startsWith(PAGE) || (isPageOf(key, store) && isPast !== true && nth > sent.waits)
    )
  );

/** @internal A heartbeat, or an answer `other_mailbox`, ends the wait of a page that had come before that call went out and that names
 * another mailbox. */
export function endsWaits(facts: Facts, store: string, sent: Moment): Facts {
  return {
    ...facts,
    waits: new Map(
      [...facts.waits].filter(
        ([key, { nth }]) =>
          !key.startsWith(PAGE) || isPageOf(key, store) || nth === undefined || nth > sent.waits
      )
    ),
  };
}

/** @internal The wait of a page counts also where the page gives nothing. It belongs to the mailbox that the page
 * names, also while none is known. */
export function namedWait(
  { namedWaits, waits }: Facts,
  call: number,
  { mailbox_id, retry_after_ms: ms }: SessionMailPage,
  now: number
): Pick<Facts, "namedWaits" | "waits"> {
  if (ms === undefined) return { namedWaits, waits };
  const nth = namedWaits + 1;
  return {
    namedWaits: nth,
    waits: withPage(waits, mailbox_id, { call, at: now, ms, nth }),
  };
}
