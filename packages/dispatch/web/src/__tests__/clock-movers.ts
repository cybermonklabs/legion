import { readFileSync } from "node:fs";
import { join } from "node:path";
import ts from "typescript";
import { collectedTestFile } from "./source-files";
import { relativeImport, resolveRelative } from "./source-imports";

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

export function propertyReceiver(expression: ts.Expression): ts.Expression | undefined {
  return ts.isPropertyAccessExpression(expression) || ts.isElementAccessExpression(expression)
    ? expression.expression
    : undefined;
}

export function visitSource(node: ts.Node, visit: (node: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => visitSource(child, visit));
}

export function parseSource(file: string, source: string): ts.SourceFile {
  return ts.createSourceFile(file, source, ts.ScriptTarget.Latest, true);
}

function directlyMovesClock(call: ts.CallExpression): boolean {
  const name = memberName(call.expression);
  if (name && clockCall.test(name)) return true;
  if (name !== "spyOn") return false;
  const [clock, method] = call.arguments;
  return (
    clock !== undefined &&
    ts.isIdentifier(clock) &&
    (clock.text === "Date" || clock.text === "performance") &&
    method !== undefined &&
    ts.isStringLiteralLike(method) &&
    method.text === "now"
  );
}

export type ClockMoverFacts = { imports: string[]; moves: boolean };

export function clockMoverFacts(
  source: ts.SourceFile,
  inspect?: (node: ts.Node) => void
): ClockMoverFacts {
  const imports: string[] = [];
  let moves = false;
  visitSource(source, (node) => {
    const specifier = relativeImport(node);
    if (specifier !== undefined) imports.push(specifier);
    if (!moves && ts.isCallExpression(node) && directlyMovesClock(node)) moves = true;
    inspect?.(node);
  });
  return { imports, moves };
}

export function findClockMoversInVirtualFiles(files: ReadonlyMap<string, string>): string[] {
  const facts = new Map<string, ClockMoverFacts>();
  for (const [file, source] of files) {
    facts.set(file, clockMoverFacts(parseSource(file, source)));
  }
  return findClockMoversInFacts(facts);
}

export function findClockMoversInFacts(facts: ReadonlyMap<string, ClockMoverFacts>): string[] {
  const tests = [...facts.keys()].filter((file) => collectedTestFile.test(file));
  const testSide = new Set(
    [...facts.keys()].filter(
      (file) => collectedTestFile.test(file) || /(?:^|\/)__tests__\/|fixture/i.test(file)
    )
  );
  const edges = new Map<string, string[]>();
  for (const [file, { imports }] of facts) {
    edges.set(
      file,
      imports.flatMap((specifier) => {
        const resolved = resolveRelative(file, specifier, facts);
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
  const product = new Set([...facts.keys()].filter((file) => !testModules.has(file)));
  for (const file of product) {
    for (const imported of edges.get(file) ?? []) {
      if (!testSide.has(imported)) product.add(imported);
    }
  }
  for (const file of product) testModules.delete(file);

  const moves = new Set<string>();
  const importers = new Map<string, string[]>();
  for (const file of testModules) {
    if (facts.get(file)?.moves) moves.add(file);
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
  // census: checks how source is written: reads the clock-moving test files that setup.ts lists in its head comment
  const files = parseListedClockMovers(readFileSync(join(import.meta.dir, "setup.ts"), "utf8"));
  if (files.length === 0) {
    console.error("setup.ts lists no clock-moving web unit test files");
    process.exitCode = 1;
  } else {
    console.log(files.join("\n"));
  }
}
