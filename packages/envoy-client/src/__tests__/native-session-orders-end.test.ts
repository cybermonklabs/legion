import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  { name: "a session at rest ends its list", start: "idle", order: "the host ends the session" },
  {
    name: "the end waits for a sign-in that is out, and names its list",
    start: "a sign-in beside all else",
    order: "the host ends the session → list is answered",
  },
  {
    name: "an answer that comes after the end is not taken in",
    start: "a sign-in beside all else",
    order:
      "list is answered late → the host ends the session → time passes → list gets its late answer",
  },
  {
    name: "an open question to the host does not hold the end",
    start: "an ask for the list beside a whole one",
    order: "the host ends the session → the host names its whole list",
  },
  {
    name: "a session without a connection ends once one stands",
    start: "idle",
    order: "the connection breaks → the host ends the session → a connection stands",
  },
  {
    name: "a session that no answer has named a list for ends its presence alone",
    start: "a marked wish without a saved list",
    order: "the host ends the session → the connection breaks → a connection stands",
  },
  {
    name: "no end is owed where no connection stood within the bound",
    start: "a full row",
    order: "the host ends the session → the rights shrink → time passes → time passes",
  },
  {
    name: "the end waits for a receipt that waits for its first page",
    start: "a removal on its way to the host",
    order: "a message gets a second number → the connection breaks → the host ends the session",
  },
  {
    name: "the end waits for the receipt that names the highest handled copy",
    start: "a whole list beside all else",
    order:
      "another program has stored a list → another program has handled a copy → the host ends the session",
  },
  {
    name: "the end waits for a receipt that waits for the first page of another mailbox",
    start: "idle",
    order:
      "a message gets a second number → the host ends the session → the mailboxes are restored → all is healed",
  },
  ...["the program stops", "the host ends the session"].map((end) => ({
    name: `a place that an answer has shown lower is named once the next mailbox has a page: ${end}`,
    start: "reads without an answer beside a place that is answered lower" as const,
    order: `mail is answered by another copy of the service → ${end}`,
  })),
  {
    name: "the end waits for a receipt that names a second number of a handled message",
    start: "a removal on its way to the host",
    order:
      "a message gets a second number → a new connection takes the place of the old one → the host ends the session → the newest list in both are restored → all is healed",
  },
  {
    name: "the end waits for a receipt that a sign-in still holds",
    start: "the first page on its way",
    order:
      "the log are restored → heartbeat is answered late → heartbeat gets its late answer → mail gets its late answer → the host ends the session → all is healed",
  },
  {
    name: "the end waits before any page for the receipt of what the host has handled",
    start: "a remembered list beside two unsaved ones",
    order:
      "the host has saved → the host follows its topic once more → list is answered, and its first topic is refused → a new connection takes the place of the old one → mail is answered → the host ends the session → the rights shrink → all is healed",
  },
  {
    name: "a heartbeat after the end that names another log makes no end go before the receipt",
    start: "a full row",
    order:
      "a new connection takes the place of the old one → the log are restored → the host ends the session → heartbeat is answered → all is healed",
  },
  {
    name: "nor does one that wants the names",
    start: "a handled copy beside two open ones",
    order:
      "a new connection takes the place of the old one → the log and the records are restored → the host ends the session → heartbeat is answered → all is healed",
  },
  {
    name: "the end waits for a refusal by the library itself whose wait is over before the bound",
    start: "a refusal by the library itself that has to wait for a second",
    order: "the host ends the session → all is healed",
  },
  {
    name: "the end does not wait for a new place whose receipt has to wait beyond the bound",
    start: "a receipt that has to wait for a minute",
    order:
      "a copy is stored, and its live copy is lost → heartbeat is answered → mail is answered → the host handles the oldest → the host ends the session → all is healed",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}

test("a place that an answer shows lower goes again after a pause, and a new one at once", () => {
  for (const order of [
    "the host handles the oldest → receipt is answered with a lower place",
    "the host handles the oldest → receipt is answered with a lower place → the host handles the oldest",
    "the host handles the oldest → the host handles the oldest → receipt is answered with a lower place",
    "the host handles the oldest → receipt is answered with a lower place → time passes → receipt is answered with a lower place",
  ])
    expect(faultsOfOrder("a full row", order)).toEqual([]);
});

test("one read goes at once after the sign-in of a recovery", () => {
  expect(faultsOfOrder("a read beside a lost list", "list is answered → list is answered")).toEqual(
    []
  );
});
