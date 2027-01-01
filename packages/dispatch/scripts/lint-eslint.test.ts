/** The runner `web/scripts/lint-eslint.ts`: the files it lists, its shares, what it does with
 *  ESLint's report and the suppressions file, and the package script that runs it.
 *
 *  Each row that lints builds a tree of its own and runs the runner over it with `--root <tree>`
 *  (`lint-eslint-trees.ts`). `eslint-config.test.ts` holds the rows of the rules the
 *  configuration gives a file.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, realpathSync, renameSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { spawnWithin } from "@legion/test-fixtures/row-clock";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import { LINT_ROOT, lintedFiles, type Shard, shareOf } from "../web/scripts/lint-eslint";
import {
  dispatchPackage,
  eslint,
  lint,
  lintTrees,
  RUN,
  refsRule,
  renderTimeRefWrite,
  switchRule,
  unmatchedSide,
} from "./lint-eslint-trees";

const scratch = temporaryDirectories("lint-eslint");
const lintTree = lintTrees(scratch);

test("the runner prints the count of files ESLint linted and exits 0 on a clean tree", () => {
  const tree = lintTree({
    "packages/dispatch/web/src/clean.ts": "export const clean = 1;\n",
    "packages/dispatch/web/src/features/margin/Clean.tsx":
      "export function Clean() {\n  return <p>clean</p>;\n}\n",
    // None of these is a file the runner lints: two are outside its root, two are no TypeScript.
    "packages/dispatch/e2e/clean-step.ts": "export const step = 1;\n",
    "packages/dispatch/web/scripts/clean-tool.ts": "export const tool = 1;\n",
    "packages/dispatch/web/src/clean.css": "p {\n  margin: 0;\n}\n",
    "packages/dispatch/web/src/clean-asset.js": "export const asset = 1;\n",
  });
  const { code, output } = lint(tree, []);
  expect({ code, counted: output.includes("ESLint checked 2 files.") }, output).toEqual({
    code: 0,
    counted: true,
  });
});

test("the runner prints UNKNOWN and fails where web/src holds no TypeScript file to lint", () => {
  const tree = lintTree({
    "packages/dispatch/web/src/clean.css": "p {\n  margin: 0;\n}\n",
    "packages/dispatch/web/src/clean-asset.js": "export const asset = 1;\n",
  });
  const { code, output } = lint(tree, []);
  expect(
    {
      failed: code !== 0,
      counted: output.includes("ESLint checked 0 files."),
      unknown: output.includes("UNKNOWN"),
    },
    output
  ).toEqual({ failed: true, counted: true, unknown: true });
});

test("a suppressions entry holds its file's breaches, and one that counts more than its file has fails", () => {
  const path = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const files = { [path]: renderTimeRefWrite };

  const held = lint(lintTree(files, { suppressions: { [path]: { [refsRule]: { count: 1 } } } }), [
    path,
  ]);
  expect({ code: held.code, problems: held.problems }, held.output).toEqual({
    code: 0,
    problems: [],
  });

  const surplus = lint(
    lintTree(files, { suppressions: { [path]: { [refsRule]: { count: 2 } } } }),
    [path]
  );
  expect(
    {
      code: surplus.code,
      named: surplus.output.includes("There are suppressions left that do not occur anymore"),
    },
    surplus.output
  ).toEqual({ code: 2, named: true });
});

test("the runner fails an entry for a path that it does not lint, and names the path", () => {
  const linted = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const outsideRoot = "packages/dispatch/web/scripts/useLatest.ts";
  const tree = lintTree(
    { [linted]: renderTimeRefWrite, [outsideRoot]: renderTimeRefWrite },
    {
      suppressions: {
        [linted]: { [refsRule]: { count: 1 } },
        [deleted]: { [refsRule]: { count: 1 } },
        [outsideRoot]: { [refsRule]: { count: 1 } },
      },
    }
  );
  const { code, output } = lint(tree, [linted]);
  const stale = output.split("\n").filter((line) => line.includes("names no file under"));
  expect(
    {
      failed: code !== 0,
      deleted: stale.some((line) => line.includes(deleted)),
      outsideRoot: stale.some((line) => line.includes(outsideRoot)),
      linted: stale.some((line) => line.includes(linted)),
    },
    output
  ).toEqual({ failed: true, deleted: true, outsideRoot: true, linted: false });
});

/** What is wrong with `share` as a split of `files` into `total` shares: each file no share holds,
 *  and each file two shares hold. */
function splitFaults(
  files: readonly string[],
  total: number,
  share: (files: readonly string[], shard: Shard) => string[]
): { missing: string[]; twice: string[] } {
  const held = Array.from({ length: total }, (_, index) => share(files, { index, total })).flat();
  return {
    missing: files.filter((file) => !held.includes(file)),
    twice: files.filter((file) => held.indexOf(file) !== held.lastIndexOf(file)),
  };
}

test("the shares of the listed files hold each file once, for each count of shards up to 8", () => {
  const sources = [
    "packages/dispatch/web/src/app.tsx",
    "packages/dispatch/web/src/features/margin/edge.ts",
    "packages/dispatch/web/src/features/margin/Margin.tsx",
    "packages/dispatch/web/src/features/margin/deep/er/useLatest.ts",
    "packages/dispatch/web/src/types.d.ts",
    "packages/dispatch/web/src/z-last.ts",
    "packages/dispatch/web/src/vite-env.d.ts",
  ];
  const tree = realpathSync(scratch());
  const others = [
    "packages/dispatch/web/src/clean.css",
    "packages/dispatch/web/src/clean-asset.js",
    "packages/dispatch/web/src/node_modules/dependency/index.ts",
    "packages/dispatch/web/scripts/tool.ts",
  ];
  for (const path of [...sources, ...others]) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), "export {};\n");
  }
  const files = lintedFiles(tree);
  expect(files).toEqual([...sources].sort());
  for (let total = 1; total <= 8; total += 1) {
    expect(splitFaults(files, total, shareOf), `${total} shards`).toEqual({
      missing: [],
      twice: [],
    });
  }
  // Controls: a split whose last share drops its last file, and one whose share 0 also takes the
  // first file of share 1, so that the check above can fail both ways.
  const last = { index: 2, total: 3 };
  const dropsLast = (list: readonly string[], shard: Shard) =>
    shard.index === last.index ? shareOf(list, shard).slice(0, -1) : shareOf(list, shard);
  const second = { index: 1, total: 3 };
  const doubles = (list: readonly string[], shard: Shard) =>
    shard.index === 0
      ? [...shareOf(list, shard), ...shareOf(list, second).slice(0, 1)]
      : shareOf(list, shard);
  expect(splitFaults(files, 3, dropsLast).missing).toEqual(shareOf(files, last).slice(-1));
  expect(splitFaults(files, 3, doubles).twice).toEqual(shareOf(files, second).slice(0, 1));
  expect(LINT_ROOT).toBe("packages/dispatch/web/src");
});

test("the shares put the files of one TypeScript program together: app files, then the build's, then tests", () => {
  const files = [
    "packages/dispatch/web/src/__tests__/setup.ts",
    "packages/dispatch/web/src/app.test.tsx",
    "packages/dispatch/web/src/app.tsx",
    "packages/dispatch/web/src/asset-sizes-in-build.ts",
    "packages/dispatch/web/src/features/doc/doc-fixture.ts",
    "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
    "packages/dispatch/web/src/features/doc/proof.test.selection.ts",
    "packages/dispatch/web/src/lib/paths.ts",
  ];
  expect([0, 1, 2, 3].map((index) => shareOf(files, { index, total: 4 }))).toEqual([
    [
      "packages/dispatch/web/src/app.tsx",
      "packages/dispatch/web/src/features/doc/ProofDocument.tsx",
    ],
    ["packages/dispatch/web/src/lib/paths.ts", "packages/dispatch/web/src/asset-sizes-in-build.ts"],
    ["packages/dispatch/web/src/__tests__/setup.ts", "packages/dispatch/web/src/app.test.tsx"],
    [
      "packages/dispatch/web/src/features/doc/doc-fixture.ts",
      "packages/dispatch/web/src/features/doc/proof.test.selection.ts",
    ],
  ]);
});

test("each shard lints its share alone, and share 0 alone fails a key for a file that is not listed", () => {
  const paths = [
    "packages/dispatch/web/src/features/margin/a-edge.ts",
    "packages/dispatch/web/src/features/margin/b-edge.ts",
  ];
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const tree = lintTree(
    { [paths[0]]: unmatchedSide, [paths[1]]: unmatchedSide },
    { suppressions: { [deleted]: { [refsRule]: { count: 1 } } } }
  );
  const shares = [0, 1].map((index) => lint(tree, paths, ["--shard", `${index}/2`]));
  expect(
    shares.map(({ code, output, problems }) => ({
      code,
      problems,
      counted: output.match(/ESLint checked \d+ files \(share \d of 2\)\./)?.[0],
      stale: output.includes(`holds ${deleted}`),
    })),
    shares.map(({ output }) => output).join("\n")
  ).toEqual([
    {
      code: 1,
      problems: [`${paths[0]}:4 ${switchRule}`],
      counted: "ESLint checked 1 files (share 0 of 2).",
      stale: true,
    },
    {
      code: 1,
      problems: [`${paths[1]}:4 ${switchRule}`],
      counted: "ESLint checked 1 files (share 1 of 2).",
      stale: false,
    },
  ]);
});

test("--prune-suppressions drops the entries of a deleted file and of a file outside web/src", () => {
  const linted = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const deleted = "packages/dispatch/web/src/features/margin/Deleted.tsx";
  const outsideRoot = "packages/dispatch/web/scripts/useLatest.ts";
  const tree = lintTree(
    { [linted]: renderTimeRefWrite, [outsideRoot]: renderTimeRefWrite },
    {
      suppressions: {
        [linted]: { [refsRule]: { count: 1 } },
        [deleted]: { [refsRule]: { count: 1 } },
        [outsideRoot]: { [refsRule]: { count: 1 } },
      },
    }
  );
  const { code, output } = lint(tree, [linted], ["--prune-suppressions"]);
  const written = readFileSync(join(tree, "packages/dispatch/eslint-suppressions.json"), "utf8");
  expect({ code, written }, output).toEqual({
    code: 0,
    written: `${JSON.stringify({ [linted]: { [refsRule]: { count: 1 } } }, null, 2)}\n`,
  });
});

test("a write of the suppressions file fails and keeps the file as it was where ESLint cannot parse a file, whose entries ESLint's own prune drops", () => {
  const broken = "packages/dispatch/web/src/features/margin/useLatest.ts";
  // The hook without its closing brace: ESLint reports a parse error and reads no rule in it.
  const text = renderTimeRefWrite.slice(0, renderTimeRefWrite.lastIndexOf("}"));
  const suppressions = { [broken]: { [refsRule]: { count: 1 } } };
  const fileOf = (tree: string) => join(tree, "packages/dispatch/eslint-suppressions.json");
  const writes = ["--prune-suppressions", "--suppress-all"].map((write) => {
    const tree = lintTree({ [broken]: text }, { suppressions });
    const before = readFileSync(fileOf(tree), "utf8");
    const { code, output } = lint(tree, [broken], [write]);
    return {
      write,
      failed: code !== 0,
      kept: readFileSync(fileOf(tree), "utf8") === before,
      named: output.includes("eslint-suppressions.json is as it was"),
    };
  });
  // Control: ESLint's own prune over the same tree drops the entry, so the runner is what keeps it.
  const tree = lintTree({ [broken]: text }, { suppressions });
  const own = spawnWithin(
    RUN,
    [
      eslint,
      "--config",
      "packages/dispatch/eslint.config.js",
      "--suppressions-location",
      "packages/dispatch/eslint-suppressions.json",
      "--prune-suppressions",
      broken,
    ],
    { cwd: tree }
  );
  const pruned: object = JSON.parse(readFileSync(fileOf(tree), "utf8"));
  expect(
    { writes, ownPruneKeeps: Object.keys(pruned) },
    `${own.stdout.toString()}${own.stderr.toString()}`
  ).toEqual({
    writes: [
      { write: "--prune-suppressions", failed: true, kept: true, named: true },
      { write: "--suppress-all", failed: true, kept: true, named: true },
    ],
    ownPruneKeeps: [],
  });
});

test("a write of the suppressions file fails and keeps the file as it was where an ESLint ignore pattern covers a listed file, whose entries ESLint's own prune drops", () => {
  const ignored = "packages/dispatch/web/src/features/margin/useLatest.ts";
  const suppressions = { [ignored]: { [refsRule]: { count: 1 } } };
  const fileOf = (tree: string) => join(tree, "packages/dispatch/eslint-suppressions.json");
  // The package's configuration with a global ignore of the file, written from the root and from
  // packages/dispatch as its own globs are. ESLint then warns "File ignored", with `fatal: false`.
  const ignoringTree = () => {
    const tree = lintTree({ [ignored]: renderTimeRefWrite }, { suppressions });
    const dispatch = join(tree, "packages/dispatch");
    renameSync(join(dispatch, "eslint.config.js"), join(dispatch, "eslint.base.js"));
    const ignores = JSON.stringify([ignored, ignored.slice("packages/dispatch/".length)]);
    writeFileSync(
      join(dispatch, "eslint.config.js"),
      `import base from "./eslint.base.js";\n\nexport default [...base, { ignores: ${ignores} }];\n`
    );
    return tree;
  };
  const writes = ["--prune-suppressions", "--suppress-all"].map((write) => {
    const tree = ignoringTree();
    const before = readFileSync(fileOf(tree), "utf8");
    const { code, output } = lint(tree, [ignored], [write]);
    return {
      write,
      failed: code !== 0,
      kept: readFileSync(fileOf(tree), "utf8") === before,
      named: output.includes("eslint-suppressions.json is as it was"),
    };
  });
  // Control: ESLint's own prune over the same tree warns that it ignored the file and drops the
  // entry, so the runner is what keeps it.
  const tree = ignoringTree();
  const own = spawnWithin(
    RUN,
    [
      eslint,
      "--config",
      "packages/dispatch/eslint.config.js",
      "--suppressions-location",
      "packages/dispatch/eslint-suppressions.json",
      "--prune-suppressions",
      ignored,
    ],
    { cwd: tree }
  );
  const ownOutput = `${own.stdout.toString()}${own.stderr.toString()}`;
  const ownWarns = ownOutput.includes("File ignored");
  const pruned: object = JSON.parse(readFileSync(fileOf(tree), "utf8"));
  expect({ writes, ownWarns, ownPruneKeeps: Object.keys(pruned) }, ownOutput).toEqual({
    writes: [
      { write: "--prune-suppressions", failed: true, kept: true, named: true },
      { write: "--suppress-all", failed: true, kept: true, named: true },
    ],
    ownWarns: true,
    ownPruneKeeps: [],
  });
});

test("the runner refuses a shard with a write of the suppressions file, two writes, and a shard it cannot read", () => {
  const tree = lintTree({ "packages/dispatch/web/src/clean.ts": "export const clean = 1;\n" });
  const refused = [
    ["--shard", "0/2", "--prune-suppressions"],
    ["--suppress-all", "--prune-suppressions"],
    ["--prune-suppressions", "--prune-suppressions"],
    ["--shard", "2/2"],
    ["--shard", "0/0"],
    ["--shard", "1"],
  ].map((args) => lint(tree, [], args).code);
  expect(refused).toEqual([2, 2, 2, 2, 2, 2]);
});

test("lint:code runs lint:biome's Biome command, then the runner, so Bazel's lint_biome checks what bun run lint checks", () => {
  const manifest: { scripts: Record<string, string> } = JSON.parse(
    readFileSync(join(dispatchPackage, "package.json"), "utf8")
  );
  const { "lint:biome": biome, "lint:code": code } = manifest.scripts;
  expect({ biome: biome?.startsWith("bunx biome check "), code }).toEqual({
    biome: true,
    code: `${biome} && bun web/scripts/lint-eslint.ts`,
  });
});
