import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import { sourceFiles } from "../../../e2e/source-files";

export const collectedTestFile = /[._](?:test|spec)\.(?:ts|tsx|js|jsx|mjs|cjs|mts|cts)$/i;
const clockCall = /^(?:useFakeTimers|advanceTimers\w*|run\w*Timers\w*|setSystemTime)$/;
const typescriptFile = /\.tsx?$/i;

export function memberName(expression: ts.Expression): string | undefined {
  if (ts.isIdentifier(expression)) return expression.text;
  if (ts.isPropertyAccessExpression(expression)) return expression.name.text;
  if (
    ts.isElementAccessExpression(expression) &&
    ts.isStringLiteral(expression.argumentExpression)
  ) {
    return expression.argumentExpression.text;
  }
  return undefined;
}

export function visitSource(node: ts.Node, visit: (node: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => visitSource(child, visit));
}

export function parseSource(file: string, source: string): ts.SourceFile {
  return ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true);
}

export function relativeImports(source: ts.SourceFile): string[] {
  const imports: string[] = [];
  visitSource(source, (node) => {
    let specifier: ts.Expression | undefined;
    if (ts.isImportDeclaration(node) && !node.importClause?.isTypeOnly) {
      specifier = node.moduleSpecifier;
    } else if (ts.isExportDeclaration(node) && !node.isTypeOnly) {
      specifier = node.moduleSpecifier;
    } else if (
      ts.isCallExpression(node) &&
      (node.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(node.expression) && node.expression.text === "require"))
    ) {
      specifier = node.arguments[0];
    }
    if (specifier && ts.isStringLiteralLike(specifier) && /^\.\.?\//.test(specifier.text)) {
      imports.push(specifier.text);
    }
  });
  return imports;
}

export function resolveRelative(
  file: string,
  specifier: string,
  files: { has(name: string): boolean }
): string | undefined {
  const path = posix.join(posix.dirname(file), specifier).replace(/\/$/, "");
  const typed = path.replace(/\.jsx?$/i, (extension) => (extension.length === 4 ? ".tsx" : ".ts"));
  return [path, typed, `${path}.ts`, `${path}.tsx`, `${path}/index.ts`, `${path}/index.tsx`].find(
    (name) => files.has(name)
  );
}

/** Harness files that remain in test:harness, including helpers shared with a driver. */
export function staysHarnessFiles(dispatchDir: string): string[] {
  const files = sourceFiles(join(dispatchDir, "e2e/__tests__"), {
    directory: (name) => name !== "node_modules" && !name.startsWith("."),
    file: (name) => typescriptFile.test(name) || collectedTestFile.test(name),
  }).map((file) => `e2e/__tests__/${file}`);
  const paths = new Set(files);
  const driverRoots = new Set<string>();
  const edges = new Map<string, string[]>();
  const importers = new Map<string, string[]>();
  for (const file of files) {
    const source = parseSource(file, readFileSync(join(dispatchDir, file), "utf8"));
    const dependencies = relativeImports(source);
    visitSource(source, (node) => {
      if (
        (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) &&
        /acceptance\//.test(node.text)
      )
        driverRoots.add(file);
      if (ts.isNewExpression(node) && node.expression.getText(source) === "URL") {
        const [url, base] = node.arguments ?? [];
        if (
          url &&
          ts.isStringLiteralLike(url) &&
          /^\.\.?\//.test(url.text) &&
          base?.getText(source) === "import.meta.url"
        )
          dependencies.push(url.text);
      }
    });
    const resolved = dependencies.flatMap((specifier) => {
      const dependency = resolveRelative(file, specifier, paths);
      return dependency === undefined ? [] : [dependency];
    });
    edges.set(file, resolved);
    for (const dependency of resolved) {
      const current = importers.get(dependency);
      if (current) current.push(file);
      else importers.set(dependency, [file]);
    }
  }
  // Some test rows reach the driver path through their fixture rather than naming it.
  for (const file of driverRoots) {
    for (const importer of importers.get(file) ?? []) driverRoots.add(importer);
  }
  for (const file of files) {
    if (/\/unit-repeat(?:-budgets)?\.test\.ts$/.test(file)) driverRoots.add(file);
  }
  const driverFiles = new Set(driverRoots);
  for (const file of driverFiles) {
    for (const dependency of edges.get(file) ?? []) driverFiles.add(dependency);
  }
  const stays = new Set(
    files.filter(
      (file) => !driverRoots.has(file) && (collectedTestFile.test(file) || !driverFiles.has(file))
    )
  );
  for (const file of stays) {
    for (const dependency of edges.get(file) ?? []) {
      if (!driverRoots.has(dependency)) stays.add(dependency);
    }
  }
  return files.filter((file) => stays.has(file));
}

function directMover(source: ts.SourceFile): boolean {
  let moves = false;
  visitSource(source, (node) => {
    if (moves || !ts.isCallExpression(node)) return;
    const name = memberName(node.expression);
    if (name && clockCall.test(name)) moves = true;
    if (name !== "spyOn") return;
    const [clock, method] = node.arguments;
    if (
      clock &&
      ts.isIdentifier(clock) &&
      (clock.text === "Date" || clock.text === "performance") &&
      method &&
      ts.isStringLiteralLike(method) &&
      method.text === "now"
    )
      moves = true;
  });
  return moves;
}

export function findClockMoversInVirtualFiles(files: ReadonlyMap<string, string>): string[] {
  return findClockMoversInSources(
    new Map([...files].map(([file, source]) => [file, parseSource(file, source)]))
  );
}

export function findClockMoversInSources(sources: ReadonlyMap<string, ts.SourceFile>): string[] {
  const tests = [...sources.keys()].filter((file) => collectedTestFile.test(file));
  const testSide = new Set(
    [...sources.keys()].filter(
      (file) => collectedTestFile.test(file) || /(?:^|\/)__tests__\/|fixture/i.test(file)
    )
  );
  const edges = new Map<string, string[]>();
  for (const [file, source] of sources) {
    edges.set(
      file,
      relativeImports(source).flatMap((specifier) => {
        const resolved = resolveRelative(file, specifier, sources);
        return resolved === undefined ? [] : [resolved];
      })
    );
  }
  const testModules = new Set(testSide);
  for (const file of testModules) {
    for (const imported of edges.get(file) ?? []) {
      if (typescriptFile.test(imported)) testModules.add(imported);
    }
  }
  // Ordinary source files also appear in a test's import tree. Only follow plain
  // .ts/.tsx helpers that are private to tests, even when several helpers form a cycle.
  const product = new Set([...sources.keys()].filter((file) => !testModules.has(file)));
  for (const file of product) {
    for (const imported of edges.get(file) ?? []) {
      if (!testSide.has(imported)) product.add(imported);
    }
  }
  for (const file of product) testModules.delete(file);

  const moves = new Set<string>();
  const importers = new Map<string, string[]>();
  for (const file of testModules) {
    const source = sources.get(file);
    if (source && directMover(source)) moves.add(file);
    for (const imported of edges.get(file) ?? []) {
      if (!testModules.has(imported)) continue;
      const current = importers.get(imported);
      if (current) current.push(file);
      else importers.set(imported, [file]);
    }
  }
  // Follow incoming edges from evidence of a move, so a cycle cannot hide a mover.
  for (const file of moves) {
    for (const importer of importers.get(file) ?? []) moves.add(importer);
  }
  return tests.filter((file) => moves.has(file)).sort();
}

export function findClockMoverFiles(webSrcDir: string): string[] {
  const files = sourceFiles(webSrcDir, {
    directory: (name) => name !== "node_modules" && !name.startsWith("."),
    file: (name) => typescriptFile.test(name) || collectedTestFile.test(name),
  });
  return findClockMoversInSources(
    new Map(
      files.map((file) => {
        const path = join(webSrcDir, file);
        return [`web/src/${file}`, parseSource(path, readFileSync(path, "utf8"))];
      })
    )
  );
}

export function parseListedClockMovers(setupSource: string): string[] {
  const files: string[] = [];
  let inList = false;
  for (const line of setupSource.split(/\r?\n/)) {
    if (!line.startsWith("//") && line.trim() !== "") break;
    if (/^\/\/ Clock-moving web unit test files\b/.test(line)) inList = true;
    else if (inList) {
      if (!line.startsWith("//") || /^\/\/ End\b/.test(line)) break;
      const file = /^\/\/ - (web\/src\/\S+)\s*$/.exec(line)?.[1];
      if (file) files.push(file);
    }
  }
  return files;
}

if (import.meta.main && process.argv.includes("--listed")) {
  const files = parseListedClockMovers(readFileSync(join(import.meta.dir, "setup.ts"), "utf8"));
  if (files.length === 0) {
    console.error("setup.ts lists no clock-moving web unit test files");
    process.exitCode = 1;
  } else {
    console.log(files.join("\n"));
  }
}
