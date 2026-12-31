import { expect, test } from "bun:test";
import type { HostWord } from "../native/host";
import { EMPTY_ROW, forget, giveNext, put, type Row, takeWord } from "../native/row";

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
