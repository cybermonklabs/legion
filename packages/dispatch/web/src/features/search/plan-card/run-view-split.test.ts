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

function reachedFrom(entry: string): readonly string[] {
  return [...staticallyReached(join(SOURCES, entry))].map((file) => relative(SOURCES, file));
}

test("the page's first script and the bar's own chunk reach the plan card's drawing only on demand", () => {
  const first = reachedFrom("main.tsx");
  expect(first, "the walk reaches the loader of the bar's chunk").toContain(
    "features/shell/dialog-parts-loader.ts"
  );
  expect(first.filter((file) => file.startsWith("features/search/plan-card/PlanCard"))).toEqual([]);
  expect(first.filter((file) => file.startsWith("features/search/blocks/"))).toEqual([]);
  const bar = reachedFrom("features/shell/dialog-parts.ts");
  expect(bar, "the bar's chunk reaches the command bar").toContain(
    "features/search/SearchPalette.tsx"
  );
  expect(bar, "the bar's chunk reaches the bar's run logic").toContain(
    "features/search/plan-card/usePlanBar.tsx"
  );
  expect(bar.filter((file) => file.startsWith("features/search/plan-card/PlanCard"))).toEqual([]);
  expect(bar.filter((file) => file.startsWith("features/search/blocks/"))).toEqual([]);
});

test("the page's first script reaches the side panel only on demand", () => {
  const reached = [...staticallyReached(join(SOURCES, "main.tsx"))].map((file) =>
    relative(SOURCES, file)
  );
  expect(reached, "the walk reaches the panel's store").toContain(
    "features/search/panel/panel-store.ts"
  );
  expect(reached).not.toContain("features/search/panel/SidePanel.tsx");
});

test("the Inbox and History reach the plan card's drawing only on demand", () => {
  for (const page of [
    "features/inbox/inbox-surface.tsx",
    "features/search/history/HistoryPage.tsx",
  ]) {
    const reached = [...staticallyReached(join(SOURCES, page))].map((file) =>
      relative(SOURCES, file)
    );
    expect(reached, `${page} reaches the run it draws`).toContain(
      "features/search/plan-card/useRun.ts"
    );
    expect(
      reached.filter((file) => file.startsWith("features/search/plan-card/PlanCard")),
      page
    ).toEqual([]);
  }
});
