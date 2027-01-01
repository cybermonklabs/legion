import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a copy that comes live again after its mailbox came and went is given",
    start: "a put-off message behind a mailbox that came and went",
    order: "a late live copy comes → a copy comes live → all is healed",
  },
  {
    name: "the last receipt goes out before a stop within a second",
    start: "a full row",
    order: "the host handles the oldest and gives the stop a second → all is healed",
  },
  {
    name: "the last receipt goes out before an end within a second",
    start: "a full row",
    order: "the host handles the oldest and gives the end a second → all is healed",
  },
  {
    name: "the last refusal goes out before a stop within a second",
    start: "a full row",
    order: "the host refuses the oldest and gives the stop a second → all is healed",
  },
  {
    name: "the last refusal goes out before an end within a second",
    start: "a full row",
    order: "the host refuses the oldest and gives the end a second → all is healed",
  },
  {
    name: "a sign-in between two tries begins no pause of a change anew",
    start: "a change that was overtaken twice beside a sign-in",
    order: "another program has stored a list → list is answered → all is healed",
  },
  {
    name: "a late bad_request to a list that a sign-in has replaced counts for nothing",
    start: "a change beside the sign-in that takes its place",
    order: "an older list is refused as malformed → all is healed",
  },
  {
    name: "a late bad_request to a list counts for nothing once a replaced session has signed in",
    start: "idle",
    order:
      "the host changes a topic → the records are restored → heartbeat is answered → time passes → an older list is refused as malformed → all is healed",
  },
  {
    name: "a read that has found no list twice waits before it goes again",
    start: "a read that has found no list twice",
    order: "list is answered → all is healed",
  },
  {
    name: "a message for a mode that the host stopped taking is not given again",
    start: "idle",
    order:
      "a message for a mode comes live → the host takes other modes → the host puts off the oldest → all is healed",
  },
  {
    name: "mail that has all come is not told as standing still",
    start: "a refused read whose mail has all come",
    order: "all is healed",
  },
  {
    name: "an end of one second is not told as waiting for two minutes",
    start: "an end beside a follow that waited for two minutes",
    order: "list is answered → time passes → all is healed",
  },
  {
    name: "the end waits for no receipt whose first page can come only after the bound",
    start: "a handled message before the first page of a new connection",
    order: "mail has to wait for a minute → the host ends the session → all is healed",
  },
  {
    name: "a finished stop takes no end",
    start: "idle",
    order: "the program stops → the host ends the session → all is healed",
  },
  {
    name: "a read from the start for a message that a page has passed over is called one",
    start: "a late first page beside a newer try",
    order: "mail is answered → mail gets its late answer → all is healed",
  },
  {
    name: "a second answer to one refusal counts for nothing",
    start: "a refusal beside a mailbox that came and went",
    order:
      "refuse is answered by another copy of the service → a refusal gets a second answer → all is healed",
  },
  {
    name: "the wait that the service named for a refusal outlives a word on another mailbox",
    start: "a refusal that has to wait",
    order:
      "heartbeat is answered by another copy of the service → mail is answered → all is healed",
  },
  {
    name: "a heartbeat from before a page does not end the wait of that page",
    start: "two pages that each name a wait",
    order: "heartbeat gets its late answer → all is healed",
  },
  {
    name: "the gap of a page comes before a copy that this page is the first to show",
    start: "idle",
    order:
      "a copy of another project is stored → a copy comes live → mail is answered → a gap is stored → the rights grow → a connection stands → list is answered → mail is answered → all is healed",
  },
  {
    name: "an unreadable copy of a connection that was given up counts for nothing",
    start: "idle",
    order:
      "a new connection takes the place of the old one → mail is answered → an unreadable copy of the connection before comes → all is healed",
  },
  {
    name: "the wait of a refusal stands under a new mailbox too",
    start: "a refusal that has to wait",
    order: "the mailboxes are restored → heartbeat is answered → mail is answered → all is healed",
  },
  {
    name: "the first read of a connection names no mailbox while a read that names one has to wait",
    start: "a read that waits since it named a mailbox",
    order:
      "a new connection takes the place of the old one → mail is answered from behind → time passes → all is healed",
  },
  {
    name: "a wait outlives the heartbeat that lets a refused read go again",
    start: "a refused read whose mail has all come",
    order:
      "mail has to wait for a minute → heartbeat is answered by another copy of the service → all is healed",
  },
  {
    name: "a stop does not wait for a first page that the service holds back past its bound",
    start: "two pages that each name a wait",
    order: "the connection breaks → the program stops → all is healed",
  },
  {
    name: "a page that brings nothing and ends below its reach counts like no answer",
    start: "a read that waits since it named a mailbox",
    order: "time passes → mail ends below the number that it asked for → all is healed",
  },
  {
    name: "a page of another mailbox than its read names counts for nothing",
    start: "a read for a gap",
    order: "mail is answered for another mailbox than it names → all is healed",
  },
  {
    name: "another mailbox for a read that names none counts for nothing",
    start: "a late first page beside a newer try",
    order: "mail names no mailbox and hears of another one → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
