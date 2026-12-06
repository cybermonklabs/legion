import { expect, test } from "bun:test";

import { ACTS_PARTS, ALL_ACTS, actsOfPart, actsOfRun } from "../acts-parts";
import {
  ACT_NAMES,
  ACTS_SIZES,
  actKey,
  actKeys,
  ENTER_VIEWS,
  PRESSED_VIEWS,
  VIEWS,
} from "../issue-page-views";

/**
 * A30's acts split across four Jobs (`acts-parts.ts`, check `c-acts`, Verification version 20): the
 * four parts hold the 36 acts of `ACTS_SIZES.flatMap(actKeys)` once each, a cold load's two acts
 * stay together, the presses stay one chain, and a name that is no part's is refused. It reads
 * the names and the sizes the row reads, and starts no browser.
 */

const EVERY_ACT = ACTS_SIZES.flatMap(actKeys);

/** The four parts' names as the Jobs name them, written out: a Job's variable is read by them. */
const PART_NAMES = ["1440-loads", "390-loads", "1440-keys", "390-keys"];

test("the four parts are named by size and kind, in a fixed order", () => {
  expect([...ACTS_PARTS]).toEqual(PART_NAMES);
});

test("the four parts together hold each of the 36 acts once, and no part is empty", () => {
  expect(EVERY_ACT).toHaveLength(36);
  const held = ACTS_PARTS.flatMap(actsOfPart);
  expect([...held].sort()).toEqual([...EVERY_ACT].sort());
  expect(new Set(held).size).toBe(held.length);
  expect(ACTS_PARTS.map((part) => actsOfPart(part).length)).toEqual([10, 10, 8, 8]);
});

test("a part holds the acts of its own size alone, in the order `actKeys` gives them", () => {
  for (const part of ACTS_PARTS) {
    const width = Number.parseInt(part, 10);
    const size = ACTS_SIZES.find((one) => one.width === width);
    expect(size, `no size of ${width} px for the part ${part}`).toBeDefined();
    if (size === undefined) continue;
    const held = actsOfPart(part);
    expect(
      held.filter((key) => !key.endsWith(` at ${width} px`)),
      `${part} holds an act of another size`
    ).toEqual([]);
    expect(held).toEqual(actKeys(size).filter((key) => held.includes(key)));
  }
});

test("a loads part holds both acts of each view's cold load, the cold load and its longest task", () => {
  for (const size of ACTS_SIZES) {
    const held = actsOfPart(`${size.width}-loads`);
    for (const view of VIEWS) {
      expect(held, `${view} at ${size.width} px: the cold load`).toContain(
        actKey(ACT_NAMES.coldLoad(view), size)
      );
      expect(held, `${view} at ${size.width} px: the longest task after the view row`).toContain(
        actKey(ACT_NAMES.longestTask(view), size)
      );
    }
    expect(held).toHaveLength(VIEWS.length * 2);
  }
});

test("a keys part holds every press, in the view row's order, and each Enter, so the chain of presses stays whole", () => {
  for (const size of ACTS_SIZES) {
    const held = actsOfPart(`${size.width}-keys`);
    const presses = PRESSED_VIEWS.map((view) => actKey(ACT_NAMES.press(view), size));
    // A press is read from the view before it, so one part holds all six, one after another.
    expect(held.filter((key) => presses.includes(key))).toEqual(presses);
    for (const view of ENTER_VIEWS) {
      expect(held, `Enter in ${view} at ${size.width} px`).toContain(
        actKey(ACT_NAMES.enter(view), size)
      );
    }
    expect(held).toHaveLength(ENTER_VIEWS.length + PRESSED_VIEWS.length);
    // And no other part holds a press of this size.
    for (const part of ACTS_PARTS.filter((name) => name !== `${size.width}-keys`)) {
      expect(actsOfPart(part).filter((key) => presses.includes(key))).toEqual([]);
    }
  }
});

test("a name that is no part's is refused, naming the four parts", () => {
  for (const name of ["", "all", "720-loads", "1440", "1440-presses", "390-KEYS"]) {
    expect(() => actsOfPart(name), `"${name}"`).toThrow(PART_NAMES.join(", "));
  }
});

test("a run that names no part takes every act, and one that names a part takes its acts alone", () => {
  for (const unset of [undefined, "", "  "]) {
    expect(actsOfRun(unset)).toEqual({ acts: EVERY_ACT, part: ALL_ACTS });
  }
  for (const part of PART_NAMES) {
    expect(actsOfRun(part)).toEqual({ acts: actsOfPart(part), part });
    expect(actsOfRun(` ${part} `).part).toBe(part);
  }
  expect(() => actsOfRun("1440-loadz")).toThrow(PART_NAMES.join(", "));
});
