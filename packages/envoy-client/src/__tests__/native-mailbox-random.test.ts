import { expect, test } from "bun:test";
import { type Event, played, searchMailbox } from "../../test/native/mailbox-order-search";

test.each([
  { seed: 1, count: 250, steps: 12 },
  { seed: 100_000, count: 120, steps: 24 },
  { seed: 200_000, count: 40, steps: 60 },
])(
  "rules 1 to 5 and 9: mail, reads, receipts and gaps keep every statement in $count orders of $steps events",
  (run) => {
    expect([...searchMailbox(run)]).toEqual([]);
  }
);

test.each<{ name: string; order: readonly Event[] }>([
  {
    name: "rule 1: a message that stays open over two moves is not given again",
    order: [
      "a message is stored",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "the mailboxes are restored",
      "a lost message is copied again",
      "a heartbeat is answered",
      "the mailboxes are restored",
      "a heartbeat is answered",
      "a lost message is copied again",
      "the first message is copied again",
      "the first message is copied again",
      "a copy is hidden",
      "the read is asked",
      "the read is judged",
      "a lost list is stored again",
      "the read is answered",
      "a hidden copy comes to light",
      "the host handles the first",
    ],
  },
  {
    name: "rule 1: a message that is handled after its mailbox was left is not given again on the way back",
    order: [
      "a message is stored",
      "the mailboxes are restored",
      "a message is stored",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "a copy of the mailbox before comes late",
      "a live copy is lost",
      "a live copy is lost",
      "a live copy arrives",
      "the host handles the last",
      "the read is asked",
      "the read is judged",
      "the read is answered",
    ],
  },
  {
    name: "rule 4: the place falls back to the end of what was finished before a copy that comes to light",
    order: [
      "a message is stored",
      "the read is asked",
      "the read is judged",
      "the read is answered",
      "the host handles the first",
      "the receipt is asked",
      "the receipt reaches the service",
      "the receipt is answered",
      "a message is stored",
      "a live copy is lost",
      "a live copy arrives",
      "the host handles the first",
      "a message is stored",
      "a copy is hidden",
      "a copy is hidden",
      "a copy is hidden",
      "a heartbeat is answered",
      "the read is asked",
      "the read is judged",
      "the read is asked once more",
      "a hidden copy comes to light",
      "a hidden copy comes to light",
      "a hidden copy comes to light",
      "the read is judged",
      "the read is answered",
      "the read is answered",
      "the receipt is asked",
    ],
  },
])("$name", ({ order }) => {
  expect(played(order)).toEqual([]);
});
