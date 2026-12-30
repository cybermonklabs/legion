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
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
