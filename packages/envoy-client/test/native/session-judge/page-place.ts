import type {
  SessionMailPage,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import type { Facts } from "./facts";

/** @internal A page that says `more` has to come further for one mailbox at least, or to name one for which its read had no
 * number. A page that says nothing of the own mailbox has to say `more` or to name a wait. */
export function isUnreadable(
  { more, retry_after_ms: wait, through }: SessionMailPage,
  after: SessionMailRequest["after"]
): boolean {
  if (!more) return !through.has(SESSION) && wait === undefined;
  return ![...through].some(([session, { seq }]) => seq > (after.get(session) ?? -1n));
}

export const spotOf = (store: string, { seq, log_id, log_seq }: SessionPlace): string =>
  `${store}/${seq}/${log_id}/${log_seq}`;

/** @internal A receipt names no place below the one that the service has confirmed. */
export function isPassed({ confirmedPlace, store }: Facts, spot: string): boolean {
  const [of = "", seq = "0"] = spot.split("/");
  return of !== store || BigInt(seq) < confirmedPlace;
}

/** @internal The entry of a gap inside a page has no place in the log, so only the end of a page or a copy gives one. */
export function toldSpots(
  { spots }: Facts,
  { copies, mailbox_id: store, through }: SessionMailPage
): ReadonlySet<string> {
  const end = through.get(SESSION);
  const told = [...copies, ...(end === undefined ? [] : [end])];
  return new Set([...spots, ...told.map((place) => spotOf(store, place))]);
}

/** @internal A page from the start limits the answered place and every receipt already on its way, even when dropped. */
export function lowerPlace(facts: Facts, page: SessionMailPage): Facts {
  let shown = page.through.get(SESSION)?.seq;
  if (shown === undefined || page.mailbox_id !== facts.store) return facts;
  for (const { seq } of page.copies) if (seq <= shown) shown = seq > 0n ? seq - 1n : 0n;
  const place = shown;
  return {
    ...facts,
    confirmedPlace: place < facts.confirmedPlace ? place : facts.confirmedPlace,
    open: new Map(
      [...facts.open].map(([call, asked]) => [
        call,
        asked.request.verb === "receipt" && asked.request.request.mailbox_id === page.mailbox_id
          ? {
              ...asked,
              shown: asked.shown === undefined || place < asked.shown ? place : asked.shown,
            }
          : asked,
      ])
    ),
  };
}
