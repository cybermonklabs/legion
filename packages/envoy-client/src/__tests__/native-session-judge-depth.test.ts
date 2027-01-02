import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const cases = [
  {
    name: "a reset retains page numbers as reach",
    start: "just connected",
    order: "mail is answered → the host puts off the oldest → time passes",
  },
  {
    name: "an optional pre-reset page does not revoke the earlier mailbox reach",
    start: "a read beside a lost list",
    order:
      "a new connection takes the place of the old one → heartbeat is answered → the mailboxes are restored",
  },
  {
    name: "an outdated mailbox answer ends its own open call",
    start: "a read beside a lost list",
    order: "the mailboxes are restored → heartbeat is answered → mail gets its late answer",
  },
  {
    name: "a page asked for before a changed list still brings its copies in the same mailbox",
    start: "a sign-in beside all else",
    order: "another program has stored a list → a copy is stored, and its live copy is lost",
  },
  {
    name: "another changed answer does not revoke permission to ask for a lost list",
    start: "a read beside a lost list",
    order: "list is answered → another program has stored a list → a copy comes live",
  },
  {
    name: "a later changed answer does not revoke an unanswered whole-list request",
    start: "a read beside a lost list",
    order:
      "time passes → time passes → an older list is answered → another program has stored a list",
  },
  {
    name: "a no-list answer asked for before another log was heard cannot require a slept gap",
    start: "a read beside a lost list",
    order:
      "heartbeat is answered → list is answered, and its topics have to wait → another program has stored a list",
  },
  {
    name: "a heartbeat cannot invalidate list answers while a whole list is already owed",
    start: "a read beside a lost list",
    order: "list is answered, and its topics have to wait → heartbeat is answered",
  },
  {
    name: "an unreported restored place is checked after a new copy supplies a receipt",
    start: "idle",
    order: "the newest list in both are restored → another program has stored a list",
  },
  {
    name: "a first copy may establish a new-log sign-in before settled copies stay live",
    start: "idle",
    order: "another program has stored a list → heartbeat is answered → the log are restored",
  },
  {
    name: "another program's added topic becomes the host's observed list",
    start: "a whole list beside all else",
    order:
      "list is answered, and its first topic is refused → the log and the records are restored → another program has stored a list",
  },
  {
    name: "a newer same-log list can end an old topic while the loss mark stands",
    start: "a remembered list on its way",
    order: "list is answered late, and its topics have to wait",
  },
  {
    name: "a pre-heartbeat no-list answer may still authorize a whole request",
    start: "a sign-in beside all else",
    order: "the log are restored → heartbeat is answered",
  },
  {
    name: "an old-list live copy cannot invalidate a recovery whose first list was cleared",
    start: "a whole list beside all else",
    order: "a copy comes live",
  },
  {
    name: "a refused receipt for an old mailbox does not observe a backward new place",
    start: "idle",
    order: "a copy comes live → the mailboxes are restored",
  },
  {
    name: "a whole request records acceptance of an optional earlier no-list answer",
    start: "a read beside a lost list",
    order: "the mailboxes are restored → a copy comes live",
  },
  {
    name: "a live copy of a log that a heartbeat has named already resets no list answer",
    start: "a read for a gap",
    order: "the log and the records are restored → heartbeat is answered → a copy comes live",
  },
  {
    name: "a page asked for before an ordinary changed list still establishes its mailbox",
    start: "a read beside a lost list",
    order: "the connection breaks → another program has stored a list → the mailboxes are restored",
  },
  {
    name: "a page asked for before an ordinary changed list brings its copies on this connection",
    start: "a read beside a lost list",
    order: "the connection breaks → the mailboxes are restored → another program has stored a list",
  },
  {
    name: "a read that hears no_list after the sign-in was stored owes a new sign-in",
    start: "a whole list beside all else",
    order:
      "the host puts off the oldest → list is answered, and its topics have to wait → the log and the records are restored",
  },
  {
    name: "an answer to a list of an older connection shortens no wait that the service named",
    start: "a sign-in beside all else",
    order:
      "fan-out stops reading → the log are restored → list is answered, and its topics have to wait",
  },
  {
    name: "a second list with waiting topics lowers no read below a copy that came",
    start: "a sign-in beside all else",
    order:
      "a copy comes live → list is answered, and its topics have to wait → list is answered late, and its topics have to wait",
  },
];

for (const { name, start, order } of cases) {
  test(`judge: ${name}`, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}

test("an other-log live copy cannot cause a second whole-list question after stored recovery", () => {
  expect(
    faultsOfOrder(
      "a read beside a lost list",
      "list is answered, and its topics have to wait → a copy comes live"
    )
  ).toEqual([]);
});
