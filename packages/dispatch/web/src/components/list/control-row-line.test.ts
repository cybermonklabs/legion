import { expect, test } from "bun:test";

import { chipsThatFit, type LineLayout, type LineReading, merged } from "./control-row-line";

/** A line of `room` px, chips 8 px apart and a 60 px `+N more`, each chip as wide as `widths`. */
function line(room: number, widths: Record<string, number>): LineLayout {
  return { gap: 8, more: 60, room, widths: new Map(Object.entries(widths)) };
}

const FOUR = { Alpha: 100, Beta: 100, Delta: 100, Gamma: 100 };
const KEYS = ["Alpha", "Beta", "Gamma", "Delta"];

test("a line draws every chip where all of them fit its room, within half a pixel", () => {
  expect(chipsThatFit(KEYS, line(424, FOUR), false)).toBe(4);
  expect(chipsThatFit(KEYS, line(423.5, FOUR), false)).toBe(4);
});

test("a line too short for every chip draws as many as fit whole beside +N more", () => {
  // 100 + 8 + 100 + 8 + 60 = 276 px: two chips and `+2 more`; three take 384.
  expect(chipsThatFit(KEYS, line(314, FOUR), false)).toBe(2);
  expect(chipsThatFit(KEYS, line(383, FOUR), false)).toBe(2);
  expect(chipsThatFit(KEYS, line(384, FOUR), false)).toBe(3);
});

test("a line with no room for one whole chip beside +N more draws none", () => {
  expect(chipsThatFit(KEYS, line(167, FOUR), false)).toBe(0);
});

test("a chip with no width yet is drawn to be measured, save while the panel holds it", () => {
  const unmeasured = line(314, { Alpha: 100 });
  expect(chipsThatFit(KEYS, unmeasured, true)).toBe(2);
  expect(chipsThatFit(KEYS, unmeasured, false)).toBe(1);
});

test("a read that lays the line out nowhere has no layout", () => {
  expect(merged(line(300, FOUR), null, KEYS)).toBeNull();
});

test("a line read again unchanged keeps the layout it had", () => {
  const before = line(300, FOUR);
  const reading: LineReading = { gap: 8, more: 60, room: 300, widths: new Map(before.widths) };
  expect(merged(before, reading, KEYS)).toBe(before);
});

test("a read keeps the last width of each chip it did not draw, and +N more's while it is hidden", () => {
  const before = line(300, FOUR);
  const reading: LineReading = {
    gap: 8,
    more: undefined,
    room: 250,
    widths: new Map([["Alpha", 90]]),
  };
  const after = merged(before, reading, KEYS);
  expect(after?.room).toBe(250);
  expect(after?.more).toBe(60);
  expect(Object.fromEntries(after?.widths ?? [])).toEqual({ ...FOUR, Alpha: 90 });
  expect(merged(null, reading, ["Alpha"])?.more).toBe(0);
});
