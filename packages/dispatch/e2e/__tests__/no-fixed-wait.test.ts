/** Job: bun test runs each row and cannot say which spellings of a fixed wait Biome's GritQL
 *  plugin finds, so these rows hand the pinned Biome planted waits and hold each diagnostic.
 *
 *  The rows W-1 to W-45 hold the plugin `biome/no-fixed-wait.grit` run through its config
 *  `biome/fixed-waits.json`: each spelling of a fixed wait it finds, each timer it leaves alone,
 *  and which files the census hands it. W-30 and W-32 hold a timer whose callback is the resolve
 *  of a whole `Promise.withResolvers` and `window.setTimeout` of such a resolve, and W-31 holds
 *  that a resolver is a name a declaration binds in a scope around the call, not any name of the
 *  file. W-33 to W-45 hold the optional calls of `waitForTimeout`, `globalThis.Bun`, and the
 *  waits imported from `"bun"` and `scheduler.wait` of `node:timers/promises` under each import
 *  form (W-44 and W-45: names in braces after a default import), and the calls that are no
 *  wait: `scheduler.yield()`, a `sleep` of another module and `Bun.spawn`.
 *
 *  THE FIXTURES. Each planted input is a case of `fixtures/census/no-fixed-wait.txt`, read by
 *  `census-cases.ts`, because no census rule reads a `.txt` file: a wait planted in this file's
 *  code would be a wait of the census's own tests. A case's path is from the repository root.
 *  Each row writes its cases under their paths into a `mkdtemp` directory, runs Biome there with
 *  `lintWithPlugin` (the census's own command: the plugin's config, the paths as arguments and
 *  `--reporter=json`), and holds the category, the message, the file and the lines of each
 *  diagnostic. The rows that need the census's populations (W-22, W-25, W-29) make the directory
 *  a git work tree and read it as the census does.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync } from "node:fs";
import { dirname, join, resolve } from "node:path";
import { hostTool } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { filesForRule, readWorkingTreePopulations } from "../tools/census/files";
import { type CensusFile, compareCodeUnit } from "../tools/census/rule";
import { lintWithPlugin, pluginConfig, rule } from "../tools/census/rules/fixed-waits";
import { type Case, casesOf as fixtureCases, writeFiles } from "./census-cases";

const repositoryRoot = resolve(import.meta.dir, "..", "..", "..", "..");
const gitBin = hostTool("git") ?? "git";
const makeDirectory = temporaryDirectories("no-fixed-wait");

const cases = fixtureCases("no-fixed-wait.txt");

function casesOf(row: string): readonly Case[] {
  const planted = cases.filter((input) => input.row === row);
  if (planted.length === 0) throw new Error(`no-fixed-wait.txt holds no case of ${row}`);
  return planted;
}

/** One diagnostic as a row holds it: the file, the first and the last line of its span. */
type Seen = { readonly file: string; readonly start: number; readonly end: number };

type Reported = {
  readonly category: string;
  readonly message: string;
  readonly location: {
    readonly path: string;
    readonly start: { readonly line: number };
    readonly end: { readonly line: number };
  };
};

/** The diagnostics the pinned Biome reports over `files`, planted in a directory of their own;
 *  each is the plugin's, by its category and its message. */
function diagnosticsOf(files: readonly CensusFile[]): Seen[] {
  const root = makeDirectory("biome");
  writeFiles(root, Object.fromEntries(files.map((file) => [file.path, file.text])));
  const run = lintWithPlugin(
    root,
    files.map((file) => file.path)
  );
  expect([0, 1]).toContain(run.exitCode);
  const report = JSON.parse(run.stdout) as {
    readonly summary: { readonly changed: number; readonly unchanged: number };
    readonly diagnostics: readonly Reported[];
  };
  expect(report.summary.changed + report.summary.unchanged).toBe(files.length);
  return report.diagnostics
    .map((diagnostic) => {
      expect(diagnostic.category).toBe("plugin");
      expect(diagnostic.message).toStartWith("no-fixed-wait: ");
      return {
        file: diagnostic.location.path,
        start: diagnostic.location.start.line,
        end: diagnostic.location.end.line,
      };
    })
    .sort((a, b) => compareCodeUnit(a.file, b.file) || a.start - b.start);
}

/** The spans one case gives, each as the lines it starts and ends on. */
type Spans = readonly (readonly [start: number, end: number])[];

const none: Spans = [];

function on(start: number, end = start): Spans {
  return [[start, end]];
}

type Row = {
  readonly id: string;
  readonly what: string;
  /** The spans of each case of the row, in the order the fixture writes them. */
  readonly spans: readonly Spans[];
};

const rows: readonly Row[] = [
  { id: "W-1", what: "a page's waitForTimeout is one wait", spans: [on(4)] },
  { id: "W-2", what: "waitForTimeout on another receiver is one wait", spans: [on(2)] },
  { id: "W-3", what: "a bare waitForTimeout destructured from the page is one", spans: [on(3)] },
  { id: "W-4", what: "waitForTimeout called as a computed member is one", spans: [on(2)] },
  { id: "W-5", what: "Bun.sleep in a harness test is one", spans: [on(4)] },
  { id: "W-6", what: "Bun.sleepSync is one", spans: [on(2)] },
  {
    id: "W-7",
    what: "timers/promises' setTimeout imported as sleep is one, on the call",
    spans: [on(4)],
  },
  { id: "W-8", what: "timers/promises' setTimeout under its own name is one", spans: [on(4)] },
  { id: "W-9", what: "setTimeout of a namespace import of timers/promises is one", spans: [on(4)] },
  { id: "W-10", what: "setTimeout of a default import of timers/promises is one", spans: [on(4)] },
  { id: "W-11", what: "a new Promise around setTimeout in a web test is one", spans: [on(4)] },
  {
    id: "W-12",
    what: "a generic new Promise whose block body calls setTimeout is one",
    spans: [on(4)],
  },
  {
    id: "W-13",
    what: "a new Promise whose timer resolves through a callback is one",
    spans: [on(4)],
  },
  {
    id: "W-14",
    what: "a new Promise over three lines is one, whose span covers the three",
    spans: [on(4, 6)],
  },
  { id: "W-15", what: "a wait in an acceptance driver is one", spans: [on(2)] },
  {
    id: "W-16",
    what: "a wait in a web __tests__ helper and in a web fixture is one each",
    spans: [on(2), on(2)],
  },
  {
    id: "W-16b",
    what: "a wait in web tests named .spec.mts, _test.cts, .Test.TS and _spec.jsx is one each",
    spans: [on(2), on(2), on(2), on(2)],
  },
  { id: "W-17", what: "a timer that does work later is no wait", spans: [none] },
  {
    id: "W-27",
    what: "a timer whose callback is the resolve of Promise.withResolvers is one, on the setTimeout",
    spans: [on(3)],
  },
  {
    id: "W-28",
    what: "the same with the resolver bound under another name is one",
    spans: [on(3)],
  },
  {
    id: "W-30",
    what: "a timer whose callback is the resolve of a whole Promise.withResolvers is one",
    spans: [on(3)],
  },
  {
    id: "W-32",
    what: "window.setTimeout whose callback is a Promise.withResolvers resolve is one",
    spans: [on(5)],
  },
  {
    id: "W-31",
    what: "a parameter named resolve is no resolver, though another function binds one",
    spans: [none],
  },
  { id: "W-18", what: "a timer that bounds a kill and is cleared is no wait", spans: [none] },
  {
    id: "W-19",
    what: "a local function named sleep, with no timers import, is no wait",
    spans: [none],
  },
  { id: "W-20", what: "a wait named in a string and in a comment is no wait", spans: [none] },
  {
    id: "W-21",
    what: "a fake clock's runFor and an SQL pg_sleep string are no wait",
    spans: [none],
  },
  { id: "W-23", what: "a wait in the source a child process is given is no wait", spans: [none] },
  {
    id: "W-26",
    what: "a real wait in an acceptance .mts and in the census's own test is one each",
    spans: [on(2), on(7)],
  },
  {
    id: "W-33",
    what: "optional-chained waitForTimeout on a receiver is one wait",
    spans: [on(2)],
  },
  {
    id: "W-34",
    what: "sleep and sleepSync imported from bun are one wait each",
    spans: [
      [
        [4, 4],
        [5, 5],
      ],
    ],
  },
  {
    id: "W-35",
    what: "scheduler.wait imported from node:timers/promises is one wait",
    spans: [on(4)],
  },
  {
    id: "W-36",
    what: "globalThis.Bun.sleep is one wait",
    spans: [on(2)],
  },
  {
    id: "W-37",
    what: "scheduler.yield of node:timers/promises, named or through a namespace, is no wait",
    spans: [none],
  },
  {
    id: "W-38",
    what: "sleep and sleepSync imported from a module other than bun are no wait",
    spans: [none],
  },
  {
    id: "W-39",
    what: "Bun.spawn, on Bun, on a namespace import of bun and on globalThis.Bun, is no wait",
    spans: [none],
  },
  {
    id: "W-40",
    what: "sleep and sleepSync imported from bun under other names are one wait each, spawn none",
    spans: [
      [
        [5, 5],
        [6, 6],
      ],
    ],
  },
  {
    id: "W-41",
    what: "sleep and sleepSync of a namespace or default import of bun are one each, Bun's once",
    spans: [
      [
        [4, 4],
        [5, 5],
      ],
      on(4),
      on(4),
    ],
  },
  {
    id: "W-42",
    what: "scheduler.wait aliased beside setTimeout, or of a namespace or default import, is one each",
    spans: [
      [
        [4, 4],
        [5, 5],
      ],
      on(4),
      on(4),
    ],
  },
  {
    id: "W-43",
    what: "an optional call or member of waitForTimeout, and globalThis.Bun.sleepSync, are one each",
    spans: [
      [
        [2, 2],
        [3, 3],
        [4, 4],
      ],
      on(2),
    ],
  },
  {
    id: "W-44",
    what: "sleep and sleepSync imported from bun beside a default import are one wait each",
    spans: [
      [
        [4, 4],
        [5, 5],
      ],
    ],
  },
  {
    id: "W-45",
    what: "scheduler.wait and setTimeout beside a default import of timers/promises are one each",
    spans: [
      [
        [4, 4],
        [5, 5],
      ],
    ],
  },
];

for (const row of rows) {
  test(`${row.id}: ${row.what}`, () => {
    const planted = casesOf(row.id);
    expect(planted.length).toBe(row.spans.length);
    const want = planted.flatMap((input, index) =>
      (row.spans[index] ?? []).map(([start, end]) => ({ file: input.path, start, end }))
    );
    expect(diagnosticsOf(planted)).toEqual(
      want.sort((a, b) => compareCodeUnit(a.file, b.file) || a.start - b.start)
    );
  });
}

/** A git work tree holding `files`, untracked, read as the census reads the working tree. */
function censusTree(files: readonly CensusFile[]): { root: string; handed: CensusFile[] } {
  const scratch = makeDirectory("tree");
  const root = join(scratch, "work");
  mkdirSync(root, { recursive: true });
  const env = { PATH: process.env.PATH ?? "", ...versionControlEnvironment(join(scratch, "home")) };
  const init = Bun.spawnSync([gitBin, "init", "-q", root], { env, stdout: "pipe", stderr: "pipe" });
  expect(init.exitCode).toBe(0);
  writeFiles(root, Object.fromEntries(files.map((file) => [file.path, file.text])));
  const handed = filesForRule(readWorkingTreePopulations(root, new Set(rule.reads)), rule.reads);
  return { root, handed };
}

test("W-22: a wait in product code is never handed to Biome, though the plugin would see it", () => {
  const [product] = casesOf("W-22");
  const [webTest] = casesOf("W-11");
  if (product === undefined || webTest === undefined) throw new Error("W-22 needs its cases");
  expect(diagnosticsOf([product])).toEqual([{ file: product.path, start: 2, end: 2 }]);
  const { handed } = censusTree([product, webTest]);
  expect(handed.map((file) => file.path)).toEqual([webTest.path]);
});

test("W-24: the root biome.json does not load the plugin, and the plugin's own config names it", () => {
  type RootConfig = {
    readonly plugins?: readonly string[];
    readonly overrides?: readonly { readonly plugins?: readonly string[] }[];
  };
  const plugin = join(dirname(pluginConfig), "no-fixed-wait.grit");
  // The root config's own `plugins` and each override's, each path read from the repository root,
  // as Biome reads a plugin's path from the directory of the config that names it.
  const loadsPlugin = (config: RootConfig): boolean =>
    [config.plugins ?? [], ...(config.overrides ?? []).map((entry) => entry.plugins ?? [])]
      .flat()
      .some((path) => resolve(repositoryRoot, path) === plugin);
  const root = JSON.parse(readFileSync(join(repositoryRoot, "biome.json"), "utf8")) as RootConfig;
  expect(loadsPlugin(root)).toBe(false);
  // Control: a root config that names the plugin, at its top level or in an override, is caught.
  for (const path of [
    "./packages/dispatch/biome/no-fixed-wait.grit",
    "packages/dispatch/biome/no-fixed-wait.grit",
  ]) {
    expect(loadsPlugin({ ...root, plugins: [...(root.plugins ?? []), path] })).toBe(true);
    expect(
      loadsPlugin({ ...root, overrides: [...(root.overrides ?? []), { plugins: [path] }] })
    ).toBe(true);
  }
  const own = JSON.parse(readFileSync(pluginConfig, "utf8")) as { readonly plugins?: unknown };
  expect(own.plugins).toEqual(["./no-fixed-wait.grit"]);
  expect(readFileSync(plugin, "utf8")).toContain("register_diagnostic");
});

test("W-25: no stylesheet or JSON file reaches Biome, and a malformed code file still fails", async () => {
  const planted = casesOf("W-25");
  const malformed = planted.find((input) => input.path.endsWith("/malformed.ts"));
  const webTest = planted.find((input) => input.path.endsWith("/clean.test.ts"));
  if (malformed === undefined || webTest === undefined) throw new Error("W-25 needs its cases");
  const clean = censusTree(planted.filter((input) => input !== malformed)).handed;
  expect(clean.map((file) => file.path)).toEqual([webTest.path]);
  expect(await rule.find(clean)).toEqual([]);
  const { handed } = censusTree(planted);
  expect(handed.map((file) => file.path).sort()).toEqual([malformed.path, webTest.path].sort());
  expect(() => rule.find(handed)).toThrow(
    `fixed-waits: Biome reported parse at ${malformed.path}:1:`
  );
});

test("W-29: a wait under e2e/__recordings__ is handed to Biome, and is one", () => {
  const [recorded] = casesOf("W-29");
  if (recorded === undefined) throw new Error("W-29 needs its case");
  expect(censusTree([recorded]).handed.map((file) => file.path)).toEqual([recorded.path]);
  expect(diagnosticsOf([recorded])).toEqual([{ file: recorded.path, start: 2, end: 2 }]);
});
