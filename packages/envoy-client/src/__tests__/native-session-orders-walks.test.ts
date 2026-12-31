import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/control-orders";

const orders = [
  {
    name: "rule 13: a sign-in that is owed goes at once after a definite answer to an older try of the list",
    start: "a removal to save beside an ask for the list",
    order:
      "the host no longer knows its list → the log are restored → time passes → heartbeat is answered",
  },
  {
    name: "rule 13: a sign-in that a live copy asks for goes at once after such an answer",
    start: "a read that has found no list twice",
    order: "the log and the records are restored → time passes → a message for a mode comes live",
  },
  {
    name: "rule 14: the end waits for a refusal whose message the next page shows",
    start: "a full row",
    order:
      "the host handles the oldest → the host refuses the oldest → a new connection takes the place of the old one → the host ends the session → mail ends below the number that it asked for",
  },
  {
    name: "rule 14: a stop waits for a refusal whose message the next page shows",
    start: "a message whose mode the host takes no more",
    order:
      "a message for a mode comes live → a message for a mode comes live → the program stops → the rights grow",
  },
  {
    name: "rule 14: a stop waits for the first page of the connection with a refusal",
    start: "a refusal beside a mailbox that came and went",
    order:
      "the program stops → refuse is answered late → a new connection takes the place of the old one → the host refuses the oldest → mail is answered from behind → the rights grow",
  },
  {
    name: "the end waits for no further page while a copy of this one waits for the host",
    start: "a whole list beside all else",
    order: "the program stops → the host refuses the oldest → the rights shrink",
  },
  {
    name: "the end waits for no refusal where the page ends below its message and names no further one",
    start: "another list under the number of the saved one",
    order:
      "a message for a mode comes live → the host refuses the oldest → a new connection takes the place of the old one → the program stops → mail is answered from behind",
  },
  {
    name: "a sign-in goes at once after a question that has heard changed",
    start: "a removal on its way to the host",
    order:
      "the host follows its topic once more → list is answered, and its topics have to wait → the service takes a topic off",
  },
  {
    name: "a list that calls a removal saved goes at once where it has to state other rights too",
    start: "a removal on its way to the host",
    order: "the rights shrink → the host has saved → the service takes a topic off",
  },
  {
    name: "a receipt goes once more before the bound, however long its pause",
    start: "two pages that each name a wait",
    order:
      "the host ends the session → receipt is answered late → time passes → receipt hears of the mailbox that it names",
  },
  {
    name: "a refusal goes once more before the bound, however long its pause",
    start: "a message whose mode the host takes no more",
    order:
      "the host ends the session → the host refuses the oldest → time passes → refuse hears of the mailbox that it names → refuse is answered late",
  },
  {
    name: "the end may wait for that one try",
    start: "two pages that each name a wait",
    order:
      "the host ends the session → time passes → receipt hears of the mailbox that it names → receipt hears of the mailbox that it names",
  },
  {
    name: "the end may wait for the place of a page that no receipt has named",
    start: "a read that waits since it named a mailbox",
    order:
      "the mailboxes are restored → a gap is stored → the host changes another topic → the host ends the session → mail is answered late → mail gets its late answer → receipt hears of the mailbox that it names",
  },
  {
    name: "the end may wait for a page that can go over the higher number of a handled message",
    start: "a change that has found no list twice",
    order:
      "mail is answered by another copy of the service → a message gets a second number → a handled message gets a second number → mail is answered with more → receipt is answered → a new connection takes the place of the old one → the host ends the session",
  },
  {
    name: "the end of a second waits for no refusal that the reading has not shown",
    start: "a message that was hidden from the page that went over it",
    order:
      "a message for a mode comes live → a late live copy comes → mail is answered from behind → the host refuses the oldest and gives the end a second",
  },
  {
    name: "a gap of a page from before the sign-in was owed need not say that they slept",
    start: "a gap that came with the whole list",
    order:
      "the log are restored → heartbeat is answered by another copy of the service → mail is answered from a full record",
  },
  {
    name: "a read that has found no list may wait, also where the sign-in for it was out already",
    start: "a read for a gap",
    order:
      "the records are restored → mail is answered by another copy of the service → a message gets a second number → heartbeat is answered by another copy of the service → mail finds no list",
  },
  {
    name: "nine ways stay open side by side",
    start: "a sign-in beside all else",
    order:
      "receipt is refused as malformed → mail is answered for another mailbox than it names → a message for a mode comes live → heartbeat is answered → a message for a mode comes live → the host refuses the oldest → a message for a mode comes live",
  },
  {
    name: "the mail of a program that starts without a connection stands still from its start on",
    start: "a marked whole-list retry",
    order: "the program starts anew → time passes",
  },
  {
    name: "the host has the save of the step that tells it of a standstill",
    start: "a change beside the sign-in that takes its place",
    order:
      "list finds no list → the host changes a topic → the rights shrink → time passes → another program ends a topic",
  },
  {
    name: "rule 13: a definite answer ends the other tries of a list from before the sign-in",
    start: "a read beside a lost list",
    order: "time passes → heartbeat is answered by another copy of the service",
  },
  {
    name: "rule 13: an answer of no use to one try of a read keeps its pause when the page of another one is dropped",
    start: "a mailbox that stands again behind mail from before the connection",
    order:
      "a message for a mode comes live → time passes → mail names no mailbox and hears of another one → the host puts off the newest",
  },
  {
    name: "rule 13: `no_list` to an older try of a read counts after the page of a newer one",
    start: "just connected",
    order:
      "time passes → the host puts off the oldest → mail is answered with a wait → mail finds no list",
  },
  {
    name: "rule 11: the wait of a dropped page holds the first read of the next connection",
    start: "a change that has found no list twice",
    order:
      "mail is answered late → mail is answered from a full record → mail gets its late answer → a new connection takes the place of the old one",
  },
  {
    name: "a stop waits for no further page while a gap of this one is still to be saved",
    start: "a refusal beside a mailbox that came and went",
    order:
      "the records are restored → a message for a mode comes live → the host takes other modes → the program stops → the host puts off the newest → the rights grow",
  },
  {
    name: "a dropped copy of a message that may be forgotten holds no place",
    start: "a refused read whose mail has all come",
    order:
      "mail finds no list → mail is answered with a message that is given again → mail is answered → mail is answered with a copy from below its number → mail is answered from a full record → time passes → a handled message gets a second number",
  },
  {
    name: "a new reading need not name the second number of a message that the host has got",
    start: "a message that was hidden from the page that went over it",
    order:
      "a copy comes live → a message gets a second number → the host puts off the oldest → a late live copy comes with a damaged header",
  },
  {
    name: "a list for newer removals goes at once while the present rights are not stored",
    start: "a removal on its way to the host",
    order:
      "list is refused as malformed → a new connection takes the place of the old one → the rights shrink → the rights grow → the service takes a topic off",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
