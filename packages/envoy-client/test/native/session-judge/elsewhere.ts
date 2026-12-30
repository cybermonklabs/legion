import type { Facts } from "./facts";
import { pauseOf } from "./receipts";
import type { SessionAnswer, SessionRequest } from "./types";

/** @internal How many calls of one kind in a row that named one mailbox have heard of another one, and when the last of them did.
 * Calls that were out together may count once or each. `newest` is the newest call when that count last grew. */
export interface Elsewhere {
  readonly at: number;
  readonly least: number;
  readonly most: number;
  readonly newest: number;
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

/** @internal Only an answer that says how such a call went ends its pauses, also where the library has gone on to the other mailbox
 * in between. */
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
    return { ...after, elsewhere: new Map([...after.elsewhere].filter(([one]) => one !== name)) };
  }
  const { least = 0, most = 0, newest = 0 } = known ?? {};
  const isAgain = call > newest;
  return {
    ...after,
    elsewhere: new Map(after.elsewhere).set(name, {
      at: now,
      least: least + Number(isAgain),
      most: most + 1,
      newest: isAgain ? after.newest : newest,
      link: after.link,
    }),
  };
}

/** @internal When the next call of this kind may go to this mailbox, and when it has to. A new connection lets one go at once. */
export function elsewhereUntil(
  { elsewhere, link }: Pick<Facts, "elsewhere" | "link">,
  kind: Kind,
  store: string
): { readonly least: number; readonly most: number } {
  const known = elsewhere.get(nameOf(kind, store));
  if (known === undefined || known.link !== link) return { least: 0, most: 0 };
  return {
    least: known.at + pauseOf({ tries: known.least }),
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
