import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a program that starts anew refuses what is for a mode that the host takes no more",
    start: "a message whose mode the host takes no more",
    order: "the program starts anew",
  },
  {
    name: "a message for a mode that fan-out reads late is refused like any other",
    start: "a message whose mode the host takes no more",
    order: "fan-out stops reading → a message for a mode comes live",
  },
  {
    name: "a receipt whose answer was of no use holds no end that comes before its next try",
    start: "a place whose tries before the last are answered lower",
    order: "the host ends the session → receipt hears of the mailbox that it names",
  },
  {
    name: "a program that only stops signs in where a heartbeat asks for that",
    start: "a message whose mode the host takes no more",
    order: "the records are restored → the program stops → heartbeat is answered",
  },
  {
    name: "a list in whose place a sign-in is owed says nothing by being malformed",
    start: "a change that was overtaken twice beside a sign-in",
    order: "mail finds no list → list is refused as malformed → the connection breaks",
  },
  {
    name: "a read from before a recovery says nothing by being malformed",
    start: "a refused read whose mail has all come",
    order: "mail finds no list → heartbeat is answered → mail is refused as malformed",
  },
  {
    name: "a stop may wait for the read behind a list for new rights",
    start: "a refused read whose mail has all come",
    order:
      "heartbeat is answered by another copy of the service → the rights grow → the program stops",
  },
  {
    name: "the answer to a list that a sign-in has replaced ends no standstill",
    start: "a change beside the sign-in that takes its place",
    order: "list is refused as malformed → list is answered → time passes",
  },
  {
    name: "a malformed sign-in stops the lists, also where another log has been named since",
    start: "a read that has found no list twice",
    order: "the log are restored → heartbeat is answered → list is refused as malformed",
  },
  {
    name: "a host whose list was asked for saves the same list once more",
    start: "a handled message before the first page of a new connection",
    order: "the program starts anew → a connection stands → list finds no list",
  },
  {
    name: "one answered refusal is enough for a message with two numbers, after one that was malformed",
    start: "a full row",
    order:
      "a message gets a second number → the host refuses the oldest → refuse is refused as malformed",
  },
  {
    name: "one answered refusal is enough for a message with two numbers, after an answer that nobody can use",
    start: "a full row",
    order:
      "a message gets a second number → the host refuses the oldest → refuse hears of the mailbox that it names",
  },
  {
    name: "one answered refusal is enough for a message with two numbers, while an older one is out",
    start: "a full row",
    order:
      "a message gets a second number → the host refuses the oldest → mail is answered → time passes → refuse is answered",
  },
  {
    name: "one answered refusal is enough for a message with two numbers, after one that a break cut off",
    start: "a read for a gap",
    order: "a message gets a second number → the host refuses the oldest → the connection breaks",
  },
  {
    name: "one answered refusal is enough for a message with two numbers, of which the page shows the second alone",
    start: "a full row",
    order:
      "a message gets a second number → the host refuses the oldest → another program has handled a copy → the connection breaks",
  },
  {
    name: "a refusal without an answer holds the place at a number that the page does not show",
    start: "a read for a gap",
    order:
      "a message gets a second number → another program has handled a copy → the host refuses the oldest → refuse is answered late → the connection breaks",
  },
  {
    name: "a refusal without an answer holds the place at the first number of its message too",
    start: "just connected",
    order:
      "a message gets a second number → another program has handled a copy → the host refuses the oldest",
  },
  {
    name: "another answer between two reads without a list sets their pause back",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered → mail is answered by another copy of the service → mail finds no list → list finds no list",
  },
  {
    name: "a live copy from before the page of a new reading moves no number of it",
    start: "a refusal beside a mailbox that came and went",
    order:
      "refuse is answered by another copy of the service → a copy comes live → the host puts off the newest",
  },
  {
    name: "the newest of the reads that the service refuses holds them all",
    start: "a refused read whose mail has all come",
    order:
      "mail is answered late → mail is refused as malformed → mail gets its late answer → a copy comes live → a copy comes live → a message for a mode comes live",
  },
  {
    name: "a read whose answer was of no use is not on its way any more",
    start: "a read for a gap",
    order:
      "mail is answered for another mailbox than it names → the host handles the oldest → receipt is answered → a message gets a second number",
  },
  {
    name: "many reads that find no list leave no more than two ways open",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "the newest list in both are restored → heartbeat is answered by another copy of the service → list is answered late",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
