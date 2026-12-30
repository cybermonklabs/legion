import type { Statement } from "../judging";

/** What a broken client does wrong, by the row of the statement that has to find it. */
export const FLAWS = {
  given: ["takes all below its number for handled"],
  order: ["gives a later copy first"],
  once: ["forgets the open calls at a new mailbox"],
  rights: ["gives the rest of the old page"],
  live: ["looks at the number before alone", "reads for each live copy"],
  "as it is": ["takes the whole page for unreadable", "opens a kind that it does not know"],
  "put off": ["gives it again from memory on a new connection", "never gives it again"],
  read: ["waits for the next heartbeat", "reads at each heartbeat"],
  reach: ["reads without reach", "forgets the number of a copy that a reset dropped"],
  after: ["asks from its old number after not now"],
  "first answer": ["takes in both answers"],
  place: ["names the highest that is handled", "waits with the receipt until the next copy"],
  handled: ["names the copy that it refused", "names the place as handled"],
  "first page": ["sends the waiting receipt at once"],
  refusal: ["refuses before the save", "waits for refused for ever"],
  gap: ["confirms on delivery", "reads only for a higher number"],
  "sign-in": ["reads first", "sends the change with the sign-in", "stops at changed"],
  wish: ["strikes the change at any answer", "ends the newer wish with the older answer"],
  "whole list": ["sends the whole list at each start", "sends it before the mark is saved"],
  save: ["saves the list without its number", "never repeats a failed save"],
  told: ["tells a taken-off topic at each heartbeat", "is silent about a taken-off topic"],
  "add back": [
    "asks the host only after no_list",
    "holds the sign-in for a later save",
    "signs in although nothing was owed",
  ],
  "the mark": [
    "never ends the mark",
    "ends the mark with the first gap",
    "takes a word that is not saved for the end",
  ],
  "list in the end": ["sends its whole list over another program's"],
  waits: ["repeats at once", "waits five minutes", "waits thirty days"],
  "one at a time": ["sends a receipt for each copy"],
  heartbeat: ["names the last buffered copy", "drops the whole answer for a bad mail part"],
  standstill: ["counts anew on each connection", "stays silent since heartbeats are answered"],
  stop: ["starts the next copy", "waits past the bound"],
  "end for good": ["answers a late heartbeat with its whole list"],
} as const satisfies Readonly<Record<Statement, readonly string[]>>;

/** The same for each half of a statement for which its row names no client. */
export const MORE_FLAWS = {
  order: ["gives one copy at a time"],
  once: ["takes all up to the last handled message for done"],
  rights: ["takes what was hidden before for handled"],
  live: ["leaves a live copy to the next heartbeat"],
  reach: ["reaches for more than it has heard of"],
  "first page": ["forgets the receipt that waits for a new connection"],
  refusal: ["never refuses"],
  "sign-in": ["signs in without the word start"],
  wish: ["sends no change"],
  "whole list": ["sends an empty whole list"],
  "list in the end": ["reads no list of another program"],
  heartbeat: ["names no copy in its heartbeat"],
  standstill: ["tells of a standstill after a minute"],
  stop: ["stops without a word to the service", "ends while its sign-in is out"],
  "end for good": ["ends its presence alone"],
  after: ["asks from the highest number that it has heard of"],
} as const satisfies Readonly<Partial<Record<Statement, readonly string[]>>>;

export type Flaw =
  | (typeof FLAWS)[Statement][number]
  | (typeof MORE_FLAWS)[keyof typeof MORE_FLAWS][number];
