import { expect, test } from "bun:test";

import {
  type WitnessCase,
  type WitnessStep,
  witnessCases,
  witnessControls,
} from "../witness/cases";
import { qualificationKey } from "../witness/gestures";

test("cases that share a step object but not a seed qualify it each on its own, and a case's controls take its qualification", () => {
  const holders = new Map<WitnessStep, WitnessCase[]>();
  for (const entry of witnessCases) {
    for (const step of entry.steps) holders.set(step, [...(holders.get(step) ?? []), entry]);
  }
  const [first, second] =
    [...holders.values()].flatMap((cases) => {
      const other = cases.find((entry) => entry.seed !== cases[0].seed);
      return other === undefined ? [] : [[cases[0], other] as const];
    })[0] ?? [];
  if (first === undefined || second === undefined) {
    throw new Error("no step object is held by cases of two seeds, so this test checks nothing");
  }
  expect(qualificationKey(first, "a")).not.toBe(qualificationKey(second, "a"));
  expect(qualificationKey(first, "a")).not.toBe(qualificationKey(first, "b"));

  for (const control of witnessControls) {
    const of = witnessCases.find((entry) => entry.id === control.control?.of);
    if (of === undefined) throw new Error(`the control ${control.id} names no case`);
    expect(qualificationKey(control, "a")).toBe(qualificationKey(of, "a"));
  }
});
