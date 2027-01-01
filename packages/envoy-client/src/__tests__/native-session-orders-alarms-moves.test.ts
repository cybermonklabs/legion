import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "no_list to a read from before the present mailbox may count like a lost answer",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered by another copy of the service → the newest list in both are restored → an older mail is answered → another program has stored a list",
  },
  {
    name: "the answer to a refusal from before the present mailbox may count like a lost one",
    start: "a read for a gap",
    order:
      "the host refuses the oldest → mail is answered by another copy of the service → mail is answered → refuse is answered late",
  },
  {
    name: "a copy that is given again from memory moves no number of a newer reading",
    start: "a read for a gap",
    order:
      "mail is answered by another copy of the service → mail is answered → the host handles the oldest → a copy comes live → heartbeat is answered by another copy of the service → the host puts off the newest",
  },
  {
    name: "an older page counts once the host has a copy of it",
    start: "a page half given",
    order:
      "the host handles the newest → the host refuses the oldest → receipt is answered by another copy of the service → a new connection takes the place of the old one → mail is answered → the log and the records are restored → mail is answered by another copy of the service → another program follows a topic → the host changes another topic",
  },
  {
    name: "the reading from the start is over with the page that ends in its mailbox",
    start: "a read service behind open mail",
    order:
      "the rights grow → a message gets a second number → a connection stands → the log and the records are restored → the host puts off the newest",
  },
  {
    name: "what a page has shown since the mailbox came back is put off like any copy",
    start: "a handled copy beside two open ones",
    order:
      "receipt is answered by another copy of the service → mail is answered from behind → a new connection takes the place of the old one → the host puts off the oldest → the records are restored",
  },
  {
    name: "a receipt that an older try has confirmed holds no end",
    start: "a late first page beside a newer try",
    order:
      "a handled message gets a second number → mail gets its late answer → time passes → the host ends the session",
  },
  {
    name: "a list whose pause is over without a connection goes with the next one",
    start: "the first page on its way",
    order:
      "another program follows a topic → the host changes another topic → list is answered, and its topics have to wait → the service takes a topic off → list is answered, and its topics have to wait → the connection breaks → time passes",
  },
  {
    name: "a save belongs to the answer that came first where two name one list",
    start: "a whole list beside an unsaved removal",
    order:
      "a copy is stored, and its live copy is late → the log and the records are restored → list is answered, and its first topic is refused → the host follows the name of its subagent → the host cannot save → list is answered, and its topics have to wait → a late live copy comes",
  },
  {
    name: "a page of another mailbox than the one that stands leaves a doubt over the next connection",
    start: "a late first page beside a newer try",
    order:
      "the mailboxes are restored → a copy is stored, and its live copy is late → time passes → an older mail is answered → mail gets its late answer → the connection breaks",
  },
  {
    name: "the wait of a page is over where the library had gone by another mailbox",
    start: "a late first page beside a newer try",
    order:
      "heartbeat is answered by another copy of the service → a copy is stored, and its live copy is lost → mail is answered with a wait → a copy comes live",
  },
  {
    name: "a page of an older try leaves a refused read to the next regular heartbeat",
    start: "a refused read whose mail has all come",
    order: "mail is answered by another copy of the service",
  },
  {
    name: "a copy put off before the connection holds the first read for its 5 seconds",
    start: "a full row",
    order: "the connection breaks → the host puts off the oldest",
  },
  {
    name: "a recovery ends the pause of a read whose answer was of no use",
    start: "a read for a gap",
    order:
      "mail is answered for another mailbox than it names → the log and the records are restored",
  },
  {
    name: "the answer to an older receipt ends the pause of one whose answer was of no use",
    start: "a handled copy beside two open ones",
    order: "time passes → receipt hears of the mailbox that it names",
  },
  {
    name: "the page of an older read ends the pause of one whose page was of no use",
    start: "reads without an answer beside a place that is answered lower",
    order: "mail ends below the number that it asked for → mail is answered with a wait",
  },
  {
    name: "a dropped copy waits for the page that brings it, also where the reading is over",
    start: "an ask for the list beside all else",
    order: "the host puts off the oldest → time passes",
  },
  {
    name: "a stop may wait for the regular heartbeat that lets a refused read go again",
    start: "a refused read whose mail has all come",
    order: "mail is answered by another copy of the service → the program stops",
  },
  {
    name: "a page that leads back to a mailbox and comes no further leaves the standstill open",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "time passes → mail is answered by another copy of the service → mail is answered with a wait",
  },
  {
    name: "a refused read begins to stand still once something asks for it",
    start: "a refused read whose mail has all come",
    order: "a gap is stored → time passes",
  },
  {
    name: "a stop whose rights have changed waits for the list, the page and the receipt",
    start: "a full row",
    order: "the program stops → the rights grow",
  },
  {
    name: "nothing goes out before a stop without a connection",
    start: "a read for a gap",
    order: "the connection breaks → the host handles the oldest and gives the stop a second",
  },
  {
    name: "the host hears once that the service calls the end malformed",
    start: "idle",
    order: "the host ends the session → list is refused as malformed",
  },
  {
    name: "a list goes on with its newer try where an older one is malformed",
    start: "a marked whole-list retry",
    order: "an older list is refused as malformed → the connection breaks",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
