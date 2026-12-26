import { expect, test } from "bun:test";
import { dispatchFirstSkillFile } from "@legion/envoy-client/dispatch-first";
import { settled } from "@legion/test-fixtures/wait";
import manifest from "../../package.json";

const entrypoints = Object.keys(manifest.exports)
  .filter((entry) => !entry.startsWith("./test/"))
  .map((entry) => `${manifest.name}/${entry.slice(2)}`);

const root = "@legion/envoy-client/dispatch-first";
test("the package exports its Dispatch startup entry", () => {
  expect(entrypoints).toContain(root);
  expect(dispatchFirstSkillFile("/skills-root")).toBe("/skills-root/dispatch-first/SKILL.md");
});

test.each(entrypoints)("loads the shipped entry %s", async (entry) => {
  await settled(`the import of ${entry}`, import(entry));
});
