/**
 * The composer census (INFRA-1503), its walk up: from a mount, or from a place a component above
 * mounts is drawn, up through what draws it in its component to the top of that component's code
 * or to a route, into the body of each component it is handed to in a slot, and through each
 * helper it is drawn through. `readTrees` (`trees.ts`) walks up from each mount and each place once and
 * keeps the walk on it (`Mount.walked`, `Edge.walked`): the trees read its branches, keys, routes
 * and early returns, and the forms (`forms.ts`) read the same items and each element it passes,
 * so the two never read two walks that could differ. The place of a page of `ROUTES`, which
 * `app.tsx` draws in a map over `ROUTES`, is not walked: `readTrees` gives it the route lines of
 * its entry instead (`routeWalk`).
 */
import * as ts from "typescript";

import {
  attribute,
  bindingNamed,
  type Comp,
  calleeName,
  type Dep,
  declOf,
  dependsOn,
  drawnIn,
  helperId,
  helperName,
  isModuleHelper,
  isThis,
  lookup,
  type Mod,
  modOf,
  moduleRefs,
  type Program,
  referencesOf,
  resolveLocal,
  spreads,
  tagComp,
  tagOf,
  text,
  where,
} from "./program";

export const CONDITIONAL_OPERATORS = new Set([
  ts.SyntaxKind.AmpersandAmpersandToken,
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.QuestionQuestionToken,
]);

/** The kinds of a tree's item: what moves an address or ends or hides a mount. */
export type TreeKind = "address prop" | "conditional" | "key" | "route" | "early return";

/** One thing a walk up from a mount passes. A slot, a helper or an element is only the way the
 *  walk went; the other kinds are the tree's items. */
export interface Item {
  readonly kind: TreeKind | "slot" | "helper" | "element";
  readonly at: string;
  readonly expression: string;
  readonly deps: readonly Dep[];
  /** The component whose code holds the item. */
  readonly unit: Comp;
  /** Whether the walk reached it inside a slot's receiver, whose props its callers decide. */
  readonly inside: boolean;
  /** Whether the item is a route line, where a climb stops: the walk makes one where it reaches
   *  the element of a `<Route>`, and `readTrees` gives the place of a page of `ROUTES` one for
   *  each path of its entry (`routeWalk`). */
  readonly route?: boolean;
  /** The expression the item turns on, which the forms read for the layout. */
  readonly node?: ts.Node;
}

/** A walk up from one place, as the trees and the forms read it. */
export interface Walked {
  /** What the walk passed, in the order it passed it. */
  readonly items: readonly Item[];
  /** The components a slot was followed into, which the place sits in. */
  readonly receivers: ReadonlySet<string>;
  /** What between the place and the routes the walk met and cannot read, each with where it is. */
  readonly unread: readonly string[];
}

/** A walk up as it runs: what it has gathered so far, and the nodes it has started from, so that
 *  it starts from none twice. */
interface Walk {
  readonly program: Program;
  readonly items: Item[];
  readonly receivers: Set<string>;
  readonly unread: string[];
  readonly seen: Map<ts.Node, Set<string>>;
}

/** How many steps a walk follows from where it started: each slot followed into the component it
 *  is handed to, and each helper, local or parameter followed to where it is drawn, is one step.
 *  A place more steps away is unread, so the census fails closed there. */
const MAX_DEPTH = 6;

export function containsReturn(node: ts.Node): boolean {
  let found = false;
  const visit = (current: ts.Node) => {
    if (found || (current !== node && ts.isFunctionLike(current))) return;
    if (ts.isReturnStatement(current)) {
      found = true;
      return;
    }
    ts.forEachChild(current, visit);
  };
  visit(node);
  return found;
}

/** Keys a route by its path, even where the router imports a literal from another module. */
function routePath(program: Program, path: ts.JsxAttribute | undefined): string {
  if (path === undefined) return "(no path)";
  const initializer = path.initializer;
  if (initializer !== undefined && ts.isJsxExpression(initializer)) {
    const value = initializer.expression;
    if (value !== undefined && ts.isIdentifier(value)) {
      const declaration = declOf(program, resolveLocal(program, modOf(program, value), value.text));
      if (
        declaration !== undefined &&
        ts.isVariableDeclaration(declaration) &&
        declaration.initializer !== undefined &&
        ts.isStringLiteralLike(declaration.initializer)
      ) {
        return `path=${JSON.stringify(declaration.initializer.text)}`;
      }
    }
  }
  return text(path);
}

/** Walks up from `start`, a mount or a place a component is drawn, in `comp`. */
export function walkUp(program: Program, start: ts.Node, comp: Comp): Walked {
  const walk: Walk = { items: [], program, receivers: new Set(), seen: new Map(), unread: [] };
  walkFrom(walk, start, comp, false, 0);
  return { items: walk.items, receivers: walk.receivers, unread: walk.unread };
}

function walkFrom(
  walk: Walk,
  start: ts.Node,
  comp: Comp,
  inside: boolean,
  depth: number,
  initialPath: readonly string[] = []
): void {
  const pathKey = `${comp.id}:${inside}:${JSON.stringify(initialPath)}`;
  const seen = walk.seen.get(start) ?? new Set<string>();
  if (seen.has(pathKey)) return;
  seen.add(pathKey);
  walk.seen.set(start, seen);
  if (depth > MAX_DEPTH) {
    unreadAt(walk, start, "sits deeper than the census reads");
    return;
  }
  const push = (item: Omit<Item, "inside" | "unit">) =>
    walk.items.push({ ...item, inside, unit: comp });
  // The properties of an object literal the JSX sits in, outermost first, so a slot handed over
  // as `anchoredThread={{ children: <X /> }}` is followed as `anchoredThread.children`.
  let path = [...initialPath];
  let child: ts.Node = start;
  let current: ts.Node | undefined = start.parent;
  while (current !== undefined && child !== comp.fn) {
    if (ts.isPropertyAssignment(current) && child === current.initializer) {
      path.unshift(current.name.getText());
    }
    if (ts.isArrayLiteralExpression(current)) {
      path.unshift(String(current.elements.indexOf(child as ts.Expression)));
    }
    if (ts.isJsxElement(current) && child !== current.openingElement) {
      // The forms read each element the mount sits in for what the layout changes about it: a
      // class, a role, a dialog's ref.
      push({
        at: where(current.openingElement),
        deps: [],
        expression: `<${text(current.openingElement.tagName)}>`,
        kind: "element",
        node: current.openingElement,
      });
      const key = attribute(current, "key");
      if (key?.initializer !== undefined) {
        push({
          at: where(key),
          deps: dependsOn(key.initializer, comp),
          expression: `<${text(current.openingElement.tagName)} ${text(key)}>`,
          kind: "key",
          node: key.initializer,
        });
      }
      const hidden = attribute(current, "hidden");
      if (hidden !== undefined) {
        push({
          at: where(hidden),
          deps: hidden.initializer === undefined ? [] : dependsOn(hidden.initializer, comp),
          expression: `<${text(current.openingElement.tagName)} ${text(hidden)}>`,
          kind: "conditional",
          node: hidden.initializer,
        });
      }
      const tag = current.openingElement.tagName;
      if (!isPlainTag(tag)) {
        const children = current.children.filter(
          (node) =>
            !(ts.isJsxText(node) && node.containsOnlyTriviaWhiteSpaces) &&
            !(ts.isJsxExpression(node) && node.expression === undefined)
        );
        const childPath =
          children.length > 1 ? [String(children.indexOf(child as ts.JsxChild)), ...path] : path;
        const why = followElement(walk, comp, current, "children", childPath, depth + 1);
        if (why !== undefined) unreadAt(walk, current.openingElement, `<${text(tag)}> ${why}`);
      }
      path = [];
    } else if (ts.isConditionalExpression(current) && child !== current.condition) {
      push({
        at: where(current.condition),
        deps: dependsOn(current.condition, comp),
        expression: `${child === current.whenTrue ? "" : "!"}(${text(current.condition)}) ? …`,
        kind: "conditional",
        node: current.condition,
      });
    } else if (
      ts.isBinaryExpression(current) &&
      CONDITIONAL_OPERATORS.has(current.operatorToken.kind) &&
      child === current.right
    ) {
      push({
        at: where(current.left),
        deps: dependsOn(current.left, comp),
        expression: `${text(current.left)} ${current.operatorToken.getText()} …`,
        kind: "conditional",
        node: current.left,
      });
    } else if (ts.isIfStatement(current) && child !== current.expression) {
      const arm = child === current.thenStatement ? "if" : "else of if";
      push({
        at: where(current.expression),
        deps: dependsOn(current.expression, comp),
        expression: `${arm} (${text(current.expression)})`,
        kind: "conditional",
        node: current.expression,
      });
    } else if (ts.isCaseClause(current)) {
      const switched = current.parent.parent;
      push({
        at: where(current.expression),
        deps: dependsOn(switched.expression, comp),
        expression: `switch (${text(switched.expression)}) case ${text(current.expression)}`,
        kind: "conditional",
        node: switched.expression,
      });
    } else if (ts.isReturnStatement(current)) {
      earlyReturns(current, comp, push);
    } else if (ts.isJsxAttribute(current)) {
      const element = current.parent.parent;
      const tag = text(tagOf(element) as ts.Node);
      const name = current.name.getText();
      if (name === "element" && tag === "Route") {
        const path = routePath(walk.program, attribute(element, "path"));
        push({
          at: where(element),
          deps: [],
          expression: `<Route ${path}>`,
          kind: "route",
          route: true,
        });
        return;
      }
      push({
        at: where(current),
        deps: [],
        expression: `passed as <${tag} ${name}={…}>`,
        kind: "slot",
      });
      // An attribute of a plain element (an event handler, a value) draws nothing.
      if (isPlainTag(tagOf(element) as ts.JsxTagNameExpression)) return;
      const why = followElement(walk, comp, element, name, path, depth + 1);
      if (why !== undefined) unreadAt(walk, current, `<${tag} ${name}={…}> ${why}`);
      path = [];
      const key = attribute(element, "key");
      if (key?.initializer !== undefined) {
        push({
          at: where(key),
          deps: dependsOn(key.initializer, comp),
          expression: `<${tag} ${text(key)}>`,
          kind: "key",
          node: key.initializer,
        });
      }
      child = ts.isJsxOpeningElement(element) ? element.parent : element;
      current = child.parent;
      continue;
    } else if (
      (ts.isArrowFunction(current) || ts.isFunctionExpression(current)) &&
      current !== comp.fn &&
      ts.isCallExpression(current.parent) &&
      current.parent.arguments.includes(current as ts.Expression)
    ) {
      // Drawn once per item of a list: an item that leaves the list ends its mount.
      const call = current.parent;
      push({
        at: where(call),
        deps: dependsOn(call.expression, comp),
        expression: `drawn by ${text(call.expression)}(…)`,
        kind: "conditional",
        node: call.expression,
      });
    } else {
      if (ts.isVariableDeclaration(current) && !ts.isIdentifier(current.name)) {
        followBindings(walk, current, comp, inside, depth, path);
        return;
      }
      const helper = helperAt(walk.program, current, child, comp);
      if (helper !== undefined) {
        push({ at: where(current), deps: [], expression: helper.name, kind: "helper" });
        if (helper.uses.length === 0) {
          unreadAt(walk, current, `${helper.what} nowhere the census can see`);
        }
        for (const use of helper.uses) walkFrom(walk, use, comp, inside, depth + 1, path);
        return;
      }
      // A call not followed as a helper is unread unless it draws its argument unchanged.
      const why = handedTo(walk, current, child, comp);
      if (why !== undefined) unreadAt(walk, current, why);
    }
    child = current;
    current = current.parent;
  }
}

/** Why an external call draws its argument unchanged in the call's own React ancestry. */
interface CallWrapper {
  readonly reason: string;
}

/** Calls that draw what they are handed unchanged, by `<module>#<export>`.
 *  A composer, or an element holding one, handed to any other call the census does not follow
 *  is unread. */
const CALL_WRAPPERS: Readonly<Record<string, CallWrapper>> = {
  "react#createElement": {
    reason:
      "is what JSX compiles to: it makes one element of its type and props, and draws its children - each argument after the props - as they are, in that element, so what it is handed mounts and unmounts with the call's own place (`features/issue-page/useDocumentToolbars.ts` writes its two providers with it, in a file with no JSX)",
  },
  "react-dom#createPortal": {
    reason:
      "draws its first argument as it is, into another DOM node; React keeps the portal in this tree, so what it draws mounts and unmounts with the call's own place",
  },
  "features/inbox/InboxGroups.tsx#groupItems": {
    reason:
      "draws what its renderRow answers for each row it is handed, once per row (rows.map), beside the band's heading and its Show more, each a direct child of the caller's list; which rows it is handed is the caller's (drawn.flatMap, which the walk reads), so a row it draws mounts and unmounts with its place in that list",
  },
};

/** The `CALL_WRAPPERS` key of an imported function, or undefined for any other call. */
function callKey(program: Program, call: ts.CallExpression, comp: Comp): string | undefined {
  const mod = modOf(program, call);
  const exported = (name: string): string | undefined => {
    const binding = mod.imports.get(name);
    if (binding !== undefined && binding.from === undefined)
      return `${binding.spec}#${binding.name}`;
    return resolveLocal(program, mod, name);
  };
  const callee = call.expression;
  if (ts.isPropertyAccessExpression(callee) && ts.isIdentifier(callee.expression)) {
    const binding = mod.imports.get(callee.expression.text);
    return binding !== undefined && binding.from === undefined
      ? `${binding.spec}#${callee.name.text}`
      : undefined;
  }
  if (!ts.isIdentifier(callee)) return undefined;
  return lookup(callee, comp).kind === "module" ? exported(callee.text) : undefined;
}

/** Reports an argument passed to a call the census cannot follow. Calls in `CALL_WRAPPERS`
 *  draw their arguments unchanged; functions passed to a call are read by the walk itself. */
function handedTo(walk: Walk, current: ts.Node, child: ts.Node, comp: Comp): string | undefined {
  if (!ts.isCallExpression(current) || !current.arguments.includes(child as ts.Expression)) {
    return undefined;
  }
  if (ts.isArrowFunction(child) || ts.isFunctionExpression(child)) return undefined;
  const callee = text(current.expression);
  const key = callKey(walk.program, current, comp);
  const wrapper = key === undefined ? undefined : CALL_WRAPPERS[key];
  if (wrapper !== undefined) return undefined;
  const allow =
    key === undefined
      ? ""
      : `, or add ${key} to CALL_WRAPPERS in composer-census/walk.ts with why it draws what it is handed unchanged`;
  return `${callee}(…) is handed what holds the composer, and is no function the census reads (draw it through a component or a helper the census reads${allow})`;
}

/** The places `fn`, a function inside `comp`, draws its parameter `index` whole, where that
 *  parameter is one name. */
function paramUses(fn: ts.FunctionLikeDeclaration, index: number, comp: Comp): ts.Identifier[] {
  const param = fn.parameters[index];
  if (param === undefined || !ts.isIdentifier(param.name)) return [];
  const uses: ts.Identifier[] = [];
  const visit = (node: ts.Node) => {
    if (ts.isIdentifier(node) && node !== param.name) {
      const found = lookup(node, comp);
      if (found.kind === "param" && found.fn === fn && found.index === index) {
        if (drawsWhole(node)) uses.push(node);
      }
    }
    ts.forEachChild(node, visit);
  };
  if (fn.body !== undefined) visit(fn.body);
  return uses;
}

/** Follows only the selected member of a destructured slot or helper result. An empty path
 *  means the whole value, so every bound member must have a visible drawing. */
function followBindings(
  walk: Walk,
  declaration: ts.VariableDeclaration,
  comp: Comp,
  inside: boolean,
  depth: number,
  path: readonly string[]
): void {
  let followed = false;
  const visit = (name: ts.BindingName, rest: readonly string[]) => {
    if (ts.isIdentifier(name)) {
      followed = true;
      const uses = referencesOf(name.text, declaration, comp).filter(drawsWhole);
      if (uses.length === 0)
        unreadAt(walk, name, `${name.text} is drawn nowhere the census can see`);
      for (const use of uses) walkFrom(walk, use, comp, inside, depth + 1, rest);
      return;
    }
    for (const [index, element] of name.elements.entries()) {
      if (ts.isOmittedExpression(element)) continue;
      if (element.dotDotDotToken !== undefined) {
        unreadAt(walk, element, "a rest binding holds a slot the census cannot follow");
        continue;
      }
      const step = ts.isArrayBindingPattern(name)
        ? String(index)
        : (element.propertyName ?? element.name).getText();
      if (rest.length > 0 && step !== rest[0]) continue;
      visit(element.name, rest.slice(1));
    }
  };
  visit(declaration.name, path);
  if (!followed) unreadAt(walk, declaration, "the slot's selected member has no binding");
}

/** A helper `current` is, which the walk, coming up from `child`, follows to each place `comp`
 *  draws what the helper holds: a helper of its module, a local holding the JSX or a function
 *  returning it, or a helper of `comp`'s own that `child` is handed to, by its parameter. Answers
 *  its name, those places, and what it is, for the line saying the census can see none of them. */
function helperAt(
  program: Program,
  current: ts.Node,
  child: ts.Node,
  comp: Comp
): { readonly name: string; readonly uses: readonly ts.Node[]; readonly what: string } | undefined {
  if (isModuleHelper(current) && current !== comp.fn) {
    // A helper of its module, outside every component: follow each place a component it is
    // drawn in reads it, `comp` here, directly or through another helper of a module.
    const name = helperName(current);
    return {
      name,
      uses: moduleRefs(program, helperId(program, current)).filter(
        (ref) => drawsWhole(ref) && drawnIn(program, ref).includes(comp)
      ),
      what: `${name}, a helper of its module, is drawn in ${comp.name}`,
    };
  }
  if (ts.isVariableDeclaration(current) && ts.isIdentifier(current.name)) {
    // A local holding the JSX, or a helper returning it: follow each place it is used.
    const name = current.name.text;
    return {
      name,
      uses: referencesOf(name, current, comp).filter(drawsWhole),
      what: `${name}, a local of ${comp.name}, is drawn`,
    };
  }
  if (ts.isFunctionDeclaration(current) && current !== comp.fn) {
    const name = current.name?.text ?? "(anonymous)";
    return {
      name,
      uses: referencesOf(name, current, comp).filter(drawsWhole),
      what: `${name}, a helper of ${comp.name}, is drawn`,
    };
  }
  if (
    !ts.isCallExpression(current) ||
    !ts.isIdentifier(current.expression) ||
    !current.arguments.includes(child as ts.Expression)
  ) {
    return undefined;
  }
  // Handed to a helper of the component's own (`page(list, row)`): follow its parameter to
  // where the helper draws it, and from there to where the helper is called.
  const callee = lookup(current.expression, comp);
  const init = callee.kind === "local" ? callee.decl.initializer : undefined;
  const fn =
    init !== undefined && (ts.isArrowFunction(init) || ts.isFunctionExpression(init))
      ? init
      : callee.kind === "function"
        ? (callee.node as ts.FunctionDeclaration)
        : undefined;
  const index = current.arguments.indexOf(child as ts.Expression);
  const param = fn?.parameters[index];
  if (fn === undefined || param === undefined || !ts.isIdentifier(param.name)) return undefined;
  return {
    name: param.name.text,
    uses: paramUses(fn, index, comp),
    what: `${current.expression.text}, a helper of ${comp.name}, draws its ${param.name.text}`,
  };
}

/** The `if (…) return` statements before `statement` in its blocks, each of which ends the mount
 *  while its condition holds. */
function earlyReturns(
  statement: ts.Node,
  comp: Comp,
  push: (item: Omit<Item, "inside" | "unit">) => void
): void {
  let child: ts.Node = statement;
  let current: ts.Node | undefined = statement.parent;
  while (current !== undefined && child !== comp.fn) {
    if (ts.isBlock(current)) {
      for (const sibling of current.statements) {
        if (sibling === child) break;
        if (ts.isIfStatement(sibling) && containsReturn(sibling.thenStatement)) {
          push({
            at: where(sibling.expression),
            deps: dependsOn(sibling.expression, comp),
            expression: `if (${text(sibling.expression)}) return …`,
            kind: "early return",
            node: sibling.expression,
          });
        }
      }
    }
    if (ts.isFunctionLike(current)) break;
    child = current;
    current = current.parent;
  }
}

/** Whether `use` places the slot or element it names whole (`placed`). */
const drawsWhole = (use: ts.Node): boolean => placed(use, []) !== undefined;

/** Whether a use of a slot prop places the slot itself: drawn as a child, passed on whole to
 *  another element, portalled, or returned. Answers the parts of `subpath` still to reach, or
 *  undefined where the use only reads something out of the prop (a field, a test). */
function placed(use: ts.Node, subpath: readonly string[]): string[] | undefined {
  let node: ts.Node = use;
  const rest = [...subpath];
  for (;;) {
    const parent: ts.Node = node.parent;
    if (
      ts.isCallExpression(parent) &&
      (parent.expression === node ||
        (ts.isPropertyAccessExpression(parent.expression) &&
          /^(map|flatMap)$/.test(parent.expression.name.text) &&
          parent.arguments.includes(node as ts.Expression)))
    ) {
      // A helper called, or handed to `map`, draws what it returns where the call's value goes.
      node = parent;
      continue;
    }
    if (ts.isPropertyAccessExpression(parent) && parent.expression === node) {
      if (rest.length === 0 || parent.name.text !== rest[0]) return undefined;
      rest.shift();
    } else if (
      ts.isConditionalExpression(parent)
        ? parent.condition === node
        : ts.isBinaryExpression(parent)
          ? !CONDITIONAL_OPERATORS.has(parent.operatorToken.kind) || parent.right !== node
          : !(
              ts.isParenthesizedExpression(parent) ||
              ts.isNonNullExpression(parent) ||
              ts.isAsExpression(parent) ||
              ts.isArrayLiteralExpression(parent) ||
              ts.isSpreadElement(parent)
            )
    ) {
      if (ts.isJsxExpression(parent)) {
        return rest.every((step) => /^\d+$/.test(step)) || ts.isJsxAttribute(parent.parent)
          ? rest
          : undefined;
      }
      if (ts.isJsxSpreadAttribute(parent)) return rest;
      if (ts.isVariableDeclaration(parent) && parent.initializer === node) return rest;
      if (
        ts.isCallExpression(parent) &&
        ts.isIdentifier(parent.expression) &&
        parent.arguments.includes(node as ts.Expression) &&
        rest.length === 0
      ) {
        // Handed to a helper; the walk up follows the helper's parameter, where the helper is
        // the component's own or its module's.
        return rest;
      }
      if (ts.isReturnStatement(parent) || ts.isArrowFunction(parent)) {
        return rest.length === 0 ? rest : undefined;
      }
      if (
        ts.isCallExpression(parent) &&
        parent.arguments.includes(node as ts.Expression) &&
        /createPortal$/.test(parent.expression.getText()) &&
        rest.length === 0
      ) {
        node = parent;
        continue;
      }
      return undefined;
    }
    node = parent;
  }
}

/** Records what between the place a walk started from and the routes the walk cannot read. */
function unreadAt(walk: Walk, node: ts.Node, what: string): void {
  walk.unread.push(`${where(node)}: ${what}`);
}

/** A tag of the platform's own (`div`), which draws what it holds as it is. */
function isPlainTag(tag: ts.JsxTagNameExpression): boolean {
  return ts.isJsxNamespacedName(tag) || (ts.isIdentifier(tag) && /^[a-z]/.test(tag.text));
}

/** Library elements that draw what they wrap as it is, by `<module>#<export>`, each with why the
 *  census reads it as a plain element. Any other library element between a mount and the routes
 *  is unread. */
const LIBRARY_WRAPPERS: Readonly<Record<string, string>> = {
  "react#Fragment": "draws its children and nothing else",
  "react#Suspense":
    "draws its children, or its fallback until they first load; a tree it has drawn that suspends again is hidden and kept, not unmounted",
  "@base-ui/react/popover#Popover.Root":
    "provides popover state and draws its children unchanged; only its Portal and Popup remove popup content, so a ReadingPane passed through the app's Popover root keeps its own mount and draft ancestry",
  "@base-ui/react/dialog#Dialog.Root":
    "provides dialog state and draws its children unchanged; only its Portal and Popup remove popup content, so retained content outside them stays mounted when the root closes",
  "@base-ui/react/dialog#Dialog.Portal":
    "portals its children without changing their React ancestry; the dialog's open state controls its lifetime unless keepMounted retains it, and the app's popup branches are still walked",
  "@base-ui/react/dialog#Dialog.Popup":
    "draws its children inside the dialog's focus and scroll-lock owner; it shares the root's open/keepMounted lifetime with its portal, without re-addressing the children",
  "@base-ui/react/tabs#Tabs.Root":
    "provides the selected tab and draws its children unchanged; each Panel, not the root, decides whether its content stays mounted",
  "@base-ui/react/tabs#Tabs.Panel":
    "draws the selected panel's children, or keeps an inactive panel mounted when keepMounted is true; the comments panel passes keepMounted, and the caller's tab branches remain part of the walk",
};

/** The binding element of a component's props that `name` is read out of. */
function propBinding(comp: Comp, name: string): ts.BindingElement | undefined {
  const patterns: ts.BindingName[] = [];
  if (comp.cls === undefined) {
    const first = comp.fn.parameters[0];
    if (first !== undefined) patterns.push(first.name);
  } else {
    const visit = (node: ts.Node) => {
      if (ts.isVariableDeclaration(node) && node.initializer && isThis(node.initializer, "props")) {
        patterns.push(node.name);
      }
      ts.forEachChild(node, visit);
    };
    if (comp.fn.body !== undefined) visit(comp.fn.body);
  }
  for (const pattern of patterns) {
    const hit = bindingNamed(pattern, name);
    if (hit !== undefined && hit !== true) return hit;
  }
  return undefined;
}

/** A tag a component takes as a prop (`as: Tag = "div"`), which draws a plain element where its
 *  default and every value the component's users pass are strings. */
function plainTagProp(program: Program, comp: Comp, tag: ts.Identifier): boolean {
  const found = lookup(tag, comp);
  if (found.kind !== "prop") return false;
  const fallback = propBinding(comp, tag.text)?.initializer;
  if (fallback !== undefined && !ts.isStringLiteralLike(fallback)) return false;
  return (program.usesById.get(comp.id) ?? []).every(({ element }) => {
    if (spreads(element).length > 0) return false;
    const passed = attribute(element, found.prop);
    if (passed === undefined) return fallback !== undefined;
    const value = passed.initializer;
    return (
      value !== undefined &&
      (ts.isStringLiteral(value) ||
        (ts.isJsxExpression(value) &&
          value.expression !== undefined &&
          ts.isStringLiteralLike(value.expression)))
    );
  });
}

/** The external export behind a tag, including a package member or a source alias such as
 *  `export const Tabs = BaseTabs.Root`. Only exact LIBRARY_WRAPPERS entries are transparent. */
function libraryReference(
  program: Program,
  mod: Mod,
  node: ts.Node,
  depth = 0
): string | undefined {
  if (depth > MAX_DEPTH) return undefined;
  if (ts.isPropertyAccessExpression(node)) {
    const parent = libraryReference(program, mod, node.expression, depth + 1);
    return parent === undefined ? undefined : `${parent}.${node.name.text}`;
  }
  if (!ts.isIdentifier(node)) return undefined;
  const binding = mod.imports.get(node.text);
  if (binding !== undefined && binding.from === undefined) {
    return `${binding.spec}#${binding.name}`;
  }
  const declaration = declOf(program, resolveLocal(program, mod, node.text));
  return declaration !== undefined &&
    ts.isVariableDeclaration(declaration) &&
    declaration.initializer !== undefined
    ? libraryReference(program, modOf(program, declaration), declaration.initializer, depth + 1)
    : undefined;
}

function libraryKey(program: Program, element: ts.Node): string | undefined {
  const tag = tagOf(element);
  return tag === undefined ? undefined : libraryReference(program, modOf(program, element), tag);
}

/** Whether an element the census reads no component for draws what it wraps as it is: a
 *  context's provider, a library element known to, or a plain tag its component takes as a
 *  string. */
function drawsAsItIs(program: Program, comp: Comp, element: ts.Node): boolean {
  const mod = modOf(program, element);
  const tag = tagOf(element) as ts.JsxTagNameExpression;
  const context =
    ts.isPropertyAccessExpression(tag) && tag.name.text === "Provider" ? tag.expression : tag;
  if (ts.isIdentifier(context)) {
    const decl = declOf(program, resolveLocal(program, mod, context.text));
    const init =
      decl !== undefined && ts.isVariableDeclaration(decl) ? decl.initializer : undefined;
    if (init !== undefined && calleeName(init) === "createContext") return true;
  }
  const key = libraryKey(program, element);
  if (key !== undefined && LIBRARY_WRAPPERS[key] !== undefined) return true;
  return ts.isIdentifier(tag) && plainTagProp(program, comp, tag);
}

/** Follows a slot handed to the component an element draws, its `prop` (`children`, for what
 *  the element wraps), into that component's body. Answers why the census cannot, where it
 *  cannot: the element names no component it reads, or the component draws the slot nowhere it
 *  can see; for an element it cannot read, with the ways out. */
function followElement(
  walk: Walk,
  comp: Comp,
  element: ts.Node,
  prop: string,
  subpath: readonly string[],
  depth: number
): string | undefined {
  const { program } = walk;
  const id = tagComp(program, modOf(program, element), element);
  if (id !== undefined && program.comps.has(id)) {
    return followSlot(walk, id, prop, subpath, depth);
  }
  if (prop === "children" && drawsAsItIs(program, comp, element)) return undefined;
  // A library element is read as a plain one (`LIBRARY_WRAPPERS`) only where it wraps the slot,
  // and only for the tags `drawsAsItIs` reads that table for (`libraryKey`).
  const wrapper =
    prop === "children" && libraryKey(program, element) !== undefined
      ? ", or add it to LIBRARY_WRAPPERS in composer-census/walk.ts with why it draws its children unchanged"
      : "";
  return id === undefined || declOf(program, id) === undefined
    ? `is no component of the code the census reads (draw it through a component the census reads${wrapper})`
    : "is no function or class component the census reads (draw it through a component the census reads)";
}

/** Where `receiver` draws what it was handed as `prop` (at `subpath` inside it, for an object
 *  handed over), and what decides whether it does: a class component's through `this.props`.
 *  A function component that spreads its whole props into a component's element hands the slot
 *  on to it (`handsOn`), and the census follows it there. Answers why the census cannot follow
 *  it, where it cannot. */
function followSlot(
  walk: Walk,
  receiverId: string,
  prop: string,
  subpath: readonly string[],
  depth: number
): string | undefined {
  const receiver = walk.program.comps.get(receiverId);
  if (receiver?.fn.body === undefined) return "is no component with a body the census reads";
  if (depth > MAX_DEPTH) return "sits deeper than the census reads";
  let drawn = false;
  const visit = (node: ts.Node) => {
    let start: ts.Node | undefined;
    if (ts.isIdentifier(node)) {
      const parent = node.parent;
      const isName =
        (ts.isPropertyAccessExpression(parent) && parent.name === node) ||
        (ts.isBindingElement(parent) && (parent.name === node || parent.propertyName === node));
      if (!isName) {
        const found = lookup(node, receiver);
        if (found.kind === "prop" && found.prop === prop) {
          const path = found.path ?? [];
          const common = Math.min(path.length, subpath.length);
          if (path.slice(0, common).every((step, index) => step === subpath[index])) {
            start = node;
          }
        }
        if (
          found.kind === "props-object" &&
          !found.without?.includes(prop) &&
          ts.isPropertyAccessExpression(parent) &&
          parent.name.text === prop
        ) {
          start = parent;
        }
        if (
          found.kind === "props-object" &&
          !found.without?.includes(prop) &&
          ts.isJsxSpreadAttribute(parent) &&
          handsOn(parent, prop)
        ) {
          drawn = true;
          walk.receivers.add(receiverId);
          followSpread(walk, parent, receiver, prop, subpath, depth);
        }
      }
    } else if (
      receiver.cls !== undefined &&
      ts.isPropertyAccessExpression(node) &&
      isThis(node.expression, "props") &&
      node.name.text === prop
    ) {
      start = node;
    }
    const found =
      start !== undefined && ts.isIdentifier(start) ? lookup(start, receiver) : undefined;
    const boundPath = found?.kind === "prop" ? (found.path ?? []) : [];
    const rest = start === undefined ? undefined : placed(start, subpath.slice(boundPath.length));
    if (start !== undefined && rest !== undefined) {
      drawn = true;
      walk.receivers.add(receiverId);
      walkFrom(walk, start, receiver, true, depth, rest);
    }
    ts.forEachChild(node, visit);
  };
  visit(receiver.fn.body);
  return drawn ? undefined : `draws its ${prop} nowhere the census can see`;
}

/** Whether `spread`, a component's whole props spread into an element (`<Inner {...props} />`),
 *  hands `prop` on to that element: the element is a component's, no attribute or spread after
 *  the spread may pass it again, and, for `children`, the element wraps nothing of its own. A
 *  plain element is not followed, so a slot spread onto one alone is unread. */
function handsOn(spread: ts.JsxSpreadAttribute, prop: string): boolean {
  const element = spread.parent.parent;
  if (isPlainTag(tagOf(element) as ts.JsxTagNameExpression)) return false;
  const { properties } = spread.parent;
  const after = properties.slice(properties.indexOf(spread) + 1);
  if (after.some((other) => ts.isJsxSpreadAttribute(other) || other.name.getText() === prop)) {
    return false;
  }
  return !(
    prop === "children" &&
    ts.isJsxOpeningElement(element) &&
    element.parent.children.some(
      (child) => !(ts.isJsxText(child) && child.containsOnlyTriviaWhiteSpaces)
    )
  );
}

/** Follows a slot `receiver` hands on in a spread of its whole props (`handsOn`), as the walk
 *  follows one passed on by name: into the component the element draws, and up from the element
 *  in `receiver`. */
function followSpread(
  walk: Walk,
  spread: ts.JsxSpreadAttribute,
  receiver: Comp,
  prop: string,
  subpath: readonly string[],
  depth: number
): void {
  const element = spread.parent.parent;
  const passed = `<${text(tagOf(element) as ts.Node)} ${text(spread)}>`;
  walk.items.push({
    at: where(spread),
    deps: [],
    expression: `passed as ${passed}`,
    inside: true,
    kind: "slot",
    unit: receiver,
  });
  const why = followElement(walk, receiver, element, prop, subpath, depth + 1);
  if (why !== undefined) unreadAt(walk, spread, `${passed} ${why}`);
  walkFrom(walk, ts.isJsxOpeningElement(element) ? element.parent : element, receiver, true, depth);
}
