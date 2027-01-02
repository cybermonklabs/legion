import { expect, test } from "bun:test";
import type { HostWord } from "../native/host";
import {
  EMPTY_ROW,
  forget,
  forgetFrom,
  giveNext,
  hostSince,
  leaveOut,
  put,
  putBefore,
  putNext,
  type Row,
  readAgain,
  refusedSince,
  takeWord,
} from "../native/row";

const before = (left: string, right: string): boolean => left < right;

test("a row orders plain values by its caller and keeps a returned value's place", () => {
  let row: Row<string> = put(
    EMPTY_ROW,
    [
      { key: "b", item: "bee" },
      { key: "a", item: "ant" },
    ],
    before
  );
  row = put(row, [{ key: "word", item: "word" }], (one) => one === "word");
  const first = giveNext(row, 0);
  expect(first.give?.item).toBe("word");
  row = takeWord(first.row, first.give?.call ?? 0, "handled", 0, () => true).row;
  const next = giveNext(row, 0);
  expect(next.give?.item).toBe("ant");
  row = takeWord(next.row, next.give?.call ?? 0, "not-now", 1, () => true).row;
  row = forget(row, () => true);
  row = put(
    row,
    [
      { key: "a", item: "ant" },
      { key: "c", item: "cat" },
    ],
    before
  );
  expect(giveNext(row, 5_001).give?.item).toBe("ant");
});

test.each<[string, HostWord]>([
  ["never", "never"],
  ["a refusal that can be called", Object.assign(() => {}, { never: "other_session" as const })],
])("%s puts a non-mail value off instead of ending it", (_, word) => {
  const row = put(EMPTY_ROW, [{ key: "notice", item: "notice" }], before);
  const given = giveNext(row, 20);
  const { row: taken, taken: answer } = takeWord(
    given.row,
    given.give?.call ?? 0,
    word,
    30,
    () => false
  );
  expect(answer?.goes).toBe("from memory");
  expect(giveNext(taken, 5_029).at).toBe(5_030);
  expect(giveNext(taken, 5_030).give?.item).toBe("notice");
});

test("an item that never cannot end is read again after a break", () => {
  const row = put(EMPTY_ROW, [{ key: "notice", item: "notice" }], before);
  const given = giveNext(row, 0);
  const broken = forget(given.row, () => true);
  const { taken } = takeWord(broken, given.give?.call ?? 0, "never", 1, () => false);
  expect(taken?.goes).toBe("read again");
});

test("a value that comes back without an order of its own keeps its place", () => {
  const unordered = () => false;
  const values = ["a", "b", "c"].map((key) => ({ key, item: key }));
  let row = giveNext(put(EMPTY_ROW, values, unordered), 0).row;
  const second = giveNext(row, 0);
  expect(second.give?.item).toBe("b");
  row = takeWord(second.row, second.give?.call ?? 0, "not-now", 0, () => true).row;
  row = forget(row, (item) => item === "b");
  const back = put(row, [{ key: "b", item: "b again" }], unordered);
  expect(back.entries.map(({ item }) => item)).toEqual(["a", "b again", "c"]);
});

test("what goes first moves before a value that is put off, in its order, and leaves an open one where it is", () => {
  const named = (keys: readonly string[]) => keys.map((key) => ({ key, item: key }));
  const start = put({ ...EMPTY_ROW, pause: "from-first-held" }, named(["a", "w0"]), () => false);
  const first = giveNext(start, 0);
  const second = giveNext(first.row, 0);
  const full = put(second.row, named(["b", "w1", "w2"]), () => false);
  const { row } = takeWord(full, first.give?.call ?? 0, "not-now", 0, () => true);
  expect(giveNext(row, 1).give).toBeUndefined();
  const moved = putBefore(row, 0, (item) => item.startsWith("w"));
  expect(moved.entries.map(({ key }) => key)).toEqual(["w1", "w2", "a", "w0", "b"]);
  expect(giveNext(moved, 1).give?.item).toBe("w1");
});

interface Numbered {
  readonly name: string;
  readonly n: number;
}
const numbered = (name: string, n: number) => ({ key: name, item: { name, n } });
const byNumber = (one: Numbered, other: Numbered): boolean => one.n < other.n;
const keys = ({ entries }: Row<unknown>) => entries.map(({ key }) => key);
const always = () => true;

function allGiven<T>(row: Row<T>, now = 0): { readonly row: Row<T>; readonly calls: number[] } {
  const calls: number[] = [];
  let next = giveNext(row, now);
  for (; next.give !== undefined; next = giveNext(next.row, now)) calls.push(next.give.call);
  return { row: next.row, calls };
}

test.each([
  [4, ["a", "c", "b"]],
  [2, ["a", "b", "c"]],
  [0, ["b", "a", "c"]],
])("a value that comes back with the number %d takes its place by it", (n, order) => {
  const { row, calls } = allGiven(
    put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2), numbered("c", 3)], byNumber)
  );
  const taken = takeWord(row, calls[1] ?? 0, "not-now", 0, always).row;
  const left = forget(taken, ({ name }) => name === "b");
  expect(keys(put(left, [numbered("b", n)], byNumber))).toEqual(order);
});

test("R12: a word goes before what was put off and is read again, and before what waits with it", () => {
  const { row, calls } = allGiven(put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2)], byNumber));
  const both = calls.reduce((next, call) => takeWord(next, call, "not-now", 0, always).row, row);
  const word = { key: "word", item: { name: "word", n: 0 } };
  expect(keys(putNext(forget(both, always), word, () => false))).toEqual(["word", "a", "b"]);
  const again = giveNext(both, 5_000);
  expect(again.give?.item.name).toBe("a");
  expect(keys(putNext(again.row, word, () => false))).toEqual(["a", "word", "b"]);
});

test("R12: a role gives nothing while a later call than the one that is put off is open, also once that is read again", () => {
  const { row, calls } = allGiven(put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2)], byNumber));
  const taken = takeWord(row, calls[0] ?? 0, "not-now", 0, always).row;
  const word = { key: "word", item: { name: "word", n: 0 } };
  for (const waits of [taken, forget(taken, always)]) {
    const full = putNext(waits, word, () => false);
    expect(giveNext(full, 60_000)).toEqual({ row: full });
    const free = takeWord(full, calls[1] ?? 0, "handled", 1_000, always).row;
    expect(giveNext(free, 5_999).at).toBe(6_000);
    expect(giveNext(free, 6_000).give?.item.name).toBe(waits === taken ? "a" : "word");
  }
});

test("C7: an open call behind a place that is read again holds up no word once the pause is over", () => {
  const { row, calls } = allGiven(
    put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2), numbered("c", 3)], byNumber)
  );
  const taken = takeWord(row, calls[2] ?? 0, "not-now", 0, always).row;
  const again = giveNext(takeWord(taken, calls[1] ?? 0, "not-now", 0, always).row, 5_000);
  const left = forget(again.row, ({ name }) => name === "c");
  const word = { key: "word", item: { name: "word", n: 0 } };
  expect(
    giveNext(
      putNext(left, word, () => false),
      5_000
    ).give?.item.name
  ).toBe("word");
});

test("R12: once what was put off has gone, an open call holds up nothing after the pause", () => {
  const { row, calls } = allGiven(put(EMPTY_ROW, [numbered("b", 2), numbered("c", 3)], byNumber));
  const taken = takeWord(row, calls[1] ?? 0, "not-now", 0, always).row;
  const left = { ...taken, entries: taken.entries.filter(({ key }) => key !== "c") };
  const next = put(left, [numbered("a", 1)], byNumber);
  expect(giveNext(next, 4_999).at).toBe(5_000);
  expect(giveNext(next, 5_000).give?.item.name).toBe("a");
});

test("H2: what is put off behind a place that is read again is read again too", () => {
  const { row, calls } = allGiven(put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2)], byNumber));
  const first = takeWord(row, calls[0] ?? 0, "not-now", 0, always);
  expect(first.taken?.goes).toBe("from memory");
  const left = forgetFrom(first.row, 0, always);
  expect(takeWord(left, calls[1] ?? 0, "not-now", 0, always).taken?.goes).toBe("read again");
});

test("what is forgotten from a place on leaves what stands before it, and keeps no place for what only waited", () => {
  const row = put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2), numbered("c", 3)], byNumber);
  expect(keys(forgetFrom(row, 1, always))).toEqual(["a"]);
  expect(giveNext(forgetFrom(row, 1, always), 0).give?.item.name).toBe("a");
});

test("RD7: a new reading that leaves both out takes away what only waited, and not what the host has put off before", () => {
  const given = giveNext(put(EMPTY_ROW, [numbered("a", 1)], byNumber), 0).row;
  const putOff = takeWord(given, 1, "not-now", 0, always).row;
  const shown = put(
    { ...readAgain(putOff, always), paused: false },
    [numbered("a", 1), numbered("b", 2)],
    byNumber
  );
  const left = leaveOut(readAgain(shown, always), always);
  expect(keys(left)).toEqual(["a"]);
  expect(giveNext(left, 5_000).give?.item.name).toBe("a");
});

test("a notice ends with handled-before, and only a word that refuses it counts as a refusal", () => {
  const given = giveNext(put(EMPTY_ROW, [numbered("notice", 1)], byNumber), 7);
  const say = (word: HostWord) => takeWord(given.row, 1, word, 9, () => false);
  expect(say("handled-before").taken?.goes).toBe("ended");
  expect(refusedSince(say("not-now").row)).toBeUndefined();
  expect(refusedSince(say("never").row)).toBe(7);
});

test("what goes first and stands before a value that is put off stays before it", () => {
  const start: Row<Numbered> = { ...EMPTY_ROW, pause: "from-first-held" };
  const all = [numbered("w0", 1), numbered("a", 2), numbered("w1", 3)];
  const row = put(start, all, byNumber);
  expect(keys(putBefore(row, 1, ({ name }) => name.startsWith("w")))).toEqual(["w0", "w1", "a"]);
});

test("the host has had nothing for any time while nothing was given", () => {
  const row = put(EMPTY_ROW, [numbered("a", 1), numbered("b", 2)], byNumber);
  expect(hostSince(row)).toBeUndefined();
  expect(hostSince(giveNext(row, 3).row)).toBe(3);
});
