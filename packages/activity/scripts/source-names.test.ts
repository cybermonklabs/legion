import { expect, test } from "bun:test";
import { readdirSync, readFileSync, statSync } from "node:fs";
import { join, relative } from "node:path";

const root = join(import.meta.dir, "..");
const typeScriptExtension = /\.(d\.ts|tsx|ts)$/;

function typeScriptFiles(folder: string): string[] {
  return readdirSync(folder).flatMap((name) => {
    const path = join(folder, name);
    if (statSync(path).isDirectory()) {
      return ["node_modules", "dist"].includes(name) ? [] : typeScriptFiles(path);
    }
    return typeScriptExtension.test(name) ? [relative(root, path)] : [];
  });
}

test("every entry of the tsconfig.json include list holds TypeScript files", () => {
  const { include } = JSON.parse(readFileSync(join(root, "tsconfig.json"), "utf8")) as {
    include: string[];
  };
  const files = typeScriptFiles(root);
  const empty = include.filter(
    (entry) => !files.some((file) => file === entry || file.startsWith(`${entry}/`))
  );
  expect(empty).toEqual([]);
});

test("no folder holds one base name with two TypeScript extensions", () => {
  const byBaseName = Map.groupBy(typeScriptFiles(root), (file) =>
    file.replace(typeScriptExtension, "")
  );
  const sameName = [...byBaseName.values()].filter((files) => files.length > 1);
  expect(sameName).toEqual([]);
});
