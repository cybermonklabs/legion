import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { findCopies } from "../../src/checks/copy-search";
import { DESIGN_ROOT } from "../../src/checks/design-app";
import { packageApp } from "./package-app";

const scratch = temporaryDirectories("design-copy-boundaries");
function fixture() {
  const root = scratch();
  const src = join(root, "src");
  mkdirSync(src);
  const stylesheet = join(root, "style.css");
  writeFileSync(stylesheet, "");
  return {
    ...packageApp,
    sourceRoots: [src],
    stylesheet,
    assetRoots: [join(root, "public")],
    local: [],
  };
}

test("an empty app source and asset scan fails even when its stylesheet exists", async () => {
  await expect(findCopies(fixture())).rejects.toThrow("Unknown copy scan: no file was read");
});

test("a named-colour copy is found, while transparent paints no shared swatch", async () => {
  const app = fixture();
  const file = join(app.sourceRoots[0], "named.ts");
  writeFileSync(file, 'export const copied = "white"; export const unpainted = "transparent";');
  const result = await findCopies(app);
  expect(result.copies).toEqual([
    {
      kind: "swatch",
      file,
      symbol: "copied",
      message: `${file}: copied: copies a shared swatch (white)`,
    },
  ]);
});

test.each(["0", "0%", "0.5", "50%"])(
  "an OKLCH paint with alpha %s is not a copy of an opaque shared swatch",
  async (alpha) => {
    const app = fixture();
    const file = join(app.sourceRoots[0], "alpha.ts");
    writeFileSync(file, `export const translucent = "oklch(100% 0 0 / ${alpha})";`);
    expect((await findCopies(app)).copies).toEqual([]);
  }
);

test.each([
  "oklch(100% 0 0)",
  "oklch(1 0 0 / 1)",
  "oklch(100% 0 0 / 100%)",
  "#ffffff",
  "rgb(255 255 255)",
])("an opaque shared swatch written as %s is still a copy", async (literal) => {
  const app = fixture();
  const file = join(app.sourceRoots[0], "opaque.ts");
  writeFileSync(file, `export const opaque = ${JSON.stringify(literal)};`);
  expect((await findCopies(app)).copies).toContainEqual(
    expect.objectContaining({ kind: "swatch", file, symbol: "opaque" })
  );
});

test("test roots exempt swatch assertions but not token tables, definitions or re-exports", async () => {
  const app = fixture();
  const file = join(app.sourceRoots[0], "assertions.ts");
  writeFileSync(
    file,
    'export const expected = "#ffffff"; export const roles = {canvas: "a",surface: "b","ink-primary": "c"}; export function StepButton() {} export { Pager } from "@legion/design/components/Pager";'
  );
  const result = await findCopies({ ...app, testRoots: app.sourceRoots });
  expect(result.copies.map(({ kind }) => kind).sort()).toEqual([
    "definition",
    "re-export",
    "token-table",
  ]);
});

test("unit-test file names exempt only swatch assertions", async () => {
  const app = fixture();
  const file = join(app.sourceRoots[0], "assertions.test.ts");
  writeFileSync(
    file,
    'export const expected = "#ffffff"; export { Pager } from "@legion/design/components/Pager";'
  );
  const result = await findCopies(app);
  expect(result.copies.map(({ kind }) => kind)).toEqual(["re-export"]);
});

test("a local CSS selector never exempts an override of a shared token", async () => {
  const app = fixture();
  writeFileSync(join(app.sourceRoots[0], "main.ts"), "export {};");
  writeFileSync(app.stylesheet, "@theme { --color-surface: #ffffff; }");
  const result = await findCopies({
    ...app,
    local: [{ file: app.stylesheet, selector: "@theme", reason: "App-local token block." }],
  });
  expect(result.copies).toContainEqual(
    expect.objectContaining({ kind: "token-table", symbol: "--color-surface" })
  );
});

test("dependency and dist trees are not read, even for font copies", async () => {
  const app = fixture();
  writeFileSync(join(app.sourceRoots[0], "main.ts"), "export {};");
  for (const dir of ["node_modules", "dist"]) {
    mkdirSync(join(app.sourceRoots[0], dir));
    copyFileSync(
      join(DESIGN_ROOT, "fonts/inter/InterVariable-subset.woff2"),
      join(app.sourceRoots[0], dir, "copy.woff2")
    );
  }
  expect(await findCopies(app)).toEqual({ scannedFiles: 2, copies: [] });
});

test("a structural exemption applies to its exact file pair, not another copied file", async () => {
  const app = fixture();
  const original = join(DESIGN_ROOT, "src/components/StepButton.tsx");
  const source = readFileSync(original, "utf8").replaceAll("StepButton", "DifferentButton");
  const file = join(app.sourceRoots[0], "one.tsx");
  writeFileSync(file, source);
  const exemptions = {
    ...app.exemptions,
    structural: [{ file, original, reason: "An explicit pre-existing pair in this fixture." }],
  };
  expect((await findCopies({ ...app, exemptions })).copies).toEqual([]);
  const other = join(app.sourceRoots[0], "two.tsx");
  writeFileSync(other, source.replaceAll("DifferentButton", "AnotherButton"));
  expect((await findCopies({ ...app, exemptions })).copies).toContainEqual(
    expect.objectContaining({ kind: "structural", file: other, original })
  );
});
