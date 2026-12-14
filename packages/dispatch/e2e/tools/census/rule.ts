/** Job: bun test runs each test and cannot say which tests of a whole tree break a rule of the
 *  test census, so this module holds the shapes every census rule shares and the one reading of
 *  a test's titles that each rule keyed by titles takes from here.
 *
 *  A rule (`rules/<id>.ts`, each `export const rule: Rule`) names the populations it reads and
 *  returns its items: the file each stands in and its content on one line. `census.ts` hands each
 *  rule its files and compares the items with the rule's baseline, keyed by file and content.
 *
 *  A code file is read as TypeScript's syntax tree (`parseCode`), with no program and no type
 *  check, so a string literal or a comment is never read as code. A test is a call of `test` or
 *  `it` (or of one of their modifiers) whose first argument is its title and whose later
 *  arguments hold its body as a function; a describe is the same shape on `describe` or
 *  `test.describe`. `titlesOf` names the test that encloses a node by those calls,
 *  `constValue` reads the value of the `const` a name binds, by the scopes around the name, and
 *  `importOf` names the module and the export that a name or a member of a namespace binds, by
 *  the file's imports, so a rule finds an import by what it is and not by its local name.
 *
 *  A shell file is read line by line (`shellParts`): a `#` that starts a word outside quotes
 *  drops the rest of its line, a line that ends in a backslash, `&&`, `||` or `|`, or leaves a
 *  quote or a `$(…)` open, runs on into the next, and the body of a here-document is set apart as
 *  data, which holds no command and no comment. `commandsOf` names what each command of a line
 *  runs, past the assignments and the `env`, `exec`, `command`, `nohup`, `time` and `timeout`
 *  before it, and inside each `$(…)` of the line too.
 *
 *  Nothing here reads the disk, the environment or git: each helper is pure over its arguments.
 *  Inside `parsingOnce`, `parseCode` keeps the syntax tree of each file it reads, so the rules the
 *  census runs over one tree share one parse of each file; the imports of each tree are read once
 *  too, whichever rules ask.
 */

import * as ts from "typescript";

/** A file a rule reads: its path from the repository root with "/" separators
 *  (`packages/dispatch/e2e/x.e2e.ts`, `packages/proof-editor/tests/y.test.ts`), and its text. */
export type CensusFile = { readonly path: string; readonly text: string };

/** One item of one rule: the file it stands in (as CensusFile.path) and its content, one line.
 *  `line` is the line the item starts on (1-based), where a rule gives one (`fixed-waits` does):
 *  the census prints it beside the item and names it in a `new item` error, and it is never part
 *  of a key, a baseline line or a comparison, so moving an item within its file changes nothing. */
export type Item = { readonly file: string; readonly content: string; readonly line?: number };

/** The populations of files the census reads, `web-code` (every code file of web/src, which
 *  `row-guard` reads) among them. `files.ts` decides membership; a rule only names which
 *  populations it reads and may skip further paths itself: `stopped-write-note`'s exact path,
 *  `hand-sql`/`psql-child`'s `e2e/__recordings__`, `row-guard`'s `e2e/__tests__` only,
 *  `head-comment-job`'s set, `junit-reader`'s own module. */
export type Population =
  | "web-tests"
  | "web-support"
  | "web-code"
  | "e2e"
  | "shell"
  | "proof-editor-tests"
  | "dispatch-code"
  | "e2e-sql";

export type Rule = {
  /** The rule's id; its baseline is `e2e/census-baselines/<id>.txt`. */
  readonly id: string;
  /** One line that says what an item of the rule is, printed above its items. */
  readonly summary: string;
  /** The populations whose files the census hands `find`, each file once even when it is in two. */
  readonly reads: readonly Population[];
  /** `true` for `spyon-api` alone: the baseline holds one count per file, and `find` returns one
   *  item per call (`items.ts` counts them per file). */
  readonly counts: boolean;
  /** Every item the files hold, in file order; the same content twice in one file is two items. */
  find(files: readonly CensusFile[]): readonly Item[] | Promise<readonly Item[]>;
};

/** Orders two strings by their UTF-16 code units, as `<` does, whatever the locale: the order of
 *  every list the census prints or writes. */
export function compareCodeUnit(a: string, b: string): number {
  return a < b ? -1 : a > b ? 1 : 0;
}

/** An item's content: the text trimmed, each run of white space made one space. */
export function oneLine(text: string): string {
  return text.trim().replace(/\s+/g, " ");
}

/** A `find` built from a function over one file, for every rule that reads files one by one. */
export function perFile(itemsOf: (file: CensusFile) => readonly string[]): Rule["find"] {
  return (files) =>
    files.flatMap((file) => itemsOf(file).map((content) => ({ file: file.path, content })));
}

const codeExtensions = new Set(["ts", "tsx", "js", "jsx", "mjs", "cjs", "mts", "cts"]);

/** A path's extension in lower case, without its dot; empty where the name has none. */
function extensionOf(path: string): string {
  const name = path.slice(path.lastIndexOf("/") + 1);
  const dot = name.lastIndexOf(".");
  return dot === -1 ? "" : name.slice(dot + 1).toLowerCase();
}

/** Whether a path is a code file: its extension is one of ts tsx js jsx mjs cjs mts cts, in any case. */
export function isCodeFile(path: string): boolean {
  return codeExtensions.has(extensionOf(path));
}

/** Whether a path is a shell file: its extension is `sh`, in any case. */
export function isShellFile(path: string): boolean {
  return extensionOf(path) === "sh";
}

/** The syntax trees `parseCode` read in the `parsingOnce` that runs now, by file; none outside
 *  one. */
let parsedTrees: Map<CensusFile, ts.SourceFile> | undefined;

/** A code file's syntax tree, with parent links, read with the script kind its extension gives.
 *  Inside `parsingOnce` a file is parsed once, and every later call is handed the same tree. */
export function parseCode(file: CensusFile): ts.SourceFile {
  const parsed = parsedTrees?.get(file);
  if (parsed !== undefined) return parsed;
  const source = ts.createSourceFile(
    file.path,
    file.text,
    ts.ScriptTarget.Latest,
    true,
    scriptKindOf(file.path)
  );
  parsedTrees?.set(file, source);
  return source;
}

/** Runs `work` with each file `parseCode` reads parsed once and its syntax tree shared by every
 *  rule `work` runs, then drops those trees. The census runs every rule over one tree inside one
 *  `parsingOnce`, so it holds one tree's syntax trees at a time. A file is known by its object, so
 *  two trees never share a syntax tree, whatever their paths. */
export async function parsingOnce<T>(work: () => Promise<T>): Promise<T> {
  if (parsedTrees !== undefined) throw new Error("parsingOnce runs inside another parsingOnce");
  parsedTrees = new Map();
  try {
    return await work();
  } finally {
    parsedTrees = undefined;
  }
}

function scriptKindOf(path: string): ts.ScriptKind {
  switch (extensionOf(path)) {
    case "tsx":
      return ts.ScriptKind.TSX;
    case "jsx":
      return ts.ScriptKind.JSX;
    case "js":
    case "mjs":
    case "cjs":
      return ts.ScriptKind.JS;
    default:
      return ts.ScriptKind.TS;
  }
}

/** Calls `visit` on `root` and on every node below it, in the order they stand in the file. */
export function forEachNode(root: ts.Node, visit: (node: ts.Node) => void): void {
  const walk = (node: ts.Node): void => {
    visit(node);
    ts.forEachChild(node, walk);
  };
  walk(root);
}

/** Whether `root` or a node below it is one `accepts` takes; the walk stops at the first. */
export function someNode(root: ts.Node, accepts: (node: ts.Node) => boolean): boolean {
  const walk = (node: ts.Node): boolean => accepts(node) || ts.forEachChild(node, walk) === true;
  return walk(root);
}

/** The name a call's callee ends in: `f` for `f(x)`, for `a.b.f(x)` and for `new f(x)`. */
export function calleeName(call: ts.CallExpression | ts.NewExpression): string | undefined {
  const callee = call.expression;
  if (ts.isIdentifier(callee)) return callee.text;
  if (ts.isPropertyAccessExpression(callee)) return callee.name.text;
  return undefined;
}

/** The text of a string literal or of a template literal with no `${}` in it. */
export function literalText(node: ts.Node): string | undefined {
  return ts.isStringLiteral(node) || ts.isNoSubstitutionTemplateLiteral(node)
    ? node.text
    : undefined;
}

export function isLiteralText(
  node: ts.Node
): node is
  | ts.StringLiteral
  | ts.NoSubstitutionTemplateLiteral
  | ts.TemplateHead
  | ts.TemplateMiddle
  | ts.TemplateTail {
  return (
    ts.isStringLiteral(node) ||
    ts.isNoSubstitutionTemplateLiteral(node) ||
    ts.isTemplateHead(node) ||
    ts.isTemplateMiddle(node) ||
    ts.isTemplateTail(node)
  );
}

export function isModuleSpecifier(node: ts.Node): boolean {
  const parent = node.parent;
  return (
    (ts.isImportDeclaration(parent) || ts.isExportDeclaration(parent)) &&
    parent.moduleSpecifier === node
  );
}

/** An expression without the wrappers that leave its value as it is: parentheses, `as`,
 *  `satisfies`, `!`, `await` and a type assertion. */
export function withoutWrappers(expression: ts.Expression): ts.Expression {
  let at = expression;
  while (
    ts.isParenthesizedExpression(at) ||
    ts.isAsExpression(at) ||
    ts.isSatisfiesExpression(at) ||
    ts.isNonNullExpression(at) ||
    ts.isAwaitExpression(at) ||
    ts.isTypeAssertionExpression(at)
  ) {
    at = at.expression;
  }
  return at;
}

/** What a local name binds by import: the module's specifier as the file writes it, and the
 *  export the name binds, `default` for a default import and `*` for the whole module. */
export type Imported = { readonly module: string; readonly name: string };

/** The specifier that a `require(…)` or an `import(…)` of a string loads, awaited or not. */
function loadedModule(expression: ts.Expression): string | undefined {
  const at = withoutWrappers(expression);
  if (!ts.isCallExpression(at)) return undefined;
  const loads =
    at.expression.kind === ts.SyntaxKind.ImportKeyword ||
    (ts.isIdentifier(at.expression) && at.expression.text === "require");
  const [specifier] = at.arguments;
  return loads && specifier !== undefined ? literalText(specifier) : undefined;
}

/** The imports `importsOf` has read, by syntax tree. */
const importsByTree = new WeakMap<ts.SourceFile, ReadonlyMap<string, Imported>>();

/** Each local name a file binds to a module, with that module and the export the name binds.
 *  `import { a }` binds `a` to `a`, `import { a as b }` binds `b` to `a`, `import d` binds `d` to
 *  `default` and `import * as n` binds `n` to `*`; a type-only import binds nothing. A variable,
 *  at any scope, whose initializer is a `require` or an `import()` of a string, awaited or not,
 *  binds its name to `*`, and each name its destructuring takes (`const { a, b: c } =
 *  require("m")`) to the export it names. The read follows no scope: a name bound anywhere in the
 *  file stands for its import everywhere in it, and the first binding of a name wins. */
function importsOf(source: ts.SourceFile): ReadonlyMap<string, Imported> {
  const known = importsByTree.get(source);
  if (known !== undefined) return known;
  const imports = new Map<string, Imported>();
  const bind = (local: string, module: string, name: string): void => {
    if (!imports.has(local)) imports.set(local, { module, name });
  };
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement)) continue;
    const clause = statement.importClause;
    const module = literalText(statement.moduleSpecifier);
    if (clause === undefined || clause.isTypeOnly || module === undefined) continue;
    if (clause.name !== undefined) bind(clause.name.text, module, "default");
    const bindings = clause.namedBindings;
    if (bindings === undefined) continue;
    if (ts.isNamespaceImport(bindings)) {
      bind(bindings.name.text, module, "*");
      continue;
    }
    for (const element of bindings.elements) {
      if (!element.isTypeOnly) {
        bind(element.name.text, module, (element.propertyName ?? element.name).text);
      }
    }
  }
  forEachNode(source, (node) => {
    if (!ts.isVariableDeclaration(node) || node.initializer === undefined) return;
    const module = loadedModule(node.initializer);
    if (module === undefined) return;
    if (ts.isIdentifier(node.name)) {
      bind(node.name.text, module, "*");
      return;
    }
    if (!ts.isObjectBindingPattern(node.name)) return;
    for (const element of node.name.elements) {
      const key = element.propertyName ?? element.name;
      if (element.dotDotDotToken !== undefined || !ts.isIdentifier(element.name)) continue;
      if (ts.isIdentifier(key) || ts.isStringLiteral(key))
        bind(element.name.text, module, key.text);
    }
  });
  importsByTree.set(source, imports);
  return imports;
}

/** The module and the export an expression names by the imports of its file (`importsOf`), past
 *  its wrappers: the export a name binds (`b` of `import { a as b }` names `a`), or a member of a
 *  name bound to a whole module (`n.a` names `a`, where `n` is a namespace import, a default
 *  import or a `require` or `import()` bound to a name, so `import fs from "node:fs"` reaches
 *  `fs.readFileSync` as a CommonJS module's default does). Nothing for a name that binds no
 *  import, for a name bound to a whole module, and for any other expression. */
export function importOf(expression: ts.Expression): Imported | undefined {
  const at = withoutWrappers(expression);
  const imports = importsOf(at.getSourceFile());
  if (ts.isIdentifier(at)) {
    const bound = imports.get(at.text);
    return bound?.name === "*" ? undefined : bound;
  }
  if (!ts.isPropertyAccessExpression(at) || !ts.isIdentifier(at.expression)) return undefined;
  const bound = imports.get(at.expression.text);
  if (bound === undefined || (bound.name !== "*" && bound.name !== "default")) return undefined;
  return { module: bound.module, name: at.name.text };
}

/** Whether a declaration's name binds `wanted`: the name itself, or a name of a destructuring. */
export function bindsName(name: ts.BindingName, wanted: string): boolean {
  if (ts.isIdentifier(name)) return name.text === wanted;
  return name.elements.some(
    (element) => !ts.isOmittedExpression(element) && bindsName(element.name, wanted)
  );
}

function importsName(statement: ts.ImportDeclaration, name: string): boolean {
  const clause = statement.importClause;
  if (clause === undefined) return false;
  if (clause.name?.text === name) return true;
  const bindings = clause.namedBindings;
  if (bindings === undefined) return false;
  if (ts.isNamespaceImport(bindings)) return bindings.name.text === name;
  return bindings.elements.some((element) => element.name.text === name);
}

/** How one scope binds `name`, where it does: with the initializer of a `const` that binds the
 *  name alone as its value, and with no value for every other binding. */
function bindingIn(scope: ts.Node, name: string): { value: ts.Expression | undefined } | undefined {
  const declaredIn = (list: ts.VariableDeclarationList) => {
    const declaration = list.declarations.find((each) => bindsName(each.name, name));
    if (declaration === undefined) return undefined;
    const isConst = (list.flags & ts.NodeFlags.Const) !== 0 && ts.isIdentifier(declaration.name);
    return { value: isConst ? declaration.initializer : undefined };
  };
  if (
    ts.isSourceFile(scope) ||
    ts.isBlock(scope) ||
    ts.isModuleBlock(scope) ||
    ts.isCaseClause(scope) ||
    ts.isDefaultClause(scope)
  ) {
    for (const statement of scope.statements) {
      if (ts.isVariableStatement(statement)) {
        const found = declaredIn(statement.declarationList);
        if (found !== undefined) return found;
      } else if (
        (ts.isFunctionDeclaration(statement) ||
          ts.isClassDeclaration(statement) ||
          ts.isEnumDeclaration(statement)) &&
        statement.name?.text === name
      ) {
        return { value: undefined };
      } else if (ts.isImportDeclaration(statement) && importsName(statement, name)) {
        return { value: undefined };
      }
    }
    return undefined;
  }
  if (ts.isFunctionLike(scope)) {
    const ownName = ts.isFunctionExpression(scope) && scope.name?.text === name;
    const parameter = scope.parameters.some((each) => bindsName(each.name, name));
    return ownName || parameter ? { value: undefined } : undefined;
  }
  if (
    (ts.isForStatement(scope) || ts.isForOfStatement(scope) || ts.isForInStatement(scope)) &&
    scope.initializer !== undefined &&
    ts.isVariableDeclarationList(scope.initializer)
  ) {
    return declaredIn(scope.initializer);
  }
  if (ts.isCatchClause(scope) && scope.variableDeclaration !== undefined) {
    return bindsName(scope.variableDeclaration.name, name) ? { value: undefined } : undefined;
  }
  return undefined;
}

/** The value of the `const` an identifier names, found by the scopes around it as JavaScript
 *  binds the name: the initializer of a `const` that binds that name alone. Nothing for another
 *  binding (a `let`, a parameter, a loop's variable, an import, a destructured name) and nothing
 *  for a name the file does not bind. */
export function constValue(identifier: ts.Identifier): ts.Expression | undefined {
  for (let scope: ts.Node | undefined = identifier.parent; scope !== undefined; ) {
    const binding = bindingIn(scope, identifier.text);
    if (binding !== undefined) return binding.value;
    scope = scope.parent;
  }
  return undefined;
}

/** An expression past its wrappers (`withoutWrappers`) and past the `const`s that name it
 *  (`constValue`), at most `steps` names deep: where a name binds no `const`, or the steps run
 *  out, the expression it stops at. */
export function resolveConst(expression: ts.Expression, steps: number): ts.Expression {
  let at = withoutWrappers(expression);
  for (let left = steps; left > 0 && ts.isIdentifier(at); left -= 1) {
    const value = constValue(at);
    if (value === undefined) break;
    at = withoutWrappers(value);
  }
  return at;
}

/** The operators of an equality: `===`, `==`, `!==` and `!=`. */
export const equalities: ReadonlySet<ts.SyntaxKind> = new Set([
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
]);

/** The members an `expect(…)` chain may pass before its matcher: `.not`, `.resolves` and
 *  `.rejects`. */
export const chainModifiers: ReadonlySet<string> = new Set(["not", "resolves", "rejects"]);

/** The modifiers a test call may carry between `test`/`it` and its arguments; a name ending `()`
 *  is a modifier called with arguments of its own, as `test.each(rows)` is. */
const testMembers = new Set([
  "only",
  "skip",
  "todo",
  "failing",
  "fixme",
  "fail",
  "concurrent",
  "serial",
  "each()",
  "if()",
  "skipIf()",
  "todoIf()",
  "failingIf()",
  "concurrentIf()",
  "serialIf()",
]);

/** The modifiers a describe call may carry, after `describe` or `test.describe`. */
const describeMembers = new Set([
  "only",
  "skip",
  "todo",
  "fixme",
  "serial",
  "parallel",
  "concurrent",
  "each()",
  "if()",
  "skipIf()",
  "todoIf()",
]);

/** A callee as its root name and the names after it: `test.each(rows)` is `test`, `each()`. */
function chainOf(callee: ts.Expression): string[] | undefined {
  if (ts.isIdentifier(callee)) return [callee.text];
  if (ts.isPropertyAccessExpression(callee)) {
    const base = chainOf(callee.expression);
    return base === undefined ? undefined : [...base, callee.name.text];
  }
  if (ts.isCallExpression(callee)) {
    const base = chainOf(callee.expression);
    if (base === undefined || base.length < 2) return undefined;
    return [...base.slice(0, -1), `${base.at(-1)}()`];
  }
  return undefined;
}

function isTestChain(chain: readonly string[]): boolean {
  const [root, ...members] = chain;
  return (root === "test" || root === "it") && members.every((member) => testMembers.has(member));
}

function isDescribeChain(chain: readonly string[]): boolean {
  const [root, first, ...rest] = chain;
  if (root === "describe") return chain.slice(1).every((member) => describeMembers.has(member));
  return (
    root === "test" && first === "describe" && rest.every((member) => describeMembers.has(member))
  );
}

export function isFunction(node: ts.Node): node is ts.ArrowFunction | ts.FunctionExpression {
  return ts.isArrowFunction(node) || ts.isFunctionExpression(node);
}

/** Whether a call has the shape `shaped` takes, a title first and a function after it. */
function declares(call: ts.CallExpression, shaped: (chain: readonly string[]) => boolean): boolean {
  const [title, ...rest] = call.arguments;
  if (title === undefined || isFunction(title) || !rest.some(isFunction)) return false;
  const chain = chainOf(call.expression);
  return chain !== undefined && shaped(chain);
}

/** Whether a call declares a test: `test`, `it`, or one of their modifiers (`.only`, `.skip`,
 *  `.failing`, `.each(rows)`, `.if(c)`, `.skipIf(c)` and the rest of Bun's and Playwright's), with
 *  a title first and the test's body as a function after it. */
export function isTestCall(call: ts.CallExpression): boolean {
  return declares(call, isTestChain);
}

/** Whether a call names a test whatever its body is: its callee is `test`, `it` or one of their
 *  modifiers, as `isTestCall` reads them, and its first argument, the title, is no function. It
 *  takes a test whose body is a name (`test(title, body, 90_000)`), which `isTestCall` does not,
 *  and so it is for a rule that reads a test's own arguments, not the body it encloses. */
export function namesTest(call: ts.CallExpression): boolean {
  const [title] = call.arguments;
  if (title === undefined || isFunction(title)) return false;
  const chain = chainOf(call.expression);
  return chain !== undefined && isTestChain(chain);
}

/** Whether a call declares a describe: `describe` or `test.describe`, or one of their modifiers,
 *  with a title first and a function after it. */
export function isDescribeCall(call: ts.CallExpression): boolean {
  return declares(call, isDescribeChain);
}

/** Every test a file declares, in the order they stand in it. */
export function testCalls(source: ts.SourceFile): ts.CallExpression[] {
  const calls: ts.CallExpression[] = [];
  forEachNode(source, (node) => {
    if (ts.isCallExpression(node) && isTestCall(node)) calls.push(node);
  });
  return calls;
}

/** Calls `visit` on every node of a test's body, in file order, and on none of a test or a
 *  describe declared inside it. */
export function forEachNodeOfTest(test: ts.CallExpression, visit: (node: ts.Node) => void): void {
  const walk = (node: ts.Node): void => {
    if (ts.isCallExpression(node) && (isTestCall(node) || isDescribeCall(node))) return;
    visit(node);
    ts.forEachChild(node, walk);
  };
  for (const argument of test.arguments) {
    if (isFunction(argument)) walk(argument);
  }
}

/** A test's or a describe's title: a literal's text, or else the title's source text. */
function titleOf(call: ts.CallExpression): string {
  const [title] = call.arguments;
  if (title === undefined) return "";
  return literalText(title) ?? title.getText();
}

/** The titles of the test that encloses `node` (or that `node` is): the titles of the describes
 *  around it, outermost first, each followed by `>`, then the test's own, made one line. A node in
 *  a describe and in no test gets the describes' titles; a node in neither gets nothing. A call
 *  encloses a node when the node stands in one of its function arguments. */
export function titlesOf(node: ts.Node): string | undefined {
  const describes: string[] = [];
  let test: string | undefined;
  let child: ts.Node | undefined;
  let at: ts.Node | undefined = node;
  while (at !== undefined) {
    // `child` is the node below `at` that the walk came up through; none while `at` is `node`.
    if (
      ts.isCallExpression(at) &&
      (child === undefined || (isFunction(child) && at.arguments.includes(child)))
    ) {
      if (isDescribeCall(at)) describes.unshift(titleOf(at));
      else if (test === undefined && describes.length === 0 && isTestCall(at)) test = titleOf(at);
    }
    child = at;
    at = at.parent;
  }
  if (test === undefined && describes.length === 0) return undefined;
  return oneLine([...describes, ...(test === undefined ? [] : [test])].join(" > "));
}

/** One part of a shell file as `shellParts` reads it. */
export type ShellPart = {
  /** The line the part starts on, counted from 1. */
  readonly line: number;
  /** A command line's text, or a here-document's body as its lines stand in the file. */
  readonly text: string;
  /** Whether the part is a here-document's body: the data between `<<WORD` and `WORD`. */
  readonly heredoc: boolean;
};

/** What a command line can leave open at the end of a physical line: a quote (`'`, `$'` or `"`),
 *  a `$(…)`, a `$((…))`, a parenthesis or a backquote. */
type ShellOpen =
  | "single"
  | "ansi"
  | "double"
  | "substitution"
  | "arithmetic"
  | "parenthesis"
  | "backquote";

/** A here-document's operator and its word: `<<SQL`, `<<'SQL'`, `<<"SQL"`, `<<\SQL`, `<<-SQL`. */
const heredocOperator = /^<<(-?)[ \t]*(?:'([^']*)'|"([^"]*)"|\\?([\w.-]+))/;

/** Whether the character at `at` starts a word, where a `#` starts a comment. */
function startsWord(line: string, at: number): boolean {
  return at === 0 || /[\s;&|()<>]/.test(line.charAt(at - 1));
}

/** A shell file's command lines and here-document bodies, in the order their first lines stand in
 *  the file. A `#` that starts a word outside quotes drops the rest of its line. A line that ends
 *  in a backslash runs on into the next with the backslash and its newline dropped, as the shell
 *  joins them; a line that leaves a quote, a `$(…)`, a `$((…))`, a parenthesis or a backquote open,
 *  or that ends in `&&`, `||` or `|`, runs on with its newline kept. The body of a here-document
 *  (`<<WORD`, not the here-string `<<<`) is a part of its own, read as data: no comment is dropped
 *  from it and no quote in it opens. */
export function shellParts(text: string): ShellPart[] {
  const lines = text.split("\n");
  const parts: ShellPart[] = [];
  const open: ShellOpen[] = [];
  let command = "";
  let commandLine: number | undefined;
  let index = 0;
  while (index < lines.length) {
    const physical = lines[index] ?? "";
    index += 1;
    commandLine ??= index;
    const bodies: { delimiter: string; tabs: boolean }[] = [];
    let continued = false;
    for (let at = 0; at < physical.length; at += 1) {
      const char = physical.charAt(at);
      const next = physical.charAt(at + 1);
      const top = open.at(-1);
      if (top === "single" || top === "ansi") {
        const escaped = top === "ansi" && char === "\\";
        command += escaped ? physical.slice(at, at + 2) : char;
        if (escaped) at += 1;
        else if (char === "'") open.pop();
        continue;
      }
      if (char === "\\") {
        if (at === physical.length - 1) {
          continued = true;
          break;
        }
        command += physical.slice(at, at + 2);
        at += 1;
        continue;
      }
      if (char === "$" && next === "(") {
        const arithmetic = physical.charAt(at + 2) === "(";
        open.push(arithmetic ? "arithmetic" : "substitution");
        command += arithmetic ? "$((" : "$(";
        at += arithmetic ? 2 : 1;
        continue;
      }
      if (char === "`") {
        if (top === "backquote") open.pop();
        else open.push("backquote");
        command += char;
        continue;
      }
      if (top === "double") {
        command += char;
        if (char === '"') open.pop();
        continue;
      }
      // Code: the file's top level, or inside a `$(…)`, a `$((…))`, a parenthesis or a backquote.
      if (char === "#" && startsWord(physical, at)) break;
      if (char === "<" && physical.startsWith("<<<", at)) {
        command += "<<<"; // A here-string, which reads the word after it and no lines.
        at += 2;
        continue;
      }
      const heredoc =
        char === "<" && top !== "arithmetic" ? heredocOperator.exec(physical.slice(at)) : null;
      if (heredoc !== null) {
        const delimiter = heredoc[2] ?? heredoc[3] ?? heredoc[4] ?? "";
        bodies.push({ delimiter, tabs: heredoc[1] === "-" });
        command += heredoc[0];
        at += heredoc[0].length - 1;
        continue;
      }
      if (char === "$" && next === "'") {
        open.push("ansi");
        command += "$'";
        at += 1;
        continue;
      }
      command += char;
      if (char === "'") open.push("single");
      else if (char === '"') open.push("double");
      else if (char === "(") open.push("parenthesis");
      else if (char === ")" && top === "arithmetic" && next === ")") {
        open.pop();
        command += next;
        at += 1;
      } else if (char === ")" && (top === "substitution" || top === "parenthesis")) open.pop();
    }
    // A here-document's body starts on the line after its operator's.
    for (const body of bodies) {
      const start = index + 1;
      const held: string[] = [];
      while (index < lines.length) {
        const line = lines[index] ?? "";
        index += 1;
        if ((body.tabs ? line.replace(/^\t+/, "") : line) === body.delimiter) break;
        held.push(line);
      }
      parts.push({ line: start, text: held.join("\n"), heredoc: true });
    }
    if (continued) continue;
    // A line left inside a quote or a bracket, or ending in `&&`, `||` or `|`, runs on.
    if (open.length > 0 || /(?:&&|\|\|?)\s*$/.test(command)) {
      command += "\n";
      continue;
    }
    if (command.trim() !== "") parts.push({ line: commandLine, text: command, heredoc: false });
    command = "";
    commandLine = undefined;
  }
  if (command.trim() !== "" && commandLine !== undefined) {
    parts.push({ line: commandLine, text: command, heredoc: false });
  }
  return parts.sort((one, other) => one.line - other.line);
}

/** The index after the bracket that closes one opened just before `from`, past quotes. */
function closing(text: string, from: number, open: string, close: string): number {
  let depth = 1;
  let at = from;
  while (at < text.length) {
    const char = text.charAt(at);
    at += 1;
    if (char === "\\") at += 1;
    else if (char === "'" || char === '"') {
      // A quote runs to its closing mark; inside `"…"` a backslash escapes the next character.
      while (at < text.length && text.charAt(at) !== char) {
        at += char === '"' && text.charAt(at) === "\\" ? 2 : 1;
      }
      at += 1;
    } else if (char === open) depth += 1;
    else if (char === close) {
      depth -= 1;
      if (depth === 0) return at;
    }
  }
  return text.length;
}

/** The simple commands of a command line, each as its words with their quotes taken off, those
 *  inside each `$(…)` and backquote of the line among them. A `$(…)`, a backquote and a `$((…))`
 *  or `${…}` stand in the word that holds them as a mark, not as their text. */
function simpleCommands(line: string): string[][] {
  const commands: string[][] = [];
  let at = 0;
  const readCommands = (closer: ")" | "`" | undefined): void => {
    let words: string[] = [];
    let word: string | undefined;
    let depth = 0;
    const add = (text: string): void => {
      word = (word ?? "") + text;
    };
    const endWord = (): void => {
      if (word !== undefined) words.push(word);
      word = undefined;
    };
    const endCommand = (): void => {
      endWord();
      if (words.length > 0) commands.push(words);
      words = [];
    };
    while (at < line.length) {
      const char = line.charAt(at);
      const next = line.charAt(at + 1);
      at += 1;
      if (char === closer && (closer === "`" || depth === 0)) break;
      if (char === " " || char === "\t") endWord();
      else if (char === "\n" || char === ";") endCommand();
      else if (
        (char === "&" || char === "|") &&
        (word?.endsWith(">") || word?.endsWith("<") || (char === "&" && next === ">"))
      ) {
        add(char); // A redirection: `>&2`, `2>&1`, `&>file`, `>|file`.
      } else if (char === "&" || char === "|") endCommand();
      else if (char === "(" && word?.endsWith("=")) {
        const end = closing(line, at, "(", ")"); // An array: `names=(a b)`.
        add(line.slice(at - 1, end));
        at = end;
      } else if (char === "(") {
        depth += 1;
        endCommand();
      } else if (char === ")") {
        depth = Math.max(0, depth - 1);
        endCommand();
      } else if (char === "\\") {
        add(next);
        at += 1;
      } else if (char === "'") {
        const end = line.indexOf("'", at);
        add(line.slice(at, end === -1 ? line.length : end));
        at = end === -1 ? line.length : end + 1;
      } else if (char === '"') add(readDouble());
      else if (char === "$" && next === "'") add(readAnsi());
      else if (char === "$" && (next === "(" || next === "{")) add(readExpansion());
      else if (char === "`") {
        readCommands("`");
        add("`…`");
      } else if (char === "#" && word === undefined) {
        const end = line.indexOf("\n", at);
        at = end === -1 ? line.length : end;
      } else add(char);
    }
    endCommand();
  };
  // Each reader below starts just after the character that opens what it reads.
  const readExpansion = (): string => {
    const start = at - 1;
    if (line.charAt(at) === "{" || line.charAt(at + 1) === "(") {
      const end =
        line.charAt(at) === "{" ? closing(line, at + 1, "{", "}") : closing(line, at + 1, "(", ")");
      at = end;
      return line.slice(start, end);
    }
    at += 1;
    readCommands(")");
    return "$(…)";
  };
  const readDouble = (): string => {
    let text = "";
    while (at < line.length) {
      const char = line.charAt(at);
      at += 1;
      if (char === '"') break;
      if (char === "\\") {
        text += line.charAt(at);
        at += 1;
      } else if (char === "$" && (line.charAt(at) === "(" || line.charAt(at) === "{")) {
        text += readExpansion();
      } else if (char === "`") {
        readCommands("`");
        text += "`…`";
      } else text += char;
    }
    return text;
  };
  const readAnsi = (): string => {
    let text = "";
    at += 1;
    while (at < line.length && line.charAt(at) !== "'") {
      text += line.charAt(at) === "\\" ? line.slice(at, at + 2) : line.charAt(at);
      at += line.charAt(at) === "\\" ? 2 : 1;
    }
    at += 1;
    return text;
  };
  readCommands(undefined);
  return commands;
}

/** A command as `commandOf` names it: what it runs, with the path before that name dropped
 *  (`/usr/bin/psql` runs `psql`), and the words after it. */
export type ShellCommand = {
  readonly name: string;
  readonly args: readonly (string | undefined)[];
};

const reservedWords = new Set([
  "!",
  "{",
  "}",
  "if",
  "then",
  "elif",
  "else",
  "while",
  "until",
  "do",
]);
const assignmentWord = /^[A-Za-z_]\w*(?:\[[^\]]*\])?\+?=/;
const redirectionWord = /^(?:\d+|&)?[<>]/;
/** A redirection whose target is the next word: `>`, `2>`, `<<`, `&>`. */
const redirectionAlone = /^(?:\d+|&)?(?:<<<|<<-?|<>|<&|>&|>>|>\||<|>)$/;
/** The commands that run the command after them, each with its options that take a value. */
const prefixCommands = new Map<string, ReadonlySet<string>>([
  ["env", new Set(["-u", "--unset", "-C", "--chdir", "-S", "--split-string"])],
  ["exec", new Set(["-a"])],
  ["command", new Set()],
  ["nohup", new Set()],
  ["time", new Set()],
  ["timeout", new Set(["-s", "--signal", "-k", "--kill-after"])],
]);

/** The index of the word a prefix command runs: the first after its options, or for `timeout`
 *  the one after its duration. `command -v` and `command -V` look a name up and run nothing. */
function afterPrefix(
  name: string,
  options: ReadonlySet<string>,
  words: readonly (string | undefined)[],
  from: number
): number {
  let at = from;
  while (at < words.length) {
    const word = words[at];
    if (word === undefined || !word.startsWith("-")) break;
    if (name === "command" && /^-\w*[vV]/.test(word)) return words.length;
    at += word !== "--" && options.has(word) ? 2 : 1;
    if (word === "--") break;
  }
  return name === "timeout" ? at + 1 : at;
}

/** The command that a simple command's words run: the first word that is no reserved word
 *  (`if`, `then`, `do`, `{`, `!` and the rest), no assignment and no redirection, past each
 *  prefix command (`env` with its options and assignments, `exec`, `command`, `nohup`, `time`,
 *  `timeout` with its duration) before it. A word that is not known, as an element of an argv
 *  that is no literal, is `undefined`; where it stands at the command, nothing is named. */
export function commandOf(words: readonly (string | undefined)[]): ShellCommand | undefined {
  let at = 0;
  while (at < words.length) {
    const word = words[at];
    if (word === undefined) return undefined;
    if (reservedWords.has(word) || assignmentWord.test(word)) {
      at += 1;
      continue;
    }
    if (redirectionWord.test(word)) {
      at += redirectionAlone.test(word) ? 2 : 1;
      continue;
    }
    const name = word.slice(word.lastIndexOf("/") + 1);
    const options = prefixCommands.get(name);
    if (options === undefined) return { name, args: words.slice(at + 1) };
    at = afterPrefix(name, options, words, at + 1);
  }
  return undefined;
}

/** The commands a command line of `shellParts` runs, in order, named by `commandOf`: each simple
 *  command between `;`, `&&`, `||`, `|`, `&`, a newline or a parenthesis, and each inside a
 *  `$(…)` or a backquote of the line. */
export function commandsOf(line: string): ShellCommand[] {
  return simpleCommands(line).flatMap((words) => {
    const command = commandOf(words);
    return command === undefined ? [] : [command];
  });
}
