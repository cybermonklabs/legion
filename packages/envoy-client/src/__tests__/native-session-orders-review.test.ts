import { expect, test } from "bun:test";
import { faultsOfOrder } from "../../test/native/session-orders/control-orders";

const orders = [
  {
    name: "a start with the mark and no saved list tells of the restored topic before it signs in",
    start: "a marked wish without a saved list",
    order: "list is answered",
  },
  {
    name: "a sign-in waits for no save but that of its own restored topic",
    start: "a restored-topic save already finished",
    order: "another program has stored a list → list is answered",
  },
  {
    name: "two answers to one list tell of a restored topic once",
    start: "a marked whole-list retry",
    order: "an older list is answered → list is answered → the host has saved",
  },
  {
    name: "a lower list keeps the threshold by which live copies go on",
    start: "a lower list with its fan-out row",
    order: "the host names its whole list",
  },
  {
    name: "another program's higher place ends no copy that this host still has",
    start: "a handled copy beside two open ones",
    order: "another program has handled a copy → receipt is answered → the host handles the newest",
  },
  {
    name: "a new reading names the highest copy that the break dropped",
    start: "a read service behind open mail",
    order: "the host puts off the newest → time passes",
  },
  {
    name: "a handled message is not given again under a second number that came while the row was full",
    start: "a handled copy beside two open ones",
    order: "a handled message gets a second number → receipt is answered",
  },
  {
    name: "a first page of another mailbox than the one heard since asks once more",
    start: "the first page on its way",
    order: "the mailboxes are restored → a copy comes live → mail gets its late answer",
  },
];

for (const { name, start, order } of orders) {
  test(name, () => {
    expect(faultsOfOrder(start, order)).toEqual([]);
  });
}

test.failing("a lower list with the rights of before is stated again under the present ones", () => {
  expect(
    faultsOfOrder(
      "a lower list under the rights of before",
      "list is answered → the host names its whole list"
    )
  ).toEqual([]);
});
