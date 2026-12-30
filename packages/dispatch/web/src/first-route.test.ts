import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const transpiler = new Bun.Transpiler({ loader: "tsx" });

function runtimeImports(path: string): string[] {
  const source = readFileSync(new URL(path, import.meta.url), "utf8");
  return transpiler
    .scanImports(source)
    .filter(({ kind }) => kind === "import-statement")
    .map(({ path: imported }) => imported);
}

test("the first script runs the module that asks for the page's code before every other, and that module loads only the route table", () => {
  expect(runtimeImports("./main.tsx")[0]).toBe("./first-route");
  expect(runtimeImports("./first-route.ts")).toEqual([
    "./features/refs/markdown-engine-code",
    "./route-loaders",
  ]);
  expect(runtimeImports("./features/refs/markdown-engine-code.ts")).toEqual([]);
  expect(runtimeImports("./route-loaders.ts")).toEqual([
    "react",
    "react-router-dom",
    "./route-data",
  ]);
  expect(runtimeImports("./route-data.ts")).toEqual([]);
});
