import { expect, test } from "bun:test";

import type { CheckBlock } from "../../api/types";
import { requirementStandings } from "./SpecDocument";

const R1 = "dispatch://CORE-1/spec#b-r1";
const R2 = "dispatch://CORE-1/spec#b-r2";
const R3 = "dispatch://CORE-1/spec#b-r3";

function check(block: string, answer: "no" | "unknown" | "yes", serves: string[]): CheckBlock {
  return { block_id: block, pass_stands: { answer }, serves } as unknown as CheckBlock;
}

test("a requirement is met when every check serving it passes, not met when one fails, and unknown otherwise", () => {
  const standings = requirementStandings([
    check("c1", "yes", [R1, R2]),
    check("c2", "yes", [R1]),
    check("c3", "no", [R2]),
    check("c4", "unknown", [R3]),
  ]);
  expect(
    [R1, R2, R3].map((requirement) => {
      const standing = standings.get(requirement);
      return [standing?.state, standing?.words];
    })
  ).toEqual([
    ["met", "Met"],
    ["not_met", "Not met"],
    ["unknown", "Unknown"],
  ]);
});

test("a requirement no check serves has no standing", () => {
  expect(requirementStandings([check("c1", "yes", [R1])]).has(R2)).toBe(false);
});
