import { expect, test } from "bun:test";
import {
  copy,
  idle,
  known,
  list,
  messages,
  page,
  STORED,
  saveAll,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;
const savedList = { at: { logId: "l1", listSeq: 10n }, topics: ["T"] };

for (const request of ["wish", "query"] as const) {
  test(`a ${request} learning another log signs in before its wish and accepts clean live mail`, () => {
    const rig = idle();
    saveAll(rig);
    if (request === "wish")
      rig.event({ kind: "changes", changes: [{ id: "end-t", topic: "T", kind: "unfollow" }] });
    else
      rig.event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state),
        mail: { ...known(), list_seq: 2n },
      });
    rig.run().answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, log_id: "l2", list_seq: 8n, topics: ["T"] },
    });
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, base: { log_id: "l2", list_seq: 8n }, add: [], remove: [] },
    });
    expect(rig.state.follows.firstList).toEqual({ log_id: "l1", list_seq: 1n });
    rig.answer("list", {
      ...STORED,
      list: { ...list, log_id: "l2", list_seq: 9n, topics: ["T"] },
    });
    expect(rig.state.follows.firstList).toEqual({ log_id: "l2", list_seq: 9n });
    if (request === "wish")
      expect(rig.last("list").request).toMatchObject({ request: { start: false, remove: ["T"] } });
    const reads = rig.calls("mail").length;
    rig
      .event({
        kind: "live",
        own: true,
        live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 9n }) },
      })
      .run();
    expect(messages(rig)).toEqual(["m1"]);
    expect(rig.calls("mail")).toHaveLength(reads);
  });
}

test("new rights during the lower-list callback are stored before its pending follow", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  const rig = host
    .start()
    .answer("list", { ...STORED, list: { ...list, list_seq: 10n, topics: ["T"] } })
    .answer("mail", page());
  host.saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), list_seq: 9n },
    })
    .run()
    .answer("list", { status: "changed", context_id: "c", list: { ...list, list_seq: 9n } });
  expect(rig.state.whole).toBeDefined();
  rig.event({ kind: "rights" }).event({ kind: "up" }).run();
  host.whole(rig, [marked]);
  const count = rig.calls("list").length;
  const save = rig.state.saving;
  if (save === undefined) throw new Error("no restored-topic save");
  rig.event({ kind: "save-failed", id: save.id }).run();
  expect(rig.calls("list")).toHaveLength(count);
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, base: { list_seq: 9n }, add: [], remove: [] },
  });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 11n } });
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

for (const isHeard of [false, true]) {
  test(`FO12: the answer to a whole list tells the removal and ends the follow, a heartbeat before it: ${isHeard}`, () => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start().answer("list", { status: "no_list" });
    host.whole(rig, [marked]);
    const taken_off = new Map([["private_project", ["T"]]]);
    if (isHeard) {
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state),
          mail: { ...known(), taken_off },
        })
        .run();
      host.saveAll(rig);
      expect(host.told().off).toEqual([]);
    }
    rig.answer("list", {
      status: "changed",
      context_id: "c",
      list: { ...list, list_seq: 12n, taken_off },
    });
    expect(rig.state.follows.news.flatMap(({ news }) => news.takenOn)).toEqual([]);
    expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
    host.saveAll(rig);
    expect(host.saved.flatMap(({ takenOn }) => takenOn)).toEqual([]);
    expect(host.saved.flatMap(({ takenOff }) => takenOff)).toEqual([
      { topic: "T", reason: "private_project" },
    ]);
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 13n } });
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [] } });
  });
}

test("a same-rights sign-in leaves an otherwise eligible live copy on the live path", () => {
  const rig = idle();
  saveAll(rig);
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
      mail: { ...known(), replaces_wanted: true },
    })
    .run();
  expect(rig.last("list").request).toMatchObject({ request: { start: true } });
  const reads = rig.calls("mail").length;
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  expect(rig.calls("mail")).toHaveLength(reads);
});

test("LO10: a live copy of another log waits for the own stored there, though changed has named that log", () => {
  const rig = idle();
  saveAll(rig);
  const mail = { ...known(), list_seq: 2n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state), mail }).run();
  const other = { ...list, log_id: "l2", list_seq: 8n };
  rig.answer("list", { status: "changed", context_id: "c", list: other });
  saveAll(rig);
  const first = copy(1, { log_id: "l2", list_seq: 8n });
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: first } }).run();
  expect(messages(rig)).toEqual([]);
  rig.answer("list", { ...STORED, list: { ...other, list_seq: 9n } }).answer("mail", page([first]));
  expect(messages(rig)).toEqual(["m1"]);
});
