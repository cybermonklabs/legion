import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a receipt that hears of another mailbox leaves open which of its tries counts",
    start: "a sign-in beside all else",
    order: "receipt is answered by another copy of the service → all is healed",
  },
  {
    name: "a copy from before the mailbox came and went may count for the next reach",
    start: "a read for a gap",
    order:
      "mail is answered by another copy of the service → mail is answered from behind → all is healed",
  },
  {
    name: "what the host puts off after the mailbox came and went may count for the next reach",
    start: "a sign-in beside all else",
    order:
      "mail is answered by another copy of the service → the host puts off the oldest → all is healed",
  },
  {
    name: "the read of two mailboxes that disagree waits for an owed sign-in",
    start: "the first page on its way",
    order:
      "the records are restored → heartbeat is answered by another copy of the service → mail gets its late answer → all is healed",
  },
  {
    name: "the wait of a page ends where the library goes by a later word on its mailbox",
    start: "a late first page beside a newer try",
    order:
      "the records are restored → heartbeat is answered by another copy of the service → mail is answered with a wait → all is healed",
  },
  {
    name: "no_list to a read from before a sign-in that is out begins another one or none",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered by another copy of the service → the newest list in both are restored → heartbeat is answered late → heartbeat gets its late answer → an older mail is answered → time passes → all is healed",
  },
  {
    name: "the answer to an older try of a refusal may settle it",
    start: "a read for a gap",
    order:
      "mail is answered by another copy of the service → mail is answered → the host refuses the oldest → time passes → refuse is answered by another copy of the service → all is healed",
  },
  {
    name: "the end may wait for a refusal that an older try has settled",
    start: "a full row",
    order:
      "the host ends the session → the host refuses the oldest → time passes → the host handles the oldest → receipt is answered by another copy of the service → all is healed",
  },
  {
    name: "the end may wait for the named wait of a read for another mailbox",
    start: "a place whose tries before the last are answered lower",
    order:
      "the host changes another topic → fan-out stops reading → heartbeat is answered by another copy of the service → the host ends the session → list is answered late → the log are restored → all is healed",
  },
  {
    name: "a save that failed says what it said at first",
    start: "a restored-topic save already finished",
    order:
      "the log and the records are restored → an older list is answered → list is answered → the host changes another topic → the host cannot save → all is healed",
  },
  {
    name: "a new gap goes before a copy that was put off",
    start: "a read for a gap",
    order:
      "mail is answered → the host changes a topic → a gap is stored → the host puts off the oldest → a new connection takes the place of the old one → mail is answered with a wait → all is healed",
  },
  {
    name: "a new gap goes though the one before it is open at the host",
    start: "a read for a gap",
    order:
      "mail is answered → the host follows the name of its subagent → the host puts off the oldest → the log are restored → a new connection takes the place of the old one → mail is answered with a wait → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
