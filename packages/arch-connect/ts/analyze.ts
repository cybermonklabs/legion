import { existsSync, readdirSync, readFileSync } from "node:fs";
import { basename, join, relative } from "node:path";
import ts from "typescript";
import { inScope } from "./project";
import { settingsRoutes } from "./settings";
import {
  alternatives,
  concatenate,
  Deferred,
  type Environment,
  type Evaluation,
  enclosing,
  encodePathSegment,
  type FunctionBody,
  functionName,
  hasBody,
  hasHole,
  hole,
  type Invocation,
  member,
  options,
  propertyName,
  Resolver,
  refName,
  requestMethod,
  returnExpressions,
  symbolAt,
  texts,
  unknownReason,
  unwrap,
  type Value,
} from "./values";

interface Site {
  file: string;
  line: number;
  col: number;
  symbol: string;
}
interface End extends Site {
  expr: string;
  callers?: Site[];
  callersMore?: number;
}
type Medium = "http" | "websocket" | "nats" | "jetstream" | "nats-kv" | "process" | "stream";
type Role =
  | "call"
  | "publish"
  | "subscribe"
  | "request"
  | "reply"
  | "watch"
  | "read"
  | "write"
  | "send"
  | "receive"
  | "start";
interface Via {
  medium: Medium;
  name: string;
  role: Role;
  how: string;
  store?: string;
  pattern?: true;
  escaped?: false;
  waits?: true;
  group?: string;
  open?: string;
}
export interface Row {
  kind: Medium;
  name: string;
  call: string;
  from: [End];
  to: End[] | { open: string } | { thing: string };
  join: { by: "typescript"; detail: string };
  via: Via[];
}

const dispatchFile = "packages/envoy-client/src/dispatch-http.ts";
const envoyFile = "packages/envoy-client/src/transport.ts";
const daemonFile = "packages/pi-shared/src/daemon-client.ts";
const webAppFolder = "packages/dispatch/web/src/";
const webAppServer =
  "a path without an origin, requested by the Dispatch web app, goes to the dispatch program that serves the app (DISPATCH_WEB_DIST)";
const launcherFile = "packages/envoy-client/src/launcher-client.ts";
const declareModule =
  /(?:\/node_modules\/|@types\/)(?:.*\/)?(?<module>@nats-io\/[^/]+|nats|bun-types|node)\//;

function append<K, V>(index: Map<K, V[]>, key: K, value: V) {
  const entries = index.get(key);
  if (entries === undefined) index.set(key, [value]);
  else entries.push(value);
}

class Analysis {
  readonly checker: ts.TypeChecker;
  readonly calls: Invocation[] = [];
  readonly assignments = new Map<ts.Declaration, ts.Expression[]>();
  readonly implementations = new Map<ts.Declaration, FunctionBody[]>();
  readonly callers = new Map<ts.Declaration, Invocation[]>();
  readonly iterations = new Map<ts.Declaration, ts.ForOfStatement[]>();
  readonly properties = new Map<ts.Declaration, ts.Expression[]>();
  readonly identifiers = new Map<string, ts.Node[]>();
  readonly forwarded = new Set<FunctionBody>();
  readonly resolver: Resolver;

  constructor(
    program: ts.Program,
    readonly root: string
  ) {
    this.checker = program.getTypeChecker();
    this.resolver = new Resolver(
      this.checker,
      (node) => this.location(node),
      this.implementations,
      this.assignments
    );
    const visit = (node: ts.Node) => {
      if (ts.isCallExpression(node) || ts.isNewExpression(node)) this.calls.push(node);
      if (ts.isIdentifier(node) || ts.isPrivateIdentifier(node))
        append(this.identifiers, node.text, node);
      if (ts.isBinaryExpression(node) && node.operatorToken.kind === ts.SyntaxKind.EqualsToken) {
        const declaration = this.declaration(node.left);
        if (declaration) append(this.assignments, declaration, node.right);
      }
      if (ts.isForOfStatement(node) && node.awaitModifier) {
        const source = this.declaration(node.expression);
        if (source) append(this.iterations, source, node);
      }
      if (ts.isObjectLiteralExpression(node))
        this.indexImplementation(node, this.checker.getContextualType(node));
      ts.forEachChild(node, visit);
    };
    for (const entry of program.getSourceFiles()) {
      if (inScope(this.file(entry))) visit(entry);
    }
    for (const call of this.calls) {
      const signature = this.checker.getResolvedSignature(call)?.declaration;
      if (!signature) continue;
      append(this.callers, signature, call);
      for (const target of this.implementations.get(signature) ?? [])
        append(this.callers, target, call);
    }
  }

  indexImplementation(object: ts.ObjectLiteralExpression, type: ts.Type | undefined) {
    if (!type) return;
    for (const prop of object.properties) {
      if (!prop.name) continue;
      const name = propertyName(prop.name);
      if (name === undefined) continue;
      const callable = ts.isPropertyAssignment(prop) ? unwrap(prop.initializer) : prop;
      const alias = ts.isShorthandPropertyAssignment(prop)
        ? this.checker.getShorthandAssignmentValueSymbol(prop)?.valueDeclaration
        : ts.isExpression(callable)
          ? this.declaration(callable)
          : undefined;
      const fn = hasBody(callable)
        ? callable
        : alias && ts.isVariableDeclaration(alias)
          ? alias.initializer
          : alias;
      const property = this.checker.getPropertyOfType(type, name);
      const declaration = property?.valueDeclaration;
      if (!declaration) continue;
      if (
        ts.isPropertyAssignment(prop) &&
        ts.isPropertySignature(declaration) &&
        declaration.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.ReadonlyKeyword)
      ) {
        append(this.properties, declaration, prop.initializer);
      }
      if (!hasBody(fn)) continue;
      for (const signature of this.checker
        .getTypeOfSymbolAtLocation(property, declaration)
        .getCallSignatures()) {
        if (signature.declaration && signature.declaration !== fn)
          append(this.implementations, signature.declaration, fn);
      }
    }
  }

  incoming = (node: ts.Declaration): ts.Expression[] => {
    if (ts.isParameter(node) && hasBody(node.parent) && !node.dotDotDotToken) {
      const index = node.parent.parameters.indexOf(node);
      return this.directCallers(node.parent).flatMap((call) => {
        const argument = call.arguments?.[index];
        return argument && !ts.isSpreadElement(argument) ? [argument] : [];
      });
    }
    return this.properties.get(node) ?? [];
  };

  declaration(expression: ts.Expression): ts.Declaration | undefined {
    expression = unwrap(expression);
    const node = ts.isPropertyAccessExpression(expression) ? expression.name : expression;
    if (
      ts.isElementAccessExpression(expression) &&
      ts.isStringLiteralLike(expression.argumentExpression)
    ) {
      return this.checker.getPropertyOfType(
        this.checker.getTypeAtLocation(expression.expression),
        expression.argumentExpression.text
      )?.valueDeclaration;
    }
    return symbolAt(this.checker, node)?.valueDeclaration;
  }

  file(node: ts.Node): string {
    return relative(this.root, node.getSourceFile().fileName).split("\\").join("/");
  }

  site(node: ts.Node, symbol = functionName(enclosing(node))): Site {
    const file = node.getSourceFile();
    const position = file.getLineAndCharacterOfPosition(node.getStart());
    return { file: this.file(node), line: position.line + 1, col: position.character + 1, symbol };
  }

  location(node: ts.Node): string {
    const { file, line } = this.site(node);
    return `${file}:${line}`;
  }

  end(node: ts.Node, fn = enclosing(node)): End {
    const direct = fn === undefined ? [] : this.directCallers(fn).map((call) => this.site(call));
    return {
      ...this.site(node, functionName(fn)),
      expr: node.getText(),
      ...(direct.length === 0 ? {} : { callers: direct.slice(0, 20) }),
      ...(direct.length > 20 ? { callersMore: direct.length - 20 } : {}),
    };
  }

  directCallers(fn: FunctionBody): Invocation[] {
    const calls = new Set(this.callers.get(fn));
    if (fn.name) {
      const symbols = symbolAt(this.checker, fn.name)?.declarations ?? [];
      for (const declaration of symbols) {
        for (const call of this.callers.get(declaration) ?? []) calls.add(call);
      }
    }
    return [...calls].sort((a, b) => compareSites(this.site(a), this.site(b)));
  }

  callSites(fn: FunctionBody): Invocation[] | undefined {
    const holder =
      ts.isVariableDeclaration(fn.parent) && fn.parent.initializer === fn
        ? fn.parent.name
        : fn.name;
    if (!holder || (!ts.isIdentifier(holder) && !ts.isPrivateIdentifier(holder))) return undefined;
    let instance: ts.Type | undefined;
    if (
      (ts.isMethodDeclaration(fn) || ts.isAccessor(fn)) &&
      !ts.isPrivateIdentifier(holder) &&
      !fn.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.PrivateKeyword)
    ) {
      const owner =
        ts.isClassLike(fn.parent) && fn.parent.name
          ? symbolAt(this.checker, fn.parent.name)
          : undefined;
      if (!owner || fn.modifiers?.some((modifier) => modifier.kind === ts.SyntaxKind.StaticKeyword))
        return undefined;
      instance = this.checker.getDeclaredTypeOfSymbol(owner);
    }
    const symbol = symbolAt(this.checker, holder);
    if (!symbol) return undefined;
    const sites: Invocation[] = [];
    for (const node of this.identifiers.get(holder.text) ?? []) {
      if (node === holder) continue;
      const named = symbolAt(this.checker, node);
      if (named !== symbol && !named?.declarations?.includes(fn)) {
        if (instance && this.readsMember(node, instance)) return undefined;
        continue;
      }
      const parent = node.parent;
      if (ts.isImportSpecifier(parent) || ts.isExportSpecifier(parent)) {
        if (parent.propertyName !== undefined) return undefined;
        continue;
      }
      const head = ts.isPropertyAccessExpression(parent) && parent.name === node ? parent : node;
      const call = head.parent;
      if (!ts.isCallExpression(call) || call.expression !== head) return undefined;
      sites.push(call);
    }
    return sites.sort((a, b) => compareSites(this.site(a), this.site(b)));
  }

  readsMember(node: ts.Node, instance: ts.Type): boolean {
    const parent = node.parent;
    const receiver =
      ts.isPropertyAccessExpression(parent) && parent.name === node
        ? parent.expression
        : ts.isBindingElement(parent) &&
            (parent.propertyName ?? parent.name) === node &&
            ts.isObjectBindingPattern(parent.parent)
          ? parent.parent
          : undefined;
    if (!receiver) return false;
    const type = this.checker.getTypeAtLocation(receiver);
    return this.checker.isTypeAssignableTo(instance, type);
  }

  forwards(fn: FunctionBody, name: "fetch" | "WebSocket", seen: Set<ts.Node>): boolean {
    const [rest, ...others] = fn.parameters;
    if (!rest || others.length || !rest.dotDotDotToken || !ts.isIdentifier(rest.name)) return false;
    const symbol = symbolAt(this.checker, rest.name);
    let found = false;
    const visit = (node: ts.Node) => {
      if (found) return;
      if ((ts.isCallExpression(node) || ts.isNewExpression(node)) && node.arguments?.length === 1) {
        const only = node.arguments[0];
        if (
          ts.isSpreadElement(only) &&
          ts.isIdentifier(only.expression) &&
          symbolAt(this.checker, only.expression) === symbol &&
          this.isBuiltin(node.expression, name, seen)
        ) {
          found = true;
          return;
        }
      }
      ts.forEachChild(node, visit);
    };
    visit(fn.body);
    return found;
  }

  receiverModules(call: Invocation, signature: ts.Declaration | undefined): Set<string> {
    const modules = new Set<string>();
    const head = unwrap(call.expression);
    const addDeclaration = (declaration: ts.Declaration | undefined) => {
      if (!declaration) return;
      const source = declaration.getSourceFile().fileName.split("\\").join("/");
      const name = source.match(declareModule)?.groups?.module;
      if (name) modules.add(name);
    };
    addDeclaration(signature);
    if (ts.isPropertyAccessExpression(head)) {
      const seen = new Set<ts.Type>();
      const addType = (type: ts.Type) => {
        if (seen.has(type)) return;
        seen.add(type);
        addDeclaration(type.getSymbol()?.declarations?.[0]);
        addDeclaration(type.aliasSymbol?.declarations?.[0]);
        for (const base of type.getBaseTypes() ?? []) addType(base);
        if (type.isUnionOrIntersection()) type.types.forEach(addType);
        type.aliasTypeArguments?.forEach(addType);
      };
      addType(this.checker.getTypeAtLocation(head.expression));
    }
    return modules;
  }

  isBuiltin(
    expression: ts.Expression | undefined,
    name: "fetch" | "WebSocket",
    seen = new Set<ts.Node>()
  ): boolean {
    if (!expression) return false;
    expression = unwrap(expression);
    if (seen.has(expression)) return false;
    seen.add(expression);
    if (hasBody(expression)) {
      if (!this.forwards(expression, name, seen)) return false;
      this.forwarded.add(expression);
      return true;
    }
    if (
      ts.isBinaryExpression(expression) &&
      (expression.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
        expression.operatorToken.kind === ts.SyntaxKind.BarBarToken)
    ) {
      return (
        this.isBuiltin(expression.left, name, seen) || this.isBuiltin(expression.right, name, seen)
      );
    }
    const declaration = this.declaration(expression);
    if (
      refName(expression) === name &&
      declaration?.getSourceFile().isDeclarationFile &&
      /(?:lib\.dom|bun-types|undici-types|@types\/node)/.test(declaration.getSourceFile().fileName)
    )
      return true;
    if (!declaration) return false;
    if (
      ts.isVariableDeclaration(declaration) ||
      ts.isPropertyDeclaration(declaration) ||
      ts.isParameter(declaration) ||
      ts.isPropertySignature(declaration)
    ) {
      if (
        declaration.type &&
        ts.isTypeQueryNode(declaration.type) &&
        declaration.type.exprName.getText().split(".").at(-1) === name
      )
        return true;
      if ("initializer" in declaration && this.isBuiltin(declaration.initializer, name, seen))
        return true;
      if (
        ts.isParameter(declaration) &&
        this.incoming(declaration).some((value) => this.isBuiltin(value, name, seen))
      )
        return true;
      return (this.assignments.get(declaration) ?? []).some((write) =>
        this.isBuiltin(write, name, seen)
      );
    }
    if (ts.isPropertyAssignment(declaration))
      return this.isBuiltin(declaration.initializer, name, seen);
    return false;
  }

  forwarding(expression: ts.Expression): boolean {
    expression = unwrap(expression);
    const declaration = this.declaration(expression);
    if (declaration && ts.isParameter(declaration) && hasBody(declaration.parent)) {
      return this.directCallers(declaration.parent).length > 0;
    }
    const record = ts.isPropertyAccessExpression(expression) ? expression.expression : undefined;
    const owner = record && this.declaration(record);
    return (
      owner !== undefined &&
      ts.isParameter(owner) &&
      hasBody(owner.parent) &&
      this.directCallers(owner.parent).length > 0
    );
  }

  handler(call: Invocation): End[] {
    const options = call.arguments?.[1];
    if (options && ts.isObjectLiteralExpression(unwrap(options))) {
      const object = unwrap(options) as ts.ObjectLiteralExpression;
      for (const entry of object.properties) {
        if (entry.name && propertyName(entry.name) === "callback") {
          const callback = ts.isPropertyAssignment(entry) ? unwrap(entry.initializer) : entry;
          const fn = hasBody(callback)
            ? callback
            : ts.isExpression(callback)
              ? this.declaration(callback)
              : undefined;
          if (hasBody(fn)) return [this.end(fn, fn)];
        }
      }
    }
    if (!ts.isVariableDeclaration(call.parent)) return [];
    const declared = call.parent;
    const loops = new Set(this.iterations.get(declared));
    for (const invoke of this.calls) {
      invoke.arguments?.forEach((arg, index) => {
        if (this.declaration(arg) !== declared) return;
        const parameter = this.checker.getResolvedSignature(invoke)?.declaration?.parameters[index];
        if (parameter) for (const loop of this.iterations.get(parameter) ?? []) loops.add(loop);
      });
    }
    return [...loops].map((loop) => this.end(loop));
  }
}

function compareSites(a: Site, b: Site): number {
  return (a.file < b.file ? -1 : a.file > b.file ? 1 : 0) || a.line - b.line || a.col - b.col;
}

interface HttpRule {
  path: number;
  method: number | string;
  store: string;
  group: string;
}
const dispatchRules: Record<string, [number, string | number]> = {
  "#read": [0, "GET"],
  "#roundTrip": [0, "POST"],
  "#upload": [0, "POST"],
  "#form": [0, "POST"],
  "#writingNothing": [0, "POST"],
  "#write": [1, 0],
  "#writeAnswer": [1, 0],
  "#json": [1, 0],
  "#route": [1, 0],
  "#send": [1, 0],
  "#sendWrite": [1, 0],
  readRoute: [0, "GET"],
  sendRoute: [1, 0],
  "#received": [0, "GET"],
};
const listenerRules: Record<string, [number, string | number]> = {
  post: [1, "POST"],
  request: [1, 2],
};
const daemonRules: Record<string, [number, string | number]> = {
  read: [1, 0],
  call: [1, 0],
  post: [0, "POST"],
  acknowledge: [0, "POST"],
};

function httpHelper(file: string, name: string): HttpRule | undefined {
  const [store, group, entries] =
    file === dispatchFile
      ? (["dispatch", "DispatchClient", dispatchRules] as const)
      : file === envoyFile
        ? (["listener", "createEnvoyClient", listenerRules] as const)
        : file === daemonFile
          ? (["daemon", "createLegionDaemonClient", daemonRules] as const)
          : [];
  const entry = entries?.[name];
  if (entry && store && group) return { path: entry[0], method: entry[1], store, group };
  return undefined;
}

function pathOnly(value: string): string {
  return value
    .replace(/^(?:https?|wss?):\/\/[^/?#]+/i, "")
    .replace(/^[\u0000\u0001](?=\/)/, "")
    .split(/[?#]/)[0];
}

function routePath(value: string): string | undefined {
  const path = pathOnly(value);
  if (!path.startsWith("/")) return undefined;
  if (
    path !== "/" &&
    !path.split("/").some((part) => part !== "" && !hasHole(part) && !/^\{[^}]+\}$/.test(part))
  )
    return undefined;
  return path
    .split("/")
    .map((segment) => (hasHole(segment) || /\{[^}]+\}/.test(segment) ? "{x}" : segment))
    .join("/");
}

function httpPaths(value: Value): Map<string, boolean> {
  const routes = new Map<string, boolean>();
  for (const text of texts(value)) {
    const route = routePath(text);
    if (route) routes.set(route, routes.get(route) === true || pathOnly(text).includes(hole));
  }
  return routes;
}

function subject(value: string): { name: string; notes: string[] } | undefined {
  const parts = value.split(".");
  if (!parts.some((part) => part !== "" && part !== "*" && part !== ">" && !hasHole(part)))
    return undefined;
  if (parts.some((part) => part === "")) return undefined;
  const notes: string[] = [];
  const name = parts
    .map((part, index) => {
      if (!hasHole(part)) return part;
      const shown = JSON.stringify(part.replace(/[\u0000\u0001]/g, "{value}"));
      if (index === parts.length - 1) {
        notes.push(
          `value is not proved to hold no dot, so from the token ${shown} on the subject is one or more tokens (>)`
        );
        return ">";
      }
      notes.push(
        `value is taken as one token (*): the code puts it in the token ${shown}, and does not prove that it holds no dot`
      );
      return "*";
    })
    .join(".");
  return { name, notes };
}

function routeValue(value: Value, encodeArray = false): Value {
  return alternatives(
    options(value).map((path) => {
      if (!Array.isArray(path)) return path;
      return path.reduce<Value>((joined, segment) => {
        const value = encodeArray ? alternatives(texts(segment).map(encodePathSegment)) : segment;
        return concatenate(concatenate(joined, "/"), value);
      }, "");
    })
  );
}

interface ContractRoute {
  group: string;
  source: string;
}
function dispatchContracts(root: string): Map<string, ContractRoute> {
  const routes = new Map<string, ContractRoute>();
  for (const name of ["dispatch-openapi", "dispatch-openapi-v2"]) {
    const dir = join(root, "packages/contracts/schemas", name, "paths");
    if (!existsSync(dir)) continue;
    for (const file of readdirSync(dir).sort()) {
      if (!file.endsWith(".json")) continue;
      const path = routePath(decodeURIComponent(file.slice(0, -5)));
      if (!path) continue;
      const operations: Record<string, { tags?: string[] }> = JSON.parse(
        readFileSync(join(dir, file), "utf8")
      );
      for (const [method, operation] of Object.entries(operations)) {
        if (typeof operation?.tags?.[0] === "string") {
          routes.set(`${method.toUpperCase()} ${path}`, {
            group: operation.tags[0],
            source: relative(root, join(dir, file)),
          });
        }
      }
    }
  }
  return routes;
}

function importedTag(path: ts.Expression, analysis: Analysis): string | undefined {
  const expr = unwrap(path);
  if (!ts.isCallExpression(expr) || !ts.isPropertyAccessExpression(expr.expression))
    return undefined;
  const object = analysis.resolver.evaluate(expr.expression.expression).value;
  const tag = member(object, "tag");
  return typeof tag === "string" ? tag : undefined;
}

function dispatchMethod(call: Invocation, mode: Value, analysis: Analysis): Value {
  const fn = analysis.checker.getResolvedSignature(call)?.declaration;
  if (!hasBody(fn) || !fn.parameters.length) return mode;
  const first = fn.parameters[0];
  let table: ts.Expression | undefined;
  function visit(node: ts.Node) {
    if (
      ts.isElementAccessExpression(node) &&
      analysis.declaration(node.argumentExpression) === first
    ) {
      table = node.expression;
    }
    if (!table) ts.forEachChild(node, visit);
  }
  visit(fn.body);
  if (!table) return mode;
  const entries = analysis.resolver.evaluate(table).value;
  return alternatives(
    texts(mode).map(
      (key) =>
        member(member(entries, key), "method") ?? {
          reason: `the method of ${key} in ${table?.getText() ?? "the request table"} is not read`,
        }
    )
  );
}

interface Step {
  node: Invocation;
  where: string;
  text: string;
  store?: string;
}
interface CallPath {
  env: Map<ts.Declaration, Value | Deferred>;
  bound: Set<FunctionBody>;
  steps: Step[];
}
const methodNotRead = "request method is not read";
const maxSteps = 6;
const maxPaths = 2_000;

const openidMethods: Record<string, string> = {
  token_endpoint: "POST",
  device_authorization_endpoint: "POST",
};

function openidDeclaration(node: ts.Node | undefined): node is ts.Declaration {
  return (
    node !== undefined &&
    node.getSourceFile().isDeclarationFile &&
    node.getSourceFile().fileName.includes("/node_modules/openid-client/")
  );
}

interface OpenidUse {
  call: ts.CallExpression;
  endpoint: ts.PropertyAssignment;
  maker?: FunctionBody;
  site?: Invocation;
}
interface OpenidFetch {
  set: ts.Node;
  configuration: ts.NewExpression;
  endpoints: ts.PropertyAssignment[];
  uses: OpenidUse[];
}

function openidFetch(fn: FunctionBody, analysis: Analysis): OpenidFetch | undefined {
  const set = fn.parent;
  if (
    !ts.isBinaryExpression(set) ||
    set.operatorToken.kind !== ts.SyntaxKind.EqualsToken ||
    set.right !== fn ||
    !ts.isElementAccessExpression(set.left)
  )
    return undefined;
  const key = analysis.declaration(set.left.argumentExpression);
  if (
    !openidDeclaration(key) ||
    !ts.isVariableDeclaration(key) ||
    key.name.getText() !== "customFetch"
  )
    return undefined;
  const config = analysis.declaration(set.left.expression);
  const built =
    config && ts.isVariableDeclaration(config) && config.initializer
      ? unwrap(config.initializer)
      : undefined;
  if (!built || !ts.isNewExpression(built)) return undefined;
  const constructor = analysis.checker.getResolvedSignature(built)?.declaration;
  if (
    !openidDeclaration(constructor) ||
    !ts.isClassDeclaration(constructor.parent) ||
    constructor.parent.name?.text !== "Configuration"
  )
    return undefined;
  const metadata = built.arguments?.[0] && unwrap(built.arguments[0]);
  const endpoints =
    metadata && ts.isObjectLiteralExpression(metadata)
      ? metadata.properties
          .filter(ts.isPropertyAssignment)
          .filter((prop) => propertyName(prop.name)?.endsWith("_endpoint"))
      : [];
  const passed = (
    holder: ts.VariableDeclaration
  ): { call: ts.CallExpression; endpoint: ts.PropertyAssignment }[] => {
    if (!ts.isIdentifier(holder.name)) return [];
    const symbol = symbolAt(analysis.checker, holder.name);
    return (analysis.identifiers.get(holder.name.text) ?? []).flatMap((node) => {
      const call = node.parent;
      if (
        node === holder.name ||
        symbolAt(analysis.checker, node) !== symbol ||
        !ts.isCallExpression(call) ||
        call.arguments[0] !== node
      )
        return [];
      const name = refName(call.expression);
      const key = name === undefined ? undefined : oauthRoutes[name];
      const endpoint =
        key === undefined ? undefined : endpoints.find((prop) => propertyName(prop.name) === key);
      return endpoint ? [{ call, endpoint }] : [];
    });
  };
  if (!config || !ts.isVariableDeclaration(config)) return undefined;
  const uses: OpenidUse[] = passed(config);
  const maker = enclosing(config);
  if (maker && returnExpressions(maker).some((value) => analysis.declaration(value) === config)) {
    for (const site of analysis.callSites(maker) ?? []) {
      if (ts.isVariableDeclaration(site.parent) && site.parent.initializer === site) {
        uses.push(...passed(site.parent).map((use) => ({ ...use, maker, site })));
      }
    }
  }
  return { set, configuration: built, endpoints, uses };
}

function bindParameters(
  env: Map<ts.Declaration, Value | Deferred>,
  fn: FunctionBody,
  call: Invocation
) {
  const args = call.arguments ?? [];
  const spread = args.findIndex((arg) => ts.isSpreadElement(arg));
  fn.parameters.forEach((param, index) => {
    if (param.dotDotDotToken || (spread >= 0 && index >= spread)) return;
    const supplied = args[index] ?? param.initializer;
    env.set(param, supplied ? new Deferred(supplied) : undefined);
  });
}

function bindCall(
  path: CallPath,
  fn: FunctionBody,
  call: Invocation,
  analysis: Analysis
): CallPath {
  const env = new Map(path.env);
  bindParameters(env, fn, call);
  const where = `${analysis.location(call)} (${functionName(enclosing(call))})`;
  return {
    env,
    bound: new Set(path.bound).add(fn),
    steps: [...path.steps, { node: call, where, text: `the call at ${where}` }],
  };
}

function bindOpenid(
  path: CallPath,
  fn: FunctionBody,
  fetch: OpenidFetch,
  use: OpenidUse,
  analysis: Analysis
): CallPath {
  const env = new Map(path.env);
  const bound = new Set(path.bound).add(fn);
  const [url, init] = fn.parameters;
  const name = propertyName(use.endpoint.name) ?? "";
  if (url) env.set(url, new Deferred(use.endpoint.initializer));
  const method = openidMethods[name];
  if (init && method) env.set(init, { fields: new Map<string, Value>([["method", method]]) });
  if (use.maker && use.site) {
    bindParameters(env, use.maker, use.site);
    bound.add(use.maker);
  }
  const where = `${analysis.location(use.call)} (${functionName(enclosing(use.call))})`;
  return {
    env,
    bound,
    steps: [
      ...path.steps,
      {
        node: use.call,
        where,
        text: `openid-client's call at ${where}, which calls the customFetch set at ${analysis.location(fetch.set)} with ${name} at ${analysis.location(use.endpoint)}`,
        ...(analysis.file(fetch.configuration).startsWith("packages/cipher-client/")
          ? { store: "broker" }
          : {}),
      },
    ],
  };
}

function feasible(path: CallPath, anchor: Invocation, analysis: Analysis): boolean {
  for (const node of [anchor, ...path.steps.map((step) => step.node)]) {
    for (
      let child: ts.Node = node, parent = node.parent;
      parent && !hasBody(child);
      child = parent, parent = parent.parent
    ) {
      const branch =
        ts.isConditionalExpression(parent) &&
        (child === parent.whenTrue || child === parent.whenFalse)
          ? { condition: parent.condition, taken: child === parent.whenTrue }
          : ts.isIfStatement(parent) &&
              (child === parent.thenStatement || child === parent.elseStatement)
            ? { condition: parent.expression, taken: child === parent.thenStatement }
            : undefined;
      if (!branch) continue;
      const test = analysis.resolver.evaluate(branch.condition, undefined, path.env).value;
      if (typeof test === "boolean" && test !== branch.taken) return false;
    }
  }
  return true;
}

function contains(outer: ts.Node, inner: ts.Node): boolean {
  return (
    outer.getSourceFile() === inner.getSourceFile() &&
    outer.pos <= inner.pos &&
    inner.end <= outer.end
  );
}

function callPaths(
  anchor: Invocation,
  analysis: Analysis,
  known: (env: Environment, unresolved: Set<ts.ParameterDeclaration>) => boolean
): CallPath[] | undefined {
  const done: CallPath[] = [];
  const work: CallPath[] = [{ env: new Map(), bound: new Set(), steps: [] }];
  let made = 1;
  while (work.length) {
    const path = work.shift()!;
    const unresolved = new Set<ts.ParameterDeclaration>();
    if (known(path.env, unresolved) || path.steps.length >= maxSteps) {
      done.push(path);
      continue;
    }
    const at = path.steps.at(-1)?.node ?? anchor;
    const owners = [...new Set([...unresolved].map((param) => param.parent))]
      .filter((fn): fn is FunctionBody => hasBody(fn) && !path.bound.has(fn))
      .sort(
        (a, b) =>
          Number(contains(b, at)) - Number(contains(a, at)) || a.end - a.pos - (b.end - b.pos)
      );
    let next: CallPath[] | undefined;
    for (const fn of owners) {
      const fetch = openidFetch(fn, analysis);
      if (fetch?.uses.length) {
        next = fetch.uses.map((use) => bindOpenid(path, fn, fetch, use, analysis));
      } else {
        const sites = analysis.callSites(fn);
        if (sites?.length) next = sites.map((site) => bindCall(path, fn, site, analysis));
      }
      if (next) break;
    }
    if (!next) {
      done.push(path);
      continue;
    }
    next = next.filter((extended) => feasible(extended, anchor, analysis));
    made += next.length;
    if (made > maxPaths) return undefined;
    work.push(...next);
  }
  return done;
}

const suppliers = new WeakMap<Via, { node: ts.Node; how: string }[]>();

function supplied(path: CallPath): string {
  const [outer, ...inner] = [...path.steps].reverse();
  return `route supplied by ${outer.text}${inner.length ? `, passed on at ${inner.map((step) => step.where).join(", ")}` : ""}`;
}

function socketOpening(call: Invocation, analysis: Analysis): string {
  const said = "the constructor returns before the upgrade is answered";
  const parent = call.parent;
  const socket = ts.isVariableDeclaration(parent)
    ? parent
    : ts.isBinaryExpression(parent) &&
        parent.operatorToken.kind === ts.SyntaxKind.EqualsToken &&
        parent.right === call
      ? analysis.declaration(parent.left)
      : undefined;
  if (socket) {
    for (const listen of analysis.calls) {
      const head = unwrap(listen.expression);
      const event = listen.arguments?.[0];
      if (
        ts.isPropertyAccessExpression(head) &&
        head.name.text === "addEventListener" &&
        event &&
        ts.isStringLiteralLike(event) &&
        event.text === "open" &&
        analysis.declaration(head.expression) === socket
      ) {
        return `${said}; the open event is handled at ${analysis.location(listen)}`;
      }
    }
    for (const writes of analysis.assignments.values()) {
      for (const write of writes) {
        const set = write.parent;
        if (
          ts.isBinaryExpression(set) &&
          ts.isPropertyAccessExpression(set.left) &&
          set.left.name.text === "onopen" &&
          analysis.declaration(set.left.expression) === socket
        ) {
          return `${said}; the open event is handled at ${analysis.location(set)}`;
        }
      }
    }
  }
  return `${said}; no open event handler of the socket was found`;
}

function dispatchEncodesSegments(call: Invocation, analysis: Analysis): boolean {
  const owner = analysis.checker.getResolvedSignature(call)?.declaration?.parent;
  if (!owner || !ts.isClassLike(owner)) return false;
  const builder = owner.members.find(
    (member) => ts.isMethodDeclaration(member) && propertyName(member.name) === "#url"
  );
  if (!hasBody(builder) || !builder.parameters[0]) return false;
  const path = builder.parameters[0];
  let encoded = false;
  function visit(node: ts.Node) {
    if (
      ts.isCallExpression(node) &&
      ts.isPropertyAccessExpression(node.expression) &&
      node.expression.name.text === "join" &&
      node.arguments[0] &&
      ts.isStringLiteralLike(node.arguments[0]) &&
      node.arguments[0].text === "/"
    ) {
      const mapped = node.expression.expression;
      if (
        ts.isCallExpression(mapped) &&
        ts.isPropertyAccessExpression(mapped.expression) &&
        mapped.expression.name.text === "map" &&
        analysis.declaration(mapped.expression.expression) === path &&
        hasBody(mapped.arguments[0])
      ) {
        const mapper = mapped.arguments[0];
        const returns = returnExpressions(mapper);
        const encode = returns.length === 1 ? unwrap(returns[0]) : undefined;
        if (
          encode &&
          ts.isCallExpression(encode) &&
          refName(encode.expression) === "encodeURIComponent" &&
          analysis.declaration(encode.expression)?.getSourceFile().isDeclarationFile &&
          encode.arguments[0] &&
          analysis.declaration(encode.arguments[0]) === mapper.parameters[0]
        )
          encoded = true;
      }
    }
    if (!encoded) ts.forEachChild(node, visit);
  }
  visit(builder.body);
  return encoded;
}

function routeRows(
  call: Invocation,
  analysis: Analysis,
  target: string,
  helper: HttpRule | undefined,
  websocket: boolean,
  contracts: Map<string, ContractRoute>,
  nodeHttp = false
): Via[] {
  const file = analysis.file(call);
  const args = call.arguments ?? [];
  const path = args[helper?.path ?? 0];
  if (!path) return [];
  const verb = (text: string) => /^[A-Z]+$/.test(text);
  const methodFromInit = !websocket && helper?.method === undefined;
  const read = (env: Environment = new Map(), unresolved?: Set<ts.ParameterDeclaration>) => {
    const value = analysis.resolver.evaluate(path, undefined, env, unresolved);
    const optionsGiven = nodeHttp && args.length < 3 ? true : args[1] !== undefined;
    const init =
      nodeHttp && args.length < 3
        ? value.value
        : analysis.resolver.evaluate(
            args[1],
            undefined,
            env,
            methodFromInit ? unresolved : undefined
          ).value;
    const encodeArray =
      helper?.store === "dispatch" &&
      options(value.value).some(Array.isArray) &&
      dispatchEncodesSegments(call, analysis);
    const parsed =
      nodeHttp && args.length < 3
        ? member(value.value, "path")
        : routeValue(value.value, encodeArray);
    const methodValue =
      typeof helper?.method === "number"
        ? analysis.resolver.evaluate(args[helper.method], undefined, env, unresolved).value
        : helper?.method;
    const sent: { method: Value; how?: string } = websocket
      ? { method: "GET" }
      : typeof helper?.method === "number"
        ? helper.store === "listener"
          ? requestMethod(methodValue, args[helper.method] !== undefined)
          : helper.store === "dispatch" && refName(call.expression) === "#json"
            ? { method: dispatchMethod(call, methodValue, analysis) }
            : { method: methodValue }
        : helper?.method !== undefined
          ? { method: helper.method }
          : requestMethod(init, optionsGiven);
    return { value, parsed, method: sent.method, methods: texts(sent.method), methodHow: sent.how };
  };
  type Reading = ReturnType<typeof read>;
  const settings =
    helper?.store === "dispatch" &&
    ["readRoute", "sendRoute"].includes(refName(call.expression) ?? "")
      ? settingsRoutes(call, path, refName(call.expression) === "sendRoute", analysis, routePath)
      : undefined;
  const group = settings ? "DISPATCH_SETTINGS" : (helper?.group ?? importedTag(path, analysis));
  const routes = (reading: Reading): Map<string, boolean> =>
    settings
      ? new Map(settings.names.map((name) => [name, false]))
      : new Map(
          reading.methods
            .filter(verb)
            .flatMap((method) =>
              [...httpPaths(reading.parsed)].map(
                ([route, unescaped]) => [`${method} ${route}`, unescaped] as const
              )
            )
        );
  const known = (reading: Reading) =>
    reading.methods.every(verb) &&
    texts(reading.parsed).every((text) => routePath(text) !== undefined);
  const seed = read();
  if (!routes(seed).size && helper && analysis.forwarding(path)) return [];
  const paths =
    settings || known(seed)
      ? [{ env: new Map(), bound: new Set(), steps: [] } as CallPath]
      : callPaths(call, analysis, (env, unresolved) => known(read(env, unresolved)));
  const hostOf = (reading: Reading, steps: readonly Step[]) => {
    if (helper?.store) return helper.store;
    if (file === dispatchFile || file === "packages/envoy-client/src/dispatch-proxy.ts")
      return "dispatch";
    if (file === envoyFile || file === "packages/envoy-client/src/listener-relay.ts")
      return "listener";
    if (file === daemonFile) return "daemon";
    if (
      file === "packages/cipher-client/src/broker-request.ts" ||
      file === "packages/cipher-client/src/signin-pass-over.ts"
    )
      return "broker";
    const step = steps.find((entry) => entry.store);
    if (step) return step.store;
    if (
      file.startsWith(webAppFolder) &&
      texts(reading.parsed).every((text) => text.startsWith("/"))
    )
      return "dispatch";
    const urls = texts(reading.parsed).map((text) => {
      const authority = text.split("://")[1]?.split(/[/?#]/)[0];
      return authority && !hasHole(authority)
        ? URL.parse(text.replace(/[\u0000\u0001]/g, "x"))?.hostname
        : undefined;
    });
    return urls[0] && urls.every((url) => url === urls[0]) ? urls[0] : undefined;
  };
  const medium = websocket ? "websocket" : "http";
  const label = nodeHttp ? "request options and URL" : `argument ${1 + (helper?.path ?? 0)}`;
  const opening = websocket ? [socketOpening(call, analysis)] : [];
  function openReason(reading: Reading): string {
    const unread = reading.methods.filter((text) => !verb(text));
    const pathKnown = texts(reading.parsed).every((text) => routePath(text) !== undefined);
    if (unread.length && (unread.length === reading.methods.length || pathKnown)) {
      const values = options(reading.method).filter(
        (option) => typeof option !== "string" || !verb(option)
      );
      return `${methodNotRead}: ${
        unknownReason(reading.method) ??
        `it evaluates to ${values.map((option) => (typeof option === "string" ? JSON.stringify(option) : String(option))).join(" or ")}, which is not an HTTP method`
      }`;
    }
    const reason =
      unknownReason(reading.value.value) ?? path.getText().replace(/\s+/g, " ").slice(0, 150);
    return `request path is supplied at runtime by ${reason}`;
  }
  const shape = (host: string | undefined) =>
    ({
      medium,
      role: "call",
      ...(websocket ? {} : { waits: true as const }),
      ...(host ? { store: host } : {}),
      ...(group ? { group } : {}),
    }) as const;
  if (!paths) {
    return [
      {
        ...shape(hostOf(seed, [])),
        name: "",
        how: [`${label} of ${target}`, ...seed.value.facts, ...opening].join("; "),
        open: `the route comes from more than ${maxPaths} call paths, more than the generator follows`,
      },
    ];
  }
  const found = new Map<
    string,
    {
      unescaped: boolean;
      host?: string;
      facts: string[];
      supplies: string[];
      paths: { node: ts.Node; facts: string[]; supply: string }[];
    }
  >();
  const unknown = new Map<string, { host?: string; facts: string[] }>();
  for (const callPath of paths) {
    const reading = callPath.steps.length ? read(callPath.env) : seed;
    const host = hostOf(reading, callPath.steps);
    const facts = [
      `${label} of ${target}`,
      ...reading.value.facts,
      ...(reading.methodHow ? [reading.methodHow] : []),
      ...(settings?.facts ?? []),
      ...opening,
      ...(host === "dispatch" && file.startsWith(webAppFolder) ? [webAppServer] : []),
    ];
    const names = routes(reading);
    for (const [name, unescaped] of names) {
      const entry = found.get(name) ?? { unescaped: false, host, facts, supplies: [], paths: [] };
      entry.unescaped ||= unescaped;
      if (callPath.steps.length) {
        entry.supplies.push(supplied(callPath));
        entry.paths.push({ node: callPath.steps.at(-1)!.node, facts, supply: supplied(callPath) });
      }
      found.set(name, entry);
    }
    if (names.size && (settings || reading.methods.every(verb))) continue;
    const outer = callPath.steps.at(-1);
    unknown.set(outer ? `${openReason(reading)}, from ${outer.text}` : openReason(reading), {
      host,
      facts,
    });
  }
  if (!found.size && paths.some((callPath) => callPath.steps.length)) {
    unknown.clear();
    unknown.set(openReason(seed), {
      host: hostOf(seed, []),
      facts: [
        `${label} of ${target}`,
        ...seed.value.facts,
        ...(settings?.facts ?? []),
        ...opening,
        `none of the ${paths.length} call path${paths.length === 1 ? "" : "s"} followed supplies a fixed route`,
      ],
    });
  }
  const order =
    paths.length > 1 ? [...found].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)) : [...found];
  const vias: Via[] = order.map(([name, { unescaped, host, facts, supplies, paths: through }]) => {
    const contract = host === "dispatch" ? contracts.get(name) : undefined;
    const tail = [
      ...(unescaped ? ["an unescaped path substitution can add segments"] : []),
      ...(contract ? [`OpenAPI operation tag in ${contract.source}`] : []),
    ];
    const how = [
      ...facts,
      ...supplies.slice(0, 6),
      ...(supplies.length > 6 ? [`and ${supplies.length - 6} more call paths`] : []),
      ...tail,
    ].join("; ");
    const via: Via = {
      ...shape(host),
      name,
      ...(name.includes("{x}") ? { pattern: true } : {}),
      ...(unescaped ? { escaped: false } : {}),
      ...(contract ? { group: contract.group } : {}),
      how,
    };
    if (through.length) {
      suppliers.set(
        via,
        through.map(({ node, facts, supply }) => ({
          node,
          how: [...facts, supply, ...tail].join("; "),
        }))
      );
    }
    return via;
  });
  for (const [open, { host, facts }] of unknown) {
    vias.push({ ...shape(host), name: "", how: facts.join("; "), open });
  }
  return vias;
}

const coreRoles: Record<string, Role> = {
  publish: "publish",
  subscribe: "subscribe",
  request: "request",
  requestMany: "request",
  respond: "reply",
};
const jetstreamRoles: Record<string, Role> = {
  publish: "publish",
  subscribe: "subscribe",
  pullSubscribe: "subscribe",
  consume: "subscribe",
  fetch: "read",
  next: "read",
  getMessage: "read",
};
const kvRoles: Record<string, Role> = {
  put: "write",
  create: "write",
  update: "write",
  delete: "write",
  purge: "write",
  get: "read",
  history: "read",
  keys: "read",
  watch: "watch",
};
const subjectInterfaces: Record<string, string[]> = {
  "packages/envoy-client/src/inbound-connection.ts": ["InboundConnection"],
  "packages/pi-envoy/src/session-inbound.ts": ["SessionInbound"],
  "packages/claude-envoy/src/channel-topics.ts": ["ChannelConnection"],
  "packages/claude-envoy/src/control-subscription.ts": ["ControlSubscription"],
};

function replyAvailable(arg: ts.Expression, analysis: Analysis): boolean {
  if (ts.isPropertyAccessExpression(arg) && arg.name.text === "reply") return true;
  const declaration = analysis.declaration(arg);
  if (declaration && ts.isVariableDeclaration(declaration) && declaration.initializer) {
    const source = unwrap(declaration.initializer);
    return ts.isPropertyAccessExpression(source) && source.name.text === "reply";
  }
  if (
    declaration &&
    ts.isBindingElement(declaration) &&
    ts.isParameter(declaration.parent.parent)
  ) {
    const param = declaration.parent.parent;
    const field = analysis.checker.getPropertyOfType(
      analysis.checker.getTypeAtLocation(param),
      (declaration.propertyName ?? declaration.name).getText()
    )?.valueDeclaration;
    const sources = field ? analysis.properties.get(field) : undefined;
    if (sources?.length)
      return sources.every((source) => {
        source = unwrap(source);
        return ts.isPropertyAccessExpression(source) && source.name.text === "reply";
      });
  }
  return (
    declaration !== undefined &&
    ts.isParameter(declaration) &&
    declaration.name.getText() === "reply"
  );
}

function bucket(receiver: ts.Expression, analysis: Analysis): string | undefined {
  const declared = analysis.declaration(receiver);
  const value =
    declared && ts.isVariableDeclaration(declared) && declared.initializer
      ? unwrap(declared.initializer)
      : unwrap(receiver);
  if (
    !ts.isCallExpression(value) ||
    !["open", "create", "kv"].includes(refName(value.expression) ?? "")
  )
    return undefined;
  const evaluated = analysis.resolver.evaluate(value.arguments[0]).value;
  return typeof evaluated === "string" && !hasHole(evaluated) ? evaluated : undefined;
}

function busRows(
  call: Invocation,
  analysis: Analysis,
  target: string,
  name: string,
  medium: "nats" | "jetstream" | "nats-kv",
  role: Role
): Via[] {
  const arg = call.arguments?.[0];
  const head = unwrap(call.expression);
  const receiver = ts.isPropertyAccessExpression(head) ? head.expression : undefined;
  let value: Evaluation = analysis.resolver.evaluate(arg);
  if (medium === "nats" && arg && !texts(value.value).some(subject)) {
    const property = analysis.declaration(arg);
    const fromProperty = property ? analysis.properties.get(property) : undefined;
    if (fromProperty?.length) {
      const options = fromProperty.map((expr) => analysis.resolver.evaluate(expr));
      const recovered = alternatives(options.map((entry) => entry.value));
      if (texts(recovered).some(subject)) {
        value = { value: recovered, facts: options.flatMap((entry) => entry.facts) };
      }
    }
  }
  if (medium === "nats" && arg && !texts(value.value).some(subject)) {
    const forwarded = analysis.resolver.evaluate(arg, analysis.incoming);
    if (texts(forwarded.value).some(subject)) value = forwarded;
  }
  if (medium === "nats-kv" && name === "watch")
    value = { ...value, value: member(value.value, "key") };
  if (medium === "jetstream" && name === "getMessage")
    value = { ...value, value: member(value.value, "last_by_subj") };
  const store = medium === "nats-kv" && receiver ? bucket(receiver, analysis) : undefined;
  if (medium === "nats" && role === "publish" && arg && replyAvailable(arg, analysis))
    role = "reply";
  if (medium === "nats" && role === "publish") {
    const callback = enclosing(call);
    const request = callback?.parent;
    if (request && ts.isCallExpression(request)) {
      const declaration = analysis.checker.getResolvedSignature(request)?.declaration;
      if (
        declaration &&
        ts.isMethodDeclaration(declaration) &&
        analysis.file(declaration) === "packages/envoy-client/src/native/reply-inbox.ts" &&
        declaration.name.getText() === "request"
      ) {
        role = "request";
        value.facts.unshift(
          `publish callback of ReplyInbox.request at ${analysis.location(declaration)}`
        );
      }
    }
  }
  const names = new Map<string, string[]>();
  for (const text of texts(value.value)) {
    const shape = subject(text);
    if (shape)
      names.set(shape.name, [...new Set([...(names.get(shape.name) ?? []), ...shape.notes])]);
  }
  const prefix = value.facts.find((fact) => /\b(?:PREFIX|[Ss]ubject)\b|Subject at/.test(fact));
  const wrapper =
    target.startsWith("InboundConnection.") || target.startsWith("ControlSubscription.");
  const fact =
    name === "respond" ? `message reply subject used by ${target}` : `argument 1 of ${target}`;
  const how = [
    fact,
    ...value.facts,
    ...(wrapper
      ? ["InboundConnection carries subjects directly over NATS or through the listener relay"]
      : []),
  ].join("; ");
  const common = {
    medium,
    role,
    how,
    ...(role === "request" ? ({ waits: true } as const) : {}),
    ...(store ? { store } : {}),
    ...(prefix ? { group: prefix.split(" at ")[0] } : {}),
  };
  if (names.size === 0) {
    const detail = unknownReason(value.value) ?? arg?.getText() ?? "the consumer or message";
    const open =
      role === "reply"
        ? "reply subject is supplied by the incoming message at runtime"
        : `${medium === "nats-kv" ? "key" : "subject"} is supplied at runtime by ${detail}`;
    return [{ ...common, name: "", open }];
  }
  return [...names].map(([name, notes]) => ({
    ...common,
    name,
    ...(notes.length ? { how: [how, ...notes].join("; ") } : {}),
    ...(name.split(".").some((part) => part === "*" || part === ">") ? { pattern: true } : {}),
  }));
}

function firstArgument(expression: ts.Expression | undefined, analysis: Analysis): Value {
  if (!expression) return undefined;
  const value = unwrap(expression);
  if (
    ts.isArrayLiteralExpression(value) &&
    value.elements[0] &&
    !ts.isSpreadElement(value.elements[0])
  ) {
    return analysis.resolver.evaluate(value.elements[0]).value;
  }
  const declaration = analysis.declaration(value);
  if (
    declaration &&
    ts.isVariableDeclaration(declaration) &&
    declaration.initializer &&
    ts.isArrayLiteralExpression(unwrap(declaration.initializer))
  ) {
    return firstArgument(declaration.initializer, analysis);
  }
  return member(analysis.resolver.evaluate(value).value, "0");
}

function processRows(call: Invocation, analysis: Analysis, target: string, bun: boolean): Via[] {
  const args = call.arguments ?? [];
  const value = analysis.resolver.evaluate(args[0]).value;
  const command = bun ? (Array.isArray(value) ? value : member(value, "cmd")) : undefined;
  const program = Array.isArray(command) ? command[0] : value;
  let executable = typeof program === "string" ? basename(program) : undefined;
  const script = bun
    ? Array.isArray(command)
      ? command.slice(1)
      : undefined
    : analysis.resolver.evaluate(args[1]).value;
  const argv = args[0] && unwrap(args[0]);
  const first = bun && argv && ts.isArrayLiteralExpression(argv) ? argv.elements[0] : args[0];
  const binding = first && analysis.declaration(first);
  const candidate = binding && ts.isVariableDeclaration(binding) ? binding.initializer : first;
  const builder = candidate && unwrap(candidate);
  if (
    (!executable || hasHole(executable)) &&
    builder &&
    ts.isCallExpression(builder) &&
    ["join", "resolve"].includes(refName(builder.expression) ?? "")
  ) {
    const final = analysis.resolver.evaluate(builder.arguments.at(-1)).value;
    if (typeof final === "string") executable = basename(final);
  }
  const runtimeExecutable =
    builder &&
    ts.isElementAccessExpression(builder) &&
    ts.isStringLiteralLike(builder.argumentExpression) &&
    builder.argumentExpression.text === "LEGION_CODEX_LEGION_BINARY";
  if (runtimeExecutable) executable = "legion";
  if (executable !== "legion" && executable !== "dispatch") return [];
  const argsDeclaration = args[1] && analysis.declaration(args[1]);
  const subcommands = bun
    ? [Array.isArray(script) ? script[0] : undefined]
    : Array.isArray(script)
      ? [script[0]]
      : (argsDeclaration ? analysis.incoming(argsDeclaration) : [args[1]]).map((expr) =>
          firstArgument(expr, analysis)
        );
  const named = texts(alternatives(subcommands)).filter((text) => !hasHole(text));
  const names = new Set(named.length ? named.map((cmd) => `${executable} ${cmd}`) : [executable]);
  const fact = runtimeExecutable
    ? "LEGION_CODEX_LEGION_BINARY selects the Legion executable at runtime"
    : `executable argument of ${target}`;
  return [...names].map((name) => ({
    medium: "process",
    role: "start",
    name,
    store: executable,
    how: `${fact}; first item of the command's argument list`,
  }));
}

const lifecycleFile = "packages/claude-envoy/src/legion/codex-phase-lifecycle.ts";

function lifecycleRows(call: Invocation, analysis: Analysis): Transport[] {
  const group = "runCodexPhaseLifecycle";
  if (functionName(enclosing(call)) !== group) return [];
  const common = { medium: "stream", store: "legion", group } as const;
  const head = unwrap(call.expression);
  const name = refName(head);
  if (
    name === "write" &&
    ts.isPropertyAccessExpression(head) &&
    ts.isPropertyAccessExpression(head.expression) &&
    head.expression.name.text === "stdout" &&
    head.expression.expression.getText() === "process" &&
    analysis.declaration(head.expression.expression)?.getSourceFile().isDeclarationFile
  ) {
    const text = analysis.resolver.evaluate(call.arguments?.[0]).value;
    if (typeof text !== "string" || !text.endsWith("\n") || hasHole(text)) return [];
    return [
      {
        target: "process.stdout.write",
        via: [
          {
            ...common,
            name: text.trimEnd(),
            role: "send",
            how: "line in argument 1 of process.stdout.write",
          },
        ],
      },
    ];
  }
  if (
    name !== "createInterface" ||
    !analysis.declaration(head)?.getSourceFile().fileName.endsWith("/readline.d.ts")
  )
    return [];
  const options = call.arguments?.[0];
  if (
    !options ||
    !ts.isObjectLiteralExpression(options) ||
    !options.properties.some(
      (prop) =>
        ts.isPropertyAssignment(prop) &&
        propertyName(prop.name) === "input" &&
        prop.initializer.getText() === "process.stdin"
    )
  )
    return [];
  const parent = call.parent;
  const stream = ts.isVariableDeclaration(parent)
    ? parent
    : ts.isBinaryExpression(parent)
      ? analysis.declaration(parent.left)
      : undefined;
  if (!stream) return [];
  const reads: Transport[] = [];
  for (const loop of analysis.iterations.get(stream) ?? []) {
    const messages: Via[] = [];
    for (const statement of ts.isBlock(loop.statement)
      ? loop.statement.statements
      : [loop.statement]) {
      if (
        !ts.isSwitchStatement(statement) ||
        !ts.isPropertyAccessExpression(statement.expression) ||
        statement.expression.name.text !== "event"
      )
        continue;
      for (const clause of statement.caseBlock.clauses) {
        if (!ts.isCaseClause(clause) || !ts.isStringLiteralLike(clause.expression)) continue;
        messages.push({
          ...common,
          name: clause.expression.text,
          role: "receive",
          how: `for-await reads process.stdin through the interface constructed at ${analysis.location(call)}; parsed event case at ${analysis.location(clause)}`,
        });
      }
    }
    if (messages.length)
      reads.push({ target: "for-await of node:readline stdin", via: messages, site: loop });
  }
  return reads;
}

const oauthRoutes: Record<string, string> = {
  genericGrantRequest: "token_endpoint",
  initiateDeviceAuthorization: "device_authorization_endpoint",
};

const modLinkFile = "packages/claude-envoy/src/mod-link.ts";
const modHookFile = "packages/claude-envoy/hooks/mod.ts";
const codexLinkFile = "packages/claude-envoy/src/codex/codex-tool-link.ts";

interface Transport {
  target: string;
  via: Via[];
  receivers?: End[];
  thing?: string;
  site?: ts.Node;
}

const natsPackage = (module: string | undefined) =>
  module === "nats" || (module?.startsWith("@nats-io/") ?? false);

function awaited(call: Invocation, analysis: Analysis): boolean {
  let node: ts.Node = call;
  while (
    ts.isParenthesizedExpression(node.parent) ||
    ts.isAsExpression(node.parent) ||
    ts.isNonNullExpression(node.parent)
  )
    node = node.parent;
  if (ts.isAwaitExpression(node.parent)) return true;
  if (!ts.isVariableDeclaration(node.parent) || node.parent.initializer !== node) return false;
  const holder = node.parent;
  const body = enclosing(call)?.body ?? call.getSourceFile();
  let found = false;
  const visit = (each: ts.Node) => {
    if (found) return;
    if (ts.isAwaitExpression(each)) {
      const inner = (expression: ts.Node): void => {
        if (found) return;
        if (ts.isIdentifier(expression) && analysis.declaration(expression) === holder)
          found = true;
        else ts.forEachChild(expression, inner);
      };
      inner(each.expression);
    }
    ts.forEachChild(each, visit);
  };
  visit(body);
  return found;
}

function natsConnection(call: Invocation, analysis: Analysis): Transport | undefined {
  if (!ts.isCallExpression(call)) return undefined;
  const signature = analysis.checker.getResolvedSignature(call);
  const declaration = signature?.declaration;
  if (!signature || !declaration) return undefined;
  const module = declareModule.exec(declaration.getSourceFile().fileName)?.groups?.module;
  const head = unwrap(call.expression);
  let target: string | undefined;
  let how: string;
  if (
    natsPackage(module) &&
    ts.isFunctionDeclaration(declaration) &&
    ["connect", "wsconnect"].includes(declaration.name?.text ?? "")
  ) {
    target = `${module}.${declaration.name!.text}`;
    how =
      `${target} connects a client to the NATS server that its options' servers name, and resolves once a server has answered` +
      (refName(head) === declaration.name!.text
        ? ""
        : `; called as ${head.getText()}, a value of its type`);
  } else if (ts.isFunctionTypeNode(declaration)) {
    const returned = analysis.checker.getAwaitedType(signature.getReturnType());
    const symbol = returned?.aliasSymbol ?? returned?.getSymbol();
    const origin =
      symbol?.declarations?.[0] &&
      declareModule.exec(symbol.declarations[0].getSourceFile().fileName)?.groups?.module;
    if (symbol?.name !== "NatsConnection" || !natsPackage(origin)) return undefined;
    target = `${origin}.NatsConnection dial`;
    how =
      `${head.getText()} is a function of type ${declaration.getText()}, which resolves to an ${origin} NatsConnection: ` +
      "it connects a client to the NATS server";
  } else return undefined;
  const waits = awaited(call, analysis);
  return {
    target,
    thing: "nats",
    via: [
      {
        medium: "nats",
        name: "NATS connection",
        role: "call",
        how,
        ...(waits ? { waits: true } : {}),
      },
    ],
  };
}

function nodeHttpMethod(declaration: ts.Declaration | undefined, name: string): boolean {
  return (
    declaration !== undefined &&
    ts.isFunctionDeclaration(declaration) &&
    /\/(http|https)\.d\.ts$/.test(declaration.getSourceFile().fileName) &&
    declaration.name?.text === name
  );
}

function unixOptions(expression: ts.Expression | undefined): boolean {
  const options = expression && unwrap(expression);
  return (
    options !== undefined &&
    ts.isObjectLiteralExpression(options) &&
    options.properties.some(
      (prop) =>
        prop.name !== undefined && ["unix", "socketPath"].includes(propertyName(prop.name) ?? "")
    )
  );
}

function localHttp(
  via: Via[],
  analysis: Analysis,
  codex: boolean
): Pick<Transport, "via" | "receivers"> {
  const file = codex ? codexLinkFile : modLinkFile;
  const store = codex ? "unix:serveSharedCodexTools" : "unix:resolveModSocketPath";
  const receivers: End[] = [];
  for (const server of analysis.calls) {
    if (analysis.file(server) !== file) continue;
    const setup = server.arguments?.[0];
    if (!setup) continue;
    if (
      codex &&
      refName(server.expression) === "serve" &&
      unixOptions(setup) &&
      ts.isObjectLiteralExpression(setup)
    ) {
      const handler = setup.properties.find(
        (prop) => prop.name && propertyName(prop.name) === "fetch"
      );
      if (hasBody(handler)) receivers.push(analysis.end(handler, handler));
    }
    if (
      !codex &&
      nodeHttpMethod(analysis.declaration(server.expression), "createServer") &&
      hasBody(setup)
    ) {
      function visit(node: ts.Node) {
        if (ts.isCallExpression(node) && refName(node.expression) === "serve") {
          const handler = analysis.checker.getResolvedSignature(node)?.declaration;
          if (hasBody(handler) && analysis.file(handler) === file)
            receivers.push(analysis.end(handler, handler));
        }
        ts.forEachChild(node, visit);
      }
      visit(setup.body);
    }
  }
  return {
    via: via.map(({ waits: _waits, ...entry }) => ({
      ...entry,
      store,
      how: `${entry.how}; HTTP over the session's Unix socket`,
    })),
    ...(receivers.length ? { receivers } : {}),
  };
}

function identify(
  call: Invocation,
  analysis: Analysis,
  contracts: Map<string, ContractRoute>
): Transport | undefined {
  const head = unwrap(call.expression);
  const name = refName(head);
  if (!name) return undefined;
  const declaration = analysis.checker.getResolvedSignature(call)?.declaration;
  const declared = analysis.declaration(head);
  const targetFile = declaration && analysis.file(declaration);
  const owner = declaration?.parent;
  const container =
    owner && (ts.isInterfaceDeclaration(owner) || ts.isClassLike(owner))
      ? owner.name?.text
      : undefined;
  const group = container ? `${container}.${name}` : name;
  const origin =
    declaration && !declaration.getSourceFile().isDeclarationFile
      ? ` at ${analysis.location(declaration)}`
      : "";
  let target = group + origin;
  const file = analysis.file(call);
  if (file === modLinkFile && name === "end" && ts.isPropertyAccessExpression(head)) {
    const receiver = analysis.declaration(head.expression);
    const request =
      receiver &&
      ts.isVariableDeclaration(receiver) &&
      receiver.initializer &&
      unwrap(receiver.initializer);
    if (
      request &&
      ts.isCallExpression(request) &&
      nodeHttpMethod(analysis.declaration(request.expression), "request") &&
      unixOptions(request.arguments[0])
    ) {
      const target = "node:http ClientRequest.end";
      const via = routeRows(request, analysis, target, undefined, false, contracts, true);
      return { target, ...localHttp(via, analysis, false) };
    }
  }
  if (
    targetFile === modHookFile &&
    name === "fetch" &&
    declaration &&
    ts.isArrowFunction(declaration)
  ) {
    const body = call.arguments?.[1];
    const target = `fetch at ${analysis.location(declaration)}`;
    const method = body && body.getText() !== "undefined" ? "POST" : "GET";
    const via = routeRows(
      call,
      analysis,
      target,
      { path: 0, method, store: "", group: "" },
      false,
      contracts
    );
    return { target, ...localHttp(via, analysis, false) };
  }
  const endpoint = oauthRoutes[name];
  if (
    endpoint &&
    declaration?.getSourceFile().isDeclarationFile &&
    declaration.getSourceFile().fileName.includes("/node_modules/openid-client/")
  ) {
    const config = analysis.resolver.evaluate(call.arguments?.[0]);
    const paths = httpPaths(member(config.value, endpoint));
    const target = `openid-client.${name}`;
    const how = [`${endpoint} in the Configuration passed to ${target}`, ...config.facts].join(
      "; "
    );
    const common = {
      medium: "http",
      role: "call",
      waits: true,
      group: "openid-client",
      ...(file.startsWith("packages/cipher-client/") ? { store: "broker" } : {}),
      how,
    } as const;
    return {
      target,
      via: paths.size
        ? [...paths].map(([path, unescaped]) => ({
            ...common,
            name: `POST ${path}`,
            ...(path.includes("{x}") ? { pattern: true } : {}),
            ...(unescaped
              ? { escaped: false, how: `${how}; an unescaped path substitution can add segments` }
              : {}),
          }))
        : [{ ...common, name: "", open: `OpenID configuration supplies ${endpoint} at runtime` }],
    };
  }
  const connection = natsConnection(call, analysis);
  if (connection) return connection;
  const modules = analysis.receiverModules(call, declaration);
  const core = [...modules].some(
    (id) => id === "nats" || id === "@nats-io/nats-core" || id === "@nats-io/transport-node"
  );
  const wrapper = targetFile && container && subjectInterfaces[targetFile]?.includes(container);
  const jetstream = modules.has("@nats-io/jetstream");
  const kv = modules.has("@nats-io/kv");
  if (
    (core || wrapper || jetstream || kv) &&
    (coreRoles[name] || jetstreamRoles[name] || kvRoles[name])
  ) {
    const medium = kv ? "nats-kv" : jetstream ? "jetstream" : "nats";
    const role = (kv ? kvRoles : jetstream ? jetstreamRoles : coreRoles)[name];
    if (role) {
      if (!origin && modules.size)
        target = `${[...modules].find((item) => item === (kv ? "@nats-io/kv" : jetstream ? "@nats-io/jetstream" : "@nats-io/nats-core")) ?? [...modules][0]}.${group}`;
      return { target, via: busRows(call, analysis, target, name, medium, role) };
    }
  }
  const helper = targetFile && httpHelper(targetFile, name);
  const websocket = ts.isNewExpression(call) && analysis.isBuiltin(head, "WebSocket");
  const fetch =
    !ts.isNewExpression(call) &&
    (analysis.isBuiltin(head, "fetch") ||
      (ts.isPropertyAccessExpression(head) &&
        ((file === dispatchFile && name === "#fetch") ||
          (file === envoyFile && name === "fetch"))));
  const http = nodeHttpMethod(declared, "request") || nodeHttpMethod(declared, "get");
  if (http && file === modLinkFile && unixOptions(call.arguments?.[0])) return undefined;
  if (helper || websocket || fetch || http) {
    if (websocket) target = "WebSocket" + (name === "WebSocket" ? "" : ` via ${name}`);
    if (fetch) target = "fetch" + (name === "fetch" ? "" : ` via ${name}`);
    if (http) target = `node:http ${group}`;
    const via = routeRows(
      call,
      analysis,
      target,
      helper || undefined,
      websocket,
      contracts,
      http === true
    );
    if (fetch && file === codexLinkFile && unixOptions(call.arguments?.[1])) {
      return { target, ...localHttp(via, analysis, true) };
    }
    return { target, via };
  }
  if (
    targetFile === launcherFile &&
    container === "LauncherSocket" &&
    (name === "send" || name === "subscribe")
  ) {
    const kind = member(analysis.resolver.evaluate(call.arguments?.[0]).value, "kind");
    return {
      target,
      via: [
        {
          medium: "stream",
          store: "launcher",
          group: "LauncherSocket",
          role: "send",
          ...(name === "send" ? { waits: true } : {}),
          name: typeof kind === "string" ? kind : "",
          ...(typeof kind === "string"
            ? {}
            : { open: "launcher request kind is supplied at runtime" }),
          how: `kind in argument 1 of ${target}, written as one JSON line`,
        },
      ],
    };
  }
  const bun =
    ts.isPropertyAccessExpression(head) &&
    ts.isIdentifier(head.expression) &&
    head.expression.text === "Bun";
  let nodeProcess = declared;
  if (declared && ts.isVariableDeclaration(declared) && declared.initializer) {
    const initializer = unwrap(declared.initializer);
    if (
      ts.isCallExpression(initializer) &&
      refName(initializer.expression) === "promisify" &&
      initializer.arguments[0]
    ) {
      const wrap = analysis.declaration(initializer.expression);
      if (wrap?.getSourceFile().fileName.endsWith("/util.d.ts"))
        nodeProcess = analysis.declaration(initializer.arguments[0]);
    }
  }
  const nodeName =
    nodeProcess &&
    ts.isFunctionDeclaration(nodeProcess) &&
    nodeProcess.getSourceFile().fileName.endsWith("/child_process.d.ts")
      ? nodeProcess.name?.text
      : undefined;
  if (
    (bun || nodeName) &&
    ["spawn", "spawnSync", "execFile", "execFileSync"].includes(nodeName ?? name)
  ) {
    const target = bun ? `Bun.${name}` : `node:child_process.${nodeName}`;
    return { target, via: processRows(call, analysis, target, bun) };
  }
  return undefined;
}

function compatible(a: string, b: string): boolean {
  if (!a || !b) return false;
  const left = a.split(".");
  const right = b.split(".");
  for (let index = 0; index < left.length && index < right.length; index++) {
    if (left[index] === ">" || right[index] === ">") return true;
    if (left[index] !== right[index] && left[index] !== "*" && right[index] !== "*") return false;
  }
  return left.length === right.length;
}

function openEnd(via: Via): string {
  const { medium, store } = via;
  if (store?.startsWith("unix:")) return "TypeScript Unix socket handler could not be resolved";
  if (medium === "http" || medium === "websocket") return "server end is in the Go generator";
  if (medium === "process") return "started program entry is outside the TypeScript analyzer";
  if (medium === "stream") {
    if (store !== "legion") return "launcher handler is outside the TypeScript analyzer";
    if (via.role === "receive") {
      return "Go stream row missing for packages/daemon/internal/codexbridge/lifecycle.go, where startRoleOutput sends each role event with encoder.Encode";
    }
    const consumer = via.name === "ready" ? "startCodexLifecycle" : "codexRoleInput.Write";
    return `Go stream row missing for packages/daemon/cmd/legion/codex_bridge_role.go, where ${consumer} awaits the ${via.name} receipt through codexRoleInput.awaitReceipt and io.ReadFull on child stdout`;
  }
  if (medium === "nats-kv") return "key-value bucket handler is outside the TypeScript analyzer";
  return "peer handler was not resolved in the TypeScript source";
}

export function analyze(program: ts.Program, root: string): Row[] {
  const analysis = new Analysis(program, root);
  const contracts = dispatchContracts(root);
  const matches: { call: Invocation; row: Row }[] = [];
  const split: { call: Invocation; row: Row }[] = [];
  const rowOf = (hit: Transport, site: ts.Node, via: Via[]): Row => {
    const first = via[0];
    return {
      kind: first.medium,
      name:
        first.name ||
        `(runtime ${
          first.open?.startsWith(methodNotRead)
            ? "method"
            : first.medium === "http" || first.medium === "websocket"
              ? "path"
              : first.medium === "nats-kv"
                ? "key"
                : "subject"
        })`,
      call: hit.target,
      from: [analysis.end(site)],
      to: hit.receivers ?? (hit.thing ? { thing: hit.thing } : { open: openEnd(first) }),
      join: { by: "typescript", detail: hit.target },
      via,
    };
  };
  for (const call of analysis.calls) {
    const ordinary = identify(call, analysis, contracts);
    const transports = analysis.file(call) === lifecycleFile ? lifecycleRows(call, analysis) : [];
    if (ordinary) transports.push(ordinary);
    for (const hit of transports) {
      if (!hit.via.length) continue;
      const kept = hit.via.filter((via) => !suppliers.has(via));
      for (const via of hit.via) {
        for (const { node, how } of suppliers.get(via) ?? []) {
          split.push({
            call,
            row: rowOf(hit, node, [{ ...via, how: `${how}; sent at ${analysis.location(call)}` }]),
          });
        }
      }
      if (kept.length) matches.push({ call, row: rowOf(hit, hit.site ?? call, kept) });
    }
  }
  const forwarding = ({ call }: { call: Invocation }) => {
    const only = call.arguments?.length === 1 ? call.arguments[0] : undefined;
    const rest =
      only && ts.isSpreadElement(only) ? analysis.declaration(only.expression) : undefined;
    return (
      rest !== undefined &&
      ts.isParameter(rest) &&
      hasBody(rest.parent) &&
      analysis.forwarded.has(rest.parent)
    );
  };
  for (const list of [matches, split]) {
    const kept = list.filter((entry) => !forwarding(entry));
    list.splice(0, list.length, ...kept);
  }
  const at = (row: Row, name: string) =>
    `${row.kind}|${row.from[0].file}:${row.from[0].line}:${row.from[0].col}|${name}`;
  const named = new Map(
    matches.flatMap(({ row }) => row.via.map((via) => [at(row, via.name), row] as const))
  );
  for (const entry of split) {
    const id = at(entry.row, entry.row.via[0].name);
    const standing = named.get(id);
    if (standing) {
      const also = `also sent at ${analysis.location(entry.call)}`;
      const via = standing.via.find((each) => each.name === entry.row.via[0].name)!;
      if (!via.how.includes(also)) via.how = `${via.how}; ${also}`;
      continue;
    }
    named.set(id, entry.row);
    matches.push(entry);
  }
  const subscribers = matches
    .filter(
      ({ row }) =>
        (row.kind === "nats" || row.kind === "jetstream") && row.via[0].role === "subscribe"
    )
    .map(({ call, row }) => {
      const handlers = analysis.handler(call);
      if (handlers.length) row.to = handlers;
      return { vias: row.via, handlers };
    });
  for (const { row } of matches) {
    if (
      (row.kind !== "nats" && row.kind !== "jetstream") ||
      !["publish", "request"].includes(row.via[0].role)
    )
      continue;
    const endpoints = new Map<string, End>();
    for (const entry of subscribers) {
      if (
        !row.via.some((a) =>
          entry.vias.some(
            (b) => (!a.store || !b.store || a.store === b.store) && compatible(a.name, b.name)
          )
        )
      )
        continue;
      for (const handler of entry.handlers)
        endpoints.set(`${handler.file}:${handler.line}:${handler.col}`, handler);
    }
    if (endpoints.size) row.to = [...endpoints.values()].sort(compareSites);
  }
  return matches.map(({ row }) => row).sort((a, b) => compareSites(a.from[0], b.from[0]));
}
