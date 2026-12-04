import { describe, expect, test } from "bun:test";

import { runCensus } from "../../../scripts/data-census/kinds";
import { isTestOrFixturePath } from "../../../scripts/data-census/program";
import { createVirtualTree } from "./virtual-tree";

describe("data census reachability and file boundaries", () => {
  test("isTestOrFixturePath excludes unit tests, e2e specs, __tests__ dirs, and fixtures", () => {
    expect(isTestOrFixturePath("web/src/app.test.tsx")).toBe(true);
    expect(isTestOrFixturePath("web/src/api/client.test.ts")).toBe(true);
    expect(isTestOrFixturePath("web/src/__tests__/helper.ts")).toBe(true);
    expect(isTestOrFixturePath("web/src/features/inbox/inbox-fixture.ts")).toBe(true);
    expect(isTestOrFixturePath("web/src/features/issue/issue-fixtures.tsx")).toBe(true);
    expect(isTestOrFixturePath("web/src/features/refs/__fixtures__/sample.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/inbox.e2e.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/agent-name.stub.e2e.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/coedit.multiprocess.e2e.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/answer-parties.bus.e2e.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/__tests__/shapes.test.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/__tests__/fixtures/row.fixture.ts")).toBe(true);
    expect(isTestOrFixturePath("web/src/__tests__/jest-dom.d.ts")).toBe(true);

    expect(isTestOrFixturePath("web/src/main.tsx")).toBe(false);
    expect(isTestOrFixturePath("web/src/features/inbox/InboxPage.tsx")).toBe(false);
    expect(isTestOrFixturePath("e2e/api.ts")).toBe(false);
    expect(isTestOrFixturePath("e2e/shapes.ts")).toBe(false);
    expect(isTestOrFixturePath("e2e/tools/row-map.ts")).toBe(false);
  });

  test("main.tsx reaches static and dynamic imports; unreached files, tests, and fixtures stay out", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { a } from "./static-mod";
          export const load = () => import("./dynamic-mod");
          export const v = a;
        `,
        "web/src/static-mod.ts": `export const a = 1;`,
        "web/src/dynamic-mod.ts": `export const b = 2;`,
        "web/src/unreached.ts": `export const x = (1 as unknown) as string;`,
        "web/src/static-mod.test.ts": `export const t = (1 as unknown) as string;`,
        "web/src/__tests__/util.ts": `export const u = (1 as unknown) as string;`,
        "web/src/sample-fixture.ts": `export const f = (1 as unknown) as string;`,
        "e2e/helper.ts": `export const h = 1;`,
        "e2e/flow.e2e.ts": `export const s = (1 as unknown) as string;`,
        "e2e/__tests__/helper.test.ts": `export const ht = (1 as unknown) as string;`,
        "e2e/__tests__/fixtures/case.fixture.ts": `export const cf = (1 as unknown) as string;`,
      },
    });

    expect(tree.unknownReasons).toEqual([]);
    const prodRels = tree.productionFiles.map((f) => f.rel).sort();
    expect(prodRels).toEqual([
      "e2e/helper.ts",
      "web/src/dynamic-mod.ts",
      "web/src/main.tsx",
      "web/src/static-mod.ts",
    ]);

    const wire = runCensus(tree, "wire");
    expect(wire.counts["assertion-of-any-or-unknown"]).toBe(0);
  });

  test("D3: files outside packages/dispatch are resolved by the program and not counted", () => {
    const tree = createVirtualTree({
      files: {
        "/virtual/packages/contracts/src/index.ts": `
          export const parsed = JSON.parse("{}") as { id: string };
          export const path = "/api/v1/from-contracts";
        `,
        "web/src/main.tsx": `
          import { parsed, path } from "../../../contracts/src/index";
          export const used = [parsed, path];
        `,
      },
    });

    expect(tree.unknownReasons).toEqual([]);
    expect(tree.productionFiles.map((f) => f.rel)).toEqual(["web/src/main.tsx"]);
    const wire = runCensus(tree, "wire");
    expect(wire.counts["assertion-of-any-or-unknown"]).toBe(0);
    expect(wire.counts["api-path-literal"]).toBe(0);
  });

  test("test files, e2e specs, and package scripts outside tsconfig are read by fetch-to-dispatch only", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `export const ok = 1;`,
        "web/src/app.test.ts": `
          export const x = JSON.parse("{}") as { a: number };
          export const p = "/api/v1/only-in-test";
          export const run = () => fetch("/api/v1/from-unit-test");
        `,
        "e2e/spec.e2e.ts": `
          export const y = JSON.parse("{}") as { b: number };
          export const run = () => fetch("/api/v1/from-e2e-spec");
        `,
        "scripts/search-speed.ts": `
          export const z = JSON.parse("{}") as { c: number };
          export const run = () => fetch("/api/v1/from-script");
        `,
      },
    });

    expect(tree.unknownReasons).toEqual([]);
    const wire = runCensus(tree, "wire");
    expect(wire.counts["assertion-of-any-or-unknown"]).toBe(0);
    expect(wire.counts["api-path-literal"]).toBe(0);
    expect(wire.counts["fetch-to-dispatch"]).toBe(3);
    expect(wire.hits["fetch-to-dispatch"].map((h) => h.file).sort()).toEqual([
      "e2e/spec.e2e.ts",
      "scripts/search-speed.ts",
      "web/src/app.test.ts",
    ]);
  });

  test("an import the program cannot resolve makes the census UNKNOWN", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `
          import { missing } from "./does-not-exist";
          export const v = missing;
        `,
      },
    });

    expect(tree.unknownReasons.length).toBeGreaterThan(0);
    expect(tree.unknownReasons.join("\n")).toContain("./does-not-exist");
  });
});
