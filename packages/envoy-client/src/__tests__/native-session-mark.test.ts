import { expect, test } from "bun:test";
import type {
  SessionCallRefusal,
  SessionMailPage,
  SessionMailPageGap,
} from "@legion/contracts/envoy-native";
import {
  ack,
  copy,
  gap,
  known,
  list,
  messages,
  page,
  type Rig,
  reconnect,
  STORED,
  session,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import { heartbeatFence } from "../native/session";

const T = { id: "t", topic: "T", kind: "follow" } as const;
const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
const stored = (list_seq: bigint, log_id = "l1") => ({
  ...STORED,
  list: { ...list, log_id, list_seq, topics: ["T"] },
});
const inherited: SessionMailPageGap = { ...gap(), session: "older", mailbox_id: "m0" };

function recovered(hasList = true): { readonly host: SessionRecord; readonly rig: Rig } {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    ...(hasList ? { savedList } : {}),
  });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  if (!hasList) host.whole(rig, [T]);
  rig.answer("list", stored(11n));
  host.saveAll(rig);
  return { host, rig };
}

const beat = (rig: Rig, word: Partial<ReturnType<typeof known>>) =>
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state, rig.now),
      mail: { ...known(1n), ...word },
    })
    .run();
const slept = (rig: Rig) =>
  rig.given().flatMap(({ item }) => (item.kind === "gap" ? [item.followsSlept === true] : []));
const failSave = (rig: Rig) =>
  rig.event({ kind: "save-failed", id: rig.state.saving?.id ?? 0 }).run();
const ends = (host: SessionRecord) =>
  host.saved.filter(({ listAskIsOver }) => listAskIsOver).length;
const marks = (host: SessionRecord) => host.saved.filter(({ listWasAsked }) => listWasAsked).length;

for (const hasList of [true, false]) {
  const what = hasList ? "a remembered list" : "the question to the host";

  test(`FO5: ${what} waits until the mark is saved, and the host's answer writes none`, () => {
    const host = new SessionRecord({
      changes: [],
      isNew: false,
      ...(hasList ? { savedList } : {}),
    });
    let rig = host.start().answer("list", { status: "no_list", last_write: null });
    failSave(rig);
    rig.advance(rig.now + 4_999);
    expect(rig.acts.some(({ kind }) => kind === "whole")).toBe(false);
    expect(rig.calls("list")).toHaveLength(1);
    rig.advance(rig.now + 1);
    host.saveAll(rig);
    expect(host.saved).toMatchObject([{ listWasAsked: true }]);
    if (!hasList) {
      expect(rig.calls("list")).toHaveLength(1);
      rig = host.start().answer("list", { status: "no_list", last_write: null });
      expect(rig.state.saving).toBeUndefined();
      host.whole(rig, [T]);
    }
    expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T"] } });
    expect(marks(host)).toBe(1);
  });

  test(`FO5: each own gap names the recovery, also after a crash, until the word that ends it is saved: ${what}`, () => {
    let { host, rig } = recovered(hasList);
    rig.answer("mail", page([], 0n, { gaps: [gap(1), gap(2)] }));
    host.saveGap(rig);
    expect(rig.state.saving).toBeUndefined();
    rig = host.start().answer("list", stored(12n));
    host.saveAll(rig);
    rig.answer("mail", page([], 0n, { gaps: [gap(2)] }));
    expect(slept(rig)).toEqual([true]);
    host.saveGap(rig);
    failSave(rig);
    expect(host.options.listWasAsked).toBe(true);
    rig = host.start().answer("list", stored(13n));
    host.saveAll(rig);
    rig.answer("mail", page([copy(1)]));
    expect(host.save(rig).listAskIsOver).toBe(true);
    expect(host.options.listWasAsked).toBe(false);
    reconnect(rig);
    rig.answer("list", stored(14n));
    rig.answer("mail", page([], 1n, { gaps: [gap(3)] }));
    expect(slept(rig).at(-1)).toBe(false);
    expect(ends(host)).toBe(1);
  });
}

test("a new session's first no_list writes no mark", () => {
  const host = new SessionRecord({ changes: [], isNew: true });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.whole(rig, [T]);
  expect(marks(host)).toBe(0);
  rig.answer("list", stored(11n)).answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(slept(rig)).toEqual([false]);
});

const cutPage: Partial<SessionMailPage> = { retry_after_ms: 1_000 };
for (const { what, given, isEnd } of [
  { what: "an own copy", given: page([copy(1)], 1n, cutPage), isEnd: true },
  { what: "no more and no wait", given: page([], 0n), isEnd: true },
  {
    what: "only inherited mail and more",
    given: page([], 0n, { ...cutPage, gaps: [inherited] }),
    isEnd: false,
  },
  { what: "own gaps and a wait", given: page([], 0n, { ...cutPage, gaps: [gap()] }), isEnd: false },
]) {
  test(`FO5: a page with ${what} ${isEnd ? "has passed" : "has not passed"} the gaps of the session's own record`, () => {
    const { host, rig } = recovered();
    rig.answer("mail", given);
    for (const { item } of rig.given()) if (item.kind === "gap") host.saveGap(rig);
    expect(slept(rig)).toEqual(given.gaps.map(({ session: whose }) => whose === session));
    host.saveAll(rig);
    expect(ends(host)).toBe(isEnd ? 1 : 0);
    expect(host.options.listWasAsked).toBe(!isEnd);
    if (isEnd) return;
    rig.advance(rig.now + 1_000);
    rig.answer("mail", page([], 1n, cutPage));
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(false);
  });
}

for (const [what, happens] of [
  ["heartbeats", (rig: Rig) => beat(beat(rig, { list_seq: 13n }), { list_seq: null })],
  ["a new connection", reconnect],
  ["new rights", (rig: Rig) => rig.event({ kind: "rights" }).event({ kind: "up" }).run()],
  ["replaces_wanted", (rig: Rig) => beat(rig, { list_seq: 12n, replaces_wanted: true })],
] as const)
  test(`FO5: a marked start without a saved list asks the host once, and over ${what} no list goes before its answer and the save of its topics`, () => {
    const marked = { ...T, wasFollowed: true } as const;
    const host = new SessionRecord({ changes: [marked], isNew: false, listWasAsked: true });
    const rig = host.start();
    expect(rig.last("list").request).toMatchObject({ request: { start: true, base: null } });
    const standing = { ...list, list_seq: 12n, topics: ["U"] };
    rig.answer("list", { status: "changed", context_id: "c", list: standing });
    happens(rig);
    expect(rig.calls("list")).toHaveLength(1);
    host.whole(rig, [marked]);
    happens(rig);
    expect(rig.calls("list")).toHaveLength(1);
    host.saveAll(rig);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
    expect(rig.last("list").request).toMatchObject({
      request: { start: true, whole: false, base: { list_seq: 12n }, add: [] },
    });
    rig.answer("list", { ...STORED, list: { ...standing, list_seq: 13n } });
    expect(rig.last("list").request).toMatchObject({ request: { start: false, add: ["T"] } });
    rig.answer("list", { ...STORED, list: { ...standing, list_seq: 14n, topics: ["U", "T"] } });
    host.saveAll(rig);
    expect(host.options.changes).toEqual([]);
    expect(host.told()).toEqual({ on: ["T"], off: [] });
    expect(rig.acts.filter(({ kind }) => kind === "whole")).toHaveLength(1);
  });

test("SU38: pages of a replaced session's mail alone do not pass the gaps of the own record, which come later", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  rig.answer("list", { ...stored(11n), replaced: new Map([["older", { status: "taken" }]]) });
  host.saveAll(rig);
  const at = (seq: bigint) => ({ seq, log_seq: seq * 10n, log_id: "l1" });
  const ofOlder = copy(1, { session: "older", message_id: "theirs" });
  rig.answer(
    "mail",
    page([ofOlder], 0n, {
      through: new Map([["older", at(1n)]]),
      gaps: [inherited],
      more: true,
    })
  );
  host.saveGap(rig);
  rig.word("theirs", "handled");
  host.saveAll(rig);
  expect(host.options.listWasAsked).toBe(true);
  const through = new Map([
    ["older", at(1n)],
    [session, at(1n)],
  ]);
  rig.answer("mail", page([copy(1)], 1n, { through, gaps: [gap(2)] }));
  expect(slept(rig)).toEqual([false, true]);
  host.saveGap(rig);
  host.saveAll(rig);
  expect(host.options.listWasAsked).toBe(false);
  expect(ends(host)).toBe(1);
});

test("FO5: a gap that names a move carries no topics of the recovery", () => {
  const { rig } = recovered();
  rig.answer("mail", page([], 0n, { gaps: [{ ...gap(), kind: "went_to", to: "q" }] }));
  expect(slept(rig)).toEqual([false]);
});

for (const hasBase of [true, false])
  for (const at of ["its gap is open", "unsent", "failed", "out", "out, and then fails"] as const) {
    test(`FO5: a newer no_list overtakes the end of the older recovery${hasBase ? "" : ", also without a base"}: ${at}`, () => {
      const { host, rig } = recovered();
      const log = hasBase ? "l1" : "l2";
      if (at === "unsent") beat(rig, { list_seq: 11n, taken_off: new Map([["closed", ["X"]]]) });
      rig.answer("mail", page([copy(1)], 1n, at === "its gap is open" ? { gaps: [gap()] } : {}));
      if (at === "failed") failSave(rig);
      if (hasBase) host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
      else beat(rig, { log_id: log, list_seq: null });
      expect(rig.last("list").request).toMatchObject({ request: { whole: false } });
      rig.answer("list", { status: "no_list", last_write: null });
      if (at.startsWith("out")) {
        expect(rig.acts.some(({ kind }) => kind === "whole")).toBe(false);
        expect(rig.last("list").request).toMatchObject({ request: { whole: false } });
      }
      if (at === "its gap is open") host.saveGap(rig);
      if (at === "out, and then fails") failSave(rig);
      if (!hasBase) host.whole(rig, [T]);
      host.saveAll(rig);
      expect(ends(host)).toBe(at === "out" ? 1 : 0);
      expect(marks(host)).toBe(at === "out" ? 2 : 1);
      expect(host.options.listWasAsked).toBe(true);
      expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T"] } });
      rig.answer("list", stored(12n, log));
      host.saveAll(rig);
      expect(host.options.listWasAsked).toBe(true);
      if (at === "its gap is open") ack(rig);
      beat(rig, { log_id: log, list_seq: 12n, gaps: true });
      rig.answer("mail", page([], 1n, { log_id: log, gaps: [gap(5)] }));
      expect(slept(rig).at(-1)).toBe(true);
      host.saveGap(rig);
      host.saveAll(rig);
      expect(host.options.listWasAsked).toBe(false);
      expect(messages(rig)).toEqual(["m1"]);
    });
  }

test("FO5: a page of exactly 32 own gaps without more and without a wait has passed them all", () => {
  const { host, rig } = recovered();
  const gaps = Array.from({ length: 32 }, (_, n) => gap(n + 1));
  rig.answer("mail", page([], 0n, { gaps }));
  for (const [n] of gaps.entries()) {
    expect(rig.state.saving).toBeUndefined();
    const { call } = rig.given()[n] ?? {};
    rig.event({ kind: "word", call: call ?? 0, word: "handled" }).run();
  }
  expect(slept(rig)).toEqual(gaps.map(() => true));
  host.saveAll(rig);
  expect(ends(host)).toBe(1);
  expect(host.options.listWasAsked).toBe(false);
});

test("LO11: a lower list in a signed-in program adds the host's topics back without a mark, a sign-in or a wait", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  const rig = host.start().answer("list", stored(10n)).answer("mail", page());
  host.saveAll(rig);
  beat(rig, { list_seq: 9n, newest: new Map() });
  rig.answer("list", { status: "changed", context_id: "c", list: { ...list, list_seq: 9n } });
  host.whole(rig, [T]);
  host.saveAll(rig);
  expect(host.told()).toEqual({ on: ["T"], off: [] });
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, whole: false, base: { list_seq: 9n }, add: ["T"] },
  });
  rig.answer("list", stored(11n));
  host.saveAll(rig);
  expect([marks(host), ends(host), host.options.listWasAsked ?? false]).toEqual([0, 0, false]);
  beat(rig, { list_seq: 11n, newest: new Map(), gaps: true });
  rig.answer("mail", page([], 0n, { gaps: [gap()] }));
  expect(slept(rig)).toEqual([false]);
});

for (const stop of ["before", "after"] as const)
  test(`FO12: a topic that the service took off is not followed again when the program stops ${stop} the save that tells of it`, () => {
    const host = new SessionRecord({
      changes: [{ id: "t", topic: "T", kind: "follow", wasFollowed: true }],
      isNew: false,
      savedList,
    });
    const off = {
      status: "changed",
      context_id: "c",
      list: {
        ...list,
        list_seq: 12n,
        topics: [],
        taken_off: new Map([["private_project", ["T"]]]),
      },
    };
    const first = host.start().answer("list", off);
    if (stop === "after") host.saveAll(first);
    const rig = host.start().answer("list", off);
    host.saveAll(rig);
    rig.answer("list", { ...stored(13n), list: { ...list, list_seq: 13n, topics: [] } });
    host.saveAll(rig);
    for (const { request } of rig.calls("list"))
      expect(request).toMatchObject({ request: { whole: false, add: [] } });
    expect(host.told().on).toEqual([]);
    expect(host.options.changes).toEqual([]);
  });

for (const hasBase of [true, false])
  test(`FO5: a quiet session reads once at once after its recovery, and that page ends the mark: ${hasBase ? "with" : "without"} a remembered list`, () => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host
      .start()
      .answer("list", stored(10n))
      .answer("mail", page([copy(1)]));
    host.saveAll(rig);
    host.handle(rig, "m1");
    ack(rig);
    const log = hasBase ? {} : { log_id: "l2" };
    beat(rig, { list_seq: hasBase ? 9n : 1n, ...log });
    rig.answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    if (rig.state.whole !== undefined) host.whole(rig, [T]);
    const reads = rig.calls("mail").length;
    rig.answer("list", stored(11n, hasBase ? "l1" : "l2"));
    host.saveAll(rig);
    expect(rig.calls("mail")).toHaveLength(reads + 1);
    expect([marks(host), ends(host)]).toEqual([1, 0]);
    for (const [after, count] of [
      [5_000, 2],
      [15_000, 3],
      [35_000, 4],
    ] as const) {
      rig.advance(after - 1);
      expect(rig.calls("mail")).toHaveLength(reads + count - 1);
      rig.advance(after);
      expect(rig.calls("mail")).toHaveLength(reads + count);
    }
    rig.answer("mail", page([], 1n));
    host.saveAll(rig);
    expect([marks(host), ends(host), host.options.listWasAsked]).toEqual([1, 1, false]);
    rig.advance(rig.now + 60_000);
    expect(rig.calls("mail")).toHaveLength(reads + 4);
  });

test.each([
  {
    what: "a read that was refused for want of a list holds it back no longer",
    refusal: { code: "no_list" },
    first: 0,
    pauses: [10_000, 20_000, 30_000],
  },
  {
    what: "it keeps to a wait that the service has named",
    refusal: { code: "unavailable", retry_after_ms: 60_000 },
    first: 60_000,
    pauses: [5_000, 10_000, 20_000],
  },
] as const)(
  "rule 3: once the sign-in of a recovery is stored, one read goes at once: $what",
  ({ refusal, first, pauses }) => {
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host.start().answer("list", stored(10n));
    host.saveAll(rig);
    const refuse = (word: SessionCallRefusal) =>
      rig
        .event({
          kind: "answer",
          call: rig.last("mail").call,
          answer: { request_id: "x", refusal: word },
        })
        .run();
    refuse(refusal);
    if (refusal.code !== "no_list") beat(rig, { list_seq: 9n });
    rig.answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    rig.answer("list", stored(11n));
    host.saveAll(rig);
    if (first > 0) {
      rig.advance(first - 1);
      expect(rig.calls("mail")).toHaveLength(1);
      rig.advance(first);
    }
    expect(rig.calls("mail")).toHaveLength(2);

    for (const [count, wait] of pauses.entries()) {
      refuse({ code: "no_list" });
      rig.answer("list", stored(11n));
      host.saveAll(rig);
      const at = rig.now + wait;
      rig.advance(at - 1);
      expect(rig.calls("mail")).toHaveLength(2 + count);
      rig.advance(at);
      expect(rig.calls("mail")).toHaveLength(3 + count);
    }
  }
);

test("FO4: a program that stops once the host has saved that its follows are gone follows none of them after the start", () => {
  const host = new SessionRecord({ changes: [], isNew: false, savedList });
  const first = host.start().answer("list", stored(10n)).answer("mail", page());
  host.saveAll(first);
  beat(first, { log_id: "l2" });
  first.answer("list", { status: "no_list", last_write: null });
  host.saveAll(first);
  first.event({ kind: "whole", words: "not-known" }).run();
  expect(host.save(first).followsGone).toBe(true);
  const rig = host.start().answer("list", { status: "no_list", last_write: null });
  host.saveAll(rig);
  expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: [] } });
});
