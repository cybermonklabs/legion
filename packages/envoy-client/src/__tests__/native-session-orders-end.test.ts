import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/control-orders";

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
    order: "list is answered late → the host ends the session → time passes → list gets its late answer",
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
  expect(
    faultsOfOrder("a read beside a lost list", "list is answered → list is answered")
  ).toEqual([]);
});
