import { expect, test } from "bun:test";
import {
  copy,
  idle,
  known,
  list,
  messages,
  page,
  type Rig,
  STORED,
  saveAll,
  under,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { other, signedIn, signIns } from "../../test/native/session-rights-bench";
import { heartbeatFence } from "../native/session";
import type { SessionEvent } from "../native/session-state";

const marked = { id: "t", topic: "T", kind: "follow", wasFollowed: true } as const;
const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
const beat = (rig: Rig, word: Partial<ReturnType<typeof known>>): SessionEvent => ({
  kind: "heartbeat",
  fence: heartbeatFence(rig.state, rig.now),
  mail: { ...known(), ...word },
});

for (const [request, kind, context_id, tokens] of [
  ["wish", "wish", under.context_id, 0],
  ["query", "query", under.context_id, 0],
  ["wish under other rights", "wish", other, 1],
  ["query under other rights", "query", other, 1],
] as const) {
  test(`a ${request} learning another log signs in before its wish and accepts clean live mail`, () => {
    const rig = idle();
    saveAll(rig);
    if (kind === "wish")
      rig.event({ kind: "changes", changes: [{ id: "end-t", topic: "T", kind: "unfollow" }] });
    else
      rig.event({
        kind: "heartbeat",
        fence: heartbeatFence(rig.state, rig.now),
        mail: { ...known(), list_seq: 2n },
      });
    rig.run().answer("list", {
      status: "changed",
      context_id,
      list: { ...list, log_id: "l2", list_seq: 8n, topics: ["T"] },
    });
    expect(signIns(rig)).toBe(tokens);
    if (tokens > 0) signedIn(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, base: { log_id: "l2", list_seq: 8n }, add: [], remove: [] },
    });
    expect(rig.state.follows.firstList).toEqual({ log_id: "l1", list_seq: 1n, write: list.write });
    rig.answer("list", {
      ...STORED,
      list: { ...list, log_id: "l2", list_seq: 9n, topics: ["T"] },
    });
    expect(rig.state.follows.firstList).toEqual({ log_id: "l2", list_seq: 9n, write: list.write });
    if (kind === "wish")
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
    expect(signIns(rig)).toBe(tokens);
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
      fence: heartbeatFence(rig.state, rig.now),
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
    const rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.whole(rig, [marked]);
    const taken_off = new Map([["private_project", ["T"]]]);
    if (isHeard) {
      rig
        .event({
          kind: "heartbeat",
          fence: heartbeatFence(rig.state, rig.now),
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
      fence: heartbeatFence(rig.state, rig.now),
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
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, rig.now), mail }).run();
  const other = { ...list, log_id: "l2", list_seq: 8n };
  rig.answer("list", { status: "changed", context_id: "c", list: other });
  saveAll(rig);
  const first = copy(1, { log_id: "l2", list_seq: 8n });
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: first } }).run();
  expect(messages(rig)).toEqual([]);
  rig.answer("list", { ...STORED, list: { ...other, list_seq: 9n } }).answer("mail", page([first]));
  expect(messages(rig)).toEqual(["m1"]);
});

test.each([
  ["signed in", (rig: Rig) => rig.answer("list", STORED), 1, null],
  ["before the first answer", (rig: Rig) => rig, 0, { log_id: "l1", list_seq: 10n }],
])(
  "rule 13: live copies of another log begin one sign-in and no more until it is stored, %s",
  (_when, first, more, base) => {
    const rig = first(new SessionRecord({ changes: [], isNew: false, savedList }).start());
    saveAll(rig);
    const lists = rig.calls("list").length;
    const live = (seq: number) =>
      rig
        .event({
          kind: "live",
          own: true,
          live: { mailbox_id: "m1", copy: copy(seq, { log_id: "l2", list_seq: 3n }) },
        })
        .run();
    live(1);
    live(2);
    expect(rig.calls("list")).toHaveLength(lists + more);
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base } });
    const refusal = { code: "unavailable", retry_after_ms: 30_000 } as const;
    const { call } = rig.last("list");
    rig.event({ kind: "answer", call, answer: { request_id: `${call}`, refusal } }).run();
    live(3);
    expect(rig.calls("list")).toHaveLength(lists + more);
    rig.advance(30_000);
    live(4);
    expect(rig.calls("list")).toHaveLength(lists + more + 1);
    rig.answer("list", { ...STORED, list: { ...list, log_id: "l2", list_seq: 4n } });
    live(5);
    expect(rig.calls("list")).toHaveLength(lists + more + 1);
    expect(rig.state.follows.base).toMatchObject({ log_id: "l2", list_seq: 4n });
  }
);

test.each<[string, (rig: Rig) => SessionEvent]>([
  ["a heartbeat with another log", (rig) => beat(rig, { log_id: "l2", list_seq: 9n })],
  ["a heartbeat with another number", (rig) => beat(rig, { list_seq: 9n })],
  ["a heartbeat without a list", (rig) => beat(rig, { list_seq: null })],
  ["a heartbeat with replaces_wanted", (rig) => beat(rig, { replaces_wanted: true })],
  [
    "a live copy of another log",
    () => ({
      kind: "live",
      own: true,
      live: { mailbox_id: "m1", copy: copy(1, { log_id: "l2", list_seq: 3n }) },
    }),
  ],
])(
  "LO16: %s starts nothing while the host is asked after no_list, and a later heartbeat settles what is left",
  (_word, event) => {
    const host = new SessionRecord({ changes: [], isNew: false });
    const rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.untilAsked(rig);
    rig.event(event(rig)).advance(180_000);
    expect(rig.calls("list")).toHaveLength(1);
    host.whole(rig, [{ id: "t", topic: "T", kind: "follow" }]);
    host.saveAll(rig);
    expect(rig.calls("list")).toHaveLength(2);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, whole: true, base: null, add: ["T"] },
    });
    rig.answer("list", { ...STORED, list: { ...list, list_seq: 4n, topics: ["T"] } });
    host.saveAll(rig);
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
    expect(rig.calls("list")).toHaveLength(2);
    rig.event(beat(rig, { list_seq: 9n })).run();
    expect(rig.calls("list")).toHaveLength(3);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, whole: false, base: { log_id: "l1", list_seq: 4n }, add: [] },
    });
  }
);
