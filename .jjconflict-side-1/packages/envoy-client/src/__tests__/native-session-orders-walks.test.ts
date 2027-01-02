import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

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
  {
    name: "a remembered list goes out in the stay for which the host has named its topics, also before its save",
    start: "a whole list beside an unsaved removal",
    order:
      "the session moves on its path → another program has stored a list → list is answered → the newest list in both are restored → list is answered",
  },
  {
    name: "a topic is added back where the list that waits for its save is of another stay",
    start: "a marked wish without a saved list",
    order:
      "list is answered late → the session moves on its path → another program has stored a list → list gets its late answer → the host no longer knows its list → list is answered, and its topics have to wait",
  },
  {
    name: "an end of one second leaves out a refusal that only the reading before has shown",
    start: "a remembered list on its way",
    order:
      "a copy is stored, and its live copy is late → list is answered late, and its topics have to wait → list gets its late answer → a late live copy comes with a damaged header → mail is answered → mail is answered with more → the host refuses the oldest and gives the end a second",
  },
  {
    name: "a receipt that was answered with a lower place stands not still while another mailbox is the present one",
    start: "a refused read whose mail has all come",
    order:
      "a message gets a second number → receipt is answered with a lower place → mail is answered by another copy of the service → time passes",
  },
  {
    name: "a repeat after a lower place begins its own silence",
    start: "a change that has found no list twice",
    order:
      "another program ends a topic → a message gets a second number → receipt is answered with a lower place → the rights shrink → time passes",
  },
  {
    name: "a receipt that was answered with a lower place stands not still while a sign-in is owed",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail is answered with a message that is given again → the log are restored → heartbeat is answered by another copy of the service → list is refused as malformed → time passes",
  },
  {
    name: "a stop leaves out a refusal whose message the last page of the present reading lacks",
    start: "a refusal beside a mailbox that came and went",
    order:
      "the host refuses the oldest → refuse is answered by another copy of the service → the program stops → mail is answered from behind",
  },
  {
    name: "a page that comes further than its read has named is progress, also up to a number from an earlier connection",
    start: "a refusal beside a mailbox that came and went",
    order:
      "a new connection takes the place of the old one → a message gets a second number → mail is answered with more → mail is answered with a wait → time passes → the rights shrink → time passes",
  },
  {
    name: "a wait that the page of an older try names for another mailbox holds the reads",
    start: "a read that waits since it named a mailbox",
    order:
      "the mailboxes are restored → a copy of another project is stored → heartbeat is answered by another copy of the service → time passes → the host follows its topic once more → the session moves on its path → list is answered, and its topics have to wait → another program has stored a list → mail is answered from behind → mail is answered with a wait",
  },
  {
    name: "a copy that the host has put off may hold the place although a page from the start leaves it out",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "a message for a mode comes live → time passes → a copy is stored, and its live copy is lost → mail is answered from behind → another program has handled a copy → receipt is answered by another copy of the service → the host puts off the oldest",
  },
  {
    name: "a saved gap of a full record waits for the first page where another mailbox is the present one",
    start: "a refused read whose mail has all come",
    order:
      "a handled message gets a second number → the log and the records are restored → mail is answered from a full record → receipt is answered by another copy of the service → mail is answered from a full record",
  },
  {
    name: "an end may wait for the first page that can bring back a mailbox with a handled message",
    start: "a second word on a mailbox that stands again behind an older page",
    order:
      "the host handles the newest → the host ends the session → a new connection takes the place of the old one → mail is answered → receipt is answered → the connection breaks → the host puts off the oldest",
  },
  {
    name: "a stop may wait for the next page that can show a refused message",
    start: "a handled copy beside two open ones",
    order:
      "receipt is answered by another copy of the service → mail is answered with more → time passes → the program stops → receipt is answered by another copy of the service → the host refuses the oldest",
  },
  {
    name: "a newer list after a move is judged by the topics that the host has named and not yet saved",
    start: "a whole list beside an unsaved removal",
    order:
      "the session moves on its path → another program has stored a list → list is answered, and its topics have to wait → the service takes a topic off → list is answered, and its topics have to wait",
  },
  {
    name: "the tries of two refusals from before the present mailbox leave no more ways open than the refusals",
    start: "a refusal that has to wait",
    order:
      "the host refuses the oldest → refuse has to wait for a minute → time passes → time passes → time passes → time passes → time passes → heartbeat is answered by another copy of the service → a copy comes live",
  },
  {
    name: "a refusal goes under the number of the present reading, whatever a live copy from before it has shown",
    start: "a refusal beside a mailbox that came and went",
    order:
      "heartbeat is answered by another copy of the service → a message gets a second number → mail is answered → the host refuses the oldest",
  },
  {
    name: "an end waits for no refusal whose number the present reading has not shown and cannot show in time",
    start: "a copy of a mailbox that stands again beside its first read",
    order:
      "a new connection takes the place of the old one → the host handles the oldest → time passes → mail is answered → the host handles the oldest → receipt is answered by another copy of the service → mail is answered with a wait → the host refuses the oldest and gives the end a second",
  },
  {
    name: "a gap that only a dropped page of a full record has brought tells of no recovery that is over since",
    start: "a gap that came with the whole list",
    order:
      "time passes → mail is answered with a message that is given again → the records are restored → mail is answered from a full record",
  },
  {
    name: "a whole list names a follow that waits in later, also once the host has followed the topic again",
    start: "a program whose saved list no store has any more",
    order:
      "list is answered late, and its topics have to wait → list gets its late answer → list is answered, and its topics have to wait → the host follows the name of its subagent → the host follows its topic once more → list finds no list",
  },
  {
    name: "an end waits for no refusal that a wait named under another mailbox still holds",
    start: "a refusal beside a mailbox that came and went",
    order:
      "a message for a mode comes live → the mailboxes are restored → the host follows the name of its subagent → heartbeat is answered → the host ends the session → mail is answered with a message that is given again → heartbeat is answered late → refuse is answered by another copy of the service → refuse has to wait for a minute",
  },
  {
    name: "receipts stand still from the answer to an older one on, where the newer one was called malformed",
    start: "a refused read whose mail has all come",
    order:
      "a message gets a second number → time passes → a message gets a second number → receipt is refused as malformed → receipt is answered → time passes",
  },
  {
    name: "a refusal has its answer under the second number of its message, which comes behind a gap",
    start: "a remembered list on its way",
    order:
      "a message for a mode comes live → list is answered, and its topics have to wait → a message gets a second number → the host refuses the oldest → refuse is answered late",
  },
  {
    name: "a copy of a mailbox that was left asks for a read of its own, also while a read for an older word is out",
    start: "idle",
    order:
      "a copy is stored, and its live copy is late → a copy comes live → mail is answered by another copy of the service → a late live copy comes with a damaged header → mail is answered from behind",
  },
  {
    name: "a gap that the save of a list has told holds no live copy back once the host puts it off",
    start: "a refused read whose mail has all come",
    order:
      "the host changes another topic → the newest list in both are restored → another program follows a topic → list is answered late → an older mail is answered → list gets its late answer → the host puts off the oldest",
  },
  {
    name: "a read asks once more which mailbox stands, where the host puts off a second message while the first such read is out",
    start: "a refusal beside a mailbox that came and went",
    order:
      "a copy comes live → the host puts off the oldest → refuse is answered by another copy of the service → the host puts off the oldest",
  },
  {
    name: "a page of an older read ends the pause that a newer one's answer began, so the read of another mailbox goes at once",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail ends below the number that it asked for → an older mail is answered → heartbeat is answered by another copy of the service → the newest list in both are restored",
  },
  {
    name: "a message that the host put off is refused once the host takes its mode no more, also where another program has handled it",
    start: "idle",
    order:
      "a message for a mode comes live → the rights grow → another program has handled a copy → the host puts off the oldest → the host takes other modes",
  },
  {
    name: "a stop sends a place that was answered lower one last time before its pause is over",
    start: "reads without an answer beside a place that is answered lower",
    order:
      "mail finds no list → the log are restored → list is answered → receipt hears of the mailbox that it names → the program stops",
  },
  {
    name: "a late page of a read that has its page ends the pause after another try's answer of no use",
    start: "a late first page beside a newer try",
    order:
      "time passes → an older mail is answered → mail names no mailbox and hears of another one → mail gets its late answer",
  },
  {
    name: "a removal that a stored has left standing waits for its pause, also where that answer ends another of the same save",
    start: "a list that lacks a project beside new rights",
    order:
      "the service takes a topic off → the service takes a topic off → heartbeat is answered → a new connection takes the place of the old one → another program follows a topic → list is stored behind a removal",
  },
  {
    name: "a sign-in that has heard nothing but no_list for two minutes is told as standing mail",
    start: "a whole list beside an unsaved removal",
    order:
      "the old stay ends, and the session moves on its path → time passes → an older list is answered → time passes → the connection breaks → the log and the records are restored → time passes",
  },
  {
    name: "the refusal of an older receipt that comes after two minutes may count for nothing",
    start: "a handled copy beside two open ones",
    order:
      "time passes → receipt is answered → the mailboxes are restored → time passes → the host handles the oldest → time passes",
  },
  {
    name: "a page with a message that the library may have forgotten moves the mail, also where a second number of it came live",
    start: "a message whose mode the host takes no more",
    order:
      "a copy is stored, and its live copy is late → a handled message gets a second number → the rights grow → the newest list in both are restored → time passes → a connection stands → another program follows a topic",
  },
  {
    name: "a late refusal of a receipt for the mailbox before ends no pause of the present one's receipt",
    start: "a long wait beside a later try",
    order:
      "a handled message gets a second number → time passes → the mailboxes are restored → receipt is answered → mail is answered → receipt hears of the mailbox that it names",
  },
  {
    name: "the same with a new copy and a receipt that no answer has shown",
    start: "a long wait beside a later try",
    order:
      "a handled message gets a second number → time passes → the mailboxes are restored → receipt is answered → a copy is stored, and its live copy is lost → mail is answered → the host handles the oldest → receipt hears of the mailbox that it names",
  },
  {
    name: "a gap waits out the pause after another mailbox also behind the receipt that a new connection has let go",
    start: "a long wait beside a later try",
    order:
      "a handled message gets a second number → time passes → a gap is stored → receipt is answered by another copy of the service → a new connection takes the place of the old one → mail is answered from behind → receipt is refused as malformed",
  },
  {
    name: "a put-off message that comes from memory leaves the number where the page from the start has set it",
    start: "a put-off message behind a mailbox that came and went",
    order:
      "the host follows its topic once more → heartbeat is answered → heartbeat is answered by another copy of the service → mail is answered → mail is answered with a wait → a late live copy comes",
  },
  {
    name: "a sign-in that is owed for two minutes is told as standing mail also while a save that failed waits to go again",
    start: "a whole list beside an unsaved removal",
    order:
      "time passes → list is answered → the rights shrink → the old stay ends, and the session moves on its path → time passes → a connection stands → the host cannot save",
  },
  {
    name: "a removal that another log's list has outlived is called saved once more",
    start: "a read service behind open mail",
    order:
      "the service takes a topic off → heartbeat is answered → list is refused as malformed → heartbeat is answered by another copy of the service → the log and the records are restored",
  },
  {
    name: "bad_request to the read of a mailbox that was left is not told, also after two reads that found no list",
    start: "a read that has found no list twice",
    order:
      "list is answered, and its topics have to wait → time passes → heartbeat is answered by another copy of the service → mail is refused as malformed",
  },
  {
    name: "no_list to such a read leaves the new mailbox's read to go at once after the sign-in",
    start: "a read that has found no list twice",
    order:
      "list is answered → time passes → the mailboxes are restored → the host changes another topic → heartbeat is answered → fan-out stops reading → mail finds no list",
  },
  {
    name: "a refused message that came again under a second number needs no new reading up to that number",
    start: "a message that was hidden from the page that went over it",
    order:
      "the host takes other modes → a message for a mode comes live → a message gets a second number → a late live copy comes with a damaged header",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, `${order} → all is healed`)).toEqual([]);
  });
}
