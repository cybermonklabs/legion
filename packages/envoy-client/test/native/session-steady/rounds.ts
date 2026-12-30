import { isRemoval } from "./lists";
import type { Paces, Sent, Setup } from "./play";

const PAUSED = 4;
const PAUSED_IN_TURN = 24;
const REFUSED_COPIES = 3;
const EACH_SECOND = 60;

const waitsForSecond = (names: readonly string[] = []): boolean =>
  names.some((name) => name.endsWith("for a second") || name.endsWith("for a millisecond"));

/** @internal How many calls of a kind may go in a minute once the pauses have grown.
 *
 * - A call that goes on without a good answer waits for its longest pause, which is 15 to 30 seconds.
 * - Where two answers come in turn, the good one sets that back, so each outage begins at 5 seconds again. That is two calls in 5
 *   seconds, for a shortest pause of half of it.
 * - Each of the three copies has a refusal of its own.
 * - A wait that the service names counts as it stands, and as a second where it is shorter. */
export function mostOf(setup: Setup, kind: Sent): number {
  const calls = kind === "refuse" ? REFUSED_COPIES : 1;
  if (kind !== "heartbeat" && waitsForSecond(setup[kind])) return EACH_SECOND * calls;
  const isInTurn = Object.values(setup).some((names) => names.length > 1);
  return (isInTurn ? PAUSED_IN_TURN : PAUSED) * calls;
}

const KINDS: readonly Sent[] = ["list", "mail", "receipt", "refuse", "heartbeat"];

/** @internal A read also goes for each receipt, refusal and heartbeat that names another mailbox. */
export const tooOften = (setup: Setup, paces: Paces): readonly Sent[] =>
  KINDS.filter((kind) => {
    const asks = kind === "mail" ? paces.receipt + paces.refuse + paces.heartbeat : 0;
    return paces[kind] > mostOf(setup, kind) + asks;
  });

/** @internal A round that is known, and why it stands. `setups` are orders of it, and each has to stay a round for as long as it stands
 * here. */
export interface KnownRound {
  readonly name: string;
  readonly reason: string;
  readonly kinds: readonly Sent[];
  readonly setups: readonly Setup[];
  readonly isOf: (setup: Setup) => boolean;
}

const BY_HEARTBEAT = "a removal by heartbeat";

/** Two topics in turn, the first of them one that the first call has not confirmed: else that answer ends the row. */
const FIRST_OTHER: Readonly<Record<string, string>> = {
  right: "T and U in turn",
  "a follow": "T and U in turn",
  [BY_HEARTBEAT]: "U and T in turn",
};

const NEW_STORES = [
  "a page of a new mailbox each time",
  "a new mailbox to each read, as a page or as a refusal",
];
const OTHER_STORES = [
  "refused, other_mailbox",
  "refused, a new mailbox each time",
  "the places of another mailbox",
  "the places of a new mailbox each time",
  "refused, the other one of two mailboxes",
  "the places of the other one of two mailboxes",
];

const removals = ({ list = [] }: Setup, status: string): boolean =>
  list.some((name) => isRemoval(name) && name.startsWith(status));

export const KNOWN_ROUNDS: readonly KnownRound[] = [
  {
    name: "a list that goes only for `saved` goes again at once where `stored` names another removal",
    reason:
      "Only a wrong service names a removal in the answer to each call. The pause for such a list comes with session list 48.",
    kinds: ["list", "mail"],
    setups: ["right", "a follow", BY_HEARTBEAT].flatMap((start) => [
      { list: [`stored, taken off ${FIRST_OTHER[start]}`], start: [start] },
      { list: ["stored, taken off a new topic each time"], start: [start] },
    ]),
    isOf: (setup) => removals(setup, "stored"),
  },
  {
    name: "the same where `changed` names another removal, and the first list went for one by heartbeat",
    reason: "It is the same list and the same missing pause.",
    kinds: ["list", "mail"],
    setups: ["U and T in turn", "a new topic each time"].map((what) => ({
      list: [`changed, taken off ${what}`],
      start: [BY_HEARTBEAT],
    })),
    isOf: (setup) => removals(setup, "changed") && setup.start?.[0] === BY_HEARTBEAT,
  },
  {
    name: "a read and a receipt go at once where each page comes from a mailbox that nobody has heard of",
    reason:
      "Each answer names a mailbox that is new, so the library has to go there. Only a wrong service does that. Two mailboxes in turn are no such round.",
    kinds: ["mail", "receipt"],
    setups: NEW_STORES.flatMap((mail) =>
      OTHER_STORES.map((receipt) => ({ mail: [mail], receipt: [receipt] }))
    ),
    isOf: ({ mail = [], receipt = [] }) =>
      mail.length > 0 &&
      receipt.length > 0 &&
      mail.every((name) => NEW_STORES.includes(name)) &&
      receipt.every((name) => OTHER_STORES.includes(name)),
  },
];

export const knownRound = (setup: Setup, kinds: readonly Sent[]): KnownRound | undefined =>
  KNOWN_ROUNDS.find(
    (round) => round.isOf(setup) && kinds.every((kind) => round.kinds.includes(kind))
  );

/** @internal The kinds of calls that go on too often in this play, less those of a known round. */
export function unknownRound(setup: Setup, paces: Paces): readonly Sent[] {
  const kinds = tooOften(setup, paces);
  return knownRound(setup, kinds) === undefined ? kinds : [];
}
