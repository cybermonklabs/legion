import { expect, test } from "bun:test";
import type { SessionListResult } from "@legion/contracts/envoy-native";
import {
  ack,
  list,
  page,
  type Rig,
  reconnect,
  STORED,
  serve,
  textOf,
} from "../../test/native/session-bench";
import { SessionRecord } from "../../test/native/session-record";
import type { SessionEvent } from "../native/session";

const holding = (list_seq: bigint, topics: readonly string[]) => ({ ...list, list_seq, topics });
const stored = (seq: bigint, topics: readonly string[]) => ({
  ...STORED,
  status: "stored" as const,
  list: holding(seq, topics),
});
const changed = (seq: bigint, topics: readonly string[]) =>
  ({ status: "changed", context_id: "c", list: holding(seq, topics) }) as const;
const answerTo = (rig: Rig, call: number, result: unknown): Rig =>
  rig
    .event({ kind: "answer", call, answer: { request_id: `${call}`, result } } as SessionEvent)
    .run();
const isOut = (rig: Rig) => rig.state.attempts.some(({ kind }) => kind === "list");

function expectInert(rig: Rig, call: number, result: SessionListResult): void {
  const state = textOf(rig.state);
  const acts = rig.acts.length;
  answerTo(rig, call, result);
  expect(textOf(rig.state)).toBe(state);
  expect(rig.acts).toHaveLength(acts);
}

function settle(host: SessionRecord, rig: Rig, from: ReturnType<typeof holding>) {
  let standing = from;
  host.saveAll(rig);
  for (let n = 0; isOut(rig); n++) {
    if (n > 10) throw new Error("the list goes out without end");
    standing = { ...list, ...serve(rig, standing) };
    host.saveAll(rig);
  }
  return standing.topics;
}

function endBetweenTries() {
  const host = new SessionRecord({ changes: [], isNew: false });
  const rig = host.start().answer("list", STORED).answer("mail", page());
  ack(rig);
  host.saveAll(rig);
  host.change(rig, [{ id: "follow-x", topic: "X", kind: "follow" }]);
  const older = rig.last("list").call;
  rig.advance(1_000);
  host.change(rig, [{ id: "end-x", topic: "X", kind: "unfollow" }]);
  rig.advance(10_000);
  const newer = rig.last("list");
  expect(newer.call).toBeGreaterThan(older);
  expect(newer.request).toMatchObject({ request: { add: [], remove: ["X"] } });
  return { host, rig, older, newer: newer.call };
}

function expectEnded(
  host: SessionRecord,
  rig: Rig,
  from: ReturnType<typeof holding>,
  before: number
): void {
  const { call, request } = rig.last("list");
  expect(request).toMatchObject({
    request: { start: false, base: { list_seq: from.list_seq }, add: [], remove: ["X"] },
  });
  expect(call).toBeGreaterThan(before);
  expect(settle(host, rig, from)).toEqual([]);
  expect(host.options).toMatchObject({ changes: [], savedList: { topics: [] } });
  expect(host.saved.flatMap(({ answered }) => answered)).toEqual(["follow-x", "end-x"]);
}

test("FO14: an end between two tries of the follow goes out after the older try's answer, and the newer try's answer changes nothing", () => {
  const { host, rig, older, newer } = endBetweenTries();
  answerTo(rig, older, stored(2n, ["X"]));
  host.saveAll(rig);
  expectInert(rig, newer, changed(2n, ["X"]));
  expectEnded(host, rig, holding(2n, ["X"]), newer);
});

test("FO14: the newer try's answer settles the follow and the end between the tries, and the older try's answer changes nothing", () => {
  const { host, rig, older, newer } = endBetweenTries();
  answerTo(rig, newer, stored(2n, []));
  host.saveAll(rig);
  expect(host.options).toMatchObject({ changes: [], savedList: { topics: [] } });
  expectInert(rig, older, changed(2n, []));
  rig.advance(rig.now + 120_000);
  expect(rig.last("list").call).toBe(newer);
});

test("FO14: a try that hears unavailable leaves the other one eligible, and the end between them waits for the named time", () => {
  const { host, rig, older, newer } = endBetweenTries();
  const refusal = { code: "unavailable", retry_after_ms: 30_000 } as const;
  rig.event({ kind: "answer", call: newer, answer: { request_id: "x", refusal } }).run();
  answerTo(rig, older, stored(2n, ["X"]));
  host.saveAll(rig);
  expect(host.options.savedList?.topics).toEqual(["X"]);
  rig.advance(39_999);
  expect(isOut(rig)).toBe(false);
  rig.advance(40_000);
  expectEnded(host, rig, holding(2n, ["X"]), newer);
});

for (const change of ["a new connection", "new rights"] as const)
  test(`FO14: after ${change} no answer to a try from before it counts, and the end between the tries goes out`, () => {
    const { host, rig, older, newer } = endBetweenTries();
    if (change === "a new connection") reconnect(rig);
    else rig.event({ kind: "rights" }).event({ kind: "up" }).run();
    expectInert(rig, older, stored(2n, ["X"]));
    expectInert(rig, newer, stored(3n, []));
    if (change === "new rights") {
      expect(rig.last("list").request).toMatchObject({ request: { add: [], remove: [] } });
      rig.answer("list", stored(2n, ["X"]));
      host.saveAll(rig);
    }
    expectEnded(host, rig, change === "new rights" ? holding(2n, ["X"]) : list, newer);
  });

for (const first of ["older", "newer"] as const)
  test(`FO16: of two tries of a whole list that hear different lists the ${first} one's answer counts when it is the first, and a change of the host goes out after it`, () => {
    const savedList = { at: { logId: "l1", listSeq: 10n, write: list.write }, topics: ["T"] };
    const host = new SessionRecord({ changes: [], isNew: false, savedList });
    const rig = host.start().answer("list", { status: "no_list", last_write: null });
    host.saveAll(rig);
    const whole = rig.last("list");
    host.change(rig, [{ id: "v", topic: "V", kind: "follow" }]);
    rig.advance(10_000);
    const again = rig.last("list");
    expect(again.call).toBeGreaterThan(whole.call);
    expect(again.request).toEqual(whole.request);
    const answers = [
      [whole.call, stored(11n, ["T"])],
      [again.call, changed(12n, ["T", "U"])],
    ] as const;
    const [[call, result], [late, other]] =
      first === "older" ? answers : ([answers[1], answers[0]] as const);
    answerTo(rig, call, result);
    host.saveAll(rig);
    expect(host.options.savedList?.at.listSeq).toBe(result.list.list_seq);
    expectInert(rig, late, other);
    expect(settle(host, rig, holding(12n, ["T", "U"]))).toEqual(["T", "U", "V"]);
    expect(host.options).toMatchObject({ changes: [], savedList: { topics: ["T", "U", "V"] } });
    expect(host.told()).toEqual({ on: ["U"], off: [] });
  });
