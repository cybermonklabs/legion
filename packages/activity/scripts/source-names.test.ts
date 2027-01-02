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
const wholeSources = new Map<string, ts.SourceFile>();
const markedSources = new Map<string, ts.SourceFile>();

function wholeSource(file: string, text: string): ts.SourceFile {
  const source =
    wholeSources.get(file) ?? ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true);
  wholeSources.set(file, source);
  return source;
}

const kinds = ts.SyntaxKind;
// Keywords that take an operand, so that a `/` after one starts a regular expression.
const operandKeywords = new Set([
  kinds.CaseKeyword,
  kinds.DefaultKeyword,
  kinds.DeleteKeyword,
  kinds.DoKeyword,
  kinds.ElseKeyword,
  kinds.InKeyword,
  kinds.InstanceOfKeyword,
  kinds.NewKeyword,
  kinds.ReturnKeyword,
  kinds.ThrowKeyword,
  kinds.TypeOfKeyword,
]);
// Keywords that can also be a name (`await`, `of`, `yield`) or end a type (`void`).
const unsureKeywords = new Set([
  kinds.AwaitKeyword,
  kinds.OfKeyword,
  kinds.VoidKeyword,
  kinds.YieldKeyword,
]);
// Keywords whose `(...)` is the head of a statement, after which an expression starts.
const headKeywords = new Set([
  kinds.IfKeyword,
  kinds.ForKeyword,
  kinds.WhileKeyword,
  kinds.WithKeyword,
]);
// Tokens that end an expression, as names and literals do.
const expressionEnds = new Set([
  kinds.Identifier,
  kinds.PrivateIdentifier,
  kinds.CloseBracketToken,
  kinds.PlusPlusToken,
  kinds.MinusMinusToken,
  kinds.TemplateTail,
]);

type Slash = "regex" | "divide" | "unsure";

// What a `/` after the token `kind` is, as the parser reads it: it starts a regular expression
// where an expression starts, and divides where one ends. `name` tells that a keyword is a property
// name (after `.` or `?.`), `head` that a `)` closes the head of a statement, `lineBreak` that one
// comes before the token, and `before` what a `/` before the token was.
function slashAfter(
  kind: ts.SyntaxKind,
  name: boolean,
  head: boolean,
  lineBreak: boolean,
  before: Slash
): Slash {
  if (kind === kinds.CloseParenToken) return head ? "regex" : "divide";
  // `}` ends a block or an expression, and `>` a comparison or the type arguments of a call.
  if (kind === kinds.CloseBraceToken || kind === kinds.GreaterThanToken) return "unsure";
  // `x!` says that `x` is not null or undefined, and `!x` negates `x`.
  if (kind === kinds.ExclamationToken) return lineBreak ? "regex" : before;
  if (kind >= kinds.FirstKeyword && kind <= kinds.LastKeyword && !name)
    return unsureKeywords.has(kind) ? "unsure" : operandKeywords.has(kind) ? "regex" : "divide";
  return name ||
    (kind >= kinds.FirstLiteralToken && kind <= kinds.LastLiteralToken) ||
    expressionEnds.has(kind)
    ? "divide"
    : "regex";
}

// Parsing sets the time of the two checks below, and most top-level statements of a file name no
// temporary-directory maker, no mkdtemp and no rm. So a check first reads a file with only its
// imports and its top-level statements that hold one of those names (also as the local name of a
// renamed import); every other statement is blanked, line breaks kept, so each position stays. A
// blanked statement adds no call, folder or removal: at most it copies a folder's name, which only
// clears a finding. So a check finds at least what it finds in the whole file, and `checkFiles`
// checks the whole file where it finds something.
function markedSource(file: string, text: string): ts.SourceFile {
  const cached = markedSources.get(file);
  if (cached !== undefined) return cached;
  const keep = (source: ts.SourceFile) => {
    markedSources.set(file, source);
    return source;
  };
  // JSX text is not tokens, so a .tsx file is read whole.
  if (file.endsWith(".tsx")) return keep(wholeSource(file, text));
  const renamed = [
    ...text.matchAll(
      /\b(?:temporaryDirector(?:y|ies)|mkdtemp(?:Sync)?|rm(?:Sync)?)["']?\s+as\s+([\w$]+)/g
    ),
  ].map((match) => `(?<![\\w$])${match[1]?.replaceAll("$", "\\$")}(?![\\w$])`);
  const mark = new RegExp(
    ["temporaryDirector", "temporary-directories", "mkdtemp", "\\brm(?:Sync)?\\b", ...renamed].join(
      "|"
    )
  );
  // The text is cut at each `;` outside brackets and template substitutions, so that each piece is
  // whole top-level statements. That needs each `/` read as the parser reads it: where that is
  // unsure, the file is read whole.
  const scanner = ts.createScanner(ts.ScriptTarget.Latest, true, ts.LanguageVariant.Standard, text);
  const open: ts.SyntaxKind[] = [];
  const heads: boolean[] = [];
  const kept: [number, number][] = [];
  let marked = "";
  let pieceStart = 0;
  let first: number | undefined;
  let last = 0;
  let imports = false;
  let previous: ts.SyntaxKind | undefined;
  let beforePrevious: ts.SyntaxKind | undefined;
  let slash: Slash = "regex";
  const endPiece = (end: number) => {
    const piece = text.slice(pieceStart, end);
    if (first !== undefined && (imports || mark.test(piece))) {
      marked += piece;
      kept.push([first, last]);
    } else marked += piece.replace(/[^\n\r\u2028\u2029]+/g, (run) => " ".repeat(run.length));
    pieceStart = end;
    first = undefined;
    imports = false;
  };
  for (let kind = scanner.scan(); kind !== kinds.EndOfFileToken; kind = scanner.scan()) {
    if (kind === kinds.CloseBraceToken && open.at(-1) === kinds.TemplateHead) {
      open.pop();
      kind = scanner.reScanTemplateToken(false);
    } else if (kind === kinds.SlashToken || kind === kinds.SlashEqualsToken) {
      if (slash === "unsure") return keep(wholeSource(file, text));
      if (slash === "regex") kind = scanner.reScanSlashToken();
    }
    let head = false;
    if (kind === kinds.TemplateHead || kind === kinds.TemplateMiddle) open.push(kinds.TemplateHead);
    else if (kind === kinds.OpenParenToken) {
      open.push(kind);
      heads.push(
        previous !== undefined &&
          (headKeywords.has(previous) ||
            (previous === kinds.AwaitKeyword && beforePrevious === kinds.ForKeyword))
      );
    } else if (kind === kinds.OpenBraceToken || kind === kinds.OpenBracketToken) open.push(kind);
    else if (
      (kind === kinds.CloseBraceToken ||
        kind === kinds.CloseParenToken ||
        kind === kinds.CloseBracketToken) &&
      open.pop() === kinds.OpenParenToken
    )
      head = heads.pop() ?? false;
    slash = slashAfter(
      kind,
      previous === kinds.DotToken || previous === kinds.QuestionDotToken,
      head,
      scanner.hasPrecedingLineBreak(),
      slash
    );
    first ??= scanner.getTokenStart();
    last = scanner.getTokenEnd();
    if (kind === kinds.ImportKeyword && open.length === 0) imports = true;
    beforePrevious = previous;
    previous = kind;
    if (kind === kinds.SemicolonToken && open.length === 0) endPiece(last);
  }
  endPiece(text.length);
  const source = ts.createSourceFile(file, marked, ts.ScriptTarget.Latest, true);
  // Each kept piece must also be whole statements to the parser, or the file is read whole. A
  // top-level `;` can also end the first branch of `if (...) x; else y;` or the body of
  // `do x; while (...);`: a kept piece that starts with `else` fails this check, and a half kept
  // alone holds the same calls and names, in the same functions and blocks.
  const starts = new Set(source.statements.map((statement) => statement.getStart(source)));
  const ends = new Set(source.statements.map((statement) => statement.end));
  return keep(
    kept.every(([start, end]) => starts.has(start) && ends.has(end))
      ? source
      : wholeSource(file, text)
  );
}

// Runs `check` on each TypeScript file whose text holds one of `marks`: on its marked statements,
// and again on the whole file where that finds something. `check` adds what it looks at to `seen`
// and returns its findings.
function checkFiles(marks: string[], check: (source: ts.SourceFile, seen: string[]) => string[]) {
  const seen: string[] = [];
  const found: string[] = [];
  for (const file of typeScriptMatches) {
    const text = texts.get(file) ?? ts.sys.readFile(file) ?? "";
    texts.set(file, text);
    if (!marks.some((mark) => text.includes(mark))) continue;
    const looked: string[] = [];
    let findings = check(markedSource(file, text), looked);
    if (findings.length > 0) {
      looked.length = 0;
      findings = check(wholeSource(file, text), looked);
    }
    seen.push(...looked);
    found.push(...findings);
  }
  return { seen, found };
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
  const { seen: calls, found: unrooted } = checkFiles(
    ["temporaryDirector", "temporary-directories"],
    (source, calls) => {
      const unrooted: string[] = [];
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
      return unrooted;
    }
  );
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
  const { seen: made, found: kept } = checkFiles(["mkdtemp"], (source, made) => {
    const kept: string[] = [];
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
    return kept;
  });
  expect(made.length).toBeGreaterThan(0);
  expect(kept).toEqual([]);
});
