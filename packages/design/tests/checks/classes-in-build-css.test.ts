import { expect, test } from "bun:test";
import { writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { checkClassesInBuildCss, collectClassTokens } from "../../src/checks/classes-in-build-css";
import { packageApp } from "./package-app";

const scratch = temporaryDirectories("design-built-classes");

test("the class collector includes both branches of a function and skips colour metadata", async () => {
  const tokens = await collectClassTokens(packageApp);
  expect(tokens.size).toBeGreaterThan(50);
  expect(tokens).toContain("bg-surface");
  expect(tokens).toContain("bg-surface-recessed");
  expect(tokens).not.toContain("slate-50");
  expect(tokens).not.toContain("details-scrim");
});

test("a built stylesheet missing a class reports that class and the built page", async () => {
  const builtDir = scratch();
  writeFileSync(join(builtDir, "index.html"), '<link rel="stylesheet" href="/face.css">');
  writeFileSync(join(builtDir, "face.css"), "@layer theme {}");
  expect(await checkClassesInBuildCss({ ...packageApp, builtDir })).toContainEqual({
    file: join(builtDir, "index.html"),
    message: '"bg-surface-recessed" has no rule in the built stylesheet.',
  });
});
