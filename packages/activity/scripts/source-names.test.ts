import { expect, test } from "bun:test";
import { realpathSync } from "node:fs";
import { dirname, join, relative } from "node:path";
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

// tsgo checks each root file of the tsconfig.json it reads, and `--showConfig` lists those roots
// from the same parse without building the program. The native binary is the one the package's
// `tsgo` command runs; calling it directly skips the `bun x` and Node.js launchers.
test("tsgo takes every TypeScript file that the tsconfig.json include list matches as a file to check", async () => {
  expect(typeScriptMatches.length).toBeGreaterThan(0);
  const preview = dirname(Bun.resolveSync("@typescript/native-preview/package.json", root));
  // The package exports no path to its binary; its own launcher finds the binary with this file.
  const { default: tsgoPath }: { default: () => string } = await import(
    join(preview, "lib", "getExePath.js")
  );
  const shown = Bun.spawnSync([tsgoPath(), "--showConfig"], { cwd: root });
  expect(shown.stderr.toString()).toBe("");
  expect(shown.exitCode).toBe(0);
  const { files } = JSON.parse(shown.stdout.toString()) as { files?: string[] };
  expect(files?.length).toBeGreaterThan(0);
  const checked = new Set(files?.map((file) => realpathSync(join(root, file))));
  const unchecked = typeScriptMatches
    .map((file) => realpathSync(file))
    .filter((file) => !checked.has(file))
    .map((file) => relative(root, file));
  expect(unchecked).toEqual([]);
});

const texts = new Map<string, string>();
const parsed = new Map<string, ts.SourceFile>();

// The TypeScript files whose text holds one of `marks`, each read and parsed once for every check.
function sourcesHolding(...marks: string[]): ts.SourceFile[] {
  const found: ts.SourceFile[] = [];
  for (const file of typeScriptMatches) {
    const text = texts.get(file) ?? ts.sys.readFile(file) ?? "";
    texts.set(file, text);
    if (!marks.some((mark) => text.includes(mark))) continue;
    const source =
      parsed.get(file) ?? ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
    parsed.set(file, source);
    found.push(source);
  }
  return found;
}

const at = (node: ts.Node) =>
  `${relative(root, node.getSourceFile().fileName)}:${node.getSourceFile().getLineAndCharacterOfPosition(node.getStart()).line + 1}`;

const fixtureMakers = ["temporaryDirectories", "temporaryDirectory"];

// The fixture function that a call calls, found by name, under a renamed import and through a
// namespace import of the fixture's module.
function fixtureMakerOf(source: ts.SourceFile): (node: ts.Node) => string | undefined {
  const renamed = new Map<string, string>();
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
      for (const element of bindings.elements) {
        const name = (element.propertyName ?? element.name).text;
        if (fixtureMakers.includes(name)) renamed.set(element.name.text, name);
      }
  }
  return (node) => {
    if (!ts.isCallExpression(node)) return undefined;
    const callee = node.expression;
    if (ts.isIdentifier(callee))
      return fixtureMakers.includes(callee.text) ? callee.text : renamed.get(callee.text);
    return ts.isPropertyAccessExpression(callee) &&
      ts.isIdentifier(callee.expression) &&
      namespaces.has(callee.expression.text) &&
      fixtureMakers.includes(callee.name.text)
      ? callee.name.text
      : undefined;
  };
}

// An SQLite file on the shared disk waits for each fsync in the test's own thread, and a busy
// disk then sets the row's time. So each temporary directory of a test names its root: in
// memory (`memoryRoot`), or the module root (`bunModuleRoot`) for a file that Bun must import.
test("every temporary directory of a test names its root", () => {
  const calls: string[] = [];
  const unrooted: string[] = [];
  for (const source of sourcesHolding("temporaryDirector", "temporary-directories")) {
    const makerOf = fixtureMakerOf(source);
    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node) && makerOf(node) !== undefined) {
        calls.push(at(node));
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
        if (!rooted) unrooted.push(at(node));
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  expect(calls.length).toBeGreaterThan(0);
  expect(unrooted).toEqual([]);
});

// A call of one of `names`: by a name itself, as a method (`fs.rmSync`, `promises.mkdtemp`), or
// under the local name of a named import of it from Node's file-system modules.
function callsOf(source: ts.SourceFile, names: readonly string[]) {
  const local = new Set(names);
  for (const statement of source.statements) {
    if (
      !ts.isImportDeclaration(statement) ||
      !ts.isStringLiteral(statement.moduleSpecifier) ||
      !/^(node:)?fs(\/promises)?$/.test(statement.moduleSpecifier.text)
    )
      continue;
    const bindings = statement.importClause?.namedBindings;
    if (bindings && ts.isNamedImports(bindings))
      for (const element of bindings.elements)
        if (names.includes((element.propertyName ?? element.name).text))
          local.add(element.name.text);
  }
  return (node: ts.Node): node is ts.CallExpression =>
    ts.isCallExpression(node) &&
    (ts.isIdentifier(node.expression)
      ? local.has(node.expression.text)
      : ts.isPropertyAccessExpression(node.expression) &&
        names.includes(node.expression.name.text));
}

// The name that a declaration or an assignment keeps a value in, through `await`, parentheses and
// either branch of a conditional.
function keeper(value: ts.Node): ts.Identifier | undefined {
  let node = value;
  while (
    ts.isAwaitExpression(node.parent) ||
    ts.isParenthesizedExpression(node.parent) ||
    (ts.isConditionalExpression(node.parent) && node !== node.parent.condition)
  )
    node = node.parent;
  const { parent } = node;
  if (
    ts.isVariableDeclaration(parent) &&
    parent.initializer === node &&
    ts.isIdentifier(parent.name)
  )
    return parent.name;
  if (
    ts.isBinaryExpression(parent) &&
    parent.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
    parent.right === node &&
    ts.isIdentifier(parent.left)
  )
    return parent.left;
  return undefined;
}

// The function, block or file whose declaration the name `node` reads: the file when none
// declares it.
function scopeOf(node: ts.Identifier): ts.Node {
  for (let scope = node.parent; scope !== undefined; scope = scope.parent) {
    if (
      ts.isFunctionLike(scope) &&
      scope.parameters.some((given) => ts.isIdentifier(given.name) && given.name.text === node.text)
    )
      return scope;
    if (
      (ts.isBlock(scope) || ts.isSourceFile(scope)) &&
      scope.statements.some(
        (statement) =>
          ts.isVariableStatement(statement) &&
          statement.declarationList.declarations.some(
            (declared) => ts.isIdentifier(declared.name) && declared.name.text === node.text
          )
      )
    )
      return scope;
  }
  return node.getSourceFile();
}

function enclosingFunction(node: ts.Node): ts.SignatureDeclaration | undefined {
  for (let scope = node.parent; scope !== undefined; scope = scope.parent)
    if (ts.isFunctionLike(scope)) return scope;
  return undefined;
}

// `describe` for `describe(title, body)`, `describe.skip(...)` and `describe.each(rows)(...)`.
function calleeRoot(call: ts.CallExpression): string | undefined {
  let callee = call.expression;
  while (ts.isPropertyAccessExpression(callee) || ts.isCallExpression(callee))
    callee = callee.expression;
  return ts.isIdentifier(callee) ? callee.text : undefined;
}

// A folder that a test makes with mkdtemp and never removes is left behind, and no row fails:
// these targets do not turn on the runner's empty-TMPDIR check, and no check reads /dev/shm, where
// `memoryRoot()` folders are. So each mkdtemp makes its folder in a folder of the
// temporary-directories fixture, which removes it, or keeps the folder in a name and removes it
// with `rm` or `rmSync` in that name's own scope. Test code (a file Bun runs as a test, a fixture
// file, or a file that imports `bun:test` or the test fixtures) makes none at module scope or in a
// `describe` body: Bun runs those in a `bun test -t` run that selects none of their rows, and then
// runs no hook there, so a removal in a hook never runs.
test("every folder made with mkdtemp is in a fixture's folder or removed in its own scope, and none at a test's module scope", () => {
  const made: string[] = [];
  const kept: string[] = [];
  for (const source of sourcesHolding("mkdtemp")) {
    const testCode =
      /([._](test|spec)\.[cm]?[jt]sx?|fixture[^/]*)$/.test(source.fileName) ||
      source.statements.some(
        (statement) =>
          ts.isImportDeclaration(statement) &&
          ts.isStringLiteral(statement.moduleSpecifier) &&
          /^(bun:test$|@legion\/test-fixtures\/)/.test(statement.moduleSpecifier.text)
      );
    const makerOf = fixtureMakerOf(source);
    const isMkdtemp = callsOf(source, ["mkdtemp", "mkdtempSync"]);
    const isRemoval = callsOf(source, ["rm", "rmSync"]);
    const folders = new Set<string>();
    const folderMakers = new Set<string>();
    const mkdtemps: ts.CallExpression[] = [];
    const removed: ts.Identifier[] = [];
    const names: ts.Identifier[] = [];
    const visit = (node: ts.Node): void => {
      const maker = makerOf(node);
      const name = maker === undefined ? undefined : keeper(node);
      if (name !== undefined)
        (maker === "temporaryDirectory" ? folders : folderMakers).add(name.text);
      if (isMkdtemp(node)) mkdtemps.push(node);
      const [first] = isRemoval(node) ? node.arguments : [];
      if (first !== undefined && ts.isIdentifier(first)) removed.push(first);
      if (ts.isIdentifier(node)) names.push(node);
      ts.forEachChild(node, visit);
    };
    visit(source);
    for (const call of mkdtemps) {
      made.push(at(call));
      let base = call.arguments[0];
      if (
        base !== undefined &&
        ts.isCallExpression(base) &&
        (ts.isIdentifier(base.expression)
          ? base.expression.text === "join"
          : ts.isPropertyAccessExpression(base.expression) && base.expression.name.text === "join")
      )
        base = base.arguments[0];
      if (
        base !== undefined &&
        ((ts.isIdentifier(base) && folders.has(base.text)) ||
          (ts.isCallExpression(base) &&
            ts.isIdentifier(base.expression) &&
            folderMakers.has(base.expression.text)))
      )
        continue;
      const body = enclosingFunction(call);
      if (testCode && body === undefined) {
        kept.push(`${at(call)} makes its folder at module scope`);
        continue;
      }
      if (
        testCode &&
        body !== undefined &&
        ts.isCallExpression(body.parent) &&
        body.parent.arguments.some((given) => given === body) &&
        calleeRoot(body.parent) === "describe"
      ) {
        kept.push(`${at(call)} makes its folder in a describe body`);
        continue;
      }
      const name = keeper(call);
      if (name === undefined) {
        kept.push(`${at(call)} keeps its folder in no name`);
        continue;
      }
      // The name, and each name that a declaration or an assignment copies it to.
      const holders = [{ text: name.text, scope: scopeOf(name) }];
      for (let index = 0; index < holders.length; index += 1)
        for (const use of names) {
          const copy = use.text === holders[index]?.text ? keeper(use) : undefined;
          if (copy === undefined || scopeOf(use) !== holders[index]?.scope) continue;
          const scope = scopeOf(copy);
          if (!holders.some((held) => held.text === copy.text && held.scope === scope))
            holders.push({ text: copy.text, scope });
        }
      if (
        !removed.some((use) =>
          holders.some((held) => held.text === use.text && held.scope === scopeOf(use))
        )
      )
        kept.push(
          `${at(call)} keeps its folder in ${name.text}, which nothing in its scope removes`
        );
    }
  }
  expect(made.length).toBeGreaterThan(0);
  expect(kept).toEqual([]);
});
