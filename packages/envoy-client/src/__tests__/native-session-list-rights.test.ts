import { expect, test } from "bun:test";
import {
  copy,
  known,
  list,
  messages,
  page,
  Rig,
  STORED,
  saveAll,
  withOptions,
} from "../../test/native/session-bench";
import {
  changed,
  contended,
  hear,
  other,
  own,
  running,
  signedIn,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";

const competing = () => hear(running(), 2n).answer("list", changed(2n));

test("rights R1: every send compares the held list rights, not changed alone", () => {
  const rig = competing();
  expect(signIns(rig)).toBe(1);
  const before = rig.calls("list").length;
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
  rig.answer("list", changed(4n));
  rig.event(wish).run();
  expect(signIns(rig)).toBe(2);
});

test("rights R2: fresh sign-in precedes an empty list and the agent change", () => {
  const rig = running().event(wish).run();
  const before = rig.calls("list").length;
  rig.answer("list", changed(2n));
  expect(rig.calls("list")).toHaveLength(before);
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], remove: [], base: { log_id: "l1", list_seq: 2n } },
  });
  rig.answer("list", stored(3n));
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("rights R3: an unpaid foreign-rights list stops no read receipt or live copy", () => {
  const rig = competing();
  const receipts = rig.calls("receipt").length;
  rig.event({ kind: "live", own: true, live: { mailbox_id: "m1", copy: copy(1) } }).run();
  expect(messages(rig)).toEqual(["m1"]);
  rig.word("m1", "handled");
  expect(rig.calls("receipt")).toHaveLength(receipts + 1);
  const reads = rig.calls("mail").length;
  hear(rig, 2n, { newest: known(2n).newest });
  expect(rig.calls("mail")).toHaveLength(reads + 1);
  rig.advance(700_000);
  expect(signIns(rig)).toBe(1);
  rig.answer("mail", page([copy(2)]));
  expect(messages(rig)).toEqual(["m1", "m2"]);
});

test("rights R4: start survives changed and refresh until its stored", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", changed(2n));
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
  rig.answer("list", stored(3n));
  saveAll(rig);
  rig.event(wish).run();
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
});

test("rights R5: replaces wanted keeps start through a fresh sign-in", () => {
  const rig = running();
  const before = rig.calls("list").length;
  hear(rig, 1n, { replaces_wanted: true });
  expect(rig.calls("list")).toHaveLength(before + 1);
  signedIn(rig.answer("list", changed(2n)));
  expect(rig.calls("list")).toHaveLength(before + 2);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
});

test("rights R6: changed own rights need one list and no second sign-in", () => {
  const rig = running();
  const next = { ...own, context_id: other };
  const before = rig.calls("list").length;
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  expect(signIns(rig)).toBe(0);
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [] } });
});

test("rights R7: a late second answer with the same list asks for no second sign-in", () => {
  const rig = hear(running(), 2n);
  const first = rig.last("list");
  rig.advance(10_000);
  const second = rig.last("list");
  expect(second.call).toBeGreaterThan(first.call);
  const say = ({ call }: typeof first) =>
    rig.event({ kind: "answer", call, answer: { request_id: "late", result: changed(2n) } }).run();
  say(first);
  rig.advance(15_000);
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  const stated = rig.calls("list").length;
  say(second);
  rig.advance(100_000);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list").length).toBeGreaterThan(stated);
});

test("rights R8: a list whose answer is lost goes out again at its own pace, not at the brake's", () => {
  const rig = signedIn(competing());
  const stated = rig.calls("list").length;
  rig.advance(10_000);
  expect(rig.calls("list")).toHaveLength(stated + 1);
});

test("rights R9: a connection that comes back is no sign-in", () => {
  const rig = competing();
  const before = rig.calls("list").length;
  rig.event({ kind: "down" }).event({ kind: "up", under: own }).run();
  expect(rig.calls("list")).toHaveLength(before);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
});

test("rights R10: a sign-in that was asked for before the newest list is not counted for it", () => {
  const rig = signedIn(contended().advance(600_000)).answer("list", changed(5n));
  saveAll(rig);
  rig.advance(rig.now + 5_000);
  const signs = signIns(rig);
  rig.event(wish).advance(rig.now + 5_000);
  expect(signIns(rig)).toBe(signs + 1);
  rig.answer("list", changed(6n));
  const before = rig.calls("list").length;
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before);
  expect(signIns(rig)).toBe(signs + 2);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
});

test("rights R13: new rights alone are no sign-in for a list that came from elsewhere", () => {
  const rig = competing();
  const next = { ...own, context_id: third };
  const before = rig.calls("list").length;
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  expect(rig.calls("list")).toHaveLength(before);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(signIns(rig)).toBe(1);
});

test("rights R11: the list of a recovery is compared before the next list on it", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", stored(9n));
  saveAll(rig);
  hear(rig, 3n).answer("list", changed(3n));
  const before = rig.calls("list").length;
  rig.event({ kind: "whole", words: [] }).run();
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(before);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 3n }, add: [], remove: [] },
  });
});

test("rights R12: mail that waits for the sign-in of an own start is told as standing still", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", changed(2n));
  const silent = () =>
    rig.acts.filter((act) => act.kind === "tell" && act.notice.kind === "mail-silent");
  rig.advance(119_999);
  expect(silent()).toEqual([]);
  rig.advance(120_000);
  expect(silent()).toEqual([{ kind: "tell", notice: { kind: "mail-silent", since: 0 } }]);
});

test("rights R14: a start whose whole list meets a list under other rights signs in first and stays a start", () => {
  const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
  const rig = withOptions({ changes: [], isNew: false, savedList });
  rig
    .event({ kind: "up", under: own })
    .run()
    .answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, whole: true } });
  rig.answer("list", changed(2n));
  saveAll(rig);
  expect(signIns(rig)).toBe(1);
  expect(rig.calls("list")).toHaveLength(2);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { log_id: "l1", list_seq: 2n }, add: [] },
  });
  expect(rig.calls("mail")).toEqual([]);
  rig.answer("list", stored(3n));
  expect(rig.calls("mail")).toHaveLength(1);
});

test("rights R15: a running program whose whole list meets a list under other rights signs in on it with start", () => {
  const rig = hear(running(), 9n).answer("list", { status: "no_list", last_write: null });
  saveAll(rig);
  rig.answer("list", changed(9n));
  saveAll(rig);
  const before = rig.calls("list").length;
  expect(signIns(rig)).toBe(1);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: true, whole: false, base: { list_seq: 9n }, add: [] },
  });
});

test("rights R17: rights that end stop every call, and the ones after them are installed before a change or a read", () => {
  const rig = running();
  const before = rig.calls("list").length;
  const reads = rig.calls("mail").length;
  rig.event({ kind: "rights-ended" }).event(wish).advance(60_000);
  expect(rig.calls("list")).toHaveLength(before);
  rig.event({ kind: "up", under: { ...own, context_id: other } }).run();
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({ request: { start: false, add: [] } });
  expect(rig.calls("mail")).toHaveLength(reads);
  expect(signIns(rig)).toBe(0);
});

test("rights R18: the end of a session names its list at once, although that list stands under other rights", () => {
  const rig = competing();
  expect(signIns(rig)).toBe(1);
  const lists = rig.calls("list").length;
  rig.event({ kind: "end", withinMs: 20_000 }).run();
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(rig.last("list").request).toMatchObject({ request: { end: true, list_id: list.list_id } });
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(1);
});

for (const hasList of [false, true]) {
  test(`rights R19: once the follows are gone, a list under other rights tells each of its topics and is signed in on, with a saved list: ${hasList}`, () => {
    const savedList = { at: { logId: "l1", listSeq: 1n, write: list.write }, topics: ["T"] };
    const rig = withOptions({ changes: [], isNew: false, ...(hasList ? { savedList } : {}) });
    rig.event({ kind: "up", under: own }).run();
    if (hasList) {
      rig.answer("list", { ...STORED, list: { ...list, topics: ["T"] } });
      saveAll(rig);
      hear(rig, null, { log_id: "l2" });
      rig.advance(rig.now + 5_000);
    }
    rig.answer("list", { status: "no_list", last_write: null });
    saveAll(rig);
    rig.event({ kind: "whole", words: "not-known" }).run();
    saveAll(rig);
    expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: [] } });
    const saves = rig.acts.length;
    const theirs = { ...list, log_id: "l2", list_seq: 4n, topics: ["T"] };
    rig.answer("list", { ...changed(4n), list: theirs });
    saveAll(rig);
    const told = rig.acts.slice(saves).flatMap((act) => (act.kind === "save" ? [act.news] : []));
    expect(told.flatMap(({ takenOn }) => takenOn)).toEqual([
      { topic: "T", reason: "changed_elsewhere" },
    ]);
    expect(signIns(rig)).toBe(1);
    signedIn(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, whole: false, base: { log_id: "l2", list_seq: 4n }, add: [] },
    });
  });
}

test.each([
  ["a new follow", (rig: Rig) => rig.event(wish).run()],
  ["a heartbeat's number", (rig: Rig) => hear(rig, 5n)],
])(
  "rights R19: a token counts no more once the answered rights were ours in between, as %s finds",
  (_, finds) => {
    const rig = signedIn(competing()).answer("list", changed(3n));
    rig.advance(5_000).answer("list", changed(4n, own.context_id));
    saveAll(rig);
    const before = rig.calls("list").length;
    finds(rig.advance(3_600_000)).answer("list", changed(5n));
    saveAll(rig);
    expect(signIns(rig)).toBe(2);
    expect(rig.calls("list")).toHaveLength(before + 1);
    signedIn(rig);
    expect(rig.last("list").request).toMatchObject({
      request: { base: { list_seq: 5n }, add: [], remove: [] },
    });
  }
);

test("rights R20: a list of ours that hears of lower ones under other rights goes after 5, 10 and 20 seconds", () => {
  const rig = new Rig().event({ kind: "up", under: own }).run().answer("list", stored(9n));
  saveAll(rig);
  signedIn(hear(rig, 10n).answer("list", changed(10n)));
  for (const [list_seq, pause] of [
    [8n, 5_000],
    [7n, 10_000],
    [6n, 20_000],
  ] as const) {
    const { now } = rig;
    saveAll(rig.answer("list", changed(list_seq)));
    saveAll(rig.event({ kind: "whole", words: [] }).run());
    const before = rig.calls("list").length;
    rig.advance(now + pause - 1);
    expect(rig.calls("list")).toHaveLength(before);
    rig.advance(now + pause);
    expect(rig.calls("list")).toHaveLength(before + 1);
    expect(rig.last("list").request).toMatchObject({ request: { base: { list_seq }, add: [] } });
  }
  expect(signIns(rig)).toBe(1);
});
