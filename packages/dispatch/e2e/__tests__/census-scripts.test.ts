/** The `scripts` census group (`web/scripts/census/groups/scripts.ts`), run over repositories this
 *  file writes. It must credit a `bun run` invocation in a placed shell script that starts at the
 *  repository root and runs `cd` into its package before calling `bun run <name>`, and it must
 *  return on a command whose words hold a form feed, a vertical tab, a no-break space or a
 *  byte-order mark.
 *
 *  It must place a script loaded through transitive runtime imports of shared test support,
 *  including a cycle. A constructed URL can place a script, but must not cause traversal of an
 *  unimported support module. Type-only bindings and arbitrary literals in support modules, support
 *  outside the test directories and unreachable support modules must not place scripts. Run with
 *  `--paths`, it must report only the scripts under the prefixes and still place one through those
 *  support imports, or through a literal that spells its path with escapes.
 *
 *  It must take a test target of a package's BUILD.bazel as a CI step, a `manual` one as none,
 *  and refuse a target whose command it cannot read. It must read a shell script's own directory,
 *  `$(dirname "${BASH_SOURCE[0]}")` before the script's first `cd`, as a path from the repository
 *  root, and as nothing after that `cd`. Run by the census runner over this repository, it must
 *  give each file of the runner's `groups/` the runner as a place, which the runner's loader line
 *  gives.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readdirSync, writeFileSync } from "node:fs";
import { delimiter, dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { bunCacheOff } from "@legion/test-fixtures/bun-child-environment";
import { hostTool, skipWithout } from "@legion/test-fixtures/host-tools";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { versionControlEnvironment } from "@legion/test-fixtures/version-control-environment";

import { rowLimit, runBounded } from "./bounded-subprocess";

const dispatchPackage = fileURLToPath(new URL("../..", import.meta.url));
const groupFile = fileURLToPath(
  new URL("../../web/scripts/census/groups/scripts.ts", import.meta.url)
);
const runnerFile = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const groupsDirectory = fileURLToPath(new URL("../../web/scripts/census/groups", import.meta.url));
const scratch = temporaryDirectories("census-scripts");
// The programs themselves, never a mise shim, which fails under the rows' own homes: git for the
// fixtures and, first on the children's PATH, for the group's own `git ls-files`, and this Bun.
const git = hostTool("git") as string;
const withoutGit = skipWithout("git");
const bun = process.execPath;

/** The environment of every child a row starts: a home of the row's own with no git configuration
 *  in it (`versionControlEnvironment`), no Bun transpiler cache written into that home
 *  (`bunCacheOff`), and this process's `PATH` behind git's own directory. Call it from a row, so
 *  `scratch` removes the home after that row. */
function rowEnvironment(): Record<string, string> {
  return {
    ...versionControlEnvironment(scratch("home")),
    ...bunCacheOff,
    PATH: [dirname(git), process.env.PATH ?? ""].join(delimiter),
  };
}

/** A git repository in a directory of the row's own that holds `files`, each of them added. It
 *  waits for two short children, run with `env`: `git init` and `git add -A`. */
async function fixtureRepository(
  files: Record<string, string>,
  env: Record<string, string>
): Promise<string> {
  const repo = scratch();
  for (const [relative, content] of Object.entries(files)) {
    const target = join(repo, relative);
    mkdirSync(dirname(target), { recursive: true });
    writeFileSync(target, content);
  }
  for (const argv of [
    [git, "init", "-q"],
    [git, "add", "-A"],
  ]) {
    const { code, named, stderr } = await runBounded({
      argv,
      bound: "short",
      cwd: repo,
      env,
      from: import.meta.url,
    });
    expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  }
  return repo;
}

/** The hits and the counts of the group over `repo`, with the `--paths` prefixes `paths`, run in a
 *  child of the row's own with `env`. The child takes no git setting of this process and no global
 *  or system git configuration. A lexer that does not move on throws at once, so the child exits
 *  non-zero and the row fails with its stderr, which names where the lexer stopped. The child's
 *  bound is the backstop for any other hang: a loop in this process could not be stopped. It waits
 *  for one short child. */
async function groupRun(
  repo: string,
  env: Record<string, string>,
  paths: readonly string[] = []
): Promise<{ hits: unknown[]; counts: Record<string, number> }> {
  const script =
    `import group from ${JSON.stringify(groupFile)};` +
    `const result = await group.run(${JSON.stringify(repo)}, ` +
    `{ paths: ${JSON.stringify(paths)} });` +
    "console.log(JSON.stringify({ hits: result.hits, counts: result.counts }));";
  const { code, named, stderr, stdout } = await runBounded({
    argv: [bun, "--eval", script],
    bound: "short",
    cwd: dispatchPackage,
    env,
    from: import.meta.url,
  });
  expect(code, `${named} exited ${code}:\n${stderr}`).toBe(0);
  return JSON.parse(stdout.trimEnd().split("\n").at(-1) ?? "");
}

test.skipIf(withoutGit)(
  "a root-invoked shell script that cds into its package places the package script it runs",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({
          scripts: { "root-called": "bun scripts/target.ts" },
        }),
        "packages/dispatch/scripts/target.ts": "export const ok = true;\n",
        "packages/dispatch/e2e/tools/root-caller.sh":
          "#!/usr/bin/env bash\ncd packages/dispatch || exit 2\nbun run root-called\n",
        "packages/dispatch/e2e/README.md":
          "Run from the repository root: `bash packages/dispatch/e2e/tools/root-caller.sh`.\n",
      },
      env
    );

    const result = await groupRun(repo, env);
    expect(result.hits).toEqual([]);
    expect(result.counts).toEqual({ items: 3, placed: 3, unplaced: 0 });
  },
  rowLimit("short", "short", "short")
);

test.skipIf(withoutGit)(
  "the group returns on a form feed, a vertical tab, a no-break space and a byte-order mark in a command",
  async () => {
    // Bash ends a word at none of these characters, so each is part of a word. A lexer that ends
    // a word at one does not move on: it throws at once, naming the index and the character, and
    // the child exits non-zero, which the row reports with its stderr. The child's bound stays
    // the backstop for any other hang.
    const scripts = {
      "no-break": "bun run\u00a0lint",
      "form-feed": "bun run a\fb",
      "vertical-tab": "bun\u000brun lint",
    };
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({ scripts }),
        "packages/dispatch/scripts/odd-blanks.sh": `\ufeff${Object.values(scripts).join("\n")}\n`,
      },
      env
    );

    const { counts } = await groupRun(repo, env);
    // The one file under a `scripts` directory, and the three package scripts.
    expect(counts.items).toBe(1 + Object.keys(scripts).length);
  },
  rowLimit("short", "short", "short")
);

/** A repository whose one CI test reaches `e2e/tools/reached.cjs` through a chain of support
 *  modules, beside scripts that type-only bindings, a literal, a support module outside the test
 *  directories, a constructed URL alone or an unreachable support module name. */
const TRANSITIVE_SUPPORT = {
  "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
  "packages/dispatch/package.json": JSON.stringify({ scripts: {} }),
  "packages/dispatch/e2e/__tests__/entry.test.ts": 'import { fixture } from "./support-entry";\n',
  "packages/dispatch/e2e/__tests__/support-entry.ts": `
export { fixture } from "./support-middle.ts";
import type { TypeOnly } from "./type-only-support";
import { type InlineTypeOnly } from "./inline-type-only-support";
export type { TypeOnly } from "./type-only-support";
export { type InlineTypeOnly } from "./inline-type-only-support";
import { type TypeOnlyScript } from "../tools/type-only.ts";
export { type TypeOnlyScript } from "../tools/type-only.ts";
`,
  "packages/dispatch/e2e/__tests__/support-middle.ts":
    'export const fixture = () => import("./support-leaf");\n',
  "packages/dispatch/e2e/__tests__/support-leaf.ts": `
import "./support-entry";
import "../outside-support";
export const preload = new URL("../tools/reached.cjs", import.meta.url);
export const mention = "../tools/literal-only.cjs";
export const supportPath = new URL("./url-only-support.ts", import.meta.url);
`,
  "packages/dispatch/e2e/__tests__/type-only-support.ts": `
export type TypeOnly = string;
export const preload = new URL("../tools/type-only.ts", import.meta.url);
`,
  "packages/dispatch/e2e/__tests__/inline-type-only-support.ts": `
export type InlineTypeOnly = string;
export const preload = new URL("../tools/inline-type-only.cjs", import.meta.url);
`,
  "packages/dispatch/e2e/__tests__/url-only-support.ts":
    'export const preload = new URL("../tools/url-only.cjs", import.meta.url);\n',
  "packages/dispatch/e2e/__tests__/unreachable-support.ts":
    'export const preload = new URL("../tools/unreachable.cjs", import.meta.url);\n',
  "packages/dispatch/e2e/outside-support.ts":
    'export const preload = new URL("./tools/outside.cjs", import.meta.url);\n',
  "packages/dispatch/e2e/tools/reached.cjs": "module.exports = {};\n",
  "packages/dispatch/e2e/tools/type-only.ts": "export type TypeOnlyScript = string;\n",
  "packages/dispatch/e2e/tools/inline-type-only.cjs": "module.exports = {};\n",
  "packages/dispatch/e2e/tools/literal-only.cjs": "module.exports = {};\n",
  "packages/dispatch/e2e/tools/outside.cjs": "module.exports = {};\n",
  "packages/dispatch/e2e/tools/url-only.cjs": "module.exports = {};\n",
  "packages/dispatch/e2e/tools/unreachable.cjs": "module.exports = {};\n",
};

test.skipIf(withoutGit)(
  "a CI test places only scripts loaded by its transitive runtime support imports",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(TRANSITIVE_SUPPORT, env);

    const result = await groupRun(repo, env);
    expect(result.hits).toEqual(
      [
        "packages/dispatch/e2e/tools/inline-type-only.cjs",
        "packages/dispatch/e2e/tools/literal-only.cjs",
        "packages/dispatch/e2e/tools/outside.cjs",
        "packages/dispatch/e2e/tools/type-only.ts",
        "packages/dispatch/e2e/tools/unreachable.cjs",
        "packages/dispatch/e2e/tools/url-only.cjs",
      ].map((path) => expect.objectContaining({ path }))
    );
    expect(result.counts).toEqual({ items: 7, placed: 1, unplaced: 6 });
  },
  rowLimit("short", "short", "short")
);

// With --paths the group parses, of the tests and support modules, only those whose text names a
// reported script or a support module that loads one, so it must still follow the whole chain.
test.skipIf(withoutGit)(
  "run with --paths, the group places a script through transitive runtime support imports and reports only the scripts under the prefixes",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(TRANSITIVE_SUPPORT, env);

    expect(await groupRun(repo, env, ["packages/dispatch/e2e/tools/reached.cjs"])).toEqual({
      hits: [],
      counts: { items: 1, placed: 1, unplaced: 0 },
    });
    const literal = await groupRun(repo, env, ["packages/dispatch/e2e/tools/literal-only.cjs"]);
    expect(literal.hits).toEqual([
      expect.objectContaining({ path: "packages/dispatch/e2e/tools/literal-only.cjs" }),
    ]);
    expect(literal.counts).toEqual({ items: 1, placed: 0, unplaced: 1 });
  },
  rowLimit("short", "short", "short", "short")
);

// A literal may spell a path with escapes, and the parse reads the path they spell, so a run with
// --paths must read a text with its escapes decoded to find the files that can place a script.
test.skipIf(withoutGit)(
  "run with --paths, the group places a script whose path a literal spells with escapes",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/e2e/__tests__/entry.test.ts":
          'import "./support";\nexport const direct = "../tools/\\u{64}irect.cjs";\n',
        "packages/dispatch/e2e/__tests__/support.ts":
          'export const preload = new URL("../tools/\\x65scaped.cjs", import.meta.url);\n',
        "packages/dispatch/e2e/tools/direct.cjs": "module.exports = {};\n",
        "packages/dispatch/e2e/tools/escaped.cjs": "module.exports = {};\n",
      },
      env
    );

    const placed = { hits: [], counts: { items: 2, placed: 2, unplaced: 0 } };
    expect(await groupRun(repo, env)).toEqual(placed);
    expect(await groupRun(repo, env, ["packages/dispatch/e2e/tools/"])).toEqual(placed);
  },
  rowLimit("short", "short", "short", "short")
);

// The Bazel form's CI steps: each test target of the two packages' BUILD.bazel files runs its
// command from its directory, the default `bun run <name>` of `bun_script_test` among them, and
// the group follows a shell script a target runs as it follows one a workflow step runs. A target
// tagged `manual` runs in no job, so it places nothing.
test.skipIf(withoutGit)(
  "a test target of a package's BUILD.bazel places what its command runs, and a manual one places nothing",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "docs/testing.md": "",
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({
          scripts: { typecheck: "bunx tsc -b", "check:sizes": "bun scripts/sizes.ts" },
        }),
        "packages/dispatch/scripts/build.sh": "#!/usr/bin/env bash\nbun run check:sizes\n",
        "packages/dispatch/scripts/sizes.ts": "export const ok = true;\n",
        "packages/dispatch/scripts/manual.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/BUILD.bazel": [
          'load("//bazel/bun:defs.bzl", "bun_script_test")',
          "",
          'bun_script_test(\n    name = "typecheck",\n    data = glob(["**"]),\n)',
          'bun_script_test(\n    name = "build",\n    command = ["bash", "scripts/build.sh"],\n)',
          'bun_script_test(\n    name = "manual",\n    command = ["bash", "scripts/manual.sh"],\n    tags = ["manual"],\n)',
          "",
        ].join("\n"),
      },
      env
    );

    const result = await groupRun(repo, env);
    expect(result.hits).toEqual([
      {
        path: "packages/dispatch/scripts/manual.sh",
        detail:
          "has no place: no CI step or test target runs it, no item with a place runs it, no test names it, and no guide of its package names its command",
      },
    ]);
    expect(result.counts).toEqual({ items: 5, placed: 4, unplaced: 1 });
  },
  rowLimit("short", "short", "short")
);

// A self-test that was a target's `before` hook is placed by no step: the group reads a target's
// command alone, never its `before`, so a script run only from a `before` string is reported
// unplaced. The fix for that is a target of its own whose command runs the self-test, from the
// root (directory = ".") where the self-test, like packages/dispatch/scripts/check-clones-ci.test.sh,
// finds the wrapper it exercises by a path from the root. This checks both halves: a self-test run
// by such a command is placed, and the same self-test behind a `before` instead is not.
test.skipIf(withoutGit)(
  "a self-test run by a root-directory command is placed, and one run only by a before hook is not",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/scripts/wrapper.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/scripts/wrapper.test.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/scripts/before-only.test.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/BUILD.bazel": [
          'load("//bazel/bun:defs.bzl", "bun_script_test")',
          "",
          'bun_script_test(\n    name = "wrapper_test",\n    command = ["bash", "packages/dispatch/scripts/wrapper.test.sh"],\n    directory = ".",\n)',
          'bun_script_test(\n    name = "wrapper",\n    before = "bash packages/dispatch/scripts/before-only.test.sh",\n    command = ["bash", "scripts/wrapper.sh"],\n)',
          "",
        ].join("\n"),
      },
      env
    );

    const result = await groupRun(repo, env);
    expect(result.hits).toEqual([
      {
        path: "packages/dispatch/scripts/before-only.test.sh",
        detail:
          "has no place: no CI step or test target runs it, no item with a place runs it, no test names it, and no guide of its package names its command",
      },
    ]);
    expect(result.counts).toEqual({ items: 3, placed: 2, unplaced: 1 });
  },
  rowLimit("short", "short", "short")
);

// A shell script's own directory, `$(dirname "${BASH_SOURCE[0]}")` at the start of a word, is the
// one value the group evaluates: before the script's first `cd` it is the script's directory from
// the repository root, whatever directory the script was started in. After a `cd` it names nothing,
// since a relative BASH_SOURCE then names a path from the directory the shell left. The wrapper has
// the shape of scripts/check-clones-ci.sh, which the check_clones target runs: it moves to the root
// from its own directory, then into its package, and runs the package script there.
test.skipIf(withoutGit)(
  "a script's own directory before its first cd names paths from the repository root, and after it nothing",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({
          scripts: { "check:copies": "bun web/scripts/copy-gate.ts" },
        }),
        "packages/dispatch/web/scripts/copy-gate.ts": "export const ok = true;\n",
        "packages/dispatch/scripts/prepare.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/scripts/moved.sh": "#!/usr/bin/env bash\nexit 0\n",
        "packages/dispatch/scripts/check-copies-ci.sh": [
          "#!/usr/bin/env bash",
          "set -euo pipefail",
          // biome-ignore-start lint/suspicious/noTemplateCurlyInString: bash's own expansion of the script's path.
          'bash "$(dirname -- "${BASH_SOURCE[0]}")/prepare.sh"',
          'cd "$(dirname "${BASH_SOURCE[0]}")/../../.."',
          'bash "$(dirname "${BASH_SOURCE[0]}")/moved.sh"',
          // biome-ignore-end lint/suspicious/noTemplateCurlyInString: bash's expansions end here.
          "cd packages/dispatch",
          'exec bun run check:copies --base "$BASE"',
          "",
        ].join("\n"),
        "packages/dispatch/BUILD.bazel":
          'bun_script_test(\n    name = "check_copies",\n    command = ["bash", "scripts/check-copies-ci.sh"],\n)\n',
      },
      env
    );

    const result = await groupRun(repo, env);
    expect(result.hits).toEqual([
      expect.objectContaining({ path: "packages/dispatch/scripts/moved.sh" }),
    ]);
    expect(result.counts).toEqual({ items: 5, placed: 4, unplaced: 1 });
  },
  rowLimit("short", "short", "short")
);

// The group reads a target's command from literals alone, so a target whose command is written
// any other way fails the census as UNKNOWN rather than leaving a step out.
test.skipIf(withoutGit)(
  "a target whose command the group cannot read makes the census UNKNOWN",
  async () => {
    const env = rowEnvironment();
    const repo = await fixtureRepository(
      {
        "docs/testing.md": "",
        "packages/proof-editor/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/package.json": JSON.stringify({ scripts: {} }),
        "packages/dispatch/BUILD.bazel":
          'bun_script_test(\n    name = "build",\n    command = _BUILD + ["--manifest"],\n)\n',
      },
      env
    );
    const { code, stdout } = await runBounded({
      argv: [bun, runnerFile, "--group", "scripts"],
      bound: "short",
      cwd: repo,
      env,
      from: import.meta.url,
    });
    expect({ code, lines: stdout.trimEnd().split("\n") }).toEqual({
      code: 1,
      lines: [
        "group scripts",
        'UNKNOWN: group scripts: the Bazel targets cannot be read: packages/dispatch/BUILD.bazel: bun_script_test\'s command is no literal: _BUILD + ["--manifest"]',
      ],
    });
  },
  rowLimit("short", "short", "short")
);

// The runner lists its groups by `readdirSync(join(import.meta.dir, "groups"))` and imports each,
// so the group gives each file of that directory the runner as a place of kind 2. The runner runs
// from this package of this repository, as `bun run census:structure` runs it; its exit status is
// not read, since any item it reports with no place fails it. `--paths` names that directory, so
// the group parses only the tests and support modules that can place its files, not every test.
test.skipIf(withoutGit)(
  "run by the census runner over this repository, the group gives each file of web/scripts/census/groups/ the place kind 2 of the runner",
  async () => {
    const runnerPlace = "kind 2: packages/dispatch/web/scripts/census/census.ts";
    const { code, named, stderr, stdout } = await runBounded({
      argv: [
        bun,
        runnerFile,
        "--group",
        "scripts",
        "--paths",
        "packages/dispatch/web/scripts/census/groups/",
      ],
      bound: "short",
      cwd: dispatchPackage,
      env: rowEnvironment(),
      from: import.meta.url,
    });
    const lines = stdout.split("\n");
    // The line the group prints for each file, `<path>: <place>; <place>...`, where it holds no
    // such place, or where the group printed no line for the file.
    const unplaced = readdirSync(groupsDirectory)
      .sort()
      .flatMap((file) => {
        const item = `packages/dispatch/web/scripts/census/groups/${file}`;
        const line = lines.find((candidate) => candidate.startsWith(`${item}: `));
        if (line === undefined) return [`${item}: no line`];
        const places = line.slice(item.length + 2).split("; ");
        return places.includes(runnerPlace) ? [] : [line];
      });
    expect(unplaced, `${named} exited ${code}:\n${stdout}\n${stderr}`).toEqual([]);
  },
  rowLimit("short")
);
