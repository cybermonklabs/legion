/** The one recursive walk that the browser suite's source scans read their files with, and the
 *  walk of the web unit tests that read the files `bun test` collects. A new scan of the suite's
 *  own files calls `sourceFiles` here rather than writing a walk of its own. It stands under
 *  web/src/__tests__ because the unit tests' program cannot import a file of e2e/, and the e2e
 *  program can import this one.
 *
 * The scans differ in which directories they go down and which names they keep, and in nothing
 * else, so each passes its own pair of predicates and the walk itself is written once here. It
 * is a module of its own rather than a function one scan exports, because no scan should have
 * to import another: a scan that reads only the file system stays pure over its arguments, so
 * any process may call it, and a scan that builds a `ts.Program` loads TypeScript, which the
 * others need not load.
 *
 * This module reads directories and nothing else: no environment, no network and no server.
 */
import { readdirSync } from "node:fs";
import { join } from "node:path";

/** The names `bun test <directory>` collects as test files: a name that ends `.test`, `_test`,
 *  `.spec` or `_spec` and then one of the extensions `ts`, `tsx`, `js`, `jsx`, `mjs`, `cjs`, `mts`
 *  and `cts`, in any case.
 *
 *  Measured with bun 1.4.4 on 2026-11-12: a scratch directory held one trivial row per name, and
 *  `bun test <directory> --reporter=junit` listed the files that ran. All 32 of those four
 *  endings crossed with those eight extensions ran; so did `m.TEST.ts`, `m.Test.ts`,
 *  `m.SPEC.ts`, `m_TEST.ts`, `m.Spec.Ts` and `m.test.TS`, and `.test.ts` and `_test.ts`, whose
 *  name is the token alone. None of `m.fixture.ts`, `test.ts`, `spec.ts`, `xtest.ts`,
 *  `m20test.ts`, `m.tests.ts`, `m.specs.ts`, `m-test.ts`, `m.testx.ts`, `test.m.ts`,
 *  `spec_m.ts`, `m.test.foo.ts`, `m.test.d.ts`, `m.test.ts.bak`, `m.test`, `m.test.json` or
 *  `m.test.mtsx` ran. */
export const collectedTestFile = /[._](?:test|spec)\.(?:ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i;

/** Whether `bun test <directory>` goes down a directory of this name. The measurement of
 *  `collectedTestFile` ran a `*.test.ts` in `fixtures/`, `sub/deeper/`, `dist/`, `build/` and
 *  `__snapshots__/`, and none in `node_modules/`, `.git/` or `.hidden/`. */
export function collectedDirectory(name: string): boolean {
  return name !== "node_modules" && !name.startsWith(".");
}

/** What one walk keeps, each question asked of an entry's own name rather than of its path. */
export type FileFilter = {
  /** Whether the walk goes down a directory of this name. */
  readonly directory: (name: string) => boolean;
  /** Whether a file of this name is one of the caller's. */
  readonly file: (name: string) => boolean;
};

/** Every file under `directory` that `filter` keeps, relative to it, `/`-joined whatever this
 *  platform's separator is, and sorted. `readdirSync` is called on `directory` and on every
 *  directory below it the filter goes down, so one that cannot be read throws here rather than
 *  coming back as a short list. */
export function sourceFiles(directory: string, filter: FileFilter): string[] {
  const files: string[] = [];
  const walk = (relative: string): void => {
    for (const entry of readdirSync(join(directory, relative), { withFileTypes: true })) {
      const path = relative === "" ? entry.name : `${relative}/${entry.name}`;
      if (entry.isDirectory()) {
        if (filter.directory(entry.name)) walk(path);
      } else if (entry.isFile() && filter.file(entry.name)) {
        files.push(path);
      }
    }
  };
  walk("");
  return files.sort();
}
