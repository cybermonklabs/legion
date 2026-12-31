import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/control-orders";

const orders = [
  {
    name: "a live copy of the log that a changed list has named already begins no other sign-in",
    start: "a read service behind open mail",
    order:
      "the log are restored → heartbeat is answered late → heartbeat gets its late answer → list is answered → a copy comes live",
  },
  {
    name: "a heartbeat that names another log than the saved list gives up the first sign-in",
    start: "a read for a gap",
    order:
      "the log are restored → the program starts anew → a connection stands → heartbeat is answered → time passes",
  },
  {
    name: "a topic that the service took off with a reason is not added back, and no sign-in waits for it",
    start: "a whole list beside an unsaved removal",
    order: "list is answered",
  },
  {
    name: "a list of the same log with a higher number adds nothing back, and no sign-in waits for it",
    start: "an ask for the list beside a whole one",
    order: "another program ends a topic",
  },
  {
    name: "a remembered list that the service has a newer one for adds nothing back",
    start: "a remembered list on its way",
    order: "the host changes a topic → list is answered late, and its topics have to wait",
  },
  {
    name: "a topic that an ordinary change finds gone under another log is no wish any more",
    start: "a restored-topic save already finished",
    order: "list is answered, and its topics have to wait → the log and the records are restored",
  },
  {
    name: "a first page behind a handled copy owes no receipt for it",
    start: "just connected",
    order: "another program has handled a copy",
  },
  {
    name: "the place of the service finishes no copy that the host has put off",
    start: "a full row",
    order: "another program has handled a copy → the host puts off the oldest",
  },
  {
    name: "a live copy of another log begins no new reading",
    start: "a read beside a lost list",
    order: "a copy comes live",
  },
  {
    name: "a copy that is hidden from the first page owes no receipt",
    start: "a read for a gap",
    order: "the rights shrink → a copy comes live",
  },
  {
    name: "a put-off copy that the service has passed holds back no live copy",
    start: "a read service behind open mail",
    order: "another program has handled a copy → the host puts off the oldest",
  },
  {
    name: "another program that has handled a copy has handled those before it too",
    start: "a read service behind open mail",
    order: "the host puts off the oldest → another program has handled a copy",
  },
  {
    name: "a live copy after the end of the session takes no list's place",
    start: "a read beside a lost list",
    order:
      "another program has stored a list → list is answered late, and its topics have to wait → the host ends the session → a copy comes live → list gets its late answer",
  },
  {
    name: "a live copy after the end of the session is owed no reach",
    start: "a handled copy beside two open ones",
    order:
      "the mailboxes are restored → the host ends the session → a copy comes live → a new connection takes the place of the old one",
  },
  {
    name: "a live copy of another log takes no list's place before the new rights have a stored list",
    start: "a read service behind open mail",
    order:
      "the rights shrink → the log and the records are restored → another program ends a topic → a connection stands → a copy comes live",
  },
  {
    name: "a removal counts from the list that states new rights beside a live copy of another log",
    start: "a read service behind open mail",
    order:
      "the rights shrink → the log and the records are restored → the service takes a topic off → another program follows a topic → a connection stands → a copy comes live",
  },
  {
    name: "the place of another program passes the copies that were hidden from it",
    start: "a read service behind open mail",
    order:
      "the mailboxes are restored → a copy of another project is stored → another program has handled a copy → the rights grow → a copy of another project is stored",
  },
  {
    name: "a receipt may pass a put-off copy that another program has handled",
    start: "a handled copy beside two open ones",
    order:
      "the host puts off the oldest → another program has handled a copy → a new connection takes the place of the old one",
  },
  {
    name: "a save is judged by what the host had asked for when it got it",
    start: "a restored-topic save already finished",
    order:
      "the log and the records are restored → the host changes another topic → list is answered, and its topics have to wait → another program has stored a list → the host changes another topic → list is answered → the host changes another topic",
  },
  {
    name: "without a saved list a topic is taken on again once its removal was told",
    start: "a marked wish without a saved list",
    order:
      "the service takes a topic off → another program follows a topic → heartbeat is answered → another program follows a topic",
  },
  {
    name: "the page of the second try of a first read need not count",
    start: "the first page on its way",
    order: "time passes → a copy comes live → mail gets its late answer",
  },
  {
    name: "a page of a read from before a new mailbox counts for nothing",
    start: "a removal on its way to the host",
    order:
      "a new connection takes the place of the old one → the mailboxes are restored → a message gets a second number",
  },
  {
    name: "only a later read settles which mailbox stands",
    start: "a lower list with its fan-out row",
    order:
      "heartbeat is answered late → the mailboxes are restored → a copy comes live → heartbeat gets its late answer",
  },
  {
    name: "the first live number of a new mailbox counts for nothing",
    start: "a removal on its way to the host",
    order:
      "the mailboxes are restored → list is answered late → a gap is stored → mail is answered from behind",
  },
  {
    name: "a number that a reading has reached is owed no other read",
    start: "a removal on its way to the host",
    order:
      "the log and the records are restored → another program has stored a list → a new connection takes the place of the old one → mail is answered from behind",
  },
  {
    name: "the sign-in waits for a topic that only the host's own list brings back",
    start: "a restored-topic save already finished",
    order: "the log and the records are restored → an older list is answered → list is answered",
  },
  {
    name: "the sign-in waits for the question that waits for a save",
    start: "an ask for the list beside a whole one",
    order: "the host no longer knows its list → the log are restored → list is answered",
  },
  {
    name: "the mark of an earlier program opens no recovery in this one",
    start: "a whole list beside an unsaved removal",
    order:
      "another program ends a topic → the program starts anew → a connection stands → heartbeat is answered",
  },
  {
    name: "each page of a recovery brings gaps that say they slept",
    start: "a remembered list on its way",
    order:
      "list is answered, and its first topic is refused → mail is answered → a copy of another project is stored → the host puts off the oldest",
  },
  {
    name: "a question beside a recovery leaves its first page owed",
    start: "a whole list beside all else",
    order: "the host puts off the oldest → list is answered → the log are restored",
  },
  {
    name: "a new page leads back to a mailbox that was left",
    start: "a restored-topic save already finished",
    order:
      "list is answered, and its topics have to wait → heartbeat is answered late → the mailboxes are restored → heartbeat is answered → heartbeat gets its late answer",
  },
  {
    name: "a named wait asks for the same call again",
    start: "a whole list beside an unsaved removal",
    order:
      "fan-out stops reading → the log are restored → list is answered, and its topics have to wait → time passes",
  },
  {
    name: "a read that heard no_list waits out a pause after the sign-in",
    start: "a restored-topic save already finished",
    order:
      "list is answered, and its topics have to wait → the newest list in both are restored → mail is answered",
  },
  {
    name: "a heartbeat confirms a list that was lost before its answer came",
    start: "just connected",
    order:
      "heartbeat is answered late → the newest list in both are restored → mail is answered from behind → heartbeat gets its late answer",
  },
  {
    name: "a message under a new number is asked for once more before the place goes on",
    start: "a whole list beside an unsaved removal",
    order: "the mailboxes are restored",
  },
  {
    name: "a second number of a confirmed message is asked for once more",
    start: "a full row",
    order:
      "the host puts off the oldest → the connection breaks → a handled message gets a second number → another program has handled a copy",
  },
  {
    name: "a page passes over the old number of a message that it shows under a new one",
    start: "just connected",
    order: "another program has handled a copy → a message gets a second number → all is healed",
  },
  {
    name: "a page from before a recovery does not count as the first try of the recovery's read",
    start: "a sign-in beside all else",
    order: "the host puts off the oldest → time passes → all is healed",
  },
  {
    name: "a place waits for the answer to a refusal below it, also where a page no longer shows that copy",
    start: "a read for a gap",
    order:
      "the host refuses the oldest → refuse is answered late → the connection breaks → all is healed",
  },
  {
    name: "a confirmed copy that a later read brings again is asked for once more",
    start: "a read beside a lost list",
    order:
      "mail gets its late answer → the connection breaks → the host puts off the newest → all is healed",
  },
  {
    name: "a read without a number that is out already settles which mailbox stands",
    start: "the first page on its way",
    order:
      "the host changes another topic → list is answered late, and its topics have to wait → the mailboxes are restored → time passes → a gap is stored → a copy is stored, and its live copy is late → mail gets its late answer → all is healed",
  },
  {
    name: "a topic that the service could not judge waits before the host has saved it",
    start: "a remembered list beside two unsaved ones",
    order:
      "list is answered, and its topics have to wait → the connection breaks → time passes → all is healed",
  },
  {
    name: "a live copy says nothing of the log while a sign-in is owed",
    start: "a whole list beside an unsaved removal",
    order:
      "list is answered, and its first topic is refused → the log are restored → the service takes a topic off → a copy comes live → all is healed",
  },
  {
    name: "a restored topic's notice comes alone where its list is saved already",
    start: "a whole list beside all else",
    order:
      "a copy is stored, and its live copy is late → the log and the records are restored → list is answered, and its topics have to wait → a late live copy comes → all is healed",
  },
  {
    name: "a message with two numbers stands where the lower one does",
    start: "a page half given",
    order:
      "the host puts off the oldest → the mailboxes are restored → a message gets a second number → another program has handled a copy → the host puts off the oldest → all is healed",
  },
  {
    name: "a try of a read that is still out is no standstill once an older one has brought everything",
    start: "a whole list beside all else",
    order: "list is answered → time passes → mail is answered late → all is healed",
  },
  {
    name: "a page that brings mail and names a wait ends the standstill of the reads",
    start: "a read service behind open mail",
    order: "the connection breaks → time passes → all is healed",
  },
  {
    name: "a read that is refused brings no mail, so its standstill goes on",
    start: "an ask for the list beside all else",
    order: "time passes → the host cannot name its list → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
