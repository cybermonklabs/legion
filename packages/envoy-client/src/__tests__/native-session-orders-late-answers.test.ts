import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    start: "a read that waits since it named a mailbox",
    order:
      "time passes → the host ends the session → receipt is answered by another copy of the service → receipt is refused as malformed",
  },
  {
    start: "a whole list beside all else",
    order: "the mailboxes are restored → receipt is answered → receipt is refused as malformed",
  },
  {
    start: "a sign-in beside all else",
    order:
      "receipt is answered by another copy of the service → receipt is refused as malformed → the rights shrink",
  },
  {
    start: "a refusal beside a mailbox that came and went",
    order:
      "the log are restored → the host changes another topic → refuse is answered → receipt is answered by another copy of the service → list is answered, and its first topic is refused → time passes → mail is answered with a wait",
  },
  {
    start: "a read that waits since it named a mailbox",
    order: "receipt is refused as malformed → the program stops",
  },
  {
    start: "the first page on its way",
    order: "mail gets its late answer → receipt is refused as malformed → the program stops",
  },
  {
    start: "a message whose mode the host takes no more",
    order:
      "the host refuses the oldest → time passes → the program stops → refuse has to wait for a minute → the rights grow",
  },
  {
    start: "a sign-in beside all else",
    order:
      "the program stops → the host puts off the oldest → receipt hears of the mailbox that it names",
  },
  {
    start: "a place whose tries before the last are answered lower",
    order:
      "receipt is refused as malformed → the host changes another topic → heartbeat is answered → receipt is answered with a lower place",
  },
  {
    start: "an end beside a follow that waited for two minutes",
    order: "fan-out stops reading → the log are restored → list is answered",
  },
  {
    start: "a refused read whose mail has all come",
    order: "an older mail is answered → another program follows a topic → mail finds no list",
  },
  {
    start: "a change that has found no list twice",
    order: "mail hears of the mailbox that it names",
  },
  {
    start: "reads without an answer beside a place that is answered lower",
    order: "the mailboxes are restored → mail finds no list",
  },
  {
    start: "a mailbox that stands again behind mail from before the connection",
    order: "a new connection takes the place of the old one → time passes → mail finds no list",
  },
  {
    start: "a handled copy beside two open ones",
    order:
      "heartbeat is answered by another copy of the service → time passes → mail finds no list",
  },
  {
    start: "a sign-in beside all else",
    order: "receipt hears of the mailbox that it names → the mailboxes are restored",
  },
  {
    start: "a whole list beside all else",
    order: "the mailboxes are restored → receipt hears of the mailbox that it names",
  },
  {
    start: "a message that was hidden from the page that went over it",
    order:
      "a message gets a second number → a message gets a second number → a late live copy comes",
  },
  {
    start: "a change that was overtaken twice beside a sign-in",
    order:
      "mail is answered for another mailbox than it names → a message for a mode comes live → the host puts off the oldest → the host takes other modes → a message for a mode comes live",
  },
  {
    start: "a message that was hidden from the page that went over it",
    order: "a late live copy comes → mail is refused as malformed → time passes",
  },
  {
    start: "a refused read whose mail has all come",
    order: "mail finds no list → list is answered, and its topics have to wait → time passes",
  },
];

for (const { start, order } of orders) {
  test(`${start}: ${order}`, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
