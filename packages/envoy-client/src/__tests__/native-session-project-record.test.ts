import { expect, test } from "bun:test";
import { rightsTo } from "../../test/native/hub-bench";
import {
  known,
  list,
  page,
  type Rig,
  STORED,
  saveAll,
  saves,
  under,
  withOptions,
} from "../../test/native/session-bench";
import { decodeProjectRecord } from "../native/project-record";
import { heartbeatFence, status } from "../native/session";

const HOUR = 3_600_000;
const other = "b".repeat(64);
const lacks = { projects: ["ACME"], others: true };
const savedList = { at: { logId: "l1", listSeq: 1n }, topics: [] };
const foreign = { status: "changed", context_id: other, list: { ...list, list_seq: 2n }, lacks };
const ours = { ...foreign, context_id: under.context_id };
const stored = (seq: bigint) => ({ ...STORED, list: { ...list, list_seq: seq } });
const options = { changes: [], isNew: false, savedList };
const wish = { kind: "changes", changes: [{ id: "x", topic: "T", kind: "follow" }] } as const;

function news(rig: Rig) {
  return saves(rig).flatMap((act) => (act.kind === "save" ? [act.news] : []));
}

function losses(rig: Rig) {
  const record = decodeProjectRecord(news(rig).at(-1)?.projectRecord ?? "");
  return record === "lost" ? record : record.losses;
}

function up(rig: Rig): Rig {
  return rig.event({ kind: "up" }).run();
}

function running(listConfirmedAt: number): Rig {
  const rig = up(withOptions({ ...options, listConfirmedAt })).answer("list", STORED);
  saveAll(rig);
  return rig;
}

test("S3 projects P1: lacks and its list are durable in one save, then stored ends both losses", () => {
  const rig = withOptions({ ...options, listConfirmedAt: 123, projectRecord: "none" });
  rig.now = 500;
  up(rig).answer("list", foreign);
  expect(news(rig)).toHaveLength(1);
  expect(news(rig)[0]?.list?.at.listSeq).toBe(2n);
  expect(losses(rig)).toEqual([{ project: "ACME", since: 123 }, { since: 123 }]);
  expect(news(rig)[0]?.notices).toBeUndefined();
  saveAll(rig);
  rig.event({ kind: "signed-in-again" }).run();
  rig.now = 700;
  rig.answer("list", stored(3n));
  expect(news(rig)).toHaveLength(2);
  expect(news(rig)[1]?.list?.at.listSeq).toBe(3n);
  expect(news(rig)[1]?.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 123, until: 700 },
    { kind: "mail-may-be-missing", since: 123, until: 700 },
  ]);
  expect(losses(rig)).toEqual([
    { project: "ACME", since: 123, until: 700 },
    { since: 123, until: 700 },
  ]);
});

test("S3 projects P2: same-rights changed ends lacks in its save without another list", () => {
  const rig = running(12);
  rig.now = 90;
  rig.event(wish).run().answer("list", ours);
  expect(rig.state.follows.news.at(-1)?.news).toMatchObject({
    list: { at: { listSeq: 2n } },
    notices: [
      { kind: "project-back", project: "ACME", since: 12, until: 90 },
      { kind: "mail-may-be-missing", since: 12, until: 90 },
    ],
  });
  expect(rig.last("list").request).toMatchObject({ request: { add: ["T"] } });
  rig.answer("list", { ...STORED, list: { ...list, list_seq: 3n, topics: ["T"] } });
  const calls = rig.calls("list").length;
  saveAll(rig);
  rig.advance(HOUR);
  expect(rig.calls("list")).toHaveLength(calls);
});

test("S3 projects P3: no_list carries lacks into the whole list's save", () => {
  const rig = withOptions({ ...options, listConfirmedAt: 5 });
  rig.now = 100;
  up(rig).answer("list", { status: "no_list", lacks });
  expect(news(rig).some((entry) => entry.projectRecord !== undefined)).toBe(false);
  saveAll(rig);
  rig.answer("list", stored(3n));
  expect(news(rig).at(-1)?.list?.at.listSeq).toBe(3n);
  expect(news(rig).at(-1)?.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 5, until: 100 },
    { kind: "mail-may-be-missing", since: 5, until: 100 },
  ]);
});

test("S3 projects P4a: the supplied time counts without a saved list", () => {
  const rig = withOptions({ changes: [], isNew: false, listConfirmedAt: 7 });
  rig.now = 100;
  up(rig).answer("list", ours);
  expect(news(rig).at(-1)?.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 7, until: 100 },
    { kind: "mail-may-be-missing", since: 7, until: 100 },
  ]);
});

test("S3 projects P4b: the supplied time counts where the saved list is of another stay", () => {
  const earlier = { at: { logId: "old-stay", listSeq: 1n }, topics: [] };
  const rig = withOptions({ ...options, savedList: earlier, listConfirmedAt: 7 });
  rig.now = 100;
  up(rig).answer("list", ours);
  expect(news(rig).at(-1)?.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 7, until: 100 },
    { kind: "mail-may-be-missing", since: 7, until: 100 },
  ]);
});

test("S3 projects P5: a project absent from our new rights stays open while others ends", () => {
  const rig = up(withOptions({ ...options, listConfirmedAt: 1 })).answer("list", foreign);
  saveAll(rig);
  const narrower = { context_id: "d".repeat(64), rights: rightsTo("OPS") };
  rig.event({ kind: "rights", under: narrower }).event({ kind: "up", under: narrower }).run();
  rig.event({ kind: "signed-in-again" }).run();
  rig.now = 200;
  rig.answer("list", stored(3n));
  expect(news(rig).at(-1)?.notices).toEqual([
    { kind: "mail-may-be-missing", since: 1, until: 200 },
  ]);
  expect(losses(rig)).toEqual([
    { project: "ACME", since: 1 },
    { since: 1, until: 200 },
  ]);
});

test("S3 projects P6: restart restores an open loss with its start", () => {
  const rig = up(withOptions({ ...options, listConfirmedAt: 1 })).answer("list", foreign);
  const projectRecord = news(rig).at(-1)?.projectRecord;
  if (projectRecord === undefined) throw new Error("no record");
  const at = { logId: "l1", listSeq: 2n };
  const restarted = withOptions({
    ...options,
    savedList: { at, topics: [] },
    listConfirmedAt: 99,
    projectRecord,
  });
  restarted.now = 300;
  up(restarted).answer("list", stored(3n));
  expect(news(restarted).at(-1)?.notices).toEqual([
    { kind: "project-back", project: "ACME", since: 1, until: 300 },
    { kind: "mail-may-be-missing", since: 1, until: 300 },
  ]);
});

test.each([
  ["none", undefined],
  ["lost", [{ kind: "mail-may-be-missing" }]],
  ["{broken", [{ kind: "mail-may-be-missing" }]],
])(
  "S3 projects P7: the record %s is replaced once at the first answered sign-in",
  (projectRecord, notices) => {
    const rig = up(withOptions({ changes: [], isNew: false, projectRecord })).answer(
      "list",
      STORED
    );
    expect(losses(rig)).toEqual([]);
    expect<unknown>(news(rig)[0]?.notices).toEqual(notices);
    saveAll(rig);
    rig.event(wish).run().answer("list", stored(2n));
    expect(news(rig)).toHaveLength(2);
    expect(news(rig)[1]).not.toHaveProperty("projectRecord");
    expect(news(rig)[1]).not.toHaveProperty("notices");
  }
);

test("S3 projects P8: a second answer with the same list tells of its loss no second time", () => {
  const rig = running(12).answer("mail", page());
  rig.event(wish).run();
  const first = rig.last("list");
  rig.advance(5_000);
  const second = rig.last("list");
  for (const { call } of [first, second])
    rig.event({ kind: "answer", call, answer: { request_id: "late", result: ours } }).run();
  saveAll(rig);
  const told = news(rig).flatMap(({ notices = [] }) => notices);
  expect(told.filter(({ kind }) => kind === "project-back")).toHaveLength(1);
});

test("S3 projects P9: a loss named again keeps its first start, also after a later confirmation", () => {
  const rig = up(withOptions({ ...options, listConfirmedAt: 1 })).answer("list", foreign);
  saveAll(rig);
  const mail = { ...known(), list_seq: 2n };
  rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, 50), mail }).run();
  expect(status(rig.state).listConfirmedAt).toBe(50);
  rig.event({ kind: "signed-in-again" }).run();
  rig.answer("list", { ...foreign, list: { ...list, list_seq: 4n } });
  saveAll(rig);
  expect(rig.state.follows.projects.record.losses).toEqual([
    { project: "ACME", since: 1 },
    { since: 1 },
  ]);
});

test("S3 projects P10: a loss leaves the record 72 hours after its end", () => {
  const record = {
    losses: [
      { project: "OPS", since: 1, until: 10 },
      { project: "ACME", since: 5 },
    ],
  };
  for (const [now, kept] of [
    [72 * HOUR + 9, 2],
    [72 * HOUR + 10, 1],
  ] as const) {
    const rig = withOptions({ ...options, projectRecord: JSON.stringify(record) });
    rig.now = now;
    up(rig).answer("list", stored(3n));
    expect(losses(rig)).toHaveLength(kept);
  }
});

test("S3 projects P11: a lower list keeps what it lacks for the save of the recovered list", () => {
  const at = { logId: "l1", listSeq: 9n };
  const rig = withOptions({ ...options, savedList: { at, topics: [] }, listConfirmedAt: 3 });
  rig.now = 50;
  up(rig).answer("list", ours);
  expect(news(rig)).toEqual([]);
  rig.now = 80;
  rig.event({ kind: "whole", words: [] }).run();
  expect(news(rig)[0]).toMatchObject({
    list: { at: { listSeq: 2n } },
    notices: [
      { kind: "project-back", project: "ACME", since: 3, until: 50 },
      { kind: "mail-may-be-missing", since: 3, until: 50 },
    ],
  });
});
