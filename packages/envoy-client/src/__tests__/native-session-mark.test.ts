import { expect, test } from "bun:test";
import type { SessionMailGap, SessionMailPage } from "@legion/contracts/envoy-native";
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
const savedList = { at: { logId: "l1", listSeq: 10n }, topics: ["T"] };
const stored = (list_seq: bigint) => ({ ...STORED, list: { ...list, list_seq, topics: ["T"] } });
const inherited: SessionMailGap = { ...gap(), session: "older", mailbox_id: "m0" };

function recovered(hasList = true): { readonly host: SessionRecord; readonly rig: Rig } {
  const host = new SessionRecord({
    changes: [],
    isNew: false,
    ...(hasList ? { savedList } : {}),
  });
  const rig = host.start().answer("list", { status: "no_list" });
  host.saveAll(rig);
  if (!hasList) host.whole(rig, [T]);
  rig.answer("list", stored(11n));
  host.saveAll(rig);
  return { host, rig };
}

function lostAgain(host: SessionRecord, rig: Rig): void {
  host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
  rig.answer("list", { status: "no_list" });
}

const beat = (rig: Rig, word: Partial<ReturnType<typeof known>>) =>
  rig
    .event({
      kind: "heartbeat",
      fence: heartbeatFence(rig.state),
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
    let rig = host.start().answer("list", { status: "no_list" });
    failSave(rig);
    rig.advance(rig.now + 4_999);
    expect(rig.acts.some(({ kind }) => kind === "whole")).toBe(false);
    expect(rig.calls("list")).toHaveLength(1);
    rig.advance(rig.now + 1);
    host.saveAll(rig);
    expect(host.saved).toMatchObject([{ listWasAsked: true }]);
    if (!hasList) {
      expect(rig.calls("list")).toHaveLength(1);
      rig = host.start().answer("list", { status: "no_list" });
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
  const rig = host.start().answer("list", { status: "no_list" });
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

test("FO5: a gap that names a move carries no topics of the recovery", () => {
  const { rig } = recovered();
  rig.answer("mail", page([], 0n, { gaps: [{ ...gap(), kind: "went_to", to: "q" }] }));
  expect(slept(rig)).toEqual([false]);
});

for (const at of ["its gap is open", "unsent", "failed", "out", "out, and then fails"] as const) {
  test(`FO5: a newer no_list overtakes the end of the older recovery: ${at}`, () => {
    const { host, rig } = recovered();
    if (at === "unsent") {
      beat(rig, { list_seq: 11n, taken_off: new Map([["closed", ["X"]]]) });
    }
    rig.answer("mail", page([copy(1)], 1n, at === "its gap is open" ? { gaps: [gap()] } : {}));
    if (at === "failed") failSave(rig);
    lostAgain(host, rig);
    if (at === "its gap is open") host.saveGap(rig);
    if (at === "out, and then fails") failSave(rig);
    host.saveAll(rig);
    expect(ends(host)).toBe(at === "out" ? 1 : 0);
    expect(marks(host)).toBe(at === "out" ? 2 : 1);
    expect(host.options.listWasAsked).toBe(true);
    expect(rig.last("list").request).toMatchObject({ request: { whole: true, add: ["T"] } });
    rig.answer("list", stored(12n));
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(true);
    if (at === "its gap is open") ack(rig);
    beat(rig, { list_seq: 12n, gaps: true });
    rig.answer("mail", page([], 1n, { gaps: [gap(5)] }));
    expect(slept(rig).at(-1)).toBe(true);
    host.saveGap(rig);
    host.saveAll(rig);
    expect(host.options.listWasAsked).toBe(false);
    expect(messages(rig)).toEqual(["m1"]);
  });
}
