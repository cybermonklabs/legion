/** Local values, writes, holders and unread calls; all indexes and memos belong to one run. */
import ts from "typescript";
import type { ModuleIdentity } from "./module-identity";
import { fieldOf, functionOf, literal, returned, unwrapped, walk } from "./syntax";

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
  handed(name: ts.Identifier): Handed[];
  payload(name: ts.Identifier, field: string): ts.Expression[];
  reactName(call: ts.CallExpression): string | undefined;
  resultCalls(name: ts.Identifier): ts.CallExpression[];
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
  /** What reaches the value the local `symbol` holds through the names holding it: the items
   *  `own` picks out of its writes (`writesOf`), and each item a holder reaches at `path` where
   *  `reaches` says it reaches the value the two share at `at`, with its path made the name's.
   *  `route` holds the names on the way here, so a cycle of holders ends and a name reached two
   *  ways is read each way. */
  const throughHolders = <T extends { path: Key[] }>(
    symbol: ts.Symbol,
    route: Set<ts.Symbol>,
    own: (writes: Writes) => T[],
    reaches: (path: Key[], at: Key[]) => boolean
  ): T[] => {
    if (route.has(symbol)) return [];
    route.add(symbol);
    const writes = writesOf(symbol);
    const found = [...own(writes)];
    for (const { symbol: holder, at, from } of writes.holders)
      for (const item of throughHolders(holder, route, own, reaches))
        if (reaches(item.path, at))
          found.push({ ...item, path: [...from, ...item.path.slice(at.length)] });
    route.delete(symbol);
    return found;
  };
  /** What the writes of its file may put inside the object the local `symbol` holds: each write
   *  inside it, with the path of the field written, and each write through a holder inside the
   *  value the two share. A write through the holder that replaces the field holding that value,
   *  or that writes another of its fields, does not reach it. */
  const writesInto = (symbol: ts.Symbol, route: Set<ts.Symbol>): Writes["into"] =>
    throughHolders(
      symbol,
      route,
      (writes) => writes.into,
      (path, at) => path.length > at.length && overlap(path, at)
    );
  /** The calls the value the local `symbol` holds may be handed to: each call handed it or a
   *  field of it, and each call handed a part of a holder's value that holds, or lies inside, the
   *  value the two share; unlike a write, a call handed the shared value itself, or an object
   *  around it, reaches inside it. */
  const callsInto = (symbol: ts.Symbol, route: Set<ts.Symbol>): Handed[] =>
    throughHolders(symbol, route, (writes) => writes.calls, overlap);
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
  /** The expressions a local name may hold: what its declaration starts with (`initial`), or for a
   *  name a pattern binds, the part of that value the pattern picks (the whole value from the first
   *  level not written out as a literal, and the whole iterated value of a for-in or for-of head),
   *  the name's default and what a state's setter writes (`stateWrites`); what is written to it;
   *  and what may be written inside its object (`writesOf`, `writesInto`). */
  const boundValues = (symbol: ts.Symbol): ts.Expression[] => {
    const declaration = symbol.declarations?.[0];
    if (!variable(declaration)) return [];
    const assigned = [
      ...writesOf(symbol).own,
      ...writesInto(symbol, new Set()).map(({ value }) => value),
    ];
    if (ts.isVariableDeclaration(declaration) || ts.isParameter(declaration))
      return [...initial(declaration), ...assigned];
    const held = [
      ...(declaration.initializer ? [declaration.initializer] : []),
      ...stateWrites(declaration),
      ...assigned,
    ];
    const path: ts.BindingElement[] = [];
    let owner: ts.Node = declaration;
    for (; ts.isBindingElement(owner); owner = owner.parent.parent) path.unshift(owner);
    if (!ts.isVariableDeclaration(owner) && !ts.isParameter(owner)) return held;
    if (!owner.initializer) return [...initial(owner), ...held];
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
    return [value, ...held];
  };
  const boundMemo = new Map<ts.Symbol, ts.Expression[]>();
  const bound = (name: ts.Identifier): ts.Expression[] => {
    const symbol = symbolOf(name);
    if (!symbol) return [];
    const saved = boundMemo.get(symbol);
    if (saved !== undefined) return saved;
    const values = boundValues(symbol);
    boundMemo.set(symbol, values);
    return values;
  };
  /** The functions of its own file an expression evaluates to: an arrow or a function expression
   *  written in place, or for a name, a function the file declares or each value bound to it that
   *  is such a function or React's `useCallback` of one. A function of another module is not
   *  followed. */
  const functionsOf = (expression: ts.Expression): ts.FunctionLikeDeclaration[] => {
    const inner = unwrapped(expression);
    const written = functionOf(inner);
    if (written) return [written];
    if (!ts.isIdentifier(inner)) return [];
    const found: ts.FunctionLikeDeclaration[] = (symbolOf(inner)?.declarations ?? []).filter(
      (declaration): declaration is ts.FunctionDeclaration =>
        ts.isFunctionDeclaration(declaration) && declaration.body !== undefined
    );
    if (found.length === 0)
      for (const value of bound(inner)) {
        const held = unwrapped(value);
        const fn =
          functionOf(held) ??
          (ts.isCallExpression(held) && reactName(held) === "useCallback"
            ? functionOf(held.arguments[0])
            : undefined);
        if (fn) found.push(fn);
      }
    return found.filter((fn) => fn.getSourceFile() === expression.getSourceFile());
  };
  /** The functions a call runs that this reader follows: what its callee evaluates to
   *  (`functionsOf`), or for React's `useMemo`, what its first argument evaluates to. */
  const callees = (call: ts.CallExpression): ts.FunctionLikeDeclaration[] => {
    if (reactName(call) !== "useMemo") return functionsOf(call.expression);
    const fn = call.arguments[0];
    return fn ? functionsOf(fn) : [];
  };
  const handedMemo = new Map<ts.Symbol, Handed[]>();
  /** The calls a local name's value may be handed to (`callsInto`), other than calls whose callee
   *  resolves to React. */
  const handed = (name: ts.Identifier): Handed[] => {
    const symbol = symbolOf(name);
    if (!symbol || !variable(symbol.declarations?.[0])) return [];
    const saved = handedMemo.get(symbol);
    if (saved !== undefined) return saved;
    const calls = callsInto(symbol, new Set()).filter(({ call }) => reactName(call) === undefined);
    handedMemo.set(symbol, calls);
    return calls;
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
  /** What the field `field` of a local name's value may hold: for each value bound to it that is
   *  an object literal, its property of that name (a shorthand's name) and each spread in the
   *  literal, whole; every other value bound to it, whole; and each write into the name at that
   *  field or at a field not spelled. */
  const payload = (name: ts.Identifier, field: string): ts.Expression[] => {
    const values = bound(name);
    const symbol = symbolOf(name);
    if (values.length === 0 || !symbol) return values;
    const into = writesInto(symbol, new Set());
    return values.flatMap((value) => {
      const paths = into.filter((write) => write.value === value).map(({ path }) => path);
      if (paths.length > 0) return paths.some((path) => same(path[0], field)) ? [value] : [];
      const written = unwrapped(value);
      if (!ts.isObjectLiteralExpression(written)) return [value];
      return written.properties.flatMap((property) => {
        if (ts.isSpreadAssignment(property)) return [property.expression];
        if (ts.isPropertyAssignment(property) && same(fieldOf(property.name), field))
          return [property.initializer];
        if (ts.isShorthandPropertyAssignment(property) && same(fieldOf(property.name), field))
          return [property.name];
        return [];
      });
    });
  };
  return { bound, callees, functionsOf, handed, payload, reactName, resultCalls };
}
