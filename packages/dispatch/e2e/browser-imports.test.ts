import { afterAll, beforeAll, describe, expect, test } from "bun:test";
import {
  chmodSync,
  copyFileSync,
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
  writeGroupInputs,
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
  // A file named __proto__ is a key of this table, not its prototype.
  const files: Record<string, string> = Object.create(null);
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

  // e2e_import_closure with stack "none" walks one root set over its files alone, with no index and
  // no sources file: it reads each file and copies it from its own path.
  test("writes, with no index, the directory e2e_import_closure writes with stack none", () => {
    const alone = (tests: readonly string[], out: string) => {
      try {
        writeGroupInputs(
          {
            directory: "packages/fixture",
            stack: "none",
            specs: tests,
            reads: {},
            ...UNIT,
            files: Object.fromEntries(
              [...Object.keys(UNIT_FILES), ...tests.map((test) => `packages/fixture/${test}`)].map(
                (file) => [file, file]
              )
            ),
            out,
          },
          dir
        );
      } catch (error) {
        return (error as Error).message;
      }
      return treeOf(join(dir, out));
    };
    for (const [name, tests] of Object.entries({
      plain: ["web/a.test.ts"],
      owner: ["web/cases/two.test.ts", "web/x.test.ts"],
    })) {
      const group = unitShard(dir, unwalked, tests, `out/${name}-group`);
      expect(typeof group).toBe("object");
      expect(alone(tests, `out/${name}-alone`)).toEqual(group);
      expectCopiesOfSources(dir, `out/${name}-alone`);
    }
    const refused = unitShard(dir, unwalked, ["web/stray.test.ts"], "out/stray-group");
    expect(refused).toContain("web/stray.ts: declare its filesystem or process inputs");
    expect(alone(["web/stray.test.ts"], "out/stray-alone")).toBe(refused);
  });
});

const BARE: UnitConfig = { roots: [], workspaces: {}, unit_reads: {}, dynamic_readers: [] };

// A unit fixture whose index is written in one root and whose shard walks in another, as the index
// action and a shard's action do in two sandboxes. The shard's root holds the shared files, its tests
// over them, and copies of the index and sources files where unitShard reads them.
function writeTwoRoots(
  indexRoot: string,
  shardRoot: string,
  files: Readonly<Record<string, string>>,
  tests: Readonly<Record<string, string>>,
  unit: UnitConfig
): UnitIndex {
  writeFiles(indexRoot, files);
  mkdirSync(join(indexRoot, "out"), { recursive: true });
  writeUnitIndex(
    {
      directory: "packages/fixture",
      files: Object.fromEntries(Object.keys(files).map((name) => [name, name])),
      unit,
      index: "out/unit.json",
      sources: "out/unit.sources.json",
    },
    indexRoot
  );
  writeFiles(shardRoot, files);
  writeFiles(
    shardRoot,
    Object.fromEntries(
      Object.entries(tests).map(([name, text]) => [`packages/fixture/${name}`, text])
    )
  );
  mkdirSync(join(shardRoot, "out"), { recursive: true });
  for (const name of ["out/unit.json", "out/unit.sources.json"])
    copyFileSync(join(indexRoot, name), join(shardRoot, name));
  return JSON.parse(readFileSync(join(shardRoot, "out/unit.json"), "utf8")) as UnitIndex;
}

// A shard's directory, or its build's error, from the shared index, after checking that the shard's
// own walk writes the same. The shared walk writes `out` and the shard's own walk `${out}-own`.
function bothWalks(root: string, tests: readonly string[], out: string) {
  const shared = unitShard(root, "out/unit.json", tests, out);
  const own = unitShard(root, unwalkedIndex(root), tests, `${out}-own`);
  expect(shared).toEqual(own);
  return shared;
}

describe("writeUnitGroup with an index written in another root", () => {
  test("checks a module's reads by path in the shard's own root", () => {
    const dir = scratch();
    try {
      // web/peer.ts reads a file through the directory above its root, back in a root named a.
      const files = {
        "packages/fixture/web/peer.ts": `import { existsSync } from "node:fs";
export const here = () =>
  existsSync(new URL("../../../../a/packages/fixture/web/data.txt", import.meta.url));
`,
        "packages/fixture/web/data.txt": "data\n",
      };
      const tests = { "web/peer.test.ts": 'import "./peer";\n' };
      const unit = { ...BARE, unit_reads: { "web/peer.ts": [] } };
      // In the index's root c the read leaves the root. In the shard's root a it is a file of the
      // root that web/peer.ts does not declare, and the shard fails.
      const index = writeTwoRoots(join(dir, "c"), join(dir, "a"), files, tests, unit);
      expect(index.modules["packages/fixture/web/peer.ts"]).toBeDefined();
      const inA = bothWalks(join(dir, "a"), ["web/peer.test.ts"], "out/peer");
      expect(inA).toContain(
        "web/peer.ts: packages/fixture/web/data.txt is not among its declared reads or imports"
      );
      // In the index's root a the read is a file of the root. In the shard's root b it leaves the
      // root, and the check skips it.
      writeTwoRoots(join(dir, "a"), join(dir, "b"), files, tests, unit);
      const inB = bothWalks(join(dir, "b"), ["web/peer.test.ts"], "out/peer");
      expect(typeof inB).toBe("object");
      expect(Object.keys(inB)).toContain("packages/fixture/web/peer.ts");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("walks a module itself when its walk asked about a name above the index's root", () => {
    const dir = scratch();
    try {
      const shard = join(dir, "shard");
      // web/abs.ts imports a file of the shard's root by its absolute path, web/far.ts lists a
      // directory of the shard's root by its absolute path, and web/near.ts imports a file of the
      // shard's root that its declared reads name by its absolute path. In the index's root all three
      // are names above the root, and the walk finds nothing there.
      const files = {
        "packages/fixture/web/abs.ts": `import ${JSON.stringify(join(shard, "packages/fixture/web/payload.ts"))};\n`,
        "packages/fixture/web/payload.ts": "export const payload = 1;\n",
        "packages/fixture/web/far.ts": `export const load = (name: string) => import(\`./far/\${name}\`);\n`,
        "packages/fixture/web/far/item.ts": 'import "../far-dep";\n',
        "packages/fixture/web/far-dep.ts": "export const dep = 1;\n",
        "packages/fixture/web/near.ts": `export const load = (name: string) => import(\`./\${name}\`);\n`,
        "packages/fixture/web/near-item.ts": 'import "./near-dep";\n',
        "packages/fixture/web/near-dep.ts": "export const dep = 1;\n",
        "packages/fixture/web/deep.ts": "export const deep = 1;\n",
        // Above its root, the walk of web/node.ts asks only for package.json files, and the walk of
        // web/react.ts also asks for names in node_modules directories: no root holds either name.
        "packages/fixture/web/node.ts": 'import "node:path";\n',
        "packages/fixture/web/react.ts": 'import "react";\n',
      };
      const tests = {
        "web/abs.test.ts":
          'import "./abs";\nimport "./far";\nimport "./near";\nimport "./node";\nimport "./react";\n',
      };
      const unit = {
        ...BARE,
        unit_reads: {
          "web/far.ts": [`${join(shard, "packages/fixture/web/far")}/`, "web/deep.ts"],
          "web/near.ts": [join(shard, "packages/fixture/web/near-item.ts"), "web/deep.ts"],
        },
        dynamic_readers: ["web/far.ts", "web/near.ts"],
      };
      const index = writeTwoRoots(join(dir, "index"), shard, files, tests, unit);
      const walked = bothWalks(shard, ["web/abs.test.ts"], "out/abs");
      expect(typeof walked).toBe("object");
      expect(Object.keys(walked)).toContain("packages/fixture/web/payload.ts");
      expect(Object.keys(walked)).toContain("packages/fixture/web/far-dep.ts");
      expect(Object.keys(walked)).toContain("packages/fixture/web/near-dep.ts");
      const indexed = Object.keys(index.modules);
      expect(indexed).not.toContain("packages/fixture/web/abs.ts");
      expect(indexed).not.toContain("packages/fixture/web/far.ts");
      expect(indexed).not.toContain("packages/fixture/web/near.ts");
      expect(indexed).toContain("packages/fixture/web/node.ts");
      expect(indexed).toContain("packages/fixture/web/react.ts");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("walks a module itself when it imports a file of the index's root by its absolute path", () => {
    const dir = scratch();
    try {
      const indexRoot = join(dir, "index");
      // web/abs.ts imports a file of the index's root by its absolute path. In the index's root the
      // walk finds that file and asks about no name above the root. In the shard's root no file has
      // that path, so the shard's walk, as main's walk of the shard, imports nothing there.
      const files = {
        "packages/fixture/web/abs.ts": `import ${JSON.stringify(join(indexRoot, "packages/fixture/web/payload.ts"))};\n`,
        "packages/fixture/web/payload.ts": "export const payload = 1;\n",
      };
      const tests = { "web/abs.test.ts": 'import "./abs";\n' };
      const index = writeTwoRoots(indexRoot, join(dir, "shard"), files, tests, BARE);
      const walked = bothWalks(join(dir, "shard"), ["web/abs.test.ts"], "out/abs");
      expect(walked).toEqual({
        "packages/fixture/web/abs.test.ts": tests["web/abs.test.ts"],
        "packages/fixture/web/abs.ts": files["packages/fixture/web/abs.ts"],
      });
      expect(Object.keys(index.modules)).not.toContain("packages/fixture/web/abs.ts");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("walks a module itself when a relative path leaves its root and names the index's root", () => {
    const dir = scratch();
    try {
      const shard = join(dir, "shard");
      // web/climb.ts imports a file through the directory above its root and the index's root by
      // name. In the index's root the walk finds that file and asks about no name above the root. In
      // the shard's root no file has that path, so the shard's walk fails, as main's walk does.
      const specifier = "../../../../index/packages/fixture/web/payload.ts";
      const files = {
        "packages/fixture/web/climb.ts": `import ${JSON.stringify(specifier)};\n`,
        "packages/fixture/web/payload.ts": "export const payload = 1;\n",
      };
      const tests = { "web/climb.test.ts": 'import "./climb";\n' };
      const index = writeTwoRoots(join(dir, "index"), shard, files, tests, BARE);
      const walked = bothWalks(shard, ["web/climb.test.ts"], "out/climb");
      expect(walked).toBe(
        `${join(shard, "packages/fixture/web/climb.ts")}: TypeScript resolves no module for ${specifier}`
      );
      expect(Object.keys(index.modules)).not.toContain("packages/fixture/web/climb.ts");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("walks every module itself when a root is under a node_modules directory", () => {
    const dir = scratch();
    try {
      // Under a node_modules directory TypeScript takes ./payload for a package's file and resolves
      // nothing, and the walk takes web/payload.mjs, the file of that name, for web/payload.ts.
      const files = {
        "packages/fixture/web/helper.ts": 'import "./payload";\n',
        "packages/fixture/web/payload.ts": "export const payload = 1;\n",
        "packages/fixture/web/payload.mjs": "export const payload = 2;\n",
      };
      const tests = { "web/helper.test.ts": 'import "./helper.ts";\n' };
      const inModules = writeTwoRoots(
        join(dir, "node_modules/index"),
        join(dir, "shard"),
        files,
        tests,
        BARE
      );
      const plain = bothWalks(join(dir, "shard"), ["web/helper.test.ts"], "out/helper");
      expect(Object.keys(plain)).toContain("packages/fixture/web/payload.ts");
      expect(Object.keys(plain)).not.toContain("packages/fixture/web/payload.mjs");
      expect(inModules.modules).toEqual({});
      const index = writeTwoRoots(
        join(dir, "index"),
        join(dir, "node_modules/shard"),
        files,
        tests,
        BARE
      );
      expect(index.modules["packages/fixture/web/helper.ts"]?.direct).toEqual([
        "packages/fixture/web/payload.ts",
      ]);
      const under = bothWalks(
        join(dir, "node_modules/shard"),
        ["web/helper.test.ts"],
        "out/helper"
      );
      expect(Object.keys(under)).toContain("packages/fixture/web/payload.mjs");
      expect(Object.keys(under)).not.toContain("packages/fixture/web/payload.ts");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("takes a shard's test for the shared file of the same name", () => {
    const dir = scratch();
    try {
      // The shared web/same.test.ts imports web/helper.ts, and the shard's test of that name imports
      // web/other.ts.
      const files = {
        "packages/fixture/web/same.test.ts": 'import "./helper.ts";\n',
        "packages/fixture/web/helper.ts": "export const helper = 1;\n",
        "packages/fixture/web/other.ts": "export const other = 1;\n",
      };
      const tests = { "web/same.test.ts": 'import "./other.ts";\n' };
      const index = writeTwoRoots(join(dir, "index"), join(dir, "shard"), files, tests, BARE);
      expect(index.modules["packages/fixture/web/same.test.ts"]?.direct).toEqual([
        "packages/fixture/web/helper.ts",
      ]);
      const walked = bothWalks(join(dir, "shard"), ["web/same.test.ts"], "out/same");
      expect(walked).toEqual({
        "packages/fixture/web/same.test.ts": 'import "./other.ts";\n',
        "packages/fixture/web/other.ts": "export const other = 1;\n",
      });
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("takes __proto__ and constructor for names of files, not of every object's properties", () => {
    const dir = scratch();
    try {
      // A file named __proto__ at the workspace root, which web/proto.ts imports, and no file named
      // constructor, which web/ctor.ts imports.
      const files = {
        ["__proto__"]: "payload\n",
        "packages/fixture/web/proto.ts": 'import "../../../__proto__";\n',
        "packages/fixture/web/ctor.ts": 'import "../../../constructor";\n',
      };
      const tests = {
        "web/proto.test.ts": 'import "./proto";\n',
        "web/ctor.test.ts": 'import "./ctor";\n',
      };
      writeTwoRoots(join(dir, "index"), join(dir, "shard"), files, tests, BARE);
      const proto = bothWalks(join(dir, "shard"), ["web/proto.test.ts"], "out/proto");
      expect(typeof proto).toBe("object");
      expect(Object.keys(proto)).toContain("__proto__");
      expect(readFileSync(join(dir, "shard/out/proto/__proto__"), "utf8")).toBe("payload\n");
      const ctor = bothWalks(join(dir, "shard"), ["web/ctor.test.ts"], "out/ctor");
      expect(ctor).toContain("TypeScript resolves no module for ../../../constructor");
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });

  test("walks files named constructor and __proto__ in the package's directory as any other file", () => {
    const dir = scratch();
    try {
      // A test imports three files of the package's directory: two named as properties of every
      // object, which web/test-reads.bzl declares nothing for, and one named plain.
      const files = {
        "packages/fixture/constructor": "constructor\n",
        "packages/fixture/__proto__": "proto\n",
        "packages/fixture/plain": "plain\n",
      };
      const source = 'import "../constructor";\nimport "../__proto__";\nimport "../plain";\n';
      const tests = { "web/names.test.ts": source };
      writeTwoRoots(join(dir, "index"), join(dir, "shard"), files, tests, BARE);
      const walked = bothWalks(join(dir, "shard"), ["web/names.test.ts"], "out/names");
      expect(walked).toEqual({ ...files, "packages/fixture/web/names.test.ts": source });
    } finally {
      rmSync(dir, { recursive: true, force: true });
    }
  });
});
