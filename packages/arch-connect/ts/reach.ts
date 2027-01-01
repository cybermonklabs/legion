import { dirname, relative, resolve } from "node:path";
import ts from "typescript";
import { type CallSite, type Calls, type Cut, settler } from "./settle";
import { type FunctionBody, functionName, hasBody } from "./values";

export interface OverReach {
  file: string;
  function: string;
  reason: string;
  programs: string[];
}
export interface Mark {
  program_settled: true;
  settled_why: string;
  branch: { file: string; line: number };
  set_at?: { file: string; line: number };
}
export interface Pruned extends Mark {
  ranges?: (Mark & { start: number; end: number })[];
  lines?: number[];
}
export interface Reached {
  byFunction: Record<string, string[]>;
  overReach: OverReach[];
  collisions: number;
  pruned: Record<string, Record<string, Pruned>>;
}
export interface ReachEntry {
  file: string;
  calls?: "default" | "all";
}

type Body = FunctionBody | ts.SourceFile | ts.ClassLikeDeclaration;
interface Demand {
  name: string;
  receiver: ts.Type | undefined;
  reason?: string;
  origin?: Body;
  accessors?: true;
  call?: ts.CallExpression;
  calls?: CallSite[];
  matched?: FunctionBody[];
}
interface CallDemand {
  signatures: readonly ts.Signature[] | undefined;
  reason?: string;
  origin?: Body;
}
type Use =
  | { kind: "reach"; called?: true }
  | { kind: "flow"; param: ts.Symbol }
  | { kind: "member"; object: ts.ObjectLiteralExpression; name: string }
  | { kind: "live" }
  | Stored;
type Stored = { kind: "stored"; collection: ts.Symbol; at: ts.Node };
interface Summary {
  reach: Set<FunctionBody>;
  called: Set<FunctionBody>;
  values: { fn: FunctionBody; use: Use }[];
  params: { param: ts.Symbol; use: Use }[];
  classes: Set<ts.ClassLikeDeclaration>;
  demands: Demand[];
  calls: CallDemand[];
  objects: ts.ObjectLiteralExpression[];
  loads: ts.SourceFile[];
  over: { fn: FunctionBody; reason: string }[];
  sites: { fn: FunctionBody; call: ts.CallExpression | ts.NewExpression }[];
  takes: ts.Symbol[];
}
interface Walk {
  reached: Set<Body>;
  origin: Map<Body, Body | undefined>;
  sites: Map<FunctionBody, CallSite[]>;
  otherwise: Set<Body>;
  why: Map<Body, string>;
  keyOf: (body: Body | undefined) => string;
  storedAt: Map<Body, Stored>;
}
interface Plan {
  skip: Map<Body, Set<ts.Node>>;
  cuts: Map<Body, Cut[]>;
}
type Place =
  | { kind: "call" | "none" | "reach" }
  | { kind: "store"; holder: ts.Node; exact: boolean }
  | { kind: "default"; parameter: ts.ParameterDeclaration }
  | { kind: "assign"; target: ts.Expression }
  | { kind: "arg"; call: ts.CallExpression | ts.NewExpression; index: number; exact: boolean }
  | { kind: "member"; object: ts.ObjectLiteralExpression; name: string };

export function workerFile(node: ts.Node, fileName: string): string | undefined {
  if (
    !ts.isNewExpression(node) ||
    !ts.isIdentifier(node.expression) ||
    !["Worker", "SharedWorker"].includes(node.expression.text)
  )
    return undefined;
  const url = node.arguments?.[0];
  if (
    !url ||
    !ts.isNewExpression(url) ||
    !ts.isIdentifier(url.expression) ||
    url.expression.text !== "URL"
  )
    return undefined;
  const [path, base] = url.arguments ?? [];
  if (
    !path ||
    !ts.isStringLiteralLike(path) ||
    !base ||
    !ts.isPropertyAccessExpression(base) ||
    !ts.isMetaProperty(base.expression) ||
    base.name.text !== "url"
  )
    return undefined;
  return resolve(dirname(fileName), path.text);
}

function strip(node: ts.Expression): ts.Expression {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node)
  ) {
    node = node.expression;
  }
  return node;
}

function isStatic(member: ts.ClassElement): boolean {
  return (
    ts.canHaveModifiers(member) &&
    (ts.getModifiers(member) ?? []).some(
      (modifier) => modifier.kind === ts.SyntaxKind.StaticKeyword
    )
  );
}

function memberName(name: ts.PropertyName | ts.BindingName | undefined): string | undefined {
  if (
    !name ||
    ts.isComputedPropertyName(name) ||
    ts.isObjectBindingPattern(name) ||
    ts.isArrayBindingPattern(name)
  )
    return undefined;
  return ts.isIdentifier(name) ||
    ts.isPrivateIdentifier(name) ||
    ts.isStringLiteralLike(name) ||
    ts.isNumericLiteral(name)
    ? name.text
    : undefined;
}

const NONE: Place = { kind: "none" };
const REACH: Place = { kind: "reach" };

function place(node: ts.Expression): Place {
  let child: ts.Node = node;
  let exact = true;
  for (let parent = child.parent; parent; child = parent, parent = parent.parent) {
    if (
      ts.isParenthesizedExpression(parent) ||
      ts.isAsExpression(parent) ||
      ts.isSatisfiesExpression(parent) ||
      ts.isNonNullExpression(parent) ||
      ts.isTypeAssertionExpression(parent) ||
      ts.isAwaitExpression(parent)
    )
      continue;
    if (ts.isConditionalExpression(parent)) {
      if (parent.condition === child) return NONE;
      continue;
    }
    if (ts.isBinaryExpression(parent)) {
      const op = parent.operatorToken.kind;
      if (op === ts.SyntaxKind.QuestionQuestionToken || op === ts.SyntaxKind.BarBarToken) continue;
      if (op === ts.SyntaxKind.AmpersandAmpersandToken || op === ts.SyntaxKind.CommaToken) {
        if (parent.left === child) return NONE;
        continue;
      }
      if (op >= ts.SyntaxKind.FirstAssignment && op <= ts.SyntaxKind.LastAssignment) {
        return parent.right === child ? { kind: "assign", target: parent.left } : NONE;
      }
      return NONE;
    }
    if (ts.isArrayLiteralExpression(parent) || ts.isSpreadElement(parent)) {
      exact = false;
      continue;
    }
    if (ts.isCallExpression(parent) || ts.isNewExpression(parent)) {
      if (parent.expression === child) return exact ? { kind: "call" } : REACH;
      return {
        kind: "arg",
        call: parent,
        index: parent.arguments?.indexOf(child as ts.Expression) ?? -1,
        exact,
      };
    }
    if (ts.isTaggedTemplateExpression(parent))
      return parent.tag === child ? { kind: "call" } : NONE;
    if (ts.isPropertyAssignment(parent)) {
      const name = memberName(parent.name);
      if (parent.initializer !== child) return NONE;
      return name !== undefined && ts.isObjectLiteralExpression(parent.parent)
        ? { kind: "member", object: parent.parent, name }
        : REACH;
    }
    if (ts.isPropertyAccessExpression(parent)) {
      return parent.expression === child && ["call", "apply", "bind"].includes(parent.name.text)
        ? REACH
        : NONE;
    }
    if (ts.isParameter(parent) && parent.initializer === child)
      return { kind: "default", parameter: parent };
    if (
      ts.isVariableDeclaration(parent) ||
      ts.isParameter(parent) ||
      ts.isPropertyDeclaration(parent) ||
      ts.isBindingElement(parent) ||
      ts.isReturnStatement(parent) ||
      (ts.isArrowFunction(parent) && parent.body === child)
    )
      return { kind: "store", holder: parent, exact };
    if (
      ts.isExportAssignment(parent) ||
      ts.isTypeOfExpression(parent) ||
      ts.isPrefixUnaryExpression(parent) ||
      ts.isPostfixUnaryExpression(parent) ||
      ts.isVoidExpression(parent) ||
      ts.isDeleteExpression(parent) ||
      ts.isTemplateSpan(parent) ||
      ts.isElementAccessExpression(parent) ||
      ts.isExpressionStatement(parent) ||
      ts.isIfStatement(parent) ||
      ts.isWhileStatement(parent) ||
      ts.isDoStatement(parent) ||
      ts.isForStatement(parent) ||
      ts.isSwitchStatement(parent) ||
      ts.isCaseClause(parent)
    )
      return NONE;
    return REACH;
  }
  return REACH;
}

export function placeFunctions(
  program: ts.Program,
  root: string,
  resolved: ReadonlyMap<string, ReadonlyMap<string, string>>,
  entries: readonly ReachEntry[],
  loads: (source: ts.SourceFile, live: boolean) => { files: Set<string> },
  programId: (file: string) => string,
  trace?: Map<string, Map<string, string>>
): Reached {
  const checker = program.getTypeChecker();
  const external = (node: ts.Node) => {
    const file = node.getSourceFile();
    return (
      file.isDeclarationFile ||
      file.fileName.includes("/node_modules/") ||
      relative(root, file.fileName).startsWith("..")
    );
  };
  const where = (node: ts.Node) => {
    const source = node.getSourceFile();
    return `${relative(root, source.fileName)}:${source.getLineAndCharacterOfPosition(node.getStart()).line + 1}`;
  };
  const aliased = (symbol: ts.Symbol | undefined) =>
    symbol && symbol.flags & ts.SymbolFlags.Alias ? checker.getAliasedSymbol(symbol) : symbol;
  const stored = (declaration: ts.Declaration, depth = 0): FunctionBody | undefined => {
    if (hasBody(declaration)) return declaration;
    if (
      depth > 3 ||
      !(
        ts.isVariableDeclaration(declaration) ||
        ts.isPropertyDeclaration(declaration) ||
        ts.isPropertyAssignment(declaration)
      ) ||
      !declaration.initializer
    )
      return undefined;
    const value = strip(declaration.initializer);
    if (hasBody(value)) return value;
    if (!ts.isIdentifier(value) && !ts.isPropertyAccessExpression(value)) return undefined;
    for (const target of aliased(checker.getSymbolAtLocation(value))?.declarations ?? []) {
      const fn = external(target) ? undefined : stored(target, depth + 1);
      if (fn) return fn;
    }
    return undefined;
  };
  const parameterOf = (declaration: ts.Declaration): ts.Symbol | undefined =>
    ts.isParameter(declaration) &&
    ts.isIdentifier(declaration.name) &&
    hasBody(declaration.parent) &&
    !external(declaration)
      ? checker.getSymbolAtLocation(declaration.name)
      : undefined;
  const addMember = (members: Map<string, FunctionBody[]>, name: string, fn: FunctionBody) => {
    const list = members.get(name) ?? [];
    if (!list.includes(fn)) list.push(fn);
    members.set(name, list);
  };
  const objectMembers = new Map<ts.ObjectLiteralExpression, Map<string, FunctionBody[]>>();
  const membersOfObject = (object: ts.ObjectLiteralExpression) => {
    let members = objectMembers.get(object);
    if (members) return members;
    objectMembers.set(object, (members = new Map()));
    for (const property of object.properties) {
      if ((!ts.isMethodDeclaration(property) && !ts.isAccessor(property)) || !hasBody(property))
        continue;
      const name = memberName(property.name);
      if (name !== undefined) addMember(members, name, property);
      if (ts.isGetAccessor(property)) addMember(members, "(get)", property);
    }
    return members;
  };
  const baseClasses = (
    cls: ts.ClassLikeDeclaration
  ): { inRepo: ts.ClassLikeDeclaration[]; library: boolean } => {
    const inRepo: ts.ClassLikeDeclaration[] = [];
    let library = false;
    for (const clause of cls.heritageClauses ?? []) {
      if (clause.token !== ts.SyntaxKind.ExtendsKeyword) continue;
      for (const type of clause.types) {
        const declarations =
          aliased(checker.getSymbolAtLocation(type.expression))?.declarations ?? [];
        if (!declarations.length) library = true;
        for (const declaration of declarations) {
          if (external(declaration)) library = true;
          else if (ts.isClassLike(declaration)) inRepo.push(declaration);
        }
      }
    }
    return { inRepo, library };
  };
  const classMembers = new Map<ts.ClassLikeDeclaration, Map<string, FunctionBody[]>>();
  const membersOfClass = (cls: ts.ClassLikeDeclaration): Map<string, FunctionBody[]> => {
    let members = classMembers.get(cls);
    if (members) return members;
    classMembers.set(cls, (members = new Map()));
    for (const base of baseClasses(cls).inRepo) {
      for (const [name, fns] of membersOfClass(base)) members.set(name, [...fns]);
    }
    const own = new Map<string, FunctionBody[]>();
    for (const member of cls.members) {
      if (ts.isConstructorDeclaration(member) || isStatic(member)) continue;
      const name = memberName(member.name);
      const fn = name === undefined ? undefined : stored(member);
      if (name !== undefined && fn) addMember(own, name, fn);
      if (fn && ts.isGetAccessor(member)) addMember(members, "(get)", fn);
    }
    for (const [name, fns] of own) members.set(name, fns);
    return members;
  };
  const instanceType = (cls: ts.ClassLikeDeclaration) => {
    const symbol = cls.name ? checker.getSymbolAtLocation(cls.name) : undefined;
    return symbol ? checker.getDeclaredTypeOfSymbol(symbol) : checker.getTypeAtLocation(cls);
  };
  const brief = (node: ts.Node) => {
    const text = node.getText().replace(/\s+/g, " ");
    return text.length > 60 ? `${text.slice(0, 59)}…` : text;
  };
  const receiver = (type: ts.Type): ts.Type | undefined => {
    let at: ts.Type | undefined = checker.getNonNullableType(type);
    if (at.flags & ts.TypeFlags.TypeParameter) at = checker.getBaseConstraintOfType(at);
    if (!at || at.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown | ts.TypeFlags.Never))
      return undefined;
    return at;
  };
  const declaring = (type: ts.Type, name: string): ts.Type => {
    if (!type.isIntersection()) return type;
    const parts = type.types.filter((part) => part.getProperty(name) !== undefined);
    return parts.length === 1 ? parts[0] : type;
  };
  const callable = (type: ts.Type): boolean =>
    (type.flags & ts.TypeFlags.Any) !== 0 ||
    checker.getNonNullableType(type).getCallSignatures().length > 0 ||
    (type.isUnion() && type.types.some((part) => part.getCallSignatures().length > 0));
  const scalar =
    ts.TypeFlags.StringLike |
    ts.TypeFlags.NumberLike |
    ts.TypeFlags.BooleanLike |
    ts.TypeFlags.BigIntLike |
    ts.TypeFlags.EnumLike |
    ts.TypeFlags.ESSymbolLike |
    ts.TypeFlags.VoidLike |
    ts.TypeFlags.Null |
    ts.TypeFlags.Undefined;
  const propertyType = (type: ts.Type, name: string) => {
    const property = type.getProperty(name);
    return property ? checker.getTypeOfSymbol(property) : undefined;
  };
  const escaping = (
    argument: ts.Type,
    parameter: ts.Type | undefined,
    out: Demand[],
    depth: number,
    seen: Set<ts.Type>,
    site: string
  ) => {
    const given = checker.getNonNullableType(argument);
    if (depth > 3 || given.flags & scalar || seen.has(given)) return;
    seen.add(given);
    const at = receiver(given);
    if (parameter && parameter.flags & ts.TypeFlags.TypeParameter) {
      const constraint = checker.getBaseConstraintOfType(parameter);
      if (
        !constraint ||
        constraint === parameter ||
        constraint.flags & (ts.TypeFlags.Unknown | ts.TypeFlags.Any)
      )
        return;
    }
    const named = parameter && receiver(parameter);
    if (at && (at.isUnion() || at.isIntersection()) && !(at.flags & ts.TypeFlags.Boolean)) {
      for (const part of at.types) escaping(part, parameter, out, depth, seen, site);
      return;
    }
    if (at && (checker.isArrayType(at) || checker.isTupleType(at))) {
      const element = at.getNumberIndexType();
      const elementParameter =
        named && (checker.isArrayType(named) || checker.isTupleType(named))
          ? named.getNumberIndexType()
          : named;
      if (element) escaping(element, elementParameter, out, depth, seen, site);
      return;
    }
    const indexOnly =
      at !== undefined && !at.getProperties().length && !at.getCallSignatures().length;
    if (
      indexOnly &&
      (at.getSymbol()?.flags ?? 0) & ts.SymbolFlags.ObjectLiteral &&
      !checker.getIndexInfosOfType(at).length
    )
      return;
    const values = indexOnly ? checker.getIndexInfosOfType(at).map((info) => info.type) : [];
    const record = values.length > 0 && values.every((value) => receiver(value) !== undefined);

    const open = !at || (indexOnly && !record);
    const holder = open ? undefined : at;
    const reason = open
      ? `${at ? `a value of type ${checker.typeToString(at).slice(0, 60)}` : "an untyped value"} handed to library code at ${site}`
      : undefined;
    if (
      !named ||
      named.flags & ts.TypeFlags.NonPrimitive ||
      (!named.getProperties().length && !checker.getIndexInfosOfType(named).length)
    ) {
      if (holder && !callable(holder))
        for (const name of protocol) out.push({ name, receiver: holder });
      return;
    }
    const parts = (named.isUnionOrIntersection() ? named.types : [named]).filter(
      (part) => !(part.flags & scalar)
    );
    for (const part of parts) {
      for (const property of part.getProperties()) {
        const value = checker.getTypeOfSymbol(property);
        if (callable(value)) out.push({ name: property.name, receiver: holder, reason });
        else if (holder) {
          for (const inner of record ? values : [propertyType(holder, property.name)]) {
            if (inner && ours(inner)) escaping(inner, value, out, depth + 1, seen, site);
          }
        }
      }
      for (const info of checker.getIndexInfosOfType(part)) {
        if (callable(info.type)) out.push({ name: "*", receiver: holder, reason });
        else if (holder && info.type.flags & ts.TypeFlags.Unknown)
          for (const name of protocol) out.push({ name, receiver: holder });
        if (record)
          for (const inner of values)
            if (ours(inner)) escaping(inner, info.type, out, depth + 1, seen, site);
      }
    }
  };
  const ours = (type: ts.Type, depth = 0): boolean => {
    const at = checker.getNonNullableType(type);
    if (depth > 4) return false;
    if (at.isUnionOrIntersection()) return at.types.some((part) => ours(part, depth + 1));
    if (checker.isArrayType(at) || checker.isTupleType(at)) {
      const element = at.getNumberIndexType();
      return element !== undefined && element !== at && ours(element, depth + 1);
    }
    const symbol = at.aliasSymbol ?? at.getSymbol();
    if (!symbol) return false;
    if (symbol.flags & (ts.SymbolFlags.ObjectLiteral | ts.SymbolFlags.TypeLiteral)) return true;
    return (symbol.declarations ?? []).some((declaration) => !external(declaration));
  };
  const protocol = ["toJSON", "toString", "valueOf", "then", "(get)"];

  const genericMemo = new Map<ts.Type, boolean>();
  const generic = (type: ts.Type, depth = 0): boolean => {
    const known = genericMemo.get(type);
    if (known !== undefined) return known;
    genericMemo.set(type, false);
    let found =
      (type.flags &
        (ts.TypeFlags.TypeParameter |
          ts.TypeFlags.IndexedAccess |
          ts.TypeFlags.Conditional |
          ts.TypeFlags.Substitution |
          ts.TypeFlags.Index)) !==
      0;
    if (!found && depth < 4) {
      if (type.isUnionOrIntersection()) found = type.types.some((part) => generic(part, depth + 1));
      else if (type.flags & ts.TypeFlags.Object) {
        const object = type as ts.ObjectType;
        if (object.objectFlags & ts.ObjectFlags.Reference)
          found = checker
            .getTypeArguments(type as ts.TypeReference)
            .some((arg) => generic(arg, depth + 1));
        if (!found)
          found = type
            .getCallSignatures()
            .some(
              (signature) =>
                generic(signature.getReturnType(), depth + 1) ||
                signature
                  .getParameters()
                  .some((parameter) => generic(checker.getTypeOfSymbol(parameter), depth + 1))
            );
      }
    }
    genericMemo.set(type, found);
    return found;
  };
  const loose = (type: ts.Type) =>
    (type.flags & (ts.TypeFlags.Any | ts.TypeFlags.Unknown | ts.TypeFlags.Void)) !== 0 ||
    generic(type);
  const COLLECTIONS = new Set(["Map", "WeakMap", "Set", "WeakSet", "Array"]);
  const collectionMemo = new Map<ts.Symbol, boolean>();
  const collectionOf = (node: ts.Expression): ts.Symbol | undefined => {
    const value = strip(node);
    const name = ts.isIdentifier(value)
      ? value
      : ts.isPropertyAccessExpression(value)
        ? value.name
        : undefined;
    const symbol = name && checker.getSymbolAtLocation(name);
    if (!symbol) return undefined;
    let known = collectionMemo.get(symbol);
    if (known === undefined) {
      const declaration = symbol.valueDeclaration;
      const holder =
        declaration !== undefined &&
        (ts.isVariableDeclaration(declaration) || ts.isPropertyDeclaration(declaration));
      const target = holder
        ? checker.getNonNullableType(checker.getTypeOfSymbol(symbol)).getSymbol()
        : undefined;
      known = target !== undefined && COLLECTIONS.has(target.name);
      collectionMemo.set(symbol, known);
    }
    return known ? symbol : undefined;
  };
  const PUTS = new Set(["set", "add", "push", "unshift"]);
  const KEEPS = new Set([...PUTS, "has", "delete", "clear", "size", "length"]);
  const takenFrom = (id: ts.Identifier | ts.PrivateIdentifier): ts.Symbol | undefined => {
    const parent = id.parent;
    const node =
      ts.isPropertyAccessExpression(parent) && parent.name === id
        ? parent
        : ts.isIdentifier(id) && !("name" in parent && (parent as { name?: ts.Node }).name === id)
          ? id
          : undefined;
    if (!node) return undefined;
    const user = node.parent;
    if (
      ts.isPropertyAccessExpression(user) &&
      user.expression === node &&
      KEEPS.has(user.name.text)
    )
      return undefined;
    return collectionOf(node);
  };
  const assignable = new Map<ts.Type, Map<ts.Type, boolean>>();
  const fits = (source: ts.Type, target: ts.Type | undefined) => {
    if (!target) return true;
    let row = assignable.get(source);
    if (!row) assignable.set(source, (row = new Map()));
    let known = row.get(target);
    if (known === undefined) row.set(target, (known = checker.isTypeAssignableTo(source, target)));
    return known;
  };
  const required = (fn: FunctionBody) => {
    let count = 0;
    fn.parameters
      .filter((parameter) => !(ts.isIdentifier(parameter.name) && parameter.name.text === "this"))
      .forEach((parameter, index) => {
        if (!parameter.questionToken && !parameter.initializer && !parameter.dotDotDotToken)
          count = index + 1;
      });
    return count;
  };
  const restAt = (signature: ts.Signature) => {
    const declaration = signature.declaration;
    return (
      declaration !== undefined &&
      !ts.isJSDocSignature(declaration) &&
      declaration.parameters.some((parameter) => parameter.dotDotDotToken !== undefined)
    );
  };
  const callFits = new Map<FunctionBody, Map<ts.Signature, boolean>>();
  const fitsSignature = (fn: FunctionBody, target: ts.Signature): boolean => {
    let row = callFits.get(fn);
    if (!row) callFits.set(fn, (row = new Map()));
    const known = row.get(target);
    if (known !== undefined) return known;
    let result = true;
    const own = checker.getSignatureFromDeclaration(fn);
    if (own) {
      const count = target.getParameters().length;
      if (required(fn) > count && !restAt(target)) result = false;
      for (let index = 0; result && index < Math.min(count, own.getParameters().length); index++) {
        const mine = checker.getTypeOfSymbol(own.getParameters()[index]);
        const theirs = checker.getTypeOfSymbol(target.getParameters()[index]);
        if (loose(mine) || (theirs.flags & ts.TypeFlags.Any) !== 0 || generic(theirs)) continue;
        result = fits(theirs, mine);
      }
      const theirs = target.getReturnType();
      const mine = own.getReturnType();
      if (result && !loose(theirs) && !loose(mine)) {
        result =
          fits(mine, theirs) ||
          fits(checker.getAwaitedType(mine) ?? mine, checker.getAwaitedType(theirs) ?? theirs);
      }
    }
    row.set(target, result);
    return result;
  };

  const hostExports = (entry: ReachEntry): FunctionBody[] => {
    const start = program.getSourceFile(resolve(root, entry.file));
    const symbol = start && entry.calls ? checker.getSymbolAtLocation(start) : undefined;
    const fns: FunctionBody[] = [];
    for (const exported of symbol ? checker.getExportsOfModule(symbol) : []) {
      if (entry.calls === "default" && exported.name !== "default") continue;
      for (const declaration of aliased(exported)?.declarations ?? []) {
        const value = ts.isExportAssignment(declaration)
          ? strip(declaration.expression)
          : undefined;
        const fn = value ? (hasBody(value) ? value : undefined) : stored(declaration);
        if (fn) fns.push(fn);
        for (const target of value && !fn
          ? (aliased(checker.getSymbolAtLocation(value))?.declarations ?? [])
          : []) {
          const named = stored(target);
          if (named) fns.push(named);
        }
      }
    }
    return fns;
  };
  const hostCalled = new Set<ts.Node>(entries.flatMap(hostExports));
  const hostValue = (node: ts.Expression, depth = 0): boolean => {
    if (depth > 8) return false;
    const value = strip(node);
    if (ts.isAwaitExpression(value)) return hostValue(value.expression, depth + 1);
    if (
      ts.isPropertyAccessExpression(value) ||
      ts.isElementAccessExpression(value) ||
      ts.isCallExpression(value)
    ) {
      return hostValue(value.expression, depth + 1);
    }
    if (!ts.isIdentifier(value)) return false;
    let declaration: ts.Node | undefined = checker.getSymbolAtLocation(value)?.valueDeclaration;
    if (!declaration || external(declaration)) return false;
    while (
      ts.isBindingElement(declaration) ||
      ts.isObjectBindingPattern(declaration) ||
      ts.isArrayBindingPattern(declaration)
    ) {
      declaration = declaration.parent;
    }
    if (ts.isVariableDeclaration(declaration))
      return declaration.initializer !== undefined && hostValue(declaration.initializer, depth + 1);
    if (!ts.isParameter(declaration) || !hasBody(declaration.parent)) return false;
    const fn = declaration.parent;
    if (hostCalled.has(fn)) return true;
    const call = fn.parent;
    return (
      ts.isCallExpression(call) &&
      call.arguments.some((argument) => strip(argument) === fn) &&
      hostValue(call.expression, depth + 1)
    );
  };

  const summaries = new Map<Body, Summary>();
  const summarize = (body: Body, skip?: ReadonlySet<ts.Node>): Summary => {
    const known = skip ? undefined : summaries.get(body);
    if (known) return known;
    const out: Summary = {
      reach: new Set(),
      called: new Set(),
      values: [],
      params: [],
      classes: new Set(),
      demands: [],
      calls: [],
      objects: [],
      loads: [],
      over: [],
      sites: [],
      takes: [],
    };
    if (!skip) summaries.set(body, out);
    const demand = (name: string, on: ts.Expression, read: ts.Expression) => {
      const at = receiver(checker.getTypeAtLocation(on));
      if (!at) return;
      const kind = place(read).kind;
      const member = checker.getPropertyOfType(at, name);
      const value = member && checker.getTypeOfSymbolAtLocation(member, read);
      const accessors =
        kind === "none" || (kind !== "call" && value !== undefined && !callable(value));
      const call =
        ts.isCallExpression(read.parent) && read.parent.expression === read
          ? read.parent
          : undefined;
      out.demands.push({
        name,
        receiver: declaring(at, name),
        ...(accessors ? { accessors: true as const } : {}),
        ...(call ? { call } : {}),
      });
    };
    const signaturesOf = (call: ts.CallExpression | ts.NewExpression): ts.Signature[] => {
      const signature = checker.getResolvedSignature(call);
      if (signature?.declaration) return [signature];
      const type = checker.getTypeAtLocation(call.expression);
      return (type.isUnion() ? type.types : [type]).flatMap((part) =>
        (ts.isNewExpression(call)
          ? part.getConstructSignatures()
          : part.getCallSignatures()
        ).filter((each) => each.declaration)
      );
    };
    const implementation = (declaration: ts.Declaration): FunctionBody | undefined => {
      if (hasBody(declaration)) return declaration;
      if (
        !ts.isFunctionDeclaration(declaration) &&
        !ts.isMethodDeclaration(declaration) &&
        !ts.isConstructorDeclaration(declaration)
      )
        return undefined;
      const symbol = declaration.name ? checker.getSymbolAtLocation(declaration.name) : undefined;
      return symbol?.declarations?.find(hasBody) as FunctionBody | undefined;
    };
    const usesOf = (at: Place): Use[] => {
      switch (at.kind) {
        case "call":
          return [{ kind: "reach", called: true }];
        case "reach":
          return [{ kind: "reach" }];
        case "none":
          return [];
        case "store":
          if (
            at.exact &&
            (ts.isVariableDeclaration(at.holder) || ts.isPropertyDeclaration(at.holder)) &&
            (ts.isIdentifier(at.holder.name) || ts.isPrivateIdentifier(at.holder.name)) &&
            stored(at.holder) !== undefined
          )
            return [];
          return [{ kind: "live" }];
        case "default": {
          const param = parameterOf(at.parameter);
          return param ? [{ kind: "flow", param }] : [{ kind: "live" }];
        }
        case "member":
          out.objects.push(at.object);
          return [{ kind: "member", object: at.object, name: at.name }];
        case "assign": {
          const target = strip(at.target);
          if (ts.isIdentifier(target)) return [{ kind: "live" }];
          const name = ts.isPropertyAccessExpression(target)
            ? target.name
            : ts.isElementAccessExpression(target)
              ? target.argumentExpression
              : undefined;
          const declarations = name ? (checker.getSymbolAtLocation(name)?.declarations ?? []) : [];
          return declarations.length && !declarations.some(external)
            ? [{ kind: "live" }]
            : [{ kind: "reach" }];
        }
        case "arg": {
          const uses: Use[] = [];
          const callee = strip(at.call.expression);
          const collection =
            ts.isCallExpression(at.call) &&
            ts.isPropertyAccessExpression(callee) &&
            PUTS.has(callee.name.text)
              ? collectionOf(callee.expression)
              : undefined;
          if (collection) return [{ kind: "stored", collection, at: at.call }];
          const signatures = signaturesOf(at.call);
          if (!signatures.length || hostValue(at.call.expression)) return [{ kind: "reach" }];
          for (const signature of signatures) {
            const declaration = signature.declaration!;
            const fn = external(declaration) ? undefined : implementation(declaration);
            if (
              !fn &&
              !ts.isFunctionTypeNode(declaration) &&
              !ts.isCallSignatureDeclaration(declaration) &&
              !ts.isClassLike(declaration)
            ) {
              return [{ kind: "reach" }];
            }
            const parameters =
              fn?.parameters.filter(
                (parameter) => !(ts.isIdentifier(parameter.name) && parameter.name.text === "this")
              ) ?? [];
            const parameter = parameters[Math.min(at.index, parameters.length - 1)];
            const symbol =
              parameter && at.exact && !parameter.dotDotDotToken
                ? parameterOf(parameter)
                : undefined;
            uses.push(symbol ? { kind: "flow", param: symbol } : { kind: "live" });
          }
          return uses;
        }
      }
    };
    const record = (fns: FunctionBody[], params: ts.Symbol[], uses: Use[]) => {
      for (const use of uses) {
        for (const fn of fns) {
          if (use.kind === "reach") (use.called ? out.called : out.reach).add(fn);
          else out.values.push({ fn, use });
        }
        for (const param of params) out.params.push({ param, use });
      }
    };
    const valuesOf = (symbol: ts.Symbol | undefined, created: boolean) => {
      const fns: FunctionBody[] = [];
      const params: ts.Symbol[] = [];
      for (const declaration of aliased(symbol)?.declarations ?? []) {
        if (external(declaration)) continue;
        const param = parameterOf(declaration);
        if (param) {
          params.push(param);
          continue;
        }
        const fn = stored(declaration);
        if (fn) fns.push(fn);
        else if (created && ts.isClassLike(declaration)) out.classes.add(declaration);
        else if (
          created &&
          ts.isVariableDeclaration(declaration) &&
          declaration.initializer &&
          ts.isClassExpression(strip(declaration.initializer))
        ) {
          out.classes.add(strip(declaration.initializer) as ts.ClassExpression);
        }
      }
      return { fns, params };
    };
    const directValue = (node: ts.Expression) => {
      const value = strip(node);
      if (hasBody(value)) return true;
      if (!ts.isIdentifier(value) && !ts.isPropertyAccessExpression(value)) return false;
      const symbol = checker.getSymbolAtLocation(ts.isIdentifier(value) ? value : value.name);
      return (aliased(symbol)?.declarations ?? []).some(
        (declaration) => !external(declaration) && stored(declaration) !== undefined
      );
    };
    const reference = (id: ts.Identifier | ts.PrivateIdentifier) => {
      const taken = takenFrom(id);
      if (taken) out.takes.push(taken);
      const parent = id.parent;
      if (ts.isShorthandPropertyAssignment(parent) && parent.name === id) {
        const { fns, params } = valuesOf(checker.getShorthandAssignmentValueSymbol(parent), true);
        record(fns, params, usesOf({ kind: "member", object: parent.parent, name: id.text }));
        return;
      }
      if (ts.isPropertyAccessExpression(parent) && parent.name === id) {
        demand(id.text, parent.expression, parent);
        const fns = (checker.getSymbolAtLocation(id)?.declarations ?? [])
          .filter((declaration) => !external(declaration))
          .map((declaration) => stored(declaration))
          .filter((fn): fn is FunctionBody => fn !== undefined);
        if (fns.length) record(fns, [], usesOf(place(parent)));
        return;
      }
      if ("name" in parent && (parent as { name?: ts.Node }).name === id) return;
      if (
        ts.isImportSpecifier(parent) ||
        ts.isExportSpecifier(parent) ||
        ts.isImportClause(parent) ||
        ts.isNamespaceImport(parent) ||
        ts.isQualifiedName(parent) ||
        (ts.isBindingElement(parent) && parent.propertyName === id) ||
        !ts.isIdentifier(id)
      )
        return;
      const created =
        !(ts.isPropertyAccessExpression(parent) && parent.expression === id) &&
        !ts.isExpressionWithTypeArguments(parent) &&
        !(
          ts.isBinaryExpression(parent) &&
          parent.operatorToken.kind === ts.SyntaxKind.InstanceOfKeyword &&
          parent.right === id
        );
      const { fns, params } = valuesOf(checker.getSymbolAtLocation(id), created);
      if (fns.length || params.length) record(fns, params, usesOf(place(id)));
    };
    const libraryParameter = (parameter: ts.ParameterDeclaration): boolean => {
      const fn = parameter.parent;
      if (!ts.isArrowFunction(fn) && !ts.isFunctionExpression(fn)) return false;
      const signature = checker.getContextualType(fn)?.getCallSignatures()[0];
      const passed = signature?.getParameters()[fn.parameters.indexOf(parameter)]?.valueDeclaration;
      return (
        passed !== undefined &&
        external(passed) &&
        ts.isParameter(passed) &&
        passed.type !== undefined &&
        ts.isFunctionTypeNode(passed.type)
      );
    };
    const libraryValue = (node: ts.Expression, depth = 0): boolean => {
      if (depth > 8) return false;
      const value = strip(node);
      if (ts.isAwaitExpression(value)) return libraryValue(value.expression, depth + 1);
      if (
        ts.isBinaryExpression(value) &&
        (value.operatorToken.kind === ts.SyntaxKind.QuestionQuestionToken ||
          value.operatorToken.kind === ts.SyntaxKind.BarBarToken)
      ) {
        const empty = (side: ts.Expression) =>
          ts.isArrayLiteralExpression(strip(side)) && strip(side).getChildCount() <= 2;
        return (
          (empty(value.left) || libraryValue(value.left, depth + 1)) &&
          (empty(value.right) || libraryValue(value.right, depth + 1))
        );
      }
      if (ts.isPropertyAccessExpression(value) || ts.isElementAccessExpression(value)) {
        const name = ts.isPropertyAccessExpression(value) ? value.name : value.argumentExpression;
        const declarations = checker.getSymbolAtLocation(name)?.declarations ?? [];
        if (declarations.length && declarations.every(external)) return true;
        return libraryValue(value.expression, depth + 1);
      }
      if (ts.isCallExpression(value)) {
        if (value.expression.kind === ts.SyntaxKind.ImportKeyword) {
          const specifier = value.arguments[0];
          const file =
            specifier && ts.isStringLiteralLike(specifier)
              ? resolved.get(value.getSourceFile().fileName)?.get(specifier.text)
              : undefined;
          const target = file ? program.getSourceFile(file) : undefined;
          return !target || external(target);
        }
        const declaration = checker.getResolvedSignature(value)?.declaration;
        if (declaration) return external(declaration) && !ts.isFunctionTypeNode(declaration);
        return libraryValue(value.expression, depth + 1);
      }
      if (!ts.isIdentifier(value)) return false;
      const symbol = checker.getSymbolAtLocation(value);
      if (symbol && symbol.flags & ts.SymbolFlags.Alias) {
        return !(checker.getAliasedSymbol(symbol).declarations ?? []).some(
          (declaration) => !external(declaration)
        );
      }
      let declaration: ts.Node | undefined = symbol?.valueDeclaration;
      if (!declaration || external(declaration)) return declaration !== undefined;
      if (ts.isParameter(declaration)) return libraryParameter(declaration);
      while (
        ts.isBindingElement(declaration) ||
        ts.isObjectBindingPattern(declaration) ||
        ts.isArrayBindingPattern(declaration)
      ) {
        declaration = declaration.parent;
      }
      if (!ts.isVariableDeclaration(declaration)) return false;
      if (declaration.initializer) return libraryValue(declaration.initializer, depth + 1);
      const loop = declaration.parent.parent;
      return ts.isForOfStatement(loop) && libraryValue(loop.expression, depth + 1);
    };
    const escape = (argument: ts.Expression, parameterType: ts.Type | undefined) => {
      if (libraryValue(argument)) return;
      const type = checker.getTypeAtLocation(argument);
      if (!directValue(argument) && type.getCallSignatures().length)
        out.calls.push({ signatures: type.getCallSignatures() });
      exports(type, `handed to library code at ${where(argument)}`);
      escaping(type, parameterType, out.demands, 0, new Set(), where(argument));
    };
    const exports = (type: ts.Type, reason: string) => {
      const symbol = type.getSymbol();
      if (!symbol || !(symbol.flags & ts.SymbolFlags.ValueModule)) return;
      for (const exported of checker.getExportsOfModule(symbol)) {
        for (const declaration of aliased(exported)?.declarations ?? []) {
          const fn = external(declaration) ? undefined : stored(declaration);
          if (fn) out.over.push({ fn, reason });
        }
      }
    };
    const computed = (node: ts.ElementAccessExpression) => {
      const type = checker.getTypeAtLocation(node.expression);
      const reason = `read as the computed member ${brief(node)} at ${where(node)}`;
      exports(type, reason);
      const at = receiver(type);
      if (
        !at ||
        checker.isArrayType(at) ||
        checker.isTupleType(at) ||
        at.flags & ts.TypeFlags.StringLike
      )
        return;
      if (checker.getIndexInfosOfType(at).some((info) => callable(info.type))) {
        out.demands.push({ name: "*", receiver: at, reason });
        return;
      }
      for (const property of at.getProperties()) {
        if (callable(checker.getTypeOfSymbolAtLocation(property, node)))
          out.demands.push({ name: property.name, receiver: at, reason });
      }
    };
    const call = (node: ts.CallExpression | ts.NewExpression) => {
      if (ts.isCallExpression(node) && node.expression.kind === ts.SyntaxKind.ImportKeyword) {
        const specifier = node.arguments[0];
        const file =
          specifier && ts.isStringLiteralLike(specifier)
            ? resolved.get(node.getSourceFile().fileName)?.get(specifier.text)
            : undefined;
        const target = file ? program.getSourceFile(file) : undefined;
        if (target) out.loads.push(target);
        return;
      }
      if (ts.isNewExpression(node)) {
        const worker = workerFile(node, node.getSourceFile().fileName);
        const target = worker ? program.getSourceFile(worker) : undefined;
        if (target) out.loads.push(target);
      }
      let head: ts.Expression = node.expression;
      while (ts.isParenthesizedExpression(head) || ts.isNonNullExpression(head))
        head = head.expression;
      const type = checker.getTypeAtLocation(head);
      const host = hostValue(head);
      const library = libraryValue(head) || host;
      if (ts.isCallExpression(node) && type.flags & ts.TypeFlags.Any && library) {
        for (const argument of node.arguments) escape(argument, undefined);
      } else if (ts.isCallExpression(node) && type.flags & ts.TypeFlags.Any) {
        const reason = `called as ${brief(head)}() on an untyped value at ${where(node)}`;
        if (ts.isPropertyAccessExpression(head))
          out.demands.push({ name: head.name.text, receiver: undefined, reason });
        else if (ts.isElementAccessExpression(head)) {
          out.demands.push({
            name: ts.isStringLiteralLike(head.argumentExpression)
              ? head.argumentExpression.text
              : "*",
            receiver: undefined,
            reason,
          });
        } else out.calls.push({ signatures: undefined, reason });
      }
      for (const signature of signaturesOf(node)) {
        const declaration = signature.declaration!;
        if (
          !library &&
          (ts.isFunctionTypeNode(declaration) ||
            ts.isCallSignatureDeclaration(declaration) ||
            ts.isConstructorTypeNode(declaration) ||
            ts.isJSDocFunctionType(declaration))
        ) {
          out.calls.push({ signatures: [signature] });
          continue;
        }
        const fn = external(declaration) ? undefined : implementation(declaration);
        if (!fn && !ts.isClassLike(declaration)) {
          const parameters = (
            external(declaration) && !ts.isJSDocSignature(declaration)
              ? (checker.getSignatureFromDeclaration(declaration as ts.SignatureDeclaration) ??
                signature)
              : signature
          ).getParameters();
          (node.arguments ?? []).forEach((argument, index) => {
            const parameter = parameters[Math.min(index, parameters.length - 1)];
            let type = parameter ? checker.getTypeOfSymbol(parameter) : undefined;
            const rest = parameter?.valueDeclaration;
            if (type && rest && ts.isParameter(rest) && rest.dotDotDotToken)
              type = type.getNumberIndexType() ?? type;
            escape(argument, type);
          });
          continue;
        }
        if (fn) out.sites.push({ fn, call: node });
        else if (ts.isClassLike(declaration as ts.Node))
          out.classes.add(declaration as ts.Node as ts.ClassLikeDeclaration);
      }
      if (ts.isNewExpression(node)) {
        for (const declaration of aliased(checker.getSymbolAtLocation(node.expression))
          ?.declarations ?? []) {
          if (external(declaration)) continue;
          const value =
            ts.isVariableDeclaration(declaration) && declaration.initializer
              ? strip(declaration.initializer)
              : undefined;
          if (ts.isClassLike(declaration)) out.classes.add(declaration);
          else if (value && ts.isClassExpression(value)) out.classes.add(value);
        }
      }
    };
    const definition = (cls: ts.ClassLikeDeclaration) => {
      for (const clause of cls.heritageClauses ?? []) {
        if (clause.token === ts.SyntaxKind.ExtendsKeyword)
          for (const type of clause.types) visit(type.expression);
      }
      for (const member of cls.members) {
        if (member.name && ts.isComputedPropertyName(member.name)) visit(member.name.expression);
        if (ts.isClassStaticBlockDeclaration(member)) visit(member.body);
        if (ts.isPropertyDeclaration(member) && member.initializer && isStatic(member))
          visit(member.initializer);
      }
    };
    const visit = (node: ts.Node): void => {
      if (skip?.has(node)) return;
      if (
        ts.isTypeNode(node) ||
        ts.isInterfaceDeclaration(node) ||
        ts.isTypeAliasDeclaration(node) ||
        ts.isImportDeclaration(node) ||
        ts.isExportDeclaration(node) ||
        ts.isModuleDeclaration(node)
      )
        return;
      if (node !== body && hasBody(node)) {
        if (ts.isFunctionExpression(node) || ts.isArrowFunction(node))
          record([node], [], usesOf(place(node)));
        return;
      }
      if (node !== body && ts.isClassLike(node)) {
        definition(node);
        return;
      }
      if (ts.isCallExpression(node) || ts.isNewExpression(node)) call(node);
      else if (ts.isIdentifier(node) || ts.isPrivateIdentifier(node)) reference(node);
      else if (ts.isObjectLiteralExpression(node) && membersOfObject(node).size)
        out.objects.push(node);
      else if (
        ts.isElementAccessExpression(node) &&
        ts.isStringLiteralLike(node.argumentExpression)
      )
        demand(node.argumentExpression.text, node.expression, node);
      else if (ts.isElementAccessExpression(node)) computed(node);
      else if (ts.isBindingElement(node) && ts.isObjectBindingPattern(node.parent)) {
        const name = memberName(node.propertyName ?? node.name);
        const at = receiver(checker.getTypeAtLocation(node.parent));
        const member = name !== undefined && at ? checker.getPropertyOfType(at, name) : undefined;
        const value = member && checker.getTypeOfSymbolAtLocation(member, node);
        if (name !== undefined && at) {
          out.demands.push({
            name,
            receiver: declaring(at, name),
            ...(value !== undefined && !callable(value) ? { accessors: true as const } : {}),
          });
        }
      }
      ts.forEachChild(node, visit);
    };
    if (ts.isSourceFile(body)) ts.forEachChild(body, visit);
    else if (ts.isClassLike(body)) {
      for (const member of body.members) {
        if (ts.isPropertyDeclaration(member) && member.initializer && !isStatic(member))
          visit(member.initializer);
      }
    } else {
      for (const parameter of body.parameters) {
        if (!ts.isIdentifier(parameter.name)) visit(parameter.name);
        if (parameter.initializer) visit(parameter.initializer);
        const symbol =
          ts.isConstructorDeclaration(body) && ts.isParameterPropertyDeclaration(parameter, body)
            ? parameterOf(parameter)
            : undefined;
        if (symbol) out.params.push({ param: symbol, use: { kind: "live" } });
      }
      visit(body.body);
    }
    return out;
  };

  const programs = new Map<ts.Node, Set<string>>();
  const over = new Map<string, OverReach>();
  const walk = (
    entry: ReachEntry,
    start: ts.SourceFile,
    id: string,
    plan: Plan | undefined
  ): Walk => {
    const reached = new Set<Body>();
    const origin = new Map<Body, Body | undefined>();
    const sites = new Map<FunctionBody, CallSite[]>();
    const otherwise = new Set<Body>();
    const storedAt = new Map<Body, Stored>();
    const stored = new Map<ts.Symbol, Set<FunctionBody>>();
    const taken = new Set<ts.Symbol>();
    const loaded = new Map<ts.SourceFile, boolean>();
    const work: Body[] = [];
    const why = new Map<Body, string>();
    let current: Body | undefined;
    const keyOf = (body: Body | undefined) =>
      !body
        ? "(entry)"
        : `${relative(root, body.getSourceFile().fileName)}#${
            ts.isSourceFile(body)
              ? "<module>"
              : ts.isClassLike(body)
                ? `class ${body.name?.text ?? "(anonymous)"}`
                : functionName(body)
          }`;
    const reach = (
      body: Body,
      cause?: () => string,
      from: Body | undefined = current,
      site = false
    ) => {
      if (!site) otherwise.add(body);
      if (reached.has(body)) return;
      reached.add(body);
      origin.set(body, from);
      if (trace && !plan) why.set(body, cause ? cause() : `reached from ${keyOf(current)}`);
      work.push(body);
    };
    const note = (fn: FunctionBody, reason: string) => {
      if (plan) return;
      const file = relative(root, fn.getSourceFile().fileName);
      const key = `${file}#${functionName(fn)}#${reason}`;
      const listed = over.get(key) ?? { file, function: functionName(fn), reason, programs: [] };
      if (!listed.programs.includes(id)) listed.programs.push(id);
      over.set(key, listed);
    };
    const addSite = (fn: FunctionBody, site: CallSite) => {
      const list = sites.get(fn) ?? [];
      sites.set(fn, list);
      list.push(site);
    };
    const run = (fns: Iterable<FunctionBody>, cause: Demand | CallDemand, what: string) => {
      const calls = "calls" in cause ? cause.calls : undefined;
      for (const fn of fns) {
        if (calls) {
          (cause as Demand).matched!.push(fn);
          for (const site of calls) addSite(fn, site);
        }
        reach(
          fn,
          () =>
            `${what}, used in ${keyOf(cause.origin)}${cause.reason ? ` (over-reach: ${cause.reason})` : ""}`,
          cause.origin,
          calls !== undefined
        );
        if (cause.reason) note(fn, cause.reason);
      }
    };

    const live: { node: ts.Node; type: ts.Type; members: Map<string, FunctionBody[]> }[] = [];
    const liveIndex = new Map<ts.Node, number>();
    const liveByName = new Map<string, number[]>();
    const demands = new Map<string, Demand[]>();
    const demandKeys = new Map<string, Map<ts.Type | string, Demand>>();
    const extras = new Map<ts.ObjectLiteralExpression, Map<string, FunctionBody[]>>();
    const match = (index: number, name: string, cause: Demand) => {
      const target = live[index];
      if (!fits(target.type, cause.receiver)) return;
      const what = `member ${name} of ${cause.receiver ? checker.typeToString(cause.receiver).slice(0, 100) : "an untyped value"}`;
      if (name === "*")
        for (const [member, fns] of target.members) {
          if (member !== "(get)") run(fns, cause, what);
        }
      else
        run(
          (target.members.get(name) ?? []).filter((fn) => !cause.accessors || ts.isAccessor(fn)),
          cause,
          what
        );
    };
    const indexName = (index: number, name: string) => {
      const list = liveByName.get(name) ?? [];
      if (!list.includes(index)) list.push(index);
      liveByName.set(name, list);
      for (const cause of demands.get(name) ?? []) match(index, name, cause);
    };
    const addDemand = (given: Demand) => {
      const keyName = `${given.name}${given.accessors ? " (accessors)" : ""}${given.call ? " (call)" : ""}`;
      const keys = demandKeys.get(keyName) ?? new Map<ts.Type | string, Demand>();
      demandKeys.set(keyName, keys);
      const key = given.receiver ?? "any";
      const known = keys.get(key);
      if (known) {
        if (given.call) {
          const site = { call: given.call, from: current! };
          known.calls!.push(site);
          for (const fn of known.matched!) addSite(fn, site);
        }
        return;
      }
      const cause: Demand = {
        ...given,
        origin: current,
        ...(given.call ? { calls: [{ call: given.call, from: current! }], matched: [] } : {}),
      };
      keys.set(key, cause);
      demands.set(cause.name, [...(demands.get(cause.name) ?? []), cause]);
      if (cause.name === "*") live.forEach((_target, index) => match(index, "*", cause));
      else for (const index of liveByName.get(cause.name) ?? []) match(index, cause.name, cause);
    };
    const addLive = (node: ts.Node, type: ts.Type, members: Map<string, FunctionBody[]>) => {
      if (liveIndex.has(node)) return;
      const index = live.push({ node, type, members }) - 1;
      liveIndex.set(node, index);
      for (const name of members.keys()) indexName(index, name);
      for (const cause of demands.get("*") ?? []) match(index, "*", cause);
    };
    const addObject = (object: ts.ObjectLiteralExpression) => {
      if (liveIndex.has(object)) return;
      const members = new Map<string, FunctionBody[]>();
      for (const [name, fns] of membersOfObject(object)) members.set(name, [...fns]);
      for (const [name, fns] of extras.get(object) ?? [])
        for (const fn of fns) addMember(members, name, fn);
      addLive(object, checker.getWidenedType(checker.getTypeAtLocation(object)), members);
    };
    const liveFns: FunctionBody[] = [];
    const liveFnSet = new Set<FunctionBody>();
    const calls: CallDemand[] = [];
    const callKeys = new Set<ts.Signature | string>();
    const callMatch = (fn: FunctionBody, cause: CallDemand) => {
      if (cause.signatures && !cause.signatures.some((signature) => fitsSignature(fn, signature)))
        return;
      run(
        [fn],
        cause,
        cause.signatures
          ? `called through ${checker.signatureToString(cause.signatures[0]).slice(0, 100)}`
          : "called through an untyped value"
      );
    };
    const addCall = (given: CallDemand) => {
      const keys = given.signatures ?? ["any"];
      if (keys.every((key) => callKeys.has(key))) return;
      keys.forEach((key) => callKeys.add(key));
      const cause = { ...given, origin: current };
      calls.push(cause);
      for (const fn of liveFns) callMatch(fn, cause);
    };
    const addLiveFn = (fn: FunctionBody) => {
      if (liveFnSet.has(fn)) return;
      liveFnSet.add(fn);
      liveFns.push(fn);
      for (const cause of calls) callMatch(fn, cause);
    };
    const bound = new Map<ts.Symbol, Set<FunctionBody>>();
    const paramUses = new Map<ts.Symbol, Use[]>();
    const apply = (fn: FunctionBody, use: Use) => {
      switch (use.kind) {
        case "reach":
          reach(fn);
          break;
        case "live":
          addLiveFn(fn);
          break;
        case "flow": {
          const set = bound.get(use.param) ?? new Set<FunctionBody>();
          bound.set(use.param, set);
          if (set.has(fn)) break;
          set.add(fn);
          for (const each of paramUses.get(use.param) ?? []) apply(fn, each);
          break;
        }
        case "stored": {
          if (!plan) {
            reach(fn);
            break;
          }
          if (!storedAt.has(fn)) storedAt.set(fn, use);
          const set = stored.get(use.collection) ?? new Set<FunctionBody>();
          stored.set(use.collection, set);
          set.add(fn);
          if (taken.has(use.collection)) reach(fn);
          break;
        }
        case "member": {
          const members = extras.get(use.object) ?? new Map<string, FunctionBody[]>();
          extras.set(use.object, members);
          if ((members.get(use.name) ?? []).includes(fn)) break;
          addMember(members, use.name, fn);
          const index = liveIndex.get(use.object);
          if (index !== undefined) {
            addMember(live[index].members, use.name, fn);
            indexName(index, use.name);
            for (const cause of demands.get("*") ?? []) match(index, "*", cause);
          }
          break;
        }
      }
    };
    const take = (collection: ts.Symbol) => {
      if (taken.has(collection)) return;
      taken.add(collection);
      for (const fn of stored.get(collection) ?? []) reach(fn);
    };
    const sameUse = (a: Use, b: Use) =>
      a.kind === b.kind &&
      (a.kind !== "flow" || a.param === (b as typeof a).param) &&
      (a.kind !== "stored" || a.collection === (b as typeof a).collection) &&
      (a.kind !== "member" ||
        (a.object === (b as typeof a).object && a.name === (b as typeof a).name));
    const addParamUse = (param: ts.Symbol, use: Use) => {
      const uses = paramUses.get(param) ?? [];
      if (uses.some((each) => sameUse(each, use))) return;
      uses.push(use);
      paramUses.set(param, uses);
      for (const fn of bound.get(param) ?? []) apply(fn, use);
    };
    const instantiate = (cls: ts.ClassLikeDeclaration) => {
      if (liveIndex.has(cls)) return;
      reach(cls);
      for (const member of cls.members)
        if (ts.isConstructorDeclaration(member) && hasBody(member)) reach(member);
      addLive(cls, instanceType(cls), membersOfClass(cls));
      const { inRepo, library } = baseClasses(cls);
      if (library) {
        const reason = `a method of ${cls.name?.text ?? "a class"}, whose base class is library code, at ${where(cls)}`;
        for (const [name, fns] of membersOfClass(cls))
          if (name !== "(get)")
            run(fns, { signatures: undefined, reason, origin: cls }, "a library base class's call");
      }
      for (const base of inRepo) instantiate(base);
    };
    const load = (source: ts.SourceFile, isLive: boolean) => {
      const queue: [ts.SourceFile, boolean][] = [[source, isLive]];
      while (queue.length) {
        const [next, nextLive] = queue.shift()!;
        const was = loaded.get(next);
        if (was === true || was === nextLive) continue;
        loaded.set(next, nextLive);
        if (external(next)) continue;
        reach(next, () => `loaded from ${keyOf(current)}`);
        for (const file of loads(next, nextLive).files) {
          const target = program.getSourceFile(file);
          if (target) queue.push([target, false]);
        }
      }
    };
    load(start, true);
    for (const fn of hostExports(entry)) reach(fn, () => "called by the host");
    while (work.length) {
      current = work.pop()!;
      const summary = summarize(current, plan?.skip.get(current));
      for (const { fn, call } of summary.sites) {
        addSite(fn, { call, from: current });
        reach(fn, undefined, current, true);
      }
      summary.called.forEach((fn) => reach(fn, undefined, current, true));
      summary.reach.forEach((fn) => reach(fn));
      summary.takes.forEach(take);
      summary.classes.forEach(instantiate);
      for (const source of summary.loads) load(source, true);
      summary.objects.forEach(addObject);
      for (const { fn, use } of summary.values) apply(fn, use);
      for (const { param, use } of summary.params) addParamUse(param, use);
      summary.demands.forEach(addDemand);
      summary.calls.forEach(addCall);
      for (const { fn, reason } of summary.over)
        run(
          [fn],
          { signatures: undefined, reason, origin: current },
          "a computed read of a module"
        );
    }
    return { reached, origin, sites, otherwise, why, keyOf, storedAt };
  };

  const settling = settler(checker);
  const settle = (first: Walk): Plan => {
    const calls = (fn: FunctionBody): Calls => ({
      sites: first.sites.get(fn) ?? [],
      otherwise: first.otherwise.has(fn),
    });
    const plan: Plan = { skip: new Map(), cuts: new Map() };
    for (const body of first.reached) {
      if (!hasBody(body)) continue;
      const cuts = settling.cuts(body, calls);
      if (!cuts.length) continue;
      plan.cuts.set(body, cuts);
      plan.skip.set(body, new Set(cuts.flatMap((cut) => [...cut.nodes])));
    }
    return plan;
  };
  const lineOf = (node: ts.Node, at: number) =>
    node.getSourceFile().getLineAndCharacterOfPosition(at).line + 1;
  const siteOf = (node: ts.Node) => ({
    file: relative(root, node.getSourceFile().fileName),
    line: lineOf(node, node.getStart()),
  });
  const cutWords = (cut: Cut) =>
    `the arm of the branch on ${brief(cut.test)} at ${where(cut.branch)}, which the arguments of every call here of the function holding it leave out${cut.setAt ? ` (as at ${where(cut.setAt)})` : ""}`;
  const cutMark = (cut: Cut): Mark => ({
    program_settled: true,
    settled_why: `runs in this program only through ${cutWords(cut)}`,
    branch: siteOf(cut.branch),
    ...(cut.setAt ? { set_at: siteOf(cut.setAt) } : {}),
  });
  const takeSites = new Map<ts.Symbol, ts.Node | undefined>();
  const takeSite = (collection: ts.Symbol) => {
    if (takeSites.has(collection)) return takeSites.get(collection);
    let found: ts.Node | undefined;
    const look = (node: ts.Node) => {
      if (found) return;
      if ((ts.isIdentifier(node) || ts.isPrivateIdentifier(node)) && takenFrom(node) === collection)
        found = node;
      else ts.forEachChild(node, look);
    };
    const declaration = collection.valueDeclaration;
    if (declaration) look(declaration.getSourceFile());
    takeSites.set(collection, found);
    return found;
  };
  const storeWords = (use: Stored) => {
    const take = takeSite(use.collection);
    return `the callback stored in ${use.collection.name} at ${where(use.at)}, which no code this program runs takes back out${take ? ` (the code at ${where(take)} that does is not run here)` : ""}`;
  };
  const within = (node: ts.Node, outer: ts.Node) =>
    ts.findAncestor(node, (up) => up === outer) !== undefined;
  const cutAt = (plan: Plan, body: Body, node: ts.Node) =>
    (plan.cuts.get(body) ?? []).find((cut) => cut.nodes.some((each) => within(node, each)));
  type Cause = { cut: Cut } | { stored: Stored };
  const causes = (lost: Body, first: Walk, last: Walk, plan: Plan): Cause[] | undefined => {
    const found = new Map<Cut | Stored, Cause>();
    const seen = new Set<Body>();
    const visit = (at: Body): boolean => {
      if (seen.has(at)) return true;
      seen.add(at);
      const outer = ts.isSourceFile(at) ? undefined : ts.findAncestor(at.parent, hasBody);
      if (outer && !last.reached.has(outer)) return visit(outer);
      const arm = outer && !ts.isFunctionDeclaration(at) ? cutAt(plan, outer, at) : undefined;
      if (arm) return found.set(arm, { cut: arm }), true;
      const kept = last.storedAt.get(at);
      if (kept && within(at, kept.at)) return found.set(kept, { stored: kept }), true;
      if (first.otherwise.has(at)) return false;
      return (first.sites.get(at as FunctionBody) ?? []).every((site) => {
        const from = site.from as Body;
        if (!last.reached.has(from)) return visit(from);
        const cut = cutAt(plan, from, site.call);
        if (cut) found.set(cut, { cut });
        return cut !== undefined;
      });
    };
    return visit(lost) ? [...found.values()] : undefined;
  };
  const explain = (lost: Body, first: Walk, last: Walk, plan: Plan): Mark => {
    const found = causes(lost, first, last, plan);
    if (!found) {
      return {
        program_settled: true,
        branch: siteOf(lost),
        settled_why: `this program does not reach it once the arms of branches that the arguments of its calls leave out, and the callbacks kept where no code it runs takes them back out, are left out (it was reached from ${first.keyOf(first.origin.get(lost))})`,
      };
    }
    const words = found.map((cause) =>
      "cut" in cause ? cutWords(cause.cut) : storeWords(cause.stored)
    );
    const [one] = found;
    const site =
      "cut" in one
        ? {
            branch: siteOf(one.cut.branch),
            ...(one.cut.setAt ? { set_at: siteOf(one.cut.setAt) } : {}),
          }
        : {
            branch: siteOf(takeSite(one.stored.collection) ?? one.stored.at),
            set_at: siteOf(one.stored.at),
          };
    return {
      program_settled: true,
      ...site,
      settled_why:
        words.length === 1
          ? `runs in this program only through ${words[0]}`
          : `runs in this program only through code it does not run: ${words.join("; ")}`,
    };
  };
  const pruned = new Map<string, Map<string, Pruned>>();
  const mark = (id: string, first: Walk, last: Walk, plan: Plan) => {
    const byKey = new Map<
      string,
      { bodies: number; lost: Mark[]; ranges: (Mark & { start: number; end: number })[] }
    >();
    for (const body of first.reached) {
      if (!hasBody(body)) continue;
      const key = `${relative(root, body.getSourceFile().fileName)}#${functionName(body)}`;
      const entry = byKey.get(key) ?? { bodies: 0, lost: [], ranges: [] };
      byKey.set(key, entry);
      entry.bodies++;
      if (!last.reached.has(body)) {
        const why = explain(body, first, last, plan);
        entry.lost.push(why);
        entry.ranges.push({
          ...why,
          start: lineOf(body, body.getStart()),
          end: lineOf(body, body.getEnd()),
        });
      } else {
        for (const cut of plan.cuts.get(body) ?? []) {
          const why = cutMark(cut);
          for (const node of cut.nodes)
            entry.ranges.push({
              ...why,
              start: lineOf(node, node.getStart()),
              end: lineOf(node, node.getEnd()),
            });
        }
      }
    }
    for (const [key, entry] of byKey) {
      if (!entry.ranges.length) continue;
      const marks = pruned.get(key) ?? new Map<string, Pruned>();
      pruned.set(key, marks);
      marks.set(
        id,
        entry.lost.length === entry.bodies
          ? entry.lost[0]
          : { ...entry.ranges[0], ranges: entry.ranges }
      );
    }
  };

  for (const entry of entries) {
    const start = program.getSourceFile(resolve(root, entry.file));
    if (!start) continue;
    const id = programId(entry.file);
    const first = walk(entry, start, id, undefined);
    let plan = settle(first);
    let last = walk(entry, start, id, plan);
    for (
      let next = settle(last);
      [...next.skip].some(([body, nodes]) =>
        [...nodes].some((node) => !plan.skip.get(body)?.has(node))
      );
      next = settle(last)
    ) {
      plan = next;
      last = walk(entry, start, id, plan);
    }
    mark(id, first, last, plan);
    for (const body of first.reached) {
      if (ts.isClassLike(body)) continue;
      const set = programs.get(body) ?? new Set<string>();
      set.add(id);
      programs.set(body, set);
    }
    if (trace)
      trace.set(id, new Map([...first.why].map(([body, line]) => [first.keyOf(body), line])));
  }

  const byFunction = new Map<string, Set<string>>();
  let collisions = 0;
  for (const source of program.getSourceFiles()) {
    if (external(source)) continue;
    const file = relative(root, source.fileName);
    const add = (node: ts.Node, name: string) => {
      const key = `${file}#${name}`;
      const set = byFunction.get(key);
      if (set) collisions++;
      const ids = set ?? new Set<string>();
      for (const id of programs.get(node) ?? []) ids.add(id);
      byFunction.set(key, ids);
    };
    add(source, "<module>");
    const visit = (node: ts.Node) => {
      if (hasBody(node)) add(node, functionName(node));
      ts.forEachChild(node, visit);
    };
    ts.forEachChild(source, visit);
  }
  return {
    byFunction: Object.fromEntries(
      [...byFunction]
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
        .map(([key, ids]) => [key, [...ids].sort()])
    ),
    overReach: [...over.values()]
      .map((entry) => ({ ...entry, programs: entry.programs.sort() }))
      .sort(
        (a, b) =>
          a.file.localeCompare(b.file) ||
          a.function.localeCompare(b.function) ||
          a.reason.localeCompare(b.reason)
      ),
    collisions,
    pruned: Object.fromEntries(
      [...pruned]
        .sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))
        .map(([key, marks]) => [
          key,
          Object.fromEntries([...marks].sort(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0))),
        ])
    ),
  };
}
