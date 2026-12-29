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

test("a guide offered with its filename matches attempts under the guide name", () => {
  expect(
    unmatchedSkillOffers(
      [
        "maple-tools/zephyr/SKILL.md",
        "linden-tools/aster/SKILL.md",
        "linden-tools/resources/aster/SKILL.md",
        "unrelated-example",
      ],
      [
        { name: "maple-tools/zephyr", state: "unknown" },
        { name: "aster", state: "failed" },
        { name: "control", state: "loaded" },
      ]
    )
  ).toEqual([
    { name: "linden-tools/resources/aster/SKILL.md", state: "not_observed" },
    { name: "unrelated-example", state: "not_observed" },
  ]);
});
