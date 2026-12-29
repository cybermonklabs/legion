import { expect, test } from "bun:test";
import { saveAll } from "../../test/native/session-bench";
import {
  changed,
  contended,
  hear,
  other,
  own,
  signedIn,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";

const MINUTE = 60_000;

test("brake B1: an empty list waits ten minutes for the same two rights and is never dropped", () => {
  const rig = contended();
  expect(signIns(rig)).toBe(1);
  const before = rig.calls("list").length;
  rig.advance(10 * MINUTE - 1);
  expect(rig.calls("list")).toHaveLength(before);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(2);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(before + 1);
  expect(rig.last("list").request).toMatchObject({
    request: { start: false, add: [], remove: [] },
  });
});

test("brake B2: an agent change releases the brake but still waits for sign-in", () => {
  const rig = contended();
  const before = rig.calls("list").length;
  rig.event(wish).run();
  expect(signIns(rig)).toBe(2);
  expect(rig.calls("list")).toHaveLength(before);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({ request: { add: [] } });
  rig.answer("list", stored(5n));
  expect(rig.last("list").request).toMatchObject({ request: { add: ["T"] } });
});

test("brake B3: a saved service word releases the brake", () => {
  const rig = hear(contended(), 4n, { taken_off: new Map([["no_right", ["T"]]]) });
  saveAll(rig);
  expect(signIns(rig)).toBe(2);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({ request: { saved: ["T"] } });
});

test("brake B4: a required replacement start releases the brake", () => {
  const rig = hear(contended(), 4n, { replaces_wanted: true });
  expect(signIns(rig)).toBe(2);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({ request: { start: true, add: [] } });
});

test("brake B5: a postponed agent word releases nothing before its own retry time", () => {
  const rig = signedIn(contended().event(wish).run()).answer("list", stored(5n));
  rig.answer("list", { ...stored(6n), later: { topics: ["T"], retry_after_ms: 20_000 } });
  saveAll(rig);
  hear(rig.advance(2_000), 7n);
  const signs = signIns(rig);
  rig.answer("list", changed(7n));
  rig.advance(20_999);
  expect(signIns(rig)).toBe(signs);
  rig.advance(21_000);
  expect(signIns(rig)).toBe(signs + 1);
});

test("brake B6: the same two rights the other way round wait the same ten minutes", () => {
  const rig = contended();
  const next = { ...own, context_id: other };
  rig.event({ kind: "rights", under: next }).event({ kind: "up", under: next }).run();
  rig.answer("list", stored(5n));
  saveAll(rig);
  hear(rig, 6n);
  const signs = signIns(rig);
  rig.answer("list", changed(6n, own.context_id));
  rig.advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("brake B7: another two rights have a pause of their own", () => {
  expect(signIns(contended(third))).toBe(2);
});

test.each([
  ["a start", { replaces_wanted: true }],
  ["a saved word", { taken_off: new Map([["no_right", ["T"]]]) }],
])("brake B16: a stored list that carries %s begins no ten minutes", (_what, word) => {
  const rig = hear(contended().advance(5 * MINUTE), 4n, word);
  saveAll(rig);
  signedIn(rig).answer("list", stored(5n));
  saveAll(rig);
  hear(rig.advance(6 * MINUTE), 6n).answer("list", changed(6n));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});
