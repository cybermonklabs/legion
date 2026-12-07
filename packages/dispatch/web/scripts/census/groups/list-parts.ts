/** The `list-parts` census reads tracked production TypeScript under web/src and parts.json.
 *
 *  second-definition refuses a part name outside its files (and a retired name anywhere).
 *  duplicate-definition refuses a name declared in two canonical files; missing-part refuses
 *  missing files or required declarations. outside-the-set resolves raw drawing bindings to
 *  their source modules, including aliases, namespaces, re-exports, require and import().
 *  It also refuses private urgency maps, claim.actor drawings, intrinsic time elements, private
 *  labels-array JSX maps, CappedGroup name="labels", data-header-label definitions and feature
 *  chip-shape props. Canonical labels composition and measurement selectors are not drawings.
 *  In an inventory member held to a part whose drawing names `words` (the status mark), it
 *  refuses a call to one of that part's words sources, or a local name bound to a value that
 *  holds one, drawn as the text of an intrinsic element other than an <option>, whose words its
 *  native control draws; an attribute and a component's children are no such text.
 *  view-draws-frame refuses intrinsic overflow-auto/overflow-y-auto and ViewportAnchor in a
 *  view; view-draws-control refuses non-checkbox inputs, selects and picker/menu roles;
 *  view-draws-age-words refuses formatter calls in a view, even from the canonical age part.
 *  view-misses-part and member-misses-part refuse missing expected imports; stale-member refuses
 *  an absent inventory file. stale-exception refuses any changed, absent or ambiguous exact AST
 *  element/token. marker-outside-part refuses JSX and object-literal part/form definitions
 *  outside their owner; spreading an object built by a canonical part is allowed.
 *
 *  A view reaches a part only through its own files, components/** and other views' files.
 *  A member also reaches a part through inventory members held to that same part, never through
 *  an arbitrary feature helper or a member held only to other parts. Each chain witnesses that reach.
 *  It witnesses no more: a member that takes a part through such a delegate is refused its own
 *  drawing of the part as any other file is.
 *  A copy under a new name, outside every view, with none of a part's private signals (for
 *  example a hand-written <span>P1</span>) is invisible to this census. The inventory names
 *  today's such drawings; the clone gate refuses a copy of 50 tokens and 5 lines. */

import { readFileSync } from "node:fs";
import { join, posix } from "node:path";
import ts from "typescript";
import type { CensusGroup, CensusHit } from "../census";
import { git } from "../git";
import { importsOf } from "../imports";

const sourceRoot = "packages/dispatch/web/src/";
const tablePath = "components/list/parts.json";
const partIds = [
  "controls",
  "list-frame",
  "inbox-row-frame",
  "issue-row",
  "issue-card",
  "status",
  "priority",
  "urgency",
  "holder",
  "labels",
  "age",
];
const viewIds = ["issues-tab", "board", "inbox", "issues-list"];
const drawingKinds = [
  "claim-actor",
  "labels-map",
  "capped-labels",
  "data-header-label",
  "chip-shape",
  "time",
  "words",
];

type Signal = { module: string; names: string[] | "*" };
type Part = {
  part: string;
  files: string[];
  names: string[];
  retiredNames: string[];
  privateNames?: string[];
  forms: string[];
  signals: Signal[];
  /** The functions that turn a value into the part's words, which only its marks draw. */
  words?: Signal[];
  drawing?: string[];
};
type View = { view: string; files: string[]; expected: string[] };
type Element = { kind: string; text: string; within?: string };
type Exception = { file: string; part: string; rule: string; reason: string; elements: Element[] };
type Table = {
  parts: Part[];
  views: View[];
  inventory: { file: string; parts: string[] }[];
  exceptions: Exception[];
};
type Origin = { module: string; name: string };
type Fault = { file: string; node: ts.Node; part: string; rule: string; detail: string };

function record(value: unknown): value is Record<string, unknown> {
  return typeof value === "object" && value !== null && !Array.isArray(value);
}
function strings(value: unknown, nonempty = false): value is string[] {
  return (
    Array.isArray(value) &&
    (!nonempty || value.length > 0) &&
    value.every((item) => typeof item === "string" && item.length > 0) &&
    new Set(value).size === value.length
  );
}
function signal(value: unknown): value is Signal {
  return (
    record(value) &&
    typeof value.module === "string" &&
    value.module.length > 0 &&
    pathIsRelative(value.module) &&
    (value.names === "*" || strings(value.names, true))
  );
}
/** Whether `binding` is a name one of `signals` lists ("*" lists every name of its module). */
function named(signals: Signal[], binding: Origin): boolean {
  return signals.some(
    (listed) =>
      listed.module === binding.module &&
      (listed.names === "*" || listed.names.includes(binding.name))
  );
}
function pathIsRelative(path: string): boolean {
  return (
    !path.startsWith("/") &&
    !path.includes("\\") &&
    !path.split("/").some((part) => part === ".." || part === ".")
  );
}
function production(file: string): boolean {
  return (
    /\.tsx?$/.test(file) &&
    !file.split("/").includes("__tests__") &&
    ![".test.", ".spec.", ".e2e.", "fixture", ".coverage."].some((part) =>
      posix.basename(file).includes(part)
    )
  );
}

/** Fail closed before reading source when any table field has no defined meaning. */
function tableOf(text: string): Table {
  const value: unknown = JSON.parse(text);
  const refuse = (detail: string): never => {
    throw new Error(`${tablePath}: malformed table: ${detail}`);
  };
  if (
    !record(value) ||
    !Array.isArray(value.parts) ||
    !Array.isArray(value.views) ||
    !Array.isArray(value.inventory) ||
    !Array.isArray(value.exceptions)
  )
    return refuse("parts, views, inventory and exceptions must be arrays");
  const ids = new Set<string>();
  const files = new Set<string>();
  const names = new Set<string>();
  for (const part of value.parts) {
    if (
      !record(part) ||
      typeof part.part !== "string" ||
      !partIds.includes(part.part) ||
      ids.has(part.part)
    )
      return refuse("unknown or duplicate part");
    ids.add(part.part);
    if (
      !strings(part.files, true) ||
      !strings(part.names, true) ||
      !strings(part.retiredNames) ||
      !strings(part.forms, true) ||
      !Array.isArray(part.signals) ||
      (part.privateNames !== undefined && !strings(part.privateNames)) ||
      (part.drawing !== undefined &&
        (!strings(part.drawing) || !part.drawing.every((kind) => drawingKinds.includes(kind)))) ||
      (part.words !== undefined &&
        (!Array.isArray(part.words) || part.words.length === 0 || !part.words.every(signal))) ||
      (strings(part.drawing) && part.drawing.includes("words") && part.words === undefined)
    )
      return refuse(`fields of ${part.part}`);
    for (const file of part.files) {
      if (
        !pathIsRelative(file) ||
        !file.startsWith("components/list/") ||
        !production(file) ||
        files.has(file)
      )
        return refuse(`canonical file ${file}`);
      files.add(file);
    }
    for (const name of [...part.names, ...part.retiredNames]) {
      if (!/^[$A-Z_a-z][$\w]*$/.test(name) || names.has(name))
        return refuse(`duplicate or invalid name ${name}`);
      names.add(name);
    }
    if (
      part.privateNames !== undefined &&
      !(part.privateNames as string[]).every((name) => (part.names as string[]).includes(name))
    )
      return refuse(`private names of ${part.part}`);
    if (!part.signals.every(signal)) return refuse(`signals of ${part.part}`);
  }
  if (ids.size !== partIds.length) return refuse("the table must name all eleven parts");
  const views = new Set<string>();
  for (const view of value.views) {
    if (
      !record(view) ||
      typeof view.view !== "string" ||
      !viewIds.includes(view.view) ||
      views.has(view.view) ||
      !strings(view.files, true) ||
      !view.files.every(pathIsRelative) ||
      !strings(view.expected) ||
      !view.expected.every((part) => ids.has(part))
    )
      return refuse("unknown, duplicate or malformed view");
    views.add(view.view);
  }
  if (views.size !== viewIds.length) return refuse("the table must name all four views");
  const members = new Set<string>();
  for (const member of value.inventory) {
    if (
      !record(member) ||
      typeof member.file !== "string" ||
      !pathIsRelative(member.file) ||
      !production(member.file) ||
      members.has(member.file) ||
      !strings(member.parts, true) ||
      !member.parts.every((part) => ids.has(part))
    )
      return refuse("unknown, duplicate or malformed inventory member");
    members.add(member.file);
  }
  for (const exception of value.exceptions) {
    if (
      !record(exception) ||
      typeof exception.file !== "string" ||
      !pathIsRelative(exception.file) ||
      !production(exception.file) ||
      typeof exception.part !== "string" ||
      !ids.has(exception.part) ||
      !["outside-the-set", "view-draws-frame", "view-draws-age-words"].includes(
        String(exception.rule)
      ) ||
      typeof exception.reason !== "string" ||
      exception.reason.trim() === "" ||
      !Array.isArray(exception.elements) ||
      exception.elements.length === 0
    )
      return refuse("malformed exception");
    for (const element of exception.elements) {
      if (
        !record(element) ||
        typeof element.kind !== "string" ||
        !(element.kind in ts.SyntaxKind) ||
        typeof element.text !== "string" ||
        element.text.trim() === "" ||
        (element.within !== undefined && typeof element.within !== "string")
      )
        return refuse("malformed exception element");
    }
  }
  return value as Table;
}

function moduleKey(path: string): string {
  return path.replace(/\.(?:[cm]?[jt]sx?)$/, "");
}
function resolved(file: string, specifier: string): string {
  return moduleKey(
    specifier.startsWith(".") ? posix.join(posix.dirname(file), specifier) : specifier
  );
}
function walk(node: ts.Node, visit: (node: ts.Node) => void): void {
  visit(node);
  ts.forEachChild(node, (child) => walk(child, visit));
}
function declared(node: ts.Node): string | undefined {
  if (
    (ts.isFunctionDeclaration(node) ||
      ts.isClassDeclaration(node) ||
      ts.isInterfaceDeclaration(node) ||
      ts.isTypeAliasDeclaration(node) ||
      ts.isEnumDeclaration(node)) &&
    node.name
  )
    return node.name.text;
  if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name)) return node.name.text;
  if (ts.isBindingElement(node) && ts.isIdentifier(node.name)) {
    let parent: ts.Node = node.parent;
    while (
      ts.isObjectBindingPattern(parent) ||
      ts.isArrayBindingPattern(parent) ||
      ts.isBindingElement(parent)
    )
      parent = parent.parent;
    if (ts.isVariableDeclaration(parent)) return node.name.text;
  }
  return undefined;
}
function opening(node: ts.Node): node is ts.JsxOpeningLikeElement {
  return ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node);
}
function attribute(node: ts.JsxOpeningLikeElement, name: string): ts.JsxAttribute | undefined {
  return node.attributes.properties.find(
    (prop): prop is ts.JsxAttribute => ts.isJsxAttribute(prop) && prop.name.getText() === name
  );
}
function expressionOf(attribute: ts.JsxAttribute | undefined): ts.Expression | undefined {
  const init = attribute?.initializer;
  return init && ts.isJsxExpression(init) ? init.expression : init;
}
function unwrapped(node: ts.Node): ts.Node {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isAwaitExpression(node)
  )
    node = node.expression;
  return node;
}
function literal(node: ts.Node | undefined): string {
  return node && ts.isStringLiteralLike(node) ? node.text : "";
}
function literalPieces(node: ts.Node | undefined): string {
  const pieces: string[] = [];
  if (node)
    walk(node, (child) => {
      if (
        ts.isStringLiteralLike(child) ||
        ts.isTemplateHead(child) ||
        ts.isTemplateMiddle(child) ||
        ts.isTemplateTail(child)
      )
        pieces.push(child.text);
    });
  return pieces.join(" ");
}
function glob(pattern: string): RegExp {
  const regex = pattern
    .split(/(\*\*|\*)/)
    .map((piece) =>
      piece === "**" ? ".*" : piece === "*" ? "[^/]*" : piece.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")
    )
    .join("");
  return new RegExp(`^${regex}$`);
}

/** Resolve syntax bindings, not local spellings. The checker supplies lexical identity (so a
 *  shadowed parameter is not its file's import); this reader follows only written module paths. */
function bindingReader(sources: Map<string, ts.SourceFile>, canonical: Set<string>) {
  const host = ts.createCompilerHost({ noLib: true, noResolve: true });
  host.getSourceFile = (file) => sources.get(file);
  const checker = ts
    .createProgram(
      [...sources.keys()],
      { noLib: true, noResolve: true, jsx: ts.JsxEmit.Preserve },
      host
    )
    .getTypeChecker();
  const byModule = new Map([...sources].map(([file, source]) => [moduleKey(file), source]));
  const moduleOf = (node: ts.Node, specifier: string): string =>
    resolved(node.getSourceFile().fileName, specifier);
  const imported = (node: ts.Node, specifier: string, name: string, seen: Set<ts.Node>): Origin => {
    const module = moduleOf(node, specifier);
    const base = { module, name };
    if (canonical.has(module) || name === "*") return base;
    const source = byModule.get(module) ?? byModule.get(`${module}/index`);
    if (!source || seen.has(source)) return base;
    seen.add(source);
    for (const statement of source.statements) {
      if (
        ts.isExportDeclaration(statement) &&
        statement.moduleSpecifier &&
        ts.isStringLiteralLike(statement.moduleSpecifier)
      ) {
        const clause = statement.exportClause;
        if (!clause) {
          const found = imported(statement, statement.moduleSpecifier.text, name, new Set(seen));
          if (found.module !== module) return found;
        } else if (ts.isNamedExports(clause)) {
          const item = clause.elements.find((item) => item.name.text === name);
          if (item)
            return imported(
              statement,
              statement.moduleSpecifier.text,
              (item.propertyName ?? item.name).text,
              seen
            );
        } else if (clause.name.text === name)
          return imported(statement, statement.moduleSpecifier.text, "*", seen);
      } else if (
        ts.isExportDeclaration(statement) &&
        statement.exportClause &&
        ts.isNamedExports(statement.exportClause)
      ) {
        const item = statement.exportClause.elements.find((item) => item.name.text === name);
        if (item) return origin(item.propertyName ?? item.name, seen) ?? base;
      } else if (name === "default" && ts.isExportAssignment(statement))
        return origin(statement.expression, seen) ?? base;
    }
    return base;
  };
  const origin = (input: ts.Node | undefined, seen = new Set<ts.Node>()): Origin | undefined => {
    if (!input || seen.has(input)) return undefined;
    seen.add(input);
    const inner = unwrapped(input);
    if (inner !== input) return origin(inner, seen);
    if (ts.isPropertyAccessExpression(input) || ts.isElementAccessExpression(input)) {
      const owner = origin(input.expression, seen);
      const name = ts.isPropertyAccessExpression(input)
        ? input.name.text
        : literal(input.argumentExpression);
      return owner?.name === "*" && name
        ? imported(
            input,
            owner.module.startsWith("@")
              ? owner.module
              : posix
                  .relative(posix.dirname(input.getSourceFile().fileName), owner.module)
                  .replace(/^(?!\.)/, "./"),
            name,
            seen
          )
        : owner;
    }
    if (
      ts.isCallExpression(input) &&
      (input.expression.kind === ts.SyntaxKind.ImportKeyword ||
        (ts.isIdentifier(input.expression) && input.expression.text === "require"))
    ) {
      const specifier = literal(input.arguments[0]);
      return specifier ? { module: moduleOf(input, specifier), name: "*" } : undefined;
    }
    if (!ts.isIdentifier(input)) return undefined;
    const declaration = checker.getSymbolAtLocation(input)?.declarations?.[0];
    if (!declaration) return undefined;
    if (ts.isImportSpecifier(declaration)) {
      const statement = declaration.parent.parent.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          declaration,
          statement.moduleSpecifier.text,
          (declaration.propertyName ?? declaration.name).text,
          seen
        );
    } else if (ts.isNamespaceImport(declaration) || ts.isImportClause(declaration)) {
      const statement = ts.isNamespaceImport(declaration)
        ? declaration.parent.parent
        : declaration.parent;
      if (ts.isImportDeclaration(statement) && ts.isStringLiteralLike(statement.moduleSpecifier))
        return imported(
          declaration,
          statement.moduleSpecifier.text,
          ts.isNamespaceImport(declaration) ? "*" : "default",
          seen
        );
    } else if (
      ts.isImportEqualsDeclaration(declaration) &&
      ts.isExternalModuleReference(declaration.moduleReference)
    ) {
      const specifier = literal(declaration.moduleReference.expression);
      if (specifier) return { module: moduleOf(declaration, specifier), name: "*" };
    } else if (ts.isVariableDeclaration(declaration)) return origin(declaration.initializer, seen);
    else if (ts.isBindingElement(declaration) && ts.isObjectBindingPattern(declaration.parent)) {
      const owner = declaration.parent.parent;
      if (ts.isVariableDeclaration(owner)) {
        const found = origin(owner.initializer, seen);
        if (found?.name === "*")
          return {
            module: found.module,
            name: (declaration.propertyName ?? declaration.name).getText(),
          };
      }
    }
    return undefined;
  };
  /** The expressions a local name may hold: its variable's initializer, or for a name a pattern
   *  binds, the part of the initializer the pattern picks (the whole value from the first level
   *  not written out as a literal) and the name's default. A parameter's name holds none. */
  const bound = (name: ts.Identifier): ts.Expression[] => {
    const declaration = checker.getSymbolAtLocation(name)?.declarations?.[0];
    if (declaration && ts.isVariableDeclaration(declaration))
      return declaration.initializer ? [declaration.initializer] : [];
    if (!declaration || !ts.isBindingElement(declaration)) return [];
    const path: ts.BindingElement[] = [];
    let owner: ts.Node = declaration;
    for (; ts.isBindingElement(owner); owner = owner.parent.parent) path.unshift(owner);
    if (!ts.isVariableDeclaration(owner) || !owner.initializer) return [];
    let value: ts.Expression = owner.initializer;
    for (const element of path) {
      const written = unwrapped(value);
      const pattern = element.parent;
      let picked: ts.Expression | undefined;
      if (ts.isObjectBindingPattern(pattern) && ts.isObjectLiteralExpression(written)) {
        const name = element.propertyName ?? element.name;
        const key = literal(name) || name.getText();
        const property = written.properties.find(
          (property) => property.name && (literal(property.name) || property.name.getText()) === key
        );
        if (property && ts.isPropertyAssignment(property)) picked = property.initializer;
        else if (property && ts.isShorthandPropertyAssignment(property)) picked = property.name;
      } else if (
        ts.isArrayBindingPattern(pattern) &&
        ts.isArrayLiteralExpression(written) &&
        !element.dotDotDotToken &&
        !written.elements.some(ts.isSpreadElement)
      )
        picked = written.elements[pattern.elements.indexOf(element)];
      if (!picked) break;
      value = picked;
    }
    return declaration.initializer ? [value, declaration.initializer] : [value];
  };
  return { origin, bound };
}

function labelsArray(input: ts.Expression): boolean {
  let node = unwrapped(input);
  for (;;) {
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken &&
      ts.isArrayLiteralExpression(unwrapped(node.right)) &&
      (unwrapped(node.right) as ts.ArrayLiteralExpression).elements.length === 0
    )
      node = unwrapped(node.left);
    else if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      ["slice", "filter", "concat"].includes(node.expression.name.text)
    )
      node = unwrapped(node.expression.expression);
    else break;
  }
  const name = ts.isIdentifier(node)
    ? node.text
    : ts.isPropertyAccessExpression(node)
      ? node.name.text
      : "";
  return name === "labels" || name.endsWith("Labels");
}
function reference(node: ts.Identifier): boolean {
  const parent = node.parent;
  if (
    (ts.isPropertyAccessExpression(parent) && parent.name === node) ||
    ((ts.isPropertyAssignment(parent) ||
      ts.isPropertySignature(parent) ||
      ts.isMethodDeclaration(parent)) &&
      parent.name === node) ||
    ts.isJsxAttribute(parent) ||
    ts.isJsxClosingElement(parent)
  )
    return false;
  if (ts.isImportSpecifier(parent)) return parent.name === node;
  return true;
}
function normal(text: string): string {
  return text.replace(/\s+/g, " ").trim();
}
function within(node: ts.Node, name: string): boolean {
  for (let parent = node.parent; parent; parent = parent.parent)
    if (declared(parent) === name) return true;
  return false;
}
/** The tag of the intrinsic element that draws `node` as its text: the nearest element around it,
 *  through fragments and expression-bodied callbacks, but not through a tag, an attribute or a
 *  block. A component's children are no such text, nor an <option>'s, whose words its native
 *  control draws. */
function textTag(node: ts.Node): string | undefined {
  for (let parent = node.parent; parent && !ts.isBlock(parent); parent = parent.parent) {
    if (ts.isJsxAttribute(parent) || ts.isJsxSpreadAttribute(parent) || opening(parent))
      return undefined;
    if (ts.isJsxElement(parent)) {
      const tag = parent.openingElement.tagName.getText();
      return /^[a-z][^.]*$/.test(tag) && tag !== "option" ? tag : undefined;
    }
  }
  return undefined;
}

const group: CensusGroup = {
  name: "list-parts",
  async run(root) {
    const tracked = (await git(["ls-files", "-z", "--", sourceRoot], root))
      .split("\0")
      .filter(Boolean)
      .map((file) => file.slice(sourceRoot.length));
    if (!tracked.includes(tablePath)) throw new Error(`${tablePath}: missing table`);
    const table = tableOf(readFileSync(join(root, sourceRoot, tablePath), "utf8"));
    const sources = new Map<string, ts.SourceFile>();
    for (const file of tracked.filter(production).sort())
      sources.set(
        file,
        ts.createSourceFile(
          file,
          readFileSync(join(root, sourceRoot, file), "utf8"),
          ts.ScriptTarget.Latest,
          true,
          file.endsWith("x") ? ts.ScriptKind.TSX : ts.ScriptKind.TS
        )
      );
    const parts = new Map(table.parts.map((part) => [part.part, part]));
    const urgencyPart = parts.get("urgency");
    const labelsPart = parts.get("labels");
    const owner = new Map(
      table.parts.flatMap((part) => part.files.map((file) => [moduleKey(file), part.part] as const))
    );
    const { origin, bound } = bindingReader(sources, new Set(owner.keys()));
    /** Whether `node` is a call to one of `words`, or a local name bound to a value that holds
     *  one: such a call or name written in it outside any block and any JSX, whose own words are
     *  judged where that JSX draws them. */
    const spoken = (node: ts.Node, words: Signal[], seen = new Set<ts.Node>()): boolean => {
      if (ts.isCallExpression(node)) {
        const binding = origin(node.expression);
        return binding !== undefined && named(words, binding);
      }
      if (!ts.isIdentifier(node) || !reference(node) || seen.has(node)) return false;
      seen.add(node);
      const holds = (value: ts.Node): boolean =>
        !ts.isBlock(value) &&
        !ts.isJsxElement(value) &&
        !ts.isJsxSelfClosingElement(value) &&
        !ts.isJsxFragment(value) &&
        (spoken(value, words, seen) || ts.forEachChild(value, holds) === true);
      return bound(node).some(holds);
    };
    const viewFiles = new Map(
      table.views.map((view) => {
        const patterns = view.files.map(glob);
        return [
          view.view,
          [...sources.keys()].filter((file) => patterns.some((pattern) => pattern.test(file))),
        ];
      })
    );
    const allViewFiles = new Set([...viewFiles.values()].flat());
    const hits: CensusHit[] = [];
    const faults: Fault[] = [];
    const add = (file: string, node: ts.Node, rule: string, part: string, detail: string): void => {
      faults.push({ file, node, rule, part, detail });
    };
    const edges = new Map<string, string[]>();
    const memberParts = new Map(table.inventory.map((member) => [member.file, member.parts]));
    const byModule = new Map([...sources.keys()].map((file) => [moduleKey(file), file]));
    const declarations = new Map<string, { file: string; node: ts.Node }[]>();
    const nameParts = new Map(
      table.parts.flatMap((part) =>
        [...part.names, ...part.retiredNames].map((name) => [name, part] as const)
      )
    );
    for (const [file, source] of sources) {
      edges.set(file, [
        ...new Set(
          importsOf(source, false).flatMap(({ specifier }) => {
            const key = resolved(file, specifier);
            const target = byModule.get(key) ?? byModule.get(`${key}/index`);
            return target ? [target] : [];
          })
        ),
      ]);
      const isView = allViewFiles.has(file);
      // The parts whose words this member may draw only through their marks, however it takes them.
      const wordParts = table.parts.filter(
        (part) =>
          part.drawing?.includes("words") &&
          !part.files.includes(file) &&
          memberParts.get(file)?.includes(part.part)
      );
      const raw = (node: ts.Node, binding: Origin | undefined): void => {
        if (!binding || owner.has(binding.module)) return;
        for (const part of table.parts) {
          if (part.files.includes(file)) continue;
          if (named(part.signals, binding))
            add(file, node, "outside-the-set", part.part, `${binding.module}#${binding.name}`);
        }
      };
      walk(source, (node) => {
        const name = declared(node);
        if (name) {
          const part = nameParts.get(name);
          if (part) {
            const found = declarations.get(name) ?? [];
            found.push({ file, node });
            declarations.set(name, found);
            if (!part.files.includes(file) || part.retiredNames.includes(name))
              add(file, node, "second-definition", part.part, name);
          }
        }
        if (
          wordParts.length > 0 &&
          (ts.isCallExpression(node) || (ts.isIdentifier(node) && reference(node)))
        ) {
          const tag = textTag(node);
          if (tag)
            for (const part of wordParts)
              if (spoken(node, part.words ?? []))
                add(
                  file,
                  node,
                  "outside-the-set",
                  part.part,
                  `${part.part} words drawn in <${tag}>`
                );
        }
        if (ts.isIdentifier(node) && reference(node)) {
          let site: ts.Node = node;
          let binding = origin(node);
          if (
            binding?.name === "*" &&
            ((ts.isPropertyAccessExpression(node.parent) && node.parent.expression === node) ||
              (ts.isElementAccessExpression(node.parent) && node.parent.expression === node))
          ) {
            site = node.parent;
            binding = origin(site);
          }
          raw(site, binding);
          const privateName = binding?.name ?? node.text;
          if (
            urgencyPart?.privateNames?.includes(privateName) &&
            !urgencyPart.files.includes(file) &&
            (!binding || owner.get(binding.module) !== "urgency")
          )
            add(file, node, "outside-the-set", "urgency", `private map ${privateName}`);
        }
        if (ts.isPropertyAccessExpression(node) || ts.isElementAccessExpression(node))
          raw(node, origin(node));
        if (ts.isImportTypeNode(node) && ts.isLiteralTypeNode(node.argument)) {
          const specifier = literal(node.argument.literal);
          if (specifier)
            raw(node, {
              module: resolved(file, specifier),
              name: node.qualifier?.getText().split(".")[0] ?? "*",
            });
        }
        if (
          ts.isExportDeclaration(node) &&
          node.moduleSpecifier &&
          ts.isStringLiteralLike(node.moduleSpecifier)
        ) {
          if (node.exportClause && ts.isNamedExports(node.exportClause)) {
            for (const item of node.exportClause.elements)
              raw(item, {
                module: resolved(file, node.moduleSpecifier.text),
                name: (item.propertyName ?? item.name).text,
              });
          } else {
            const module = resolved(file, node.moduleSpecifier.text);
            for (const part of table.parts)
              if (
                !part.files.includes(file) &&
                !owner.has(module) &&
                part.signals.some((signal) => signal.module === module)
              )
                add(file, node, "outside-the-set", part.part, `re-export ${module}`);
          }
        }
        if (opening(node)) {
          const tag = node.tagName.getText();
          const binding = origin(node.tagName);
          const intrinsic = /^[a-z]/.test(tag) && !tag.includes(".");
          const attr = (name: string) => expressionOf(attribute(node, name));
          if (isView) {
            if (
              intrinsic &&
              /(?:^|[\s:])overflow-(?:y-)?auto(?:\s|$)/.test(literalPieces(attr("className")))
            )
              add(
                file,
                attribute(node, "className") ?? node,
                "view-draws-frame",
                "list-frame",
                `intrinsic ${tag} scroll frame`
              );
            if (
              tag === "ViewportAnchor" ||
              (binding?.module === "features/shell/ViewportAnchor" &&
                binding.name === "ViewportAnchor")
            ) {
              add(file, node, "view-draws-frame", "list-frame", "JSX ViewportAnchor");
              add(file, node, "outside-the-set", "list-frame", "JSX ViewportAnchor");
            }
            if (
              (intrinsic &&
                ((tag === "input" && literal(attr("type")) !== "checkbox") || tag === "select")) ||
              ["combobox", "listbox", "searchbox", "menu"].includes(literal(attr("role")))
            )
              add(file, node, "view-draws-control", "controls", `JSX ${tag}`);
          }
          for (const part of table.parts) {
            if (part.files.includes(file)) continue;
            const drawing = part.drawing ?? [];
            if (drawing.includes("time") && tag === "time")
              add(file, node, "outside-the-set", part.part, "intrinsic <time>");
            if (
              drawing.includes("claim-actor") &&
              binding?.module === "features/refs/AgentName" &&
              binding.name === "AgentName"
            ) {
              const actor = attr("actor");
              let claim = false;
              if (actor)
                walk(actor, (child) => {
                  if (ts.isPropertyAccessExpression(child) && child.name.text === "actor") {
                    const parent = unwrapped(child.expression);
                    if (
                      (ts.isIdentifier(parent) && parent.text === "claim") ||
                      (ts.isPropertyAccessExpression(parent) && parent.name.text === "claim")
                    )
                      claim = true;
                  }
                });
              if (claim)
                add(file, node, "outside-the-set", part.part, "AgentName actor={claim.actor}");
            }
            if (
              drawing.includes("capped-labels") &&
              binding?.module === "components/CappedGroup" &&
              binding.name === "CappedGroup" &&
              literal(attr("name")) === "labels"
            )
              add(file, node, "outside-the-set", part.part, 'CappedGroup name="labels"');
            if (drawing.includes("data-header-label") && attribute(node, "data-header-label"))
              add(file, node, "outside-the-set", part.part, "data-header-label attribute");
            if (
              drawing.includes("chip-shape") &&
              binding &&
              (owner.get(binding.module) === "labels" ||
                binding.module === "features/issue/IssueLabels")
            ) {
              for (const prop of node.attributes.properties)
                if (
                  ts.isJsxAttribute(prop) &&
                  (prop.name.getText().endsWith("ClassName") ||
                    (prop.name.getText() === "className" && binding.name !== "LabelsGroup"))
                )
                  add(
                    file,
                    prop,
                    "outside-the-set",
                    part.part,
                    `${binding.name} ${prop.name.getText()}`
                  );
            }
          }
        }
        if (ts.isCallExpression(node)) {
          const binding = origin(node.expression);
          if (
            isView &&
            binding &&
            owner.get(binding.module) === "age" &&
            ["compactAgeWords", "relativeTimeLabel", "ageWords"].includes(binding.name)
          )
            add(file, node, "view-draws-age-words", "age", `${binding.name}()`);
          if (
            ts.isPropertyAccessExpression(node.expression) &&
            node.expression.name.text === "map" &&
            labelsArray(node.expression.expression) &&
            !labelsPart?.files.includes(file) &&
            labelsPart?.drawing?.includes("labels-map")
          ) {
            const callback = node.arguments[0];
            if (callback && (ts.isArrowFunction(callback) || ts.isFunctionExpression(callback))) {
              const returned: ts.Node[] = [];
              if (!ts.isBlock(callback.body)) returned.push(callback.body);
              else {
                const returns = (child: ts.Node): void => {
                  if (ts.isFunctionLike(child)) return;
                  if (ts.isReturnStatement(child) && child.expression)
                    returned.push(child.expression);
                  ts.forEachChild(child, returns);
                };
                ts.forEachChild(callback.body, returns);
              }
              for (const result of returned)
                walk(result, (child) => {
                  if (opening(child)) {
                    const tag = child.tagName.getText();
                    const originOfTag = origin(child.tagName);
                    if (
                      /^[a-z][^.]*$/.test(tag) ||
                      (originOfTag?.module === "components/Pill" &&
                        originOfTag.name === "LabelPill")
                    )
                      add(file, child, "outside-the-set", "labels", `private labels map <${tag}>`);
                  }
                });
            }
          }
        }
        if (
          (ts.isPropertySignature(node) || ts.isPropertyDeclaration(node)) &&
          node.name &&
          (literal(node.name) || node.name.getText()) === "chipClassName" &&
          !labelsPart?.files.includes(file) &&
          labelsPart?.drawing?.includes("chip-shape")
        )
          add(file, node, "outside-the-set", "labels", "restored chipClassName property");
        if (
          (ts.isJsxAttribute(node) ||
            ((ts.isPropertyAssignment(node) ||
              ts.isShorthandPropertyAssignment(node) ||
              ts.isMethodDeclaration(node)) &&
              ts.isObjectLiteralExpression(node.parent))) &&
          node.name
        ) {
          const key = literal(node.name) || node.name.getText();
          if (key === "data-list-part" || key === "data-list-form") {
            let marker = ts.isJsxAttribute(node)
              ? literal(expressionOf(node))
              : ts.isPropertyAssignment(node)
                ? literal(node.initializer)
                : "";
            if (key === "data-list-form") {
              const container = node.parent;
              const props = ts.isJsxAttributes(container)
                ? container.properties
                : ts.isObjectLiteralExpression(container)
                  ? container.properties
                  : [];
              for (const prop of props)
                if (
                  (ts.isJsxAttribute(prop) || ts.isPropertyAssignment(prop)) &&
                  (literal(prop.name) || prop.name.getText()) === "data-list-part"
                )
                  marker = ts.isJsxAttribute(prop)
                    ? literal(expressionOf(prop))
                    : literal(prop.initializer);
            }
            const own = owner.get(moduleKey(file));
            if (!own || (marker !== "" && marker !== own))
              add(
                file,
                node,
                "marker-outside-part",
                parts.has(marker)
                  ? marker
                  : (own ??
                      table.parts.find((part) => part.forms.includes(marker))?.part ??
                      "unknown"),
                key
              );
          }
        }
      });
    }
    let defined = 0;
    for (const part of table.parts) {
      const missingFiles = part.files.filter((file) => !sources.has(file));
      const missingNames = part.names.filter(
        (name) => !(declarations.get(name) ?? []).some((decl) => part.files.includes(decl.file))
      );
      console.log(
        `definition ${part.part}: ${part.files.join(", ")} (${[...part.names, ...part.retiredNames].join(", ")})`
      );
      if (missingFiles.length || missingNames.length)
        hits.push({
          path: tablePath,
          detail: `missing-part ${part.part}: files [${missingFiles.join(", ")}]; names [${missingNames.join(", ")}]`,
        });
      else defined++;
      for (const name of [...part.names, ...part.retiredNames]) {
        const found = (declarations.get(name) ?? []).filter((decl) =>
          part.files.includes(decl.file)
        );
        if (new Set(found.map((decl) => decl.file)).size > 1)
          hits.push({
            path: tablePath,
            detail: `duplicate-definition ${part.part}: ${name} in ${found.map((decl) => decl.file).join(", ")}`,
          });
      }
    }
    /** Breadth-first chains do not walk through arbitrary feature helpers. */
    const takes = (starts: string[], delegatedPart?: string): Map<string, string[]> => {
      const found = new Map<string, string[]>();
      const seen = new Set(starts);
      const queue = starts.map((file) => [file]);
      for (let at = 0; at < queue.length; at++) {
        const chain = queue[at];
        const last = chain[chain.length - 1];
        const part = owner.get(moduleKey(last));
        if (part && !found.has(part)) found.set(part, chain);
        for (const next of edges.get(last) ?? [])
          if (
            !seen.has(next) &&
            (next.startsWith("components/") ||
              allViewFiles.has(next) ||
              (delegatedPart !== undefined && memberParts.get(next)?.includes(delegatedPart)))
          ) {
            seen.add(next);
            queue.push([...chain, next]);
          }
      }
      return found;
    };
    let imports = 0;
    for (const view of table.views) {
      const files = viewFiles.get(view.view) ?? [];
      if (files.length === 0 && view.view === "issues-list") {
        console.log("view issues-list: not at this head");
        continue;
      }
      const found = new Set<string>();
      for (const file of files)
        for (const [part, chain] of takes([file])) {
          found.add(part);
          console.log(`view ${view.view} takes ${part}: ${chain.join(" -> ")}`);
          imports++;
        }
      for (const part of view.expected)
        if (!found.has(part))
          hits.push({
            path: view.files.join(", "),
            detail: `view-misses-part ${part}: view ${view.view}`,
          });
    }
    for (const member of table.inventory) {
      const found = takes([member.file]);
      for (const part of member.parts) {
        if (found.has(part)) continue;
        const chain = takes([member.file], part).get(part);
        if (chain) found.set(part, chain);
      }
      const chains = [...found.values()].map((chain) => chain.join(" -> ")).join("; ");
      console.log(
        `member ${member.file} takes ${[...found.keys()].join(", ") || "none"}${chains ? `: ${chains}` : ""}`
      );
      if (!sources.has(member.file))
        hits.push({
          path: member.file,
          detail: `stale-member ${member.parts.join(", ")}: inventory file is absent`,
        });
      for (const part of member.parts)
        if (!found.has(part))
          hits.push({
            path: member.file,
            detail: `member-misses-part ${part}: inventory requires ${member.parts.join(", ")}`,
          });
    }
    // Canonical helpers outside the fixed views and inventory still have their consumers listed.
    for (const [file, targets] of edges)
      for (const target of targets) {
        const part = owner.get(moduleKey(target));
        if (part && owner.get(moduleKey(file)) !== part)
          console.log(`consumer ${file} takes ${part}: ${file} -> ${target}`);
      }
    const excused = new Set<Fault>();
    let used = 0;
    for (const exception of table.exceptions) {
      const source = sources.get(exception.file);
      let valid = true;
      const matchesOf: ts.Node[] = [];
      for (const element of exception.elements) {
        const kind = ts.SyntaxKind[element.kind as keyof typeof ts.SyntaxKind];
        const text = normal(element.text);
        const matches: ts.Node[] = [];
        if (source)
          walk(source, (node) => {
            if (
              node.kind === kind &&
              normal(node.getText(source)) === text &&
              (!element.within || within(node, element.within))
            )
              matches.push(node);
          });
        if (matches.length !== 1) {
          valid = false;
          hits.push({
            path: exception.file,
            detail: `stale-exception ${exception.part}: ${element.kind} ${element.text}; ${matches.length} matches (${exception.reason})`,
          });
        } else matchesOf.push(matches[0]);
      }
      if (!valid) continue;
      let applied = false;
      for (const fault of faults)
        if (
          fault.file === exception.file &&
          fault.part === exception.part &&
          fault.rule === exception.rule &&
          matchesOf.some(
            (node) => fault.node.getStart() >= node.getStart() && fault.node.end <= node.end
          )
        ) {
          excused.add(fault);
          applied = true;
        }
      if (applied) used++;
      else
        hits.push({
          path: exception.file,
          detail: `stale-exception ${exception.part}: elements no longer match ${exception.rule} (${exception.reason})`,
        });
    }
    const shown = new Set<string>();
    for (const fault of faults) {
      if (excused.has(fault)) continue;
      const path = `${fault.file}:${fault.node.getSourceFile().getLineAndCharacterOfPosition(fault.node.getStart()).line + 1}`;
      const detail = `${fault.rule} ${fault.part}: ${fault.detail}`;
      const key = `${path} ${detail}`;
      if (!shown.has(key)) {
        shown.add(key);
        hits.push({ path, detail });
      }
    }
    return {
      filesRead: sources.size,
      hits,
      counts: {
        "list parts defined": defined,
        "view imports": imports,
        "inventory members": table.inventory.length,
        "exceptions used": used,
      },
    };
  },
};
export default group;
