import { type Event, READ } from "./mailbox-order-events";

interface Run {
  readonly name: string;
  readonly order: readonly Event[];
}

const AWAY: readonly Event[] = [
  "a message is stored",
  ...READ,
  "the mailboxes are restored",
  "a heartbeat is answered",
  ...READ,
];
const WORD: readonly Event[] = ["a copy of the mailbox before comes late", "a live copy arrives"];
const PAGE: readonly Event[] = ["the read is judged", "the read is answered"];

export const LEFT_RUNS: readonly Run[] = [
  {
    name: "rule 2: a second word on a left mailbox while the read is out brings one more read",
    order: [...AWAY, "a live copy arrives", "the read is asked", ...WORD, ...PAGE],
  },
  {
    name: "rule 2: the read after such a word names no number, though one is unread",
    order: [
      ...AWAY,
      "a live copy arrives",
      "the read is asked",
      "the read is judged",
      "a message is stored",
      "a message is stored",
      "a live copy is lost",
      "a live copy arrives",
      ...WORD,
      "the read is answered",
    ],
  },
  {
    name: "rule 2: the second word may name another mailbox that was left",
    order: [
      ...AWAY,
      "a message is stored",
      "the mailboxes are restored",
      "a heartbeat is answered",
      ...READ,
      "a live copy arrives",
      "the read is asked",
      "a live copy arrives",
      ...PAGE,
    ],
  },
  {
    name: "rule 2: mail of a left mailbox that is back waits for no heartbeat",
    order: [
      ...AWAY,
      "a live copy arrives",
      "the read is asked",
      "the read is judged",
      "the mailbox before comes back",
      "a message is stored",
      "a live copy arrives",
      "the read is answered",
    ],
  },
];
