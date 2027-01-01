import ts from "typescript";
import {
  hasBody,
  hole,
  type Invocation,
  member,
  type Resolver,
  recordValues,
  refName,
  returnExpressions,
  texts,
  unwrap,
  type Value,
} from "./values";

interface SettingsSource {
  checker: ts.TypeChecker;
  calls: readonly Invocation[];
  resolver: Resolver;
  assignments: ReadonlyMap<ts.Declaration, readonly ts.Expression[]>;
  declaration(expression: ts.Expression): ts.Declaration | undefined;
  location(node: ts.Node): string;
}

interface SettingsRoutes {
  names: string[];
  facts: string[];
}

function callbackPath(
  path: ts.Expression,
  source: SettingsSource,
  calls: readonly Invocation[]
): ts.Expression | undefined {
  const declared = source.declaration(path);
  if (!declared || !ts.isParameter(declared) || !hasBody(declared.parent)) return undefined;
  const callback = declared.parent;
  const slot = callback.parent;
  const parameters: ts.ParameterDeclaration[] = [];
  if (ts.isParameter(slot)) parameters.push(slot);
  if (ts.isVariableDeclaration(slot)) {
    for (const call of calls) {
      const signature = source.checker.getResolvedSignature(call)?.declaration;
      call.arguments?.forEach((arg, index) => {
        const parameter = signature?.parameters[index];
        if (parameter && ts.isParameter(parameter) && source.declaration(arg) === slot)
          parameters.push(parameter);
      });
    }
  }
  const forwards = calls.filter((call) =>
    parameters.some((param) => source.declaration(call.expression) === param)
  );
  if (forwards.length !== 1 || callback.parameters[0] !== declared) return undefined;
  return forwards[0].arguments?.[0];
}

function settingsTable(
  node: ts.Declaration | undefined,
  source: SettingsSource,
  calls: readonly Invocation[],
  depth = 0
): ts.VariableDeclaration | undefined {
  if (!node || depth > 8) return undefined;
  if (ts.isVariableDeclaration(node) && node.initializer) {
    const lookup = unwrap(node.initializer);
    const table = ts.isElementAccessExpression(lookup) && source.declaration(lookup.expression);
    return table && ts.isVariableDeclaration(table) ? table : undefined;
  }
  if (ts.isParameter(node) && hasBody(node.parent)) {
    const owner = node.parent;
    const index = owner.parameters.indexOf(node);
    const argumentsAtCalls = calls
      .filter((call) => source.checker.getResolvedSignature(call)?.declaration === owner)
      .map((call) => call.arguments?.[index]);
    const candidates = argumentsAtCalls.map(
      (arg) => arg && settingsTable(source.declaration(arg), source, calls, depth + 1)
    );
    return candidates.length > 0 && candidates.every((candidate) => candidate === candidates[0])
      ? candidates[0]
      : undefined;
  }
  if (ts.isBindingElement(node) && ts.isParameter(node.parent.parent)) {
    const callback = node.parent.parent.parent;
    const map = callback.parent;
    if (
      !ts.isCallExpression(map) ||
      map.arguments[0] !== callback ||
      !ts.isPropertyAccessExpression(map.expression) ||
      map.expression.name.text !== "map"
    )
      return undefined;
    const entries = source.declaration(map.expression.expression);
    const initializer =
      entries &&
      ts.isVariableDeclaration(entries) &&
      entries.initializer &&
      unwrap(entries.initializer);
    if (
      !initializer ||
      !ts.isCallExpression(initializer) ||
      !ts.isPropertyAccessExpression(initializer.expression) ||
      initializer.expression.name.text !== "entries" ||
      !initializer.arguments[0] ||
      !source.declaration(initializer.expression)?.getSourceFile().isDeclarationFile
    )
      return undefined;
    const table = source.declaration(initializer.arguments[0]);
    return table && ts.isVariableDeclaration(table) ? table : undefined;
  }
  return undefined;
}

function beforeSlotReplacements(expression: ts.Expression, source: SettingsSource): ts.Expression {
  let base = unwrap(expression);
  while (
    ts.isCallExpression(base) &&
    ts.isPropertyAccessExpression(base.expression) &&
    base.expression.name.text === "replace"
  ) {
    const [slot, replacement] = base.arguments;
    if (
      !slot ||
      !ts.isStringLiteralLike(slot) ||
      !/^\{[^{}]+\}$/.test(slot.text) ||
      !replacement ||
      !ts.isCallExpression(replacement) ||
      refName(replacement.expression) !== "encodeURIComponent" ||
      !source.declaration(replacement.expression)?.getSourceFile().isDeclarationFile
    )
      break;
    base = unwrap(base.expression.expression);
  }
  return base;
}

function routeBuilder(
  builder: Invocation,
  source: SettingsSource
): { base: ts.Expression; parameter: ts.ParameterDeclaration; fact: string } | undefined {
  const fn = source.checker.getResolvedSignature(builder)?.declaration;
  if (!hasBody(fn) || !fn.parameters[0]) return undefined;
  const result = returnExpressions(fn);
  if (result.length !== 1) return undefined;
  const returned = unwrap(result[0]);
  const binding = ts.isIdentifier(returned) && source.declaration(returned);
  let expression = returned;
  if (binding && ts.isVariableDeclaration(binding) && binding.initializer) {
    const writes = source.assignments.get(binding) ?? [];
    if (
      writes.some((write) => {
        const base = beforeSlotReplacements(write, source);
        return base === write || source.declaration(base) !== binding;
      })
    )
      return undefined;
    expression = binding.initializer;
  }
  return {
    base: beforeSlotReplacements(expression, source),
    parameter: fn.parameters[0],
    fact: source.location(fn),
  };
}

function possibleAssignment(
  write: ts.Expression,
  known: ReadonlyMap<ts.Declaration, Value>,
  source: SettingsSource
): boolean {
  let child: ts.Node = write;
  for (
    let parent: ts.Node = write.parent;
    parent && !ts.isFunctionLike(parent);
    parent = parent.parent
  ) {
    if (ts.isIfStatement(parent)) {
      const condition = source.resolver.evaluate(parent.expression, undefined, known).value;
      if (
        (child === parent.thenStatement && condition === false) ||
        (child === parent.elseStatement && condition === true)
      )
        return false;
    }
    child = parent;
  }
  return true;
}

export function settingsRoutes(
  call: Invocation,
  path: ts.Expression,
  writing: boolean,
  source: SettingsSource,
  normalize: (path: string) => string | undefined
): SettingsRoutes | undefined {
  const file = call.getSourceFile();
  if (!file.fileName.endsWith("/packages/envoy-client/src/dispatch-commands/config.ts"))
    return undefined;
  const calls = source.calls.filter((invocation) => invocation.getSourceFile() === file);
  const pathVariable = source.declaration(path);
  const forwarded =
    writing && pathVariable && ts.isVariableDeclaration(pathVariable)
      ? pathVariable.initializer
      : callbackPath(path, source, calls);
  if (!forwarded || !ts.isCallExpression(forwarded)) return undefined;
  const property = forwarded.arguments[0];
  if (!property || !ts.isPropertyAccessExpression(property)) return undefined;
  const selected = source.declaration(property.expression);
  const table = settingsTable(selected, source, calls);
  if (
    !selected ||
    !table?.initializer ||
    !ts.isIdentifier(table.name) ||
    table.name.text !== "DISPATCH_SETTINGS" ||
    !table.getSourceFile().fileName.endsWith("/packages/contracts/src/dispatch-api-core.ts")
  )
    return undefined;
  const builder = routeBuilder(forwarded, source);
  if (!builder) return undefined;

  const methodArgument = writing ? call.arguments?.[0] : undefined;
  const method = methodArgument && source.declaration(methodArgument);
  if (writing && (!method || !ts.isVariableDeclaration(method) || !method.initializer))
    return undefined;
  const names = new Set<string>();
  const facts = new Set([
    `${table.name.text} at ${source.location(table)}`,
    `route argument forwarded at ${source.location(forwarded)}`,
    `path builder at ${builder.fact}`,
  ]);
  for (const setting of recordValues(source.resolver.evaluate(table.initializer).value)) {
    const template = member(setting, property.name.text);
    if (typeof template !== "string") continue;
    const evaluated = source.resolver.evaluate(
      builder.base,
      undefined,
      new Map([[builder.parameter, template]])
    );
    const routes = texts(evaluated.value)
      .map(normalize)
      .filter((name) => name !== undefined);
    if (routes.length === 0) continue;
    let methods = ["GET"];
    if (method && ts.isVariableDeclaration(method) && method.initializer) {
      const known = new Map([[selected, setting]]);
      const candidates = [
        method.initializer,
        ...(source.assignments.get(method) ?? []).filter((write) =>
          possibleAssignment(write, known, source)
        ),
      ];
      methods = candidates.flatMap((candidate) => {
        const evaluated = source.resolver.evaluate(candidate, undefined, known);
        evaluated.facts.forEach((item) => facts.add(item));
        facts.add(`method expression at ${source.location(candidate)}`);
        return texts(evaluated.value).filter((name) => name !== hole && /^[A-Z]+$/.test(name));
      });
    }
    for (const verb of methods) for (const route of routes) names.add(`${verb} ${route}`);
  }
  return names.size ? { names: [...names].sort(), facts: [...facts] } : undefined;
}
