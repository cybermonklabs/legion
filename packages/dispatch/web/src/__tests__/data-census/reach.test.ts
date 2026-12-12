import { describe, expect, test } from "bun:test";
import { mkdirSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";

import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import { runCensus } from "../../../scripts/data-census/kinds";
import { buildCensusTree, isTestOrFixturePath } from "../../../scripts/data-census/program";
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

  test("files outside packages/dispatch are resolved by the program and not counted", () => {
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

  test("a Playwright spec named .spec.ts under e2e/ is a test, read by fetch-to-dispatch only", () => {
    expect(isTestOrFixturePath("e2e/acceptance/send-row.spec.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/acceptance/command-report-once.spec.tsx")).toBe(true);
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `export const ok = 1;`,
        "e2e/acceptance/send-row.spec.ts": `
          export const posted = JSON.parse("{}") as { id: string };
          export const messages = \`/api/v1/agents/\${"s"}/messages\`;
          export const run = () => fetch("/api/v1/from-acceptance-spec");
        `,
      },
    });

    expect(tree.unknownReasons).toEqual([]);
    expect(tree.productionFiles.map((f) => f.rel)).toEqual(["web/src/main.tsx"]);
    const wire = runCensus(tree, "wire");
    expect(wire.counts["assertion-of-any-or-unknown"]).toBe(0);
    expect(wire.counts["api-path-literal"]).toBe(0);
    expect(wire.hits["fetch-to-dispatch"].map((h) => h.file)).toEqual([
      "e2e/acceptance/send-row.spec.ts",
    ]);
  });

  test("isTestOrFixturePath follows Playwright and bun test names, not production words", () => {
    expect(isTestOrFixturePath("e2e/tools/row-map_test.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/row-map_spec.tsx")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/row-map.spec.cts")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/row-map.spec.mtsx")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/row-map_test.mjs")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/row-map_SPEC.ts")).toBe(true);
    expect(isTestOrFixturePath("e2e/tools/list.e2e.ts-helper.ts")).toBe(true);

    expect(isTestOrFixturePath("e2e/spec.ts")).toBe(false);
    expect(isTestOrFixturePath("e2e/tools/respec.ts")).toBe(false);
    expect(isTestOrFixturePath("e2e/stub-spec.ts")).toBe(false);
    expect(isTestOrFixturePath("e2e/testing.ts")).toBe(false);
    expect(isTestOrFixturePath("web/src/features/issue/SpecRequirements.tsx")).toBe(false);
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

  test("a file that fetch-to-dispatch lists and cannot read makes the census UNKNOWN, rather than its calls left out", () => {
    const tree = createVirtualTree({
      files: {
        "web/src/main.tsx": `export const ok = 1;`,
        "web/src/app.test.ts": `export const run = () => fetch("/api/v1/from-unit-test");`,
      },
    });
    const unreadable = {
      ...tree,
      readFile: (abs: string) => (abs.endsWith("/app.test.ts") ? undefined : tree.readFile(abs)),
    };

    expect(tree.unknownReasons).toEqual([]);
    expect(runCensus(unreadable, "wire").unknownReasons).toEqual([
      "cannot read web/src/app.test.ts, a file fetch-to-dispatch reads",
    ]);
  });

  describe("a tsconfig.json that is a solution of programs", () => {
    const packageRoots = temporaryDirectories("data-census-solution-");

    /** A package of the four-program layout on disk, under a root that also holds the entry
     *  directories of the two OpenAPI documents the census reads, with `e2eOptions` added to the
     *  browser tests' program. */
    function writeSolution(e2eOptions: Record<string, unknown>): string {
      const root = packageRoots();
      const packageDir = join(root, "dispatch");
      const files: Record<string, string> = {
        "contracts/schemas/dispatch-openapi/metadata.json": "{}",
        "contracts/schemas/dispatch-openapi-v2/metadata.json": "{}",
        "dispatch/tsconfig.base.json": JSON.stringify({
          compilerOptions: {
            module: "ESNext",
            moduleResolution: "Bundler",
            strict: true,
            target: "ES2022",
            types: [],
          },
        }),
        "dispatch/tsconfig.json": JSON.stringify({
          extends: "./tsconfig.base.json",
          files: [],
          references: [{ path: "web/tsconfig.app.json" }, { path: "e2e/tsconfig.json" }],
        }),
        "dispatch/web/tsconfig.app.json": JSON.stringify({
          extends: "../tsconfig.base.json",
          compilerOptions: { composite: true, outDir: "../.tsbuild/app", rootDir: "." },
          include: ["src/**/*.ts", "src/**/*.tsx"],
        }),
        "dispatch/e2e/tsconfig.json": JSON.stringify({
          extends: "../tsconfig.base.json",
          compilerOptions: {
            composite: true,
            outDir: "../.tsbuild/e2e",
            rootDir: ".",
            ...e2eOptions,
          },
          include: ["**/*.ts"],
          references: [{ path: "../web/tsconfig.app.json" }],
        }),
        "dispatch/web/src/main.tsx": `import { a } from "./a";\nexport const v = a;\n`,
        "dispatch/web/src/a.ts": "export const a = 1;\n",
        "dispatch/web/src/unreached.ts": "export const u = 1;\n",
        "dispatch/e2e/api.ts": "export const api = 1;\n",
        "dispatch/e2e/inbox.e2e.ts": `import { api } from "./api";\nexport const row = api;\n`,
      };
      for (const [path, content] of Object.entries(files)) {
        mkdirSync(dirname(join(root, path)), { recursive: true });
        writeFileSync(join(root, path), content);
      }
      return packageDir;
    }

    test("main.tsx is read under the app program and the e2e roots under e2e/tsconfig.json", () => {
      const tree = buildCensusTree(writeSolution({}));

      expect(tree.unknownReasons).toEqual([]);
      expect(tree.productionFiles.map((f) => f.rel)).toEqual([
        "e2e/api.ts",
        "web/src/a.ts",
        "web/src/main.tsx",
      ]);
    });

    test("the census is UNKNOWN where the app and e2e programs check under different options", () => {
      const tree = buildCensusTree(writeSolution({ strict: false }));

      expect(tree.unknownReasons).toHaveLength(1);
      expect(tree.unknownReasons[0]).toContain("check under different options (strict)");
    });
  });
});
