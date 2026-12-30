import { expect, test } from "bun:test";
import { known, list, page, saveAll, STORED, withOptions } from "../../test/native/session-bench";
import { heartbeatFence } from "../native/session";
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
  {
    name: "a read of a recovery goes as soon as its sign-in is stored",
    start: "a read beside a lost list",
    order: "a new connection takes the place of the old one → mail is answered with more",
  },
  {
    name: "a live copy of another log keeps a put-off copy behind no gap of a new reading",
    start: "a handled copy beside two open ones",
    order: "the log are restored → the host puts off the newest → a copy comes live",
  },
  {
    name: "a short wait that an older try hears does not shorten the pause of the newer one",
    start: "idle",
    order:
      "the host changes a topic → fan-out stops reading → the log are restored → time passes → an older list is answered → time passes",
  },
  {
    name: "a new connection ends no wait that the service has named",
    start: "a marked whole-list retry",
    order:
      "fan-out stops reading → the log and the records are restored → an older list is answered → a new connection takes the place of the old one",
  },
  {
    name: "a removal by the service ends no follow whose mark goes with a save that waits",
    start: "a marked whole-list retry",
    order:
      "an older list is answered → the log and the records are restored → the host cannot save → list is answered late → the service takes a topic off → all is healed",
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

test("a changed whole list waits for the restored-topic notice save before signing in", () => {
  const rig = withOptions({
    changes: [],
    isNew: false,
    savedList: { at: { logId: "l1", listSeq: 10n }, topics: ["T"] },
  })
    .event({ kind: "up" })
    .run()
    .answer("list", { ...STORED, list: { ...list, list_seq: 11n, topics: ["T"] } })
    .answer("mail", page());
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), log_id: "l2", list_seq: null },
    })
    .run()
    .answer("list", { status: "no_list" });
  saveAll(rig);
  rig
    .event({ kind: "whole", words: [{ id: "t", topic: "T", kind: "follow", wasFollowed: true }] })
    .run();
  saveAll(rig);
  const calls = rig.calls("list").length;
  rig.answer("list", {
    status: "changed",
    context_id: "c",
    list: { ...list, log_id: "l2", list_seq: 3n, topics: ["U"] },
  });
  const saved = rig.acts.filter((act) => act.kind === "save").at(-1);
  expect(saved?.news.takenOn).toContainEqual({ topic: "T", reason: "changed_elsewhere" });
  expect(rig.calls("list")).toHaveLength(calls);
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: false } });
});
