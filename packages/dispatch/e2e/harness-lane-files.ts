import { readFileSync } from "node:fs";
import { join, resolve } from "node:path";
import ts from "typescript";
import {
  collectedDirectory,
  collectedTestFile,
  sourceFiles,
} from "../web/src/__tests__/source-files";
import { relativeImport, resolveRelative } from "../web/src/__tests__/source-imports";

function readHarnessFiles(dispatchDir: string): string[] {
  const files = sourceFiles(join(dispatchDir, "e2e/__tests__"), {
    directory: collectedDirectory,
    file: (name) => /\.tsx?$/i.test(name) || collectedTestFile.test(name),
  }).map((file) => `e2e/__tests__/${file}`);
  const paths = new Set(files);
  const driverRoots = new Set<string>();
  const edges = new Map<string, string[]>();
  const importers = new Map<string, string[]>();
  for (const file of files) {
    const source = ts.createSourceFile(
      file,
      readFileSync(join(dispatchDir, file), "utf8"),
      ts.ScriptTarget.Latest,
      true
    );
    const dependencies: string[] = [];
    const visit = (node: ts.Node): void => {
      const specifier = relativeImport(node);
      if (specifier !== undefined) dependencies.push(specifier);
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
      ts.forEachChild(node, visit);
    };
    visit(source);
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

const byDirectory = new Map<string, readonly string[]>();

/** Harness files that remain in test:harness, including helpers shared with a driver. */
export function staysHarnessFiles(dispatchDir: string): readonly string[] {
  const directory = resolve(dispatchDir);
  let files = byDirectory.get(directory);
  if (files === undefined) {
    files = readHarnessFiles(directory);
    byDirectory.set(directory, files);
  }
  return files;
}
