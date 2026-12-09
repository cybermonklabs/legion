import { expect, test } from "bun:test";

import { COLOUR_STATE_PARTS, COLOUR_STATES, type ColourStatePart } from "../colour-states";

/** How many parts a state stands in, in words, for a fault's message. */
const PART_COUNTS = ["no", "one", "two", "three", "four"];

// Part N's R13 (INV-3): the browser row "every colour of the page and of Details is a page
// colour" reads its states in parts, a row each, so a state no part holds is never read and a
// state two parts hold is read twice. Each fault names the state, and for a state in more than
// one part every part that holds it.
test("the colours row's parts read every colour state exactly once", () => {
  const parts: readonly ColourStatePart[] = COLOUR_STATE_PARTS;
  const faults: string[] = [];
  for (const state of COLOUR_STATES) {
    const holders = parts.flatMap((part) =>
      part.states.filter((one) => one === state).map(() => `"${part.name}"`)
    );
    if (holders.length === 0) faults.push(`"${state}" stands in no part`);
    if (holders.length > 1) {
      const count = PART_COUNTS[holders.length] ?? String(holders.length);
      faults.push(`"${state}" stands in ${count} parts: ${holders.join(" and ")}`);
    }
  }
  expect(faults).toEqual([]);
});
