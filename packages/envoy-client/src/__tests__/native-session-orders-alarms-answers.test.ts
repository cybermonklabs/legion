import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a useless answer to a try ends that try alone, and bad_request to the one before it is one to the newest",
    start: "a change that was overtaken twice beside a sign-in",
    order: "time passes → mail hears of the mailbox that it names → mail is refused as malformed",
  },
  {
    name: "the page of a mailbox that a read did not name says nothing, and the older try is the newest then",
    start: "a late first page beside a newer try",
    order:
      "a gap is stored → time passes → mail is answered for another mailbox than it names → mail is refused as malformed",
  },
  {
    name: "bad_request to a read from before a move is no word on the reads of the new mailbox",
    start: "a refused read whose mail has all come",
    order:
      "the records are restored → heartbeat is answered by another copy of the service → mail is refused as malformed",
  },
  {
    name: "bad_request to an older read says nothing while a newer one is out",
    start: "a refused read whose mail has all come",
    order:
      "another program ends a topic → an older mail is answered → heartbeat is answered → the mailboxes are restored → mail is refused as malformed",
  },
  {
    name: "a list that a live copy of another log has replaced says nothing by being malformed",
    start: "a read that has found no list twice",
    order: "the log are restored → a copy comes live → list is refused as malformed",
  },
  {
    name: "a standstill of a list that the service refused begins once something asks for the list",
    start: "a copy of a mailbox that stands again beside its first read",
    order:
      "time passes → the rights grow → a connection stands → the host handles the oldest → list is refused as malformed → time passes",
  },
  {
    name: "a page from the start sets the number of the reading, also below what the host has had",
    start: "a refusal beside a mailbox that came and went",
    order: "heartbeat is answered by another copy of the service → time passes → a copy comes live",
  },
  {
    name: "a new try of a read from the start begins no other reading",
    start: "a read that waits since it named a mailbox",
    order:
      "time passes → the log and the records are restored → receipt is answered by another copy of the service → a copy is stored, and its live copy is lost → mail is answered → time passes",
  },
  {
    name: "a new connection begins to count anew how often a read has found no list",
    start: "a read that has found no list twice",
    order:
      "a new connection takes the place of the old one → list is answered, and its topics have to wait → mail finds no list",
  },
  {
    name: "a read from before a move does not count as one more that has found no list",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered, and its topics have to wait → heartbeat is answered by another copy of the service → mail finds no list",
  },
  {
    name: "the heartbeat that lets a refused read go again also ends the pause of the reads without a list",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered, and its first topic is refused → time passes → mail is refused as malformed → time passes → heartbeat is answered → mail finds no list",
  },
  {
    name: "a read that asks which mailbox stands waits for the pause after no_list",
    start: "a late first page beside a newer try",
    order:
      "mail finds no list → heartbeat is answered by another copy of the service → mail gets its late answer",
  },
  {
    name: "a refusal without an answer holds the place while a named wait keeps it back",
    start: "a handled message before the first page of a new connection",
    order:
      "mail is answered → the log and the records are restored → the host refuses the oldest → receipt is answered by another copy of the service → mail is answered with a wait → refuse is answered late",
  },
  {
    name: "a refusal that waits holds the place, so no receipt for a higher one is owed",
    start: "a refusal that has to wait",
    order:
      "heartbeat is answered by another copy of the service → a gap is stored → time passes → mail is answered → a new connection takes the place of the old one → a copy is stored, and its live copy is lost → another program has handled a copy",
  },
  {
    name: "a page goes over what was shown before a move and is not shown any more",
    start: "a refusal beside a mailbox that came and went",
    order:
      "a new connection takes the place of the old one → a message gets a second number → fan-out stops reading → the log are restored → fan-out reads → the host follows its topic once more → list is answered late, and its topics have to wait → the host puts off the oldest",
  },
  {
    name: "answers to calls that are over leave no ways side by side",
    start: "a sign-in beside all else",
    order:
      "the host refuses the oldest → a message for a mode comes live → heartbeat is answered by another copy of the service → the host cannot save",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
