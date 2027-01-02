import { expect, test } from "bun:test";
import { realpathSync } from "node:fs";
import { dirname, join, relative } from "node:path";
import ts from "typescript";

const root = realpathSync(join(import.meta.dir, ".."));
// The tsgo that `bun x tsgo` runs is a script that finds the native program and hands it the
// command; asking that package's own finder for the program starts no second runtime. The
// package exports no path to its finder, so it loads from the package's directory.
const tsgoPackage = dirname(Bun.resolveSync("@typescript/native-preview/package.json", root));
const { default: tsgoProgram }: { default: () => string } = await import(
  join(tsgoPackage, "lib/getExePath.js")
);
const searches: Parameters<typeof ts.sys.readDirectory>[] = [];
const typeScriptMatches: string[] = [];
const { config } = ts.readConfigFile(join(root, "tsconfig.json"), ts.sys.readFile);
ts.parseJsonConfigFileContent(
  config,
  {
    ...ts.sys,
    readDirectory: (...search: Parameters<typeof ts.sys.readDirectory>) => {
      searches.push(search);
      const files = ts.sys.readDirectory(...search);
      typeScriptMatches.push(...files.filter((file) => !file.endsWith(ts.Extension.Json)));
      return files;
    },
  },
  root
);

test("every entry of the tsconfig.json include list matches a TypeScript file", () => {
  expect(searches).toHaveLength(1);
  const [path, extensions, excludes] = searches[0] ?? [];
  const empty = (config.include as string[]).filter(
    (entry) =>
      !ts.sys
        .readDirectory(path ?? root, extensions, excludes, [entry])
        .some((file) => !file.endsWith(ts.Extension.Json))
  );
  expect(empty).toEqual([]);
});

// tsgo prints its own expansion of the include list as `files` with `--showConfig`, and builds no
// program for it: the row's time is tsgo's start and one walk of the included directories, not a
// parse of every file the program reaches. Each of those files is a root of the program tsgo checks.
test("tsgo checks every file that the tsconfig.json include list matches", async () => {
  expect(typeScriptMatches.length).toBeGreaterThan(0);
  const config = Bun.spawn([tsgoProgram(), "--showConfig"], {
    cwd: root,
    stdout: "pipe",
    stderr: "pipe",
  });
  const [stdout, stderr, exitCode] = await Promise.all([
    new Response(config.stdout).text(),
    new Response(config.stderr).text(),
    config.exited,
  ]);
  expect(stderr).toBe("");
  expect(exitCode).toBe(0);
  const { files }: { files: string[] } = JSON.parse(stdout);
  const checked = new Set(files.map((file) => realpathSync(join(root, file))));
  const unchecked = typeScriptMatches
    .map((file) => realpathSync(file))
    .filter((file) => !checked.has(file))
    .map((file) => relative(root, file));
  expect(unchecked).toEqual([]);
});

// An SQLite file on the shared disk waits for each fsync in the test's own thread, and a busy
// disk then sets the row's time. So each temporary directory of a test names its root: in
// memory (`memoryRoot`), or the module root (`bunModuleRoot`) for a file that Bun must import.
// The check finds the two functions by name, under a renamed import and through a namespace
// import of their module.
test("every temporary directory of a test names its root", () => {
  const makers = ["temporaryDirectories", "temporaryDirectory"];
  const calls: string[] = [];
  const unrooted: string[] = [];
  for (const file of typeScriptMatches) {
    const text = ts.sys.readFile(file) ?? "";
    if (!text.includes("temporaryDirector") && !text.includes("temporary-directories")) continue;
    const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
    const renamed = new Set<string>();
    const namespaces = new Set<string>();
    for (const statement of source.statements) {
      if (
        !ts.isImportDeclaration(statement) ||
        !ts.isStringLiteral(statement.moduleSpecifier) ||
        statement.moduleSpecifier.text !== "@legion/test-fixtures/temporary-directories"
      )
        continue;
      const bindings = statement.importClause?.namedBindings;
      if (bindings && ts.isNamespaceImport(bindings)) namespaces.add(bindings.name.text);
      if (bindings && ts.isNamedImports(bindings))
        for (const element of bindings.elements)
          if (makers.includes((element.propertyName ?? element.name).text))
            renamed.add(element.name.text);
    }
    const visit = (node: ts.Node): void => {
      if (
        ts.isCallExpression(node) &&
        (ts.isIdentifier(node.expression)
          ? makers.includes(node.expression.text) || renamed.has(node.expression.text)
          : ts.isPropertyAccessExpression(node.expression) &&
            ts.isIdentifier(node.expression.expression) &&
            namespaces.has(node.expression.expression.text) &&
            makers.includes(node.expression.name.text))
      ) {
        const { line } = source.getLineAndCharacterOfPosition(node.getStart());
        const at = `${relative(root, file)}:${line + 1}`;
        calls.push(at);
        const options = node.arguments[1];
        const rooted =
          options !== undefined &&
          ts.isObjectLiteralExpression(options) &&
          options.properties.some(
            (property) =>
              property.name !== undefined &&
              ts.isIdentifier(property.name) &&
              property.name.text === "root" &&
              !(
                ts.isPropertyAssignment(property) &&
                ((ts.isIdentifier(property.initializer) &&
                  property.initializer.text === "undefined") ||
                  ts.isVoidExpression(property.initializer))
              )
          );
        if (!rooted) unrooted.push(at);
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  expect(calls.length).toBeGreaterThan(0);
  expect(unrooted).toEqual([]);
});

// A store test sends SQL to a test ClickHouse and skips without its URL. Only bun_test_clickhouse
// gives it a URL, and that target takes a test file by its name, so a store test under another
// name, such as *.clickhouse.test.tsx or *-clickhouse.test.ts, skips in every CI run. A file is a
// store test when its code names storeTest or either URL variable (an import, a call, a read of
// the environment). A name as the key of an object literal (a test's own settings), or within a
// longer string or a template, is not such a use.
const storeNames = new Set([
  "ACTIVITY_TEST_CLICKHOUSE_URL",
  "ACTIVITY_TEST_STORE_URL",
  "storeTest",
]);

function isStoreTest(file: string, text: string) {
  if (![...storeNames].some((name) => text.includes(name))) return false;
  const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  let uses = false;
  const visit = (node: ts.Node): void => {
    if (
      (ts.isIdentifier(node) || ts.isStringLiteral(node)) &&
      storeNames.has(node.text) &&
      !(ts.isPropertyAssignment(node.parent) && node.parent.name === node)
    )
      uses = true;
    ts.forEachChild(node, visit);
  };
  visit(source);
  return uses;
}

const misnamed = (files: readonly string[]) =>
  files.filter((file) => !file.endsWith(".clickhouse.test.ts"));

test("a store test under a name that bun_test_clickhouse does not take is misnamed", () => {
  const files: Record<string, string> = {
    "server/a.clickhouse.test.tsx":
      'import { storeTest } from "./store-fixture.test-helper";\nstoreTest("reads", () => {});\n',
    "server/b-clickhouse.test.ts": "const url = process.env.ACTIVITY_TEST_CLICKHOUSE_URL;\n",
    "web/src/c.test.tsx": 'const url = process.env["ACTIVITY_TEST_STORE_URL"];\n',
    "server/d.clickhouse.test.ts": "const url = process.env.ACTIVITY_TEST_STORE_URL;\n",
    "server/e.test.ts": 'const settings = { ACTIVITY_TEST_STORE_URL: "http://127.0.0.1:1/" };\n',
    "server/f.test.ts": 'const line = "run it with ACTIVITY_TEST_STORE_URL set";\n',
  };
  const store = Object.keys(files).filter((file) => isStoreTest(file, files[file] ?? ""));
  expect(store).toEqual([
    "server/a.clickhouse.test.tsx",
    "server/b-clickhouse.test.ts",
    "web/src/c.test.tsx",
    "server/d.clickhouse.test.ts",
  ]);
  expect(misnamed(store)).toEqual([
    "server/a.clickhouse.test.tsx",
    "server/b-clickhouse.test.ts",
    "web/src/c.test.tsx",
  ]);
});

test("every test file that names storeTest or a test ClickHouse URL is named *.clickhouse.test.ts", () => {
  const self = relative(root, realpathSync(import.meta.path));
  const store = typeScriptMatches
    .map((match) => relative(root, realpathSync(match)))
    .filter((file) => /\.test\.tsx?$/.test(file) && file !== self)
    .filter((file) => isStoreTest(file, ts.sys.readFile(join(root, file)) ?? ""));
  expect(store.length - misnamed(store).length).toBeGreaterThan(0);
  expect(misnamed(store)).toEqual([]);
});
