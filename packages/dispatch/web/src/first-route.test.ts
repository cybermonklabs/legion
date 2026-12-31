import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";

const transpiler = new Bun.Transpiler({ loader: "tsx" });

function runtimeImports(source: string): string[] {
  return transpiler
    .scanImports(source)
    .filter(({ kind }) => kind === "import-statement")
    .map(({ path }) => path);
}

test("the first script runs the module that asks for the page's code before every other, and that module loads only the pages' loaders, the Markdown engine's loader, the Conversation tab's loader and the question card's loader", () => {
  const main = readFileSync(new URL("./main.tsx", import.meta.url), "utf8");
  const firstRoute = readFileSync(new URL("./first-route.ts", import.meta.url), "utf8");
  const engineCode = readFileSync(
    new URL("./features/refs/markdown-engine-code.ts", import.meta.url),
    "utf8"
  );
  const conversationCode = readFileSync(
    new URL("./features/issue/conversation-tab-code.ts", import.meta.url),
    "utf8"
  );
  const askCardCode = readFileSync(
    new URL("./features/inbox/ask-card-code.ts", import.meta.url),
    "utf8"
  );
  const askCardStore = readFileSync(
    new URL("./features/inbox/ask-card-store.ts", import.meta.url),
    "utf8"
  );
  const routeLoaders = readFileSync(new URL("./route-loaders.ts", import.meta.url), "utf8");
  const routeData = readFileSync(new URL("./route-data.ts", import.meta.url), "utf8");
  expect(runtimeImports(main)[0]).toBe("./first-route");
  expect(runtimeImports(firstRoute)).toEqual([
    "./features/inbox/ask-card-code",
    "./features/issue/conversation-tab-code",
    "./features/refs/markdown-engine-code",
    "./route-loaders",
  ]);
  expect(runtimeImports(conversationCode)).toEqual(["react"]);
  expect(runtimeImports(askCardCode)).toEqual(["react", "./ask-card-store"]);
  expect(runtimeImports(askCardStore)).toEqual([]);
  expect(runtimeImports(engineCode)).toEqual([]);
  expect(runtimeImports(routeLoaders)).toEqual(["react", "react-router-dom", "./route-data"]);
  expect(runtimeImports(routeData)).toEqual([]);
});
