import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  mkdirSync,
  mkdtempSync,
  readdirSync,
  readFileSync,
  rmSync,
  statSync,
  writeFileSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { dirname, join, relative } from "node:path";

import {
  type ClosureIndex,
  type IndexRequest,
  type UnitConfig,
  type UnitIndex,
  type UnitIndexRequest,
  writeIndex,
  writeUnitGroup,
  writeUnitIndex,
} from "./browser-imports";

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

function writeFiles(root: string, files: Readonly<Record<string, string>>): void {
  for (const [name, text] of Object.entries(files)) {
    mkdirSync(dirname(join(root, name)), { recursive: true });
    writeFileSync(join(root, name), text);
  }
}

function writeFixtureIndex(root: string): string {
  writeFiles(root, FILES);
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

function scratch(): string {
  return mkdtempSync(join(process.env.TEST_TMPDIR ?? tmpdir(), "closure-index-"));
}

describe("writeIndex", () => {
  test("writes the same index however deep its root sits", () => {
    const dir = scratch();
    try {
      const shallow = writeFixtureIndex(join(dir, "a"));
      const deep = writeFixtureIndex(join(dir, "b", "c", "d", "e", "f", "g"));
      const spec = (JSON.parse(shallow) as ClosureIndex).modules["packages/fixture/e2e/spec.ts"];
      expect(spec.probes).toContain("packages/fixture/e2e/node_modules/@fixture/absent.ts");
      expect(deep).toBe(shallow);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

// The shared web files of a unit fixture: no test is among them. web/pick.ts imports "./x.test",
// which resolves to the shared web/x.test.js unless the shard owns web/x.test.ts. web/lister.ts
// imports what web/cases/ holds, so a shard that owns web/cases/two.test.ts lists it too and walks
// its imports, web/deep.ts among them. EXECUTABLE names the files the fixture makes executable.
const UNIT_FILES: Readonly<Record<string, string>> = {
  "packages/lib/package.json": JSON.stringify({
    name: "@fixture/lib",
    exports: { ".": "./index.ts" },
  }),
  "packages/lib/index.ts": "export const lib = 1;\n",
  "packages/fixture/web/setup.ts": 'import "./shared";\n',
  "packages/fixture/web/shared.ts":
    'import { lib } from "@fixture/lib";\nimport "react";\nexport const shared = lib;\n',
  "packages/fixture/web/pick.ts": 'import "./x.test";\n',
  "packages/fixture/web/x.test.js": "export const x = 1;\n",
  "packages/fixture/web/lister.ts": `export const load = (name: string) => import(\`./cases/\${name}\`);\n`,
  "packages/fixture/web/cases/one.ts": "export const one = 1;\n",
  "packages/fixture/web/deep.ts": "export const deep = 1;\n",
  "packages/fixture/web/reader.ts": `import { readFileSync } from "node:fs";
export const text = () => readFileSync(new URL("./data.txt", import.meta.url), "utf8");
`,
  "packages/fixture/web/stray.ts": `import { existsSync } from "node:fs";
export const here = () => existsSync(new URL("./data.txt", import.meta.url));
`,
  "packages/fixture/web/data.txt": "data\n",
};

const UNIT_TESTS: Readonly<Record<string, string>> = {
  "web/a.test.ts": 'import "./pick";\nimport "./lister";\nimport { text } from "./reader";\n',
  "web/x.test.ts": 'import "./pick";\n',
  "web/cases/two.test.ts": 'import "../lister";\nimport "../deep";\n',
  "web/stray.test.ts": 'import "./stray";\n',
};

// One shared file and one test are executable and every other fixture file is not, so a copy that
// loses or adds the executable bit of either kind of file shows.
const EXECUTABLE = ["packages/fixture/web/pick.ts", "packages/fixture/web/x.test.ts"];

const UNIT: UnitConfig = {
  roots: ["web/setup.ts", "@fixture/lib"],
  workspaces: { "@fixture/lib": "packages/lib" },
  unit_reads: { "web/lister.ts": ["web/cases/"], "web/reader.ts": ["web/data.txt"] },
  dynamic_readers: ["web/lister.ts"],
};

function writeUnitFixtureIndex(root: string): { index: string; sources: string } {
  writeFiles(root, UNIT_FILES);
  writeFiles(
    root,
    Object.fromEntries(
      Object.entries(UNIT_TESTS).map(([name, text]) => [`packages/fixture/${name}`, text])
    )
  );
  for (const name of EXECUTABLE) chmodSync(join(root, name), 0o755);
  mkdirSync(join(root, "out"), { recursive: true });
  const request: UnitIndexRequest = {
    directory: "packages/fixture",
    files: Object.fromEntries(Object.keys(UNIT_FILES).map((name) => [name, name])),
    unit: UNIT,
    index: "out/unit.json",
    sources: "out/unit.sources.json",
  };
  writeUnitIndex(request, root);
  return {
    index: readFileSync(join(root, request.index), "utf8"),
    sources: readFileSync(join(root, request.sources), "utf8"),
  };
}

function treeOf(dir: string): Record<string, string> {
  const files: Record<string, string> = {};
  const visit = (path: string) => {
    for (const entry of readdirSync(path, { withFileTypes: true })) {
      const child = join(path, entry.name);
      if (entry.isDirectory()) visit(child);
      else files[relative(dir, child)] = readFileSync(child, "utf8");
    }
  };
  visit(dir);
  return files;
}

// Each file of a shard's directory against the fixture file at its workspace path: the same bytes
// and the same executable bit. The shared walk and the shard's own walk copy through the same code,
// so comparing their two directories cannot see a wrong copy; this compares each copy with its source.
function expectCopiesOfSources(root: string, out: string): void {
  const names = Object.keys(treeOf(join(root, out)));
  const executable = (path: string) => (statSync(path).mode & 0o111) !== 0;
  for (const name of names) {
    const copy = join(root, out, name);
    const source = join(root, name);
    expect({ name, bytes: readFileSync(copy).toString("base64") }).toEqual({
      name,
      bytes: readFileSync(source).toString("base64"),
    });
    expect({ name, executable: executable(copy) }).toEqual({
      name,
      executable: executable(source),
    });
  }
  // A directory without an executable file, or without a plain one, checks nothing of that kind.
  expect(names.filter((name) => executable(join(root, name))).length).toBeGreaterThan(0);
  expect(names.filter((name) => !executable(join(root, name))).length).toBeGreaterThan(0);
}

// A shard's directory, or its build's error, from the index at `index` under root. Its own files are
// its tests and `others`.
function unitShard(
  root: string,
  index: string,
  tests: readonly string[],
  out: string,
  others: readonly string[] = []
) {
  try {
    writeUnitGroup(
      {
        index,
        sources: "out/unit.sources.json",
        specs: tests,
        spec_files: Object.fromEntries(
          [...tests, ...others].map((file) => [
            `packages/fixture/${file}`,
            `packages/fixture/${file}`,
          ])
        ),
        stack: "none",
        out,
      },
      root
    );
  } catch (error) {
    return (error as Error).message;
  }
  return treeOf(join(root, out));
}

// The same shard walked over its own files alone: an index that offers no module's imports.
function unwalkedIndex(root: string): string {
  const index = JSON.parse(readFileSync(join(root, "out/unit.json"), "utf8")) as UnitIndex;
  writeFileSync(join(root, "out/unwalked.json"), JSON.stringify({ ...index, modules: {} }));
  return "out/unwalked.json";
}

describe("writeUnitIndex", () => {
  test("writes the same web unit index however deep its root sits", () => {
    const dir = scratch();
    try {
      const shallow = writeUnitFixtureIndex(join(dir, "a"));
      const deep = writeUnitFixtureIndex(join(dir, "b", "c", "d", "e", "f", "g"));
      const index = JSON.parse(shallow.index) as UnitIndex;
      const probes = index.modules["packages/fixture/web/shared.ts"].probes;
      expect(
        probes.some((probe) => probe.startsWith("packages/fixture/web/node_modules/react"))
      ).toBe(true);
      expect(probes.some((probe) => probe.startsWith(".."))).toBe(false);
      expect(deep.index).toBe(shallow.index);
      expect(deep.sources).toBe(shallow.sources);
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});

describe("writeUnitGroup", () => {
  let dir = "";
  let unwalked = "";
  beforeAll(() => {
    dir = scratch();
    writeUnitFixtureIndex(dir);
    unwalked = unwalkedIndex(dir);
  });
  afterAll(() => rmSync(dir, { recursive: true, force: true }));

  test("writes the directory a shard's own walk writes", () => {
    const index = JSON.parse(readFileSync(join(dir, "out/unit.json"), "utf8")) as UnitIndex;
    // The shared walk of web/pick.ts takes web/x.test.js, which a shard that owns web/x.test.ts must not.
    expect(index.modules["packages/fixture/web/pick.ts"].direct).toEqual([
      "packages/fixture/web/x.test.js",
    ]);
    expect(index.modules["packages/fixture/web/lister.ts"].listed).toEqual([
      "packages/fixture/web/cases/",
    ]);
    for (const [name, tests] of Object.entries({
      plain: ["web/a.test.ts"],
      owner: ["web/cases/two.test.ts", "web/x.test.ts"],
    })) {
      const shared = unitShard(dir, "out/unit.json", tests, `out/${name}`);
      const own = unitShard(dir, unwalked, tests, `out/${name}-own`);
      expect(typeof shared).toBe("object");
      expect(shared).toEqual(own);
      expectCopiesOfSources(dir, `out/${name}`);
      expectCopiesOfSources(dir, `out/${name}-own`);
    }
    const plain = Object.keys(treeOf(join(dir, "out/plain")));
    const owner = Object.keys(treeOf(join(dir, "out/owner")));
    expect(plain).toContain("packages/fixture/web/x.test.js");
    expect(plain).toContain("packages/fixture/web/data.txt");
    expect(plain).toContain("packages/lib/package.json");
    expect(owner).not.toContain("packages/fixture/web/x.test.js");
    expect(owner).toContain("packages/fixture/web/cases/two.test.ts");
  });

  test("takes a listing's imports from the shard's own files", () => {
    const tests = ["web/a.test.ts"];
    const others = ["web/cases/two.test.ts"];
    const shared = unitShard(dir, "out/unit.json", tests, "out/listing", others);
    const own = unitShard(dir, unwalked, tests, "out/listing-own", others);
    expect(shared).toEqual(own);
    expectCopiesOfSources(dir, "out/listing");
    expectCopiesOfSources(dir, "out/listing-own");
    expect(Object.keys(shared)).toContain("packages/fixture/web/deep.ts");
  });

  test("refuses a read outside a module's declared reads, as the shard's own walk does", () => {
    const shared = unitShard(dir, "out/unit.json", ["web/stray.test.ts"], "out/stray");
    const own = unitShard(dir, unwalked, ["web/stray.test.ts"], "out/stray-own");
    expect(shared).toBe(own);
    expect(shared).toContain(
      "web/stray.ts: declare its filesystem or process inputs in web/test-reads.bzl"
    );
    expect(shared).toContain(
      "web/stray.ts: packages/fixture/web/data.txt is not among its declared reads or imports"
    );
  });
});
