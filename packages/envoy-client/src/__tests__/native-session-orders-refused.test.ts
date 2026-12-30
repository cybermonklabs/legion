import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/control-orders";

const orders = [
  {
    name: "bad_request to a read is told and counts, also where the host has put a message off since",
    start: "a gap behind new rights and an open copy",
    order: "the host puts off the oldest → mail is refused as malformed → time passes",
  },
  {
    name: "a put-off does not shorten the pause of a read that has found no list twice",
    start: "a gap behind new rights and an open copy",
    order:
      "mail finds no list → time passes → list is answered → the host puts off the oldest → mail finds no list → an older list is answered → list is answered",
  },
  {
    name: "a page answers each try of its read",
    start: "the first page on its way",
    order: "time passes → mail gets its late answer → mail is refused as malformed",
  },
  {
    name: "bad_request to a list for new rights holds no sign-in that has become due since",
    start: "idle",
    order:
      "the records are restored → the rights grow → a connection stands → heartbeat is answered → list is refused as malformed",
  },
  {
    name: "an older try of a refusal stays an older one once the newer one has its answer",
    start: "a refusal beside a mailbox that came and went",
    order:
      "time passes → refuse is answered by another copy of the service → refuse is refused as malformed",
  },
  {
    name: "the regular heartbeat lets the read go that asks which mailbox stands",
    start: "idle",
    order:
      "a copy is stored, and its live copy is lost → heartbeat is answered → time passes → an older mail is answered → mail is answered by another copy of the service → mail is refused as malformed → heartbeat is answered",
  },
  {
    name: "the end waits for a receipt that is out, also where a copy below its place has come since",
    start: "a message that was hidden from the page that went over it",
    order: "a message gets a second number → a late live copy comes → the host ends the session",
  },
  {
    name: "a refusal called malformed may go once more after the page that leads back to its mailbox",
    start: "a handled copy beside two open ones",
    order:
      "the host refuses the oldest → refuse is refused as malformed → receipt is answered by another copy of the service",
  },
  {
    name: "a page from another mailbox's time may ask for one read, also for a message of the reading before",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered → the host refuses the oldest → mail is answered by another copy of the service → an older mail is answered → refuse is answered",
  },
  {
    name: "no_list to reads that the library has given up leaves nothing open",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "time passes → a message for a mode comes live → the log and the records are restored → time passes → heartbeat is answered by another copy of the service → list is refused as malformed",
  },
  {
    name: "the mail stands still from the sign-in on, not from a change that waited before it",
    start: "idle",
    order:
      "the host changes a topic → list is refused as malformed → time passes → the log are restored → heartbeat is answered",
  },
  {
    name: "the page of a read ends the pause of its newer try, also where that try has had its answer",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered for another mailbox than it names → an older mail is answered → mail is answered by another copy of the service",
  },
  {
    name: "the end waits for the first page of a mailbox that a receipt has just named",
    start: "a read for a gap",
    order:
      "the host handles the oldest → time passes → the host ends the session → receipt is answered by another copy of the service",
  },
  {
    name: "the end waits for the first page of a mailbox that a heartbeat has just named",
    start: "a whole list beside all else",
    order:
      "receipt is answered late → a copy is stored, and its live copy is late → list is answered → the host puts off the oldest → the host ends the session → heartbeat is answered by another copy of the service",
  },
  {
    name: "a page from before the list was lost leaves the pause of the read that came after it",
    start: "a change that has found no list twice",
    order: "mail hears of the mailbox that it names → mail is answered",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
