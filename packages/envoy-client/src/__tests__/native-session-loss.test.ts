import { expect, test } from "bun:test";
import { rightsTo } from "../../test/native/rights";
import { copy, known, list, page, type Rig, under } from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { changed, hear, signedIn, stored } from "../../test/native/session-rights-bench";
import { heartbeatFence, status } from "../native/session";
import type { SessionUnder } from "../native/session-rights";

const at = (hour: number, minute = 0, second = 0) => ((hour * 60 + minute) * 60 + second) * 1_000;
const NAMED = { projects: ["ACME"], others: false };
const foreign = (seq: bigint, lacks = NAMED) => ({ ...changed(seq), lacks });
const ours = (seq: bigint, lacks = NAMED) => ({ ...changed(seq, under.context_id), lacks });
const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: [] };

function confirmedHost(): SessionRecord {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  host.confirmed = at(9);
  return host;
}

function signedInAt10(host: SessionRecord, as?: SessionUnder): Rig {
  const rig = host.start(at(10), as).answer("list", stored(2n));
  host.saveAll(rig);
  return rig;
}

function beat(rig: Rig, sentAt: number, list_seq: bigint): Rig {
  const mail = { ...known(), list_seq };
  return rig.event({ kind: "heartbeat", fence: heartbeatFence(rig.state, sentAt), mail }).run();
}

const times = (rig: Rig) => {
  const { listConfirmedAt, nothingMissingAt } = status(rig.state);
  return [listConfirmedAt, ...nothingMissingAt.values()];
};

test("FO26.1: a project that is back before its loss is heard is told once, and costs no list", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host);
  hear(rig.advance(at(10, 30)), 3n).answer("list", ours(3n));
  const lists = rig.calls("list").length;
  expect(host.save(rig)).toMatchObject({
    list: { at: { listSeq: 3n } },
    notices: [{ kind: "project-back", project: "ACME", since: at(9), until: at(10, 30) }],
  });
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 30)}`]);
  hear(rig.advance(at(11, 30)), 3n);
  host.saveAll(rig);
  expect(host.show()).toEqual([]);
  expect(rig.calls("list")).toHaveLength(lists);
});

test("FO26.2: the loss is told although the program that left the project out has ended", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host);
  hear(rig.advance(at(10, 30)), null).answer("list", {
    status: "no_list",
    last_write: null,
    lacks: NAMED,
  });
  host.saveAll(rig);
  expect(host.show()).toEqual([]);
  expect(host.options.savedList?.at.listSeq).toBe(2n);
  rig.advance(at(10, 31)).answer("list", stored(4n));
  host.saveAll(rig);
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 31)}`]);
});

test("FO26.3: a loss that no_list names stays open until the program's own list is stored", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  host.confirmed = at(9);
  const rig = host
    .start(at(10))
    .answer("list", { status: "no_list", last_write: null, lacks: NAMED });
  host.whole(rig, []);
  rig.answer("list", changed(3n));
  host.saveAll(rig);
  expect(host.options.savedList?.at.listSeq).toBe(3n);
  expect(host.show()).toEqual([]);
  signedIn(rig.advance(at(10, 5))).answer("list", stored(4n));
  host.saveAll(rig);
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 5)}`]);
});

test("FO26.4: what nobody can name is told beside the named project, each once and with the same times", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host);
  hear(rig, 3n).answer("list", ours(3n, { projects: ["ACME"], others: true }));
  host.saveAll(rig);
  expect(host.show()).toEqual([
    `ACME from ${at(9)} to ${at(10)}`,
    `mail from ${at(9)} to ${at(10)}`,
  ]);
  hear(rig, 4n).answer("list", changed(4n, under.context_id));
  host.saveAll(rig);
  expect(host.show()).toEqual([]);
});

test("a loss that a list under our own rights has made good is told, also where our rights have changed before the host gave its topics", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host);
  hear(rig.advance(at(10, 30)), 1n).answer("list", ours(1n));
  expect(rig.acts.some(({ kind }) => kind === "whole")).toBe(true);
  const narrower = { context_id: "d".repeat(64), rights: rightsTo("OPS") };
  rig.event({ kind: "rights", under: narrower }).event({ kind: "up", under: narrower }).run();
  host.whole(rig, []);
  host.saveAll(rig);
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 30)}`]);
});

test("FO26.5: a list that names no loss makes none", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host);
  hear(rig, 3n).answer("list", changed(3n, under.context_id));
  host.saveAll(rig);
  expect(host.options.savedList?.at.listSeq).toBe(3n);
  expect(host.options.projectRecord).toBeUndefined();
  expect(host.show()).toEqual([]);
});

test.each([
  ["FO26.6: a stop before the save", "none", 2n],
  ["FO26.7: a stop between the write and its word to the library", "write", 3n],
  ["FO26.8: a stop after the save and before the notice is shown", "save", 3n],
] as const)(
  "%s leaves the old list or the new one with its notice, which is shown once",
  (_what, done, base) => {
    const host = confirmedHost();
    const stopped = signedInAt10(host);
    hear(stopped, 3n).answer("list", ours(3n));
    if (done !== "none") host[done](stopped);
    expect(host.options.savedList?.at.listSeq).toBe(base);
    expect(host.owed).toHaveLength(done === "none" ? 0 : 1);
    const rig = host.start(at(10, 20));
    expect(rig.last("list").request).toMatchObject({ request: { base: { list_seq: base } } });
    rig.answer("list", done === "none" ? ours(3n) : stored(4n));
    host.saveAll(rig);
    expect(host.show()).toEqual([`ACME from ${at(9)} to ${done === "none" ? at(10, 20) : at(10)}`]);
    host.saveAll(host.start(at(10, 30)).answer("list", stored(5n)));
    expect(host.show()).toEqual([]);
  }
);

test("FO26.9: without a saved list the loss is told and no topic is", () => {
  const host = new SessionRecord({ changes: [], isNew: false });
  host.confirmed = at(9);
  const theirs = ours(3n);
  const rig = host.start(at(10));
  rig.answer("list", { ...theirs, list: { ...list, list_seq: 3n, topics: ["T"] } });
  host.saveAll(rig);
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10)}`]);
  expect(host.told()).toEqual({ on: [], off: [] });
});

test("FO26.13: a confirmation from before a move bounds the loss, although the list from there counts for nothing", () => {
  const earlier = { at: { logId: "before-the-move", listSeq: 90n, write: list.write }, topics: [] };
  const host = new SessionRecord({ changes: [], isNew: false, savedList: earlier });
  host.confirmed = at(9);
  host.saveAll(host.start(at(10)).answer("list", ours(3n)));
  expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10)}`]);
});

test("FO26.15: a confirmation of this run bounds the next loss, and a later one narrows no open loss", () => {
  const host = confirmedHost();
  const rig = signedInAt10(host).answer("mail", page());
  beat(rig.advance(at(10, 6)), at(10, 5), 2n);
  hear(rig, 3n).answer("list", foreign(3n));
  host.saveAll(rig);
  beat(rig.advance(at(10, 16)), at(10, 15), 3n);
  expect(times(rig)[0]).toBe(at(10, 15));
  signedIn(rig.advance(at(10, 20))).answer("list", stored(4n));
  host.saveAll(rig);
  expect(host.show()).toEqual([`ACME from ${at(10, 5)} to ${at(10, 20)}`]);
});

test.each([
  ["FO26.17", "the list that waits for its save", 120n],
  ["FO26.18", "the list that is saved", 100n],
])(
  "%s: while the save of a list and its loss fails, a heartbeat that names %s moves neither time",
  (_run, _what, named) => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host.start(at(9)).answer("list", stored(100n));
    host.saveAll(rig);
    rig.answer("mail", page([copy(1)]));
    host.handle(rig, "m1");
    const mail = { ...known(1n), list_seq: 100n };
    const fence = heartbeatFence(rig.state, at(10));
    rig.advance(at(10)).event({ kind: "heartbeat", fence, mail }).run();
    const live = { mailbox_id: "m1", copy: copy(2, { list_seq: 100n }) };
    rig.event({ kind: "live", own: true, live }).run();
    host.handle(rig, "m2");
    expect([host.confirmed, ...host.nothingMissingAt.values()]).toEqual([at(10), at(10)]);
    hear(rig.advance(at(10, 4)), 120n, { newest: known(2n).newest }).answer("list", foreign(120n));
    const id = rig.state.saving?.id ?? 0;
    rig.event({ kind: "save-failed", id }).run();
    beat(rig.advance(at(10, 5, 1)), at(10, 5), named);
    expect(times(rig)).toEqual([at(10), at(10)]);
    const restarted = host.start(at(10, 6)).answer("list", ours(120n));
    host.saveAll(restarted);
    expect(host.show()).toEqual([`ACME from ${at(10)} to ${at(10, 6)}`]);
    host.saveAll(rig);
    beat(rig.advance(at(10, 9)), at(10, 8), 120n);
    expect(times(rig)).toEqual([at(10, 8), at(10, 8)]);
  }
);

test.each(["person", "public"] as const)(
  "FO26.20: under the rights %s, which name no projects, a loss stays open under a list of other rights and ends with the program's own stored",
  (scope) => {
    const host = confirmedHost();
    const rig = signedInAt10(host, { ...under, rights: { ...rightsTo(), scope } });
    hear(rig.advance(at(10, 30)), 3n).answer("list", foreign(3n));
    host.saveAll(rig);
    expect(host.show()).toEqual([]);
    signedIn(rig.advance(at(10, 31))).answer("list", stored(4n));
    host.saveAll(rig);
    expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 31)}`]);
  }
);

test.each(["person", "public"] as const)(
  "FO26.21: under the rights %s a changed that names a list of the same rights ends the loss that it tells of",
  (scope) => {
    const host = confirmedHost();
    const rig = signedInAt10(host, { ...under, rights: { ...rightsTo(), scope } });
    hear(rig.advance(at(10, 30)), 3n).answer("list", ours(3n));
    host.saveAll(rig);
    expect(host.show()).toEqual([`ACME from ${at(9)} to ${at(10, 30)}`]);
  }
);

test.each([
  ["that name other projects", rightsTo("OPS")],
  ["that hold no project", { ...rightsTo(), scope: "none" }],
] as const)(
  "FO26.22: rights %s leave the loss open after the program's own stored",
  (_what, rights) => {
    const host = confirmedHost();
    const rig = signedInAt10(host, { ...under, rights });
    hear(rig.advance(at(10, 30)), 3n).answer("list", foreign(3n));
    signedIn(rig).answer("list", stored(4n));
    host.saveAll(rig);
    expect(host.options.savedList?.at.listSeq).toBe(4n);
    expect(host.show()).toEqual([]);
  }
);
