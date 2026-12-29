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

test("the build has an entry point for each module that the package exports from it", () => {
  const entries = new Set(manifest.scripts.build.split(" "));
  const missing = Object.values(manifest.exports).flatMap((target) =>
    "default" in target &&
    target.default.startsWith("./dist/") &&
    !entries.has(target.default.replace("./dist/", "src/").replace(/\.js$/, ".ts"))
      ? [target.default]
      : []
  );
  expect(missing).toEqual([]);
});
