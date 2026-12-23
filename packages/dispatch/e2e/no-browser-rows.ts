import { dirname, join } from "node:path";
import * as ts from "typescript";

import { sourceFiles } from "./source-files";

export type SuiteRow = {
  file: string;
  line: number;
  title: string;
  fixtures: string[];
};

export type Exemption = {
  file: string;
  title: string;
  reason: string;
};

export type StaleExemption = {
  exemption: Exemption;
  why: string;
};

const githubBodiesReason =
  "the claim is the listener of this suite's events run as the run starts it: the `envoy-listener` built from the head, started by `e2e/run-github-listener.sh` with `ENVOY_GITHUB_BODIES=on` from the run's `DISPATCH_E2E_GITHUB_BODIES=1`, storing GitHub's body on the stack's own JetStream, with the same rows run against a listener built before the bodies as their control (`//packages/dispatch:e2e_github_bodies`); a bun test has no listener and no JetStream, and the Go tests of packages/envoy hold the route, the envelope and one kind through the listener binary, each on a bus of its own, never the listener this suite's run starts";

export const exemptions: readonly Exemption[] = [
  {
    file: "artifact-dry-run.e2e.ts",
    title: "combination",
    reason:
      "`dispatch artifact --dry-run` is held to the call, each run of the real command its own process against a real Dispatch, over every row of api/testdata/text-refusals.json: a bun test has only a fake Dispatch and a Go test has no command, so no other layer holds both halves of the claim",
  },
  {
    file: "reset.e2e.ts",
    title: '"a reset ends the backend of a reset its row gave up on, then empties the database"',
    reason:
      "the claim is `resetDatabase()` itself, the reset every row of this suite starts from: it asks the harness's real Dispatch to close its documents and empties a database that server migrated, under the harness psql session a worker holds; a bun test has no real Dispatch, no migrated database and no worker session, and a Go test has neither the harness nor its psql",
  },
  {
    file: "github-bodies.multiprocess.e2e.ts",
    title:
      '"EB-C1 each non-CI delivery is stored with GitHub\'s body byte for byte, or none with the bodies off"',
    reason: githubBodiesReason,
  },
  {
    file: "github-bodies.multiprocess.e2e.ts",
    title:
      '"EB-C2 a push past the hub\'s max payload is stored as its marker with the capped payload, answered 200"',
    reason: githubBodiesReason,
  },
  {
    file: "github-bodies.multiprocess.e2e.ts",
    title:
      '"EB-C3 a comment that mentions @legion is stored on its three topics with one body and one dedupe key"',
    reason: githubBodiesReason,
  },
];

const browserFixtures = new Set(["browser", "context", "page"]);

type RowCallee = "row" | "conditional";

function testTypeSymbol(program: ts.Program, directory: string): ts.Symbol {
  const checker = program.getTypeChecker();
  const resolved = ts.resolveModuleName(
    "@playwright/test",
    join(directory, "index.ts"),
    program.getCompilerOptions(),
    ts.sys
  );
  const path = resolved.resolvedModule?.resolvedFileName;
  const moduleFile = path === undefined ? undefined : program.getSourceFile(path);
  const moduleSymbol =
    moduleFile === undefined ? undefined : checker.getSymbolAtLocation(moduleFile);
  const exported =
    moduleSymbol === undefined
      ? undefined
      : checker.getExportsOfModule(moduleSymbol).find((symbol) => symbol.name === "TestType");
  if (exported === undefined) {
    throw new Error(
      "@playwright/test's TestType is no type of this scan's program, so no row could be read"
    );
  }
  return (exported.flags & ts.SymbolFlags.Alias) !== 0
    ? checker.getAliasedSymbol(exported)
    : exported;
}

function rowCalleeMembers(checker: ts.TypeChecker, testType: ts.Symbol): Map<ts.Symbol, RowCallee> {
  const members = new Map<ts.Symbol, RowCallee>();
  const record = (owner: ts.Type, name: string, callee: RowCallee): ts.Type | undefined => {
    const member = checker.getPropertyOfType(owner, name);
    if (member === undefined) return undefined;
    const type = checker.getTypeOfSymbol(member);
    const key = type.getSymbol();
    if (key !== undefined) members.set(key, callee);
    return type;
  };
  const declared = checker.getDeclaredTypeOfSymbol(testType);
  record(declared, "only", "row");
  record(declared, "skip", "conditional");
  record(declared, "fixme", "conditional");
  const fail = record(declared, "fail", "conditional");
  if (fail !== undefined) record(fail, "only", "row");
  if (members.size !== 5) {
    throw new Error(
      "@playwright/test's TestType gives this scan no distinct type for each of only, skip, " +
        `fixme, fail and fail.only (${members.size} of 5), so a row declared by a member of a ` +
        "test could go unread"
    );
  }
  return members;
}

type Scan = {
  checker: ts.TypeChecker;
  testType: ts.Symbol;
  members: ReadonlyMap<ts.Symbol, RowCallee>;
};

function holdsTestType(type: ts.Type, testType: ts.Symbol): boolean {
  if (type.getSymbol() === testType) return true;
  return type.isUnionOrIntersection() && type.types.some((part) => holdsTestType(part, testType));
}

function isTestType(expression: ts.Expression, scan: Scan): boolean {
  return holdsTestType(scan.checker.getTypeAtLocation(expression), scan.testType);
}

function rowCallee(expression: ts.Expression, scan: Scan): RowCallee | undefined {
  if (isTestType(expression, scan)) return "row";
  const member = scan.checker.getTypeAtLocation(expression).getSymbol();
  return member === undefined ? undefined : scan.members.get(member);
}

type RowCallback = ts.ArrowFunction | ts.FunctionExpression | ts.FunctionDeclaration;

type RowArgument =
  | { kind: "callback"; declaration: RowCallback }
  | { kind: "value" }
  | { kind: "unreadable" };

function boundFunction(name: ts.Identifier, checker: ts.TypeChecker): RowCallback | undefined {
  const symbol = checker.getSymbolAtLocation(name);
  if (symbol === undefined) return undefined;
  const bound =
    (symbol.flags & ts.SymbolFlags.Alias) !== 0 ? checker.getAliasedSymbol(symbol) : symbol;
  for (const declaration of bound.declarations ?? []) {
    if (ts.isFunctionDeclaration(declaration)) {
      if (declaration.body !== undefined) return declaration;
      continue;
    }
    if (!ts.isVariableDeclaration(declaration)) continue;
    if ((ts.getCombinedNodeFlags(declaration) & ts.NodeFlags.Const) === 0) continue;
    const initializer = declaration.initializer;
    if (
      initializer !== undefined &&
      (ts.isArrowFunction(initializer) || ts.isFunctionExpression(initializer))
    ) {
      return initializer;
    }
  }
  return undefined;
}

function mayBeCallable(expression: ts.Expression, checker: ts.TypeChecker): boolean {
  const type = checker.getTypeAtLocation(expression);
  const constituents = type.isUnion() ? type.types : [type];
  return constituents.some(
    (part) =>
      (part.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown)) !== 0 ||
      part.getCallSignatures().length > 0
  );
}

function rowArgument(expression: ts.Expression, checker: ts.TypeChecker): RowArgument {
  if (ts.isArrowFunction(expression) || ts.isFunctionExpression(expression)) {
    return { kind: "callback", declaration: expression };
  }
  if (ts.isIdentifier(expression)) {
    const declaration = boundFunction(expression, checker);
    if (declaration !== undefined) return { kind: "callback", declaration };
  }
  return mayBeCallable(expression, checker) ? { kind: "unreadable" } : { kind: "value" };
}

function fixturesOfCallback(callback: RowCallback): string[] {
  const [first, second] = callback.parameters;
  const parameter =
    first !== undefined && ts.isIdentifier(first.name) && first.name.text === "this"
      ? second
      : first;
  if (parameter === undefined || !ts.isObjectBindingPattern(parameter.name)) return [];
  const fixtures: string[] = [];
  for (const element of parameter.name.elements) {
    if (element.dotDotDotToken !== undefined) continue;
    const bound = element.propertyName ?? element.name;
    if (ts.isIdentifier(bound) || ts.isStringLiteral(bound)) fixtures.push(bound.text);
  }
  return fixtures;
}

function rowOfCall(
  call: ts.CallExpression,
  sourceFile: ts.SourceFile,
  file: string,
  scan: Scan
): SuiteRow | undefined {
  if (call.arguments.length < 2) return undefined;
  const callee = rowCallee(call.expression, scan);
  if (callee === undefined) return undefined;
  const [title, ...rest] = call.arguments;
  const body = rest
    .map((argument) => rowArgument(argument, scan.checker))
    .find((argument) => argument.kind !== "value");
  if (callee === "conditional" && rest.length === 1 && body === undefined) return undefined;
  return {
    file,
    line: sourceFile.getLineAndCharacterOfPosition(call.getStart(sourceFile)).line + 1,
    title: title.getText(sourceFile),
    fixtures: body?.kind === "callback" ? fixturesOfCallback(body.declaration) : [],
  };
}

function scanOptions(directory: string): ts.CompilerOptions {
  const path = ts.findConfigFile(directory, ts.sys.fileExists);
  if (path === undefined) throw new Error(`no tsconfig.json stands above ${directory}`);
  const unusable = (failure: ts.Diagnostic): Error =>
    new Error(
      `${path} is no configuration this scan can be built from: ` +
        ts.flattenDiagnosticMessageText(failure.messageText, " ")
    );
  const read = ts.readConfigFile(path, ts.sys.readFile);
  if (read.error !== undefined) throw unusable(read.error);
  const parsed = ts.parseJsonConfigFileContent(read.config, ts.sys, dirname(path));
  const [failed] = parsed.errors;
  if (failed !== undefined) throw unusable(failed);
  return parsed.options;
}

export function rowsOfFiles(directory: string, files: readonly string[]): SuiteRow[] {
  const program = ts.createProgram({
    rootNames: files.map((file) => join(directory, file)),
    options: scanOptions(directory),
  });
  const checker = program.getTypeChecker();
  const testType = testTypeSymbol(program, directory);
  const scan: Scan = { checker, testType, members: rowCalleeMembers(checker, testType) };
  const rows: SuiteRow[] = [];
  for (const file of files) {
    const path = join(directory, file);
    const sourceFile = program.getSourceFile(path);
    if (sourceFile === undefined) throw new Error(`${path} is no file of this scan's program`);
    const visit = (node: ts.Node): void => {
      if (ts.isCallExpression(node)) {
        const row = rowOfCall(node, sourceFile, file, scan);
        if (row !== undefined) rows.push(row);
      }
      ts.forEachChild(node, visit);
    };
    ts.forEachChild(sourceFile, visit);
  }
  return rows;
}

export function specFiles(directory: string): string[] {
  return sourceFiles(directory, {
    directory: (name) => name !== "node_modules" && name !== "test-results",
    file: (name) => name.endsWith(".e2e.ts"),
  });
}

function drivesBrowser(row: SuiteRow): boolean {
  return row.fixtures.some((fixture) => browserFixtures.has(fixture));
}

function rowKey(file: string, title: string): string {
  return `${file}\n${title}`;
}

export function unexplainedRows(
  rows: readonly SuiteRow[],
  exemptions: readonly Exemption[]
): SuiteRow[] {
  const exempted = new Set(exemptions.map((exemption) => rowKey(exemption.file, exemption.title)));
  return rows.filter((row) => !drivesBrowser(row) && !exempted.has(rowKey(row.file, row.title)));
}

export function staleExemptions(
  rows: readonly SuiteRow[],
  exemptions: readonly Exemption[]
): StaleExemption[] {
  const byKey = new Map<string, SuiteRow[]>();
  for (const row of rows) {
    const key = rowKey(row.file, row.title);
    const found = byKey.get(key);
    if (found === undefined) byKey.set(key, [row]);
    else found.push(row);
  }
  const stale: StaleExemption[] = [];
  for (const exemption of exemptions) {
    const matched = byKey.get(rowKey(exemption.file, exemption.title));
    if (matched === undefined) {
      stale.push({
        exemption,
        why:
          `no row of ${exemption.file} is titled ${exemption.title}, so this exemption names a ` +
          "row the suite no longer holds",
      });
    } else if (matched.every(drivesBrowser)) {
      stale.push({
        exemption,
        why:
          `${exemption.file} ${exemption.title} drives a browser now, so this exemption excuses ` +
          "a row that no longer needs it",
      });
    }
  }
  return stale;
}
