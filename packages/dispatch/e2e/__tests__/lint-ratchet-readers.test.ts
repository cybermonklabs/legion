/** INFRA-7727's two baselines and what reads them: the length file's generator,
 *  `web/scripts/biome-lengths.ts`, and the two readers it adds to the `ratchets` command,
 *  `web/scripts/ratchets/readers/biome-lengths.ts` and `eslint-suppressions.ts` (R4).
 *
 *  A reader reads its file under the tree it is given. Each row writes that file into a tree of its
 *  own, which never is the working directory: this file runs in `packages/dispatch`, where the
 *  repository's own baselines stand. Each row loads its reader by the reader's path when it runs,
 *  so a reader that is missing fails the rows that read it and not the whole file at its load.
 *
 *  The generator row runs the generator with `--root <tree>` over two trees. One holds the files
 *  the captured Biome report (`fixtures/lint/biome-lengths-report.json`) was read over, and the
 *  generator runs the repository's Biome on them; the other holds a stand-in Biome at its root
 *  that prints that report, so the generator reads the captured report itself.
 *
 *  The `ratchets` rows run that command, `web/scripts/ratchets/ratchets.ts`, in a fixture
 *  repository (`ratchet-repository.ts`) whose readers directory holds copies of the two readers,
 *  read when the row runs; their `import type` is gone once Bun loads them. The base commit holds
 *  the base's baseline files, and the row writes the head's into the working tree.
 */

import { expect, test } from "bun:test";
import { mkdirSync, readFileSync, realpathSync, writeFileSync } from "node:fs";
import { dirname, join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";

import type { RatchetEntry as Entry } from "../../web/scripts/ratchets/ratchets";
import { rowLimit, runBounded } from "./bounded-subprocess";
import {
  type Files,
  failuresOf,
  ratchetRepository,
  readersDirectory,
  tableOf,
} from "./ratchet-repository";

const dispatchPackage = fileURLToPath(new URL("../../", import.meta.url));
const repositoryRoot = fileURLToPath(new URL("../../../../", import.meta.url));
const biome = join(repositoryRoot, "node_modules/.bin/biome");
const generator = join(dispatchPackage, "web/scripts/biome-lengths.ts");
const fixtures = fileURLToPath(new URL("fixtures/lint/", import.meta.url));
const scratch = temporaryDirectories("lint-ratchet-readers");

const lengthsFile = "packages/dispatch/biome-lengths.json";
const suppressionsFile = "packages/dispatch/eslint-suppressions.json";
const web = "packages/dispatch/web/src";
const issuePage = `${web}/features/issue-page`;
const proofDocument = `${web}/features/doc/ProofDocument.tsx`;
const complexityRule = "sonarjs/cognitive-complexity";
const refsRule = "react-hooks/refs";
const switchRule = "@typescript-eslint/switch-exhaustiveness-check";

/** A suppressions file: path, then rule id, then the count of breaches. */
type Suppressions = Record<string, Record<string, { count: number }>>;

/** The length rule at `maxLines`, as the length file writes a cap or a file's ceiling. */
function maxLines(lines: number) {
  return {
    linter: {
      rules: {
        style: { noExcessiveLinesPerFile: { level: "error", options: { maxLines: lines } } },
      },
    },
  };
}

/** The two caps that open the length file: `production` for both packages, then `tests` for each
 *  file of either whose name holds a test word or that stands under `__tests__`. */
function capsAt(production: number, tests: number) {
  const testFiles = [
    "**/*.test.*",
    "**/*.spec.*",
    "**/*.e2e.*",
    "**/*fixture*.*",
    "**/*.coverage.*",
    "**/__tests__/**",
  ];
  return [
    { includes: ["packages/dispatch/**", "packages/proof-editor/**"], ...maxLines(production) },
    {
      includes: ["packages/dispatch", "packages/proof-editor"].flatMap((root) =>
        testFiles.map((glob) => `${root}/${glob}`)
      ),
      ...maxLines(tests),
    },
  ];
}

/** The override that lets `path` be `lines` long. */
function ceiling(path: string, lines: number) {
  return { includes: [path], ...maxLines(lines) };
}

/** The text of a file of `count` Biome lines, one statement each. */
function linesOf(count: number): string {
  return Array.from({ length: count }, (_, index) => `export const line${index + 1} = 1;\n`).join(
    ""
  );
}

/** A tree that holds `files` (path from the tree's root, text) and nothing else. */
function treeOf(files: Readonly<Record<string, string>>): string {
  const tree = realpathSync(scratch());
  for (const [path, text] of Object.entries(files)) {
    mkdirSync(dirname(join(tree, path)), { recursive: true });
    writeFileSync(join(tree, path), text);
  }
  return tree;
}

function byKey(one: Entry, other: Entry): number {
  return one.key < other.key ? -1 : one.key > other.key ? 1 : 0;
}

/** What `reader` gives for `tree`, sorted by key: a reader's order is no part of its contract. */
async function entriesOf(
  reader: { read(treeRoot: string): Promise<readonly Entry[] | null> },
  tree: string
): Promise<Entry[] | null> {
  const entries = await reader.read(tree);
  return entries === null ? null : [...entries].sort(byKey);
}

/** The entries a suppressions file's `count` of `rule` in `path` stands for, one for each breach,
 *  each owned by `owner`. */
function counted(path: string, rule: string, count: number, owner: string | null): Entry[] {
  return Array.from({ length: count }, (_, index) => ({
    rule,
    owner,
    key: `${path}::${rule}#${index + 1}`,
  }));
}

/** What the suppressions reader gives for a tree whose suppressions file is `file`. */
async function suppressionEntries(file: Suppressions): Promise<Entry[] | null> {
  const { default: reader } = await import(
    "../../web/scripts/ratchets/readers/eslint-suppressions"
  );
  return entriesOf(reader, treeOf({ [suppressionsFile]: `${JSON.stringify(file, null, 2)}\n` }));
}

/** Answers whether `read` refused: threw, or answered a rejected promise. */
async function refused(read: () => Promise<unknown>): Promise<boolean> {
  try {
    await read();
    return false;
  } catch {
    return true;
  }
}

/** The files the captured report was read over, by path, with each one's Biome length: one file
 *  of each class over its cap, and a production file and a test file at their caps. */
const capturedLengths: Readonly<Record<string, number>> = {
  [`${web}/features/lengths/long-page.ts`]: 401,
  "packages/dispatch/e2e/long-helper.ts": 402,
  "packages/proof-editor/tests/long-harness.ts": 403,
  [`${web}/features/lengths/fixtures/rows.ts`]: 404,
  [`${web}/features/lengths/long-page.test.tsx`]: 1001,
  "packages/dispatch/e2e/long-flow.spec.ts": 1002,
  "packages/dispatch/e2e/long-flow.e2e.ts": 1003,
  [`${web}/features/lengths/long-rows.fixture.ts`]: 1004,
  [`${web}/features/lengths/long-page.coverage.ts`]: 1005,
  [`${web}/features/lengths/__tests__/long-walk.ts`]: 1006,
  "packages/proof-editor/tests/long-editor.test.ts": 1007,
  [`${web}/features/lengths/short-page.ts`]: 400,
  [`${web}/features/lengths/short-page.test.tsx`]: 1000,
};

/** The length file the generator writes for those files: the caps, then one ceiling for each file
 *  over its cap, at its Biome length, sorted by path. */
const capturedLengthsFile = {
  overrides: [
    ...capsAt(400, 1000),
    ceiling("packages/dispatch/e2e/long-flow.e2e.ts", 1003),
    ceiling("packages/dispatch/e2e/long-flow.spec.ts", 1002),
    ceiling("packages/dispatch/e2e/long-helper.ts", 402),
    ceiling(`${web}/features/lengths/__tests__/long-walk.ts`, 1006),
    ceiling(`${web}/features/lengths/fixtures/rows.ts`, 404),
    ceiling(`${web}/features/lengths/long-page.coverage.ts`, 1005),
    ceiling(`${web}/features/lengths/long-page.test.tsx`, 1001),
    ceiling(`${web}/features/lengths/long-page.ts`, 401),
    ceiling(`${web}/features/lengths/long-rows.fixture.ts`, 1004),
    ceiling("packages/proof-editor/tests/long-editor.test.ts", 1007),
    ceiling("packages/proof-editor/tests/long-harness.ts", 403),
  ],
};

/** Runs the generator over `tree` from the package, as `bun run lint:lengths` does, and answers
 *  the length file it wrote. */
async function generated(tree: string): Promise<unknown> {
  const run = await runBounded({
    argv: [process.execPath, generator, "--root", tree],
    bound: "short",
    cwd: dispatchPackage,
    from: import.meta.url,
  });
  expect(run.code, `${run.named}\n${run.stdout}${run.stderr}`).toBe(0);
  return JSON.parse(readFileSync(join(tree, lengthsFile), "utf8"));
}

test(
  "the biome-lengths generator writes one entry for each file over its cap at its Biome length, sorted by path",
  async () => {
    const rootConfiguration = readFileSync(join(repositoryRoot, "biome.json"), "utf8");
    // The length file the tree holds before the run: ceilings that would hide a file's length
    // from a Biome run that read them, for files that are shorter now or gone.
    const stale = {
      overrides: [
        ...capsAt(400, 1000),
        ceiling(`${web}/features/lengths/long-page.ts`, 500),
        ceiling(`${web}/features/lengths/short-page.ts`, 450),
        ceiling(`${web}/features/lengths/deleted-page.ts`, 600),
      ],
    };
    const measured = treeOf({
      ".gitignore": "node_modules/\n",
      "biome.json": rootConfiguration,
      [lengthsFile]: `${JSON.stringify(stale, null, 2)}\n`,
      ...Object.fromEntries(
        Object.entries(capturedLengths).map(([path, lines]) => [path, linesOf(lines)])
      ),
      // Neither takes a ceiling: the root's override turns the linter off for the editor's
      // copied files, and the generator reads only the two packages.
      "packages/proof-editor/src/copied-long.ts": linesOf(1500),
      "scripts/long-script.ts": linesOf(1500),
    });
    expect(await generated(measured)).toEqual(capturedLengthsFile);
    const formatted = await runBounded({
      argv: [biome, "format", lengthsFile],
      bound: "short",
      cwd: measured,
      from: import.meta.url,
    });
    expect(formatted.code, `${formatted.stdout}${formatted.stderr}`).toBe(0);

    // The captured report, its diagnostics in the reverse of Biome's order so that the file's
    // order is the generator's own sort. The stand-in prints it for the generator's lint run and
    // hands every other command to the repository's Biome. The tree holds none of the files the
    // report names, only the stale length file, so only the report can name them.
    const report: { diagnostics: unknown[] } = JSON.parse(
      readFileSync(join(fixtures, "biome-lengths-report.json"), "utf8")
    );
    const reversed = JSON.stringify({ ...report, diagnostics: [...report.diagnostics].reverse() });
    const standIn = [
      "#!/usr/bin/env node",
      "const args = process.argv.slice(2);",
      'if (args[0] === "lint") {',
      `  process.stdout.write(${JSON.stringify(reversed)});`,
      "  process.exitCode = 1;",
      "} else {",
      `  const real = require("node:child_process").spawnSync(${JSON.stringify(biome)}, args, { stdio: "inherit" });`,
      "  process.exitCode = real.status ?? 1;",
      "}",
      "",
    ].join("\n");
    const reported = treeOf({
      ".gitignore": "node_modules/\n",
      "biome.json": rootConfiguration,
      [lengthsFile]: `${JSON.stringify(stale, null, 2)}\n`,
    });
    mkdirSync(join(reported, "node_modules/.bin"), { recursive: true });
    writeFileSync(join(reported, "node_modules/.bin/biome"), standIn, { mode: 0o755 });
    expect(await generated(reported)).toEqual(capturedLengthsFile);
  },
  rowLimit("short", "short", "short")
);

test("the biome-lengths reader gives each per-file entry with its ceiling as its size and no owner", async () => {
  const { default: reader } = await import("../../web/scripts/ratchets/readers/biome-lengths");
  expect(reader.name).toBe("biome-lengths");
  const file = {
    overrides: [
      ...capsAt(400, 1000),
      ceiling("packages/dispatch/e2e/long-helper.ts", 402),
      ceiling(`${issuePage}/IssueContents.tsx`, 430),
      ceiling("packages/proof-editor/tests/long-editor.test.ts", 1007),
    ],
  };
  const tree = treeOf({ [lengthsFile]: `${JSON.stringify(file, null, 2)}\n` });
  expect(await entriesOf(reader, tree)).toEqual(
    [
      {
        rule: "biome-lengths",
        owner: null,
        key: "packages/dispatch/e2e/long-helper.ts",
        size: 402,
      },
      { rule: "biome-lengths", owner: null, key: `${issuePage}/IssueContents.tsx`, size: 430 },
      {
        rule: "biome-lengths",
        owner: null,
        key: "packages/proof-editor/tests/long-editor.test.ts",
        size: 1007,
      },
    ].sort(byKey)
  );
  // A tree without the file, such as a base from before it, gives no entries at all.
  expect(await reader.read(treeOf({}))).toBeNull();
});

test("the biome-lengths reader refuses a cap above 400 or 1000", async () => {
  const { default: reader } = await import("../../web/scripts/ratchets/readers/biome-lengths");
  const withCaps = (production: number, tests: number) =>
    treeOf({
      [lengthsFile]: `${JSON.stringify({ overrides: [...capsAt(production, tests), ceiling(`${issuePage}/IssueContents.tsx`, 430)] }, null, 2)}\n`,
    });
  expect({
    atTheCaps: await refused(() => reader.read(withCaps(400, 1000))),
    productionRaised: await refused(() => reader.read(withCaps(401, 1000))),
    testsRaised: await refused(() => reader.read(withCaps(400, 1001))),
  }).toEqual({ atTheCaps: false, productionRaised: true, testsRaised: true });
});

test("the eslint-suppressions reader gives one entry for each counted breach", async () => {
  const { default: reader } = await import(
    "../../web/scripts/ratchets/readers/eslint-suppressions"
  );
  expect(reader.name).toBe("eslint-suppressions");
  // The file `eslint --suppress-all` wrote over planted breaches (fixtures/lint/).
  const sample = readFileSync(join(fixtures, "eslint-suppressions-sample.json"), "utf8");
  expect(await entriesOf(reader, treeOf({ [suppressionsFile]: sample }))).toEqual(
    [
      ...counted("packages/dispatch/e2e/flow-steps.ts", complexityRule, 1, null),
      ...counted(proofDocument, switchRule, 1, "INFRA-7133"),
      ...counted(proofDocument, refsRule, 1, "INFRA-7133"),
      ...counted(`${issuePage}/IssueTree.test.tsx`, refsRule, 1, "INFRA-7736"),
      ...counted(`${issuePage}/useIssueTree.ts`, refsRule, 2, "INFRA-7106"),
      ...counted(`${issuePage}/useIssueTree.ts`, complexityRule, 1, null),
      ...counted(
        `${web}/features/margin/MarginNote.tsx`,
        "react-hooks/set-state-in-effect",
        1,
        "INFRA-7736"
      ),
      ...counted(`${web}/features/margin/margin-side.ts`, switchRule, 1, "INFRA-7736"),
      ...counted("packages/proof-editor/tests/long-branches.js", complexityRule, 1, null),
    ].sort(byKey)
  );
  // A tree without the file, such as a base from before it, gives no entries at all.
  expect(await reader.read(treeOf({}))).toBeNull();
});

test("cognitive-complexity has no owner, in useIssueTree.ts and in ProofDocument.tsx too", async () => {
  expect(
    await suppressionEntries({
      [`${issuePage}/useIssueTree.ts`]: { [complexityRule]: { count: 2 } },
      [proofDocument]: { [complexityRule]: { count: 1 } },
      [`${issuePage}/IssueContents.test.ts`]: { [complexityRule]: { count: 1 } },
      "packages/dispatch/e2e/flow-steps.ts": { [complexityRule]: { count: 1 } },
      "packages/proof-editor/src/typed-block-commands.ts": { [complexityRule]: { count: 1 } },
    })
  ).toEqual(
    [
      ...counted(`${issuePage}/useIssueTree.ts`, complexityRule, 2, null),
      ...counted(proofDocument, complexityRule, 1, null),
      ...counted(`${issuePage}/IssueContents.test.ts`, complexityRule, 1, null),
      ...counted("packages/dispatch/e2e/flow-steps.ts", complexityRule, 1, null),
      ...counted("packages/proof-editor/src/typed-block-commands.ts", complexityRule, 1, null),
    ].sort(byKey)
  );
});

test("react-hooks/refs in a production file of features/issue-page is INFRA-7106's, in useIssueTree.ts and in another file", async () => {
  expect(
    await suppressionEntries({
      [`${issuePage}/useIssueTree.ts`]: { [refsRule]: { count: 6 } },
      [`${issuePage}/IssueContents.tsx`]: { [refsRule]: { count: 2 } },
      [`${issuePage}/contents/ContentsList.tsx`]: { [refsRule]: { count: 1 } },
    })
  ).toEqual(
    [
      ...counted(`${issuePage}/useIssueTree.ts`, refsRule, 6, "INFRA-7106"),
      ...counted(`${issuePage}/IssueContents.tsx`, refsRule, 2, "INFRA-7106"),
      ...counted(`${issuePage}/contents/ContentsList.tsx`, refsRule, 1, "INFRA-7106"),
    ].sort(byKey)
  );
});

test("react-hooks/refs in a test file of features/issue-page, and another hook rule in useIssueTree.ts, are INFRA-7736's", async () => {
  // One test file for each mark of one: each word its name may hold, and a `__tests__` directory.
  const testFiles = [
    `${issuePage}/IssueContents.test.ts`,
    `${issuePage}/IssueHeader.spec.tsx`,
    `${issuePage}/issue-page.e2e.ts`,
    `${issuePage}/tree-fixture.tsx`,
    `${issuePage}/IssueTree.coverage.tsx`,
    `${issuePage}/__tests__/walk.tsx`,
  ];
  expect(
    await suppressionEntries({
      ...Object.fromEntries(testFiles.map((path) => [path, { [refsRule]: { count: 1 } }])),
      [`${issuePage}/useIssueTree.ts`]: {
        "react-hooks/set-state-in-effect": { count: 1 },
        "react-hooks/immutability": { count: 2 },
      },
    })
  ).toEqual(
    [
      ...testFiles.flatMap((path) => counted(path, refsRule, 1, "INFRA-7736")),
      ...counted(
        `${issuePage}/useIssueTree.ts`,
        "react-hooks/set-state-in-effect",
        1,
        "INFRA-7736"
      ),
      ...counted(`${issuePage}/useIssueTree.ts`, "react-hooks/immutability", 2, "INFRA-7736"),
    ].sort(byKey)
  );
});

test("each hook rule and switch-exhaustiveness-check in ProofDocument.tsx is INFRA-7133's", async () => {
  expect(
    await suppressionEntries({
      [proofDocument]: {
        [refsRule]: { count: 10 },
        "react-hooks/set-state-in-effect": { count: 2 },
        "react-hooks/purity": { count: 1 },
        [switchRule]: { count: 1 },
      },
    })
  ).toEqual(
    [
      ...counted(proofDocument, refsRule, 10, "INFRA-7133"),
      ...counted(proofDocument, "react-hooks/set-state-in-effect", 2, "INFRA-7133"),
      ...counted(proofDocument, "react-hooks/purity", 1, "INFRA-7133"),
      ...counted(proofDocument, switchRule, 1, "INFRA-7133"),
    ].sort(byKey)
  );
});

test("each other hook rule and switch-exhaustiveness-check entry is INFRA-7736's", async () => {
  // Paths beside the two owned ones: a file of features/issue, another file of features/doc, and
  // ProofDocument's own test file.
  const file: Suppressions = {
    [`${web}/components/DataTable.tsx`]: { "react-hooks/immutability": { count: 1 } },
    [`${web}/features/conversation/MentionComposer.tsx`]: {
      [refsRule]: { count: 3 },
      "react-hooks/set-state-in-effect": { count: 1 },
    },
    [`${web}/features/doc/ProofDocumentToolbar.tsx`]: { [refsRule]: { count: 1 } },
    [`${web}/features/doc/ProofDocument.test.tsx`]: { "react-hooks/purity": { count: 1 } },
    [`${web}/features/issue/IssueHeader.tsx`]: { [refsRule]: { count: 1 } },
    [`${web}/features/refs/RefPreview.tsx`]: { [switchRule]: { count: 1 } },
    [`${web}/features/shell/keymap.ts`]: {
      "react-hooks/globals": { count: 1 },
      "react-hooks/use-memo": { count: 1 },
      "react-hooks/preserve-manual-memoization": { count: 1 },
    },
  };
  expect(await suppressionEntries(file)).toEqual(
    Object.entries(file)
      .flatMap(([path, rules]) =>
        Object.entries(rules).flatMap(([rule, { count }]) =>
          counted(path, rule, count, "INFRA-7736")
        )
      )
      .sort(byKey)
  );
});

/** Copies of the two readers, for a fixture repository's readers directory. */
function realReaders(): Files {
  return Object.fromEntries(
    ["biome-lengths.ts", "eslint-suppressions.ts"].map((name) => [
      `${readersDirectory}/${name}`,
      readFileSync(join(dispatchPackage, "web/scripts/ratchets/readers", name), "utf8"),
    ])
  );
}

/** The two baseline files: the length file of the caps and `ceilings` (path, then lines), and the
 *  suppressions file `suppressions`. A file given as null is absent. */
function baselines(
  ceilings: Readonly<Record<string, number>> | null,
  suppressions: Suppressions | null
): Files {
  const overrides = Object.entries(ceilings ?? {}).map(([path, lines]) => ceiling(path, lines));
  return {
    [lengthsFile]:
      ceilings === null
        ? null
        : `${JSON.stringify({ overrides: [...capsAt(400, 1000), ...overrides] }, null, 2)}\n`,
    [suppressionsFile]: suppressions === null ? null : `${JSON.stringify(suppressions, null, 2)}\n`,
  };
}

/** A repository whose base commit holds the two readers and the `base` files, and whose working
 *  tree holds the `head` files. */
async function baselineRepository(base: Files, head: Files) {
  const repository = await ratchetRepository(import.meta.url, scratch, {
    ...realReaders(),
    ...base,
  });
  repository.write(head);
  return repository;
}

const issueContents = `${issuePage}/IssueContents.tsx`;
const issueTree = `${issuePage}/useIssueTree.ts`;

test(
  "ratchets prints both readers as new when the base has neither file",
  async () => {
    const repository = await baselineRepository(
      baselines(null, null),
      baselines(
        { [issueContents]: 430 },
        {
          [issueTree]: { [refsRule]: { count: 2 } },
          [proofDocument]: { [complexityRule]: { count: 1 } },
        }
      )
    );
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      0,
      [
        ["biome-lengths", "biome-lengths", "none", "-", "1", "new"],
        ["eslint-suppressions", refsRule, "INFRA-7106", "-", "2", "new"],
        ["eslint-suppressions", complexityRule, "none", "-", "1", "new"],
      ],
      [],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "ratchets fails a length ceiling raised by one line",
  async () => {
    const repository = await baselineRepository(
      baselines({ [issueContents]: 430 }, null),
      baselines({ [issueContents]: 431 }, null)
    );
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [["biome-lengths", "biome-lengths", "none", "1", "1", "same"]],
      [
        `fail (size above the base): biome-lengths | biome-lengths | ${issueContents}: base 430, head 431`,
      ],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "ratchets fails one more counted breach in a file",
  async () => {
    const repository = await baselineRepository(
      baselines(null, { [issueTree]: { [complexityRule]: { count: 1 } } }),
      baselines(null, { [issueTree]: { [complexityRule]: { count: 2 } } })
    );
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      1,
      [["eslint-suppressions", complexityRule, "none", "1", "2", "more"]],
      [
        `fail (count above the base): eslint-suppressions | ${complexityRule} | none: base 1, head 2`,
        `fail (entry with no equal at the base): eslint-suppressions | ${complexityRule} | ${issueTree}::${complexityRule}#2: base 0, head 1`,
      ],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "ratchets fails an entry for a new file",
  async () => {
    const newFile = `${issuePage}/IssueHeader.tsx`;
    const repository = await baselineRepository(
      baselines({ [issueContents]: 430 }, { [issueTree]: { [refsRule]: { count: 1 } } }),
      baselines(
        { [issueContents]: 430, [newFile]: 420 },
        { [issueTree]: { [refsRule]: { count: 1 } }, [newFile]: { [refsRule]: { count: 1 } } }
      )
    );
    const run = await repository.ratchets();
    expect([run.code, failuresOf(run.stdout)]).toEqual([
      1,
      [
        "fail (count above the base): biome-lengths | biome-lengths | none: base 1, head 2",
        `fail (entry with no equal at the base): biome-lengths | biome-lengths | ${newFile}: base 0, head 1`,
        `fail (count above the base): eslint-suppressions | ${refsRule} | INFRA-7106: base 1, head 2`,
        `fail (entry with no equal at the base): eslint-suppressions | ${refsRule} | ${newFile}::${refsRule}#1: base 0, head 1`,
      ],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "ratchets passes a length ceiling lowered toward its file's length",
  async () => {
    const repository = await baselineRepository(
      baselines({ [issueContents]: 430 }, null),
      baselines({ [issueContents]: 425 }, null)
    );
    const run = await repository.ratchets();
    expect([run.code, tableOf(run.stdout), failuresOf(run.stdout)]).toEqual([
      0,
      [["biome-lengths", "biome-lengths", "none", "1", "1", "same"]],
      [],
    ]);
  },
  rowLimit("short", "short")
);

test(
  "ratchets fails a file's entries under a new path outside a move, and passes them on a move whose total count does not grow",
  async () => {
    const moved = `${web}/features/issue-contents/IssueContents.tsx`;
    const repository = await baselineRepository(
      baselines({ [issueContents]: 430 }, { [issueContents]: { [complexityRule]: { count: 2 } } }),
      baselines({ [moved]: 430 }, { [moved]: { [complexityRule]: { count: 2 } } })
    );
    const outsideMove = await repository.ratchets();
    repository.write({ "tools/moves/registry/issue-contents/README.md": "The move.\n" });
    await repository.git("add", "tools/moves/registry/issue-contents/README.md");
    const onMove = await repository.ratchets();
    const noEqual = "fail (entry with no equal at the base)";
    expect([outsideMove.code, failuresOf(outsideMove.stdout)]).toEqual([
      1,
      [
        `${noEqual}: biome-lengths | biome-lengths | ${moved}: base 0, head 1`,
        `${noEqual}: eslint-suppressions | ${complexityRule} | ${moved}::${complexityRule}#1: base 0, head 1`,
        `${noEqual}: eslint-suppressions | ${complexityRule} | ${moved}::${complexityRule}#2: base 0, head 1`,
      ],
    ]);
    expect([onMove.code, tableOf(onMove.stdout), failuresOf(onMove.stdout)]).toEqual([
      0,
      [
        ["biome-lengths", "biome-lengths", "none", "1", "1", "same"],
        ["eslint-suppressions", complexityRule, "none", "2", "2", "same"],
      ],
      [],
    ]);
  },
  rowLimit("short", "short", "short", "short")
);
