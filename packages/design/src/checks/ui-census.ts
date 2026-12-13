import { readFileSync, realpathSync } from "node:fs";
import { basename, dirname, isAbsolute, join, relative, resolve } from "node:path";
import * as ts from "typescript";
import { alphaSlash, variantsOf } from "./class-strings";
import { inspectCompoundActions, type ValueOrigin } from "./compound-actions";
import {
  declarationsWithTrailingComment,
  ruleDeclarations,
  stylesheetImports,
  topLevelBlocks,
} from "./css-source";
import { DESIGN_ROOT, DESIGN_SOURCE, filesUnder, type HeaderCardEntry } from "./design-app";
import {
  UI_ASSISTANT_EXEMPT_CONTROLS,
  UI_ASSISTANT_STRUCTURAL_CONTAINERS,
  UI_ATTRIBUTION_COMPONENTS,
  UI_CONTROL_ROLES,
  UI_CONTROL_TAGS,
  UI_FOUNDATION_HEADER_COMPONENTS,
  UI_FREE_ELEMENT_TYPES,
  UI_HEADER_SIBLING_COMPONENTS,
  UI_LAYERS,
  UI_PERSON_COMPONENTS,
  UI_RADII,
  UI_SHEET_COLOR_ROLES,
  UI_SPACING_STEPS,
  UI_STYLE_PROPERTIES,
  UI_TEXT_STYLES,
  UI_TIME_COMPONENTS,
} from "./ui-rules";

export type CensusRuleKind = "control" | "value" | "free";

export interface UiCensusItem {
  readonly rule: CensusRuleKind;
  readonly file: string;
  readonly line: number;
  readonly what: string;
}

export interface ComponentRef {
  readonly component: string;
  readonly file: string;
}

export interface UiCensusResult {
  readonly counts: { readonly control: number; readonly value: number; readonly free: number };
  readonly items: readonly UiCensusItem[];
  readonly headerComponents: readonly ComponentRef[];
  readonly tooltipComponents: readonly ComponentRef[];
}

export interface UiCensusOptions {
  readonly roots: readonly string[];
  readonly baseDir?: string;
  readonly stylesheet?: string;
  readonly headerCards?: readonly HeaderCardEntry[];
  readonly designSourceDir?: string;
}

type Opening = ts.JsxOpeningElement | ts.JsxSelfClosingElement;
type Component = ts.FunctionDeclaration | ts.ArrowFunction | ts.FunctionExpression;
type RecordItem = (rule: CensusRuleKind, node: ts.Node, what: string) => void;

const controlTags = new Set<string>(UI_CONTROL_TAGS);
const controlRoles = new Set<string>(UI_CONTROL_ROLES);
const spacingSteps = new Set<string>(UI_SPACING_STEPS);
const textStyles = new Set<string>(UI_TEXT_STYLES);
const radii = new Set<string>(UI_RADII);
const layers = new Set<string>(UI_LAYERS);
/** The sheet's layer variables, one for each named layer: `z-popup` is `--z-popup`. */
const layerVariables = new Set(
  UI_LAYERS.filter((layer) => !/^z-(?:0|auto)$/.test(layer)).map((layer) => `--${layer}`)
);
const foundations = new Set<string>(UI_FOUNDATION_HEADER_COMPONENTS);
const attributions = new Set<string>(UI_ATTRIBUTION_COMPONENTS);
const people = new Set<string>(UI_PERSON_COMPONENTS);
const times = new Set<string>(UI_TIME_COMPONENTS);
const headerSiblings = new Set<string>(UI_HEADER_SIBLING_COMPONENTS);
const freeTypes = new Set<string>(UI_FREE_ELEMENT_TYPES);
const assistantContainers = new Set<string>(UI_ASSISTANT_STRUCTURAL_CONTAINERS);

function normalized(path: string): string {
  return path.replaceAll("\\", "/");
}

function unwrapped(expression: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(expression) ||
    ts.isAsExpression(expression) ||
    ts.isNonNullExpression(expression) ||
    ts.isSatisfiesExpression(expression)
  ) {
    expression = expression.expression;
  }
  return expression;
}

function propertyName(name: ts.PropertyName): string | undefined {
  return ts.isIdentifier(name) || ts.isStringLiteralLike(name) || ts.isNumericLiteral(name)
    ? name.text
    : undefined;
}

function attribute(opening: Opening, name: string): ts.JsxAttribute | undefined {
  return opening.attributes.properties.find(
    (prop): prop is ts.JsxAttribute => ts.isJsxAttribute(prop) && prop.name.getText() === name
  );
}

function attributeExpression(prop: ts.JsxAttribute | undefined): ts.Expression | undefined {
  const value = prop?.initializer;
  return value && ts.isJsxExpression(value) ? value.expression : value;
}

/** Only result branches contribute roles; a string in the condition is not a rendered role. */
function stringBranches(value: ts.Expression | undefined): string[] {
  if (!value) return [];
  value = unwrapped(value);
  if (ts.isStringLiteralLike(value)) return [value.text];
  if (ts.isConditionalExpression(value)) {
    return [...stringBranches(value.whenTrue), ...stringBranches(value.whenFalse)];
  }
  if (ts.isBinaryExpression(value)) {
    const operator = value.operatorToken.kind;
    if (operator === ts.SyntaxKind.AmpersandAmpersandToken) return stringBranches(value.right);
    if (
      operator === ts.SyntaxKind.BarBarToken ||
      operator === ts.SyntaxKind.QuestionQuestionToken
    ) {
      return [...stringBranches(value.left), ...stringBranches(value.right)];
    }
  }
  return [];
}

function tagName(opening: Opening): string {
  return opening.tagName.getText().split(".").at(-1) ?? "";
}

function componentName(node: ts.Node): string | undefined {
  if (ts.isFunctionDeclaration(node)) {
    const name = node.name?.text;
    return name && /^[A-Z]/.test(name) ? name : undefined;
  }
  if (ts.isArrowFunction(node) || ts.isFunctionExpression(node)) {
    let parent: ts.Node | undefined = node.parent;
    while (parent && ts.isCallExpression(parent)) {
      const callee = parent.expression.getText();
      if (!/^(?:React\.)?(?:memo|forwardRef)$/.test(callee)) break;
      parent = parent.parent;
    }
    if (parent && ts.isVariableDeclaration(parent) && ts.isIdentifier(parent.name)) {
      return /^[A-Z]/.test(parent.name.text) ? parent.name.text : undefined;
    }
    if (ts.isFunctionExpression(node) && node.name && /^[A-Z]/.test(node.name.text)) {
      return node.name.text;
    }
  }
  return undefined;
}

/** The top-level declaration a JSX element is drawn in when no component holds it - a hook, a
 *  render helper, or a module's own table of columns - named as that file declares it, so what it
 *  draws is counted as that caller's rather than as nobody's. */
function helperCaller(
  opening: Opening
): { readonly name: string; readonly at: ts.Node } | undefined {
  let at: ts.Node = opening;
  for (; at.parent !== undefined && !ts.isSourceFile(at.parent); at = at.parent) {
    if (componentName(at.parent)) return undefined;
  }
  if (ts.isFunctionDeclaration(at) || ts.isClassDeclaration(at))
    return { name: at.name?.text ?? "default", at };
  if (ts.isVariableStatement(at)) {
    const declaration = at.declarationList.declarations.find(
      (one) => one.pos <= opening.pos && opening.end <= one.end
    );
    if (declaration !== undefined && ts.isIdentifier(declaration.name))
      return { name: declaration.name.text, at: declaration };
  }
  if (ts.isExportAssignment(at)) return { name: "default", at };
  return { name: "(module)", at };
}

function visitComponent(component: Component, visit: (opening: Opening) => void): void {
  const walk = (node: ts.Node): void => {
    if (node !== component && componentName(node)) return;
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) visit(node);
    ts.forEachChild(node, walk);
  };
  if (component.body) walk(component.body);
}

function enclosingOpenings(opening: Opening, component: Component): Opening[] {
  const found: Opening[] = [];
  for (let node = opening.parent; node && node !== component; node = node.parent) {
    if (ts.isJsxElement(node) && node.openingElement !== opening) found.push(node.openingElement);
  }
  return found;
}

/** The `@legion/design` export a JSX tag draws, or undefined where the tag names anything else. */
type DesignName = (opening: Opening) => string | undefined;

const DESIGN_MODULE = /^@legion\/design(?:\/|$)/;

/** Resolves a tag through the file's value imports of `@legion/design`: a named import under its
 *  own name or an alias, a member of a namespace import or of the root's default import, and the
 *  default import of a subpath, which names that module's own export. A local component that only
 *  shares a foundation component's name is no foundation component. */
function designImports(source: ts.SourceFile): DesignName {
  const named = new Map<string, string>();
  const namespaces = new Set<string>();
  for (const statement of source.statements) {
    if (!ts.isImportDeclaration(statement) || !ts.isStringLiteral(statement.moduleSpecifier))
      continue;
    const specifier = statement.moduleSpecifier.text;
    const clause = statement.importClause;
    if (!DESIGN_MODULE.test(specifier) || !clause || clause.isTypeOnly) continue;
    if (clause.name) {
      if (specifier === "@legion/design") namespaces.add(clause.name.text);
      else named.set(clause.name.text, basename(specifier).replace(/\.[cm]?[jt]sx?$/, ""));
    }
    const bindings = clause.namedBindings;
    if (bindings && ts.isNamespaceImport(bindings)) namespaces.add(bindings.name.text);
    if (bindings && ts.isNamedImports(bindings)) {
      for (const element of bindings.elements) {
        if (!element.isTypeOnly)
          named.set(element.name.text, (element.propertyName ?? element.name).text);
      }
    }
  }
  return (opening) => {
    const [head, ...members] = opening.tagName.getText().split(".");
    if (members.length === 0) return named.get(head);
    if (namespaces.has(head)) return members.join(".");
    const imported = named.get(head);
    return imported === undefined ? undefined : [imported, ...members].join(".");
  };
}

/** Whether `opening` draws one of the foundation's header compositions, imported from the package. */
function foundationHeader(opening: Opening, design: DesignName): boolean {
  const name = design(opening);
  return name !== undefined && foundations.has(name);
}

function title(opening: Opening, design: DesignName): boolean {
  const name = design(opening) ?? tagName(opening);
  if (
    /^h[1-6]$/.test(name) ||
    stringBranches(attributeExpression(attribute(opening, "role"))).includes("heading")
  )
    return true;
  return (
    /title/i.test(name) ||
    attribute(opening, "data-title") !== undefined ||
    opening.attributes.properties.some((prop) => {
      if (!ts.isJsxAttribute(prop)) return false;
      const attr = prop.name.getText();
      return (
        (attr === "className" || attr === "class" || attr === "slot") &&
        stringBranches(attributeExpression(prop)).some((value) =>
          /(?:^|[\s_-])title(?:$|[\s_-])/i.test(value)
        )
      );
    })
  );
}

/** Where a header context ends: a table part, the foundation's Chip, or a header composition. */
function headerBoundary(opening: Opening, design: DesignName): boolean {
  const raw = opening.tagName.getText();
  return (
    raw === "td" ||
    raw === "tr" ||
    raw === "table" ||
    design(opening) === "Chip" ||
    foundationHeader(opening, design)
  );
}

function containsHeaderSibling(node: ts.Node, design: DesignName): boolean {
  const opening = ts.isJsxElement(node)
    ? node.openingElement
    : ts.isJsxSelfClosingElement(node)
      ? node
      : undefined;
  if (opening) {
    if (headerBoundary(opening, design) || attributions.has(design(opening) ?? "")) return false;
    if (
      title(opening, design) ||
      headerSiblings.has(design(opening) ?? tagName(opening)) ||
      opening.tagName.getText() === "button"
    )
      return true;
  }
  return ts.forEachChild(node, (child) => containsHeaderSibling(child, design)) === true;
}

/** Elements whose content is a line of prose or a page region, never a header beside it. */
const SIBLING_STOP = /^(?:p|main|footer|blockquote)$/;

function attributionInHeader(opening: Opening, component: Component, design: DesignName): boolean {
  const ancestors = enclosingOpenings(opening, component);
  if (
    ancestors.some((ancestor) => foundationHeader(ancestor, design) || design(ancestor) === "Chip")
  )
    return false;
  for (const ancestor of ancestors) {
    if (headerBoundary(ancestor, design)) break;
    const raw = ancestor.tagName.getText();
    const roles = stringBranches(attributeExpression(attribute(ancestor, "role")));
    if (
      raw === "header" ||
      /^h[1-6]$/.test(raw) ||
      roles.includes("heading") ||
      roles.includes("banner")
    )
      return true;
  }
  let child: ts.Node = ts.isJsxOpeningElement(opening) ? opening.parent : opening;
  for (
    let parent = child.parent;
    parent && parent !== component;
    child = parent, parent = parent.parent
  ) {
    if (ts.isJsxElement(parent) || ts.isJsxFragment(parent)) {
      if (ts.isJsxElement(parent) && headerBoundary(parent.openingElement, design)) break;
      if (
        parent.children.some(
          (sibling) => sibling !== child && containsHeaderSibling(sibling, design)
        )
      )
        return true;
      if (ts.isJsxElement(parent) && SIBLING_STOP.test(parent.openingElement.tagName.getText()))
        break;
    }
  }
  return false;
}

function inspectHeader(
  component: Component,
  record: RecordItem,
  design: DesignName
): { header: boolean; tooltip: boolean; legacyHeader: boolean } {
  let header = false;
  let tooltip = false;
  let legacyHeader = false;
  let person: Opening | undefined;
  let time = false;
  visitComponent(component, (opening) => {
    const foundation = design(opening);
    const name = foundation ?? tagName(opening);
    if (foundationHeader(opening, design)) header = true;
    if (foundation === "Tooltip") tooltip = true;
    const ancestors = enclosingOpenings(opening, component);
    const protectedByline = ancestors.some(
      (ancestor) => foundationHeader(ancestor, design) || attributions.has(design(ancestor) ?? "")
    );
    if (!protectedByline && people.has(name)) person ??= opening;
    if (!protectedByline && times.has(name)) time = true;
    if (attributions.has(foundation ?? "") && attributionInHeader(opening, component, design)) {
      legacyHeader = true;
      record("control", opening, "Attribution in a header context outside CardHeader or Row");
    }
  });
  if (person && time) {
    legacyHeader = true;
    record("control", person, "person and time byline outside CardHeader, Row, or Attribution");
  }
  return { header, tooltip, legacyHeader };
}

type TypeDeclaration = ts.TypeAliasDeclaration | ts.InterfaceDeclaration;
type PropsContainer = TypeDeclaration | ts.TypeNode;

interface TypeBinding {
  readonly specifier?: string;
  readonly name: string;
  readonly node: ts.Node;
}

/** A file's explicit bindings take precedence over the import-free React spellings. */
interface TypeScope {
  readonly file: string;
  readonly declarations: ReadonlyMap<string, TypeDeclaration>;
  readonly opaque: ReadonlyMap<string, ts.Declaration>;
  readonly imports: ReadonlyMap<string, TypeBinding>;
  readonly exports: ReadonlyMap<string, TypeBinding>;
  readonly starExports: readonly TypeBinding[];
}

function typeScope(source: ts.SourceFile): TypeScope {
  const declarations = new Map<string, TypeDeclaration>();
  const opaque = new Map<string, ts.Declaration>();
  const imports = new Map<string, TypeBinding>();
  const exports = new Map<string, TypeBinding>();
  const starExports: TypeBinding[] = [];
  for (const statement of source.statements) {
    if (ts.isTypeAliasDeclaration(statement) || ts.isInterfaceDeclaration(statement)) {
      if (!declarations.has(statement.name.text)) declarations.set(statement.name.text, statement);
      if (statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.DefaultKeyword))
        exports.set("default", { name: statement.name.text, node: statement });
    } else if (
      ts.isClassDeclaration(statement) ||
      ts.isFunctionDeclaration(statement) ||
      ts.isEnumDeclaration(statement) ||
      ts.isModuleDeclaration(statement)
    ) {
      if (statement.name) opaque.set(statement.name.text, statement);
      if (statement.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.DefaultKeyword)) {
        opaque.set("default", statement);
        exports.set("default", { name: statement.name?.text ?? "default", node: statement });
      }
    } else if (ts.isVariableStatement(statement)) {
      const names = (name: ts.BindingName, declaration: ts.Declaration): void => {
        if (ts.isIdentifier(name)) opaque.set(name.text, declaration);
        else
          for (const element of name.elements)
            if (ts.isBindingElement(element)) names(element.name, element);
      };
      for (const declaration of statement.declarationList.declarations)
        names(declaration.name, declaration);
    } else if (ts.isImportDeclaration(statement) && ts.isStringLiteral(statement.moduleSpecifier)) {
      const specifier = statement.moduleSpecifier.text;
      const clause = statement.importClause;
      if (clause?.name)
        imports.set(clause.name.text, {
          specifier,
          name: specifier === "react" ? "*" : "default",
          node: statement,
        });
      const bindings = clause?.namedBindings;
      if (bindings && ts.isNamespaceImport(bindings))
        imports.set(bindings.name.text, { specifier, name: "*", node: statement });
      if (bindings && ts.isNamedImports(bindings))
        for (const element of bindings.elements)
          imports.set(element.name.text, {
            specifier,
            name: (element.propertyName ?? element.name).text,
            node: statement,
          });
    } else if (ts.isExportDeclaration(statement)) {
      const specifier =
        statement.moduleSpecifier && ts.isStringLiteral(statement.moduleSpecifier)
          ? statement.moduleSpecifier.text
          : undefined;
      const clause = statement.exportClause;
      if (!clause && specifier !== undefined)
        starExports.push({ specifier, name: "*", node: statement });
      if (clause && ts.isNamespaceExport(clause))
        exports.set(clause.name.text, { specifier, name: "*", node: statement });
      if (clause && ts.isNamedExports(clause))
        for (const element of clause.elements)
          exports.set(element.name.text, {
            specifier,
            name: (element.propertyName ?? element.name).text,
            node: statement,
          });
    } else if (ts.isExportAssignment(statement) && ts.isIdentifier(statement.expression)) {
      exports.set("default", { name: statement.expression.text, node: statement });
    }
  }
  return { file: source.fileName, declarations, opaque, imports, exports, starExports };
}

/** A type name as its parts: `React.JSX.Element` is `React`, `JSX`, `Element`. */
function nameParts(node: ts.Node): string[] | undefined {
  if (ts.isIdentifier(node)) return [node.text];
  if (ts.isQualifiedName(node)) {
    const left = nameParts(node.left);
    return left && [...left, node.right.text];
  }
  if (ts.isPropertyAccessExpression(node)) {
    const left = nameParts(node.expression);
    return left && [...left, node.name.text];
  }
  return undefined;
}

/** Physical paths make a workspace symlink and a scanned declaration share one identity. */
function physical(path: string): string {
  return normalized(realpathSync(path));
}

function pathPattern(pattern: string, name: string): boolean {
  const star = pattern.indexOf("*");
  return star === -1
    ? pattern === name
    : name.startsWith(pattern.slice(0, star)) && name.endsWith(pattern.slice(star + 1));
}

/**
 * Follows project declarations with TypeScript's module resolver, not a Program or checker.
 * React exports are terminals. Other third-party types are opaque terminals: their generic
 * arguments are still inspected, but their dependency declarations are not project source.
 * An unread required project binding records a failing `free` diagnostic, never a safe answer.
 * Its import/re-export location and `what` identify the binding; it contributes to `counts.free`
 * so the existing lint, JSON and command callers fail without a separate diagnostic channel.
 */
function freeTypeResolver(
  designSource: string,
  report: (node: ts.Node, what: string) => void,
  counted: (file: string) => boolean
) {
  const scopes = new Map<string, TypeScope>();
  const answers = new Map<string, boolean>();
  const checkedProps = new Set<string>();
  const configurations = new Map<string, string | undefined>();
  const settings = new Map<
    string,
    { readonly options: ts.CompilerOptions; readonly cache: ts.ModuleResolutionCache }
  >();
  const workspaces = new Map<string, ReadonlyMap<string, string>>();
  const modules = new Map<string, string | null | undefined>();
  const defaults: ts.CompilerOptions = {
    module: ts.ModuleKind.ESNext,
    moduleResolution: ts.ModuleResolutionKind.Bundler,
    jsx: ts.JsxEmit.ReactJSX,
  };
  const settingsAt = (file: string) => {
    const directory = dirname(file);
    if (!configurations.has(directory))
      configurations.set(directory, ts.findConfigFile(directory, ts.sys.fileExists));
    const config = configurations.get(directory);
    const key = config ?? "";
    let setting = settings.get(key);
    if (setting === undefined) {
      const parsed =
        config === undefined
          ? undefined
          : ts.getParsedCommandLineOfConfigFile(
              config,
              {},
              {
                ...ts.sys,
                // Only resolution options are needed; do not enumerate a compiler program.
                readDirectory: () => [],
                onUnRecoverableConfigFileDiagnostic: (diagnostic) => {
                  throw new Error(
                    `${config}: ${ts.flattenDiagnosticMessageText(diagnostic.messageText, "\n")}`
                  );
                },
              }
            );
      const options = { ...defaults, ...parsed?.options };
      setting = {
        options,
        cache: ts.createModuleResolutionCache(directory, (name) => name, options),
      };
      settings.set(key, setting);
    }
    return setting;
  };
  const workspaceAt = (directory: string): ReadonlyMap<string, string> => {
    const known = workspaces.get(directory);
    if (known) return known;
    const manifest = ts.sys.readFile(join(directory, "package.json"));
    const workspace = manifest === undefined ? undefined : JSON.parse(manifest).workspaces;
    const entries: unknown = Array.isArray(workspace) ? workspace : workspace?.packages;
    let packages: ReadonlyMap<string, string>;
    if (Array.isArray(entries)) {
      const found = new Map<string, string>();
      const includes = entries
        .filter((entry): entry is string => typeof entry === "string")
        .map((entry) => `${entry}/package.json`);
      for (const file of includes.length
        ? ts.sys.readDirectory(directory, [".json"], ["node_modules"], includes)
        : []) {
        const text = ts.sys.readFile(file);
        const name: unknown = text === undefined ? undefined : JSON.parse(text).name;
        if (typeof name === "string") found.set(name, dirname(file));
      }
      packages = found;
    } else {
      const parent = dirname(directory);
      packages = parent === directory ? new Map() : workspaceAt(parent);
    }
    workspaces.set(directory, packages);
    return packages;
  };
  const unread = (binding: TypeBinding): undefined => {
    report(
      binding.node,
      `unread required project declaration ${binding.name} from ${JSON.stringify(binding.specifier)}`
    );
    return undefined;
  };
  /** null is an external dependency; undefined is a project module that could not be read. */
  const moduleFile = (from: string, binding: TypeBinding): string | null | undefined => {
    const specifier = binding.specifier;
    if (specifier === undefined) return undefined;
    const key = `${from}#${specifier}`;
    if (modules.has(key)) {
      const file = modules.get(key);
      return file === undefined ? unread(binding) : file;
    }
    const { options, cache } = settingsAt(from);
    const design = DESIGN_MODULE.test(specifier);
    const resolveFrom = design ? join(designSource, "index.ts") : from;
    const resolveName = design
      ? specifier === "@legion/design"
        ? "./index"
        : `./${specifier.slice("@legion/design/".length)}`
      : specifier;
    let resolved = ts.resolveModuleName(
      resolveName,
      resolveFrom,
      options,
      ts.sys,
      cache
    ).resolvedModule;
    const packageName = specifier.startsWith("@")
      ? specifier.split("/").slice(0, 2).join("/")
      : specifier.split("/")[0];
    const workspace = resolved ? undefined : workspaceAt(dirname(from)).get(packageName);
    if (workspace) {
      // Self-name resolution reads a workspace's own exports even in an uninstalled checkout.
      const own = join(workspace, "index.ts");
      const setting = settingsAt(own);
      resolved = ts.resolveModuleName(
        specifier,
        own,
        setting.options,
        ts.sys,
        setting.cache
      ).resolvedModule;
    }
    if (resolved) {
      const file = physical(resolved.resolvedFileName);
      const result = file.includes("/node_modules/") ? null : file;
      modules.set(key, result);
      return result;
    }
    const required =
      design ||
      specifier.startsWith(".") ||
      isAbsolute(specifier) ||
      workspace !== undefined ||
      Object.keys(options.paths ?? {}).some((pattern) => pathPattern(pattern, specifier));
    if (!required) {
      modules.set(key, null);
      return null;
    }
    modules.set(key, undefined);
    return unread(binding);
  };
  const scopeAt = (file: string): TypeScope => {
    file = physical(file);
    let scope = scopes.get(file);
    if (scope === undefined) {
      const text = readFileSync(file, "utf8");
      scope = typeScope(ts.createSourceFile(file, text, ts.ScriptTarget.Latest, true));
      scopes.set(file, scope);
    }
    return scope;
  };
  type Found =
    | {
        readonly kind: "declaration";
        readonly scope: TypeScope;
        readonly declaration: TypeDeclaration;
      }
    | { readonly kind: "react"; readonly name: string }
    | { readonly kind: "module"; readonly file: string; readonly binding: TypeBinding }
    | { readonly kind: "opaque" };
  const opaque: Found = { kind: "opaque" };
  const bindingAt = (
    scope: TypeScope,
    binding: TypeBinding,
    visiting: Set<string>
  ): Found | undefined => {
    if (binding.specifier === undefined) return local(scope, binding.name, visiting);
    if (binding.specifier === "react") return { kind: "react", name: binding.name };
    const file = moduleFile(scope.file, binding);
    if (file === null) return opaque;
    if (file === undefined) return opaque; // The failed binding already has its diagnostic.
    if (binding.name === "*") return { kind: "module", file, binding };
    const found = exported(file, binding.name, visiting);
    if (found) return found;
    unread(binding);
    return opaque;
  };
  const exported = (file: string, name: string, visiting: Set<string>): Found | undefined => {
    const key = `${file}#export:${name}`;
    if (visiting.has(key)) return undefined;
    visiting.add(key);
    const scope = scopeAt(file);
    const named = scope.exports.get(name);
    let found = named ? bindingAt(scope, named, visiting) : local(scope, name, visiting);
    if (!found && !named) {
      for (const binding of scope.starExports) {
        if (binding.specifier === "react") {
          found = freeTypes.has(name) ? { kind: "react", name } : (found ?? opaque);
        } else {
          const target = moduleFile(file, binding);
          if (target === null) found ??= opaque;
          else if (target !== undefined) {
            const candidate = exported(target, name, visiting);
            if (candidate) found = candidate;
          }
        }
        if (found && found.kind !== "opaque") break;
      }
    }
    visiting.delete(key);
    return found;
  };
  const local = (scope: TypeScope, name: string, visiting: Set<string>): Found | undefined => {
    const declaration = scope.declarations.get(name);
    if (declaration) return { kind: "declaration", scope, declaration };
    if (scope.opaque.has(name)) return opaque;
    const binding = scope.imports.get(name);
    return binding ? bindingAt(scope, binding, visiting) : undefined;
  };
  /** The member `member` of what a name's earlier parts found: a module's export, a React export's
   *  member, or nothing a type of the project can name. */
  const memberOf = (found: Found | undefined, member: string): Found | undefined => {
    if (found?.kind === "module")
      return exported(found.file, member, new Set()) ?? unread({ ...found.binding, name: member });
    if (found?.kind === "react")
      return { kind: "react", name: found.name === "*" ? member : `${found.name}.${member}` };
    return found?.kind === "opaque" ? found : undefined;
  };
  const named = (parts: readonly string[], scope: TypeScope): Found | undefined => {
    const [head, ...rest] = parts;
    let found = local(scope, head, new Set());
    for (const member of rest) found = memberOf(found, member);
    return found;
  };
  /** Do not cache a negative answer if a recursion cut could have changed it. */
  let cuts = 0;
  const freeDeclaration = (
    scope: TypeScope,
    declaration: TypeDeclaration,
    visiting: Set<string>
  ): boolean => {
    const key = `${scope.file}#${declaration.name.text}`;
    const known = answers.get(key);
    if (known !== undefined) return known;
    if (visiting.has(key)) {
      cuts++;
      return false;
    }
    visiting.add(key);
    const cutsBefore = cuts;
    let answer: boolean;
    if (ts.isTypeAliasDeclaration(declaration)) {
      answer = freeIn(declaration.type, scope, visiting);
    } else {
      answer = signaturesFree(declaration.members, scope, visiting);
      for (const clause of declaration.heritageClauses ?? []) {
        for (const heritage of clause.types) {
          const argumentsFree = freeAny(heritage.typeArguments ?? [], scope, visiting);
          const nameFree = freeNamed(nameParts(heritage.expression), scope, visiting);
          answer = argumentsFree || nameFree || answer;
        }
      }
    }
    visiting.delete(key);
    if (answer || cuts === cutsBefore) answers.set(key, answer);
    return answer;
  };
  /** What an object's members hold: a property's, an index signature's and a getter's value, and a
   *  method's, call's or construct's result. A setter's value and every parameter are inputs, not
   *  what the member draws. No member name is exempt here: `children` is exempt only as a
   *  component's own prop (`props`), so a `children` inside another prop's object still counts.
   *  Every member is read, also after a renderer, so a required import later still reports. */
  const signaturesFree = (
    members: ts.NodeArray<ts.TypeElement>,
    scope: TypeScope,
    visiting: Set<string>
  ): boolean => {
    let free = false;
    for (const member of members) {
      if (
        (ts.isPropertySignature(member) ||
          ts.isIndexSignatureDeclaration(member) ||
          ts.isGetAccessorDeclaration(member) ||
          ts.isMethodSignature(member) ||
          ts.isCallSignatureDeclaration(member) ||
          ts.isConstructSignatureDeclaration(member)) &&
        member.type !== undefined
      )
        free = freeIn(member.type, scope, visiting) || free;
    }
    return free;
  };
  const freeNamed = (
    parts: readonly string[] | undefined,
    scope: TypeScope,
    visiting: Set<string>
  ): boolean => {
    if (!parts?.length) return false;
    const found = named(parts, scope);
    if (found?.kind === "declaration")
      return freeDeclaration(found.scope, found.declaration, visiting);
    if (found?.kind === "react") return freeTypes.has(found.name);
    const head = parts[0];
    if (scope.declarations.has(head) || scope.opaque.has(head) || scope.imports.has(head))
      return false;
    return freeTypes.has((head === "React" ? parts.slice(1) : parts).join("."));
  };
  /** `import("react").ReactNode` names its module inline: the module is read as a namespace
   *  import would be, so React's exports and the project's declarations answer as they do by name. */
  const freeImported = (
    type: ts.ImportTypeNode,
    scope: TypeScope,
    visiting: Set<string>
  ): boolean => {
    const { argument, qualifier } = type;
    if (type.isTypeOf || qualifier === undefined) return false;
    if (!ts.isLiteralTypeNode(argument) || !ts.isStringLiteral(argument.literal)) return false;
    const binding = { name: "*", node: type, specifier: argument.literal.text };
    let found = bindingAt(scope, binding, new Set());
    for (const member of nameParts(qualifier) ?? []) found = memberOf(found, member);
    if (found?.kind === "declaration")
      return freeDeclaration(found.scope, found.declaration, visiting);
    return found?.kind === "react" && freeTypes.has(found.name);
  };
  /** Inspect every branch, including one after a renderer, so required imports cannot disappear. */
  const freeAny = (
    types: readonly ts.TypeNode[],
    scope: TypeScope,
    visiting: Set<string>
  ): boolean => {
    let free = false;
    for (const type of types) free = freeIn(type, scope, visiting) || free;
    return free;
  };
  const freeIn = (type: ts.TypeNode, scope: TypeScope, visiting: Set<string>): boolean => {
    if (
      ts.isParenthesizedTypeNode(type) ||
      ts.isTypeOperatorNode(type) ||
      ts.isOptionalTypeNode(type) ||
      ts.isRestTypeNode(type) ||
      ts.isNamedTupleMember(type)
    )
      return freeIn(type.type, scope, visiting);
    if (ts.isArrayTypeNode(type)) return freeIn(type.elementType, scope, visiting);
    if (ts.isTupleTypeNode(type)) return freeAny(type.elements, scope, visiting);
    if (ts.isUnionTypeNode(type) || ts.isIntersectionTypeNode(type))
      return freeAny(type.types, scope, visiting);
    if (ts.isFunctionTypeNode(type) || ts.isConstructorTypeNode(type))
      return freeIn(type.type, scope, visiting);
    if (ts.isTypeLiteralNode(type)) return signaturesFree(type.members, scope, visiting);
    if (ts.isImportTypeNode(type)) {
      const argumentsFree = freeAny(type.typeArguments ?? [], scope, visiting);
      return freeImported(type, scope, visiting) || argumentsFree;
    }
    if (!ts.isTypeReferenceNode(type)) return false;
    const argumentsFree = freeAny(type.typeArguments ?? [], scope, visiting);
    const nameFree = freeNamed(nameParts(type.typeName), scope, visiting);
    return argumentsFree || nameFree;
  };
  const props = (container: PropsContainer, scope: TypeScope): void => {
    const key = `${scope.file}:${container.pos}:${container.kind}`;
    if (checkedProps.has(key)) return;
    checkedProps.add(key);
    if (!counted(scope.file)) return;
    const visit = (node: ts.Node): void => {
      // Callback argument object types are not props of the enclosing component.
      if (ts.isParameter(node)) return;
      if (
        (ts.isPropertySignature(node) || ts.isMethodSignature(node)) &&
        node.type &&
        propertyName(node.name) !== "children" &&
        freeIn(node.type, scope, new Set())
      )
        report(node, `free-element prop ${propertyName(node.name) ?? node.name.getText()}`);
      ts.forEachChild(node, visit);
    };
    visit(container);
    const follow = (type: ts.TypeNode): void => {
      if (ts.isParenthesizedTypeNode(type)) follow(type.type);
      else if (ts.isIntersectionTypeNode(type) || ts.isUnionTypeNode(type))
        for (const member of type.types) follow(member);
      else if (ts.isTypeReferenceNode(type)) followName(nameParts(type.typeName));
    };
    const followName = (parts: readonly string[] | undefined): void => {
      const found = parts && named(parts, scope);
      if (found?.kind === "declaration") props(found.declaration, found.scope);
    };
    if (ts.isInterfaceDeclaration(container)) {
      for (const clause of container.heritageClauses ?? [])
        for (const heritage of clause.types) followName(nameParts(heritage.expression));
    } else follow(ts.isTypeAliasDeclaration(container) ? container.type : container);
  };
  const valueExpression = (
    scope: TypeScope,
    expression: ts.Expression,
    members: readonly string[],
    visiting: Set<string>
  ): ValueOrigin | undefined => {
    const value = unwrapped(expression);
    const parts = nameParts(value);
    if (parts) return valueIn(scope, [...parts, ...members], visiting);
    if (ts.isElementAccessExpression(value)) {
      const key = stringBranches(value.argumentExpression);
      if (key.length === 1)
        return valueExpression(scope, value.expression, [...key, ...members], visiting);
    }
    if (ts.isObjectLiteralExpression(value) && members.length > 0) {
      const [head, ...rest] = members;
      const property = value.properties.find(
        (entry) =>
          (ts.isPropertyAssignment(entry) || ts.isShorthandPropertyAssignment(entry)) &&
          propertyName(entry.name) === head
      );
      const nested =
        property &&
        (ts.isPropertyAssignment(property)
          ? property.initializer
          : ts.isShorthandPropertyAssignment(property)
            ? property.name
            : undefined);
      const found = nested && valueExpression(scope, nested, rest, visiting);
      if (found) return { ...found, registry: true };
    }
    return undefined;
  };
  const importedValue = (
    scope: TypeScope,
    binding: TypeBinding,
    members: readonly string[],
    visiting: Set<string>
  ): ValueOrigin | undefined => {
    const names = binding.name === "*" ? members : [binding.name, ...members];
    if (binding.specifier === undefined) return valueIn(scope, names, visiting);
    if (DESIGN_MODULE.test(binding.specifier) || binding.specifier === "react") {
      return { specifier: binding.specifier, name: names.join(".") };
    }
    const file = moduleFile(scope.file, binding);
    return file == null ? undefined : valueIn(scopeAt(file), names, visiting);
  };
  const valueIn = (
    scope: TypeScope,
    parts: readonly string[],
    visiting: Set<string>
  ): ValueOrigin | undefined => {
    const [head, ...members] = parts;
    if (head === undefined) return undefined;
    const key = `${scope.file}#value:${parts.join(".")}`;
    if (visiting.has(key)) return undefined;
    visiting.add(key);
    try {
      const imported = scope.imports.get(head);
      if (imported) return importedValue(scope, imported, members, visiting);
      const declaration = scope.opaque.get(head);
      if (declaration) {
        if (ts.isVariableDeclaration(declaration) && declaration.initializer) {
          return valueExpression(scope, declaration.initializer, members, visiting);
        }
        return undefined;
      }
      const exported = scope.exports.get(head);
      if (exported) return importedValue(scope, exported, members, visiting);
      for (const star of scope.starExports) {
        const found = importedValue(scope, star, parts, visiting);
        if (found) return found;
      }
      return undefined;
    } finally {
      visiting.delete(key);
    }
  };
  return (source: ts.SourceFile) => {
    const scope = typeScope(source);
    return {
      props: (container: PropsContainer): void => props(container, scope),
      value: (_source: ts.SourceFile, parts: readonly string[], _at: ts.Node) =>
        valueIn(scope, parts, new Set()),
    };
  };
}

const SAFE_STYLE_VALUE = /^(?:0(?:px)?|auto|none|inherit|transparent|currentColor)$/i;

function disallowedStyle(expression: ts.Expression): boolean {
  expression = unwrapped(expression);
  if (ts.isStringLiteralLike(expression)) {
    const value = expression.text.trim();
    return !SAFE_STYLE_VALUE.test(value) && !allowedCssValue(value);
  }
  if (ts.isNumericLiteral(expression)) return Number(expression.text) !== 0;
  if (ts.isPrefixUnaryExpression(expression) && ts.isNumericLiteral(expression.operand))
    return Number(expression.operand.text) !== 0;
  if (ts.isConditionalExpression(expression))
    return disallowedStyle(expression.whenTrue) || disallowedStyle(expression.whenFalse);
  if (ts.isBinaryExpression(expression))
    return disallowedStyle(expression.left) || disallowedStyle(expression.right);
  if (ts.isTemplateExpression(expression)) {
    return (
      expression.head.text !== "" ||
      expression.templateSpans.some(
        (span, index) =>
          disallowedStyle(span.expression) ||
          !(
            index === expression.templateSpans.length - 1
              ? /^(?:px|rem|em|%|vh|vw|dvh|dvw)?$/
              : /^$/
          ).test(span.literal.text)
      )
    );
  }
  return false;
}

/** The one variable an arbitrary value names, `[var(--x)]` or `(--x)`, in its first or second group. */
const VARIABLE_VALUE = /^(?:\[var\((--[\w-]+)\)\]|\((--[\w-]+)\))$/;

function classProblem(token: string, colors: ReadonlySet<string>): string | undefined {
  const utility = variantsOf(token).utility.replace(/^!/, "").replace(/!$/, "");
  if (
    /\[[^\]]*(?:-?\d*\.?\d+(?:px|rem|em)\b|#|rgb\(|hsl\(|oklch\(|oklab\(|color:)[^\]]*\]/i.test(
      utility
    )
  )
    return `arbitrary value ${token}`;
  const positive = utility.replace(/^-/, "");
  const spacing =
    /^(?:p[xytrblse]?|m[xytrblse]?|gap(?:-[xy])?|space-[xy]|inset(?:-[xy])?|top|right|bottom|left|start|end)-(.+)$/.exec(
      positive
    );
  if (
    spacing &&
    !spacing[1].startsWith("[") &&
    !spacing[1].startsWith("(") &&
    !spacingSteps.has(spacing[1]) &&
    spacing[1] !== "auto" &&
    spacing[1] !== "px"
  )
    return `off-scale spacing ${token}`;
  if (textStyles.has(utility)) return undefined;
  // A bracketed text value is a size unless it names a colour variable, which the colour check reads.
  if (
    /^text-(?:xs|sm|base|lg|xl|[2-9]xl)(?:\/.*)?$/.test(utility) ||
    (/^text-[[(]/.test(utility) && !/^text-(?:\[var\(--color-|\(--color-)/.test(utility))
  )
    return `unnamed text size ${token}`;
  if (utility.startsWith("leading-")) return `raw line height ${token}`;
  if (/^rounded(?:-|$)/.test(utility) && !radii.has(utility)) return `unnamed radius ${token}`;
  if (positive.startsWith("z-") && !layers.has(utility)) {
    const variable = utility.startsWith("z-") ? VARIABLE_VALUE.exec(utility.slice(2)) : null;
    return variable && layerVariables.has(variable[1] ?? variable[2])
      ? undefined
      : `off-layer z-index ${token}`;
  }
  const color =
    /^(text|bg|border(?:-[trblxyse])?|ring|fill|stroke|outline|accent|caret|decoration)-(.+)$/.exec(
      utility
    );
  if (!color) return undefined;
  const [, prefix, raw] = color;
  const slash = alphaSlash(raw);
  const name = slash === -1 ? raw : raw.slice(0, slash);
  if (
    prefix === "text" &&
    /^(?:left|center|right|justify|start|end|wrap|nowrap|ellipsis|clip|balance|pretty)$/.test(name)
  )
    return undefined;
  if (
    prefix === "bg" &&
    /^(?:none|clip-.+|origin-.+|cover|contain|center|top|bottom|left|right|(?:no-)?repeat(?:-.+)?|fixed|local|scroll|gradient-.+|linear-.+|radial(?:-.+)?|conic(?:-.+)?)$/.test(
      name
    )
  )
    return undefined;
  if (
    prefix.startsWith("border") &&
    /^(?:\d+(?:\.\d+)?|t|b|l|r|x|y|s|e|solid|dashed|dotted|double|hidden|none|collapse|separate)$/.test(
      name
    )
  )
    return undefined;
  if (prefix === "ring" && /^(?:\d+|inset|offset-.+)$/.test(name)) return undefined;
  if (prefix === "fill" && name === "none") return undefined;
  if (prefix === "stroke" && /^(?:none|\d+(?:\.\d+)?)$/.test(name)) return undefined;
  if (
    prefix === "outline" &&
    /^(?:\d+|none|hidden|solid|dashed|dotted|double|offset-.+)$/.test(name)
  )
    return undefined;
  if ((prefix === "accent" || prefix === "caret") && name === "auto") return undefined;
  if (
    prefix === "decoration" &&
    /^(?:auto|from-font|clone|slice|solid|dashed|dotted|double|wavy|\d+)$/.test(name)
  )
    return undefined;
  // A variable passes only where it is a colour token the sheet or the app's feature theme declares.
  const variable = VARIABLE_VALUE.exec(name);
  if (variable) {
    const property = variable[1] ?? variable[2];
    return property.startsWith("--color-") && colors.has(property.slice("--color-".length))
      ? undefined
      : `non-sheet color ${token}`;
  }
  if (colors.has(name) || /^(?:transparent|current|inherit)$/.test(name)) return undefined;
  return `non-sheet color ${token}`;
}

function inspectClasses(
  source: ts.SourceFile,
  colors: ReadonlySet<string>,
  record: RecordItem
): void {
  const declarations = new Map<string, ts.Expression>();
  const functions = new Map<string, ts.ConciseBody>();
  const contexts: ts.Expression[] = [];
  const gather = (node: ts.Node): void => {
    if (ts.isVariableDeclaration(node) && ts.isIdentifier(node.name) && node.initializer) {
      declarations.set(node.name.text, node.initializer);
      if (/class(?:es|Names?)?$/i.test(node.name.text)) contexts.push(node.initializer);
    }
    if (ts.isFunctionDeclaration(node) && node.name && node.body) {
      functions.set(node.name.text, node.body);
    }
    if (
      ts.isJsxAttribute(node) &&
      (node.name.getText() === "className" || node.name.getText() === "class")
    ) {
      const value = attributeExpression(node);
      if (value) contexts.push(value);
    }
    if (ts.isCallExpression(node) && /^(?:cn|clsx)$/.test(node.expression.getText()))
      contexts.push(...node.arguments);
    ts.forEachChild(node, gather);
  };
  gather(source);
  const seen = new Set<ts.Node>();
  const checkText = (text: string, node: ts.Node): void => {
    for (const token of text.split(/\s+/).filter(Boolean)) {
      const problem = classProblem(token, colors);
      if (problem) record("value", node, problem);
    }
  };
  const inspectReturns = (body: ts.ConciseBody): void => {
    if (seen.has(body)) return;
    seen.add(body);
    if (!ts.isBlock(body)) {
      inspect(body);
      return;
    }
    const walk = (stmt: ts.Node): void => {
      if (stmt !== body && ts.isFunctionLike(stmt)) return;
      if (ts.isReturnStatement(stmt) && stmt.expression) inspect(stmt.expression);
      ts.forEachChild(stmt, walk);
    };
    walk(body);
  };
  const inspect = (node: ts.Node): void => {
    if (seen.has(node)) return;
    seen.add(node);
    if (ts.isIdentifier(node)) {
      const value = declarations.get(node.text);
      if (value) {
        if (ts.isArrowFunction(value) || ts.isFunctionExpression(value)) {
          inspectReturns(value.body);
        } else {
          inspect(value);
        }
      }
      const fnBody = functions.get(node.text);
      if (fnBody) inspectReturns(fnBody);
    } else if (ts.isStringLiteralLike(node)) {
      checkText(node.text, node);
    } else if (ts.isTemplateExpression(node)) {
      checkText(node.head.text, node.head);
      for (const span of node.templateSpans) {
        inspect(span.expression);
        checkText(span.literal.text, span.literal);
      }
    } else if (ts.isConditionalExpression(node)) {
      inspect(node.whenTrue);
      inspect(node.whenFalse);
    } else if (ts.isBinaryExpression(node)) {
      const operator = node.operatorToken.kind;
      if (operator === ts.SyntaxKind.AmpersandAmpersandToken) {
        inspect(node.right);
      } else if (
        operator === ts.SyntaxKind.BarBarToken ||
        operator === ts.SyntaxKind.QuestionQuestionToken ||
        operator === ts.SyntaxKind.PlusToken
      ) {
        inspect(node.left);
        inspect(node.right);
      }
    } else if (ts.isPropertyAssignment(node)) {
      if (ts.isStringLiteralLike(node.name)) checkText(node.name.text, node.name);
      inspect(node.initializer);
    } else {
      ts.forEachChild(node, inspect);
    }
  };
  for (const context of contexts) inspect(context);
}

function hiddenCreatedInput(call: ts.CallExpression): boolean {
  if (!ts.isVariableDeclaration(call.parent) || !ts.isIdentifier(call.parent.name)) return false;
  const name = call.parent.name.text;
  let block: ts.Node = call.parent;
  while (block.parent && !ts.isBlock(block) && !ts.isSourceFile(block)) block = block.parent;
  let hidden = false;
  const inspect = (node: ts.Node): void => {
    if (node !== block && (ts.isBlock(node) || ts.isFunctionLike(node))) return;
    if (
      ts.isBinaryExpression(node) &&
      node.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
      ts.isPropertyAccessExpression(node.left) &&
      ts.isIdentifier(node.left.expression) &&
      node.left.expression.text === name
    ) {
      if (node.left.name.text === "hidden" && node.right.kind === ts.SyntaxKind.TrueKeyword)
        hidden = true;
      if (node.left.name.text === "type" && stringBranches(node.right).includes("hidden"))
        hidden = true;
    }
    ts.forEachChild(node, inspect);
  };
  inspect(block);
  return hidden;
}

/** Whether `node` renders a `@legion/design` component: the first element it draws, through an
 *  expression, a fragment or a render function, resolves to the package's import. */
function rendersDesign(node: ts.Node, design: DesignName): boolean {
  const opening = ts.isJsxElement(node)
    ? node.openingElement
    : ts.isJsxSelfClosingElement(node)
      ? node
      : undefined;
  if (opening) return design(opening) !== undefined;
  return ts.forEachChild(node, (child) => rendersDesign(child, design)) === true;
}

function assistantControl(
  opening: Opening,
  imports: ReadonlyMap<string, string | undefined>,
  design: DesignName
): boolean {
  const [head, ...members] = opening.tagName.getText().split(".");
  if (!imports.has(head)) return false;
  const imported = imports.get(head);
  const parts = imported === undefined ? members : [imported, ...members];
  if (
    parts.length === 0 ||
    parts.some((part) => UI_ASSISTANT_EXEMPT_CONTROLS.some((exempt) => part.startsWith(exempt)))
  )
    return false;
  if (assistantContainers.has(parts.join("."))) return false;
  const asChild = attribute(opening, "asChild");
  if (
    asChild &&
    attributeExpression(asChild)?.kind !== ts.SyntaxKind.FalseKeyword &&
    ts.isJsxOpeningElement(opening) &&
    opening.parent.children.some((child) => rendersDesign(child, design))
  )
    return false;
  const render = attributeExpression(attribute(opening, "render"));
  return !(render && rendersDesign(render, design));
}

function inspectSource(
  source: ts.SourceFile,
  colors: ReadonlySet<string>,
  record: RecordItem,
  props: (container: PropsContainer) => void,
  onComponent: (
    name: string,
    node: ts.Node,
    header: boolean,
    tooltip: boolean,
    legacyHeader: boolean
  ) => void
): void {
  const design = designImports(source);
  /** Each local name of an `@assistant-ui/react` value import: the export it names, or undefined
   *  for a namespace or default import, whose members are the exports. */
  const assistantImports = new Map<string, string | undefined>();
  const gather = (node: ts.Node): void => {
    if (
      ts.isImportDeclaration(node) &&
      ts.isStringLiteral(node.moduleSpecifier) &&
      node.moduleSpecifier.text === "@assistant-ui/react" &&
      !node.importClause?.isTypeOnly
    ) {
      const clause = node.importClause;
      if (clause?.name) assistantImports.set(clause.name.text, undefined);
      const bindings = clause?.namedBindings;
      if (bindings && ts.isNamespaceImport(bindings))
        assistantImports.set(bindings.name.text, undefined);
      if (bindings && ts.isNamedImports(bindings))
        for (const imported of bindings.elements)
          if (!imported.isTypeOnly)
            assistantImports.set(imported.name.text, (imported.propertyName ?? imported.name).text);
    }
    if (
      componentName(node) &&
      (ts.isFunctionDeclaration(node) || ts.isArrowFunction(node) || ts.isFunctionExpression(node))
    ) {
      for (const parameter of node.parameters) if (parameter.type) props(parameter.type);
    }
    if (
      ts.isVariableDeclaration(node) &&
      ts.isIdentifier(node.name) &&
      /^[A-Z]/.test(node.name.text)
    ) {
      const typeArgs =
        node.type && ts.isTypeReferenceNode(node.type)
          ? node.type.typeArguments
          : node.initializer && ts.isCallExpression(node.initializer)
            ? node.initializer.typeArguments
            : undefined;
      for (const argument of typeArgs ?? []) props(argument);
    }
    if (
      (ts.isInterfaceDeclaration(node) || ts.isTypeAliasDeclaration(node)) &&
      /Props$/.test(node.name.text)
    )
      props(node);
    ts.forEachChild(node, gather);
  };
  gather(source);
  const visit = (node: ts.Node): void => {
    const name = componentName(node);
    if (
      name &&
      (ts.isFunctionDeclaration(node) || ts.isArrowFunction(node) || ts.isFunctionExpression(node))
    ) {
      const { header, tooltip, legacyHeader } = inspectHeader(node, record, design);
      onComponent(name, node, header, tooltip, legacyHeader);
    }
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      if (design(node) === "Tooltip") {
        const caller = helperCaller(node);
        if (caller !== undefined) onComponent(caller.name, caller.at, false, true, false);
      }
      const tag = node.tagName.getText();
      const type = stringBranches(attributeExpression(attribute(node, "type")));
      const hidden =
        tag === "input" && (attribute(node, "hidden") !== undefined || type.includes("hidden"));
      if (controlTags.has(tag) && !hidden) record("control", node, `native <${tag}> control`);
      const roles = stringBranches(attributeExpression(attribute(node, "role"))).filter((role) =>
        controlRoles.has(role)
      );
      if (roles.length)
        record("control", node, `hand-written role ${[...new Set(roles)].join(" / ")}`);
      if (attribute(node, "popover")) record("control", node, "native popover attribute");
      if (/^[a-z]/.test(tag) && !tag.includes(".") && attribute(node, "title"))
        record("control", node, "native title tooltip");
      if (attribute(node, "data-control"))
        record("control", node, "hand-written data-control mark");
      if (attribute(node, "aria-autocomplete"))
        record("control", node, "hand-written list filter (aria-autocomplete)");
      if (
        tag === "input" &&
        !hidden &&
        !type.some((value) =>
          /^(?:button|checkbox|color|file|image|radio|range|reset|submit)$/.test(value)
        ) &&
        attribute(node, "aria-controls")
      )
        record("control", node, "hand-written list filter (aria-controls)");
      if (assistantControl(node, assistantImports, design))
        record("control", node, `assistant-ui primitive <${tag}> without a foundation control`);
      const style = attributeExpression(attribute(node, "style"));
      if (style && ts.isObjectLiteralExpression(unwrapped(style))) {
        const object = unwrapped(style) as ts.ObjectLiteralExpression;
        for (const prop of object.properties) {
          if (
            ts.isPropertyAssignment(prop) &&
            UI_STYLE_PROPERTIES.js.has(propertyName(prop.name) ?? "") &&
            disallowedStyle(prop.initializer)
          )
            record("value", prop, `literal inline style ${propertyName(prop.name)}`);
        }
      }
    }
    if (
      ((ts.isPropertyAccessExpression(node) && node.name.text === "control") ||
        (ts.isElementAccessExpression(node) &&
          node.argumentExpression &&
          stringBranches(node.argumentExpression).includes("control"))) &&
      ((ts.isPropertyAccessExpression(node.expression) &&
        node.expression.name.text === "dataset") ||
        (ts.isIdentifier(node.expression) && node.expression.text === "dataset"))
    )
      record("control", node, "hand-written dataset.control mark");
    if (
      ts.isPropertyAssignment(node) &&
      propertyName(node.name) === "type" &&
      stringBranches(node.initializer).includes("search")
    )
      record("control", node, "hand-written search box type");
    if (ts.isCallExpression(node)) {
      const method = ts.isPropertyAccessExpression(node.expression)
        ? node.expression.name.text
        : ts.isIdentifier(node.expression)
          ? node.expression.text
          : undefined;
      if (method === "createElement" || method === "createElementNS") {
        const tags = stringBranches(node.arguments[method === "createElementNS" ? 1 : 0]);
        for (const tag of tags)
          if (controlTags.has(tag) && !(tag === "input" && hiddenCreatedInput(node)))
            record("control", node, `createElement native ${tag} control`);
      }
      if (method === "setAttribute" && stringBranches(node.arguments[0]).includes("role")) {
        const roles = stringBranches(node.arguments[1]).filter((role) => controlRoles.has(role));
        if (roles.length)
          record("control", node, `setAttribute hand-written role ${roles.join(" / ")}`);
      }
      if (
        (method === "querySelector" || method === "querySelectorAll") &&
        node.arguments.some((argument) =>
          /\b(?:menuitemradio|menuitemcheckbox|radiogroup)\b/.test(argument.getText())
        )
      )
        record("control", node, "hand-written choice menu role selector");
      if (
        method === "getAttribute" &&
        stringBranches(node.arguments[0]).includes("role") &&
        ts.isBinaryExpression(node.parent)
      ) {
        const other = node.parent.left === node ? node.parent.right : node.parent.left;
        if (
          stringBranches(other).some((role) =>
            /^(?:menuitemradio|menuitemcheckbox|radiogroup)$/.test(role)
          )
        )
          record("control", node, "hand-written choice menu role read");
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  inspectClasses(source, colors, record);
}

interface FeatureTheme {
  readonly colors: ReadonlySet<string>;
  /** Each feature block's body in the stylesheet, by offset, end exclusive. */
  readonly bodies: readonly { readonly start: number; readonly end: number }[];
}

/** The app's feature tokens: the `@theme` and `@theme static` blocks that directly follow its
 *  import of `tokens.css`, one after another, with only white space and comments between. */
function featureTheme(css: string): FeatureTheme | undefined {
  const imported = stylesheetImports(css).find(({ specifier }) =>
    /(?:^|\/)tokens\.css$/.test(specifier)
  );
  if (!imported) return undefined;
  const colors = new Set<string>();
  const bodies: { start: number; end: number }[] = [];
  let cursor = imported.end;
  for (const block of topLevelBlocks(css.slice(cursor))) {
    const opening = /^(?:\s|\/\*[\s\S]*?\*\/)*@theme(?:\s+static)?(?:\s|\/\*[\s\S]*?\*\/)*\{/.exec(
      css.slice(cursor)
    );
    if (!opening || !/^@theme(?: static)?$/.test(block.prelude.replace(/\s+/g, " "))) break;
    const start = cursor + opening[0].length;
    bodies.push({ start, end: start + block.body.length });
    for (const { property } of ruleDeclarations(block.body)) {
      if (property.startsWith("--color-")) colors.add(property.slice("--color-".length));
    }
    cursor = start + block.body.length + 1;
  }
  return bodies.length === 0 ? undefined : { colors, bodies };
}

const CSS_KEYWORD =
  /^(?:0(?:px)?|auto|inherit|initial|unset|revert|revert-layer|none|transparent|currentColor)$/i;

/** Whether a CSS value names no literal: each part is a keyword, a CSS variable or browser
 *  environment measurement with a literal-free fallback, or a calculation of those values. */
function allowedCssValue(value: string): boolean {
  const text = value.replace(/\s*!important\s*$/i, "").trim();
  const parts: string[] = [];
  let depth = 0;
  let start = 0;
  for (let at = 0; at <= text.length; at++) {
    const char = text[at];
    if (char === "(") depth++;
    else if (char === ")") depth--;
    else if (depth === 0 && (at === text.length || char === "," || /\s/.test(char))) {
      if (at > start) parts.push(text.slice(start, at));
      start = at + 1;
    }
  }
  return parts.length > 0 && parts.every(allowedCssPart);
}

function allowedCssPart(part: string): boolean {
  if (CSS_KEYWORD.test(part)) return true;
  const reference = /^(?:var\(\s*--[\w-]+|env\(\s*[a-zA-Z][\w-]*)\s*(?:,([\s\S]*))?\)$/.exec(part);
  if (reference) return reference[1] === undefined || allowedCssValue(reference[1]);
  const body = /^(?:calc|min|max|clamp)\(([\s\S]*)\)$/.exec(part)?.[1];
  if (body === undefined || !/(?:var|env)\(/.test(body)) return false;
  let rest = "";
  let from = 0;
  const references = /(?:var|env)\(/g;
  for (let match = references.exec(body); match !== null; match = references.exec(body)) {
    const at = match.index;
    let depth = 0;
    let end = references.lastIndex - 1;
    for (; end < body.length; end++) {
      if (body[end] === "(") depth++;
      else if (body[end] === ")" && --depth === 0) break;
    }
    if (!allowedCssPart(body.slice(at, end + 1))) return false;
    rest += `${body.slice(from, at)} `;
    from = end + 1;
    references.lastIndex = from;
  }
  return /^[\s(),+*/-]*$/.test(
    (rest + body.slice(from)).replace(/\b(?:calc|min|max|clamp)\s*(?=\()/g, "")
  );
}

/** Reports every occurrence, without an application allowlist or a saved count baseline. */
export function runUiCensus(options: UiCensusOptions): UiCensusResult {
  const baseDir = physical(resolve(options.baseDir ?? process.cwd()));
  const designPath = resolve(options.designSourceDir ?? DESIGN_SOURCE);
  const designSource = ts.sys.directoryExists(designPath)
    ? physical(designPath)
    : normalized(designPath);
  const designCss = physical(join(DESIGN_ROOT, "css"));
  const stylesheet = options.stylesheet ? resolve(baseDir, options.stylesheet) : undefined;
  let stylesheetSource: string | undefined;
  if (stylesheet) {
    try {
      stylesheetSource = readFileSync(stylesheet, "utf8");
    } catch (error) {
      if ((error as NodeJS.ErrnoException).code !== "ENOENT") throw error;
    }
  }
  const feature = stylesheetSource === undefined ? undefined : featureTheme(stylesheetSource);
  const colors = new Set<string>([...UI_SHEET_COLOR_ROLES, ...(feature?.colors ?? [])]);
  const counted = (file: string): boolean => {
    const path = normalized(file);
    const inDesign =
      path === designSource ||
      path.startsWith(`${designSource}/`) ||
      path === designCss ||
      path.startsWith(`${designCss}/`);
    return (
      /\.(?:tsx?|css)$/.test(path) &&
      !inDesign &&
      !/\/packages\/design\/css\//.test(path) &&
      !/\.(?:test|spec|e2e|coverage)\./.test(path) &&
      !path.includes("/__tests__/") &&
      !/fixture[^/]*\.tsx?$/.test(basename(path)) &&
      !/\/proof-editor\/(?:.*\/)?tests\//.test(path)
    );
  };
  const files = [...new Set(options.roots.flatMap((root) => filesUnder(resolve(baseDir, root))))]
    .filter(counted)
    .sort();
  const items: UiCensusItem[] = [];
  const seen = new Set<string>();
  const record: RecordItem = (rule, node, what) => {
    const source = node.getSourceFile();
    const file = normalized(relative(baseDir, source.fileName));
    const position = node.getStart(source);
    const key = `${file}:${rule}:${position}:${what}`;
    if (seen.has(key)) return;
    seen.add(key);
    items.push({
      rule,
      file,
      line: source.getLineAndCharacterOfPosition(position).line + 1,
      what,
    });
  };
  const propsIn = freeTypeResolver(
    designSource,
    (node, what) => record("free", node, what),
    counted
  );
  const headers = new Map<string, ComponentRef>();
  const tooltips = new Map<string, ComponentRef>();
  const components: {
    absolute: string;
    file: string;
    component: string;
    line: number;
    header: boolean;
  }[] = [];
  for (const absolute of files) {
    const file = normalized(relative(baseDir, absolute));
    const text =
      absolute === stylesheet && stylesheetSource !== undefined
        ? stylesheetSource
        : readFileSync(absolute, "utf8");
    if (absolute.endsWith(".css")) {
      let css = text;
      if (absolute === stylesheet && feature) {
        for (const { start, end } of feature.bodies) {
          css = css.slice(0, start) + css.slice(start, end).replace(/[^\n]/g, " ") + css.slice(end);
        }
      }
      for (const declaration of declarationsWithTrailingComment(css)) {
        if (
          UI_STYLE_PROPERTIES.css.has(declaration.property) &&
          !allowedCssValue(declaration.value)
        )
          items.push({
            rule: "value",
            file,
            line: declaration.line,
            what: `literal CSS ${declaration.property}: ${declaration.value}`,
          });
      }
      continue;
    }
    const source = ts.createSourceFile(physical(absolute), text, ts.ScriptTarget.Latest, true);
    const declarations = propsIn(source);
    inspectCompoundActions(source, declarations.value, (node, what) =>
      record("control", node, what)
    );
    inspectSource(
      source,
      colors,
      record,
      declarations.props,
      (component, node, header, tooltip, legacy) => {
        const key = `${file}:${component}`;
        const ref = { component, file };
        if (header || legacy) headers.set(key, ref);
        if (tooltip) tooltips.set(key, ref);
        components.push({
          absolute: normalized(absolute),
          file,
          component,
          line: source.getLineAndCharacterOfPosition(node.getStart(source)).line + 1,
          header,
        });
      }
    );
  }
  for (const entry of options.headerCards ?? []) {
    const path = normalized(entry.file);
    const matches = components.filter(
      (component) =>
        component.component === entry.component &&
        (component.absolute === path ||
          component.file === path ||
          (!isAbsolute(path) && component.absolute.endsWith(`/${path}`)))
    );
    if (!matches.some((component) => component.header))
      items.push({
        rule: "control",
        file: matches[0]?.file ?? (isAbsolute(path) ? normalized(relative(baseDir, path)) : path),
        line: matches[0]?.line ?? 1,
        what: `required header ${entry.component} in ${entry.file} renders no CardHeader or Row`,
      });
  }
  items.sort(
    (left, right) =>
      left.file.localeCompare(right.file) ||
      left.line - right.line ||
      left.rule.localeCompare(right.rule) ||
      left.what.localeCompare(right.what)
  );
  const counts = { control: 0, value: 0, free: 0 };
  for (const item of items) counts[item.rule]++;
  return {
    counts,
    items,
    headerComponents: [...headers.values()],
    tooltipComponents: [...tooltips.values()],
  };
}

export function formatLintLines(result: UiCensusResult): string[] {
  return result.items.map(({ file, line, rule, what }) => `${file}:${line} ${rule} ${what}`);
}

export function formatCensusReport(result: UiCensusResult): string {
  const { control, value, free } = result.counts;
  return [
    `UI census: control ${control}; value ${value}; free ${free}`,
    ...formatLintLines(result),
  ].join("\n");
}
