import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "the wait that an older refusal names after a move is kept",
    start: "a refusal beside a mailbox that came and went",
    order: "the mailboxes are restored → a copy comes live → refuse has to wait for a minute",
  },
  {
    name: "the pause of an overtaken list goes on where the service then refuses the list",
    start: "a read that has found no list twice",
    order: "time passes → list is refused as malformed → the service takes a topic off",
  },
  {
    name: "the pause of an overtaken list outlives a moment in which nothing asks for a refused list",
    start: "a restored-topic save already finished",
    order: "time passes → the log and the records are restored → list is refused as malformed",
  },
  {
    name: "bad_request to an older read stops no reads",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered for another mailbox than it names → an older mail is answered → the host changes another topic → mail is refused as malformed → the log and the records are restored",
  },
  {
    name: "other_mailbox that names the mailbox of its own call moves nothing",
    start: "a message whose mode the host takes no more",
    order:
      "the host refuses the oldest → the mailboxes are restored → a message for a mode comes live → refuse hears of the mailbox that it names",
  },
  {
    name: "an answer that counts ends the standstill of a list that the service has refused",
    start: "an end beside a follow that waited for two minutes",
    order: "the log are restored → list is refused as malformed → time passes",
  },
  {
    name: "bad_request to the read of a mailbox that was left is not told",
    start: "reads without an answer beside a place that is answered lower",
    order: "heartbeat is answered by another copy of the service → mail is refused as malformed",
  },
  {
    name: "a change that hears no_list again waits for its pause",
    start: "a change that has found no list twice",
    order: "time passes → list finds no list",
  },
  {
    name: "a hidden message that comes live below the answered place is read before a higher one is confirmed",
    start: "a message that was hidden from the page that went over it",
    order:
      "the records are restored → a late live copy comes → a copy comes live → the host handles the oldest",
  },
  {
    name: "a hidden message that comes live below the answered place is read before a gap is confirmed",
    start: "a message that was hidden from the page that went over it",
    order:
      "the records are restored → a late live copy comes → a gap is stored → heartbeat is answered",
  },
  {
    name: "a finished message that comes live once more may ask for one read",
    start: "idle",
    order:
      "a copy is stored, and its live copy is late → heartbeat is answered → mail is answered → the host handles the oldest → receipt is answered → a late live copy comes",
  },
  {
    name: "the first read of a connection does not ask from a number of the one before",
    start: "a gap behind new rights and an open copy",
    order: "at the start",
  },
  {
    name: "a list for new rights that another program has overtaken goes again",
    start: "idle",
    order:
      "another program has stored a list → the rights grow → a connection stands → list is answered",
  },
  {
    name: "a list of another program does not end the sign-in that is owed",
    start: "a remembered list on its way",
    order: "another program has stored a list → list is answered",
  },
  {
    name: "a lower answer to an older try of a receipt is progress",
    start: "a place whose tries before the last are answered lower",
    order: "time passes",
  },
  {
    name: "a removal by the service ends no change that the host has made anew",
    start: "a marked whole-list retry",
    order:
      "an older list is answered → the log and the records are restored → the host cannot save → list is answered late → the service takes a topic off",
  },
  {
    name: "no receipt names a place past the present reading",
    start: "a page half given",
    order: "the host handles the newest → the rights grow",
  },
  {
    name: "a read names the number of a damaged live copy that is the first word on its mailbox",
    start: "a restored-topic save already finished",
    order:
      "a copy is stored, and its live copy is late → a late live copy comes with a damaged header",
  },
  {
    name: "the place may wait for a later page where an older read brings what a damaged live copy has announced",
    start: "a refused read whose mail has all come",
    order:
      "a copy is stored, and its live copy is late → a late live copy comes with a damaged header",
  },
  {
    name: "the place follows once the first page of a new connection has gone over a damaged live copy",
    start: "a change that has found no list twice",
    order:
      "a copy is stored, and its live copy is late → a late live copy comes with a damaged header → a new connection takes the place of the old one",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
