import { expect, test } from "bun:test";
import { readFileSync } from "node:fs";
import { dirname, extname, join, relative } from "node:path";

const SOURCES = join(import.meta.dir, "..", "..", "..");

function staticallyReached(entry: string): ReadonlySet<string> {
  const reached = new Set<string>();
  const waiting = [entry];
  for (let file = waiting.pop(); file !== undefined; file = waiting.pop()) {
    if (reached.has(file)) continue;
    reached.add(file);
    const scan = new Bun.Transpiler({
      loader: extname(file) === ".tsx" ? "tsx" : "ts",
      tsconfig: { compilerOptions: { jsx: "react" } },
    });
    const imports = scan.scanImports(readFileSync(file, "utf8"));
    for (const { kind, path } of imports) {
      if (kind !== "import-statement" || !path.startsWith(".")) continue;
      const found = Bun.resolveSync(path, dirname(file));
      if (found.startsWith(SOURCES) && /\.tsx?$/u.test(found)) waiting.push(found);
    }
  }
  return reached;
}

test("the page's first script reaches the plan card's drawing only on demand", () => {
  const reached = [...staticallyReached(join(SOURCES, "main.tsx"))].map((file) =>
    relative(SOURCES, file)
  );
  expect(reached, "the walk reaches the command bar").toContain(
    "features/search/SearchPalette.tsx"
  );
  expect(reached, "the walk reaches the bar's run logic").toContain(
    "features/going/plan-card/usePlanBar.tsx"
  );
  expect(reached.filter((file) => file.startsWith("features/going/plan-card/PlanCard"))).toEqual(
    []
  );
  expect(reached.filter((file) => file.startsWith("features/going/blocks/"))).toEqual([]);
});
