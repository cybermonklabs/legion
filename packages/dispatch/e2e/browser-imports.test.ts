import { describe, expect, test } from "bun:test";
import { mkdirSync, mkdtempSync, readFileSync, rmSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join } from "node:path";

import { type ClosureIndex, type IndexRequest, writeIndex } from "./browser-imports";

// A spec that imports a package no directory holds: its resolution looks for node_modules in every
// directory from the spec's up to /.
const FILES: Readonly<Record<string, string>> = {
  "packages/fixture/e2e/tsconfig.json": JSON.stringify({
    compilerOptions: { module: "esnext", moduleResolution: "bundler" },
    include: ["**/*.ts"],
  }),
  "packages/fixture/e2e/spec.ts": 'import "@fixture/absent";\nimport { shared } from "./shared";\n',
  "packages/fixture/e2e/shared.ts": "export const shared = 1;\n",
};

function writeFixtureIndex(root: string): string {
  for (const [name, text] of Object.entries(FILES)) {
    mkdirSync(dirname(join(root, name)), { recursive: true });
    writeFileSync(join(root, name), text);
  }
  mkdirSync(join(root, "out"));
  const request: IndexRequest = {
    directory: "packages/fixture",
    files: Object.fromEntries(Object.keys(FILES).map((name) => [name, name])),
    reads: {},
    read_files: [],
    index: "out/index.json",
    sources: "out/sources.json",
  };
  writeIndex(request, root);
  return readFileSync(join(root, request.index), "utf8");
}

describe("writeIndex", () => {
  test("writes the same index however deep its root sits", () => {
    const scratch = mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "closure-index-"));
    try {
      const shallow = writeFixtureIndex(join(scratch, "a"));
      const deep = writeFixtureIndex(join(scratch, "b", "c", "d", "e", "f", "g"));
      const spec = (JSON.parse(shallow) as ClosureIndex).modules["packages/fixture/e2e/spec.ts"];
      expect(spec.probes).toContain("packages/fixture/e2e/node_modules/@fixture/absent.ts");
      expect(deep).toBe(shallow);
    } finally {
      rmSync(scratch, { recursive: true, force: true });
    }
  });
});
