import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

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
      "mail finds no list → time passes → time passes → list is answered → the host puts off the oldest → mail finds no list → an older list is answered → list is answered",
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
  {
    name: "bad_request to a receipt for a mailbox that was left may stop the receipts",
    start: "a sign-in beside all else",
    order: "heartbeat is answered by another copy of the service → receipt is refused as malformed",
  },
  {
    name: "the end waits for a receipt whose answer could not be read",
    start: "the first page on its way",
    order:
      "mail gets its late answer → receipt hears of the mailbox that it names → the program stops",
  },
  {
    name: "answers to receipts from before a regular heartbeat lengthen no pause of the one that it let go",
    start: "an ask for the list beside all else",
    order:
      "the host handles the oldest → receipt is refused as malformed → heartbeat is answered → the host ends the session",
  },
  {
    name: "a list that a sign-in has lost begins no pause of a change anew",
    start: "a change that has found no list twice",
    order:
      "the newest list in both are restored → mail finds no list → list is answered late, and its topics have to wait",
  },
  {
    name: "a dropped live copy brings no put-off copy of an earlier connection back into memory",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "a late live copy comes → a new connection takes the place of the old one → mail is answered with a wait → a message gets a second number → heartbeat is answered by another copy of the service → mail is answered late",
  },
  {
    name: "a dropped copy of a message that the host still has open takes its number",
    start: "a message that was hidden from the page that went over it",
    order:
      "a copy comes live → another program has handled a copy → a handled message gets a second number → a late live copy comes",
  },
  {
    name: "a refused message that gets a second number is still the refused one",
    start: "a message that was hidden from the page that went over it",
    order:
      "a message for a mode comes live → the host puts off the oldest → the host takes other modes → a message gets a second number",
  },
  {
    name: "a read goes at once by the mailbox that a call has named since, though the tries before it are out",
    start: "a place whose tries before the last are answered lower",
    order:
      "heartbeat is answered by another copy of the service → time passes → mail hears of the mailbox that it names",
  },
  {
    name: "a topic that has to wait is left to send, so the row of an overtaken list goes on",
    start: "a read that has found no list twice",
    order:
      "the newest list in both are restored → list finds no list → time passes → list is answered, and its topics have to wait → the host changes another topic → list is answered late, and its topics have to wait",
  },
  {
    name: "a list without a change leaves the pause of the change that found no list",
    start: "a change that has found no list twice",
    order:
      "time passes → the log and the records are restored → list is answered, and its topics have to wait → time passes → time passes → list is answered, and its first topic is refused → the rights grow",
  },
  {
    name: "a refused copy above the reading is no dropped one",
    start: "a message that was hidden from the page that went over it",
    order:
      "the host takes other modes → a late live copy comes → a copy comes live → mail hears of the mailbox that it names → a message for a mode comes live",
  },
  {
    name: "a put-off before the first page of a connection may begin the reading anew",
    start: "a full row",
    order:
      "another program has handled a copy → heartbeat is answered by another copy of the service → a gap is stored → a new connection takes the place of the old one → mail is answered → heartbeat is answered by another copy of the service → a new connection takes the place of the old one → the host puts off the oldest",
  },
  {
    name: "the ask for the list may end once the host has saved the gaps of its first page",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered, and its first topic is refused → mail is answered → a copy of another project is stored → the program stops → mail is answered from behind",
  },
  {
    name: "a read that finds no list owes a sign-in at once",
    start: "a gap behind new rights and an open copy",
    order: "time passes → mail hears of the mailbox that it names → mail finds no list",
  },
  {
    name: "a read's no_list owes the sign-in also where the host has put a message off since",
    start: "a gap behind new rights and an open copy",
    order:
      "time passes → mail hears of the mailbox that it names → the host puts off the oldest → mail finds no list",
  },
  {
    name: "an answer to the newer try of a receipt ends the pause that the older one began",
    start: "a handled copy beside two open ones",
    order:
      "time passes → receipt is answered late → receipt is answered by another copy of the service → mail is answered → receipt gets its late answer → the host handles the oldest",
  },
  {
    name: "bad_request to an older try of a read is not told",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered late → mail is refused as malformed → mail gets its late answer → a gap is stored",
  },
  {
    name: "a removal that no heartbeat names any more is a new one when it comes again",
    start: "a whole list beside an unsaved removal",
    order:
      "the newest list in both are restored → another program has stored a list → the host has saved → heartbeat is answered → the service takes a topic off",
  },
  {
    name: "an answer to a sign-in that comes late leaves the standstill of the mail as it is",
    start: "a change beside the sign-in that takes its place",
    order:
      "time passes → list is refused as malformed → list is answered late → list gets its late answer → time passes",
  },
  {
    name: "a sign-in that is owed while the service refuses the lists stands still from then on",
    start: "an end beside a follow that waited for two minutes",
    order: "list is refused as malformed → list finds no list → time passes → time passes",
  },
  {
    name: "a copy whose refusal is still out needs no number in the reach of a read",
    start: "a message that was hidden from the page that went over it",
    order: "the host takes other modes → a message for a mode comes live → a late live copy comes",
  },
  {
    name: "a receipt goes at once after an answer to an older one, also where the newest heard nothing readable",
    start: "a copy of a mailbox that stands again beside its first read",
    order:
      "the host changes a topic → the host handles the oldest → mail gets its late answer → time passes → receipt hears of the mailbox that it names",
  },
  {
    name: "the same holds beside a list and a page with more",
    start: "a whole list beside all else",
    order:
      "mail is answered by another copy of the service → list is answered, and its first topic is refused → mail is answered with more → receipt is refused as malformed → heartbeat is answered → receipt hears of the mailbox that it names",
  },
  {
    name: "the same holds after the records were restored",
    start: "a place whose tries before the last are answered lower",
    order:
      "fan-out stops reading → heartbeat is answered by another copy of the service → mail is refused as malformed → time passes → the records are restored → heartbeat is answered → list is answered → mail is answered → receipt hears of the mailbox that it names",
  },
  {
    name: "a read for a dropped copy that hears try again stands still from its first try on",
    start: "a message that was hidden from the page that went over it",
    order:
      "a late live copy comes → mail has to wait for a minute → time passes → mail has to wait for a minute",
  },
  {
    name: "a late page of another mailbox shows which messages hold its place",
    start: "a late first page beside a newer try",
    order:
      "a message for a mode comes live → another program ends a topic → heartbeat is answered by another copy of the service → a copy comes live → mail is answered with a wait → mail gets its late answer",
  },
  {
    name: "a sign-in anew, a mailbox that was left and a lost list leave few ways open",
    start: "a sign-in beside all else",
    order:
      "a copy of another project is stored → the mailboxes are restored → a copy comes live → receipt is refused as malformed → mail finds no list",
  },
  {
    name: "the page of the newest read ends the pause after no_list, also from before the sign-in",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail finds no list → time passes → list is answered → time passes → the newest list in both are restored",
  },
  {
    name: "a receipt that is answered lower is progress, also in the pause of a newer one",
    start: "a handled copy beside two open ones",
    order:
      "the host handles the oldest → time passes → receipt is refused as malformed → receipt is answered → the host handles the oldest → time passes",
  },
  {
    name: "a sign-in that is owed goes at once after a list that was too long",
    start: "just connected",
    order:
      "the log are restored → the host changes another topic → a copy comes live → list is answered as too long",
  },
  {
    name: "a late live copy whose message cannot be named holds the place by its number",
    start: "a message that was hidden from the page that went over it",
    order: "a late live copy comes with a damaged header",
  },
  {
    name: "the same holds after the records went back",
    start: "a message that was hidden from the page that went over it",
    order: "the records are restored → a late live copy comes with a damaged header",
  },
  {
    name: "the answer to an older try of the same start names no list for the end",
    start: "a restored-topic save already finished",
    order:
      "list is answered late → the log are restored → time passes → heartbeat is answered → list finds no list → list gets its late answer → the host ends the session → time passes",
  },
  {
    name: "the end names the list of a start that another one has overtaken and that was stored late",
    start: "a restored-topic save already finished",
    order:
      "list is answered late → the log are restored → a copy comes live → time passes → list finds no list → list gets its late answer → the host ends the session → time passes",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
