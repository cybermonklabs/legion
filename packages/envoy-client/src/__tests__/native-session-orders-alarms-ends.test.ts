import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "the end goes though the repeat of a receipt is out, where the answer to an older try has confirmed the place",
    start: "a place whose tries before the last are answered lower",
    order: "time passes → the host ends the session → all is healed",
  },
  {
    name: "the end goes after no_list to the newer of two sign-ins that are out",
    start: "a whole list beside an unsaved removal",
    order:
      "list is answered → the log and the records are restored → time passes → heartbeat is answered → the host ends the session → list is answered",
  },
  {
    name: "a wait counts that the page of another mailbox names after the late page of an older try",
    start: "a second word on a mailbox that stands again behind an older page",
    order: "time passes → mail gets its late answer → mail is answered with a wait",
  },
  {
    name: "a reading that began anew names a number as reach that an older page had reached",
    start: "a late first page beside a newer try",
    order:
      "mail is answered → a copy is stored, and its live copy is lost → the newest list in both are restored → a copy comes live → a copy of another project is stored → mail gets its late answer → all is healed",
  },
  {
    name: "a message with an answered refusal is finished in the next mailbox too",
    start: "a full row",
    order:
      "the host refuses the oldest → refuse is answered → receipt is answered with a lower place → the mailboxes are restored → all is healed",
  },
  {
    name: "a refusal under a number that only a page has shown settles its message",
    start: "a page half given",
    order:
      "the host changes a topic → the newest list in both are restored → another program ends a topic → another program has handled a copy → a handled message gets a second number → the host refuses the oldest → the program starts anew → all is healed",
  },
  {
    name: "a refused change that the host still has to save is nothing left to send",
    start: "a removal on its way to the host",
    order:
      "the host changes another topic → list is answered, and its topics have to wait → list is answered as too long → another program follows a topic → the rights grow → all is healed",
  },
  {
    name: "a page that ends the mark counts for the sign-in that was owed while its read was out",
    start: "a whole list beside all else",
    order:
      "a copy is stored, and its live copy is late → the log and the records are restored → list is answered, and its topics have to wait → a late live copy comes → list is answered, and its topics have to wait → list is answered late, and its topics have to wait → all is healed",
  },
  {
    name: "a page that brings only a new gap moves the reads",
    start: "a read for a gap",
    order:
      "a copy comes live → a handled message gets a second number → mail is answered with more → time passes → all is healed",
  },
  {
    name: "no_list to a read from before the recovery begins no second one beside its whole list",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "the host follows the name of its subagent → the log and the records are restored → mail is answered late → mail gets its late answer → list is answered, and its first topic is refused → mail is answered from behind → time passes → all is healed",
  },
  {
    name: "the end waits for no receipt of a place behind which the host has handled nothing",
    start: "a late first page beside a newer try",
    order:
      "mail is answered → mail gets its late answer → the host ends the session → all is healed",
  },
  {
    name: "the end waits for no receipt whose place a page from the start has taken back since",
    start: "a whole list beside all else",
    order:
      "the host puts off the oldest → list is answered, and its topics have to wait → the host ends the session → all is healed",
  },
  {
    name: "the end waits for no receipt that needs a page behind a sign-in that goes no more",
    start: "a whole list beside all else",
    order:
      "mail is answered late → the host ends the session → the mailboxes are restored → mail gets its late answer → all is healed",
  },
  {
    name: "the end may wait for a second sign-in though an older try has its answer",
    start: "a whole list beside all else",
    order:
      "mail is answered → time passes → list is answered late, and its topics have to wait → the host ends the session → all is healed",
  },
  {
    name: "a log that is named once more begins a sign-in without the pause of the list before",
    start: "an ask for the list beside a whole one",
    order:
      "the log are restored → a copy comes live → the host names its whole list → a copy comes live → all is healed",
  },
  {
    name: "a list that asks for nothing ends the row of overtaken lists, also while the mark stands",
    start: "a whole list beside all else",
    order:
      "list is answered, and its first topic is refused → another program ends a topic → heartbeat is answered → list is answered → the host follows the name of its subagent → another program has stored a list → all is healed",
  },
  {
    name: "a removal that waits for its save ends the row of overtaken lists",
    start: "a removal on its way to the host",
    order:
      "list is answered late, and its topics have to wait → the host has saved → another program follows a topic → time passes → the service takes a topic off → list is answered → another program has stored a list → all is healed",
  },
  {
    name: "the wait of a page holds the reads once its mailbox is the present one",
    start: "the first page on its way",
    order:
      "the mailboxes are restored → time passes → mail gets its late answer → a copy is stored, and its live copy is late → mail is answered with a wait → all is healed",
  },
  {
    name: "the wait of a page counts while no mailbox is known",
    start: "a late first page beside a newer try",
    order:
      "the connection breaks → the log and the records are restored → the host changes a topic → a connection stands → list is answered, and its topics have to wait → mail is answered with a wait → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
