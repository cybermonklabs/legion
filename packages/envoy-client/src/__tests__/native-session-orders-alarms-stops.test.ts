import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a stop goes at once where the page of new rights cannot come before the bound",
    start: "a long wait beside a later try",
    order: "a message gets a second number → the program stops → the rights shrink",
  },
  {
    name: "a stop does not wait for a receipt whose page has to wait past the bound",
    start: "a sign-in beside all else",
    order:
      "mail has to wait for a minute → the program stops → the rights shrink → the host refuses the oldest",
  },
  {
    name: "a stop does not wait for a receipt that a new connection cannot take before the bound",
    start: "a whole list beside all else",
    order:
      "mail has to wait for a minute → the program stops → the connection breaks → the host handles the oldest",
  },
  {
    name: "the end does not wait for a read that the service has refused",
    start: "a whole list beside all else",
    order:
      "receipt is answered by another copy of the service → the program stops → list is answered, and its first topic is refused → mail is refused as malformed",
  },
  {
    name: "the end does not wait for a receipt of a mailbox that was left",
    start: "a gap behind new rights and an open copy",
    order:
      "time passes → the host ends the session → mail hears of the mailbox that it names → heartbeat is answered by another copy of the service",
  },
  {
    name: "a stop does not wait for a list whose pause outlasts the bound",
    start: "a change that was overtaken twice beside a sign-in",
    order:
      "another program follows a topic → a copy comes live → the host handles the oldest → list is answered → the rights shrink → the program stops",
  },
  {
    name: "a stop on a broken connection does not wait for a list that cannot be stored in time",
    start: "a long wait beside a later try",
    order:
      "a handled message gets a second number → the log and the records are restored → a message for a mode comes live → the connection breaks → the program stops",
  },
  {
    name: "a refusal under the first number of a message is enough before a stop",
    start: "a place whose tries before the last are answered lower",
    order:
      "a copy is stored, and its live copy is lost → a handled message gets a second number → mail ends below the number that it asked for → another program has handled a copy → receipt is answered → a message gets a second number → the host refuses the oldest and gives the stop a second",
  },
  {
    name: "the answer to an older list after a definite one names no list for the end",
    start: "an end beside a follow that waited for two minutes",
    order:
      "the log and the records are restored → a message for a mode comes live → list is answered → list is answered late → another program ends a topic → the host ends the session",
  },
  {
    name: "a stop may wait for the first page of its connection as long as the service lets that one wait",
    start: "a handled message before the first page of a new connection",
    order: "the program stops → time passes → mail has to wait for a minute",
  },
  {
    name: "a stop may wait for the sign-in and the read that no_list leaves owed",
    start: "a refused read whose mail has all come",
    order:
      "heartbeat is answered by another copy of the service → the program stops → mail finds no list",
  },
  {
    name: "a stop may wait for the sign-in that a heartbeat asks for",
    start: "a refused read whose mail has all come",
    order:
      "the log and the records are restored → heartbeat is answered by another copy of the service → the program stops",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
