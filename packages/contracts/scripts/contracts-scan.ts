// The TypeScript half of the copy scan that `bun run contracts:check` runs (docs/contracts.md,
// "Copies across languages"). It parses each TypeScript file it is given with the TypeScript
// compiler and finds, in each, the declarations the name rule reads, with their categories, and
// each zod object, with the members it declares, which the structural rule reads.
// scripts/contracts/scan.ts runs it beside the Go half, tools/contractscan, whose result has the
// same shape (ScanResult), and matches both with the register's schemas.
//
// A file is parsed once. While its tree is held, the scan records what it needs of it: each
// declaration and zod object the request may ask for, with its lines, its locator and its
// canonical text, and each variable's initializer in a small form (Ir) that names what it reads
// by its lexical binding, never by its spelling alone. Once every file is read, it decides which
// variables hold a zod schema and which members each zod object declares, following local
// aliases, `.extend`, `.merge`, `.pick`, `.omit` and spreads within a file and through the imports
// of the repository's own modules.
import { readFileSync } from "node:fs";
import { join, posix, resolve } from "node:path";
import ts from "typescript";

export type Language = "typescript" | "go";

/** The categories the name rule reads, each with its class: a shape, or a value or a function.
 * They are the categories of the name-scan capture tool; the scan reads no other. */
export const NAME_CATEGORIES = {
  "go-type": "shape",
  "go-local-type": "shape",
  "ts-type": "shape",
  "ts-class": "shape",
  "ts-zod": "shape",
  "go-const": "value-function",
  "go-var": "value-function",
  "go-local-const": "value-function",
  "go-local-var": "value-function",
  "go-func": "value-function",
  "go-method": "value-function",
  "ts-function": "value-function",
  "ts-var": "value-function",
  "ts-local-var": "value-function",
} as const;
export type NameCategory = keyof typeof NAME_CATEGORIES;

/** The categories of a zod object and a Go struct that no declaration names: the structural rule
 * reads them, and the name rule has no name to read. */
export const STRUCTURAL_CATEGORIES = [
  "ts-zod-object",
  "go-struct",
  "ts-schema-literal",
  "ts-builder-call",
] as const;
export type StructuralCategory = (typeof STRUCTURAL_CATEGORIES)[number];
export type Category = NameCategory | StructuralCategory;

/** A declaration that holds another: its symbol and its lines. */
export interface Span {
  symbol: string;
  startLine: number;
  endLine: number;
}

/**
 * One physical declaration the scan found. The Go half prints the same shape.
 *
 * `symbol` is the declared name, `Type.Method` for a Go method, and for a zod object or a Go
 * struct no declaration names, the symbol of the declaration that holds it, a slash, and the keys
 * or fields between them joined by dots (`object` or `struct` where none does). `name` is the
 * identifier the name rule reads: a Go method's bare name, and none for an unnamed object.
 * `line` is the line `at` is the text of, the name's, or the object's first; `occurrence` counts
 * the file's declarations of `symbol` in source order, and `at` is the trimmed text of `line`,
 * with `#<n>` where several of them share it. So a line that moves changes neither. `enclosing` is
 * each declaration that holds this one, outermost first. `members`, set for each zod object and Go
 * struct, are the members it declares, and `unresolved` says why they are unknown. `canonical`
 * normally holds the declaration's printer output, without comments or layout. A synthetic
 * builder call records that output, its builder's printer output, its supplied literals' printer
 * output and its resolved members together, so a dependency edit cannot seed a newly copied call.
 */
export interface Declaration {
  language: Language;
  path: string;
  symbol: string;
  name?: string | undefined;
  category: Category;
  line: number;
  startLine: number;
  endLine: number;
  at: string;
  occurrence: number;
  enclosing: Span[];
  members?: string[] | undefined;
  unresolved?: string | undefined;
  /** Why the shape is supplied at run time. Own members remain available to caller candidates. */
  builder?: string | undefined;
  /** Declared members whose schema value accepts omission; matching still reads declared names. */
  optionalMembers?: string[] | undefined;
  canonical: string;
}

/** A file the scan could not read, by its path and, where it has one, its line. */
export interface ScanFailure {
  language: Language;
  path: string;
  line?: number | undefined;
  message: string;
}

/** What a scan is asked for: the names the name rule matches, and the member lists the structural
 * rule matches, a zod object or a struct matching one when it declares every member of it. */
export interface ScanRequest {
  names: readonly string[];
  requirements: readonly (readonly string[])[];
}

export interface ScanResult {
  files: number;
  declarations: Declaration[];
  failures: ScanFailure[];
}

export const TYPESCRIPT_FILE = /\.(?:[cm]?ts|tsx)$/;

/** The version of the TypeScript compiler the scan parses and prints with. */
export const TYPESCRIPT_VERSION: string = ts.version;

// ---------------------------------------------------------------- the canonical text

/** The printer's view of printNode with no source file. The printer reads source text and line
 * positions only through the source file it is given (TypeScript's own checker prints with
 * none), so a node prints from its syntax alone: a literal from its value, a template from its raw
 * text, a list from its format. */
interface SourceFreePrinter {
  printNode(hint: ts.EmitHint, node: ts.Node, sourceFile: ts.SourceFile | undefined): string;
}

const printer: SourceFreePrinter = ts.createPrinter({
  removeComments: true,
  newLine: ts.NewLineKind.LineFeed,
});
const factory = ts.factory;

/** JSX drops the whitespace of a text child that holds a line break, and keeps whitespace within
 * one line: so a child reflowed across lines is the same child. */
function jsxChildText(text: string): string {
  if (!/[\r\n]/.test(text)) return text;
  const lines = text.split(/\r\n|\r|\n/);
  return lines
    .map((line, i) => {
      let kept = line;
      if (i > 0) kept = kept.replace(/^[ \t]+/, "");
      if (i < lines.length - 1) kept = kept.replace(/[ \t]+$/, "");
      return kept;
    })
    .filter((line) => line !== "")
    .join(" ");
}

/** The children of a JSX element as React receives them. An empty expression (`{}`, or braces
 * that hold only a comment) is no child, but it keeps the texts on either side of it two
 * children: where it stands between two texts it prints as `{}`, so `Hello{}world` is not
 * `Helloworld`; elsewhere it is dropped. */
function jsxChildren(children: readonly ts.JsxChild[]): ts.JsxChild[] {
  const empty = (child: ts.JsxChild | undefined) =>
    child !== undefined && ts.isJsxExpression(child) && child.expression === undefined;
  const text = (child: ts.JsxChild | undefined) =>
    child !== undefined && ts.isJsxText(child) && child.text !== "";
  const kept: ts.JsxChild[] = [];
  for (let i = 0; i < children.length; i++) {
    const child = children[i] as ts.JsxChild;
    if (!empty(child)) {
      kept.push(child);
      continue;
    }
    let next = i + 1;
    while (empty(children[next])) next++;
    if (text(kept[kept.length - 1]) && text(children[next]))
      kept.push(factory.createJsxExpression(undefined, factory.createOmittedExpression()));
    i = next - 1;
  }
  return kept;
}

/** A copy of the tree under `node` without the layout the parser records on its nodes: the line
 * break after an object's, an array's or a block's opening, a binding pattern's trailing comma,
 * and JSX text reflowed across lines. It builds new nodes and writes nothing to the parse. */
function dropLayout(node: ts.Node): ts.Node {
  const n = ts.visitEachChild(node, dropLayout, undefined);
  if (ts.isObjectLiteralExpression(n))
    return factory.createObjectLiteralExpression([...n.properties], false);
  if (ts.isArrayLiteralExpression(n))
    return factory.createArrayLiteralExpression([...n.elements], false);
  if (ts.isBlock(n)) return factory.createBlock([...n.statements], false);
  if (ts.isObjectBindingPattern(n)) return factory.createObjectBindingPattern([...n.elements]);
  if (ts.isArrayBindingPattern(n)) {
    const last = n.elements[n.elements.length - 1];
    return factory.createArrayBindingPattern(
      factory.createNodeArray([...n.elements], last !== undefined && ts.isOmittedExpression(last))
    );
  }
  if (ts.isJsxText(n)) return factory.createJsxText(jsxChildText(n.text));
  if (ts.isJsxElement(n))
    return factory.updateJsxElement(n, n.openingElement, jsxChildren(n.children), n.closingElement);
  if (ts.isJsxFragment(n))
    return factory.updateJsxFragment(
      n,
      n.openingFragment,
      jsxChildren(n.children),
      n.closingFragment
    );
  return n;
}

/** The canonical text of a declaration. A variable prints with its declaration list's keyword
 * (`const`, `let`, `var`, `using`) and its statement's modifiers (`export`, `declare`), so a
 * change of either is a change; a caught error prints as its catch clause's head. */
export function canonicalText(node: ts.Node): string {
  if (ts.isVariableDeclaration(node)) {
    const declaration = dropLayout(node) as ts.VariableDeclaration;
    if (ts.isCatchClause(node.parent))
      return `catch (${printer.printNode(ts.EmitHint.Unspecified, declaration, undefined)})`;
    const list = node.parent;
    const statement = ts.isVariableStatement(list.parent) ? list.parent : undefined;
    return printer.printNode(
      ts.EmitHint.Unspecified,
      factory.createVariableStatement(
        statement?.modifiers,
        factory.createVariableDeclarationList([declaration], list.flags & ts.NodeFlags.BlockScoped)
      ),
      undefined
    );
  }
  return printer.printNode(ts.EmitHint.Unspecified, dropLayout(node), undefined);
}

// ---------------------------------------------------------------- what a file holds

/** Where an expression is in its file: its start, without leading trivia, and its end. */
type Range = readonly [number, number];

/** An expression as the scan reads it: what each identifier names by its lexical binding, the
 * property reads and calls of a chain, the keys and spreads of an object literal, what a function
 * returns where it returns from one place, and nothing of any other expression but what it is.
 * Each keeps its range, where the type checker reads it when the scan cannot. */
type Ir = (
  | { k: "z" }
  | { k: "binding"; file: string; id: number }
  | { k: "get"; base: Ir; name: string }
  | { k: "call"; callee: Ir; args: Ir[] }
  | { k: "object"; props: Prop[] }
  | { k: "function"; returns: Ir | undefined; why: string }
  | { k: "opaque"; why: string }
) & { at?: Range };
type Prop = { key: string } | { spread: Ir } | { unknown: string; at: Range };

type Binding =
  | { kind: "value"; name: string; ir: Ir | undefined }
  | { kind: "function"; name: string; ir: Ir | undefined; body: boolean }
  | { kind: "import"; name: string; module: string; imported: string }
  | { kind: "zod"; name: string; imported?: true }
  | { kind: "other"; name: string; what: string };

type ExportTarget = { local: number } | { module: string; name: string };

/** What the scan keeps of a file once its tree is gone. */
interface FileScan {
  path: string;
  bindings: Binding[];
  exports: Map<string, ExportTarget>;
  stars: string[];
}

/** A declaration or a zod object of a file, as the first pass leaves it for the second. */
interface Pending {
  file: FileScan;
  decl: Declaration;
  byName: boolean;
  /** A variable's binding, whose value decides whether it is `ts-zod`, and whether it is at the
   * top of its file or namespace. */
  variable?: { id: number; top: boolean };
  /** The call that builds a zod object: `z.object(...)` and its kin, or `.extend`, `.merge`,
   * `.pick` or `.omit` of one. */
  construction?: Ir;
  anonymous: boolean;
  /** Where its name, or the object, starts in the file: its source order. */
  offset: number;
}

interface LiteralSite {
  at: Range;
  candidate: Pending;
  members?: LiteralMembers;
}

interface CallSite {
  candidate: Pending;
  at: Range;
  arguments: { index: number; value: Ir }[];
}

const ZOD_MODULE = /^zod(?:\/|$)/;

/** The calls of `z` that build a zod object, and the methods of a zod object that build another
 * with the members they name. */
const OBJECT_ROOTS: Record<string, true> = { object: true, strictObject: true, looseObject: true };
const DERIVES: Record<string, true> = {
  extend: true,
  safeExtend: true,
  merge: true,
  pick: true,
  omit: true,
};
/** The methods of a zod object that give a zod object of the same members. The scan reads an
 * object that `optional`, `nullable` and their kin wrap as the object itself, so `unwrap` gives
 * it back. */
const KEEPS: Record<string, true> = {
  brand: true,
  catch: true,
  catchall: true,
  check: true,
  clone: true,
  default: true,
  describe: true,
  loose: true,
  meta: true,
  nonoptional: true,
  nullable: true,
  nullish: true,
  optional: true,
  overwrite: true,
  partial: true,
  passthrough: true,
  prefault: true,
  readonly: true,
  refine: true,
  register: true,
  required: true,
  strict: true,
  strip: true,
  superRefine: true,
  unwrap: true,
};
/** The reads of a parse result, which is a value of a schema and no schema: the capture tool's
 * list. */
const RESULT: Record<string, true> = {
  parse: true,
  safeParse: true,
  parseAsync: true,
  safeParseAsync: true,
  spa: true,
  decode: true,
  safeDecode: true,
  encode: true,
  data: true,
  error: true,
  success: true,
  issues: true,
};

/** Constructors with schema-valued results in the pinned zod namespace. Other expressions
 * remain type-checker questions, including other namespace utilities and custom factories. */
const SCHEMA_FACTORIES: Record<string, true> = {
  string: true,
  number: true,
  boolean: true,
  bigint: true,
  date: true,
  symbol: true,
  undefined: true,
  null: true,
  void: true,
  any: true,
  unknown: true,
  never: true,
  literal: true,
  enum: true,
  object: true,
  strictObject: true,
  looseObject: true,
  array: true,
  tuple: true,
  union: true,
  intersection: true,
  discriminatedUnion: true,
  record: true,
  map: true,
  set: true,
  lazy: true,
  custom: true,
  instanceof: true,
  function: true,
  promise: true,
  optional: true,
  nullable: true,
  nullish: true,
};

function strip(expr: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(expr) ||
    ts.isAsExpression(expr) ||
    ts.isSatisfiesExpression(expr) ||
    ts.isNonNullExpression(expr) ||
    ts.isTypeAssertionExpression(expr)
  ) {
    expr = expr.expression;
  }
  return expr;
}

/** The node that holds `node` as its value through parentheses and type assertions. */
function outer(node: ts.Node): ts.Node {
  while (
    (ts.isParenthesizedExpression(node.parent) ||
      ts.isAsExpression(node.parent) ||
      ts.isSatisfiesExpression(node.parent) ||
      ts.isNonNullExpression(node.parent) ||
      ts.isTypeAssertionExpression(node.parent)) &&
    node.parent.expression === node
  ) {
    node = node.parent;
  }
  return node;
}

function isFunctionScope(node: ts.Node): boolean {
  return ts.isFunctionLike(node) || ts.isSourceFile(node) || ts.isModuleBlock(node);
}

function isBlockScope(node: ts.Node): boolean {
  return (
    ts.isSourceFile(node) ||
    ts.isModuleBlock(node) ||
    ts.isBlock(node) ||
    ts.isCaseBlock(node) ||
    ts.isForStatement(node) ||
    ts.isForInStatement(node) ||
    ts.isForOfStatement(node) ||
    ts.isCatchClause(node) ||
    ts.isClassStaticBlockDeclaration(node)
  );
}

function nearest(node: ts.Node, test: (node: ts.Node) => boolean): ts.Node {
  let at = node.parent;
  while (!test(at)) at = at.parent;
  return at;
}

/** The text of a property name the scan can read: an identifier, a string or a number, or a
 * computed name that is a string or numeric literal. */
function keyText(name: ts.PropertyName): string | undefined {
  if (ts.isIdentifier(name) || ts.isPrivateIdentifier(name)) return name.text;
  if (ts.isStringLiteralLike(name) || ts.isNumericLiteral(name)) return name.text;
  if (ts.isComputedPropertyName(name)) {
    const expression = strip(name.expression);
    if (ts.isStringLiteralLike(expression) || ts.isNumericLiteral(expression))
      return expression.text;
  }
  return undefined;
}

function hasModifier(node: ts.Node, kind: ts.SyntaxKind): boolean {
  return (
    ts.canHaveModifiers(node) && (ts.getModifiers(node) ?? []).some((mod) => mod.kind === kind)
  );
}

/** A named declaration the name rule reads, with its symbol and the identifier it is named by. */
interface NamedNode {
  node: ts.Node;
  name: ts.Identifier;
  category: NameCategory | "variable";
}

function namedNode(node: ts.Node): NamedNode | undefined {
  if (
    (ts.isTypeAliasDeclaration(node) ||
      ts.isInterfaceDeclaration(node) ||
      ts.isEnumDeclaration(node)) &&
    ts.isIdentifier(node.name)
  ) {
    return { node, name: node.name, category: "ts-type" };
  }
  if (ts.isClassDeclaration(node) && node.name !== undefined)
    return { node, name: node.name, category: "ts-class" };
  if (ts.isFunctionDeclaration(node) && node.name !== undefined)
    return { node, name: node.name, category: "ts-function" };
  if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name))
    return { node, name: node.name, category: "variable" };
  return undefined;
}

/** The symbol a declaration that holds another gives it as a locator: a named declaration's
 * name, a namespace's, and a class member as `Class.member`. */
function holderSymbol(node: ts.Node): string | undefined {
  const named = namedNode(node);
  if (named !== undefined) return named.name.text;
  if (ts.isModuleDeclaration(node) && ts.isIdentifier(node.name)) return node.name.text;
  if (
    (ts.isMethodDeclaration(node) ||
      ts.isPropertyDeclaration(node) ||
      ts.isGetAccessorDeclaration(node) ||
      ts.isSetAccessorDeclaration(node) ||
      ts.isConstructorDeclaration(node)) &&
    (ts.isClassDeclaration(node.parent) || ts.isClassExpression(node.parent))
  ) {
    const member = ts.isConstructorDeclaration(node) ? "constructor" : keyText(node.name);
    return `${node.parent.name?.text ?? "(class)"}.${member ?? "(member)"}`;
  }
  return undefined;
}

/** Primitive-valued objects cannot be schema shapes. The remaining expressions are checked by
 * their actual value types, including identifiers, calls, accessors and local spreads. */
function possibleSchemaLiteral(node: ts.ObjectLiteralExpression): boolean {
  return (
    node.properties.length > 0 &&
    node.properties.every((property) => {
      if (
        ts.isSpreadAssignment(property) ||
        ts.isShorthandPropertyAssignment(property) ||
        ts.isGetAccessorDeclaration(property)
      )
        return true;
      if (!ts.isPropertyAssignment(property)) return false;
      const value = strip(property.initializer);
      return (
        ts.isIdentifier(value) ||
        ts.isCallExpression(value) ||
        ts.isPropertyAccessExpression(value) ||
        ts.isElementAccessExpression(value) ||
        ts.isNewExpression(value) ||
        ts.isConditionalExpression(value) ||
        ts.isAwaitExpression(value) ||
        ts.isObjectLiteralExpression(value)
      );
    })
  );
}

class FileReader {
  readonly scan: FileScan;
  private readonly scopes = new Map<ts.Node, Map<string, number>>();
  /** Each variable's own binding, which a name its scope declares twice cannot hide. */
  private readonly variables = new Map<ts.VariableDeclaration, number>();
  private readonly lineStarts: readonly number[];
  readonly pending: Pending[] = [];
  readonly literalSites: LiteralSite[] = [];
  readonly callSites: CallSite[] = [];
  /** Each named declaration the name rule reads, by symbol, for `at` and `occurrence`. */
  private readonly named = new Map<string, NamedNode[]>();

  constructor(
    private readonly source: ts.SourceFile,
    private readonly request: { names: Set<string>; structural?: boolean },
    path = source.fileName
  ) {
    this.scan = { path, bindings: [], exports: new Map(), stars: [] };
    this.lineStarts = source.getLineStarts();
  }

  /** Whether the parser refused any of the file: the line of its first node in error. */
  errorLine(): number | undefined {
    let line: number | undefined;
    const visit = (node: ts.Node) => {
      if (line !== undefined) return;
      if ((node.flags & ts.NodeFlags.ThisNodeHasError) !== 0) {
        line = this.line(node.getStart(this.source));
        return;
      }
      ts.forEachChild(node, visit);
    };
    visit(this.source);
    return line;
  }

  private line(position: number): number {
    return this.source.getLineAndCharacterOfPosition(position).line + 1;
  }

  private lineText(line: number): string {
    const start = this.lineStarts[line - 1] ?? 0;
    const end = this.lineStarts[line] ?? this.source.text.length;
    return this.source.text.slice(start, end).trim();
  }

  private declare(scope: ts.Node, name: string, binding: Binding): number {
    const id = this.scan.bindings.push(binding) - 1;
    let names = this.scopes.get(scope);
    if (names === undefined) {
      names = new Map();
      this.scopes.set(scope, names);
    }
    if (!names.has(name)) names.set(name, id);
    return id;
  }

  private lookup(name: string, from: ts.Node): number | undefined {
    for (let at: ts.Node | undefined = from; at !== undefined; at = at.parent) {
      const id = this.scopes.get(at)?.get(name);
      if (id !== undefined) return id;
    }
    return undefined;
  }

  /** The first walk: each binding, in the scope that holds it, and what the file exports. A
   * function's overloads are one binding, its implementation's. */
  collect(): void {
    const values: { id: number; init: ts.Expression | undefined }[] = [];
    const functions: { id: number; node: ts.FunctionDeclaration }[] = [];
    const visit = (node: ts.Node) => {
      if (ts.isImportDeclaration(node)) this.imports(node);
      else if (ts.isVariableDeclaration(node)) {
        const list = node.parent;
        const scope = ts.isCatchClause(list)
          ? list
          : (list.flags & ts.NodeFlags.BlockScoped) !== 0
            ? nearest(list, isBlockScope)
            : nearest(list, isFunctionScope);
        if (ts.isIdentifier(node.name)) {
          const binding: Binding = ts.isCatchClause(list)
            ? { kind: "other", name: node.name.text, what: "a caught error" }
            : { kind: "value", name: node.name.text, ir: undefined };
          const id = this.declare(scope, node.name.text, binding);
          if (binding.kind === "value") {
            values.push({ id, init: node.initializer });
            this.variables.set(node, id);
          }
        } else this.destructured(node.name, scope);
      } else if (ts.isParameter(node)) {
        if (ts.isIdentifier(node.name)) {
          // A host's zod facade is passed as a parameter named z, as zodSchemaApi's callers do.
          const binding: Binding =
            node.name.text === "z"
              ? { kind: "zod", name: "z" }
              : { kind: "other", name: node.name.text, what: "a parameter" };
          this.declare(node.parent, node.name.text, binding);
        } else this.destructured(node.name, node.parent);
      } else if (ts.isFunctionDeclaration(node) && node.name !== undefined) {
        const scope = nearest(node, isBlockScope);
        const binding: Binding = {
          kind: "function",
          name: node.name.text,
          ir: undefined,
          body: node.body !== undefined,
        };
        const id = this.declare(scope, node.name.text, binding);
        const names = this.scopes.get(scope);
        const first = names?.get(node.name.text);
        const declared = first === undefined ? undefined : this.scan.bindings[first];
        if (binding.body && declared?.kind === "function" && !declared.body)
          names?.set(node.name.text, id);
        functions.push({ id, node });
      } else if ((ts.isClassDeclaration(node) || ts.isEnumDeclaration(node)) && node.name) {
        this.declare(nearest(node, isBlockScope), node.name.text, {
          kind: "other",
          name: node.name.text,
          what: ts.isClassDeclaration(node) ? "a class" : "an enum",
        });
      } else if (ts.isModuleDeclaration(node) && ts.isIdentifier(node.name)) {
        this.declare(nearest(node, isBlockScope), node.name.text, {
          kind: "other",
          name: node.name.text,
          what: "a namespace",
        });
      } else if ((ts.isFunctionExpression(node) || ts.isClassExpression(node)) && node.name) {
        this.declare(node, node.name.text, {
          kind: "other",
          name: node.name.text,
          what: "a function or class expression",
        });
      }
      ts.forEachChild(node, visit);
    };
    visit(this.source);
    for (const { id, init } of values) {
      const binding = this.scan.bindings[id];
      if (binding?.kind === "value" && init !== undefined) binding.ir = this.ir(init, 0);
    }
    for (const { id, node } of functions) {
      const binding = this.scan.bindings[id];
      if (binding?.kind === "function") binding.ir = this.functionIr(node, 0);
    }
    this.exportsOf();
  }

  private imports(node: ts.ImportDeclaration): void {
    const clause = node.importClause;
    if (clause === undefined || clause.isTypeOnly || !ts.isStringLiteral(node.moduleSpecifier))
      return;
    const module = node.moduleSpecifier.text;
    const zod = ZOD_MODULE.test(module);
    const bind = (name: string, imported: string) =>
      this.declare(
        this.source,
        name,
        zod && (imported === "*" || imported === "default" || imported === "z")
          ? { kind: "zod", name, imported: true }
          : { kind: "import", name, module, imported }
      );
    if (clause.name !== undefined) bind(clause.name.text, "default");
    const bindings = clause.namedBindings;
    if (bindings !== undefined && ts.isNamespaceImport(bindings)) bind(bindings.name.text, "*");
    else if (bindings !== undefined) {
      for (const element of bindings.elements) {
        if (!element.isTypeOnly)
          bind(element.name.text, (element.propertyName ?? element.name).text);
      }
    }
  }

  private destructured(pattern: ts.BindingName, scope: ts.Node): void {
    if (ts.isIdentifier(pattern)) {
      this.declare(scope, pattern.text, {
        kind: "other",
        name: pattern.text,
        what: "a destructured binding",
      });
      return;
    }
    for (const element of pattern.elements) {
      if (ts.isBindingElement(element)) this.destructured(element.name, scope);
    }
  }

  private exportsOf(): void {
    for (const statement of this.source.statements) {
      const exported = hasModifier(statement, ts.SyntaxKind.ExportKeyword);
      if (exported && ts.isVariableStatement(statement)) {
        for (const declaration of statement.declarationList.declarations) {
          if (!ts.isIdentifier(declaration.name)) continue;
          const id = this.variables.get(declaration);
          if (id !== undefined) this.scan.exports.set(declaration.name.text, { local: id });
        }
      } else if (
        exported &&
        (ts.isFunctionDeclaration(statement) ||
          ts.isClassDeclaration(statement) ||
          ts.isEnumDeclaration(statement)) &&
        statement.name !== undefined
      ) {
        const id = this.lookup(statement.name.text, statement);
        if (id !== undefined) this.scan.exports.set(statement.name.text, { local: id });
      } else if (ts.isExportDeclaration(statement) && !statement.isTypeOnly) {
        const module =
          statement.moduleSpecifier !== undefined && ts.isStringLiteral(statement.moduleSpecifier)
            ? statement.moduleSpecifier.text
            : undefined;
        const clause = statement.exportClause;
        if (clause === undefined) {
          if (module !== undefined) this.scan.stars.push(module);
        } else if (ts.isNamespaceExport(clause)) {
          if (module !== undefined) this.scan.exports.set(clause.name.text, { module, name: "*" });
        } else {
          for (const element of clause.elements) {
            if (element.isTypeOnly) continue;
            const local = (element.propertyName ?? element.name).text;
            if (module !== undefined) {
              this.scan.exports.set(element.name.text, { module, name: local });
            } else {
              const id = this.lookup(local, statement);
              if (id !== undefined) this.scan.exports.set(element.name.text, { local: id });
            }
          }
        }
      }
    }
  }

  /** Proves only pinned namespace constructors and their schema-preserving chains. A parameter
   * named z, an unknown factory or another value still needs its real type. */
  private schemaValue(ir: Ir, seen = new Set<number>()): { optional: boolean } | undefined {
    if (ir.k === "binding") {
      if (seen.has(ir.id)) return undefined;
      seen.add(ir.id);
      const binding = this.scan.bindings[ir.id];
      return binding?.kind === "value" && binding.ir !== undefined
        ? this.schemaValue(binding.ir, seen)
        : undefined;
    }
    if (ir.k !== "call" || ir.callee.k !== "get") return undefined;
    const { base, name } = ir.callee;
    if (base.k === "binding") {
      const binding = this.scan.bindings[base.id];
      if (binding?.kind === "zod" && binding.imported && SCHEMA_FACTORIES[name] === true)
        return { optional: name === "optional" || name === "nullish" || name === "undefined" };
    }
    const value = this.schemaValue(base, seen);
    return value !== undefined && (KEEPS[name] === true || DERIVES[name] === true)
      ? { optional: value.optional || name === "optional" || name === "nullish" }
      : undefined;
  }

  private syntaxMembers(node: ts.ObjectLiteralExpression): LiteralMembers | undefined {
    const keys: string[] = [];
    const optional: string[] = [];
    for (const property of node.properties) {
      if (!ts.isPropertyAssignment(property) && !ts.isShorthandPropertyAssignment(property))
        return undefined;
      const key = keyText(property.name);
      if (key === undefined) return undefined;
      const value = this.schemaValue(
        this.ir(ts.isPropertyAssignment(property) ? property.initializer : property.name, 0)
      );
      if (value === undefined) return undefined;
      keys.push(key);
      if (value.optional) optional.push(key);
    }
    return { keys: [...new Set(keys)], optional: [...new Set(optional)] };
  }
  /** `expr` as the scan reads it, each identifier by the binding its scope gives it. What it does
   * not read is opaque, with a phrase that says what it is. */
  private ir(expr: ts.Expression, depth: number): Ir {
    const e = strip(expr);
    const at: Range = [e.getStart(this.source), e.end];
    if (depth > 64)
      return { k: "opaque", why: "an expression nested more than 64 levels deep", at };
    if (ts.isIdentifier(e)) {
      const id = this.lookup(e.text, e);
      if (id !== undefined) return { k: "binding", file: this.scan.path, id, at };
      // The capture tool's rule: `z` is zod's namespace, even where the file declares no z.
      if (e.text === "z") return { k: "z", at };
      return { k: "opaque", why: `${e.text}, which no scope of its file declares`, at };
    }
    if (ts.isPropertyAccessExpression(e) && ts.isIdentifier(e.name))
      return { k: "get", base: this.ir(e.expression, depth + 1), name: e.name.text, at };
    if (ts.isElementAccessExpression(e)) {
      const argument = strip(e.argumentExpression);
      if (ts.isStringLiteralLike(argument))
        return { k: "get", base: this.ir(e.expression, depth + 1), name: argument.text, at };
    }
    if (ts.isCallExpression(e)) {
      return {
        k: "call",
        callee: this.ir(e.expression, depth + 1),
        args: e.arguments.map(
          (arg): Ir =>
            ts.isSpreadElement(arg)
              ? { k: "opaque", why: "a spread of arguments" }
              : this.ir(arg, depth + 1)
        ),
        at,
      };
    }
    if (ts.isObjectLiteralExpression(e)) {
      return {
        k: "object",
        props: e.properties.map((property): Prop => {
          if (ts.isSpreadAssignment(property))
            return { spread: this.ir(property.expression, depth + 1) };
          if (ts.isShorthandPropertyAssignment(property)) return { key: property.name.text };
          const key = property.name === undefined ? undefined : keyText(property.name);
          if (key !== undefined) return { key };
          const name = property.name;
          const range: Range =
            name !== undefined && ts.isComputedPropertyName(name)
              ? [name.expression.getStart(this.source), name.expression.end]
              : [property.getStart(this.source), property.end];
          return { unknown: "a computed key", at: range };
        }),
        at,
      };
    }
    if (ts.isArrowFunction(e) || ts.isFunctionExpression(e)) return this.functionIr(e, depth);
    return { k: "opaque", why: article(ts.SyntaxKind[e.kind]), at };
  }

  /** A function as the scan reads it: the one expression it returns, where it returns from one
   * place, read in its own scope, so a call of it is what that expression is. */
  private functionIr(fn: ts.FunctionLikeDeclaration, depth: number): Ir {
    const body = fn.body;
    if (body === undefined) return { k: "function", returns: undefined, why: "it has no body" };
    if (!ts.isBlock(body)) return { k: "function", returns: this.ir(body, depth + 1), why: "" };
    const returned: ts.ReturnStatement[] = [];
    const visit = (node: ts.Node) => {
      if (ts.isReturnStatement(node)) returned.push(node);
      if (!ts.isFunctionLike(node) && !ts.isClassLike(node)) ts.forEachChild(node, visit);
    };
    ts.forEachChild(body, visit);
    const [only] = returned;
    if (returned.length !== 1 || only?.expression === undefined)
      return {
        k: "function",
        returns: undefined,
        why: returned.length > 1 ? "it returns from more than one place" : "it returns no value",
      };
    return { k: "function", returns: this.ir(only.expression, depth + 1), why: "" };
  }

  /** The declarations that hold `node`, outermost first. */
  private enclosing(node: ts.Node): { spans: Span[]; innermost: ts.Node | undefined } {
    const spans: Span[] = [];
    let innermost: ts.Node | undefined;
    for (let at = node.parent; at !== undefined && !ts.isSourceFile(at); at = at.parent) {
      const symbol = holderSymbol(at);
      if (symbol === undefined) continue;
      innermost ??= at;
      spans.unshift({
        symbol,
        startLine: this.line(at.getStart(this.source)),
        endLine: this.line(at.end),
      });
    }
    return { spans, innermost };
  }

  /** The second walk: each named declaration the name rule reads, and each call that builds a zod
   * object, kept where the request may ask for it. */
  visit(): void {
    const byNode = new Map<ts.Node, Pending>();
    const named = (found: NamedNode): Pending => {
      let pending = byNode.get(found.node);
      if (pending !== undefined) return pending;
      const { node, name } = found;
      const statement =
        ts.isVariableDeclaration(node) &&
        ts.isVariableDeclarationList(node.parent) &&
        ts.isVariableStatement(node.parent.parent) &&
        node.parent.declarations.length === 1
          ? node.parent.parent
          : node;
      const offset = name.getStart(this.source);
      const line = this.line(offset);
      pending = {
        file: this.scan,
        offset,
        byName: this.request.names.has(name.text),
        anonymous: false,
        decl: {
          language: "typescript",
          path: this.scan.path,
          symbol: name.text,
          name: name.text,
          category: found.category === "variable" ? "ts-var" : found.category,
          line,
          startLine: this.line(statement.getStart(this.source)),
          endLine: this.line(statement.end),
          at: this.lineText(line),
          occurrence: 0,
          enclosing: this.enclosing(node).spans,
          canonical: canonicalText(node),
        },
      };
      if (found.category === "variable" && ts.isVariableDeclaration(node)) {
        const list = node.parent;
        const top =
          ts.isVariableStatement(list.parent) &&
          (ts.isSourceFile(list.parent.parent) || ts.isModuleBlock(list.parent.parent));
        pending.decl.category = top ? "ts-var" : "ts-local-var";
        const id = this.variables.get(node);
        if (id !== undefined) pending.variable = { id, top };
      }
      byNode.set(node, pending);
      this.pending.push(pending);
      return pending;
    };
    const walk = (node: ts.Node) => {
      const found = namedNode(node);
      if (found !== undefined) {
        const list = this.named.get(found.name.text) ?? [];
        list.push(found);
        this.named.set(found.name.text, list);
        if (this.request.names.has(found.name.text)) named(found);
      }
      if (ts.isCallExpression(node)) this.construction(node, named);
      if (this.request.structural && ts.isCallExpression(node)) {
        const arguments_ = node.arguments.flatMap((argument, index) => {
          if (ts.isSpreadElement(argument)) return [];
          const expression = strip(argument);
          if (ts.isObjectLiteralExpression(expression) && !possibleSchemaLiteral(expression))
            return [];
          const value = this.ir(argument, 0);
          return value.k === "binding" || value.k === "object" || value.k === "get"
            ? [{ index, value }]
            : [];
        });
        if (arguments_.length > 0)
          this.callSites.push({
            candidate: this.structuralCandidate(node, "ts-builder-call", "call"),
            at: [node.getStart(this.source), node.end],
            arguments: arguments_,
          });
      }
      if (
        this.request.structural &&
        ts.isObjectLiteralExpression(node) &&
        possibleSchemaLiteral(node)
      )
        this.literalSites.push({
          at: [node.getStart(this.source), node.end],
          candidate: this.structuralCandidate(node, "ts-schema-literal", "literal"),
          members: this.syntaxMembers(node),
        });
      ts.forEachChild(node, walk);
    };
    walk(this.source);
    for (const pending of this.pending) {
      if (pending.anonymous) continue;
      const group = this.named.get(pending.decl.symbol) ?? [];
      const texts = group.map(({ name }) => this.lineText(this.line(name.getStart(this.source))));
      const index = group.findIndex(({ node }) => byNode.get(node) === pending);
      pending.decl.occurrence = index + 1;
      const text = texts[index] ?? pending.decl.at;
      const same = texts.filter((other) => other === text).length;
      if (same > 1) {
        const nth = texts.slice(0, index + 1).filter((other) => other === text).length;
        pending.decl.at = `${text}#${nth}`;
      }
    }
  }

  /** A call that builds a zod object, where no call above it in its chain builds one from it:
   * that one is the object. The object is the variable's whose initializer the chain is, through
   * the methods that keep its members, or else no declaration's. */
  private construction(call: ts.CallExpression, named: (found: NamedNode) => Pending): void {
    const callee = call.expression;
    if (!ts.isPropertyAccessExpression(callee) || !ts.isIdentifier(callee.name)) return;
    const method = callee.name.text;
    if (OBJECT_ROOTS[method] !== true && DERIVES[method] !== true) return;
    let top: ts.Node = call;
    for (;;) {
      const held = outer(top);
      const access = held.parent;
      if (
        !ts.isPropertyAccessExpression(access) ||
        access.expression !== held ||
        !ts.isIdentifier(access.name) ||
        !ts.isCallExpression(access.parent) ||
        access.parent.expression !== access
      ) {
        top = held;
        break;
      }
      if (DERIVES[access.name.text] === true) return;
      if (KEEPS[access.name.text] !== true) {
        top = held;
        break;
      }
      top = access.parent;
    }
    const construction = this.ir(call, 0);
    const holder = top.parent;
    if (
      ts.isVariableDeclaration(holder) &&
      holder.initializer === top &&
      ts.isIdentifier(holder.name)
    ) {
      const pending = named({ node: holder, name: holder.name, category: "variable" });
      pending.construction = construction;
      return;
    }
    const pending = this.structuralCandidate(top, "ts-zod-object", "object");
    pending.construction = construction;
    this.pending.push(pending);
  }

  /** A structural-only occurrence, located by its enclosing declaration and property path. */
  structuralCandidate(node: ts.Node, category: StructuralCategory, suffix: string): Pending {
    const { spans, innermost } = this.enclosing(node);
    const keys: string[] = [];
    for (let at = node.parent; at !== undefined && at !== innermost; at = at.parent) {
      if (ts.isPropertyAssignment(at)) keys.unshift(keyText(at.name) ?? "(key)");
    }
    const holderName = innermost === undefined ? "" : (holderSymbol(innermost) ?? "");
    const offset = node.getStart(this.source);
    const line = this.line(offset);
    const label = keys.length > 0 ? keys.join(".") : suffix;
    return {
      file: this.scan,
      offset,
      byName: false,
      anonymous: true,
      decl: {
        language: "typescript",
        path: this.scan.path,
        symbol: `${holderName}/${keys.length > 0 && category !== "ts-zod-object" ? `${label}/` : ""}${category === "ts-zod-object" ? label : suffix}`,
        category,
        line,
        startLine: line,
        endLine: this.line(node.end),
        at: this.lineText(line),
        occurrence: 0,
        enclosing: spans,
        canonical: canonicalText(node),
      },
    };
  }
}

function article(kind: string | undefined): string {
  const words = (kind ?? "expression").replace(/([a-z])([A-Z])/g, "$1 $2").toLowerCase();
  return /^[aeiou]/.test(words) ? `an ${words}` : `a ${words}`;
}

// ---------------------------------------------------------------- modules

interface WorkspacePackage {
  dir: string;
  manifest: Record<string, unknown>;
}

const CONDITIONS = ["bun", "types", "import", "default", "require", "node"];

/** Where the repository's own modules are: each relative import, probed as TypeScript resolves a
 * bundler's import, and each import of a workspace package, through its `exports`. A specifier
 * of any other package is not the repository's and resolves to nothing. */
export class Modules {
  private readonly packages = new Map<string, WorkspacePackage>();
  private readonly cache = new Map<string, string | undefined>();

  constructor(
    root: string,
    files: readonly string[],
    private readonly scanned: ReadonlySet<string>
  ) {
    for (const file of files) {
      if (file !== "package.json" && !file.endsWith("/package.json")) continue;
      let manifest: unknown;
      try {
        manifest = JSON.parse(readFileSync(join(root, file), "utf8"));
      } catch {
        continue;
      }
      if (manifest === null || typeof manifest !== "object") continue;
      const name = Reflect.get(manifest, "name");
      if (typeof name === "string" && !this.packages.has(name)) {
        this.packages.set(name, {
          dir: posix.dirname(file),
          manifest: manifest as Record<string, unknown>,
        });
      }
    }
  }

  /** Whether `specifier` names a module of the repository, which must resolve. */
  isOwn(specifier: string): boolean {
    return specifier.startsWith(".") || this.packageOf(specifier) !== undefined;
  }

  resolve(from: string, specifier: string): string | undefined {
    const key = `${posix.dirname(from)}\0${specifier}`;
    if (this.cache.has(key)) return this.cache.get(key);
    const found = specifier.startsWith(".")
      ? this.probe(posix.join(posix.dirname(from), specifier))
      : this.fromPackage(specifier);
    this.cache.set(key, found);
    return found;
  }

  private probe(base: string): string | undefined {
    const normal = posix.normalize(base);
    const stem = normal.replace(/\.(?:[cm]?js|jsx)$/, "");
    const candidates = [
      normal,
      `${stem}.ts`,
      `${stem}.tsx`,
      `${stem}.d.ts`,
      `${stem}.mts`,
      `${stem}.cts`,
      `${normal}/index.ts`,
      `${normal}/index.tsx`,
    ];
    return candidates.find((candidate) => this.scanned.has(candidate));
  }

  private packageOf(specifier: string): [WorkspacePackage, string] | undefined {
    let best: string | undefined;
    for (const name of this.packages.keys()) {
      if (
        (specifier === name || specifier.startsWith(`${name}/`)) &&
        (best === undefined || name.length > best.length)
      )
        best = name;
    }
    const found = best === undefined ? undefined : this.packages.get(best);
    if (best === undefined || found === undefined) return undefined;
    return [found, `.${specifier.slice(best.length)}`];
  }

  private fromPackage(specifier: string): string | undefined {
    const found = this.packageOf(specifier);
    if (found === undefined) return undefined;
    const [pkg, sub] = found;
    const exports = pkg.manifest.exports;
    if (exports !== undefined) {
      const target = exportTarget(exports, sub);
      return target === undefined ? undefined : this.probe(posix.join(pkg.dir, target));
    }
    if (sub === ".") {
      for (const field of ["types", "module", "main"]) {
        const value = pkg.manifest[field];
        if (typeof value === "string") {
          const hit = this.probe(posix.join(pkg.dir, value));
          if (hit !== undefined) return hit;
        }
      }
      return (
        this.probe(posix.join(pkg.dir, "index")) ?? this.probe(posix.join(pkg.dir, "src/index"))
      );
    }
    return this.probe(posix.join(pkg.dir, sub));
  }
}

function condition(value: unknown): string | undefined {
  if (typeof value === "string") return value;
  if (Array.isArray(value)) {
    for (const item of value) {
      const found = condition(item);
      if (found !== undefined) return found;
    }
    return undefined;
  }
  if (value === null || typeof value !== "object") return undefined;
  for (const name of CONDITIONS) {
    if (name in value) {
      const found = condition(Reflect.get(value, name));
      if (found !== undefined) return found;
    }
  }
  return undefined;
}

/** The file a package's `exports` gives `sub` (`.` or `./<path>`), by its subpath patterns. */
function exportTarget(exports: unknown, sub: string): string | undefined {
  if (typeof exports === "string" || Array.isArray(exports))
    return sub === "." ? condition(exports) : undefined;
  if (exports === null || typeof exports !== "object") return undefined;
  const keys = Object.keys(exports);
  if (!keys.some((key) => key.startsWith("."))) return sub === "." ? condition(exports) : undefined;
  if (keys.includes(sub)) return condition(Reflect.get(exports, sub));
  let best: string | undefined;
  let bestStar = -1;
  // Select the pattern before reading its target: null blocks broader matches.
  for (const key of keys) {
    const star = key.indexOf("*");
    if (star < 0 || star < bestStar) continue;
    if (star === bestStar && best !== undefined && key.length <= best.length) continue;
    const prefix = key.slice(0, star);
    const suffix = key.slice(star + 1);
    if (sub.startsWith(prefix) && sub.endsWith(suffix) && sub.length >= key.length - 1) {
      best = key;
      bestStar = star;
    }
  }
  if (best === undefined) return undefined;
  const target = condition(Reflect.get(exports, best));
  const suffixLength = best.length - bestStar - 1;
  return target?.replaceAll("*", sub.slice(bestStar, sub.length - suffixLength));
}

// ---------------------------------------------------------------- what a value is

type Members = { keys: string[] } | { unresolved: string };

/** What an expression is to the scan: zod's namespace, a zod object with its members, another
 * zod schema, a shape (an object of zod schemas by key, from a literal or a zod object's
 * `.shape`), a parse result, a module's namespace, a function of the repository, or a value it
 * does not know, `missing` where it is a module of the repository that the scan cannot find or
 * that exports no such name. */
type Value =
  | { t: "zod" }
  | { t: "object"; members: Members }
  | { t: "schema" }
  | { t: "shape"; members: Members; schema: boolean; literal?: { file: string; at: Range } }
  | { t: "result" }
  | { t: "module"; file: string }
  | { t: "function"; file: string; key: string; name: string; ir: Ir | undefined }
  | { t: "unknown"; why: string; missing: boolean };

/** What the type checker says of the expression of `file` at `at`, where the scan cannot read it
 * from the syntax: the names of the shape its type is ("names"), of the shape its type's `shape`
 * property is ("shape"), or its one literal property name ("key"); undefined where the type
 * gives no finite answer. */
type TypeReader = ((
  file: string,
  at: Range,
  want: "names" | "shape" | "key"
) => string[] | undefined) & {
  inspect(file: string, visit: (source: ts.SourceFile, checker: ts.TypeChecker) => void): void;
};

const unknown = (why: string, missing = false): Value => ({ t: "unknown", why, missing });

function union(a: Members, b: Members): Members {
  if ("unresolved" in a) return a;
  if ("unresolved" in b) return b;
  return { keys: [...new Set([...a.keys, ...b.keys])] };
}

class Evaluator {
  private readonly memo = new Map<string, Value>();
  private readonly busy = new Set<string>();

  constructor(
    private readonly files: ReadonlyMap<string, FileScan>,
    private readonly modules: Modules,
    private readonly typed?: TypeReader
  ) {}

  binding(file: string, id: number): Value {
    const key = `${file}\0${id}`;
    const known = this.memo.get(key);
    if (known !== undefined) return known;
    if (this.busy.has(key)) return unknown("its value refers to itself");
    this.busy.add(key);
    const value = this.bindingValue(file, id, key);
    this.busy.delete(key);
    this.memo.set(key, value);
    return value;
  }

  private bindingValue(file: string, id: number, key: string): Value {
    const binding = this.files.get(file)?.bindings[id];
    if (binding === undefined) return unknown(`${file} holds no such binding`);
    switch (binding.kind) {
      case "zod":
        return { t: "zod" };
      case "other":
        return unknown(`${binding.name} is ${binding.what}`);
      case "function":
        return { t: "function", file, key, name: binding.name, ir: binding.ir };
      case "value": {
        if (binding.ir?.k === "function")
          return { t: "function", file, key, name: binding.name, ir: binding.ir };
        const value =
          binding.ir === undefined
            ? unknown(`${binding.name} has no value`)
            : binding.ir.k === "opaque"
              ? unknown(`${binding.name} holds ${binding.ir.why}`)
              : this.ir(binding.ir, file);
        // A host's zod facade bound to a variable named z, as zodSchemaApi's callers bind it.
        return binding.name === "z" && value.t === "unknown" && !value.missing
          ? { t: "zod" }
          : value;
      }
      case "import": {
        const target = this.modules.resolve(file, binding.module);
        if (target === undefined) {
          return unknown(
            `${binding.name} is imported from ${binding.module}, which the scan ${this.modules.isOwn(binding.module) ? "cannot find among the files it reads" : "does not read"}`,
            this.modules.isOwn(binding.module)
          );
        }
        return binding.imported === "*"
          ? { t: "module", file: target }
          : this.exported(target, binding.imported, new Set());
      }
    }
  }

  private exported(file: string, name: string, seen: Set<string>): Value {
    const key = `${file}\0${name}`;
    if (seen.has(key)) return unknown(`${file} re-exports ${name} in a cycle`, true);
    seen.add(key);
    const scan = this.files.get(file);
    if (scan === undefined) return unknown(`the scan reads no ${file}`, true);
    const target = scan.exports.get(name);
    if (target !== undefined) {
      if ("local" in target) return this.binding(file, target.local);
      const from = this.modules.resolve(file, target.module);
      if (from === undefined)
        return unknown(
          `${file} re-exports ${name} from ${target.module}, which the scan cannot find`,
          this.modules.isOwn(target.module)
        );
      return target.name === "*"
        ? { t: "module", file: from }
        : this.exported(from, target.name, seen);
    }
    for (const star of scan.stars) {
      const from = this.modules.resolve(file, star);
      if (from === undefined) continue;
      const value = this.exported(from, name, seen);
      if (!(value.t === "unknown" && value.why.includes(" exports no "))) return value;
    }
    return unknown(`${file} exports no ${name}`, true);
  }

  /** What `ir`, an expression of `file`, is. */
  ir(ir: Ir, file: string): Value {
    switch (ir.k) {
      case "z":
        return { t: "zod" };
      case "binding":
        return this.binding(ir.file, ir.id);
      case "opaque":
        return unknown(ir.why);
      case "object":
        return {
          t: "shape",
          members: this.props(ir.props, file),
          schema: false,
          literal: ir.at === undefined ? undefined : { file, at: ir.at },
        };
      case "function":
        return { t: "function", file, key: `${file}\0${ir.at?.[0]}`, name: "a function", ir };
      case "get":
        return this.get(this.ir(ir.base, file), ir.name);
      case "call":
        return this.call(ir, file);
    }
  }

  private get(base: Value, name: string): Value {
    switch (base.t) {
      case "module":
        return this.exported(base.file, name, new Set());
      case "zod":
        return { t: "schema" };
      case "object":
      case "schema":
        if (RESULT[name] === true) return { t: "result" };
        if (name === "shape")
          return {
            t: "shape",
            members:
              base.t === "object"
                ? base.members
                : { unresolved: "it reads the shape of a zod schema the scan reads as no object" },
            schema: true,
          };
        return { t: "schema" };
      case "shape":
        return { t: "schema" };
      case "function":
        return unknown(`it reads ${name} of ${base.name}`);
      case "result":
      case "unknown":
        return base;
    }
  }

  /** What a call of a function of the repository is: what the one expression it returns is, read
   * in its own file. */
  private invoke(fn: Extract<Value, { t: "function" }>): Value {
    if (fn.ir?.k !== "function") return unknown(`${fn.name} is no function the scan reads`);
    if (fn.ir.returns === undefined)
      return unknown(`${fn.name} returns no one value: ${fn.ir.why}`);
    if (this.busy.has(fn.key)) return unknown(`${fn.name} calls itself`);
    this.busy.add(fn.key);
    const value = this.ir(fn.ir.returns, fn.file);
    this.busy.delete(fn.key);
    return value;
  }

  private call(ir: Extract<Ir, { k: "call" }>, file: string): Value {
    if (ir.callee.k !== "get") {
      const callee = this.ir(ir.callee, file);
      if (callee.t === "function") return this.invoke(callee);
      return callee.t === "unknown"
        ? callee
        : unknown(`${this.describe(ir.callee)} is no function the scan reads`);
    }
    let base = this.ir(ir.callee.base, file);
    const method = ir.callee.name;
    const [first] = ir.args;
    // A zod object of the repository that the scan cannot find, as a module a path alias names,
    // is read by the members of the `shape` its type gives it.
    if (base.t === "unknown" && base.missing && DERIVES[method] === true) {
      const names = this.typedNames(ir.callee.base, file, "shape");
      if (names !== undefined) base = { t: "object", members: { keys: names } };
    }
    switch (base.t) {
      case "zod":
        if (OBJECT_ROOTS[method] === true)
          return { t: "object", members: this.shapeOf(first, file) };
        return { t: "schema" };
      case "object":
        if (method === "extend" || method === "safeExtend")
          return { t: "object", members: union(base.members, this.shapeOf(first, file)) };
        if (method === "merge")
          return { t: "object", members: union(base.members, this.objectOf(first, file)) };
        if (method === "pick" || method === "omit")
          return { t: "object", members: this.mask(base.members, first, method === "pick") };
        if (KEEPS[method] === true) return base;
        if (RESULT[method] === true) return { t: "result" };
        return { t: "schema" };
      case "schema":
        return RESULT[method] === true ? { t: "result" } : { t: "schema" };
      case "module": {
        const fn = this.exported(base.file, method, new Set());
        if (fn.t === "function") return this.invoke(fn);
        return fn.t === "unknown" ? fn : unknown(`${method} is no function the scan reads`);
      }
      case "result":
      case "unknown":
        return base;
      case "function":
      case "shape":
        return unknown(`it calls ${method}, which is no zod schema's`);
    }
  }

  /** What the type checker says of `ir`, where it has a range and there is a checker. */
  private typedNames(ir: Ir, file: string, want: "names" | "shape" | "key"): string[] | undefined {
    return ir.at === undefined || this.typed === undefined
      ? undefined
      : this.typed(file, ir.at, want);
  }

  /** A short spelling of `ir` for a reason: its names, property reads and calls. */
  private describe(ir: Ir): string {
    switch (ir.k) {
      case "z":
        return "z";
      case "binding":
        return this.files.get(ir.file)?.bindings[ir.id]?.name ?? "(a binding)";
      case "get":
        return `${this.describe(ir.base)}.${ir.name}`;
      case "call":
        return `${this.describe(ir.callee)}(…)`;
      case "object":
        return "{…}";
      case "function":
        return "(a function)";
      case "opaque":
        return "(…)";
    }
  }

  /** Whether the type checker may answer for a value: one the syntax leaves unknown, or the
   * `.shape` of a schema the scan reads as no object. A shape the syntax reads in part, as an
   * object literal that spreads an unknown value, is never asked about: its type drops the index
   * signature of what it spreads, and so the names that spread holds. */
  private checkable(value: Value): boolean {
    return (
      value.t === "unknown" ||
      (value.t === "shape" && value.schema && "unresolved" in value.members)
    );
  }

  /** The members of the shape `arg` is, which a zod object is built from or extended with: read
   * from the syntax, else from the names its type gives it. */
  private shapeOf(arg: Ir | undefined, file: string): Members {
    if (arg === undefined) return { unresolved: "it is given no shape" };
    const value = this.ir(arg, file);
    if (value.t === "shape" && "keys" in value.members) return value.members;
    const names = this.checkable(value) ? this.typedNames(arg, file, "names") : undefined;
    if (names !== undefined) return { keys: names };
    if (value.t === "shape") return value.members;
    if (value.t === "unknown")
      return { unresolved: `its shape ${this.describe(arg)} is unknown: ${value.why}` };
    return { unresolved: `its shape ${this.describe(arg)} is no object of schemas` };
  }

  private objectOf(arg: Ir | undefined, file: string): Members {
    if (arg === undefined) return { unresolved: "it merges nothing" };
    const value = this.ir(arg, file);
    if (value.t === "object") return value.members;
    const names = value.t === "unknown" ? this.typedNames(arg, file, "shape") : undefined;
    if (names !== undefined) return { keys: names };
    if (value.t === "unknown")
      return { unresolved: `it merges ${this.describe(arg)}, which is unknown: ${value.why}` };
    return { unresolved: `it merges ${this.describe(arg)}, which is no zod object` };
  }

  private mask(base: Members, arg: Ir | undefined, keep: boolean): Members {
    if ("unresolved" in base) return base;
    if (arg?.k !== "object" || !arg.props.every((prop) => "key" in prop))
      return { unresolved: `its ${keep ? "pick" : "omit"} mask is no object of literal keys` };
    const named = new Set(arg.props.map((prop) => ("key" in prop ? prop.key : "")));
    return { keys: base.keys.filter((key) => named.has(key) === keep) };
  }

  private props(props: Prop[], file: string): Members {
    let members: Members = { keys: [] };
    for (const prop of props) {
      if ("key" in prop) members = union(members, { keys: [prop.key] });
      else if ("unknown" in prop) {
        const key = this.typed?.(file, prop.at, "key");
        members = union(
          members,
          key === undefined ? { unresolved: `it holds ${prop.unknown}` } : { keys: key }
        );
      } else {
        const value = this.ir(prop.spread, file);
        const spread = this.describe(prop.spread);
        const names = this.checkable(value)
          ? this.typedNames(prop.spread, file, "names")
          : undefined;
        members = union(
          members,
          names !== undefined
            ? { keys: names }
            : value.t === "shape"
              ? value.members
              : value.t === "unknown"
                ? { unresolved: `it spreads ${spread}, which is unknown: ${value.why}` }
                : { unresolved: `it spreads ${spread}, which is no object of schemas` }
        );
      }
    }
    return members;
  }
}

function isZod(value: Value): boolean {
  return (
    value.t === "zod" ||
    value.t === "object" ||
    value.t === "schema" ||
    (value.t === "shape" && value.schema)
  );
}

// ---------------------------------------------------------------- the type checker

const NOT_A_VALUE = ts.TypeFlags.Undefined | ts.TypeFlags.Null | ts.TypeFlags.Void;

/** Zod carries its version's internal marker. Other tool-schema nodes must provide callable,
 * fluent SchemaNode methods; an unrelated parser such as JSON is not a schema value. */
function isSchemaType(checker: ts.TypeChecker, type: ts.Type): boolean {
  const parts = type.isUnion() ? type.types.filter((part) => !(part.flags & NOT_A_VALUE)) : [type];
  return (
    parts.length > 0 &&
    parts.every((part) => {
      if (part.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown | ts.TypeFlags.Never)) return false;
      if (
        checker.getPropertyOfType(part, "_zod") !== undefined ||
        (checker.getPropertyOfType(part, "_def") !== undefined &&
          checker.getPropertyOfType(part, "parse") !== undefined)
      )
        return true;
      return ["optional", "nullable", "describe"].every((name) => {
        const method = checker.getPropertyOfType(part, name);
        const at = method?.valueDeclaration ?? method?.getDeclarations()?.[0];
        if (method === undefined || at === undefined) return false;
        return checker
          .getTypeOfSymbolAtLocation(method, at)
          .getCallSignatures()
          .some((signature) =>
            checker.isTypeAssignableTo(checker.getReturnTypeOfSignature(signature), part)
          );
      });
    })
  );
}

/** The names of the shape `type` is: a finite set of property names with no index signature,
 * each a zod schema, the same names in each part of a union; undefined for any other type. */
function shapeNames(checker: ts.TypeChecker, type: ts.Type, at: ts.Node): string[] | undefined {
  if (type.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown | ts.TypeFlags.Never)) return undefined;
  const parts = type.isUnion() ? type.types.filter((part) => !(part.flags & NOT_A_VALUE)) : [type];
  let names: string[] | undefined;
  for (const part of parts) {
    if (!(part.flags & ts.TypeFlags.Object) && !part.isIntersection()) return undefined;
    if (checker.getIndexInfosOfType(part).length > 0) return undefined;
    if (part.getCallSignatures().length > 0 || part.getConstructSignatures().length > 0)
      return undefined;
    // The type of an object literal that spreads drops the index signature of what it spreads.
    const declarations = part.getSymbol()?.getDeclarations() ?? [];
    if (
      declarations.some(
        (declaration) =>
          ts.isObjectLiteralExpression(declaration) &&
          declaration.properties.some((property) => ts.isSpreadAssignment(property))
      )
    )
      return undefined;
    const properties = checker.getPropertiesOfType(part);
    if (
      properties.some(
        (property) =>
          property.getName().startsWith("__@") ||
          !isSchemaType(checker, checker.getTypeOfSymbolAtLocation(property, at))
      )
    )
      return undefined;
    const own = properties.map((property) => property.getName());
    if (names === undefined) names = own;
    else if ([...names].sort().join("\0") !== [...own].sort().join("\0")) return undefined;
  }
  return names;
}

/** The outermost node of `source` at `at`. */
function nodeAt(source: ts.SourceFile, [start, end]: Range): ts.Node | undefined {
  let found: ts.Node | undefined;
  const visit = (node: ts.Node) => {
    if (found !== undefined || node.pos > start || node.end < end) return;
    if (node.getStart(source) === start && node.end === end) found = node;
    else ts.forEachChild(node, visit);
  };
  ts.forEachChild(source, visit);
  return found;
}

/** The tsconfig.json nearest above `file`, by its path from the root, and its compiler options;
 * a bundler's options where there is none. */
function optionsFor(
  root: string,
  file: string,
  cache: Map<string, ts.CompilerOptions>
): { config: string; options: ts.CompilerOptions } {
  for (let dir = posix.dirname(file); ; dir = posix.dirname(dir)) {
    const config = dir === "." ? "tsconfig.json" : `${dir}/tsconfig.json`;
    if (ts.sys.fileExists(join(root, config))) {
      let options = cache.get(config);
      if (options === undefined) {
        const read = ts.readConfigFile(join(root, config), ts.sys.readFile);
        const parsed = ts.parseJsonConfigFileContent(read.config ?? {}, ts.sys, join(root, dir));
        options = { ...parsed.options, noEmit: true };
        cache.set(config, options);
      }
      return { config, options };
    }
    if (dir === ".") break;
  }
  return {
    config: "",
    options: {
      target: ts.ScriptTarget.Latest,
      module: ts.ModuleKind.ESNext,
      moduleResolution: ts.ModuleResolutionKind.Bundler,
      jsx: ts.JsxEmit.Preserve,
      strict: true,
      noEmit: true,
    },
  };
}

/** Each checker starts from one file and its import closure, never all candidates of a package.
 * A reader serves one root and holds one program at a time. A replacement drops the preceding
 * program and checker before it is built. Where both read the same configuration, the host hands
 * the replacement each source file the preceding build parsed, when the compiler asks for that
 * name with the same language version and module format and does not ask for a new file. It
 * parses only the other files. A file the new closure does not take is released with the
 * preceding program, and a program of another configuration takes no file of it. Each program
 * caches its own module resolutions, as the compiler does where no resolver is supplied. The
 * reader keeps no earlier program or checker, and no type or symbol a query read from one.
 * The parsed and bound files it hands on, with the symbols their binding made, are the one
 * exception. */
function typeReader(root: string): TypeReader {
  const parsedConfigurations = new Map<string, ts.CompilerOptions>();
  const configurations = new Map<string, { config: string; options: ts.CompilerOptions }>();
  const configFor = (file: string) => {
    let found = configurations.get(file);
    if (found === undefined) {
      found = optionsFor(root, file, parsedConfigurations);
      configurations.set(file, found);
    }
    return found;
  };
  let current:
    | { key: string; program: ts.Program; sources: Map<string, ts.SourceFile> }
    | undefined;
  const programFor = (file: string): ts.Program => {
    const { config, options } = configFor(file);
    if (current?.key === config && current.program.getSourceFile(join(root, file)) !== undefined)
      return current.program;
    let lent = current?.key === config ? current.sources : undefined;
    current = undefined;
    const sources = new Map<string, ts.SourceFile>();
    const host = ts.createCompilerHost(options);
    const parse = host.getSourceFile.bind(host);
    host.getSourceFile = (fileName, request, onError, fresh) => {
      const key = host.getCanonicalFileName(fileName);
      const version = typeof request === "object" ? request.languageVersion : request;
      const format = typeof request === "object" ? request.impliedNodeFormat : undefined;
      let source = fresh ? undefined : lent?.get(key);
      if (
        source === undefined ||
        source.languageVersion !== version ||
        source.impliedNodeFormat !== format
      )
        source = parse(fileName, request, onError, fresh);
      if (source !== undefined) sources.set(key, source);
      return source;
    };
    const resolutions = ts.createModuleResolutionCache(
      host.getCurrentDirectory(),
      host.getCanonicalFileName,
      options
    );
    host.getModuleResolutionCache = () => resolutions;
    host.resolveModuleNames = (names, from) =>
      names.map((name) => {
        const local = ts.resolveModuleName(name, from, options, host, resolutions).resolvedModule;
        if (local !== undefined || name.startsWith(".")) return local;
        // Immutable snapshots keep repository imports in the snapshot, but use the command's
        // pinned installed libraries. Never substitute a live workspace source for old source.
        const installed = ts.resolveModuleName(
          name,
          resolve(import.meta.dir, "../../../__contractscan__.ts"),
          options,
          ts.sys
        ).resolvedModule;
        return installed?.resolvedFileName.includes("/node_modules/") ? installed : undefined;
      });
    const program = ts.createProgram({ rootNames: [join(root, file)], options, host });
    lent = undefined;
    current = { key: config, program, sources };
    return program;
  };
  const read = (file: string, at: Range, want: "names" | "shape" | "key") => {
    const program = programFor(file);
    const source = program.getSourceFile(join(root, file));
    const node = source === undefined ? undefined : nodeAt(source, at);
    if (node === undefined) return undefined;
    const checker = program.getTypeChecker();
    const type = checker.getTypeAtLocation(node);
    if (want === "key")
      return type.isStringLiteral() || type.isNumberLiteral() ? [String(type.value)] : undefined;
    if (want === "names") return shapeNames(checker, type, node);
    const shape = checker.getPropertyOfType(type, "shape");
    return shape === undefined
      ? undefined
      : shapeNames(checker, checker.getTypeOfSymbolAtLocation(shape, node), node);
  };
  return Object.assign(read, {
    inspect(file: string, visit: (source: ts.SourceFile, checker: ts.TypeChecker) => void) {
      const program = programFor(file);
      const source = program.getSourceFile(join(root, file));
      if (source !== undefined) visit(source, program.getTypeChecker());
    },
  });
}

interface LiteralMembers {
  keys: string[];
  optional: string[];
  unresolved?: string;
}

/** Reads literal values individually, never the incomplete inferred type of a spreading object.
 * A spread must itself have a finite schema-valued shape; index signatures remain unresolved. */
function literalMembers(
  checker: ts.TypeChecker,
  node: ts.ObjectLiteralExpression,
  directShape = false
): LiteralMembers | undefined {
  const keys: string[] = [];
  const optional: string[] = [];
  let unresolved: string | undefined;
  for (const property of node.properties) {
    if (ts.isSpreadAssignment(property)) {
      const type = checker.getTypeAtLocation(property.expression);
      const names = shapeNames(checker, type, property.expression);
      if (names !== undefined) keys.push(...names);
      else {
        const indices = checker.getIndexInfosOfType(type);
        if (
          !directShape &&
          (indices.length === 0 || !indices.every((index) => isSchemaType(checker, index.type)))
        )
          return undefined;
        unresolved ??= "a spread has no finite schema-valued member set";
      }
      continue;
    }
    let value: ts.Node;
    if (ts.isPropertyAssignment(property)) value = property.initializer;
    else if (ts.isShorthandPropertyAssignment(property)) value = property.name;
    else if (ts.isGetAccessorDeclaration(property)) value = property;
    else return undefined;
    const type = checker.getTypeAtLocation(value);
    if (!directShape && !isSchemaType(checker, type)) return undefined;
    let key = keyText(property.name);
    if (key === undefined && ts.isComputedPropertyName(property.name)) {
      const name = checker.getTypeAtLocation(property.name.expression);
      if (name.isStringLiteral() || name.isNumberLiteral()) key = String(name.value);
    }
    if (key === undefined) {
      unresolved ??= "a computed key has no single literal name";
      continue;
    }
    keys.push(key);
    if (ts.isExpression(value)) {
      let expression = strip(value);
      let omitted = false;
      while (
        ts.isCallExpression(expression) &&
        ts.isPropertyAccessExpression(expression.expression)
      ) {
        omitted ||=
          expression.expression.name.text === "optional" ||
          expression.expression.name.text === "nullish";
        expression = strip(expression.expression.expression);
      }
      const output = checker.getPropertyOfType(type, "_output");
      const outputType =
        output === undefined ? undefined : checker.getTypeOfSymbolAtLocation(output, value);
      omitted ||=
        outputType?.isUnion() === true &&
        outputType.types.some((part) => (part.flags & ts.TypeFlags.Undefined) !== 0);
      if (omitted) optional.push(key);
    }
  }
  return { keys: [...new Set(keys)], optional: [...new Set(optional)], unresolved };
}

/** A shape's local or imported literal initializer, where aliases still name the same shape. */
function literalOrigin(
  checker: ts.TypeChecker,
  expression: ts.Expression,
  seen = new Set<ts.Node>()
): ts.ObjectLiteralExpression | undefined {
  const node = strip(expression);
  if (seen.has(node)) return undefined;
  seen.add(node);
  if (ts.isObjectLiteralExpression(node)) return node;
  if (!ts.isIdentifier(node)) return undefined;
  let symbol = checker.getSymbolAtLocation(node);
  if (symbol !== undefined && symbol.flags & ts.SymbolFlags.Alias)
    symbol = checker.getAliasedSymbol(symbol);
  for (const declaration of symbol?.getDeclarations() ?? []) {
    if (ts.isVariableDeclaration(declaration) && declaration.initializer !== undefined) {
      const literal = literalOrigin(checker, declaration.initializer, seen);
      if (literal !== undefined) return literal;
    }
  }
  return undefined;
}

interface RuntimeInput {
  reason: string;
  parameters: ts.ParameterDeclaration[];
  /** The value itself was selected at run time, not merely derived from a parameter. */
  runtimeSelection?: true;
}

/** The values runtimeInput already read, and each fixed selection it already followed, so a
 * cycle of bindings ends. */
interface Visits {
  nodes: Set<ts.Node>;
  selections: Set<string>;
  /** Accumulation ends at this read, not at an earlier alias's initializer. */
  at: ts.Expression;
  /** A followed call binds its parameters; an unknown argument never becomes a free parameter. */
  arguments?: ReadonlyMap<ts.ParameterDeclaration, ts.Expression | undefined>;
}

/** One step of a fixed selection: a property name, or an array position, which may count from the
 * end where `.at` reads it. Undefined is a step the syntax does not name, such as a rest element
 * or `.pop()`: only a value derived as a whole from a parameter answers it. */
type Step = string | number | undefined;

/** Selections nest at most this deep before the origin counts as unknown. */
const MAX_SELECTION = 16;

/** Follows actual bindings and returned values, so only parameter-derived expressions, run-time
 * selection from an array, and nonliteral computed keys establish builder provenance. An opaque
 * call alone does not. A fixed selection reads the origin of the selected value alone, including
 * through a function return, never that of an unselected sibling. */
function runtimeInput(
  checker: ts.TypeChecker,
  expression: ts.Expression,
  seen: Visits = { nodes: new Set(), selections: new Set(), at: expression }
): RuntimeInput | undefined {
  const node = strip(expression);
  if (seen.nodes.has(node)) return undefined;
  seen.nodes.add(node);
  if (ts.isIdentifier(node)) return symbolOrigin(checker, node, [], seen);
  if (ts.isObjectLiteralExpression(node)) {
    const parameters: ts.ParameterDeclaration[] = [];
    let reason: string | undefined;
    for (const property of node.properties) {
      if (property.name !== undefined && ts.isComputedPropertyName(property.name)) {
        const key = checker.getTypeAtLocation(property.name.expression);
        if (!key.isStringLiteral() && !key.isNumberLiteral())
          reason ??= "shape has a run-time computed key";
      }
      if (ts.isSpreadAssignment(property)) {
        const origin = runtimeInput(checker, property.expression, seen);
        if (origin !== undefined) {
          reason ??= origin.reason;
          parameters.push(...origin.parameters);
        }
      }
    }
    return reason === undefined ? undefined : { reason, parameters: [...new Set(parameters)] };
  }
  const selection = selectionOf(checker, node);
  if (selection === "runtime")
    return {
      reason: "shape comes from a run-time selected spec",
      parameters: [],
      runtimeSelection: true,
    };
  if (selection !== undefined)
    return selectedOrigin(checker, selection.from, [selection.step], seen);
  if (ts.isCallExpression(node)) {
    const returned = returnedOrigin(checker, node, [], seen);
    if (returned !== undefined) return returned.origin;
  }
  // A call can be made from a parameter or from a value selected from one.
  let origin: RuntimeInput | undefined;
  ts.forEachChild(node, (child) => {
    if (origin === undefined && ts.isExpression(child)) origin = runtimeInput(checker, child, seen);
  });
  return origin;
}

/** The origin of what `path` selects from the value a name is bound to. A parameter answers
 * every selection from it; a variable or destructured binding selects from its initializer. */
function symbolOrigin(
  checker: ts.TypeChecker,
  node: ts.Identifier | ts.ShorthandPropertyAssignment,
  path: Step[],
  seen: Visits
): RuntimeInput | undefined {
  let symbol = ts.isShorthandPropertyAssignment(node)
    ? checker.getShorthandAssignmentValueSymbol(node)
    : checker.getSymbolAtLocation(node);
  if (symbol !== undefined && symbol.flags & ts.SymbolFlags.Alias)
    symbol = checker.getAliasedSymbol(symbol);
  const name = ts.isShorthandPropertyAssignment(node) ? node.name.text : node.text;
  for (const declaration of symbol?.getDeclarations() ?? []) {
    if (ts.isParameter(declaration)) {
      if (seen.arguments?.has(declaration)) {
        const supplied = seen.arguments.get(declaration);
        return supplied === undefined
          ? undefined
          : selectedOrigin(checker, supplied, path, { ...seen, at: supplied });
      }
      return { reason: `shape depends on parameter ${name}`, parameters: [declaration] };
    }
    const origin =
      ts.isVariableDeclaration(declaration) && declaration.initializer !== undefined
        ? selectedOrigin(checker, declaration.initializer, path, seen)
        : ts.isBindingElement(declaration)
          ? bindingOrigin(checker, declaration, path, seen)
          : undefined;
    if (origin !== undefined) return origin;
    if (path.length === 0 && ts.isVariableDeclaration(declaration)) {
      const written = computedWrite(checker, declaration, seen.at);
      if (written !== undefined) return written;
    }
  }
  return undefined;
}

/** Destructuring selects by position or property name from its root: a parameter, which answers
 * any selection, or a variable's initializer. A rest element or run-time key names no step. */
function bindingOrigin(
  checker: ts.TypeChecker,
  element: ts.BindingElement,
  path: Step[],
  seen: Visits
): RuntimeInput | undefined {
  const steps: Step[] = [];
  let at: ts.Node = element;
  while (ts.isBindingElement(at)) {
    const pattern: ts.BindingPattern = at.parent;
    if (at.dotDotDotToken !== undefined) steps.unshift(undefined);
    else if (ts.isArrayBindingPattern(pattern)) steps.unshift(pattern.elements.indexOf(at));
    else if (at.propertyName === undefined)
      steps.unshift(ts.isIdentifier(at.name) ? at.name.text : undefined);
    else steps.unshift(propertyKey(checker, at.propertyName) ?? undefined);
    at = pattern.parent;
  }
  if (ts.isParameter(at)) {
    if (seen.arguments?.has(at)) {
      const supplied = seen.arguments.get(at);
      return supplied === undefined
        ? undefined
        : selectedOrigin(checker, supplied, [...steps, ...path], { ...seen, at: supplied });
    }
    return { reason: "shape depends on a destructured parameter", parameters: [at] };
  }
  if (ts.isVariableDeclaration(at) && at.initializer !== undefined)
    return selectedOrigin(checker, at.initializer, [...steps, ...path], seen);
  return undefined;
}

/** An empty, locally owned map can acquire run-time keys through writes to its own binding.
 * Writes to another map, in an uncalled closure, or after this value is read prove nothing. */
function computedWrite(
  checker: ts.TypeChecker,
  declaration: ts.VariableDeclaration,
  at: ts.Expression
): RuntimeInput | undefined {
  if (
    !ts.isIdentifier(declaration.name) ||
    declaration.getSourceFile() !== at.getSourceFile() ||
    declaration.initializer === undefined ||
    !ts.isVariableDeclarationList(declaration.parent) ||
    !(declaration.parent.flags & ts.NodeFlags.Const)
  )
    return undefined;
  const initial = strip(declaration.initializer);
  if (!ts.isObjectLiteralExpression(initial) || initial.properties.length !== 0) return undefined;
  const fn = containingFunction(declaration);
  if (fn !== containingFunction(at)) return undefined;
  const symbol = checker.getSymbolAtLocation(declaration.name);
  if (symbol === undefined) return undefined;
  const before = at.getStart();
  let found = false;
  const visit = (node: ts.Node) => {
    if (found || node.getStart() >= before || ts.isFunctionLike(node) || ts.isClassLike(node))
      return;
    if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
      const target = strip(node.left);
      if (ts.isElementAccessExpression(target)) {
        const base = strip(target.expression);
        const key = checker.getTypeAtLocation(target.argumentExpression);
        if (
          ts.isIdentifier(base) &&
          checker.getSymbolAtLocation(base) === symbol &&
          !key.isStringLiteral() &&
          !key.isNumberLiteral() &&
          isSchemaType(checker, checker.getTypeAtLocation(node.right))
        ) {
          found = true;
          return;
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  const scope = nearest(declaration, isBlockScope);
  ts.forEachChild(scope, visit);
  return found
    ? {
        reason: `shape has a run-time computed key written to ${declaration.name.text}`,
        parameters: [],
      }
    : undefined;
}

/** The origin of what `path` selects from `expression`. Array and object literals, and a called
 * function's return, give the selected value alone. Where the selected value is unknown, there
 * is no origin. */
function selectedOrigin(
  checker: ts.TypeChecker,
  expression: ts.Expression,
  path: Step[],
  seen: Visits
): RuntimeInput | undefined {
  if (path.length === 0) return runtimeInput(checker, expression, seen);
  const node = strip(expression);
  const key = `${node.getSourceFile().fileName}\0${node.pos}\0${node.end}\0${JSON.stringify(path)}`;
  if (path.length > MAX_SELECTION || seen.selections.has(key)) return undefined;
  seen.selections.add(key);
  const [step, ...rest] = path;
  if (ts.isIdentifier(node)) return symbolOrigin(checker, node, path, seen);
  if (ts.isArrayLiteralExpression(node)) {
    const element = arrayElement(node, step);
    return element === undefined ? undefined : selectedOrigin(checker, element, rest, seen);
  }
  if (ts.isObjectLiteralExpression(node)) {
    const value = memberValue(checker, node, step);
    if (value === undefined) return undefined;
    return ts.isShorthandPropertyAssignment(value)
      ? symbolOrigin(checker, value, rest, seen)
      : selectedOrigin(checker, value, rest, seen);
  }
  const selection = selectionOf(checker, node);
  if (selection === "runtime")
    return {
      reason: "shape comes from a run-time selected spec",
      parameters: [],
      runtimeSelection: true,
    };
  if (selection !== undefined)
    return selectedOrigin(checker, selection.from, [selection.step, ...path], seen);
  if (ts.isCallExpression(node)) {
    const returned = returnedOrigin(checker, node, path, seen);
    if (returned !== undefined) return returned.origin;
  }
  return runtimeInput(checker, node, seen);
}

/** What `node` selects from: a property read, an element read by one literal key, or a call of
 * an array's method whose arguments are literals, `.at` naming its position. A run-time index or
 * selector of an array, as a predicate of `.find`, is a run-time selection. */
function selectionOf(
  checker: ts.TypeChecker,
  node: ts.Expression
): { from: ts.Expression; step: Step } | "runtime" | undefined {
  if (ts.isPropertyAccessExpression(node)) return { from: node.expression, step: node.name.text };
  const isList = (value: ts.Expression) => {
    const type = checker.getTypeAtLocation(value);
    return checker.isArrayType(type) || checker.isTupleType(type);
  };
  if (ts.isElementAccessExpression(node)) {
    const step = literalStep(checker, node.argumentExpression, false);
    if (step !== null) return { from: node.expression, step };
    return isList(node.expression) ? "runtime" : undefined;
  }
  if (
    ts.isCallExpression(node) &&
    ts.isPropertyAccessExpression(node.expression) &&
    isList(node.expression.expression)
  ) {
    const [index, ...others] = node.arguments;
    if (
      !node.arguments.every(
        (input) => !ts.isSpreadElement(input) && checker.getTypeAtLocation(input).isLiteral()
      )
    )
      return "runtime";
    const at =
      node.expression.name.text === "at" && index !== undefined && others.length === 0
        ? literalStep(checker, index, true)
        : undefined;
    return { from: node.expression.expression, step: at ?? undefined };
  }
  return undefined;
}

/** The step one literal value selects: as an element key, a negative or fractional number is a
 * property name, while `.at` counts a negative position from the end. Null for a run-time value. */
function literalStep(checker: ts.TypeChecker, expression: ts.Expression, at: boolean): Step | null {
  const type = checker.getTypeAtLocation(expression);
  if (type.isStringLiteral()) return at ? undefined : type.value;
  if (type.isNumberLiteral()) {
    const value = type.value;
    if (!Number.isInteger(value)) return at ? undefined : String(value);
    return at || value >= 0 ? value : String(value);
  }
  return type.isLiteral() ? undefined : null;
}

/** The literal name of a property, by its text or by the one literal type of its computed key. */
function propertyKey(checker: ts.TypeChecker, name: ts.PropertyName): string | null {
  const text = keyText(name);
  if (text !== undefined) return text;
  if (!ts.isComputedPropertyName(name)) return null;
  const type = checker.getTypeAtLocation(name.expression);
  return type.isStringLiteral() || type.isNumberLiteral() ? String(type.value) : null;
}

/** The element at a position of an array literal. A spread before it, or anywhere for a position
 * from the end, moves it by a count the syntax does not give. */
function arrayElement(node: ts.ArrayLiteralExpression, step: Step): ts.Expression | undefined {
  const index =
    typeof step === "number"
      ? step
      : step !== undefined && /^(?:0|[1-9]\d*)$/.test(step)
        ? Number(step)
        : undefined;
  if (index === undefined) return undefined;
  const elements = node.elements;
  const before = index < 0 ? elements : elements.slice(0, index + 1);
  if (before.some((element) => ts.isSpreadElement(element))) return undefined;
  const element = elements[index < 0 ? elements.length + index : index];
  return element === undefined || ts.isOmittedExpression(element) ? undefined : element;
}

/** The value of the last member of an object literal named `step`. A later spread or run-time key
 * may replace it, and an accessor or method computes it, so none of those gives a value. */
function memberValue(
  checker: ts.TypeChecker,
  node: ts.ObjectLiteralExpression,
  step: Step
): ts.Expression | ts.ShorthandPropertyAssignment | undefined {
  if (step === undefined) return undefined;
  const key = String(step);
  for (let index = node.properties.length - 1; index >= 0; index--) {
    const property = node.properties[index] as ts.ObjectLiteralElementLike;
    if (ts.isSpreadAssignment(property)) return undefined;
    const name = propertyKey(checker, property.name);
    if (name === null) return undefined;
    if (name !== key) continue;
    if (ts.isPropertyAssignment(property)) return property.initializer;
    return ts.isShorthandPropertyAssignment(property) ? property : undefined;
  }
  return undefined;
}

function functionKey(node: ts.Node): string {
  return `${node.getSourceFile().fileName}\0${node.getStart()}`;
}

function containingFunction(node: ts.Node): ts.FunctionLikeDeclaration | undefined {
  for (let at: ts.Node | undefined = node.parent; at !== undefined; at = at.parent) {
    if (
      ts.isFunctionDeclaration(at) ||
      ts.isFunctionExpression(at) ||
      ts.isArrowFunction(at) ||
      ts.isMethodDeclaration(at) ||
      ts.isGetAccessorDeclaration(at) ||
      ts.isSetAccessorDeclaration(at) ||
      ts.isConstructorDeclaration(at)
    )
      return at;
  }
  return undefined;
}

/** Signature and symbol declarations both matter for overloaded or imported builder functions. */
function calledFunctions(checker: ts.TypeChecker, call: ts.CallExpression): ts.Node[] {
  const declarations = new Set<ts.Node>();
  const signature = checker.getResolvedSignature(call)?.getDeclaration();
  if (signature !== undefined) declarations.add(signature);
  let symbol = checker.getSymbolAtLocation(call.expression);
  if (symbol !== undefined && symbol.flags & ts.SymbolFlags.Alias)
    symbol = checker.getAliasedSymbol(symbol);
  for (const declaration of symbol?.getDeclarations() ?? []) {
    let target: ts.Node = declaration;
    if (
      (ts.isVariableDeclaration(target) || ts.isPropertyAssignment(target)) &&
      target.initializer !== undefined
    )
      target = strip(target.initializer);
    declarations.add(target);
  }
  return [...declarations];
}

/** A known function contributes only the value it returns, with its parameters bound to the
 * supplied arguments. One return is the same boundary the syntax evaluator uses; an opaque
 * return, multiple returns, or a cycle cannot borrow provenance from the call's other inputs. */
function returnedOrigin(
  checker: ts.TypeChecker,
  call: ts.CallExpression,
  path: Step[],
  seen: Visits
): { origin: RuntimeInput | undefined } | undefined {
  const bodies = calledFunctions(checker, call).filter(
    (node): node is ts.FunctionLikeDeclaration & { body: ts.Block | ts.Expression } =>
      (ts.isFunctionDeclaration(node) ||
        ts.isFunctionExpression(node) ||
        ts.isArrowFunction(node) ||
        ts.isMethodDeclaration(node)) &&
      node.body !== undefined
  );
  const [fn] = bodies;
  if (fn === undefined) return undefined;
  // A narrowed signature can name one body even when the callable came from a run-time
  // selection. Read that selection before trusting the body. Do not enter the callable's
  // unbound body, or share visits with the subsequent read that binds its parameters.
  const callable = runtimeInput(checker, call.expression, {
    ...seen,
    nodes: new Set([...seen.nodes, ...bodies]),
    selections: new Set(seen.selections),
  });
  if (callable?.runtimeSelection) return { origin: callable };
  if (
    bodies.length !== 1 ||
    fn.asteriskToken !== undefined ||
    hasModifier(fn, ts.SyntaxKind.AsyncKeyword) ||
    call.arguments.some(ts.isSpreadElement)
  )
    return { origin: undefined };
  const returned: (ts.Expression | undefined)[] = [];
  if (!ts.isBlock(fn.body)) returned.push(fn.body);
  else {
    const visit = (node: ts.Node) => {
      if (ts.isReturnStatement(node)) returned.push(node.expression);
      if (!ts.isFunctionLike(node) && !ts.isClassLike(node)) ts.forEachChild(node, visit);
    };
    ts.forEachChild(fn.body, visit);
  }
  const [value] = returned;
  if (returned.length !== 1 || value === undefined) return { origin: undefined };
  const arguments_ = new Map(seen.arguments);
  for (const [index, parameter] of fn.parameters.entries()) {
    const supplied = call.arguments[index];
    // Rest and default parameters need call evaluation the scan does not perform.
    arguments_.set(
      parameter,
      parameter.dotDotDotToken === undefined && parameter.initializer === undefined
        ? supplied
        : undefined
    );
  }
  const origin = selectedOrigin(checker, value, path, {
    ...seen,
    at: value,
    arguments: arguments_,
  });
  if (origin === undefined) return { origin: undefined };
  const callee = strip(call.expression);
  const name = fn.name?.getText() ?? (ts.isIdentifier(callee) ? callee.text : "called function");
  return { origin: { ...origin, reason: `shape returned by ${name}: ${origin.reason}` } };
}

/** Every unbounded spread needs its own proof: a run-time sibling cannot explain an opaque
 * spread. Finite spreads remain ordinary members, even if their initializer is a call. */
function literalRuntimeInput(
  checker: ts.TypeChecker,
  node: ts.ObjectLiteralExpression
): RuntimeInput | undefined {
  let origin: RuntimeInput | undefined;
  for (const property of node.properties) {
    if (ts.isSpreadAssignment(property)) {
      if (
        shapeNames(checker, checker.getTypeAtLocation(property.expression), property.expression) !==
        undefined
      )
        continue;
      const spread = runtimeInput(checker, property.expression);
      if (spread === undefined) return undefined;
      origin ??= spread;
    } else if (propertyKey(checker, property.name) === null) {
      origin ??= { reason: "shape has a run-time computed key", parameters: [] };
    }
  }
  return origin;
}

/** Adds literal occurrences and combined caller occurrences, and marks proven runtime builders.
 * All results retain their own source sites; no projection invents a second source declaration. */
function readRuntimeCandidates(
  root: string,
  typed: TypeReader,
  sites: ReadonlyMap<string, LiteralSite[]>,
  callSites: ReadonlyMap<string, CallSite[]>,
  evaluator: Evaluator,
  fallback: Evaluator,
  objects: Map<Pending, Value>,
  pending: Pending[]
): void {
  const templates = new Map<
    string,
    {
      own: string[];
      optional: string[];
      parameters: number[];
      canonical: string;
    }
  >();
  const callers: {
    pending: Pending;
    functions: string[];
    arguments: { index: number; literal: Pending; key: string; direct: boolean }[];
  }[] = [];
  const literals = new Map<string, Pending>();
  const directShapes = new Set<string>();
  const byFile = new Map<string, Pending[]>();
  for (const [item, value] of objects) {
    if (value.t === "object") {
      const at = item.construction?.k === "call" ? item.construction.args[0]?.at : undefined;
      if (at !== undefined) directShapes.add(`${join(root, item.file.path)}\0${at[0]}:${at[1]}`);
      if (!("unresolved" in value.members)) continue;
    } else if (!(value.t === "unknown" && value.missing)) continue;
    const found = byFile.get(item.file.path) ?? [];
    found.push(item);
    byFile.set(item.file.path, found);
  }
  const siteKey = (file: string, at: Range) => `${join(root, file)}\0${at[0]}:${at[1]}`;
  const allSites = new Map<string, LiteralSite>();
  const questions = new Set(byFile.keys());
  for (const [file, found] of sites) {
    for (const site of found) {
      const key = siteKey(file, site.at);
      if (directShapes.has(key)) continue;
      allSites.set(key, site);
      if (site.members === undefined) questions.add(file);
      else {
        site.candidate.decl.members = site.members.keys;
        site.candidate.decl.optionalMembers = site.members.optional;
        literals.set(key, site.candidate);
        pending.push(site.candidate);
      }
    }
  }
  const calls = new Map<string, CallSite[]>();
  for (const [file, found] of callSites) {
    const relevant = found.filter((call) =>
      call.arguments.some(({ value }) => {
        const argument = evaluator.ir(value, file);
        if (argument.t === "unknown") return argument.missing;
        return (
          argument.t === "shape" &&
          argument.literal !== undefined &&
          allSites.has(siteKey(argument.literal.file, argument.literal.at))
        );
      })
    );
    if (relevant.length > 0) {
      calls.set(file, relevant);
      questions.add(file);
    }
  }
  const files = [...questions].sort();
  for (const file of files) {
    // Resolve each file's unknown constructions immediately before its candidate reads, so
    // both phases share the current program rather than rebuilding every program a second time.
    for (const item of byFile.get(file) ?? []) {
      if (item.construction === undefined) continue;
      const value = fallback.ir(item.construction, file);
      objects.set(item, value);
      const at = item.construction.k === "call" ? item.construction.args[0]?.at : undefined;
      if (value.t === "object" && at !== undefined) directShapes.add(siteKey(file, at));
    }
    typed.inspect(file, (source, checker) => {
      const reader = new FileReader(source, { names: new Set() }, file);
      for (const item of byFile.get(file) ?? []) {
        const value = objects.get(item);
        if (value?.t !== "object" || !("unresolved" in value.members)) continue;
        if (item.construction?.at === undefined) continue;
        const node = nodeAt(source, item.construction.at);
        if (
          node === undefined ||
          !ts.isCallExpression(node) ||
          !ts.isPropertyAccessExpression(node.expression) ||
          !["object", "strictObject"].includes(node.expression.name.text)
        )
          continue;
        const argument = node.arguments[0];
        if (argument === undefined || ts.isSpreadElement(argument)) continue;
        const shape = strip(argument);
        const origin = runtimeInput(checker, shape);
        if (origin === undefined) continue;
        const literal = literalOrigin(checker, shape);
        const own = literal === undefined ? undefined : literalMembers(checker, literal, true);
        if (literal !== undefined)
          directShapes.add(
            `${literal.getSourceFile().fileName}\0${literal.getStart()}:${literal.end}`
          );
        item.decl.builder = origin.reason;
        item.decl.members = own?.keys ?? [];
        item.decl.optionalMembers = own?.optional ?? [];
        item.decl.unresolved = undefined;
        const fn = containingFunction(node);
        if (fn !== undefined && own !== undefined && own.keys.length > 0) {
          const parameters = origin.parameters
            .map((parameter) => fn.parameters.indexOf(parameter))
            .filter((index) => index >= 0);
          if (parameters.length > 0)
            templates.set(functionKey(fn), {
              own: own.keys,
              optional: own.optional,
              parameters,
              canonical: canonicalText(node),
            });
        }
      }
      const literalAt = (
        node: ts.ObjectLiteralExpression
      ): { literal: Pending; key: string } | undefined => {
        const sourceFile = node.getSourceFile();
        const path = posix.relative(root, sourceFile.fileName);
        if (!sites.has(path)) return undefined;
        const key = `${sourceFile.fileName}\0${node.getStart()}:${node.end}`;
        if (directShapes.has(key)) return undefined;
        const known = literals.get(key);
        if (known !== undefined) return { literal: known, key };
        const members = literalMembers(checker, node);
        if (members === undefined) return undefined;
        const owner =
          sourceFile === source ? reader : new FileReader(sourceFile, { names: new Set() }, path);
        const literal = owner.structuralCandidate(node, "ts-schema-literal", "literal");
        literal.decl.members = members.keys;
        literal.decl.optionalMembers = members.optional;
        literal.decl.unresolved = members.unresolved;
        if (members.unresolved !== undefined) {
          const origin = literalRuntimeInput(checker, node);
          if (origin !== undefined) {
            literal.decl.builder = origin.reason;
            literal.decl.unresolved = undefined;
          }
        }
        pending.push(literal);
        literals.set(key, literal);
        return { literal, key };
      };
      for (const site of sites.get(file) ?? []) {
        if (site.members !== undefined) continue;
        const node = nodeAt(source, site.at);
        if (node !== undefined && ts.isObjectLiteralExpression(node)) literalAt(node);
      }
      // Ask about callees only after syntax and bindings identify an actual literal argument.
      // Most calls and direct zod shapes never need a signature or even a checker program.
      for (const call of calls.get(file) ?? []) {
        const at = nodeAt(source, call.at);
        const invoked =
          at !== undefined && ts.isExpressionStatement(at) ? strip(at.expression) : at;
        if (invoked === undefined || !ts.isCallExpression(invoked)) continue;
        const arguments_: { index: number; literal: Pending; key: string; direct: boolean }[] = [];
        for (const { index } of call.arguments) {
          const argument = invoked.arguments[index];
          if (argument === undefined || ts.isSpreadElement(argument)) continue;
          const origin = literalOrigin(checker, argument);
          if (origin === undefined || !possibleSchemaLiteral(origin)) continue;
          const found = literalAt(origin);
          if (found !== undefined)
            arguments_.push({ index, ...found, direct: outer(origin).parent === invoked });
        }
        if (arguments_.length > 0)
          callers.push({
            pending: call.candidate,
            functions: calledFunctions(checker, invoked).map(functionKey),
            arguments: arguments_,
          });
      }
    });
  }
  const replaced = new Set<Pending>();
  for (const [key, literal] of literals) if (directShapes.has(key)) replaced.add(literal);
  for (const caller of callers) {
    const template = caller.functions
      .map((key) => templates.get(key))
      .find((found) => found !== undefined);
    if (template === undefined) continue;
    const arguments_ = caller.arguments.filter(
      (argument) => template.parameters.includes(argument.index) && !directShapes.has(argument.key)
    );
    if (arguments_.length === 0) continue;
    const keys = new Set(template.own);
    const optional = new Set(template.optional);
    for (const { literal, direct } of arguments_) {
      for (const name of literal.decl.members ?? []) keys.add(name);
      for (const name of literal.decl.optionalMembers ?? []) optional.add(name);
      caller.pending.decl.unresolved ??= literal.decl.unresolved;
      if (direct && literal.decl.builder === undefined) replaced.add(literal);
    }
    caller.pending.decl.members = [...keys];
    caller.pending.decl.optionalMembers = [...optional];
    // Synthetic call identity includes its parsed inputs and resolved surface. Otherwise an
    // unchanged call could seed a new copy after its aliased literal or builder changed.
    caller.pending.decl.canonical = JSON.stringify({
      call: caller.pending.decl.canonical,
      builder: template.canonical,
      members: [...keys].sort(),
      literals: arguments_.map(({ literal }) => literal.decl.canonical),
    });
    pending.push(caller.pending);
  }
  for (let index = pending.length - 1; index >= 0; index--) {
    if (replaced.has(pending[index] as Pending)) pending.splice(index, 1);
  }
}

// ---------------------------------------------------------------- the scan

/**
 * Scans each TypeScript file of `files` (repository-relative, under `root`) and returns what
 * `request` asks for: each declaration the name rule reads whose name it names, each zod object
 * that declares every member of one of its requirements, and each zod object whose members the
 * scan cannot read, with why. Each is one physical declaration, in file and source order. A file
 * the parser refuses is a failure, never an empty file. `files` may name other files: the
 * package.json files among them tell the workspace packages' modules apart.
 */
export function scanTypeScript(
  root: string,
  files: readonly string[],
  request: ScanRequest
): ScanResult {
  const typescript = files.filter((file) => TYPESCRIPT_FILE.test(file));
  const names = new Set(request.names);
  const scans = new Map<string, FileScan>();
  const pending: Pending[] = [];
  const sites = new Map<string, LiteralSite[]>();
  const callSites = new Map<string, CallSite[]>();
  const failures: ScanFailure[] = [];
  for (const path of typescript) {
    let text: string;
    try {
      text = readFileSync(join(root, path), "utf8");
    } catch (error) {
      failures.push({
        language: "typescript",
        path,
        message: error instanceof Error ? error.message : String(error),
      });
      continue;
    }
    const source = ts.createSourceFile(
      path,
      text,
      { languageVersion: ts.ScriptTarget.Latest, jsDocParsingMode: ts.JSDocParsingMode.ParseNone },
      true,
      path.endsWith(".tsx") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
    );
    const reader = new FileReader(source, { names, structural: request.requirements.length > 0 });
    const errorLine = reader.errorLine();
    if (errorLine !== undefined) {
      failures.push({
        language: "typescript",
        path,
        line: errorLine,
        message: "the TypeScript parser refuses it",
      });
      continue;
    }
    reader.collect();
    reader.visit();
    scans.set(path, reader.scan);
    pending.push(...reader.pending);
    if (request.requirements.length > 0 && reader.literalSites.length > 0)
      sites.set(path, reader.literalSites);
    if (request.requirements.length > 0 && reader.callSites.length > 0)
      callSites.set(path, reader.callSites);
  }
  const modules = new Modules(root, files, new Set(typescript));
  const evaluator = new Evaluator(scans, modules);
  const requirements = request.requirements.map((list) => [...list]);
  const satisfies = (keys: string[]) => {
    const have = new Set(keys);
    return requirements.some((list) => list.every((member) => have.has(member)));
  };
  const objects = new Map<Pending, Value>();
  for (const item of pending) {
    if (item.variable !== undefined) {
      const value = evaluator.binding(item.file.path, item.variable.id);
      item.decl.category = isZod(value) ? "ts-zod" : item.variable.top ? "ts-var" : "ts-local-var";
    }
    if (item.construction !== undefined)
      objects.set(item, evaluator.ir(item.construction, item.file.path));
  }
  // What the syntax leaves unknown, the type checker of the program of its file reads: the
  // names of a shape's type, where the type gives a finite set of them.
  const unknownMembers = (value: Value) =>
    (value.t === "object" && "unresolved" in value.members) ||
    (value.t === "unknown" && value.missing);
  const unread = [...objects].filter(([, value]) => unknownMembers(value));
  if (unread.length > 0 || sites.size > 0) {
    const queries = typeReader(root);
    const typed = new Evaluator(scans, modules, queries);
    readRuntimeCandidates(root, queries, sites, callSites, evaluator, typed, objects, pending);
  }
  // An anonymous call that builds no zod object is no declaration, so only the confirmed ones
  // count among the file's anonymous objects of a symbol.
  const anonymous: Pending[] = [];
  const emitted: Pending[] = [];
  for (const item of pending) {
    let structural = false;
    let object = false;
    const value = objects.get(item);
    if (item.decl.builder !== undefined) {
      object = true;
      structural = true;
    } else if (
      item.decl.category === "ts-schema-literal" ||
      item.decl.category === "ts-builder-call"
    ) {
      object = true;
      structural = item.decl.unresolved !== undefined || satisfies(item.decl.members ?? []);
    } else if (value?.t === "object") {
      object = true;
      if ("unresolved" in value.members) {
        item.decl.unresolved = value.members.unresolved;
        structural = true;
      } else {
        item.decl.members = value.members.keys;
        structural = satisfies(value.members.keys);
      }
    } else if (value?.t === "unknown" && value.missing) {
      object = true;
      item.decl.unresolved = value.why;
      structural = true;
    }
    if (item.anonymous) {
      if (!object) continue;
      anonymous.push(item);
    }
    if (item.byName || structural) emitted.push(item);
  }
  numberAnonymous(anonymous);
  emitted.sort((a, b) =>
    a.decl.path === b.decl.path ? a.offset - b.offset : a.decl.path < b.decl.path ? -1 : 1
  );
  return { files: typescript.length, declarations: emitted.map((item) => item.decl), failures };
}

/** Numbers each anonymous zod object among the file's anonymous objects of its symbol, in source
 * order, and gives `at` its `#<n>` where several of them share their first line. */
function numberAnonymous(items: Pending[]): void {
  const groups = new Map<string, Pending[]>();
  for (const item of [...items].sort((a, b) => a.offset - b.offset)) {
    const key = `${item.decl.path}\0${item.decl.symbol}`;
    const group = groups.get(key) ?? [];
    group.push(item);
    groups.set(key, group);
  }
  for (const group of groups.values()) {
    const texts = group.map((item) => item.decl.at);
    group.forEach((item, index) => {
      item.decl.occurrence = index + 1;
      const text = texts[index] ?? "";
      if (texts.filter((other) => other === text).length > 1) {
        item.decl.at = `${text}#${texts.slice(0, index + 1).filter((other) => other === text).length}`;
      }
    });
  }
}
