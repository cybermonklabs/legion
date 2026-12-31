import { expect, test } from "bun:test";
import { realpathSync } from "node:fs";
import { join, relative } from "node:path";
import ts from "typescript";

const root = realpathSync(join(import.meta.dir, ".."));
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

test("tsgo checks every file that the tsconfig.json include list matches", () => {
  expect(typeScriptMatches.length).toBeGreaterThan(0);
  const listing = Bun.spawnSync(
    [process.execPath, "x", "--no-install", "tsgo", "--noEmit", "--listFilesOnly"],
    { cwd: root }
  );
  expect(listing.stderr.toString()).toBe("");
  expect(listing.exitCode).toBe(0);
  const checked = new Set(
    listing.stdout
      .toString()
      .split("\n")
      .filter((file) => file.startsWith("/"))
      .map((file) => realpathSync(file))
  );
  const unchecked = typeScriptMatches
    .map((file) => realpathSync(file))
    .filter((file) => !checked.has(file))
    .map((file) => relative(root, file));
  expect(unchecked).toEqual([]);
});

// An SQLite file on the shared disk waits for each fsync in the test's own thread, and a busy
// disk then sets the row's time. So each temporary directory of a test names its root: in
// memory (`memoryRoot`), or the module root (`bunModuleRoot`) for a file that Bun must import.
test("every temporary directory of a test names its root", () => {
  const calls: string[] = [];
  const unrooted: string[] = [];
  for (const file of typeScriptMatches) {
    const text = ts.sys.readFile(file) ?? "";
    if (!text.includes("temporaryDirector")) continue;
    const source = ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
    const visit = (node: ts.Node): void => {
      if (
        ts.isCallExpression(node) &&
        ts.isIdentifier(node.expression) &&
        ["temporaryDirectories", "temporaryDirectory"].includes(node.expression.text)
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
              property.name.text === "root"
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
