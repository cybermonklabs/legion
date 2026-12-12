import { expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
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
  expect(tokens).not.toContain("split-button-rule");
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

test("local linked stylesheet URLs decode their path and ignore queries and fragments when checking emitted classes", async () => {
  const builtDir = scratch();
  const index = join(builtDir, "index.html");
  const css = join(builtDir, "assets/face theme.css");
  mkdirSync(join(builtDir, "assets"));
  for (const href of [
    "/assets/face%20theme.css?v=1#theme",
    "./assets/face%20theme.css?v=1#theme",
  ]) {
    writeFileSync(index, `<link rel="stylesheet" href="${href}">`);
    writeFileSync(css, ".bg-canvas{background:var(--color-canvas)}");
    const findings = await checkClassesInBuildCss({ ...packageApp, builtDir });
    expect(findings).not.toContainEqual({
      file: index,
      message: '"bg-canvas" has no rule in the built stylesheet.',
    });
    expect(findings).toContainEqual({
      file: index,
      message: '"bg-surface-recessed" has no rule in the built stylesheet.',
    });
    writeFileSync(css, ".bg-surface-recessed{background:var(--color-surface-recessed)}");
    const changed = await checkClassesInBuildCss({ ...packageApp, builtDir });
    expect(changed).toContainEqual({
      file: index,
      message: '"bg-canvas" has no rule in the built stylesheet.',
    });
    expect(changed).not.toContainEqual({
      file: index,
      message: '"bg-surface-recessed" has no rule in the built stylesheet.',
    });
  }
});

test("a longer selector, comment or declaration value does not emit a missing class", async () => {
  const builtDir = scratch();
  const index = join(builtDir, "index.html");
  writeFileSync(index, '<link rel="stylesheet" href="/face.css">');
  for (const css of [
    ".bg-surface-recessed{background:var(--color-surface-recessed)}",
    "/* .bg-surface{} */ .other{}",
    '.other{--probe:".bg-surface"}',
    '[class=".bg-surface"]{}',
    "@supports selector(.bg-surface){.other{}}",
    ".other{--probe:{.bg-surface{}};}",
  ]) {
    writeFileSync(join(builtDir, "face.css"), css);
    expect(await checkClassesInBuildCss({ ...packageApp, builtDir })).toContainEqual({
      file: index,
      message: '"bg-surface" has no rule in the built stylesheet.',
    });
  }
});

test("complete escaped selectors emit every collected class, including variants and arbitrary values", async () => {
  const builtDir = scratch();
  const tokens = await collectClassTokens(packageApp);
  writeFileSync(join(builtDir, "index.html"), '<link rel="stylesheet" href="/face.css">');
  writeFileSync(
    join(builtDir, "face.css"),
    `@layer utilities { ${[...tokens]
      .map((token) => `.${token.replace(/[^A-Za-z0-9_-]/g, "\\$&")} { color: inherit }`)
      .join("\n")} }`
  );
  const findings = await checkClassesInBuildCss({ ...packageApp, builtDir });
  expect(
    findings.filter(({ message }) => message.endsWith("has no rule in the built stylesheet."))
  ).toEqual([]);
});
