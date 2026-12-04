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
 *  `test.describe`. `titlesOf` names the test that encloses a node by those calls, and
 *  `constValue` reads the value of the `const` a name binds, by the scopes around the name.
 *
 *  Nothing here reads the disk, the environment or git: each helper is pure over its arguments.
 */

import * as ts from "typescript";

/** A file a rule reads: its path from the repository root with "/" separators
 *  (`packages/dispatch/e2e/x.e2e.ts`, `packages/proof-editor/tests/y.test.ts`), and its text. */
export type CensusFile = { readonly path: string; readonly text: string };

/** One item of one rule: the file it stands in (as CensusFile.path) and its content, one line. */
export type Item = { readonly file: string; readonly content: string };

/** The populations of the plan's W3 "Populations", plus `web-code` (every code file of web/src,
 *  which `row-guard` reads). The core worker's `files.ts` decides membership; a rule only names
 *  which populations it reads and may skip further paths itself (a rule's own exclusions, as the
 *  plan's rule table gives them: `stopped-write-note`'s exact path, `hand-sql`/`psql-child`'s
 *  `e2e/__recordings__`, `row-guard`'s `e2e/__tests__` only, `head-comment-job`'s set,
 *  `junit-reader`'s own module). */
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
  /** The rule's id, as the plan's rule table names it; its baseline is `baselines/<id>.txt`. */
  readonly id: string;
  /** One line that says what an item of the rule is, printed above its items. */
  readonly summary: string;
  /** The populations whose files the census hands `find`, each file once even when it is in two. */
  readonly reads: readonly Population[];
  /** `true` for `spyon-api` alone: the baseline holds one count per file, and `find` returns one
   *  item per call (the core counts them per file). */
  readonly counts: boolean;
  /** Every item the files hold, in file order; the same content twice in one file is two items. */
  find(files: readonly CensusFile[]): readonly Item[] | Promise<readonly Item[]>;
};

/** Content as the plan's W3 defines it: the text trimmed, each run of white space made one space. */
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

/** A code file's syntax tree, with parent links, read with the script kind its extension gives. */
export function parseCode(file: CensusFile): ts.SourceFile {
  return ts.createSourceFile(
    file.path,
    file.text,
    ts.ScriptTarget.Latest,
    true,
    scriptKindOf(file.path)
  );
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

/** Whether a declaration's name binds `wanted`: the name itself, or a name of a destructuring. */
function bindsName(name: ts.BindingName, wanted: string): boolean {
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

function isFunction(node: ts.Node): node is ts.ArrowFunction | ts.FunctionExpression {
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
