import * as ts from "typescript";

import {
  attribute,
  attributesOf,
  bindingNamed,
  type Comp,
  calleeName,
  callsOf,
  componentFunction,
  isThis,
  lookup,
  type Program,
  resolveLocal,
  text,
  where,
} from "./program";
import type { Trees } from "./trees";
import { CONDITIONAL_OPERATORS, containsReturn, type Item } from "./walk";

export interface FormItem {
  readonly host: string;
  readonly mount: string;
  readonly expression: string;
  readonly at: string;
  readonly mounts: readonly string[];
  readonly why: string;
}

const RESPONSIVE_DISPLAY =
  /(?:^|\s)(?:max-)?(?:sm|md|lg|xl|2xl):(?:hidden|block|flex|grid|contents|inline|inline-block|inline-flex|table|invisible|visible|sr-only|not-sr-only)(?=\s|$)/;

type Shape =
  | { readonly why: string; readonly direct: boolean }
  | { readonly fields: ReadonlyMap<string, Shape> }
  | undefined;

interface Env {
  readonly key: string;
  readonly params: ReadonlyMap<string, Shape>;
  readonly unit: Comp;
}

interface Layout {
  readonly program: Program;
  readonly queries: ReadonlyMap<string, string>;
  readonly hooks: ReadonlyMap<string, Comp>;
  readonly unitByFn: ReadonlyMap<ts.Node, Comp>;
  readonly layoutProps: Map<string, Map<string, Shape>>;
  shapeMemo: Map<ts.Node, Map<string, Shape | "pending">>;
}

function brief(node: ts.Node, limit: number): string {
  const shown = text(node);
  return shown.length > limit ? `${shown.slice(0, limit - 1)}…` : shown;
}

const shortWhere = (node: ts.Node) => where(node).replace(/^.*\//, "");
const lineOf = (node: ts.Node) => where(node).replace(/^.*:/, ":");

function isLayoutRead(layout: Layout, node: ts.Node): node is ts.CallExpression {
  if (!ts.isCallExpression(node)) return false;
  const callee = node.expression;
  const name = ts.isIdentifier(callee)
    ? callee.text
    : ts.isPropertyAccessExpression(callee)
      ? callee.name.text
      : undefined;
  if (name !== "useMediaQuery" && name !== "matchMedia") return false;
  const query = node.arguments[0];
  if (query === undefined) return false;
  if (ts.isStringLiteralLike(query)) return /width/.test(query.text);
  return ts.isIdentifier(query) && layout.queries.has(query.text);
}

function unitOf(layout: Layout, node: ts.Node): Comp | undefined {
  let current: ts.Node | undefined = node;
  while (current !== undefined) {
    const unit = layout.unitByFn.get(current);
    if (unit !== undefined) return unit;
    current = current.parent;
  }
  return undefined;
}

function whyOf(shape: Shape): string | undefined {
  return shape !== undefined && "why" in shape ? shape.why : undefined;
}

function select(shape: Shape, path: readonly string[]): Shape {
  let current = shape;
  for (const step of path) {
    if (current === undefined || "why" in current) return current;
    current = current.fields.get(step);
  }
  return current;
}

function merge(a: Shape, b: Shape): Shape {
  if (a === undefined) return b;
  if (b === undefined) return a;
  if ("why" in a && "why" in b) return a.direct || !b.direct ? a : b;
  if ("why" in a) return a;
  if ("why" in b) return b;
  const fields = new Map(a.fields);
  for (const [name, field] of b.fields) fields.set(name, merge(fields.get(name), field));
  return { fields };
}

function pick(shapes: readonly Shape[]): Shape {
  let found: Shape;
  for (const shape of shapes) {
    if (shape === undefined || !("why" in shape)) continue;
    if (shape.direct) return shape;
    found ??= shape;
  }
  return found;
}

function directOnly(shape: Shape): Shape {
  if (shape === undefined) return undefined;
  if ("why" in shape) return shape.direct ? shape : undefined;
  const fields = new Map<string, Shape>();
  for (const [name, field] of shape.fields) {
    const kept = directOnly(field);
    if (kept !== undefined) fields.set(name, kept);
  }
  return fields.size === 0 ? undefined : { fields };
}

function signature(shape: Shape): string {
  if (shape === undefined) return "";
  if ("why" in shape) return `${shape.direct ? "d" : "w"}:${shape.why}`;
  const fields = [...shape.fields].sort(([a], [b]) => a.localeCompare(b));
  return `{${fields.map(([name, field]) => `${name}=${signature(field)}`).join(",")}}`;
}

function through(why: string, local: string): string {
  return why.split(" <- ").length > 4 ? why : `${why} <- ${local}`;
}

function envFor(layout: Layout, unit: Comp, params?: ReadonlyMap<string, Shape>): Env {
  const given = params ?? layout.layoutProps.get(unit.id) ?? new Map<string, Shape>();
  const key = `${unit.id}|${[...given]
    .map(([name, shape]) => `${name}:${signature(shape)}`)
    .sort()
    .join(";")}`;
  return { key, params: given, unit };
}

function shapeOf(layout: Layout, node: ts.Node | undefined, env: Env): Shape {
  if (node === undefined) return undefined;
  let byEnv = layout.shapeMemo.get(node);
  if (byEnv === undefined) {
    byEnv = new Map();
    layout.shapeMemo.set(node, byEnv);
  }
  if (byEnv.has(env.key)) {
    const known = byEnv.get(env.key);
    return known === "pending" ? undefined : known;
  }
  byEnv.set(env.key, "pending");
  const shape = computeShape(layout, node, env);
  byEnv.set(env.key, shape);
  return shape;
}

function firstWhy(layout: Layout, nodes: readonly (ts.Node | undefined)[], env: Env): Shape {
  return pick(nodes.map((node) => shapeOf(layout, node, env)));
}

function isNothing(node: ts.Node): boolean {
  let inner = node;
  while (
    ts.isParenthesizedExpression(inner) ||
    ts.isAsExpression(inner) ||
    ts.isSatisfiesExpression(inner) ||
    ts.isNonNullExpression(inner) ||
    ts.isTypeAssertionExpression(inner) ||
    ts.isPartiallyEmittedExpression(inner)
  ) {
    inner = inner.expression;
  }
  return (
    (ts.isIdentifier(inner) && inner.text === "undefined") ||
    inner.kind === ts.SyntaxKind.NullKeyword ||
    ts.isVoidExpression(inner)
  );
}

function computeShape(layout: Layout, node: ts.Node, env: Env): Shape {
  if (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isAwaitExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isSpreadElement(node)
  ) {
    return shapeOf(layout, node.expression, env);
  }
  if (ts.isJsxExpression(node)) return shapeOf(layout, node.expression, env);
  if (isLayoutRead(layout, node)) {
    return { direct: true, why: `${brief(node, 70)} @${shortWhere(node)}` };
  }
  if (ts.isIdentifier(node)) return identShape(layout, node, env);
  if (ts.isPropertyAccessExpression(node)) {
    if (env.unit.cls !== undefined && isThis(node, "props")) {
      return env.params.size === 0 ? undefined : { fields: env.params };
    }
    return select(shapeOf(layout, node.expression, env), [node.name.text]);
  }
  if (ts.isElementAccessExpression(node)) {
    return firstWhy(layout, [node.expression, node.argumentExpression], env);
  }
  if (ts.isCallExpression(node)) return callShape(layout, node, env);
  if (ts.isConditionalExpression(node)) {
    const condition = shapeOf(layout, node.condition, env);
    const why = whyOf(condition);
    if (why !== undefined) {
      const presence = isNothing(node.whenTrue) || isNothing(node.whenFalse);
      const direct = condition !== undefined && "why" in condition && condition.direct;
      return { direct: direct && !presence, why };
    }
    return merge(shapeOf(layout, node.whenTrue, env), shapeOf(layout, node.whenFalse, env));
  }
  if (ts.isBinaryExpression(node)) {
    const kind = node.operatorToken.kind;
    if (kind >= ts.SyntaxKind.FirstAssignment && kind <= ts.SyntaxKind.LastAssignment) {
      return undefined;
    }
    const left = shapeOf(layout, node.left, env);
    const right = shapeOf(layout, node.right, env);
    const either = pick([left, right]);
    if (either !== undefined) return either;
    return CONDITIONAL_OPERATORS.has(kind) ? merge(left, right) : undefined;
  }
  if (ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) {
    return firstWhy(layout, [node.operand], env);
  }
  if (ts.isTypeOfExpression(node)) return firstWhy(layout, [node.expression], env);
  if (ts.isObjectLiteralExpression(node)) {
    let fields = new Map<string, Shape>();
    for (const property of node.properties) {
      if (ts.isPropertyAssignment(property)) {
        const shape = shapeOf(layout, property.initializer, env);
        if (shape !== undefined) fields.set(property.name.getText(), shape);
      } else if (ts.isShorthandPropertyAssignment(property)) {
        const shape = shapeOf(layout, property.name, env);
        if (shape !== undefined) fields.set(property.name.text, shape);
      } else if (ts.isSpreadAssignment(property)) {
        const shape = shapeOf(layout, property.expression, env);
        if (whyOf(shape) !== undefined) return shape;
        if (shape !== undefined && "fields" in shape) {
          const merged = merge({ fields }, shape);
          fields = merged !== undefined && "fields" in merged ? new Map(merged.fields) : fields;
        }
      }
    }
    return fields.size === 0 ? undefined : { fields };
  }
  if (ts.isArrayLiteralExpression(node)) return firstWhy(layout, node.elements, env);
  if (ts.isTemplateExpression(node)) {
    return firstWhy(
      layout,
      node.templateSpans.map((span) => span.expression),
      env
    );
  }
  return undefined;
}

function bindingPath(name: ts.BindingName, target: ts.BindingElement): string[] | undefined {
  if (ts.isIdentifier(name)) return undefined;
  for (const [index, element] of name.elements.entries()) {
    if (ts.isOmittedExpression(element)) continue;
    const step = ts.isObjectBindingPattern(name)
      ? (element.propertyName ?? element.name).getText()
      : String(index);
    if (element === target) return [step];
    if (!ts.isIdentifier(element.name)) {
      const inner = bindingPath(element.name, target);
      if (inner !== undefined) return [step, ...inner];
    }
  }
  return undefined;
}

function paramKey(layout: Layout, ident: ts.Identifier, unit: Comp): string | undefined {
  const isHook = layout.hooks.has(unit.id);
  const params = unit.fn.parameters;
  for (let index = 0; index < params.length; index++) {
    const hit = bindingNamed(params[index].name, ident.text);
    if (hit === undefined) continue;
    if (hit === true) return isHook ? String(index) : "";
    let top: ts.BindingElement = hit;
    while (ts.isBindingElement(top.parent.parent)) top = top.parent.parent;
    const prop = (top.propertyName ?? top.name).getText();
    return isHook ? `${index}.${prop}` : prop;
  }
  return undefined;
}

function identShape(layout: Layout, ident: ts.Identifier, env: Env): Shape {
  const found = lookup(ident, env.unit);
  if (found.kind === "prop" || found.kind === "props-object") {
    const key =
      env.unit.cls === undefined
        ? paramKey(layout, ident, env.unit)
        : found.kind === "prop"
          ? found.prop
          : "";
    if (key === undefined) return undefined;
    if (key === "") return env.params.size === 0 ? undefined : { fields: env.params };
    return env.params.get(key);
  }
  if (found.kind === "local") {
    const init = found.decl.initializer;
    if (init === undefined) return undefined;
    const hook = calleeName(init);
    if (hook === "useState" || hook === "useReducer") {
      const path =
        found.element === undefined ? undefined : bindingPath(found.decl.name, found.element);
      return path?.[0] === "0" ? stateShape(layout, found.decl, ident.text, env) : undefined;
    }
    if (hook === "useRef" || hook === "useSyncExternalStore") return undefined;
    let shape = shapeOf(layout, init, env);
    if (found.element !== undefined) {
      shape = select(shape, bindingPath(found.decl.name, found.element) ?? []);
    }
    if (shape === undefined || !("why" in shape)) return shape;
    return { direct: shape.direct, why: through(shape.why, ident.text) };
  }
  if (found.kind === "param") {
    const fn = found.fn;
    const parent = fn.parent;
    if (
      ts.isCallExpression(parent) &&
      ts.isPropertyAccessExpression(parent.expression) &&
      parent.arguments.includes(fn as unknown as ts.Expression)
    ) {
      const why = whyOf(shapeOf(layout, parent.expression.expression, env));
      return why === undefined ? undefined : { direct: false, why: through(why, ident.text) };
    }
  }
  return undefined;
}

function guardOf(
  layout: Layout,
  node: ts.Node,
  env: Env
): { readonly condition: ts.Expression; readonly why: string } | undefined {
  let child = node;
  let current: ts.Node | undefined = node.parent;
  while (current !== undefined && child !== env.unit.fn) {
    let condition: ts.Expression | undefined;
    if (ts.isIfStatement(current) && child !== current.expression) condition = current.expression;
    else if (ts.isConditionalExpression(current) && child !== current.condition) {
      condition = current.condition;
    } else if (
      ts.isBinaryExpression(current) &&
      CONDITIONAL_OPERATORS.has(current.operatorToken.kind) &&
      child === current.right
    ) {
      condition = current.left;
    } else if (ts.isCaseClause(current)) condition = current.parent.parent.expression;
    if (condition !== undefined) {
      const why = whyOf(shapeOf(layout, condition, env));
      if (why !== undefined) return { condition, why };
    }
    if (ts.isBlock(current)) {
      for (const sibling of current.statements) {
        if (sibling === child) break;
        if (ts.isIfStatement(sibling) && containsReturn(sibling.thenStatement)) {
          const why = whyOf(shapeOf(layout, sibling.expression, env));
          if (why !== undefined) return { condition: sibling.expression, why };
        }
      }
    }
    child = current;
    current = current.parent;
  }
  return undefined;
}

function helperHolding(node: ts.Node, unit: Comp): ts.VariableDeclaration | undefined {
  let current: ts.Node | undefined = node.parent;
  while (current !== undefined && current !== unit.fn) {
    if (ts.isArrowFunction(current) || ts.isFunctionExpression(current)) {
      const holder: ts.Node =
        ts.isCallExpression(current.parent) && calleeName(current.parent) === "useCallback"
          ? current.parent.parent
          : current.parent;
      return ts.isVariableDeclaration(holder) && ts.isIdentifier(holder.name) ? holder : undefined;
    }
    current = current.parent;
  }
  return undefined;
}

function helperGuardOf(
  layout: Layout,
  node: ts.Node,
  env: Env
): { readonly condition: ts.Expression; readonly why: string } | undefined {
  const helper = helperHolding(node, env.unit);
  if (helper === undefined || !ts.isIdentifier(helper.name)) return undefined;
  for (const call of callsOf(helper.name.text, env.unit)) {
    const found = lookup(call.expression as ts.Identifier, env.unit);
    if (found.kind !== "local" || found.decl !== helper) continue;
    const guard = guardOf(layout, call, env);
    if (guard !== undefined) return guard;
  }
  return undefined;
}

function stateShape(layout: Layout, decl: ts.VariableDeclaration, state: string, env: Env): Shape {
  const init = decl.initializer as ts.CallExpression;
  const start = pick([shapeOf(layout, init.arguments[0], env)]);
  if (start !== undefined && "why" in start) {
    return { direct: start.direct, why: through(start.why, state) };
  }
  if (!ts.isArrayBindingPattern(decl.name)) return undefined;
  const setter = decl.name.elements[1];
  if (setter === undefined || ts.isOmittedExpression(setter) || !ts.isIdentifier(setter.name)) {
    return undefined;
  }
  for (const call of callsOf(setter.name.text, env.unit)) {
    const found = lookup(call.expression as ts.Identifier, env.unit);
    if (found.kind !== "local" || found.decl !== decl) continue;
    const value = pick([shapeOf(layout, call.arguments[0], env)]);
    if (value !== undefined && "why" in value) {
      return {
        direct: value.direct,
        why: `state ${state} @${shortWhere(decl)}, set at ${lineOf(call)} to ${value.why}`,
      };
    }
    const guard = guardOf(layout, call, env) ?? helperGuardOf(layout, call, env);
    if (guard !== undefined) {
      const under = brief(guard.condition, 70);
      return {
        direct: false,
        why: `state ${state} @${shortWhere(decl)}, set at ${lineOf(call)} under ${under}`,
      };
    }
  }
  return undefined;
}

function returnedShape(layout: Layout, fn: ts.Node | undefined, env: Env): Shape {
  const body =
    fn !== undefined &&
    (ts.isArrowFunction(fn) || ts.isFunctionExpression(fn) || ts.isFunctionDeclaration(fn))
      ? fn.body
      : undefined;
  if (body === undefined) return undefined;
  if (!ts.isBlock(body)) return shapeOf(layout, body, env);
  let shape: Shape;
  const visit = (node: ts.Node) => {
    if (node !== body && ts.isFunctionLike(node)) return;
    if (ts.isReturnStatement(node) && node.expression !== undefined) {
      shape = merge(shape, shapeOf(layout, node.expression, env));
    }
    ts.forEachChild(node, visit);
  };
  visit(body);
  return shape;
}

function hookCalled(layout: Layout, call: ts.CallExpression, unit: Comp): Comp | undefined {
  if (!ts.isIdentifier(call.expression) || call.expression.text === "useMediaQuery") {
    return undefined;
  }
  const id = resolveLocal(layout.program, unit.mod, call.expression.text);
  return id === undefined ? undefined : layout.hooks.get(id);
}

function hookArguments(
  layout: Layout,
  call: ts.CallExpression,
  hook: Comp,
  env: Env
): Map<string, Shape> {
  const params = new Map<string, Shape>();
  hook.fn.parameters.forEach((param, index) => {
    const shape = directOnly(shapeOf(layout, call.arguments[index], env));
    if (shape === undefined) return;
    if (ts.isIdentifier(param.name)) params.set(String(index), shape);
    else if (ts.isObjectBindingPattern(param.name)) {
      for (const element of param.name.elements) {
        const prop = (element.propertyName ?? element.name).getText();
        const field = select(shape, [prop]);
        if (field !== undefined) params.set(`${index}.${prop}`, field);
      }
    }
  });
  return params;
}

function callShape(layout: Layout, call: ts.CallExpression, env: Env): Shape {
  const name = calleeName(call);
  if (name === "useMemo") return returnedShape(layout, call.arguments[0], env);
  if (name === "useCallback" || name === "useRef" || name === "useEffect") return undefined;
  const hook = hookCalled(layout, call, env.unit);
  if (hook !== undefined) {
    const hookEnv = envFor(layout, hook, hookArguments(layout, call, hook, env));
    return returnedShape(layout, hook.fn, hookEnv);
  }
  const receiver = ts.isPropertyAccessExpression(call.expression)
    ? call.expression.expression
    : undefined;
  return firstWhy(layout, [receiver, ...call.arguments], env);
}

function readLayout(program: Program): Layout {
  const queries = new Map<string, string>();
  const hooks = new Map<string, Comp>();
  const unitByFn = new Map<ts.Node, Comp>(program.compByFn);
  for (const mod of program.mods.values()) {
    for (const [name, decl] of mod.decls) {
      if (/_QUERY$/.test(name) && ts.isVariableDeclaration(decl)) {
        const init = decl.initializer;
        if (init !== undefined && ts.isStringLiteralLike(init) && /width/.test(init.text)) {
          queries.set(name, init.text);
        }
      }
      if (!/^use[A-Z]/.test(name)) continue;
      const fn = componentFunction(decl);
      if (fn === undefined) continue;
      const hook: Comp = { fn, id: `${mod.rel}#${name}`, mod, name };
      hooks.set(hook.id, hook);
      unitByFn.set(fn, hook);
    }
  }
  const layout: Layout = {
    hooks,
    layoutProps: new Map(),
    program,
    queries,
    shapeMemo: new Map(),
    unitByFn,
  };
  for (let round = 0; round < 8; round++) {
    layout.shapeMemo = new Map();
    let changed = false;
    for (const [childId, uses] of program.usesById) {
      if (!program.comps.has(childId)) continue;
      for (const use of uses) {
        const parent = unitOf(layout, use.element);
        if (parent === undefined) continue;
        const env = envFor(layout, parent);
        const passed = new Map<string, Shape>();
        for (const property of attributesOf(use.element)?.properties ?? []) {
          if (ts.isJsxAttribute(property)) {
            const name = property.name.getText();
            const init = property.initializer;
            const value =
              init !== undefined && ts.isJsxExpression(init) ? init.expression : undefined;
            const shape = directOnly(shapeOf(layout, value, env));
            if (shape === undefined || name === "key") continue;
            passed.set(
              name,
              whyOf(shape) === undefined
                ? shape
                : {
                    direct: true,
                    why: `prop ${name}, passed ${brief(property, 70)} @${shortWhere(property)}`,
                  }
            );
          } else {
            const shape = directOnly(shapeOf(layout, property.expression, env));
            if (shape !== undefined && "fields" in shape) {
              for (const [name, field] of shape.fields) passed.set(name, field);
            }
          }
        }
        if (passed.size === 0) continue;
        const known = layout.layoutProps.get(childId) ?? new Map<string, Shape>();
        for (const [name, shape] of passed) {
          const merged = merge(known.get(name), shape);
          if (signature(merged) !== signature(known.get(name))) {
            known.set(name, merged);
            changed = true;
          }
        }
        layout.layoutProps.set(childId, known);
      }
    }
    if (!changed) break;
  }
  layout.shapeMemo = new Map();
  return layout;
}

interface Form {
  readonly at: string;
  readonly expression: string;
  readonly mount: string;
  readonly mounts: Set<string>;
  readonly unit: string;
  readonly why: string;
}

function classTexts(node: ts.Node): string[] {
  const found: string[] = [];
  const visit = (current: ts.Node) => {
    if (
      ts.isStringLiteral(current) ||
      ts.isNoSubstitutionTemplateLiteral(current) ||
      ts.isTemplateHead(current) ||
      ts.isTemplateMiddle(current) ||
      ts.isTemplateTail(current)
    ) {
      found.push(current.text);
    }
    ts.forEachChild(current, visit);
  };
  visit(node);
  return found;
}

function dialogWhy(layout: Layout, node: ts.Node, env: Env): string | undefined {
  let why: string | undefined;
  const visit = (current: ts.Node) => {
    if (why !== undefined) return;
    if (
      ts.isPropertyAccessExpression(current) &&
      current.name.text === "containerRef" &&
      ts.isIdentifier(current.expression)
    ) {
      const found = lookup(current.expression, env.unit);
      const init = found.kind === "local" ? found.decl.initializer : undefined;
      const options =
        init !== undefined && ts.isCallExpression(init) && calleeName(init) === "useDialog"
          ? init.arguments[0]
          : undefined;
      const open =
        options !== undefined && ts.isObjectLiteralExpression(options)
          ? options.properties.find(
              (property): property is ts.PropertyAssignment =>
                ts.isPropertyAssignment(property) && property.name.getText() === "open"
            )
          : undefined;
      const openWhy = whyOf(shapeOf(layout, open?.initializer, env));
      if (open !== undefined && openWhy !== undefined) {
        why = `a dialog (useDialog) open on ${brief(open.initializer, 60)}: ${openWhy}`;
      }
    }
    ts.forEachChild(current, visit);
  };
  visit(node);
  return why;
}

function elementForm(
  layout: Layout,
  opening: ts.JsxOpeningElement,
  env: Env
): { readonly shown: string; readonly why: string } | undefined {
  const names: string[] = [];
  const whys: string[] = [];
  for (const name of ["className", "role", "aria-modal", "ref"]) {
    const init = attribute(opening, name)?.initializer;
    if (init === undefined) continue;
    const value = ts.isJsxExpression(init) ? init.expression : init;
    if (value === undefined) continue;
    let why = name === "ref" ? dialogWhy(layout, value, env) : whyOf(shapeOf(layout, value, env));
    if (name === "className") {
      const responsive = classTexts(value).find((part) => RESPONSIVE_DISPLAY.test(part));
      if (responsive !== undefined) {
        const shown = `the stylesheet's responsive class "${responsive.trim()}"`;
        why = why === undefined ? shown : `${shown}; ${why}`;
      }
    }
    if (why === undefined) continue;
    names.push(name);
    whys.push(`${name}: ${why}`);
  }
  if (names.length === 0) return undefined;
  return { shown: `<${text(opening.tagName)} ${names.join(" ")}>`, why: whys.join(" | ") };
}

function firstFieldWhy(shape: Shape): string | undefined {
  if (shape === undefined) return undefined;
  if ("why" in shape) return shape.why;
  for (const field of shape.fields.values()) {
    const found = firstFieldWhy(field);
    if (found !== undefined) return found;
  }
  return undefined;
}

function acts(node: ts.Node): boolean {
  let found = false;
  const visit = (current: ts.Node) => {
    if (found) return;
    if (
      ts.isJsxElement(current) ||
      ts.isJsxSelfClosingElement(current) ||
      ts.isJsxFragment(current) ||
      ts.isCallExpression(current) ||
      ts.isArrowFunction(current) ||
      ts.isFunctionExpression(current) ||
      (ts.isIdentifier(current) && current.text !== "undefined") ||
      ts.isPropertyAccessExpression(current)
    ) {
      found = true;
      return;
    }
    ts.forEachChild(current, visit);
  };
  visit(node);
  return found;
}

export function readForms(trees: Trees): FormItem[] {
  const { program } = trees;
  const layout = readLayout(program);
  const forms = new Map<string, Form>();
  const unitMounts = new Map<string, Set<string>>();
  const wrapping = new Set<string>();
  const formKey = (node: ts.Node) => `${node.getSourceFile().fileName}:${node.getStart()}`;

  const addMounts = (id: string, mounts: Iterable<string>) => {
    const known = unitMounts.get(id) ?? new Set<string>();
    for (const mount of mounts) known.add(mount);
    unitMounts.set(id, known);
  };
  const addForm = (
    node: ts.Node,
    mounts: Iterable<string>,
    form: Omit<Form, "mounts">,
    wraps: boolean
  ) => {
    const key = formKey(node);
    if (wraps) wrapping.add(key);
    const known = forms.get(`${key} ${form.mount}`);
    if (known !== undefined) {
      for (const mount of mounts) known.mounts.add(mount);
      return;
    }
    forms.set(`${key} ${form.mount}`, { ...form, mounts: new Set(mounts) });
  };

  const readItems = (items: readonly Item[], mounts: readonly string[], mount: string) => {
    let gated = false;
    for (const item of items) {
      const node = item.node;
      if (node === undefined) continue;
      const unit = unitOf(layout, node) ?? item.unit;
      const env = envFor(layout, unit);
      if (item.kind === "element" && ts.isJsxOpeningElement(node)) {
        const found = elementForm(layout, node, env);
        if (found !== undefined) {
          const form = { at: item.at, expression: found.shown, mount, unit: unit.name };
          addForm(node, mounts, { ...form, why: found.why }, true);
        }
        continue;
      }
      const why = whyOf(shapeOf(layout, node, env));
      if (why === undefined) continue;
      gated = true;
      const form = { at: item.at, expression: item.expression, mount, unit: unit.name };
      addForm(node, mounts, { ...form, why }, true);
    }
    return gated;
  };

  const readProps = (
    element: ts.Node,
    parent: Comp,
    mounts: readonly string[],
    on: string,
    gated: boolean
  ) => {
    const env = envFor(layout, parent);
    for (const property of attributesOf(element)?.properties ?? []) {
      const value = ts.isJsxAttribute(property)
        ? property.initializer !== undefined && ts.isJsxExpression(property.initializer)
          ? property.initializer.expression
          : undefined
        : property.expression;
      const name = ts.isJsxAttribute(property) ? property.name.getText() : "(spread)";
      const read = shapeOf(layout, value, env);
      const shape = gated && name !== "key" ? directOnly(read) : read;
      if (shape === undefined) continue;
      const why =
        "why" in shape
          ? shape.why
          : `the fields ${[...shape.fields.keys()].join(", ")}: ${firstFieldWhy(shape) ?? ""}`;
      const form = { at: where(property), expression: text(property), mount: on };
      addForm(property, mounts, { ...form, unit: parent.name, why }, true);
    }
  };

  const readBranches = (unit: Comp, env: Env, mounts: readonly string[]) => {
    const visit = (node: ts.Node) => {
      let condition: ts.Expression | undefined;
      let shown = "";
      if (ts.isIfStatement(node)) {
        condition = node.expression;
        const returns = containsReturn(node.thenStatement) ? " return …" : "";
        shown = `if (${text(node.expression)})${returns}`;
      } else if (ts.isSwitchStatement(node)) {
        condition = node.expression;
        shown = `switch (${text(node.expression)})`;
      } else if (
        ts.isConditionalExpression(node) &&
        (acts(node.whenTrue) || acts(node.whenFalse)) &&
        !(ts.isJsxExpression(node.parent) && ts.isJsxAttribute(node.parent.parent))
      ) {
        condition = node.condition;
        shown = `(${text(node.condition)}) ? …`;
      } else if (
        ts.isBinaryExpression(node) &&
        CONDITIONAL_OPERATORS.has(node.operatorToken.kind) &&
        (ts.isJsxExpression(node.parent) || ts.isExpressionStatement(node.parent)) &&
        acts(node.right)
      ) {
        condition = node.left;
        shown = `${text(node.left)} ${node.operatorToken.getText()} …`;
      }
      if (condition !== undefined && !wrapping.has(formKey(condition))) {
        const why = whyOf(shapeOf(layout, condition, env));
        if (why !== undefined) {
          const form = { at: where(condition), expression: shown, mount: "-" };
          addForm(condition, mounts, { ...form, unit: unit.name, why }, false);
        }
      }
      ts.forEachChild(node, visit);
    };
    if (unit.fn.body !== undefined) visit(unit.fn.body);
  };

  for (const { element, host, name, walked } of trees.mounts) {
    addMounts(host.id, [name]);
    for (const receiver of walked.receivers) addMounts(receiver, [name]);
    const gated = readItems(walked.items, [name], name);
    readProps(element, host, [name], name, gated);
  }
  for (const edge of trees.edges) {
    const { parent, walked } = edge;
    if (parent === undefined || walked === undefined) continue;
    const hosts = [...edge.hosts];
    addMounts(parent.id, hosts);
    addMounts(edge.child.id, hosts);
    for (const receiver of walked.receivers) addMounts(receiver, hosts);
    const gated = readItems(walked.items, hosts, edge.child.name);
    readProps(edge.element, parent, hosts, edge.child.name, gated);
  }

  const hookWork: { hook: Comp; env: Env; mounts: readonly string[] }[] = [];
  const hooksRead = new Set<string>();
  const queueHooks = (unit: Comp, env: Env, mounts: readonly string[]) => {
    const visit = (node: ts.Node) => {
      if (ts.isCallExpression(node)) {
        const hook = hookCalled(layout, node, unit);
        if (hook !== undefined) {
          const hookEnv = envFor(layout, hook, hookArguments(layout, node, hook, env));
          hookWork.push({ env: hookEnv, hook, mounts });
        }
      }
      ts.forEachChild(node, visit);
    };
    if (unit.fn.body !== undefined) visit(unit.fn.body);
  };
  for (const [id, mountsAbove] of [...unitMounts]) {
    const unit = program.comps.get(id);
    if (unit === undefined) continue;
    const env = envFor(layout, unit);
    readBranches(unit, env, [...mountsAbove]);
    queueHooks(unit, env, [...mountsAbove]);
  }
  for (let work = hookWork.shift(); work !== undefined; work = hookWork.shift()) {
    addMounts(work.hook.id, work.mounts);
    const key = `${work.env.key}|${work.mounts.join(",")}`;
    if (hooksRead.has(key)) continue;
    hooksRead.add(key);
    readBranches(work.hook, work.env, work.mounts);
    queueHooks(work.hook, work.env, work.mounts);
  }

  return [...forms.values()].map((form) => ({
    at: form.at,
    expression: form.expression,
    host: form.unit,
    mount: form.mount,
    mounts: [...form.mounts],
    why: form.why,
  }));
}
