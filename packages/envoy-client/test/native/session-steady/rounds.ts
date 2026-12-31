import { isDeepStrictEqual } from "node:util";
import type { Paces, Part, Sent, Setup } from "./play";

const PAUSED = 4;
const PAUSED_TWICE = 10;
const PAUSED_IN_TURN = 24;
const REFUSED_COPIES = 3;
const EACH_SECOND = 60;
const WRONG: readonly Part[] = ["list", "mail", "receipt", "refuse", "heartbeat"];

const waitsForSecond = (names: readonly string[] = []): boolean =>
  names.some((name) => name.endsWith("for a second") || name.endsWith("for a millisecond"));

/** @internal How many calls of a kind may go in a minute once the pauses have grown.
 *
 * - A call that goes on without a good answer waits for its longest pause, which is 15 to 30 seconds.
 * - Where two answers come in turn, the good one sets that back, so each outage begins at 5 seconds again. That is two calls in 5
 *   seconds, for a shortest pause of half of it.
 * - Each of the three copies has a refusal of its own.
 * - Where two parts go wrong side by side, an answer in the one row, each 15 to 30 seconds, can begin the pause of the other anew:
 *   that is a call at once, one more for another mailbox, and those after 5 and 15 seconds.
 * - A wait that the service names counts as it stands, and as a second where it is shorter. */
export function mostOf(setup: Setup, kind: Sent): number {
  const calls = kind === "refuse" ? REFUSED_COPIES : 1;
  if (kind !== "heartbeat" && waitsForSecond(setup[kind])) return EACH_SECOND * calls;
  if (Object.values(setup).some((names) => names.length > 1)) return PAUSED_IN_TURN * calls;
  return (
    (WRONG.filter((part) => setup[part] !== undefined).length > 1 ? PAUSED_TWICE : PAUSED) * calls
  );
}

const KINDS: readonly Sent[] = ["list", "mail", "receipt", "refuse", "heartbeat"];

export const tooOften = (setup: Setup, paces: Paces): readonly Sent[] =>
  KINDS.filter((kind) => paces[kind] > mostOf(setup, kind));

/** @internal A pace above the limit that is known, and why it stands. `setups` are plays of it, and each has to stay above the limit for
 * as long as it stands here. `most` is the pace of the fastest one: a faster play is no known round. */
export interface KnownRound {
  readonly name: string;
  readonly reason: string;
  readonly kinds: readonly Sent[];
  readonly most: number;
  readonly setups: readonly Setup[];
  readonly isOf: (setup: Setup) => boolean;
}

const NEW_STORES = [
  "a page of a new mailbox each time",
  "a new mailbox to each read, as a page or as a refusal",
];
const REFUSED_ELSEWHERE = [
  "refused, other_mailbox",
  "refused, a new mailbox each time",
  "refused, the other one of two mailboxes",
];
const OTHER_STORES = [
  ...REFUSED_ELSEWHERE,
  "the places of another mailbox",
  "the places of a new mailbox each time",
  "the places of the other one of two mailboxes",
];
const EACH_WAITS = {
  list: ["stored, and each topic has to wait"],
  start: ["a follow each minute"],
};

export const KNOWN_ROUNDS: readonly KnownRound[] = [
  {
    name: "a read and its receipt go on where each page comes from a mailbox that nobody has heard of",
    reason:
      "Each answer names a mailbox that is new, so the library has to go there. Only a wrong service does that, and the bound on all calls leaves 24 a minute, half of them reads. Two mailboxes in turn are no such round.",
    kinds: ["mail", "receipt"],
    most: 12,
    setups: NEW_STORES.flatMap((mail) => [
      ...OTHER_STORES.map((receipt) => ({ mail: [mail], receipt: [receipt] })),
      ...REFUSED_ELSEWHERE.map((refuse) => ({ mail: [mail], refuse: [refuse], word: ["never"] })),
    ]),
    isOf: ({ mail = [], receipt = [], refuse = [] }) =>
      mail.length > 0 &&
      receipt.length + refuse.length > 0 &&
      mail.every((name) => NEW_STORES.includes(name)) &&
      [...receipt, ...refuse].every((name) => OTHER_STORES.includes(name)),
  },
  {
    name: "each topic that has to wait goes again by itself",
    reason:
      "The service names a wait for each topic, and a topic goes again after its own. Nine topics with 40 seconds each are up to 14 calls in a minute.",
    kinds: ["list"],
    most: 14,
    setups: [EACH_WAITS],
    isOf: (setup) => isDeepStrictEqual(setup, EACH_WAITS),
  },
];

export const knownRound = (setup: Setup, paces: Paces): KnownRound | undefined =>
  KNOWN_ROUNDS.find(
    ({ isOf, kinds, most }) =>
      isOf(setup) &&
      tooOften(setup, paces).every((kind) => kinds.includes(kind) && paces[kind] <= most)
  );

/** @internal The kinds of calls that go on too often in this play, less those of a known round. */
export function unknownRound(setup: Setup, paces: Paces): readonly Sent[] {
  return knownRound(setup, paces) === undefined ? tooOften(setup, paces) : [];
}
