import { expect, test } from "bun:test";
import { unmatchedSkillOffers } from "../shared/skills";

const offered = ["example", "control"];

test("an offered skill with no completed load is unknown even when other calls were captured", () => {
  expect(unmatchedSkillOffers(offered, [{ name: "control", state: "failed" }])).toEqual([
    { name: "example", state: "unknown" },
  ]);
  expect(unmatchedSkillOffers(offered, [{ name: "control", state: "unknown" }])).toEqual([
    { name: "example", state: "unknown" },
  ]);
  expect(unmatchedSkillOffers(offered, [])).toEqual([
    { name: "example", state: "unknown" },
    { name: "control", state: "unknown" },
  ]);
});

test("another successful guide in the same session makes the unobserved offer reportable", () => {
  expect(unmatchedSkillOffers(offered, [{ name: "control", state: "loaded" }])).toEqual([
    { name: "example", state: "not_observed" },
  ]);
});

test("a possible qualified match is never reported as an unobserved offer", () => {
  expect(
    unmatchedSkillOffers(
      ["garden-tools/example"],
      [
        { name: "control", state: "loaded" },
        { name: "example", state: "unknown" },
      ]
    )
  ).toEqual([]);
});
