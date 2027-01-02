import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a pause before the third answer of a row makes the next one longer",
    start: "idle",
    order:
      "the host changes a topic → another program follows a topic → list is answered → another program ends a topic → list is answered → time passes → the host changes another topic → list is answered → another program follows a topic → list is answered → another program ends a topic → list is answered → time passes → time passes",
  },
  {
    name: "the end names the list of an answer to a sign-in from before another log was heard",
    start: "a restored-topic save already finished",
    order:
      "the log and the records are restored → a copy comes live → the host ends the session → all is healed",
  },
  {
    name: "one read goes at once after a lost list's sign-in, also where a read hears no_list after the list did",
    start: "a read beside a lost list",
    order:
      "a new connection takes the place of the old one → list is answered → mail is answered → all is healed",
  },
  {
    name: "a page of an older try is dropped once a read has heard no_list",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "the newest list in both are restored → mail is answered → another program has stored a list → all is healed",
  },
  {
    name: "the end waits for no page where answered receipts have passed all that was handled",
    start: "a read for a gap",
    order:
      "the host handles the oldest → receipt is answered → the connection breaks → the host ends the session → all is healed",
  },
  {
    name: "a wait counts that a dropped page names for the mailbox that it says stands",
    start: "a mailbox that stands again behind mail from before the connection",
    order: "a copy comes live → the host puts off the newest → mail is answered with a wait",
  },
  {
    name: "a page of another mailbox keeps its order where the host has put off one of its messages",
    start: "a page half given",
    order:
      "the host puts off the newest → the mailboxes are restored → a message gets a second number → the host puts off the oldest → all is healed",
  },
  {
    name: "the host does not hear that mail moves before a page has come",
    start: "a late first page beside a newer try",
    order:
      "mail gets its late answer → receipt is answered → a new connection takes the place of the old one → the rights grow → time passes → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
