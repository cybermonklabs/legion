import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const transpiler = new Bun.Transpiler({ loader: "tsx" });

function runtimeImports(source: string): string[] {
  return transpiler
    .scanImports(source)
    .filter(({ kind }) => kind === "import-statement")
    .map(({ path }) => path);
}

test("the first script runs the module that asks for the page's code before every other, and that module loads only the pages' loaders and the Markdown engine's loader", () => {
  const main = readFileSync(new URL("./main.tsx", import.meta.url), "utf8");
  const firstRoute = readFileSync(new URL("./first-route.ts", import.meta.url), "utf8");
  const engineCode = readFileSync(
    new URL("./features/refs/markdown-engine-code.ts", import.meta.url),
    "utf8"
  );
  const routeLoaders = readFileSync(new URL("./route-loaders.ts", import.meta.url), "utf8");
  const routeData = readFileSync(new URL("./route-data.ts", import.meta.url), "utf8");
  expect(runtimeImports(main)[0]).toBe("./first-route");
  expect(runtimeImports(firstRoute)).toEqual([
    "./features/refs/markdown-engine-code",
    "./route-loaders",
  ]);
  expect(runtimeImports(engineCode)).toEqual([]);
  expect(runtimeImports(routeLoaders)).toEqual(["react", "react-router-dom", "./route-data"]);
  expect(runtimeImports(routeData)).toEqual([]);
});
