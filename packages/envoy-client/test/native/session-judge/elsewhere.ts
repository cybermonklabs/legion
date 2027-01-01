import type { Facts } from "./facts";
import { pauseOf } from "./receipts";
import type { SessionAnswer, SessionRequest } from "./types";

/** @internal How many calls of one kind in a row that named one mailbox have heard of another one, and when the last of them did.
 * Calls that were out together may count once or each. `newest` is the newest call when that count last grew, and `last` the newest
 * one that has heard so. `link` is the connection on which one of them last heard so or went. */
export interface Elsewhere {
  readonly at: number;
  readonly least: number;
  readonly most: number;
  readonly newest: number;
  readonly last: number;
  readonly link: number;
}

type Kind = "mail" | "receipt" | "refuse";

/** @internal A pause is longer by a random part of up to a quarter. */
export const LONGEST_PART = 1.25;

const nameOf = (kind: Kind, store: string): string => `${kind} ${store}`;

function namingOf({ verb, request }: SessionRequest) {
  return verb === "list" || request.mailbox_id === undefined
    ? undefined
    : { name: nameOf(verb, request.mailbox_id), store: request.mailbox_id };
}

/** @internal By when the next read has to go after those in a row that have found no list. */
export const noListUntil = ({ refusedReads }: Pick<Facts, "refusedReads">): number =>
  refusedReads.at + pauseOf(refusedReads) * LONGEST_PART;

/** @internal Only an answer that says how such a call went ends its pauses, also where the library has gone on to the other mailbox
 * in between. After an answer to an older try than the last that heard so they may go on, since a later answer to another try may
 * count like a lost one. */
export function hearsElsewhere(
  before: Facts,
  after: Facts,
  call: number,
  answer: SessionAnswer,
  now: number
): Facts {
  const asked = before.open.get(call);
  const naming = asked && namingOf(asked.request);
  if (naming === undefined || after.open.has(call)) return after;
  const { name, store } = naming;
  const known = after.elsewhere.get(name);
  const heard = "refusal" in answer ? answer.refusal : answer.result;
  const isOther = "mailbox_id" in heard && heard.mailbox_id !== store;
  if (!isOther) {
    if (known === undefined || "refusal" in answer) return after;
    const others = [...after.elsewhere].filter(([one]) => one !== name);
    return {
      ...after,
      elsewhere: new Map(call > known.last ? others : [...others, [name, { ...known, least: 0 }]]),
    };
  }
  const { least = 0, most = 0, newest = 0, last = 0 } = known ?? {};
  const isAgain = call > newest;
  return {
    ...after,
    elsewhere: new Map(after.elsewhere).set(name, {
      at: now,
      least: least + Number(isAgain),
      most: most + 1,
      newest: isAgain ? after.newest : newest,
      last: Math.max(call, last),
      link: after.link,
    }),
  };
}

/** @internal The one receipt or refusal that a new connection lets go within the pause has gone. */
export function sentElsewhere(facts: Facts, request: SessionRequest): Facts {
  const name = namingOf(request)?.name;
  const known = name === undefined ? undefined : facts.elsewhere.get(name);
  return name === undefined || known === undefined || known.link === facts.link
    ? facts
    : { ...facts, elsewhere: new Map(facts.elsewhere).set(name, { ...known, link: facts.link }) };
}

/** @internal When the next call of this kind may go to this mailbox, and when it has to. On a new connection a receipt and a refusal may
 * go at once, one time, or wait. The pause runs on for all others, since the first read of the connection names no mailbox. */
export function elsewhereUntil(
  { elsewhere, link }: Pick<Facts, "elsewhere" | "link">,
  kind: Kind,
  store: string
): { readonly least: number; readonly most: number } {
  const known = elsewhere.get(nameOf(kind, store));
  if (known === undefined) return { least: 0, most: 0 };
  const isFree = kind !== "mail" && known.link !== link;
  return {
    least: isFree ? 0 : known.at + pauseOf({ tries: known.least }),
    most: known.at + pauseOf({ tries: known.most }) * LONGEST_PART,
  };
}

export function elsewhereFaults(
  facts: Facts,
  request: SessionRequest,
  now: number
): readonly string[] {
  if (request.verb === "list" || request.request.mailbox_id === undefined) return [];
  return now < elsewhereUntil(facts, request.verb, request.request.mailbox_id).least
    ? [
        `calls: a call that has heard of another mailbox goes again before its pause (${request.verb})`,
      ]
    : [];
}
