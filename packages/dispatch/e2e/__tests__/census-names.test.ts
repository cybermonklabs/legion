import { expect, test } from "bun:test";
import { join } from "node:path";
import { fileURLToPath } from "node:url";
import { temporaryDirectories } from "@legion/test-fixtures/temporary-directories";
import * as ts from "typescript";

import { importsOf, parsedImports, type WrittenImport } from "../../web/scripts/census/imports";
import { rowLimit, runBounded } from "./bounded-subprocess";
import { committed, json, type Tree } from "./committed-tree";

// The `names` group of the structure census, run as CI's lint job runs it
// (`bun run census:structure --group names` in `packages/dispatch`), over a small repository each
// row commits: the group lists the tracked files through `git ls-files` and reads the old package
// name through `git grep`, so each row writes the few files its claim needs and reads the lines
// the census printed.

const script = fileURLToPath(new URL("../../web/scripts/census/census.ts", import.meta.url));
const scratch = temporaryDirectories("census-names");

/** The package's old name, built from two parts as the group builds it, so no tracked file of
 *  this repository names it. */
const oldName = ["@sjawhar", "dispatch"].join("/");

/** A tree with each kind the group counts written the allowed way: the package's three manifests
 *  under its new name, an app file that imports its own module, a harness module that imports the
 *  broker client by its package, and an outside page that imports the harness by its package. The
 *  group reads the four source files and none of the manifests or the README. */
const clean: Tree = {
  "README.md": 'Import the harness as `import { signIn } from "../packages/dispatch/e2e/users"`.\n',
  "docs/site/media/harness.ts": 'export { signIn } from "@legion/dispatch-e2e/users";\n',
  "packages/dispatch/package.json": json({ name: "@legion/dispatch-web" }),
  "packages/dispatch/e2e/package.json": json({ name: "@legion/dispatch-e2e" }),
  "packages/dispatch/e2e/users.ts":
    'import { newDpopKey } from "@legion/cipher-client/dpop";\nexport const signIn = newDpopKey;\n',
  "packages/dispatch/web/src/app.ts":
    'import { helper } from "./lib/helper";\nexport { helper };\n',
  "packages/dispatch/web/src/lib/helper.ts": "export const helper = 1;\n",
  "packages/dispatch/web/src/fonts/inter/package.json": json({ name: "inter" }),
};

/** The lines of the five counts, each 0 unless given. */
function counts(
  given: Partial<
    Record<"testImports" | "outsideImports" | "brokerImports" | "oldName" | "manifests", number>
  > = {}
): string[] {
  return [
    `count production files under web/src that import from __tests__: ${given.testImports ?? 0}`,
    "count files outside packages/dispatch with a relative import into packages/dispatch/e2e: " +
      `${given.outsideImports ?? 0}`,
    "count relative imports into packages/cipher-client/src from packages/dispatch/e2e: " +
      `${given.brokerImports ?? 0}`,
    `count tracked files that name the old package name: ${given.oldName ?? 0}`,
    "count package.json files under packages/dispatch other than the package's own, " +
      `e2e/package.json and web/src/fonts/inter/package.json: ${given.manifests ?? 0}`,
  ];
}

/** The hit line of an import of `specifier` into the harness from `path`. */
const harnessHit = (path: string, line: number, form: string, specifier: string): string =>
  `hit ${path}: relative import into packages/dispatch/e2e, line ${line}: ${form} "${specifier}"`;

/** `bun run census:structure --group names` in `repo`'s `packages/dispatch`: its exit status and
 *  the lines it printed. It prints nothing on stderr. */
async function census(repo: string): Promise<{ code: number; lines: string[] }> {
  const { code, stderr, stdout } = await runBounded({
    argv: [process.execPath, script, "--group", "names"],
    bound: "short",
    cwd: join(repo, "packages/dispatch"),
    from: import.meta.url,
  });
  expect(stderr).toBe("");
  return { code, lines: stdout.trimEnd().split("\n") };
}

test(
  "CN1: a clean tree reads more than 0 files and counts 0 of each kind",
  async () => {
    expect(await census(committed(scratch, clean))).toEqual({
      code: 0,
      lines: ["group names", "files read: 4", ...counts()],
    });
  },
  rowLimit("short")
);

test(
  "CN2: a relative import into packages/dispatch/e2e from outside the package is a hit, static, type-only, re-export, namespace re-export (`export * as name from`) and dynamic alike; the file counts once",
  async () => {
    const path = "docs/site/media/probe.ts";
    const tree = {
      ...clean,
      [path]: [
        'import { signIn } from "../../../packages/dispatch/e2e/users";',
        'import type { SeededWorkspace } from "../../../packages/dispatch/e2e/workspace";',
        'export { resetDatabase } from "../../../packages/dispatch/e2e/seed";',
        'export * as ids from "../../../packages/dispatch/e2e/session-ids";',
        'export const api = () => import("../../../packages/dispatch/e2e/api");',
        "export type Seeded = SeededWorkspace;",
        "export { signIn };",
        "",
      ].join("\n"),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 5",
        harnessHit(path, 1, "import", "../../../packages/dispatch/e2e/users"),
        harnessHit(path, 2, "import type", "../../../packages/dispatch/e2e/workspace"),
        harnessHit(path, 3, "export { … } from", "../../../packages/dispatch/e2e/seed"),
        harnessHit(path, 4, "export * as … from", "../../../packages/dispatch/e2e/session-ids"),
        harnessHit(path, 5, "import()", "../../../packages/dispatch/e2e/api"),
        ...counts({ outsideImports: 1 }),
      ],
    });
  },
  rowLimit("short")
);

test(
  "CN3: an import of @legion/dispatch-e2e/<module> from outside the package is no hit, and a relative import inside packages/dispatch is no hit",
  async () => {
    const tree = {
      ...clean,
      "scripts/e2e/plan-pointer-drive.ts":
        'import { e2eAgentToken } from "@legion/dispatch-e2e/api";\nvoid e2eAgentToken;\n',
      "packages/dispatch/e2e/walk.ts": 'export { signIn } from "./users";\n',
      "packages/dispatch/web/src/features/sign-in.ts":
        'export { signIn } from "../../../e2e/users";\n',
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: ["group names", "files read: 7", ...counts()],
    });
  },
  rowLimit("short")
);

// `dpop` is imported twice, once for a type and once for a value, so a count of the files or of
// the modules would read 1 or 2.
test(
  "CN4: a relative import of packages/cipher-client/src from packages/dispatch/e2e is a hit per import",
  async () => {
    const path = "packages/dispatch/e2e/read-token-live.ts";
    const tree = {
      ...clean,
      [path]: [
        'import { importDpopKey } from "../../cipher-client/src/dpop";',
        'import type { DpopKey } from "../../cipher-client/src/dpop";',
        'import { SCOPE_READ } from "../../cipher-client/src/wire";',
        "export const read = (key: DpopKey) => [importDpopKey, key, SCOPE_READ];",
        "",
      ].join("\n"),
    };
    const hit = (line: number, form: string, module: string): string =>
      `hit ${path}: relative import into packages/cipher-client/src, line ${line}: ` +
      `${form} "../../cipher-client/src/${module}"`;
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 5",
        hit(1, "import", "dpop"),
        hit(2, "import type", "dpop"),
        hit(3, "import", "wire"),
        ...counts({ brokerImports: 3 }),
      ],
    });
  },
  rowLimit("short")
);

test(
  "CN5: a tracked file that names the old package name is a hit; packages/envoy/docker/Dockerfile is printed apart and is no hit",
  async () => {
    const tree = {
      ...clean,
      "bun.lock": `{\n  "workspaces": {\n    "packages/dispatch": {\n      "name": "${oldName}",\n`,
      "packages/dispatch/package.json": json({ name: oldName }),
      "packages/envoy/docker/Dockerfile": `FROM scratch\n# the packages are named ${oldName}\n`,
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "apart, as INFRA-6469's: packages/envoy/docker/Dockerfile names the old package name",
        "files read: 6",
        `hit bun.lock: names the old package name, line 4: "name": "${oldName}",`,
        `hit packages/dispatch/package.json: names the old package name, line 2: "name": "${oldName}"`,
        ...counts({ oldName: 2 }),
      ],
    });
  },
  rowLimit("short")
);

test(
  "CN6: a package.json under packages/dispatch other than the three allowed is a hit",
  async () => {
    const tree = { ...clean, "packages/dispatch/web/package.json": json({ name: "web" }) };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 4",
        "hit packages/dispatch/web/package.json: " +
          "a package.json under packages/dispatch beyond the three it holds",
        ...counts({ manifests: 1 }),
      ],
    });
  },
  rowLimit("short")
);

// The test-named file, and the module of `__tests__` that imports its neighbour, are not read.
test(
  "CN7: a production-named file under web/src that imports from __tests__ is a hit; a test-named one is not",
  async () => {
    const strip = 'import { strip } from "../__tests__/strip-comments";\nexport { strip };\n';
    const tree = {
      ...clean,
      "packages/dispatch/web/src/__tests__/strip-comments.ts": "export const strip = 1;\n",
      "packages/dispatch/web/src/__tests__/setup.ts": 'import "./strip-comments";\n',
      "packages/dispatch/web/src/features/strip.ts": strip,
      "packages/dispatch/web/src/features/strip.test.ts": strip,
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 5",
        "hit packages/dispatch/web/src/features/strip.ts: import from __tests__, line 1: " +
          'import "../__tests__/strip-comments"',
        ...counts({ testImports: 1 }),
      ],
    });
  },
  rowLimit("short")
);

/** An MDX page with its frontmatter, then `body`. */
const page = (body: string): string => `---\ntitle: Probe\n---\n\n${body}`;

const fromPage = "../../../../../packages/dispatch/e2e/session-ids";

test(
  "CN8a: an MDX page whose ESM imports packages/dispatch/e2e by a relative path, with no fenced example, is a hit once",
  async () => {
    const path = "docs/site/src/content/docs/probe.mdx";
    const tree = {
      ...clean,
      [path]: page(`import { sessionIds } from "${fromPage}";\n\nThe page's text.\n`),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 5",
        harnessHit(path, 5, "import", fromPage),
        ...counts({ outsideImports: 1 }),
      ],
    });
  },
  rowLimit("short")
);

test(
  "CN8b: an MDX page whose ESM imports nothing and whose fenced code example holds that import is no hit, by the parser or the text pass",
  async () => {
    const tree = {
      ...clean,
      "docs/site/src/content/docs/fence.mdx": page(
        `The harness is imported so:\n\n\`\`\`ts\nimport { sessionIds } from "${fromPage}";\n\`\`\`\n`
      ),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 0,
      lines: ["group names", "files read: 5", ...counts()],
    });
  },
  rowLimit("short")
);

// Each script runs `bun -e` from its package's directory, one above its own, as a script that
// changes to its package first does, so the specifier names the harness from there.
test(
  "CN9: a shell file outside the package that runs `bun -e` with a relative import of packages/dispatch/e2e is a hit once, and one whose `bun -e` imports @legion/dispatch-e2e is no hit",
  async () => {
    const path = "packages/claude-envoy/scripts/relative.sh";
    const run = (specifier: string): string =>
      `#!/bin/sh\ncd "$(dirname "$0")/.."\nbun -e 'import { sessionIds } from "${specifier}"; console.log(sessionIds);'\n`;
    const tree = {
      ...clean,
      [path]: run("../dispatch/e2e/session-ids"),
      "packages/claude-envoy/scripts/package.sh": run("@legion/dispatch-e2e/session-ids"),
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 6",
        harnessHit(path, 3, "in text", "../dispatch/e2e/session-ids"),
        ...counts({ outsideImports: 1 }),
      ],
    });
  },
  rowLimit("short")
);

// The relative script writes its specifier between escaped quotes, as a string inside a string
// does; the other is a template string.
test(
  "CN10: a TypeScript file outside the package that passes a string holding a relative import of packages/dispatch/e2e to `bun -e` is a hit once, and a string holding an import of @legion/dispatch-e2e is no hit",
  async () => {
    const path = "packages/claude-envoy/tests/relative-launcher.ts";
    const spawn =
      'Bun.spawn([process.execPath, "-e", script], { cwd: new URL("..", import.meta.url).pathname });\n';
    const tree = {
      ...clean,
      [path]: `const script = "import { sessionIds } from \\"../dispatch/e2e/session-ids\\";";\n${spawn}`,
      "packages/claude-envoy/tests/package-launcher.ts": `const script = \`import { sessionIds } from "@legion/dispatch-e2e/session-ids";\`;\n${spawn}`,
    };
    expect(await census(committed(scratch, tree))).toEqual({
      code: 1,
      lines: [
        "group names",
        "files read: 6",
        harnessHit(path, 1, "in text", "../dispatch/e2e/session-ids"),
        ...counts({ outsideImports: 1 }),
      ],
    });
  },
  rowLimit("short")
);

// The two rows below read the module-specifier reader itself, which this group and the list-parts
// group's reachability share: `parsedImports` parses a file, and `importsOf` reads a tree its
// caller parsed already. Both must give each specifier with its form and the line its literal
// ends on.

/** What `parsedImports` and `importsOf` read from the TypeScript file `text`; the test requires
 *  the two to agree. */
function readImports(text: string): WrittenImport[] {
  const parsed = parsedImports("probe.ts", text);
  const source = ts.createSourceFile(
    "probe.ts",
    text,
    ts.ScriptTarget.Latest,
    false,
    ts.ScriptKind.TS
  );
  expect(importsOf(source, false)).toEqual(parsed);
  return parsed;
}

test("wrapped static call specifiers preserve forms and source lines", () => {
  const text = [
    'require(("./paren"));',
    'require("./as" as string);',
    'require("./non-null"!);',
    'require("./satisfies" satisfies string);',
    'async function loadRequire() { return require(await "./await"); }',
    'void import(("./import-paren"));',
    'void import("./import-as" as string);',
    'void import("./import-non-null"!);',
    'void import("./import-satisfies" satisfies string);',
    'async function loadImport() { return import(await "./import-await"); }',
    "require(((`./nested-template` as string)!) satisfies string);",
    "void import(((`./import-nested-template` satisfies string)!));",
    "require(",
    "  (",
    '    "./multiline"',
    "  ) as string",
    ");",
    "",
  ].join("\n");
  const call = (form: string, line: number, specifier: string): WrittenImport => ({
    specifier,
    form,
    line,
  });
  expect(readImports(text)).toEqual([
    call("require()", 1, "./paren"),
    call("require()", 2, "./as"),
    call("require()", 3, "./non-null"),
    call("require()", 4, "./satisfies"),
    call("require()", 5, "./await"),
    call("import()", 6, "./import-paren"),
    call("import()", 7, "./import-as"),
    call("import()", 8, "./import-non-null"),
    call("import()", 9, "./import-satisfies"),
    call("import()", 10, "./import-await"),
    call("require()", 11, "./nested-template"),
    call("import()", 12, "./import-nested-template"),
    call("require()", 15, "./multiline"),
  ]);
});

// The reader evaluates nothing: a name, even a `const` holding a string, a concatenation, a call,
// a template with a substitution and an angle-bracket assertion stay computed, wrapped or not. A
// parenthesized callee is no `require` either.
test("computed call specifiers do not become import edges", () => {
  const text = [
    'const name = "./named";',
    "require(name);",
    "void import(name);",
    'require(("./con" + "cat"));',
    "require((name as string));",
    "void import((name)!);",
    'require(<string>"./angle");',
    'void import(<string>"./import-angle");',
    `require(\`./\${name}\`);`,
    `void import((\`./\${name}\`));`,
    'require(String("./call"));',
    '(require)("./callee");',
    "",
  ].join("\n");
  expect(readImports(text)).toEqual([]);
});
