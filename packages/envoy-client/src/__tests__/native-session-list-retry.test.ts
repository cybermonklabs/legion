import { expect, test } from "bun:test";
import { type Rig, saveAll } from "../../test/native/session-bench";
import {
  changed,
  contended,
  hear,
  own,
  signedIn,
  signIns,
  stored,
  third,
  wish,
} from "../../test/native/session-rights-bench";

const MINUTE = 60_000;

const due = (): Rig => signedIn(contended().advance(10 * MINUTE));

test("brake B8: a due list that hears changed goes again after 5, 10, 20 and 30 seconds with its one token", () => {
  const rig = due();
  const signs = signIns(rig);
  let lists = rig.calls("list").length;
  let seq = 5n;
  for (const pause of [5_000, 10_000, 20_000, 30_000, 30_000]) {
    rig.answer("list", changed(seq));
    saveAll(rig);
    const at = rig.now + pause;
    rig.advance(at - 1);
    expect(rig.calls("list")).toHaveLength(lists);
    rig.advance(at);
    lists += 1;
    expect(rig.calls("list")).toHaveLength(lists);
    expect(rig.last("list").request).toMatchObject({
      request: { start: false, base: { list_seq: seq }, add: [], remove: [] },
    });
    seq += 1n;
  }
  expect(signIns(rig)).toBe(signs);
});

test("brake B9: only a stored list begins the next ten minutes, and the pauses begin anew after it", () => {
  const rig = due().answer("list", changed(5n));
  rig.advance(rig.now + 5_000).answer("list", stored(6n));
  saveAll(rig);
  const at = rig.now;
  hear(rig.advance(at + MINUTE), 7n).answer("list", changed(7n));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(at + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(at + 10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
  signedIn(rig).answer("list", changed(8n));
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 5_000);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test("brake B10: a due list that hears of other rights keeps its pause and asks for a new token", () => {
  const rig = due().answer("list", changed(5n, third));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  rig.advance(rig.now + 4_999);
  expect(signIns(rig)).toBe(signs);
  rig.advance(rig.now + 1);
  expect(signIns(rig)).toBe(signs + 1);
  expect(rig.calls("list")).toHaveLength(lists);
  signedIn(rig).answer("list", changed(6n, third));
  rig.advance(rig.now + 10_000);
  expect(signIns(rig)).toBe(signs + 1);
  expect(rig.calls("list")).toHaveLength(lists + 2);
});

test("brake B11: other rights whose own ten minutes still run keep them", () => {
  const rig = signedIn(contended(third))
    .advance(5 * MINUTE)
    .answer("list", stored(5n));
  saveAll(rig);
  hear(rig, 6n).answer("list", changed(6n));
  saveAll(rig);
  signedIn(rig.advance(10 * MINUTE)).answer("list", changed(7n, third));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(15 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(15 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("brake B12: a change of the agent goes at once during a retry pause, with its own sign-in", () => {
  const rig = due().answer("list", changed(5n));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  rig.event(wish).run();
  expect(signIns(rig)).toBe(signs + 1);
  signedIn(rig);
  expect(rig.calls("list")).toHaveLength(lists + 1);
});

test.each([
  ["a saved word", { taken_off: new Map([["no_right", ["T"]]]) }, { saved: ["T"] }],
  ["replaces_wanted", { replaces_wanted: true }, { start: true }],
])("brake B13: %s goes at once during a retry pause, with its own sign-in", (_what, word, sent) => {
  const rig = due().answer("list", changed(5n));
  saveAll(rig);
  const signs = signIns(rig);
  hear(rig, 5n, word);
  saveAll(rig);
  expect(signIns(rig)).toBe(signs + 1);
  signedIn(rig);
  expect(rig.last("list").request).toMatchObject({ request: sent });
});

test("brake B14: a connection that comes back neither shortens a retry pause nor costs a token", () => {
  const rig = due().answer("list", changed(5n));
  saveAll(rig);
  const signs = signIns(rig);
  const lists = rig.calls("list").length;
  const at = rig.now + 5_000;
  rig
    .advance(at - 1)
    .event({ kind: "down" })
    .event({ kind: "up", under: own })
    .run();
  expect(rig.calls("list")).toHaveLength(lists);
  rig.advance(at);
  expect(rig.calls("list")).toHaveLength(lists + 1);
  expect(signIns(rig)).toBe(signs);
});

test("brake B15: the ten minutes count from when the stored list went out, however late its answer", () => {
  const rig = due();
  const sentAt = rig.now;
  rig.advance(sentAt + 4_000).answer("list", stored(5n));
  saveAll(rig);
  hear(rig, 6n).answer("list", changed(6n));
  saveAll(rig);
  const signs = signIns(rig);
  rig.advance(sentAt + 10 * MINUTE - 1);
  expect(signIns(rig)).toBe(signs);
  rig.advance(sentAt + 10 * MINUTE);
  expect(signIns(rig)).toBe(signs + 1);
});

test("brake B20: a due list that hears of the very list it went out over goes again with growing pauses too", () => {
  const rig = due();
  let lists = rig.calls("list").length;
  for (const pause of [5_000, 10_000, 20_000]) {
    rig.answer("list", changed(4n));
    const at = rig.now + pause;
    rig.advance(at - 1);
    expect(rig.calls("list")).toHaveLength(lists);
    rig.advance(at);
    lists += 1;
    expect(rig.calls("list")).toHaveLength(lists);
  }
});
