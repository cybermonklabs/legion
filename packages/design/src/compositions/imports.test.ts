import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import ts from "typescript";

function headerImports(source: string): string[] {
  return ts
    .preProcessFile(source, true, true)
    .importedFiles.map(({ fileName }) => fileName)
    .filter((file) => /(?:^|\/)CardHeader(?:\.[cm]?[jt]sx?)?$/u.test(file));
}

test("Row shares the places without importing CardHeader", () => {
  expect(headerImports('import type { Value } from "./CardHeader";')).toEqual(["./CardHeader"]);
  const source = readFileSync(new URL("./Row.tsx", import.meta.url), "utf8");
  expect(headerImports(source)).toEqual([]);
});
