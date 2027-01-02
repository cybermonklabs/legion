import { expect, test } from "bun:test";
import { gapIdOf, hexId } from "../../test/native/hex-id";
import { Bench, list, start } from "../../test/native/session-judge/cases";
import { SESSION } from "../../test/native/session-judge/context";
import { faultsOfOrder } from "../../test/native/session-orders/faults-of-order";

const orders = [
  {
    name: "a gap that came with the whole list is told by its save, and by no page beside it",
    start: "a gap that came with the whole list",
    order: "mail is answered",
  },
  {
    name: "a gap that came with a changed list is saved with that list",
    start: "a gap that came with a changed list",
    order: "at the start",
  },
  {
    name: "a saved list that no store has any more comes back with a word on what is lost",
    start: "a program whose saved list no store has any more",
    order: "at the start",
  },
  {
    name: "another list under the number of the saved one is taken in",
    start: "another list under the number of the saved one",
    order: "at the start",
  },
  {
    name: "a session that has moved is asked for its topics",
    start: "a whole list after a move",
    order: "at the start",
  },
  {
    name: "a page of a full record that answers another try says nothing of what the reads owe",
    start: "a refused read whose mail has all come",
    order: "an older mail is answered → mail is answered from a full record → all is healed",
  },
  {
    name: "a full record brings an own loss to a later connection, which sends no list",
    start: "a connection after another one",
    order: "a gap is stored → mail is answered from a full record → all is healed",
  },
  {
    name: "a gap that is saved while the repeat for those of a full record waits goes at once",
    start: "a refused read whose mail has all come",
    order:
      "the log and the records are restored → mail is answered from a full record → all is healed",
  },
  {
    name: "the gaps of a full record wait for the first page of another mailbox",
    start: "a read for a gap",
    order:
      "mail is answered from a full record → the log are restored → heartbeat is answered by another copy of the service → all is healed",
  },
  {
    name: "a project that a list lacks is saved, and its return is told",
    start: "a list that lacks a project beside new rights",
    order: "at the start",
  },
];

for (const { name, start: from, order } of orders)
  test(name, () => {
    expect(faultsOfOrder(from, order)).toEqual([]);
  });

test("judge: a receipt that names a gap before the save of the list that brought it is a fault", () => {
  const b = new Bench();
  b.signed();
  if (start.verb !== "list" || "end" in start.request) throw Error("wrong fixture");
  const gap = {
    gap_id: hexId("gap", 1),
    kind: "lost",
    session: SESSION,
    mailbox_id: b.store,
    since: b.now,
  };
  const request = { ...start.request, base: list, start: false };
  const newer = { ...list, list_seq: 2n, write: hexId("write", 2) };
  b.answer(b.send({ verb: "list", request }), {
    status: "changed",
    context_id: "context-1",
    list: newer,
    gap,
  });
  b.send({
    verb: "receipt",
    request: {
      mailbox_id: b.store,
      log_id: "log-1",
      places: new Map(),
      handled: null,
      gaps: [gapIdOf(gap)],
      given_again: [],
    },
  });
  expect(b.judge.faults).toContain(
    "receipts: a receipt names a gap before the list that brought it is saved"
  );
});
