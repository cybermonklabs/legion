import { dirname, join, resolve } from "node:path";
import ts from "typescript";

export const packages = resolve(import.meta.dir, "../../..");
const transportPath = "envoy-client/src/dispatch-http.ts";
const transportAndResolver = [
  transportPath,
  "envoy-client/src/dispatch-commands/document-targets.ts",
];

export const script = /\.(?:[cm]?[jt]s|[jt]sx)$/;
const testFile = /(?:\.(?:test|spec)|[-.]fixtures?)\.(?:[cm]?[jt]s|[jt]sx)$/;
const liveTest = /\.live\.test\.(?:[cm]?[jt]s|[jt]sx)$/;
const standIn = "envoy-client/src/__tests__/as-of-stand-in.ts";

const artifactSegment = /(?:\/artifacts(?=$|[/?#\s])|^artifacts[/?#])/;
const scriptArtifactSegment = /(?:\/artifacts(?=$|[/?#\s"'`])|["'`]artifacts\/)/;
const unknown = "?";

function unwrap(node: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isTypeAssertionExpression(node)
  ) {
    node = node.expression;
  }
  return node;
}

type Value = string | string[] | ts.ObjectLiteralExpression;

// Follow constants and straight-through route factories, not arbitrary function bodies.
function routeValue(
  node: ts.Expression,
  checker: ts.TypeChecker,
  visiting = new Set<ts.Node>()
): Value {
  const value = unwrap(node);
  if (ts.isStringLiteralLike(value)) return value.text;
  if (ts.isObjectLiteralExpression(value)) return value;
  if (ts.isPropertyAccessExpression(value) || ts.isElementAccessExpression(value)) {
    const object = routeValue(value.expression, checker, visiting);
    if (typeof object === "string" || Array.isArray(object)) return unknown;
    const key = ts.isPropertyAccessExpression(value)
      ? value.name.text
      : stringValue(value.argumentExpression, checker, visiting);
    if (key === unknown) return unknown;
    for (let i = object.properties.length - 1; i >= 0; i--) {
      const property = object.properties[i];
      if (property === undefined || ts.isSpreadAssignment(property)) return unknown;
      const name = property.name;
      const propertyKey = ts.isComputedPropertyName(name)
        ? stringValue(name.expression, checker, visiting)
        : ts.isIdentifier(name) || ts.isStringLiteralLike(name) || ts.isNumericLiteral(name)
          ? name.text
          : unknown;
      if (propertyKey === unknown) return unknown;
      if (propertyKey !== key) continue;
      if (!ts.isPropertyAssignment(property) || visiting.has(property)) return unknown;
      visiting.add(property);
      const result = routeValue(property.initializer, checker, visiting);
      visiting.delete(property);
      return result;
    }
    return unknown;
  }
  const reference = ts.isCallExpression(value) ? value.expression : value;
  if (ts.isIdentifier(reference)) {
    const symbol = checker.getSymbolAtLocation(reference);
    const declaration = (
      symbol !== undefined && (symbol.flags & ts.SymbolFlags.Alias) !== 0
        ? checker.getAliasedSymbol(symbol)
        : symbol
    )?.valueDeclaration;
    if (declaration !== undefined && !visiting.has(declaration)) {
      let expression: ts.Expression | undefined;
      if (
        ts.isVariableDeclaration(declaration) &&
        (declaration.parent.flags & ts.NodeFlags.Const) !== 0 &&
        declaration.initializer !== undefined
      ) {
        const initializer = unwrap(declaration.initializer);
        if (reference === value) expression = initializer;
        else if (ts.isArrowFunction(initializer) && !ts.isBlock(initializer.body))
          expression = initializer.body;
      } else if (reference !== value && ts.isFunctionDeclaration(declaration)) {
        const statements = declaration.body?.statements;
        const returned = statements?.length === 1 ? statements[0] : undefined;
        if (returned !== undefined && ts.isReturnStatement(returned))
          expression = returned.expression;
      }
      if (expression !== undefined) {
        visiting.add(declaration);
        const result = routeValue(expression, checker, visiting);
        visiting.delete(declaration);
        return result;
      }
    }
  }
  if (ts.isTemplateExpression(value)) {
    let text = value.head.text;
    for (const span of value.templateSpans) {
      // Once text is prose, a route displayed through a variable is not a new construction.
      text +=
        (/\s/.test(text) ? unknown : stringValue(span.expression, checker, visiting)) +
        span.literal.text;
    }
    return text;
  }
  if (ts.isBinaryExpression(value) && value.operatorToken.kind === ts.SyntaxKind.PlusToken) {
    return stringValue(value.left, checker, visiting) + stringValue(value.right, checker, visiting);
  }
  if (ts.isArrayLiteralExpression(value)) {
    return value.elements.flatMap((element) => {
      if (!ts.isSpreadElement(element)) return [stringValue(element, checker, visiting)];
      const spread = routeValue(element.expression, checker, visiting);
      return Array.isArray(spread) ? spread : [unknown];
    });
  }
  if (
    ts.isCallExpression(value) &&
    ts.isPropertyAccessExpression(value.expression) &&
    value.expression.name.text === "join"
  ) {
    const [separator, ...rest] = value.arguments;
    if (
      separator !== undefined &&
      rest.length === 0 &&
      stringValue(separator, checker, visiting) === "/"
    ) {
      const segments = routeValue(value.expression.expression, checker, visiting);
      if (Array.isArray(segments)) return segments.join("/");
    }
  }
  return unknown;
}

function stringValue(node: ts.Expression, checker: ts.TypeChecker, visiting: Set<ts.Node>): string {
  const value = routeValue(node, checker, visiting);
  return typeof value === "string" ? value : unknown;
}

function decodeRouteLetters(value: string): string {
  // An encoded slash is data in its segment, not a segment boundary.
  return value.replace(/%([0-9a-f]{2})/gi, (escaped, hex: string) => {
    const decoded = String.fromCharCode(Number.parseInt(hex, 16));
    return /[a-z]/i.test(decoded) ? decoded : escaped;
  });
}

function isRoute(value: Value): boolean {
  if (typeof value === "string") return artifactSegment.test(decodeRouteLetters(value));
  return (
    Array.isArray(value) &&
    value.length > 1 &&
    value.some((segment) => decodeRouteLetters(segment) === "artifacts")
  );
}

function lexicalScope(node: ts.Node): string {
  const names: string[] = [];
  for (let parent = node.parent; parent !== undefined; parent = parent.parent) {
    if (
      (ts.isVariableDeclaration(parent) ||
        ts.isFunctionDeclaration(parent) ||
        ts.isClassDeclaration(parent) ||
        ts.isMethodDeclaration(parent) ||
        ts.isPropertyAssignment(parent)) &&
      parent.name !== undefined
    ) {
      names.unshift(parent.name.getText());
    }
  }
  return names.join(".") || "<module>";
}

function compact(node: ts.Node): string {
  return node
    .getText()
    .replace(/\s+/g, " ")
    .replace(/([[(]) | ([\])])/g, "$1$2");
}

function isArgument(node: ts.Node): boolean {
  const parent = node.parent;
  return (
    (ts.isCallExpression(parent) || ts.isNewExpression(parent)) &&
    (parent.arguments?.some((arg) => arg === node) ?? false)
  );
}

// Unit tests can name routes in assertions and mock responses without sending them.
const requestSink =
  /^(?:agentGet|asMachine|asPerson|dispatchRead|fetch|readRoute|recordHttp|request|sendRoute)$/;

function isInlineProgram(node: ts.Expression): boolean {
  const args = node.parent;
  if (!ts.isArrayLiteralExpression(args)) return false;
  const flag = args.elements[args.elements.indexOf(node) - 1];
  return (
    args.elements[0]?.getText() === "process.execPath" &&
    flag !== undefined &&
    ts.isStringLiteralLike(flag) &&
    flag.text === "-e"
  );
}

function unaliasRequestCallee(expression: ts.Expression, checker: ts.TypeChecker): ts.Expression {
  let callee = unwrap(expression);
  let seen: Set<ts.VariableDeclaration> | undefined;
  while (ts.isIdentifier(callee) && !requestSink.test(callee.text)) {
    const declaration = checker.getSymbolAtLocation(callee)?.valueDeclaration;
    if (
      declaration === undefined ||
      !ts.isVariableDeclaration(declaration) ||
      (declaration.parent.flags & ts.NodeFlags.Const) === 0 ||
      declaration.initializer === undefined ||
      seen?.has(declaration)
    ) {
      break;
    }
    seen ??= new Set();
    seen.add(declaration);
    callee = unwrap(declaration.initializer);
  }
  return callee;
}

function isRequestArgument(node: ts.Expression, checker: ts.TypeChecker): boolean {
  const parent = node.parent;
  if (!ts.isCallExpression(parent) || !parent.arguments.some((argument) => argument === node))
    return false;
  const callee = unaliasRequestCallee(parent.expression, checker);
  if (ts.isIdentifier(callee)) return requestSink.test(callee.text);
  if (!ts.isPropertyAccessExpression(callee) && !ts.isElementAccessExpression(callee)) return false;
  const name = ts.isPropertyAccessExpression(callee)
    ? callee.name.text
    : stringValue(callee.argumentExpression, checker, new Set());
  if (!requestSink.test(name)) return false;
  if (name === "readRoute" || name === "sendRoute") {
    const client = checker.getSymbolAtLocation(callee.expression)?.valueDeclaration;
    const initializer =
      client !== undefined && ts.isVariableDeclaration(client) ? client.initializer : undefined;
    if (
      initializer !== undefined &&
      ts.isNewExpression(initializer) &&
      initializer.expression.getText() === "DispatchClient"
    ) {
      const injected = initializer.arguments?.[2];
      const binding =
        injected === undefined
          ? undefined
          : checker.getSymbolAtLocation(injected)?.valueDeclaration;
      if (binding !== undefined && ts.isBindingElement(binding)) {
        const fixture = binding.parent.parent;
        if (
          ts.isVariableDeclaration(fixture) &&
          fixture.initializer !== undefined &&
          ts.isCallExpression(fixture.initializer) &&
          fixture.initializer.expression.getText() === "fakeFetch"
        )
          return false;
      }
    }
  }
  return true;
}

function isRouteReference(node: ts.Expression): boolean {
  const reference = unwrap(node);
  return (
    ts.isIdentifier(reference) ||
    ts.isPropertyAccessExpression(reference) ||
    ts.isElementAccessExpression(reference)
  );
}

function isComposition(node: ts.Node): boolean {
  return (
    ts.isStringLiteralLike(node) ||
    ts.isTemplateExpression(node) ||
    ts.isArrayLiteralExpression(node) ||
    (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.PlusToken) ||
    ts.isCallExpression(node)
  );
}

function site(node: ts.Expression): string {
  const parent = node.parent;
  if (isArgument(node)) return compact(parent);
  if (ts.isArrayLiteralExpression(parent) && parent.elements[1] === node) {
    const method = parent.elements[0];
    if (method !== undefined && ts.isStringLiteralLike(method) && /^[A-Z]+$/.test(method.text))
      return `${method.text} ${ts.isStringLiteralLike(node) ? node.text : compact(node)}`;
  }
  if (ts.isPropertyAssignment(parent) && ts.isObjectLiteralExpression(parent.parent)) {
    const method = parent.parent.properties.find(
      (property): property is ts.PropertyAssignment =>
        ts.isPropertyAssignment(property) && property.name.getText() === "method"
    );
    if (method !== undefined && ts.isStringLiteralLike(method.initializer))
      return `${method.initializer.text} ${ts.isStringLiteralLike(node) ? node.text : compact(node)}`;
    if (isArgument(parent.parent)) return compact(parent.parent.parent);
  }
  return compact(node);
}

export type CatalogueShape = "pattern" | "matcher" | "tuple";

function fixedDescriptor(node: ts.Expression, checker: ts.TypeChecker): CatalogueShape | undefined {
  if (!ts.isStringLiteralLike(node)) return undefined;
  const parent = node.parent;
  let shape: CatalogueShape;
  let table: ts.Node;
  if (
    ts.isPropertyAssignment(parent) &&
    parent.name.getText() === "pattern" &&
    ts.isObjectLiteralExpression(parent.parent)
  ) {
    if (
      !parent.parent.properties.some(
        (property) =>
          ts.isPropertyAssignment(property) &&
          property.name.getText() === "method" &&
          ts.isStringLiteralLike(property.initializer)
      )
    ) {
      return undefined;
    }
    shape = "pattern";
    table = parent.parent.parent;
  } else if (
    ts.isArrayLiteralExpression(parent) &&
    parent.elements[1] === node &&
    ts.isArrayLiteralExpression(parent.parent)
  ) {
    const method = parent.elements[0];
    if (method === undefined || !ts.isStringLiteralLike(method) || !/^[A-Z]+$/.test(method.text))
      return undefined;
    shape = "tuple";
    table = parent.parent;
    const call = table.parent;
    if (ts.isCallExpression(call)) {
      if (
        call.arguments.length !== 1 ||
        call.arguments[0] !== table ||
        !ts.isPropertyAssignment(call.parent) ||
        call.parent.name.getText() !== "match" ||
        !ts.isObjectLiteralExpression(call.parent.parent)
      )
        return undefined;
      const imported = checker.getSymbolAtLocation(call.expression)?.declarations?.[0];
      if (
        imported === undefined ||
        !ts.isImportSpecifier(imported) ||
        (imported.propertyName ?? imported.name).text !== "routes"
      )
        return undefined;
      const declaration = imported.parent.parent.parent;
      if (
        !ts.isImportDeclaration(declaration) ||
        !ts.isStringLiteral(declaration.moduleSpecifier) ||
        declaration.moduleSpecifier.text !== "./dispatch-routes"
      )
        return undefined;
      shape = "matcher";
      table = call.parent.parent.parent;
    }
  } else {
    return undefined;
  }
  if (!ts.isArrayLiteralExpression(table)) return undefined;
  let owner = table.parent;
  while (ts.isExpression(owner) && unwrap(owner) === table) owner = owner.parent;
  return ts.isVariableDeclaration(owner) &&
    (owner.parent.flags & ts.NodeFlags.Const) !== 0 &&
    ts.isSourceFile(owner.parent.parent.parent)
    ? shape
    : undefined;
}

export type Source = { file: string; text: string };
type Occurrence = {
  file: string;
  line: number;
  scope: string;
  site: string;
  shape?: CatalogueShape | undefined;
};

export function routeOccurrences(sources: readonly Source[]): Occurrence[] {
  const files = new Map(
    sources
      .filter(({ file }) => script.test(file))
      .map(({ file, text }) => {
        const absolute = join(packages, file);
        return [
          absolute,
          ts.createSourceFile(absolute, text, ts.ScriptTarget.Latest, true),
        ] as const;
      })
  );
  const options = { noLib: true, noResolve: true, allowJs: true, types: [] };
  const host = ts.createCompilerHost(options);
  host.getSourceFile = (file) => files.get(file);
  // Resolve the shared transport's exports from the scanned source, not an installed bundle.
  const transport = join(packages, transportPath);
  host.resolveModuleNames = (names, from) =>
    names.map((specifier) => {
      const relative = specifier.startsWith(".") ? resolve(dirname(from), specifier) : "";
      if (
        files.has(transport) &&
        (specifier === "@legion/envoy-client/dispatch-http" ||
          relative === transport ||
          `${relative}.ts` === transport ||
          relative.replace(/\.js$/, ".ts") === transport)
      ) {
        return { resolvedFileName: transport, extension: ts.Extension.Ts };
      }
      return undefined;
    });
  const checker = ts.createProgram([...files.keys()], options, host).getTypeChecker();
  const occurrences: Occurrence[] = [];
  for (const { file, text } of sources) {
    if (transportAndResolver.includes(file)) continue;
    const source = files.get(join(packages, file));
    if (source === undefined) {
      for (const [line, textLine] of text.split("\n").entries()) {
        if (
          !/^\s*(?:#|\/\/)/.test(textLine) &&
          scriptArtifactSegment.test(decodeRouteLetters(textLine))
        )
          occurrences.push({ file, line: line + 1, scope: "<line>", site: textLine.trim() });
      }
      continue;
    }
    const requestsOnly = (testFile.test(file) && !liveTest.test(file)) || file === standIn;
    const visit = (node: ts.Node): void => {
      if (
        ts.isExpression(node) &&
        (requestsOnly
          ? isRequestArgument(node, checker) || isInlineProgram(node)
          : isComposition(node) || (isRouteReference(node) && isArgument(node)))
      ) {
        const value = routeValue(node, checker);
        const inlineRoute =
          typeof value === "string" &&
          isInlineProgram(node) &&
          scriptArtifactSegment.test(decodeRouteLetters(value));
        const parent = node.parent;
        const composition = ts.isTemplateSpan(parent) ? parent.parent : parent;
        // Report the complete composition, not also the fragments it consumed.
        if (
          (isRoute(value) || inlineRoute) &&
          (!ts.isExpression(composition) ||
            !isComposition(composition) ||
            ts.isCallExpression(composition) ||
            !isRoute(routeValue(composition, checker)))
        ) {
          const line = source.getLineAndCharacterOfPosition(node.getStart()).line + 1;
          occurrences.push({
            file,
            line,
            scope: lexicalScope(node),
            site: site(node),
            shape: fixedDescriptor(node, checker),
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(source);
  }
  return occurrences;
}
