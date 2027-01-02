import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "each read that asks which mailbox stands may leave reach out until its page has come",
    start: "a late first page beside a newer try",
    order:
      "the mailboxes are restored → mail gets its late answer → mail is answered → the rights shrink → all is healed",
  },
  {
    name: "the first read of a connection may name what a page of the one before has reached",
    start: "a late first page beside a newer try",
    order: "mail gets its late answer → receipt is answered → the rights grow → all is healed",
  },
  {
    name: "the page of an older read counts while no page of a newer one has come",
    start: "a late first page beside a newer try",
    order:
      "heartbeat is answered → the mailboxes are restored → mail is answered → mail gets its late answer → all is healed",
  },
  {
    name: "the reads stand still from the end of the connection before",
    start: "a long wait beside a later try",
    order:
      "another program follows a topic → list is answered → the rights shrink → time passes → a connection stands → list is answered late, and its topics have to wait → all is healed",
  },
  {
    name: "the end waits for no receipt that is older than an answered one",
    start: "a handled copy beside two open ones",
    order: "receipt is answered late → time passes → the host ends the session → all is healed",
  },
  {
    name: "the end waits for no second refusal of a message whose refusal has its answer",
    start: "a full row",
    order:
      "a handled message gets a second number → the host refuses the oldest → time passes → the host ends the session → refuse is answered late → all is healed",
  },
  {
    name: "the end may wait for a place that an answer showed lower",
    start: "a late first page beside a newer try",
    order:
      "the host changes a topic → mail is answered → the log and the records are restored → receipt is answered with a lower place → the host ends the session → all is healed",
  },
  {
    name: "what the host put off comes only by a page once the reading begins anew",
    start: "a whole list beside all else",
    order: "list is answered → mail is answered → the host puts off the oldest → all is healed",
  },
  {
    name: "a page that ends where the last one did names the place in its own log",
    start: "a restored-topic save already finished",
    order:
      "list is answered, and its topics have to wait → mail is answered → the log and the records are restored → all is healed",
  },
  {
    name: "a copy that waits in memory after a not-now needs no read",
    start: "a read for a gap",
    order:
      "a copy comes live → a gap is stored → time passes → the host follows the name of its subagent → the host handles the oldest → the host puts off the oldest → receipt is answered late → a gap is stored → mail is answered with a wait → the host puts off the oldest → all is healed",
  },
  {
    name: "a not-now to a copy of the mailbox before drops nothing before the first page",
    start: "a read for a gap",
    order:
      "the mailboxes are restored → mail is answered → mail is answered → a new connection takes the place of the old one → the host puts off the oldest → all is healed",
  },
  {
    name: "a page from before an owed sign-in may leave the number as it was",
    start: "a late first page beside a newer try",
    order:
      "a copy of another project is stored → mail is answered with a wait → the log are restored → a copy is stored, and its live copy is late → time passes → mail gets its late answer → the host follows the name of its subagent → all is healed",
  },
  {
    name: "no receipt goes beyond the number that a page from the start has set",
    start: "a late first page beside a newer try",
    order:
      "mail is answered → a copy comes live → the host handles the oldest → mail gets its late answer → a message gets a second number → a copy comes live → mail is answered → mail is answered from behind → all is healed",
  },
  {
    name: "a message on its way under one number needs no read for another",
    start: "a late first page beside a newer try",
    order:
      "a copy comes live → a gap is stored → another program follows a topic → a gap is stored → a handled message gets a second number → mail is answered → heartbeat is answered → mail gets its late answer → all is healed",
  },
  {
    name: "the library's move to another mailbox ends the question which one stands",
    start: "a late first page beside a newer try",
    order:
      "time passes → mail gets its late answer → the mailboxes are restored → a copy is stored, and its live copy is lost → an older mail is answered → heartbeat is answered → all is healed",
  },
  {
    name: "a handled message stays known while a read from before its receipt's answer is out",
    start: "a late first page beside a newer try",
    order:
      "mail gets its late answer → receipt is answered → a message gets a second number → the newest list in both are restored → mail is answered with a wait → all is healed",
  },
  {
    name: "a topic that waits goes again without a change of the host",
    start: "a marked wish without a saved list",
    order:
      "list is answered → the log and the records are restored → the rights grow → the host no longer knows its list → the host cannot save → all is healed",
  },
  {
    name: "a host whose follows are gone hears of each topic that a list brings",
    start: "a marked wish without a saved list",
    order:
      "the log and the records are restored → list is answered → another program has stored a list → the host no longer knows its list → all is healed",
  },
  {
    name: "a list may call a removal saved after an answer no longer names it",
    start: "a long wait beside a later try",
    order:
      "the service takes a topic off → heartbeat is answered → another program follows a topic → all is healed",
  },
  {
    name: "a heartbeat's removal leaves no trace while an open list adds the topic",
    start: "a whole list beside an unsaved removal",
    order:
      "the log are restored → heartbeat is answered → another program follows a topic → all is healed",
  },
  {
    name: "a newer wish for a topic of a list that was too long need not go alone",
    start: "a remembered list on its way",
    order:
      "the host follows the name of its subagent → list is answered → the host follows the name of its subagent → list is answered as too long → the host changes another topic → the host follows the name of its subagent → all is healed",
  },
  {
    name: "a topic that has to wait waits on after a changed answer",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered, and its topics have to wait → a new connection takes the place of the old one → another program has stored a list → time passes → list is answered, and its first topic is refused → the connection breaks → time passes → all is healed",
  },
  {
    name: "a moment with nothing but an unsaved answer may end the row of changed answers",
    start: "a lower list with its fan-out row",
    order: "the log are restored → a copy comes live → all is healed",
  },
  {
    name: "after a receipt has heard of a mailbox that was left the next one may wait for a page",
    start: "a mailbox that stands again behind mail from before the connection",
    order:
      "a copy comes live → the host puts off the newest → mail is answered with a wait → all is healed",
  },
  {
    name: "the end may wait for a page of a new connection where the last one had its page",
    start: "a whole list beside all else",
    order:
      "list is answered → the host ends the session → list is answered late, and its topics have to wait → the log and the records are restored → an older mail is answered → the connection breaks → all is healed",
  },
  {
    name: "a receipt goes no further than the reading that a page from the start began, also once a read has found no list",
    start: "a refusal beside a mailbox that came and went",
    order:
      "a message gets a second number → heartbeat is answered by another copy of the service → heartbeat is answered by another copy of the service → mail is answered with more → the host follows the name of its subagent → list is refused as malformed → the session moves on its path → all is healed",
  },
  {
    name: "a page of a full record ends each try of its read, and the page of a newer try may be dropped",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered late → mail is answered from a full record → mail gets its late answer → all is healed",
  },
  {
    name: "an end waits for the page behind a wait that can show a refused message",
    start: "a handled message before the first page of a new connection",
    order:
      "mail is answered from behind → another program has handled a copy → the host ends the session → the host refuses the oldest → all is healed",
  },
  {
    name: "a page with a wait lets no live copy go on before the next page, also once the wait is over",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "heartbeat is answered → mail is answered with a wait → the log and the records are restored → another program ends a topic → heartbeat is answered by another copy of the service → list is answered → a late live copy comes → all is healed",
  },
  {
    name: "a page of a full record lets no live copy go on before a normal page",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "heartbeat is answered → mail is answered from a full record → the log and the records are restored → another program ends a topic → heartbeat is answered by another copy of the service → list is answered → a late live copy comes → all is healed",
  },
  {
    name: "a heartbeat's removal counts for nothing once the end has gone out",
    start: "an ask for the list beside a whole one",
    order:
      "the service takes a topic off → heartbeat is answered late → the host handles the oldest and gives the end a second → heartbeat gets its late answer → all is healed",
  },
  {
    name: "a heartbeat ends no told removal once the end has gone out",
    start: "a removal to save beside an ask for the list",
    order:
      "the connection breaks → the log and the records are restored → the host has saved → a connection stands → the host ends the session → heartbeat is answered late → the host handles the oldest → heartbeat gets its late answer → all is healed",
  },
  {
    name: "a gap that a page named while its receipt was out waits with a place that was answered lower",
    start: "a read for a gap",
    order:
      "a copy comes live → a copy comes live → mail is answered with more → the host handles the oldest → the host handles the oldest → the host handles the oldest → receipt is answered → mail is answered → receipt is answered with a lower place → all is healed",
  },
  {
    name: "an end waits on a new connection for the receipt of an empty page that had no answer",
    start: "a place whose tries before the last are answered lower",
    order:
      "receipt is answered late → the host ends the session → the mailboxes are restored → heartbeat is answered → mail is answered late → receipt gets its late answer → mail gets its late answer → a new connection takes the place of the old one → all is healed",
  },
  {
    name: "a late answer to a receipt that names the mailbox of its own call asks for no read",
    start: "a read for a gap",
    order:
      "the host handles the oldest → receipt is answered late → the mailboxes are restored → time passes → mail is answered → receipt is answered → receipt gets its late answer → all is healed",
  },
  {
    name: "an end may wait for a receipt that the service calls malformed, though the pause of a lower place is longer",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "the log and the records are restored → mail is answered from behind → list is answered, and its topics have to wait → list is answered late → list gets its late answer → receipt is refused as malformed → the host ends the session → all is healed",
  },
  {
    name: "a follow made once more waits out the time that `later` named, also where a whole list has taken the topic",
    start: "idle",
    order:
      "the host follows its topic once more → list is answered, and its topics have to wait → the newest list in both are restored → heartbeat is answered by another copy of the service → list is answered → all is healed",
  },
  {
    name: "a copy waits behind a put-off one that another program of the host has handled",
    start: "a handled copy beside two open ones",
    order:
      "heartbeat is answered by another copy of the service → the host puts off the newest → another program has handled a copy → time passes → the host puts off the oldest → the records are restored → receipt is answered late → all is healed",
  },
  {
    name: "a gap that a receipt called malformed has named goes again at once after the regular heartbeat",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "the log and the records are restored → mail is answered from behind → list is answered, and its topics have to wait → list is answered late → list gets its late answer → receipt is refused as malformed → heartbeat is answered → the host ends the session → all is healed",
  },
  {
    name: "an end may wait for a receipt called malformed though the pause of an older try without use is longer",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "the program stops → time passes → receipt hears of the mailbox that it names → time passes → receipt is refused as malformed → receipt is refused as malformed → all is healed",
  },
  {
    name: "a receipt owes its place again where a page from the start has shown it lower while another mailbox was the present one",
    start: "a place whose tries before the last are answered lower",
    order:
      "the host follows the name of its subagent → heartbeat is answered by another copy of the service → the host ends the session → mail is answered → a copy is stored, and its live copy is late → time passes → mail is answered from behind → receipt is answered → a new connection takes the place of the old one → all is healed",
  },
  {
    name: "a page of a left mailbox ends the row of reads that found no list",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → list is answered, and its topics have to wait → receipt is answered by another copy of the service → mail is answered from a full record → the old stay ends, and the session moves on its path → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
