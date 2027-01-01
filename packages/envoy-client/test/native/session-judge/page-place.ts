import type {
  SessionMailPage,
  SessionMailRequest,
  SessionPlace,
} from "@legion/contracts/envoy-native";
import { SESSION } from "./context";
import type { Facts } from "./facts";
import type { SessionAnswer, SessionRequest } from "./types";

function isUnreadable(
  { gaps_full, more, retry_after_ms: wait, through }: SessionMailPage,
  after: SessionMailRequest["after"]
): boolean {
  if (gaps_full) return false;
  if (!more) return !through.has(SESSION) && wait === undefined;
  return ![...through].some(([session, { seq }]) => seq > (after.get(session) ?? -1n));
}

/** @internal A page that ends below the number that its read asked for, without a word on what follows, counts like one that says
 * `more`, but for a live copy: no word of the service holds that back (`isShort`). */
export interface HeardPage extends SessionMailPage {
  readonly isShort?: true;
}

export function heardAs(answer: SessionAnswer, { verb, request }: SessionRequest): SessionAnswer {
  if (verb !== "mail" || !("result" in answer) || !("copies" in answer.result)) return answer;
  const { result, request_id } = answer;
  const through = result.through.get(SESSION)?.seq;
  const isShort =
    !result.more &&
    result.gaps_full !== true &&
    result.retry_after_ms === undefined &&
    through !== undefined &&
    through < (request.reach ?? 0n);
  if (!isShort) return answer;
  const page: HeardPage = { ...result, more: true, isShort: true };
  return { request_id, result: page };
}

/** @internal A page of another mailbox than its read names, `other_mailbox` to a call that names none or that very mailbox, and a
 * page that says nothing count like no answer. */
export function isOfNoUse(answer: SessionAnswer, { verb, request }: SessionRequest): boolean {
  if (verb === "list") return false;
  const named = request.mailbox_id;
  if ("refusal" in answer)
    return (
      answer.refusal.code === "other_mailbox" &&
      (named === undefined || named === answer.refusal.mailbox_id)
    );
  if (verb !== "mail" || !("copies" in answer.result)) return false;
  return (
    (named !== undefined && named !== answer.result.mailbox_id) ||
    isUnreadable(answer.result, request.after)
  );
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
  if (shown === undefined) return facts;
  for (const { seq } of page.copies) if (seq <= shown) shown = seq > 0n ? seq - 1n : 0n;
  const place = shown;
  return {
    ...facts,
    confirmedPlace:
      page.mailbox_id === facts.store && place < facts.confirmedPlace
        ? place
        : facts.confirmedPlace,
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
