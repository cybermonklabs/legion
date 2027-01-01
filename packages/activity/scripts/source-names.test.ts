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
