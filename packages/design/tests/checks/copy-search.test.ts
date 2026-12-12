import { expect, test } from "bun:test";
import { copyFileSync, mkdirSync, readFileSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { findCopies } from "../../src/checks/copy-search";
import type { DesignApp } from "../../src/checks/design-app";

const scratch = temporaryDirectories("design-copy-search");
function app(
  files: Record<string, string | Uint8Array> = { "src/main.ts": "export {};" }
): DesignApp {
  const root = scratch();
  mkdirSync(join(root, "src"));
  writeFileSync(join(root, "style.css"), "");
  for (const [file, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, file)), { recursive: true });
    writeFileSync(join(root, file), text);
  }
  return {
    sourceRoots: [join(root, "src")],
    stylesheet: join(root, "style.css"),
    assetRoots: [join(root, "public")],
    classModules: [],
    builtDir: join(root, "dist"),
    functionBranches: [],
    headerCards: [],
    exemptions: {},
    minimums: {},
    local: [],
  };
}

for (const [notation, value] of [
  ["hex", '"#ffffff"'],
  ["oklch", '"oklch(1 0 0)"'],
  ["swatch", 'swatch("copied", 1, 0, 0)'],
] as const) {
  test(`a swatch copied into an app source is a copy (${notation})`, async () => {
    const input = app({ "src/paint.ts": `export const paint = ${value};` });
    const result = await findCopies(input);
    expect(result.scannedFiles).toBe(2);
    expect(result.copies).toContainEqual(
      expect.objectContaining({
        kind: "swatch",
        file: join(input.sourceRoots[0], "paint.ts"),
        symbol: "paint",
      })
    );
  });
}

test("a CSS declaration of a package token in an app stylesheet is an override", async () => {
  const input = app();
  writeFileSync(input.stylesheet, ":root { --color-surface: #ffffff; }");
  expect((await findCopies(input)).copies).toContainEqual(
    expect.objectContaining({
      kind: "token-table",
      file: input.stylesheet,
      symbol: "--color-surface",
    })
  );
});

test("an object of package role names is a copied token table", async () => {
  const input = app({
    "src/roles.ts": 'export const roles = { canvas: "a", surface: "b", "ink-primary": "c" };',
  });
  expect((await findCopies(input)).copies).toContainEqual(
    expect.objectContaining({
      kind: "token-table",
      file: join(input.sourceRoots[0], "roles.ts"),
      symbol: "roles",
    })
  );
});

test("a file with the package font's bytes is a copy", async () => {
  const input = app();
  const target = join(input.assetRoots[0], "renamed.bin");
  mkdirSync(dirname(target), { recursive: true });
  copyFileSync(join(import.meta.dir, "../../fonts/inter/InterVariable-subset.woff2"), target);
  expect((await findCopies(input)).copies).toContainEqual(
    expect.objectContaining({ kind: "font", file: target })
  );
});

test("a definition of a package control's name is a copy", async () => {
  const input = app({
    "src/button.tsx": "export function StepButton() { return <button>Next</button>; }",
  });
  expect((await findCopies(input)).copies).toContainEqual(
    expect.objectContaining({
      kind: "definition",
      file: join(input.sourceRoots[0], "button.tsx"),
      symbol: "StepButton",
    })
  );
});

for (const [name, code] of [
  ["named", 'export { StepButton } from "@legion/design/components/StepButton";'],
  ["star", 'export * from "@legion/design/components/StepButton";'],
  [
    "imported",
    'import { StepButton as Button } from "@legion/design/components/StepButton"; export { Button };',
  ],
] as const) {
  test(`a re-export of a package entry is a copy (${name})`, async () => {
    const input = app({ "src/bridge.ts": code });
    expect((await findCopies(input)).copies).toContainEqual(
      expect.objectContaining({ kind: "re-export", file: join(input.sourceRoots[0], "bridge.ts") })
    );
  });
}

test("an approved local definition is no copy, though its value equals a shared one", async () => {
  const input = app({ "src/palette.ts": 'export const PAGE_PAPER = "#ffffff";' });
  const allowed = {
    ...input,
    local: [
      {
        file: join(input.sourceRoots[0], "palette.ts"),
        symbol: "PAGE_PAPER",
        reason: "The page owns its paper colour.",
      },
    ],
  };
  expect(await findCopies(allowed)).toEqual({ scannedFiles: 2, copies: [] });
  writeFileSync(
    join(input.sourceRoots[0], "palette.ts"),
    'export const PAGE_PAPER = "#ffffff"; export const OTHER = "#ffffff";'
  );
  expect((await findCopies(allowed)).copies).toContainEqual(
    expect.objectContaining({ kind: "swatch", symbol: "OTHER" })
  );
});

test("a root with no file fails as unknown", async () => {
  const input = app({});
  writeFileSync(input.stylesheet, "");
  await expect(
    findCopies({ ...input, stylesheet: join(input.sourceRoots[0], "absent.css") })
  ).rejects.toThrow(/unknown|no file/i);
});

test("a renamed structural copy of StepButton is refused without a consumer baseline", async () => {
  const source = readFileSync(join(import.meta.dir, "../../src/components/StepButton.tsx"), "utf8");
  const input = app({ "src/RenamedStep.tsx": source.replaceAll("StepButton", "RenamedStep") });
  const result = await findCopies(input);
  expect(result.copies).toContainEqual(
    expect.objectContaining({
      kind: "structural",
      file: join(input.sourceRoots[0], "RenamedStep.tsx"),
      original: expect.stringContaining("StepButton.tsx"),
    })
  );
});
