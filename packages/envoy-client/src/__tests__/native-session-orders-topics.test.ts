import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const REMOVAL = "a removal on its way to the host";
const WHOLE = "a whole list beside an unsaved removal";

const orders = [
  {
    name: "a removal is told once and its word goes out",
    start: "idle",
    order: "the service takes a topic off → heartbeat is answered",
  },
  {
    name: "a list answer brings the removal before a heartbeat does",
    start: "idle",
    order: "the service takes a topic off → the host changes another topic → list is answered",
  },
  {
    name: "a heartbeat from before the save does not end what is told",
    start: REMOVAL,
    order: "heartbeat is answered late → the host has saved → heartbeat gets its late answer",
  },
  {
    name: "a failed save tells the same removal again",
    start: REMOVAL,
    order: "the host cannot save → time passes",
  },
  {
    name: "a follow of what was followed before ends with the save of the removal",
    start: REMOVAL,
    order: "the host follows its topic once more → the host has saved",
  },
  {
    name: "a new follow stays, and goes out after the save of the removal",
    start: REMOVAL,
    order: "the host changes a topic → the host changes a topic → the host has saved",
  },
  {
    name: "another program follows a removed topic again",
    start: REMOVAL,
    order:
      "another program follows a topic → the host has saved → heartbeat is answered → list is answered",
  },
  {
    name: "a stored list with a topic that its own try added ends the removal under a new log",
    start: WHOLE,
    order: "the log and the records are restored → list is answered → the host has saved",
  },
  {
    name: "another program ends a topic",
    start: "idle",
    order: "another program ends a topic → heartbeat is answered → list is answered",
  },
  {
    name: "a host that knows no list keeps the list of the service after a changed answer",
    start: "an ask for the list beside a whole one",
    order: "the host no longer knows its list",
  },
  {
    name: "a host that knows no list after a loss of all says that its follows are gone",
    start: "an ask for the list beside all else",
    order: "the host no longer knows its list → list is answered",
  },
  {
    name: "a sign-in takes the place of the list that is out, whose answer counts for nothing",
    start: "idle",
    order:
      "the host changes another topic → the records are restored → heartbeat is answered → time passes → an older list is answered",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}
