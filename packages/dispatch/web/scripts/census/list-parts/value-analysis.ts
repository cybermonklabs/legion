/** Local values, writes, holders and unread calls; all indexes and memos belong to one run. */
import ts from "typescript";
import type { ModuleIdentity } from "./module-identity";
import { fieldOf, functionOf, returned, unwrapped, walk } from "./syntax";

/** A field of an object, or undefined where the source does not spell it (an array position, a
 *  computed key, a spread), which stands for every field. */
type Key = string | undefined;
/** A call a name's value is handed to, which may change that value where this reader cannot
 *  see: the path of the part of the value it is handed, and the argument that hands it, or none
 *  where the call is a method of that part. */
export type Handed = { path: Key[]; call: ts.CallExpression; argument?: ts.Expression };
export interface ValueAnalysis {
  bound(name: ts.Identifier): ts.Expression[];
  callees(call: ts.CallExpression): ts.FunctionLikeDeclaration[];
  functionsOf(expression: ts.Expression): ts.FunctionLikeDeclaration[];
  handed(name: ts.Identifier, path?: Key[]): Handed[];
  selected(expression: ts.Expression, path: Key[], includeDeeper?: boolean): ts.Expression[];
  reactName(call: ts.CallExpression): string | undefined;
  resultCalls(name: ts.Identifier): ts.CallExpression[];
}
/** The object literal `this` stands for: the one that declares, directly, the method, getter or
 *  setter that is the nearest function around `this` other than an arrow. Any other `this`,
 *  including one inside a class, stays unresolved. */
export function thisObject(node: ts.Node): ts.ObjectLiteralExpression | undefined {
  if (node.kind !== ts.SyntaxKind.ThisKeyword) return undefined;
  const owner = ts.findAncestor(
    node.parent,
    (ancestor) =>
      ts.isClassLike(ancestor) || (ts.isFunctionLike(ancestor) && !ts.isArrowFunction(ancestor))
  );
  return owner &&
    (ts.isMethodDeclaration(owner) ||
      ts.isGetAccessorDeclaration(owner) ||
      ts.isSetAccessorDeclaration(owner)) &&
    ts.isObjectLiteralExpression(owner.parent)
    ? owner.parent
    : undefined;
}

export function valueAnalysis({ checker, origin }: ModuleIdentity): ValueAnalysis {
  /** The symbol `name` stands for: for a shorthand property (`{label}`), the variable it reads or
   *  writes, never the property. */
  const symbolOf = (name: ts.Identifier): ts.Symbol | undefined =>
    ts.isShorthandPropertyAssignment(name.parent) && name.parent.name === name
      ? checker.getShorthandAssignmentValueSymbol(name.parent)
      : checker.getSymbolAtLocation(name);
  const identifiersByText = new Map<ts.SourceFile, Map<string, ts.Identifier[]>>();
  /** The identifiers of `source` spelled `text`, indexed once per file. */
  const spelled = (source: ts.SourceFile, text: string): ts.Identifier[] => {
    let index = identifiersByText.get(source);
    if (!index) {
      const built = new Map<string, ts.Identifier[]>();
      walk(source, (node) => {
        if (!ts.isIdentifier(node)) return;
        const bucket = built.get(node.text);
        if (bucket) bucket.push(node);
        else built.set(node.text, [node]);
      });
      identifiersByText.set(source, built);
      index = built;
    }
    return index.get(text) ?? [];
  };
  const same = (one: Key, other: Key): boolean =>
    one === undefined || other === undefined || one === other;
  /** Whether two paths into one value agree as far as both go, so one holds the other. */
  const overlap = (one: Key[], other: Key[]): boolean =>
    one.slice(0, other.length).every((field, index) => same(field, other[index]));
  const usesMemo = new Map<ts.Symbol, ts.Identifier[]>();
  /** The places of its file that stand for the local `symbol`, read once per symbol. */
  const uses = (symbol: ts.Symbol): ts.Identifier[] => {
    const saved = usesMemo.get(symbol);
    if (saved !== undefined) return saved;
    const declaration = symbol.declarations?.[0];
    const found = declaration
      ? spelled(declaration.getSourceFile(), symbol.name).filter(
          (node) => symbolOf(node) === symbol
        )
      : [];
    usesMemo.set(symbol, found);
    return found;
  };
  /** The calls of the local `symbol` itself (`send(…)`). */
  const callsOf = (symbol: ts.Symbol): ts.CallExpression[] =>
    uses(symbol).flatMap((node) =>
      ts.isCallExpression(node.parent) && node.parent.expression === node ? [node.parent] : []
    );
  type Writes = {
    /** What is written to the name itself. */
    own: ts.Expression[];
    /** What is written inside the object it holds, with the path of the field written. */
    into: { path: Key[]; value: ts.Expression }[];
    /** The names its value is handed to: each holds at `at` what the name holds at `from`, so a
     *  write inside that value through the holder is a write inside the name's object. */
    holders: { symbol: ts.Symbol; at: Key[]; from: Key[] }[];
    /** The calls its value is handed to. */
    calls: Handed[];
  };
  const reactNames = new Map<ts.CallExpression, string | undefined>();
  /** The hook of React a call runs (`useMemo` for `useMemo(…)` or `React.useMemo(…)`), or
   *  undefined where its callee resolves to another module; read once per call. */
  const reactName = (call: ts.CallExpression): string | undefined => {
    if (reactNames.has(call)) return reactNames.get(call);
    const callee = unwrapped(call.expression);
    let name: string | undefined;
    if (ts.isPropertyAccessExpression(callee) && origin(callee.expression)?.module === "react")
      name = callee.name.text;
    else {
      const binding = origin(callee);
      name = binding?.module === "react" ? binding.name : undefined;
    }
    reactNames.set(call, name);
    return name;
  };
  /** Whether a call is `Object.assign` of the global `Object`, which no declaration of its file
   *  names. */
  const globalAssign = (call: ts.CallExpression): boolean => {
    const callee = unwrapped(call.expression);
    return (
      ts.isPropertyAccessExpression(callee) &&
      callee.name.text === "assign" &&
      ts.isIdentifier(callee.expression) &&
      callee.expression.text === "Object" &&
      !checker.getSymbolAtLocation(callee.expression)?.declarations?.length
    );
  };
  const writesMemo = new Map<ts.Symbol, Writes>();
  /** The writes of its file to the local `symbol` names, read from each place the name stands,
   *  through the fields read out of it and the arrays and objects it is written into: the right
   *  side of `=` or of a compound assignment to it, to a destructuring pattern holding it, or to a
   *  field inside it (`box.text = …`, `box[key] = …`), a default written in such a pattern, the
   *  value a for-in or for-of head writing it iterates, and each property of a later argument of
   *  `Object.assign` whose first argument it is (`Object.assign(box, {text: …})` writes its field
   *  text; a spread or an argument that is no object literal writes a field not spelled). A name
   *  its value is handed to, by a declaration, a parameter's default, an assignment or a for-of
   *  head iterating a value that holds it, is a holder, with the paths at which the two hold one
   *  value: `const alias = box` and `for (const alias of [box])` hold all of box,
   *  `({inner: alias} = box)` its field inner, and `const box = {inner}` holds inner in its field
   *  inner. Any other call the name or a field of it is handed to, as an argument (also inside an
   *  object or array literal) or as the receiver of a method (`box.m(…)`, `box[key](…)`), is no
   *  write read here but a handed call. */
  const writesOf = (symbol: ts.Symbol): Writes => {
    const saved = writesMemo.get(symbol);
    if (saved) return saved;
    const found: Writes = { calls: [], holders: [], into: [], own: [] };
    writesMemo.set(symbol, found);
    for (const node of uses(symbol)) {
      // The place climbed to holds at `placed` what the name holds at `read`: a field read out of
      // the name adds to `read`, an object or array literal around the place adds to `placed`, a
      // field read out of such a literal takes its field back off, and a spread reads each field
      // and places it anew.
      const read: Key[] = [];
      const placed: Key[] = [];
      // Read `field` out of the place: false where the place holds the name in another field.
      const take = (field: Key): boolean => {
        if (placed.length === 0) read.push(field);
        else if (same(placed[0], field)) placed.shift();
        else return false;
        return true;
      };
      const write = (value: ts.Expression): void => {
        if (read.length === 0) found.own.push(value);
        else found.into.push({ path: [...read], value });
      };
      const assign = (objects: readonly ts.Expression[]): void => {
        for (const object of objects) {
          const written = unwrapped(object);
          if (!ts.isObjectLiteralExpression(written))
            found.into.push({ path: [...read, undefined], value: object });
          else
            for (const property of written.properties)
              if (ts.isPropertyAssignment(property))
                found.into.push({
                  path: [...read, fieldOf(property.name)],
                  value: property.initializer,
                });
              else if (ts.isShorthandPropertyAssignment(property))
                found.into.push({ path: [...read, fieldOf(property.name)], value: property.name });
              else if (ts.isSpreadAssignment(property))
                found.into.push({ path: [...read, undefined], value: property.expression });
        }
      };
      // Each holder `target` binds to the place's value: `picked` is the path of the part of that
      // value it takes, and `slot` the path inside its own object that the part is written to.
      const share = (target: ts.Node, picked: Key[], slot: Key[]): void => {
        const inner = unwrapped(target);
        if (ts.isIdentifier(inner)) {
          // Where neither path into the place's value starts the other, the part taken holds
          // nothing of the name.
          const holder = symbolOf(inner);
          const common = Math.min(picked.length, placed.length);
          if (holder && overlap(picked, placed))
            found.holders.push({
              symbol: holder,
              at: [...slot, ...placed.slice(common)],
              from: [...read, ...picked.slice(common)],
            });
        } else if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner))
          share(inner.expression, picked, [fieldOf(inner), ...slot]);
        else if (ts.isBinaryExpression(inner)) share(inner.left, picked, slot);
        else if (ts.isSpreadElement(inner)) share(inner.expression, picked, [undefined, ...slot]);
        else if (ts.isSpreadAssignment(inner))
          share(inner.expression, [...picked, undefined], [undefined, ...slot]);
        else if (ts.isBindingElement(inner)) {
          // A rest takes every remaining field into an object of its own.
          const rest = inner.dotDotDotToken !== undefined;
          const field =
            rest || ts.isArrayBindingPattern(inner.parent)
              ? undefined
              : fieldOf(inner.propertyName ?? inner.name);
          share(inner.name, [...picked, field], rest ? [undefined, ...slot] : slot);
        } else if (ts.isObjectBindingPattern(inner) || ts.isArrayBindingPattern(inner))
          for (const element of inner.elements) share(element, picked, slot);
        else if (ts.isArrayLiteralExpression(inner))
          for (const element of inner.elements) share(element, [...picked, undefined], slot);
        else if (ts.isObjectLiteralExpression(inner))
          for (const property of inner.properties) share(property, picked, slot);
        else if (ts.isShorthandPropertyAssignment(inner))
          share(inner.name, [...picked, fieldOf(inner.name)], slot);
        else if (ts.isPropertyAssignment(inner))
          share(inner.initializer, [...picked, fieldOf(inner.name)], slot);
      };
      for (let site: ts.Node = node; ; site = site.parent) {
        const parent = site.parent;
        const assignment =
          ts.isBinaryExpression(parent) &&
          parent.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
          parent.operatorToken.kind <= ts.SyntaxKind.LastAssignment;
        if (assignment && parent.left === site) write(parent.right);
        else if (assignment && parent.right === site) share(parent.left, [], []);
        else if (
          (ts.isVariableDeclaration(parent) || ts.isParameter(parent)) &&
          parent.initializer === site
        ) {
          share(parent.name, [], []);
          break;
        } else if (
          (ts.isForInStatement(parent) || ts.isForOfStatement(parent)) &&
          parent.initializer === site
        ) {
          write(parent.expression);
          break;
        } else if (ts.isForOfStatement(parent) && parent.expression === site) {
          // Each turn of the loop binds one element of the value.
          const head = parent.initializer;
          const targets = ts.isVariableDeclarationList(head)
            ? head.declarations.map((item) => item.name)
            : [head];
          for (const target of targets) share(target, [undefined], []);
          break;
        } else if (ts.isShorthandPropertyAssignment(parent) && parent.name === site) {
          if (parent.objectAssignmentInitializer) write(parent.objectAssignmentInitializer);
          placed.unshift(fieldOf(parent.name));
        } else if (ts.isPropertyAssignment(parent) && parent.initializer === site)
          placed.unshift(fieldOf(parent.name));
        else if (ts.isArrayLiteralExpression(parent)) placed.unshift(undefined);
        else if (ts.isSpreadElement(parent)) take(undefined);
        else if (ts.isSpreadAssignment(parent)) {
          take(undefined);
          placed.unshift(undefined);
        } else if (ts.isCallExpression(parent) && parent.expression !== site) {
          const argument = parent.arguments.find((item) => item === site);
          if (
            argument &&
            placed.length === 0 &&
            parent.arguments[0] === argument &&
            globalAssign(parent)
          )
            assign(parent.arguments.slice(1));
          else if (argument) found.calls.push({ path: [...read], call: parent, argument });
          break;
        } else if (
          (ts.isPropertyAccessExpression(parent) || ts.isElementAccessExpression(parent)) &&
          parent.expression === site
        ) {
          const method = parent.parent;
          if (placed.length === 0 && ts.isCallExpression(method) && method.expression === parent) {
            found.calls.push({ path: [...read], call: method });
            break;
          }
          if (!take(fieldOf(parent))) break;
        } else if (
          !(
            ts.isParenthesizedExpression(parent) ||
            ts.isAsExpression(parent) ||
            ts.isNonNullExpression(parent) ||
            ts.isSatisfiesExpression(parent) ||
            ts.isObjectLiteralExpression(parent)
          )
        )
          break;
      }
    }
    return found;
  };
  /** A cached traversal is reusable only when none of the symbols whose route it inspected is
   *  already active. */
  const outsideRoute = (
    dependencies: Set<ts.Symbol>,
    route: ReadonlySet<ts.Symbol> | ReadonlyMap<ts.Symbol, number>
  ): boolean => {
    for (const symbol of dependencies) if (route.has(symbol)) return false;
    return true;
  };
  type HolderItem = Writes["into"][number] | Handed;
  /** What reaches a local name through its holders. Each stable `own`/`reaches` pair owns a memo.
   *  Store and reuse only results independent of the incoming route, propagating every inspected
   *  symbol even on hits. Cycles still end at an active name. Keep the first of exactly equal
   *  items, including their complete paths; distinct paths and call arguments stay separate. */
  const throughHolders = <T extends HolderItem>(
    own: (writes: Writes) => T[],
    reaches: (path: Key[], at: Key[]) => boolean
  ) => {
    const memo = new Map<ts.Symbol, { items: T[]; dependencies: Set<ts.Symbol> }>();
    const visit = (
      symbol: ts.Symbol,
      route: Set<ts.Symbol>,
      dependencies?: Set<ts.Symbol>
    ): T[] => {
      let saved = memo.get(symbol);
      if (!saved || !outsideRoute(saved.dependencies, route)) {
        const read = new Set([symbol]);
        const items: T[] = [];
        if (!route.has(symbol)) {
          route.add(symbol);
          const writes = writesOf(symbol);
          const seen = new Map<ts.Node, Map<ts.Expression | undefined, Set<string>>>();
          const add = (item: T): void => {
            const node = "value" in item ? item.value : item.call;
            const argument = "value" in item ? undefined : item.argument;
            let argumentsOf = seen.get(node);
            if (!argumentsOf) {
              argumentsOf = new Map();
              seen.set(node, argumentsOf);
            }
            let paths = argumentsOf.get(argument);
            if (!paths) {
              paths = new Set();
              argumentsOf.set(argument, paths);
            }
            const path = JSON.stringify(item.path);
            if (paths.has(path)) return;
            paths.add(path);
            items.push(item);
          };
          for (const item of own(writes)) add(item);
          for (const { symbol: holder, at, from } of writes.holders)
            for (const item of visit(holder, route, read))
              if (reaches(item.path, at))
                add({ ...item, path: [...from, ...item.path.slice(at.length)] });
          route.delete(symbol);
        }
        saved = { items, dependencies: read };
        if (outsideRoute(read, route)) memo.set(symbol, saved);
      }
      if (dependencies) for (const symbol of saved.dependencies) dependencies.add(symbol);
      return saved.items;
    };
    return visit;
  };
  const ownWrites = (writes: Writes): Writes["into"] => writes.into;
  const writeReaches = (path: Key[], at: Key[]): boolean =>
    path.length > at.length && overlap(path, at);
  const holderWrites = throughHolders(ownWrites, writeReaches);
  const writesIntoMemo = new Map<ts.Symbol, Writes["into"]>();
  /** What the writes of its file may put inside the object the local `symbol` holds: each write
   *  inside it, with the path of the field written, and each write through a holder inside the
   *  value the two share. A write through the holder that replaces the field holding that value,
   *  or that writes another of its fields, does not reach it. Root reads have an empty incoming
   *  route, so their results are memoized per symbol. */
  const writesInto = (symbol: ts.Symbol): Writes["into"] => {
    const saved = writesIntoMemo.get(symbol);
    if (saved !== undefined) return saved;
    const found = holderWrites(symbol, new Set());
    writesIntoMemo.set(symbol, found);
    return found;
  };
  const ownCalls = (writes: Writes): Handed[] => writes.calls;
  /** The calls the value the local `symbol` holds may be handed to: each call handed it or a
   *  field of it, and each call handed a part of a holder's value that holds, or lies inside, the
   *  value the two share; unlike a write, a call handed the shared value itself, or an object
   *  around it, reaches inside it. Its holder memo is separate from the writes memo. */
  const callsInto = throughHolders(ownCalls, overlap);
  /** The value a declaration starts with: its initializer, a parameter's default, or the value a
   *  for-in or for-of head declaring it iterates. */
  const initial = (
    declaration: ts.VariableDeclaration | ts.ParameterDeclaration
  ): ts.Expression[] => {
    if (declaration.initializer) return [declaration.initializer];
    const head = declaration.parent.parent;
    return ts.isVariableDeclarationList(declaration.parent) &&
      (ts.isForInStatement(head) || ts.isForOfStatement(head)) &&
      head.initializer === declaration.parent
      ? [head.expression]
      : [];
  };
  /** For the state `useState` (React's) binds first in an array pattern, what the state starts with
   *  and the first argument of each call of the setter it binds second, or what each returns where
   *  it is a function. A setter handed elsewhere is not read. */
  const stateWrites = (declaration: ts.BindingElement): ts.Expression[] => {
    const pattern = declaration.parent;
    const owner = pattern.parent;
    const call =
      ts.isVariableDeclaration(owner) && owner.initializer && unwrapped(owner.initializer);
    if (
      !ts.isArrayBindingPattern(pattern) ||
      pattern.elements[0] !== declaration ||
      !call ||
      !ts.isCallExpression(call) ||
      reactName(call) !== "useState"
    )
      return [];
    const given = (value: ts.Expression | undefined): ts.Expression[] => {
      const fn = functionOf(value);
      return fn ? returned(fn) : value ? [value] : [];
    };
    const values = given(call.arguments[0]);
    const setter = pattern.elements[1];
    const symbol =
      setter && ts.isBindingElement(setter) && ts.isIdentifier(setter.name)
        ? symbolOf(setter.name)
        : undefined;
    if (symbol) for (const call of callsOf(symbol)) values.push(...given(call.arguments[0]));
    return values;
  };
  /** Whether a declaration declares a local name: a variable, a parameter or a name a pattern
   *  binds. */
  const variable = (
    declaration: ts.Declaration | undefined
  ): declaration is ts.VariableDeclaration | ts.ParameterDeclaration | ts.BindingElement =>
    declaration !== undefined &&
    (ts.isVariableDeclaration(declaration) ||
      ts.isParameter(declaration) ||
      ts.isBindingElement(declaration));
  /** The pattern's source and the field path it reads before `tail`. Rest arrays have shifted
   *  positions, so their first read may reach any source entry; later field keys stay intact.
   *  Object rest keeps its source keys. */
  const bindingSource = (
    declaration: ts.BindingElement,
    tail: Key[]
  ): { owner: ts.VariableDeclaration | ts.ParameterDeclaration; path: Key[] } | undefined => {
    let owner: ts.Node = declaration;
    let path = tail;
    for (; ts.isBindingElement(owner); owner = owner.parent.parent) {
      const pattern = owner.parent;
      if (owner.dotDotDotToken) {
        if (ts.isArrayBindingPattern(pattern) && path.length > 0)
          path = [undefined, ...path.slice(1)];
      } else {
        const key = ts.isArrayBindingPattern(pattern)
          ? String(pattern.elements.indexOf(owner))
          : fieldOf(owner.propertyName ?? owner.name);
        path = [key, ...path];
      }
    }
    return ts.isVariableDeclaration(owner) || ts.isParameter(owner) ? { owner, path } : undefined;
  };
  /** A name's own writes and writes inside its object, plus a pattern's default and state writes. */
  const ownValues = (
    symbol: ts.Symbol,
    declaration: ts.VariableDeclaration | ts.ParameterDeclaration | ts.BindingElement
  ): ts.Expression[] => [
    ...(ts.isBindingElement(declaration) && declaration.initializer
      ? [declaration.initializer]
      : []),
    ...(ts.isBindingElement(declaration) ? stateWrites(declaration) : []),
    ...writesOf(symbol).own,
    ...writesInto(symbol).map(({ value }) => value),
  ];
  /** A literal container reached through wrappers and finite local aliases. Multiple possible
   *  values and array-rest bindings have no reliable source spread layout; keep them unresolved. */
  const literalContainer = (
    expression: ts.Expression,
    route: Map<ts.Symbol, number>,
    dependencies?: Set<ts.Symbol>
  ): ts.ArrayLiteralExpression | ts.ObjectLiteralExpression | undefined => {
    const inner = unwrapped(expression);
    if (ts.isArrayLiteralExpression(inner) || ts.isObjectLiteralExpression(inner)) return inner;
    if (!ts.isIdentifier(inner)) return undefined;
    const symbol = symbolOf(inner);
    if (!symbol) return undefined;
    dependencies?.add(symbol);
    if (route.has(symbol)) return undefined;
    const declaration = symbol.declarations?.[0];
    if (
      declaration &&
      ts.isBindingElement(declaration) &&
      declaration.dotDotDotToken &&
      ts.isArrayBindingPattern(declaration.parent)
    )
      return undefined;
    route.set(symbol, 0);
    const values = boundValues(symbol, route, dependencies);
    const found =
      values.length === 1 ? literalContainer(values[0], route, dependencies) : undefined;
    route.delete(symbol);
    return found;
  };
  /** Literal array entries in order. An unresolved spread keeps its unknown length. */
  const arrayElements = (
    array: ts.ArrayLiteralExpression,
    route: Map<ts.Symbol, number>,
    dependencies?: Set<ts.Symbol>,
    seen = new Set<ts.Node>()
  ): readonly ts.Expression[] => {
    if (!array.elements.some(ts.isSpreadElement)) return array.elements;
    seen.add(array);
    const found = array.elements.flatMap<ts.Expression>((element) => {
      if (!ts.isSpreadElement(element)) return [element];
      const literal = literalContainer(element.expression, route, dependencies);
      return literal && ts.isArrayLiteralExpression(literal) && !seen.has(literal)
        ? arrayElements(literal, route, dependencies, seen)
        : [element];
    });
    seen.delete(array);
    return found;
  };
  /** Literal object properties in write order, so a later known field replaces an earlier one. */
  const objectProperties = (
    object: ts.ObjectLiteralExpression,
    route: Map<ts.Symbol, number>,
    dependencies?: Set<ts.Symbol>,
    seen = new Set<ts.Node>()
  ): readonly ts.ObjectLiteralElementLike[] => {
    if (!object.properties.some(ts.isSpreadAssignment)) return object.properties;
    seen.add(object);
    const found = object.properties.flatMap<ts.ObjectLiteralElementLike>((property) => {
      if (!ts.isSpreadAssignment(property)) return [property];
      const literal = literalContainer(property.expression, route, dependencies);
      return literal && ts.isObjectLiteralExpression(literal) && !seen.has(literal)
        ? objectProperties(literal, route, dependencies, seen)
        : [property];
    });
    seen.delete(object);
    return found;
  };
  type Selection = { values: ts.Expression[]; dependencies: Set<ts.Symbol> };
  const selectedMemo = new Map<ts.Expression, Map<string, Selection>>();
  // How many reads a re-entry guard has cut short: a call whose returns are being selected, an
  // object read again through `this`, or an expression whose functions are being read. A memo
  // keeps only a read that cut none.
  let cuts = 0;
  // The calls whose returns are being selected, so a call met again inside them ends there.
  const selectingCalls = new Set<ts.CallExpression>();
  // The object literals being read through `this`, with the least path length each is read at:
  // as for a name's route, a re-entry at a path no shorter ends there and keeps `this`.
  const selectingThis = new Map<ts.ObjectLiteralExpression, number>();
  /** Read a finite field path without flattening sibling fields. Follow local aliases,
   *  patterns, literal spreads, choices, the returns of a same-file call and `this` of an
   *  object-literal method or accessor; retain the value reached at an unsupported read, as bound
   *  values do for a call result, and keep a followed call as well. `route` records the least
   *  remaining path length per symbol: a shorter re-entry can resolve a self-reference; an equal
   *  or longer one ends a cycle. Unknown selectors, array rest positions and spread lengths may
   *  reach more than one entry. Specific reads never substitute deeper writes for their parent
   *  object; `includeDeeper` keeps those writes when a whole displayed or bound value carries
   *  them. Callable selection keeps the default precise-field mode. Nodes keep lexical identity.
   *  Cache only selections independent of their incoming route that no re-entry guard cut
   *  short, and propagate dependencies even on cache hits. */
  const selected = (
    expression: ts.Expression,
    path: Key[],
    includeDeeper = false,
    route = new Map<ts.Symbol, number>(),
    dependencies?: Set<ts.Symbol>
  ): ts.Expression[] => {
    if (path.length === 0) return [expression];
    const key = JSON.stringify([includeDeeper, path]);
    let saved = selectedMemo.get(expression)?.get(key);
    if (!saved || !outsideRoute(saved.dependencies, route)) {
      const read = new Set<ts.Symbol>();
      const before = cuts;
      saved = { values: select(expression, path, includeDeeper, route, read), dependencies: read };
      if (outsideRoute(read, route) && cuts === before) {
        let entries = selectedMemo.get(expression);
        if (!entries) {
          entries = new Map();
          selectedMemo.set(expression, entries);
        }
        entries.set(key, saved);
      }
    }
    if (dependencies) for (const symbol of saved.dependencies) dependencies.add(symbol);
    return saved.values;
  };
  /** In an object literal, read from its last property back: a data field, a getter's returns
   *  or a method's name (standing for the method, with no fields of its own) at the selected key
   *  ends the read. A setter ends it as well; only the nearest earlier definition of its field,
   *  where that is the getter of its pair, still yields. A call keeps itself and adds what its
   *  same-file callees return at the path. */
  const select = (
    expression: ts.Expression,
    path: Key[],
    includeDeeper: boolean,
    route: Map<ts.Symbol, number>,
    dependencies: Set<ts.Symbol>
  ): ts.Expression[] => {
    const inner = unwrapped(expression);
    if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner))
      return selected(
        inner.expression,
        [fieldOf(inner), ...path],
        includeDeeper,
        route,
        dependencies
      );
    const found = new Set<ts.Expression>();
    const add = (value: ts.Expression, tail: Key[]): void => {
      for (const picked of selected(value, tail, includeDeeper, route, dependencies))
        found.add(picked);
    };
    if (ts.isConditionalExpression(inner)) {
      add(inner.whenTrue, path);
      add(inner.whenFalse, path);
      return [...found];
    }
    if (ts.isBinaryExpression(inner)) {
      const operator = inner.operatorToken.kind;
      if (operator === ts.SyntaxKind.CommaToken)
        return selected(inner.right, path, includeDeeper, route, dependencies);
      if (
        operator === ts.SyntaxKind.QuestionQuestionToken ||
        operator === ts.SyntaxKind.BarBarToken ||
        operator === ts.SyntaxKind.AmpersandAmpersandToken
      ) {
        add(inner.left, path);
        add(inner.right, path);
        return [...found];
      }
    }
    const [key, ...rest] = path;
    if (ts.isArrayLiteralExpression(inner)) {
      if (key !== undefined && !/^(?:0|[1-9]\d*)$/.test(key)) return [];
      const elements = arrayElements(inner, route, dependencies);
      const index = key === undefined ? undefined : Number(key);
      let uncertain = index === undefined;
      for (let at = 0; at < elements.length; at++) {
        const element = elements[at];
        if (ts.isSpreadElement(element)) {
          uncertain = true;
          add(element.expression, [undefined, ...rest]);
        } else if (uncertain || at === index) add(element, rest);
        if (!uncertain && at === index) break;
      }
      return [...found];
    }
    if (ts.isObjectLiteralExpression(inner)) {
      const properties = objectProperties(inner, route, dependencies);
      for (let at = properties.length - 1; at >= 0; at--) {
        const property = properties[at];
        if (ts.isSpreadAssignment(property)) {
          add(property.expression, path);
          continue;
        }
        const field = fieldOf(property.name);
        if (key !== undefined && field !== undefined && field !== key) continue;
        if (ts.isPropertyAssignment(property)) add(property.initializer, rest);
        else if (ts.isShorthandPropertyAssignment(property)) add(property.name, rest);
        else if (ts.isGetAccessorDeclaration(property))
          for (const value of returned(property)) add(value, rest);
        else if (ts.isMethodDeclaration(property)) {
          if (rest.length === 0 && property.body && ts.isIdentifier(property.name))
            found.add(property.name);
        } else if (key !== undefined && field === key)
          for (let earlier = at - 1; earlier >= 0; earlier--) {
            const paired = properties[earlier];
            if (ts.isSpreadAssignment(paired) || fieldOf(paired.name) !== key) continue;
            if (ts.isGetAccessorDeclaration(paired))
              for (const value of returned(paired)) add(value, rest);
            break;
          }
        if (key !== undefined && field === key) break;
      }
      return [...found];
    }
    if (ts.isCallExpression(inner)) {
      // The call stays the value reached, judged whole, since no parameter is bound to its
      // argument; a call met again while its returns are selected adds nothing more there.
      found.add(expression);
      if (selectingCalls.has(inner)) {
        cuts++;
        return [...found];
      }
      selectingCalls.add(inner);
      try {
        for (const fn of callees(inner)) for (const value of returned(fn)) add(value, path);
      } finally {
        selectingCalls.delete(inner);
      }
      return [...found];
    }
    const object = thisObject(inner);
    if (object) {
      const readAt = selectingThis.get(object);
      if (readAt !== undefined && path.length >= readAt) {
        cuts++;
        return [expression];
      }
      selectingThis.set(object, path.length);
      try {
        return selected(object, path, includeDeeper, route, dependencies);
      } finally {
        if (readAt === undefined) selectingThis.delete(object);
        else selectingThis.set(object, readAt);
      }
    }
    if (!ts.isIdentifier(inner)) return [expression];
    const symbol = symbolOf(inner);
    const declaration = symbol?.declarations?.[0];
    if (!symbol || !variable(declaration)) return [expression];
    dependencies.add(symbol);
    const previous = route.get(symbol);
    if (previous !== undefined && path.length >= previous) return [expression];
    route.set(symbol, path.length);
    const source = ts.isBindingElement(declaration) ? bindingSource(declaration, path) : undefined;
    const initializer = source?.owner.initializer;
    if (source && initializer !== undefined) add(initializer, source.path);
    const values =
      initializer !== undefined
        ? ownValues(symbol, declaration)
        : boundValues(symbol, route, dependencies);
    const into = new Map<ts.Expression, Writes["into"]>();
    for (const write of writesInto(symbol)) {
      const entries = into.get(write.value);
      if (entries) entries.push(write);
      else into.set(write.value, [write]);
    }
    for (const value of new Set(values)) {
      const writes = into.get(value);
      if (writes === undefined) add(value, path);
      else
        for (const write of writes)
          if ((includeDeeper || write.path.length <= path.length) && overlap(path, write.path))
            add(value, path.slice(write.path.length));
    }
    if (previous === undefined) route.delete(symbol);
    else route.set(symbol, previous);
    return initializer !== undefined || values.length > 0 ? [...found] : [expression];
  };
  /** The expressions a local name may hold: its initial value or the fields its pattern selects
   *  through finite local literal aliases and spreads, plus defaults, state writes, own writes
   *  and writes inside its object. Unsupported reads keep the value reached; a for-in or for-of
   *  head keeps its whole iterated value. Whole binding values include deeper field writes. */
  const boundValues = (
    symbol: ts.Symbol,
    route: Map<ts.Symbol, number>,
    dependencies?: Set<ts.Symbol>
  ): ts.Expression[] => {
    const declaration = symbol.declarations?.[0];
    if (!variable(declaration)) return [];
    const held = ownValues(symbol, declaration);
    if (ts.isVariableDeclaration(declaration) || ts.isParameter(declaration))
      return [...initial(declaration), ...held];
    const source = bindingSource(declaration, []);
    if (!source) return held;
    if (!source.owner.initializer) return [...initial(source.owner), ...held];
    return [...selected(source.owner.initializer, source.path, true, route, dependencies), ...held];
  };
  const boundMemo = new Map<ts.Symbol, ts.Expression[]>();
  const bound = (name: ts.Identifier): ts.Expression[] => {
    const symbol = symbolOf(name);
    if (!symbol) return [];
    const saved = boundMemo.get(symbol);
    if (saved !== undefined) return saved;
    const before = cuts;
    const values = boundValues(symbol, new Map([[symbol, 0]]));
    if (cuts === before) boundMemo.set(symbol, values);
    return values;
  };
  // The expressions whose functions are being read, so a call whose callee's returns lead back
  // to one of them ends there.
  const following = new Set<ts.Node>();
  /** The functions of its own file an expression evaluates to. Reuse finite field selection for
   *  local aliases, patterns and literal containers, including getter returns, the returns of a
   *  same-file call and `this` of an object-literal method; the name of an object-literal method,
   *  as selection yields it, stands for the method. Wrappers, choices and React's useCallback
   *  keep callable identity; another call follows what its same-file callees return, including
   *  a callable result. Each node is visited once per search and each declaration is returned
   *  once; a callee is read by a search of its own, and one already being read returns nothing
   *  more, so recursive calls end. A function of another module is not followed. */
  const functionsOf = (expression: ts.Expression): ts.FunctionLikeDeclaration[] => {
    if (following.has(expression)) {
      cuts++;
      return [];
    }
    following.add(expression);
    const seen = new Set<ts.Node>();
    const found = new Set<ts.FunctionLikeDeclaration>();
    const visit = (value: ts.Expression): void => {
      const inner = unwrapped(value);
      if (seen.has(inner)) return;
      seen.add(inner);
      const written = functionOf(inner);
      if (written) found.add(written);
      else if (
        ts.isIdentifier(inner) &&
        ts.isMethodDeclaration(inner.parent) &&
        inner.parent.name === inner &&
        ts.isObjectLiteralExpression(inner.parent.parent)
      ) {
        if (inner.parent.body) found.add(inner.parent);
      } else if (ts.isIdentifier(inner)) {
        const declarations = (symbolOf(inner)?.declarations ?? []).filter(
          (declaration): declaration is ts.FunctionDeclaration =>
            ts.isFunctionDeclaration(declaration) && declaration.body !== undefined
        );
        for (const declaration of declarations) found.add(declaration);
        if (declarations.length === 0) for (const held of bound(inner)) visit(held);
      } else if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner))
        for (const held of selected(inner.expression, [fieldOf(inner)])) visit(held);
      else if (ts.isConditionalExpression(inner)) {
        visit(inner.whenTrue);
        visit(inner.whenFalse);
      } else if (ts.isBinaryExpression(inner)) {
        const operator = inner.operatorToken.kind;
        if (operator === ts.SyntaxKind.CommaToken) visit(inner.right);
        else if (
          operator === ts.SyntaxKind.QuestionQuestionToken ||
          operator === ts.SyntaxKind.BarBarToken ||
          operator === ts.SyntaxKind.AmpersandAmpersandToken
        ) {
          visit(inner.left);
          visit(inner.right);
        }
      } else if (ts.isCallExpression(inner)) {
        if (reactName(inner) === "useCallback") {
          if (inner.arguments[0] !== undefined) visit(inner.arguments[0]);
        } else for (const fn of callees(inner)) for (const held of returned(fn)) visit(held);
      }
    };
    try {
      visit(expression);
    } finally {
      following.delete(expression);
    }
    return [...found].filter((fn) => fn.getSourceFile() === expression.getSourceFile());
  };
  /** The functions a call runs that this reader follows: what its callee evaluates to
   *  (`functionsOf`), including a same-file call's callable result, or for React's `useMemo`,
   *  what its first argument evaluates to. */
  const callees = (call: ts.CallExpression): ts.FunctionLikeDeclaration[] => {
    if (reactName(call) !== "useMemo") return functionsOf(call.expression);
    const fn = call.arguments[0];
    return fn ? functionsOf(fn) : [];
  };
  const handedMemo = new Map<ts.Symbol, Handed[]>();
  /** The calls a local name's value may be handed to (`callsInto`), other than calls whose callee
   *  resolves to React. A selected field keeps only calls handed an overlapping part of it. */
  const handed = (name: ts.Identifier, path: Key[] = []): Handed[] => {
    const symbol = symbolOf(name);
    if (!symbol || !variable(symbol.declarations?.[0])) return [];
    let calls = handedMemo.get(symbol);
    if (calls === undefined) {
      calls = callsInto(symbol, new Set()).filter(({ call }) => reactName(call) === undefined);
      handedMemo.set(symbol, calls);
    }
    return path.length === 0 ? calls : calls.filter((handed) => overlap(path, handed.path));
  };
  const resultCallsMemo = new Map<ts.Symbol, ts.CallExpression[]>();
  /** The calls of a function that comes from the same call result as a local name's value.
   *  - The result is the call a variable starts with (through parentheses, `!`, `as` and
   *    `satisfies`), reached from the name's own variable, or the variable of the pattern that
   *    binds it, through each variable that starts with a name or a field read off one
   *    (`const shown = box.value`, `const [label, send] = result`). A name with no such call
   *    has no result calls, and two calls are two results.
   *  - The family of the result is every name its variable or pattern binds, at any depth, and
   *    every name holding a part of a member (`writesOf`'s holders: an alias, a destructuring, a
   *    field read), transitively.
   *  - The result calls are each call of a member that does not hold the name's own value whole
   *    (`send(…)`, `set(…)`), and each call of a method read off a member, through wrappers and
   *    nested fields (`box!.set(…)`, `box.api.set(…)`, `box[key](…)`: `writesOf`'s calls with no
   *    argument). */
  const resultCalls = (name: ts.Identifier): ts.CallExpression[] => {
    const symbol = symbolOf(name);
    if (!symbol) return [];
    const saved = resultCallsMemo.get(symbol);
    if (saved !== undefined) return saved;
    const calls: ts.CallExpression[] = [];
    resultCallsMemo.set(symbol, calls);
    // The names met on the way to the result that hold the name's own value whole: a variable
    // that starts with a bare name holds all of that name's value.
    const wholes = new Set([symbol]);
    const climbed = new Set<ts.Symbol>();
    let root: ts.VariableDeclaration | undefined;
    for (let at: ts.Symbol | undefined = symbol; at && !climbed.has(at); ) {
      climbed.add(at);
      const declaration = at.declarations?.[0];
      const owner =
        declaration && ts.isBindingElement(declaration)
          ? ts.walkUpBindingElementsAndPatterns(declaration)
          : declaration;
      if (!owner || !ts.isVariableDeclaration(owner) || !owner.initializer) break;
      const start = unwrapped(owner.initializer);
      if (ts.isCallExpression(start)) {
        root = owner;
        break;
      }
      let base = start;
      while (ts.isPropertyAccessExpression(base) || ts.isElementAccessExpression(base))
        base = unwrapped(base.expression);
      if (!ts.isIdentifier(base)) break;
      const next = symbolOf(base);
      if (next && base === start && owner === declaration && wholes.has(at)) wholes.add(next);
      at = next;
    }
    if (!root) return calls;
    // Each member of the family, and whether it holds the name's own value whole.
    const family = new Map<ts.Symbol, boolean>();
    const hold = (member: ts.Symbol, whole: boolean): void => {
      if (family.has(member)) return;
      family.set(member, whole);
      for (const { symbol: holder, at, from } of writesOf(member).holders)
        hold(holder, wholes.has(holder) || (whole && at.length === 0 && from.length === 0));
    };
    const bind = (target: ts.BindingName): void => {
      if (!ts.isIdentifier(target)) {
        for (const element of target.elements) if (ts.isBindingElement(element)) bind(element.name);
        return;
      }
      const member = symbolOf(target);
      if (member) hold(member, wholes.has(member));
    };
    bind(root.name);
    for (const [member, whole] of family) {
      if (!whole) calls.push(...callsOf(member));
      for (const { call, argument } of writesOf(member).calls)
        if (argument === undefined) calls.push(call);
    }
    return calls;
  };
  return { bound, callees, functionsOf, handed, reactName, resultCalls, selected };
}
