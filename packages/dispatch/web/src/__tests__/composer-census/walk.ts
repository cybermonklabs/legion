/**
 * The composer census (INFRA-1503), its walk up: from a mount, or from a place a component above
 * mounts is drawn, up through what draws it in its component to the top of that component's code
 * or to a route, into the body of each component it is handed to in a slot, through each helper
 * it is drawn through, into each function a page registers for a call it is handed to
 * (`CALL_WRAPPERS`), and into the function a caller hands a slot's receiver as a prop where the
 * receiver calls that prop with it (`followCalled`). In a slot's receiver, a branch the element
 * the walk came in through decides with what it passes is no item, and the walk goes on through
 * it (`decidedBy`). `readTrees` (`trees.ts`) walks up from each mount and each place once and
 * keeps the walk on it (`Mount.walked`, `Edge.walked`): the trees read its branches, keys, routes
 * and early returns, and the forms (`forms.ts`) read the same items and each element it passes,
 * so the two never read two walks that could differ. The place of a page of `ROUTES`, which
 * `app.tsx` draws in a map over `ROUTES`, is not walked: `readTrees` gives it the route lines of
 * its entry instead (`routeWalk`).
 */
import * as ts from "typescript";

import {
  attribute,
  attributesOf,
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
  modOf,
  moduleRefs,
  type Program,
  readIdentifiers,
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
  /** Whether the walk reached it inside a component it does not climb out of, whose props its
   *  callers decide: a slot's receiver, the component registering a function it followed, or the
   *  component of the element drawing a receiver that it does not climb out of either, where the
   *  walk followed a function that element hands the receiver (`followCalled`). */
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
  /** The components a slot, a registered function or a function prop was followed into, which
   *  the place sits in. */
  readonly receivers: ReadonlySet<string>;
  /** What between the place and the routes the walk met and cannot read, each with where it is. */
  readonly unread: readonly string[];
}

/** A walk up as it runs: what it has gathered so far, and the nodes it has started from, each
 *  with the drawings it started from them in, so that it starts from none twice in one drawing. */
interface Walk {
  readonly program: Program;
  readonly items: Item[];
  readonly receivers: Set<string>;
  readonly unread: string[];
  readonly seen: Map<ts.Node, (Drawing | undefined)[]>;
}

/** An element drawing a component, as a walk came into that component through it, a slot's
 *  receiver: the element, the component whose code holds it, whether the walk was inside a
 *  receiver there, and how the walk came into that component in turn (`via`), where it came in
 *  through an element. What the element passes decides the receiver's branches it fixes
 *  (`decidedBy`), and the function props the receiver calls are the ones it hands
 *  (`followCalled`). */
interface Drawing {
  readonly element: ts.Node;
  readonly unit: Comp;
  readonly inside: boolean;
  readonly via: Drawing | undefined;
}

/** Whether two drawings are one: the same elements in the same components, all the way out. */
function sameDrawing(a: Drawing | undefined, b: Drawing | undefined): boolean {
  if (a === undefined || b === undefined) return a === b;
  return a.element === b.element && a.unit === b.unit && sameDrawing(a.via, b.via);
}

/** How many steps a walk follows from where it started: each slot followed into the component it
 *  is handed to, each registered function followed into from the call drawing what it answers,
 *  each function prop followed into from the receiver's call of it, and each helper, local or
 *  parameter followed to where it is drawn, is one step.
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
  initialPath: readonly string[] = [],
  // The function a walk from inside a registered function ends at (`followRegistered`): above
  // it is only how that function was registered, and the walk that met the call drawing what
  // the function answers goes on from that call.
  top?: ts.Node,
  // The element the walk came into `comp` through, where `comp` is a slot's receiver.
  drawing?: Drawing
): void {
  const starts = walk.seen.get(start) ?? [];
  if (starts.some((other) => sameDrawing(other, drawing))) return;
  starts.push(drawing);
  walk.seen.set(start, starts);
  if (depth > MAX_DEPTH) {
    unreadAt(walk, start, "sits deeper than the census reads");
    return;
  }
  const push = (item: Omit<Item, "inside" | "unit">) =>
    walk.items.push({ ...item, inside, unit: comp });
  // A branch the element `drawing` decides with what it passes is no item: it never changes
  // while that element draws `comp`. The walk goes on through it, on either side.
  const branch = (
    item: Omit<Item, "inside" | "unit">,
    decisive: readonly (ts.Node | undefined)[] = [item.node]
  ) => {
    if (!decidedBy(drawing, item.deps, decisive, comp)) push(item);
  };
  // The properties of an object literal the JSX sits in, outermost first, so a slot handed over
  // as `anchoredThread={{ children: <X /> }}` is followed as `anchoredThread.children`.
  let path = [...initialPath];
  let child: ts.Node = start;
  let current: ts.Node | undefined = start.parent;
  while (current !== undefined && current !== top && child !== comp.fn) {
    if (ts.isPropertyAssignment(current) && child === current.initializer) {
      path.unshift(current.name.getText());
    } else if (ts.isCallExpression(current) && current.arguments.includes(child as ts.Expression)) {
      // An object literal handed to a call is the call's argument, not the value of an attribute
      // further up, so its properties name no part of that attribute's slot.
      path = [];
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
        branch({
          at: where(hidden),
          deps: hidden.initializer === undefined ? [] : dependsOn(hidden.initializer, comp),
          expression: `<${text(current.openingElement.tagName)} ${text(hidden)}>`,
          kind: "conditional",
          node: hidden.initializer,
        });
      }
      const tag = current.openingElement.tagName;
      if (!isPlainTag(tag)) {
        const drawn: Drawing = { element: current, inside, unit: comp, via: drawing };
        const why = followElement(walk, drawn, "children", [], depth + 1);
        if (why !== undefined) unreadAt(walk, current.openingElement, `<${text(tag)}> ${why}`);
      }
    } else if (ts.isConditionalExpression(current) && child !== current.condition) {
      branch({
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
      branch({
        at: where(current.left),
        deps: dependsOn(current.left, comp),
        expression: `${text(current.left)} ${current.operatorToken.getText()} …`,
        kind: "conditional",
        node: current.left,
      });
    } else if (ts.isIfStatement(current) && child !== current.expression) {
      const arm = child === current.thenStatement ? "if" : "else of if";
      branch({
        at: where(current.expression),
        deps: dependsOn(current.expression, comp),
        expression: `${arm} (${text(current.expression)})`,
        kind: "conditional",
        node: current.expression,
      });
    } else if (ts.isCaseClause(current)) {
      const switched = current.parent.parent;
      branch(
        {
          at: where(current.expression),
          deps: dependsOn(switched.expression, comp),
          expression: `switch (${text(switched.expression)}) case ${text(current.expression)}`,
          kind: "conditional",
          node: switched.expression,
        },
        [switched.expression, current.expression]
      );
    } else if (ts.isReturnStatement(current)) {
      earlyReturns(current, comp, branch);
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
      const drawn: Drawing = { element, inside, unit: comp, via: drawing };
      const why = followElement(walk, drawn, name, path, depth + 1);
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
      const helper = helperAt(walk.program, current, child, comp);
      if (helper !== undefined) {
        push({ at: where(current), deps: [], expression: helper.name, kind: "helper" });
        if (helper.uses.length === 0) {
          unreadAt(walk, current, `${helper.what} nowhere the census can see`);
        }
        for (const use of helper.uses) {
          walkFrom(walk, use, comp, inside, depth + 1, [], top, drawing);
        }
        return;
      }
      const called = calledProp(current, child, comp);
      if (called !== undefined && ts.isCallExpression(current)) {
        // Handed to a function the element drawing `comp` hands it as a prop: drawn where that
        // function draws it, and what the function answers where the call stands.
        push({
          at: where(current),
          deps: [],
          expression: `handed to ${text(current.expression)}(…)`,
          kind: "slot",
        });
        followCalled(walk, comp, current, called, drawing, depth + 1);
      } else {
        // Handed to a call the census does not follow as a helper: unread, unless the call
        // draws what it is handed as it is, or where each function registered for it draws it
        // (`CALL_WRAPPERS`).
        const why = handedTo(walk, current, child, comp, depth + 1);
        if (why !== undefined) unreadAt(walk, current, why);
      }
    }
    child = current;
    current = current.parent;
  }
}

/** What a composer handed to a call the census does not follow as a helper - from a package, a
 *  value a hook returns - may be drawn inside: `CALL_WRAPPERS` names the calls that draw it as
 *  it is, or where a function registered for the call draws it. */
interface CallWrapper {
  /** Why the census reads the call as drawing what it is handed unchanged, or, with
   *  `registeredBy`, as drawing it where each registered function draws its parameter. */
  readonly reason: string;
  /** The hook (`<module>#<name>`) that code hands, as its first argument, the function the call
   *  calls: the census follows what the call is handed into each function the hook's callers
   *  register, as it follows a slot into the component it is handed to (`followRegistered`). */
  readonly registeredBy?: string;
}

/** Calls that draw what they are handed, by `<module>#<export>` for a function a module exports,
 *  or `<module>#<export>()` for the value such a hook returns, each with why: as it is, or, for a
 *  function code registers through a hook, where each registered function draws it, which the
 *  walk reads. A composer, or an element holding one, handed to any other call the census does
 *  not follow is unread. */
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
  "features/issue-page/margin-slot.tsx#useMarginSlotFill()": {
    reason:
      "the page's own fill of the margin's slot: the function a page last registered through useFillMarginSlot (MarginSlotProvider holds it in state), or undefined while none is registered, when SheetBody draws nothing in its place. Called during SheetBody's render, it answers what SheetBody draws, so what it is handed is drawn where the registered function draws its parameter, and mounts and unmounts with that place under SheetBody's own; the walk reads each function a caller of useFillMarginSlot hands it",
    registeredBy: "features/issue-page/margin-slot.tsx#useFillMarginSlot",
  },
};

/** The `CALL_WRAPPERS` key of a call's function: `<module>#<export>` for one a module exports,
 *  a package's by the name it exports it under, and `<module>#<export>()` for a local holding
 *  what such a hook returns (`const fill = useMarginSlotFill()`). Undefined for any other. */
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
  const found = lookup(callee, comp);
  if (found.kind === "module") return exported(callee.text);
  if (found.kind !== "local" || found.element !== undefined) return undefined;
  const init = found.decl.initializer;
  if (init === undefined || !ts.isCallExpression(init) || !ts.isIdentifier(init.expression)) {
    return undefined;
  }
  const hook = exported(init.expression.text);
  return hook === undefined ? undefined : `${hook}()`;
}

/** What `current` does with `child`, where the walk, coming up from `child`, finds it handed to a
 *  call the census does not follow as a helper. A call of `CALL_WRAPPERS` draws it as it is, or
 *  where each function registered for the call draws it, which the walk is taken into here
 *  (`followRegistered`, `depth` steps from where it started). Answers why the census cannot read
 *  any other call: it draws what it is handed somewhere the census does not follow. Undefined
 *  where `current` is no such call (no call, `child` no argument of it, `child` a function, which
 *  the walk reads as drawn by the call) or a call of `CALL_WRAPPERS`. */
function handedTo(
  walk: Walk,
  current: ts.Node,
  child: ts.Node,
  comp: Comp,
  depth: number
): string | undefined {
  if (!ts.isCallExpression(current) || !current.arguments.includes(child as ts.Expression)) {
    return undefined;
  }
  if (ts.isArrowFunction(child) || ts.isFunctionExpression(child)) return undefined;
  const callee = text(current.expression);
  const key = callKey(walk.program, current, comp);
  const wrapper = key === undefined ? undefined : CALL_WRAPPERS[key];
  if (wrapper !== undefined) {
    if (wrapper.registeredBy !== undefined) {
      const index = current.arguments.indexOf(child as ts.Expression);
      followRegistered(walk, wrapper.registeredBy, index, depth);
    }
    return undefined;
  }
  const allow =
    key === undefined
      ? ""
      : `, or add ${key} to CALL_WRAPPERS in composer-census/walk.ts with why it draws what it is handed unchanged`;
  return `${callee}(…) is handed what holds the composer, and is no function the census reads (draw it through a component or a helper the census reads${allow})`;
}

/** Follows what a call of a registered function is handed, its argument `index`, into each
 *  function the callers of `hook` (`<module>#<name>`) hand it, as a slot is followed into the
 *  component it is handed to: from each place the function draws that parameter, up to the
 *  function and no further, since the walk that met the call goes on from the call. A caller the
 *  census cannot read - the hook read but not called, called in no component the census reads,
 *  handed no function it reads, or one drawing the parameter nowhere it can see - is unread
 *  where it reads or calls the hook. */
function followRegistered(walk: Walk, hook: string, index: number, depth: number): void {
  const { program } = walk;
  const name = hook.slice(hook.lastIndexOf("#") + 1);
  for (const ref of moduleRefs(program, hook)) {
    const call = ref.parent;
    if (!ts.isCallExpression(call) || call.expression !== ref) {
      unreadAt(walk, ref, `${name} is read as a value, not called, so what it registers is unread`);
      continue;
    }
    const owners = drawnIn(program, call);
    if (owners.length === 0) {
      unreadAt(walk, call, `${name}(…) is called in no component the census reads`);
    }
    for (const owner of owners) {
      const fn = registeredFunction(call.arguments[0], owner);
      const uses = fn === undefined ? [] : paramUses(fn, index, owner);
      if (fn === undefined || uses.length === 0) {
        const why =
          fn === undefined
            ? `is handed no function the census reads (hand it a function written there, or a local of ${owner.name} holding one or its useCallback and assigned nowhere else)`
            : "registers a function that draws what it is handed nowhere the census can see";
        unreadAt(walk, call, `${name}(…) ${why}, so the call drawing what it registers is unread`);
        continue;
      }
      walk.receivers.add(owner.id);
      for (const use of uses) walkFrom(walk, use, owner, true, depth, [], fn);
    }
  }
}

/** The prop of `comp` that `current`, a call `child` is handed to, calls, with the argument
 *  `child` is: a function its caller hands it (`render(…)`, `props.render(…)`, a class
 *  component's `this.props.render(…)`). Undefined where `current` is no such call, or `child` a
 *  function, which the walk reads as drawn by the call. */
function calledProp(
  current: ts.Node,
  child: ts.Node,
  comp: Comp
): { readonly prop: string; readonly index: number } | undefined {
  if (
    !ts.isCallExpression(current) ||
    ts.isArrowFunction(child) ||
    ts.isFunctionExpression(child)
  ) {
    return undefined;
  }
  const index = current.arguments.indexOf(child as ts.Expression);
  if (index < 0) return undefined;
  const callee = current.expression;
  if (ts.isIdentifier(callee)) {
    const found = lookup(callee, comp);
    return found.kind === "prop" ? { index, prop: found.prop } : undefined;
  }
  if (!ts.isPropertyAccessExpression(callee)) return undefined;
  const props =
    comp.cls === undefined
      ? ts.isIdentifier(callee.expression) &&
        lookup(callee.expression, comp).kind === "props-object"
      : isThis(callee.expression, "props");
  return props ? { index, prop: callee.name.text } : undefined;
}

/** Follows what `comp` hands a function of its props, `called.prop`, as the call's argument
 *  `called.index`, into the function the element drawing `comp` hands it, as a slot is followed
 *  into the component it is handed to: from each place the function draws that parameter, up to
 *  the function and no further, since the walk that met the call goes on from the call, where
 *  `comp` draws what the function answers. The element is the one the walk came into `comp`
 *  through (`drawing`), else each element drawing `comp`. An element that may pass the prop in a
 *  spread the census cannot read, one handing a value that is no function the census reads, and
 *  a function drawing its parameter nowhere the census can see are unread. */
function followCalled(
  walk: Walk,
  comp: Comp,
  call: ts.CallExpression,
  called: { readonly prop: string; readonly index: number },
  drawing: Drawing | undefined,
  depth: number
): void {
  const { program } = walk;
  const { index, prop } = called;
  const shown = `${text(call.expression)}(…)`;
  const drawings = drawing === undefined ? drawingsOf(program, comp) : [drawing];
  if (drawings.length === 0) {
    unreadAt(
      walk,
      call,
      `${shown} calls a prop of ${comp.name}, which no element the census reads draws`
    );
  }
  if (drawing === undefined) {
    for (const use of program.usesById.get(comp.id) ?? []) {
      if (drawnIn(program, use.element).length === 0) {
        unreadAt(
          walk,
          use.element,
          `<${comp.name}> passes ${prop} in no component the census reads`
        );
      }
    }
  }
  for (const at of drawings) {
    const passed = passing(at, prop, 0);
    if (passed === "spread") {
      unreadAt(
        walk,
        at.element,
        `<${comp.name}> may pass ${prop} in a spread the census cannot read, so what ${shown} draws is unread`
      );
      continue;
    }
    const value = attributeExpression(passed);
    const fn = registeredFunction(value, at.unit);
    const uses = fn === undefined ? [] : paramUses(fn, index, at.unit);
    if (fn === undefined || uses.length === 0) {
      const why =
        fn === undefined
          ? `is handed no function the census reads (hand it a function written there, or a local of ${at.unit.name} holding one or its useCallback and assigned nowhere else)`
          : "is handed a function that draws what it is handed nowhere the census can see";
      unreadAt(
        walk,
        passed ?? at.element,
        `<${comp.name} ${prop}={…}> ${why}, so what ${shown} draws is unread`
      );
      continue;
    }
    walk.receivers.add(at.unit.id);
    for (const use of uses) walkFrom(walk, use, at.unit, at.inside, depth, [], fn, at.via);
  }
}

/** Each element drawing `comp`, as a walk into `comp` through it reads it, where the walk knows
 *  nothing of how it came to the element: the component the element is drawn in is one the walk
 *  does not climb out of (`Item.inside`). */
function drawingsOf(program: Program, comp: Comp): Drawing[] {
  return (program.usesById.get(comp.id) ?? []).flatMap(({ element }) =>
    drawnIn(program, element).map((unit) => ({ element, inside: true, unit, via: undefined }))
  );
}

/** The expression a JSX attribute passes, or undefined for a string, a boolean or no attribute. */
function attributeExpression(passed: ts.JsxAttribute | undefined): ts.Expression | undefined {
  const value = passed?.initializer;
  return value !== undefined && ts.isJsxExpression(value) ? value.expression : undefined;
}

/** The function `value` is in `comp`, where a hook is handed it to register or an element as a
 *  prop: one written there, or a function or a local of `comp`'s own holding one, as it is or
 *  through `useCallback`, that no assignment writes again (`reassigned`). A binding written after
 *  its declaration may hold another function by the time the call runs, so it is none. */
function registeredFunction(
  value: ts.Expression | undefined,
  comp: Comp
): ts.FunctionLikeDeclaration | undefined {
  let node = value;
  if (node !== undefined && ts.isIdentifier(node)) {
    const found = lookup(node, comp);
    if (found.kind === "function") {
      return reassigned(node.text, found.node, comp)
        ? undefined
        : (found.node as ts.FunctionDeclaration);
    }
    node =
      found.kind === "local" &&
      found.element === undefined &&
      !reassigned(node.text, found.decl, comp)
        ? found.decl.initializer
        : undefined;
  }
  if (node !== undefined && ts.isCallExpression(node) && calleeName(node) === "useCallback") {
    node = node.arguments[0];
  }
  return node !== undefined && (ts.isArrowFunction(node) || ts.isFunctionExpression(node))
    ? node
    : undefined;
}

const reassignedMemo = new WeakMap<Comp, Map<string, WeakMap<ts.Node, boolean>>>();

/** Whether an assignment writes the binding `decl` declares as `name` again (`assignedAt`): a
 *  local or a function of `comp`, where `comp` reads it (`referencesOf`), or a top-level one of its
 *  module, anywhere in that module. A `const` is never written again. */
function reassigned(
  name: string,
  decl: ts.Node,
  comp: Comp,
  references?: readonly ts.Identifier[]
): boolean {
  if (
    ts.isVariableDeclaration(decl) &&
    (ts.getCombinedNodeFlags(decl) & ts.NodeFlags.Const) !== 0
  ) {
    return false;
  }
  const saved = reassignedMemo.get(comp)?.get(name)?.get(decl);
  if (saved !== undefined) return saved;
  let found = false;
  if (!isModuleHelper(decl)) {
    found = (references ?? referencesOf(name, decl, comp)).some(assignedAt);
  } else {
    const visit = (node: ts.Node) => {
      if (found) return;
      if (ts.isIdentifier(node)) {
        if (node.text === name && assignedAt(node)) {
          const at = lookup(node, { mod: comp.mod });
          found = at.kind === "module" && at.node === decl;
        }
        return;
      }
      ts.forEachChild(node, visit);
    };
    visit(comp.mod.sf);
  }
  const byName = reassignedMemo.get(comp) ?? new Map<string, WeakMap<ts.Node, boolean>>();
  const byDeclaration = byName.get(name) ?? new WeakMap<ts.Node, boolean>();
  byDeclaration.set(decl, found);
  byName.set(name, byDeclaration);
  reassignedMemo.set(comp, byName);
  return found;
}

/** Whether `ident` is a place an assignment writes: the target of `=` or of a compound
 *  assignment, a name inside a destructuring assignment's pattern, the head of a for-in or
 *  for-of, or the operand of `++` or `--`. */
function assignedAt(ident: ts.Identifier): boolean {
  for (let node: ts.Node = ident; ; node = node.parent) {
    const parent = node.parent;
    if (ts.isBinaryExpression(parent)) return parent.left === node && isAssignment(parent);
    if (ts.isForInStatement(parent) || ts.isForOfStatement(parent)) {
      return parent.initializer === node;
    }
    if (ts.isPrefixUnaryExpression(parent) || ts.isPostfixUnaryExpression(parent)) {
      return isUpdate(parent);
    }
    if (
      !(
        ts.isParenthesizedExpression(parent) ||
        ts.isAsExpression(parent) ||
        ts.isNonNullExpression(parent) ||
        ts.isSatisfiesExpression(parent) ||
        ts.isArrayLiteralExpression(parent) ||
        ts.isObjectLiteralExpression(parent) ||
        ts.isSpreadElement(parent) ||
        ts.isSpreadAssignment(parent) ||
        (ts.isShorthandPropertyAssignment(parent) && parent.name === node) ||
        (ts.isPropertyAssignment(parent) && parent.initializer === node)
      )
    ) {
      return false;
    }
  }
}

/** Whether `node` is an assignment: `=`, or a compound one such as `+=` or `??=`. */
function isAssignment(node: ts.BinaryExpression): boolean {
  return (
    node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
    node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
  );
}

/** Whether a unary expression writes its operand: `++` or `--`, before or after it. */
function isUpdate(node: ts.PrefixUnaryExpression | ts.PostfixUnaryExpression): boolean {
  return (
    node.operator === ts.SyntaxKind.PlusPlusToken || node.operator === ts.SyntaxKind.MinusMinusToken
  );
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
        if (drawsWhole(node, comp)) uses.push(node);
      }
    }
    ts.forEachChild(node, visit);
  };
  if (fn.body !== undefined) visit(fn.body);
  return uses;
}

/** A helper `current` is, which the walk, coming up from `child`, follows to each place `comp`
 *  draws what the helper holds: a helper of its module, a local holding the JSX or a function
 *  returning it, or a helper of `comp`'s own that `child` is handed to, by its parameter. Answers
 *  its name, those places, and what it is, for the line saying the census can see none of them.
 *  A helper an assignment writes again may hold something else where it is used, so it has no
 *  such places. For a module helper, `moduleRefs` includes writes in its declaring module. */
function helperAt(
  program: Program,
  current: ts.Node,
  child: ts.Node,
  comp: Comp
): { readonly name: string; readonly uses: readonly ts.Node[]; readonly what: string } | undefined {
  const again = " that an assignment writes again";
  if (isModuleHelper(current) && current !== comp.fn) {
    // A helper of its module, outside every component: follow each place a component it is
    // drawn in reads it, `comp` here, directly or through another helper of a module.
    const name = helperName(current);
    const refs = moduleRefs(program, helperId(program, current));
    const written =
      !(
        ts.isVariableDeclaration(current) &&
        (ts.getCombinedNodeFlags(current) & ts.NodeFlags.Const) !== 0
      ) && refs.some(assignedAt);
    return {
      name,
      uses: written
        ? []
        : refs.filter((ref) => drawsWhole(ref, comp) && drawnIn(program, ref).includes(comp)),
      what: `${name}, a helper of its module${written ? again : ""}, is drawn in ${comp.name}`,
    };
  }
  if (
    (ts.isVariableDeclaration(current) && ts.isIdentifier(current.name)) ||
    (ts.isFunctionDeclaration(current) && current !== comp.fn)
  ) {
    // A local holding the JSX, or a helper returning it: follow each place it is used.
    const name =
      current.name !== undefined && ts.isIdentifier(current.name)
        ? current.name.text
        : "(anonymous)";
    const refs = referencesOf(name, current, comp);
    const written = reassigned(name, current, comp, refs);
    const kind = ts.isVariableDeclaration(current) ? "a local" : "a helper";
    return {
      name,
      uses: written ? [] : refs.filter((use) => drawsWhole(use, comp)),
      what: `${name}, ${kind} of ${comp.name}${written ? again : ""}, is drawn`,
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
  const decl =
    callee.kind === "local" ? callee.decl : callee.kind === "function" ? callee.node : undefined;
  const init = callee.kind === "local" ? callee.decl.initializer : undefined;
  const fn =
    init !== undefined && (ts.isArrowFunction(init) || ts.isFunctionExpression(init))
      ? init
      : callee.kind === "function"
        ? (callee.node as ts.FunctionDeclaration)
        : undefined;
  const name = current.expression.text;
  if (fn !== undefined && decl !== undefined && reassigned(name, decl, comp)) {
    return {
      name,
      uses: [],
      what: `${name}, a helper of ${comp.name}${again}, draws what it is handed`,
    };
  }
  const index = current.arguments.indexOf(child as ts.Expression);
  const param = fn?.parameters[index];
  if (fn === undefined || param === undefined || !ts.isIdentifier(param.name)) return undefined;
  return {
    name: param.name.text,
    uses: paramUses(fn, index, comp),
    what: `${name}, a helper of ${comp.name}, draws its ${param.name.text}`,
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

/** Whether `use`, in `comp`, places the slot or element it names whole (`placed`). */
const drawsWhole = (use: ts.Node, comp: Comp): boolean => placed(use, [], comp) !== undefined;

/** Whether a use of a slot prop in `comp` places the slot itself: drawn as a child, passed on
 *  whole to another element, handed to a helper or to a function `comp`'s caller hands it,
 *  portalled, or returned. Answers the parts of `subpath` still to reach, or undefined where the
 *  use only reads something out of the prop (a field, a test). */
function placed(use: ts.Node, subpath: readonly string[], comp: Comp): string[] | undefined {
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
        return rest.length === 0 || ts.isJsxAttribute(parent.parent) ? rest : undefined;
      }
      if (ts.isJsxSpreadAttribute(parent)) return rest;
      if (ts.isVariableDeclaration(parent) && parent.initializer === node) return rest;
      if (
        ts.isCallExpression(parent) &&
        (ts.isIdentifier(parent.expression) || calledProp(parent, node, comp) !== undefined) &&
        parent.arguments.includes(node as ts.Expression) &&
        rest.length === 0
      ) {
        // Handed to a helper, or to a function the caller of `comp` hands it as a prop; the walk
        // up follows the helper's parameter, where the helper is the component's own or its
        // module's, or the function's (`followCalled`).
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
 *  default and every value the component's users pass are strings, and no spread at a use may
 *  pass another (`spreadMayPass`). */
function plainTagProp(program: Program, comp: Comp, tag: ts.Identifier): boolean {
  const found = lookup(tag, comp);
  if (found.kind !== "prop") return false;
  const fallback = propBinding(comp, tag.text)?.initializer;
  if (fallback !== undefined && !ts.isStringLiteralLike(fallback)) return false;
  return (program.usesById.get(comp.id) ?? []).every(({ element }) => {
    if (spreads(element).some((spread) => spreadMayPass(program, spread, found.prop))) {
      return false;
    }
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

/** The `LIBRARY_WRAPPERS` key of the element's tag: an identifier imported from a package, the
 *  one tag that table is read for. Undefined for any other tag - a namespaced one such as
 *  `<ThreadPrimitive.Root>`, or one from a path the census does not hold. */
function libraryKey(program: Program, element: ts.Node): string | undefined {
  const tag = tagOf(element) as ts.JsxTagNameExpression;
  if (!ts.isIdentifier(tag)) return undefined;
  const binding = modOf(program, element).imports.get(tag.text);
  return binding !== undefined && binding.from === undefined
    ? `${binding.spec}#${binding.name}`
    : undefined;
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
  if (!ts.isIdentifier(tag)) return false;
  const key = libraryKey(program, element);
  if (key !== undefined && LIBRARY_WRAPPERS[key] !== undefined) return true;
  return plainTagProp(program, comp, tag);
}

/** Follows a slot handed to the component an element draws, its `prop` (`children`, for what
 *  the element wraps), into that component's body, the element being `drawing`'s. Answers why the
 *  census cannot, where it cannot: the element names no component it reads, or the component
 *  draws the slot nowhere it can see; for an element it cannot read, with the ways out. */
function followElement(
  walk: Walk,
  drawing: Drawing,
  prop: string,
  subpath: readonly string[],
  depth: number
): string | undefined {
  const { program } = walk;
  const { element } = drawing;
  const id = tagComp(program, modOf(program, element), element);
  if (id !== undefined && program.comps.has(id)) {
    return followSlot(walk, id, prop, subpath, depth, drawing);
  }
  if (prop === "children" && drawsAsItIs(program, drawing.unit, element)) return undefined;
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
 *  handed over) by the element `drawing`, and what decides whether it does: a class component's
 *  through `this.props`. A function component that spreads its whole props into a component's
 *  element hands the slot on to it (`handsOn`), and the census follows it there. Answers why the
 *  census cannot follow it, where it cannot. */
function followSlot(
  walk: Walk,
  receiverId: string,
  prop: string,
  subpath: readonly string[],
  depth: number,
  drawing: Drawing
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
        if (found.kind === "prop" && found.prop === prop) start = node;
        if (
          found.kind === "props-object" &&
          ts.isPropertyAccessExpression(parent) &&
          parent.name.text === prop
        ) {
          start = parent;
        }
        if (
          found.kind === "props-object" &&
          ts.isJsxSpreadAttribute(parent) &&
          handsOn(parent, prop)
        ) {
          drawn = true;
          walk.receivers.add(receiverId);
          followSpread(walk, parent, receiver, prop, subpath, depth, drawing);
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
    const rest = start === undefined ? undefined : placed(start, subpath, receiver);
    if (start !== undefined && rest !== undefined) {
      drawn = true;
      walk.receivers.add(receiverId);
      walkFrom(walk, start, receiver, true, depth, rest, undefined, drawing);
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

/** Follows a slot `receiver`, drawn by the element `drawing`, hands on in a spread of its whole
 *  props (`handsOn`), as the walk follows one passed on by name: into the component the element
 *  draws, and up from the element in `receiver`. */
function followSpread(
  walk: Walk,
  spread: ts.JsxSpreadAttribute,
  receiver: Comp,
  prop: string,
  subpath: readonly string[],
  depth: number,
  drawing: Drawing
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
  const inner: Drawing = { element, inside: true, unit: receiver, via: drawing };
  const why = followElement(walk, inner, prop, subpath, depth + 1);
  if (why !== undefined) unreadAt(walk, spread, `${passed} ${why}`);
  const from = ts.isJsxOpeningElement(element) ? element.parent : element;
  walkFrom(walk, from, receiver, true, depth, [], undefined, drawing);
}

// ---------------------------------------------------------------------------------------------
// What a slot's receiver reads while one element draws it.

/** A literal value, `undefined` among them. */
type Literal = string | number | boolean | null | undefined;

/** A value an expression of a receiver holds while one element draws it, as the census reads it:
 *  a literal; an object literal, its fields read where it is written (in `unit`, drawn by
 *  `drawing`); or the props of `receiver`, as the element `props` passes them. */
type Known =
  | { readonly literal: Literal }
  | {
      readonly object: ts.ObjectLiteralExpression;
      readonly unit: Comp;
      readonly drawing: Drawing | undefined;
    }
  | { readonly props: Drawing; readonly receiver: Comp };

/** How many steps `known` takes for one value: each local followed to its value, each prop to
 *  what the element drawing the receiver passes, each field to its object. A value further away
 *  is unread, and a branch on it an item. */
const MAX_KNOWN_STEPS = 16;

const writesMemo = new WeakMap<ts.Node, boolean>();

/** Whether the component's code writes a value: an assignment, an update or a delete, including
 *  in nested functions and a class's methods. The census does not track which object a write
 *  reaches through aliases, so any such write makes the component's props and local object
 *  values unread for constant decisions. Inline object literals remain readable at their own
 *  expression; their receiver applies this same guard before reading them through its props.
 *  A value the component's code hands on may be changed too (`changesOf`). */
function hasWrites(comp: Comp): boolean {
  const root = comp.cls ?? comp.fn;
  const saved = writesMemo.get(root);
  if (saved !== undefined) return saved;
  let written = false;
  const visit = (node: ts.Node) => {
    if (written || ts.isTypeNode(node)) return;
    if (
      (ts.isBinaryExpression(node) && isAssignment(node)) ||
      ((ts.isPrefixUnaryExpression(node) || ts.isPostfixUnaryExpression(node)) && isUpdate(node)) ||
      ts.isDeleteExpression(node)
    ) {
      written = true;
      return;
    }
    ts.forEachChild(node, visit);
  };
  visit(root);
  writesMemo.set(root, written);
  return written;
}

/** What a component's code may change, beyond its assignments (`hasWrites`), while the element
 *  `drawing` draws it: its props object itself (`props`), whose fields that element passes, or an
 *  object constant pruning reads inside its props or its locals (`objects`). Whoever can change
 *  the props object can reach every object inside it, so `props` holds only with `objects`. */
interface Changes {
  readonly props: boolean;
  readonly objects: boolean;
}

/** What a value handed on is read for (`holdsObject`): any object constant pruning reads, or the
 *  props object of one component itself. */
type Wanted = "objects" | Comp;

const changesMemo = new WeakMap<ts.Node, WeakMap<object, Changes>>();

/** The memo key of a reading with no element known to draw the component. */
const NO_DRAWING = {};

const NO_CHANGES: Changes = { objects: false, props: false };

/** The components whose code `changesOf` is reading: while it reads one, that component's props
 *  and local objects read as nothing changed them, so each value handed on is read as the object
 *  it may be. */
const readingChanges = new Set<ts.Node>();

/** What the component's code, a nested function's or a class's method's included, may change
 *  (`Changes`) while the element `drawing` draws it, by handing a value on: to a call, a `new` or
 *  a tagged template as an argument or in a spread, or as the object a method is called on
 *  (`Object.assign(options, …)`, `options.push(…)`); and to an element, which is a call of its
 *  component, as an attribute of a component's element, in the fields of a spread there
 *  (`spreadHolds`) or as what it wraps, or as any element's `ref`, whose `current` React writes.
 *  A value handed on changes the objects it holds (`holdsObject`), and the props object where it
 *  holds that object itself. A function the census reads (`calleeFunction`) that takes an argument
 *  apart in its parameter's object pattern is handed only the fields that pattern names. A method
 *  reaches the value it is called on unless `reachesThis` says it cannot; a class component's own
 *  method called on `this` is code this reading visits. Like `hasWrites`, which object is changed
 *  is not tracked: a change to the props object makes the props unread (`propsOf`), and a change to
 *  an object inside makes each object read out of the props (`field`) or held by a local
 *  (`knownName`) unread. */
function changesOf(comp: Comp, drawing: Drawing | undefined): Changes {
  const root = comp.cls ?? comp.fn;
  if (readingChanges.has(root)) return NO_CHANGES;
  const byDrawing = changesMemo.get(root) ?? new WeakMap<object, Changes>();
  changesMemo.set(root, byDrawing);
  const saved = byDrawing.get(drawing ?? NO_DRAWING);
  if (saved !== undefined) return saved;
  const seenObjects = new Set<ts.Node>();
  const seenProps = new Set<ts.Node>();
  const passesOn = (
    node:
      | ts.CallExpression
      | ts.NewExpression
      | ts.TaggedTemplateExpression
      | ts.JsxOpeningElement
      | ts.JsxSelfClosingElement,
    want: Wanted
  ): boolean => {
    const seen = want === "objects" ? seenObjects : seenProps;
    const holds = (value: ts.Node) => holdsObject(value, comp, drawing, seen, want);
    if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
      const plain = isPlainTag(node.tagName);
      return (
        node.attributes.properties.some((property) => {
          if (ts.isJsxSpreadAttribute(property)) {
            return !plain && spreadHolds(property.expression, comp, drawing, seen, want);
          }
          const name = property.name.getText();
          const value = attributeExpression(property);
          return (
            value !== undefined && name !== "key" && (!plain || name === "ref") && holds(value)
          );
        }) ||
        (!plain &&
          ts.isJsxOpeningElement(node) &&
          node.parent.children.some(
            (child) =>
              ts.isJsxExpression(child) && child.expression !== undefined && holds(child.expression)
          ))
      );
    }
    const callee = ts.isTaggedTemplateExpression(node) ? node.tag : node.expression;
    const handed: readonly ts.Expression[] = ts.isTaggedTemplateExpression(node)
      ? ts.isTemplateExpression(node.template)
        ? node.template.templateSpans.map((span) => span.expression)
        : []
      : (node.arguments ?? []);
    const fn = handed.length === 0 ? undefined : calleeFunction(callee, comp);
    // A spread at or before an argument leaves which parameter takes it unknown.
    const spread = handed.findIndex((argument) => ts.isSpreadElement(argument));
    if (
      handed.some((argument, index) => {
        const keys =
          fn === undefined || (spread >= 0 && spread <= index) ? undefined : fieldsTaken(fn, index);
        const owner = keys === undefined ? undefined : known(argument, comp, drawing, 0);
        return keys === undefined || owner === undefined
          ? holds(argument)
          : keys.some((key) =>
              key === undefined ? holds(argument) : fieldHolds(owner, key, seen, want)
            );
      })
    ) {
      return true;
    }
    const method = unwrap(callee);
    return (
      (ts.isPropertyAccessExpression(method) || ts.isElementAccessExpression(method)) &&
      method.expression.kind !== ts.SyntaxKind.ThisKeyword &&
      method.expression.kind !== ts.SyntaxKind.SuperKeyword &&
      holds(method.expression) &&
      reachesThis(method, comp, drawing)
    );
  };
  let objects = false;
  let props = false;
  const visit = (node: ts.Node) => {
    if (props || ts.isTypeNode(node)) return;
    if (
      ts.isCallExpression(node) ||
      ts.isNewExpression(node) ||
      ts.isTaggedTemplateExpression(node) ||
      ts.isJsxOpeningElement(node) ||
      ts.isJsxSelfClosingElement(node)
    ) {
      // Whatever hands on the props object hands on every object inside it.
      if (!objects) objects = passesOn(node, "objects");
      if (objects) props = passesOn(node, comp);
    }
    ts.forEachChild(node, visit);
  };
  readingChanges.add(root);
  try {
    visit(root);
  } finally {
    readingChanges.delete(root);
  }
  const changes = { objects, props };
  byDrawing.set(drawing ?? NO_DRAWING, changes);
  return changes;
}

/** The function a call of `callee` runs, where the census reads it: a function of `comp`'s own
 *  or of its module, or a local or a top-level binding of the module holding one written there,
 *  that no assignment writes again (`reassigned`). */
function calleeFunction(callee: ts.Expression, comp: Comp): ts.FunctionLikeDeclaration | undefined {
  if (!ts.isIdentifier(callee)) return undefined;
  const found = lookup(callee, comp);
  const node =
    found.kind === "function" || found.kind === "module"
      ? found.node
      : found.kind === "local" && found.element === undefined
        ? found.decl
        : undefined;
  if (node === undefined || reassigned(callee.text, node, comp)) return undefined;
  if (ts.isFunctionDeclaration(node)) return node;
  const init = ts.isVariableDeclaration(node) ? node.initializer : undefined;
  return init !== undefined && (ts.isArrowFunction(init) || ts.isFunctionExpression(init))
    ? init
    : undefined;
}

/** The fields of its argument `index` that `fn` reads, where it takes that argument apart in its
 *  parameter's object pattern and keeps nothing else of it: each a field's name, or undefined
 *  for a computed one. Undefined where it may keep the whole argument: a parameter that is one
 *  name, a rest, a pattern with a rest, no parameter there, or a function reading `arguments`. */
function fieldsTaken(
  fn: ts.FunctionLikeDeclaration,
  index: number
): readonly (string | undefined)[] | undefined {
  const param = fn.parameters[index];
  if (
    param === undefined ||
    param.dotDotDotToken !== undefined ||
    !ts.isObjectBindingPattern(param.name) ||
    param.name.elements.some((element) => element.dotDotDotToken !== undefined) ||
    (!ts.isArrowFunction(fn) && readIdentifiers(fn).some((ident) => ident.text === "arguments"))
  ) {
    return undefined;
  }
  return param.name.elements.map((element) => nameText(element.propertyName ?? element.name));
}

/** Whether the method `callee` names, called on a value that holds an object constant pruning
 *  reads, can reach that value, or hand one back: not where it holds no value at all and no plain
 *  object inherits one by that name, so that the call throws, or is an arrow function written
 *  there that reads no value holding such an object (`holdsFunction`), which has no `this` of its
 *  own and nothing of the kind to return; what such an arrow is handed is read as its arguments. */
function reachesThis(
  callee: ts.PropertyAccessExpression | ts.ElementAccessExpression,
  comp: Comp,
  drawing: Drawing | undefined
): boolean {
  const key = memberKey(callee);
  const owner = known(callee.expression, comp, drawing, 0);
  if (key === undefined || owner === undefined || "literal" in owner) return true;
  const value = field(owner, key, 0);
  if (value !== undefined) {
    return !("literal" in value && value.literal === undefined && !(key in Object.prototype));
  }
  const written = writtenField(owner, key);
  if (written === undefined || written.nodes.length !== 1) return true;
  const method = unwrap(written.nodes[0]);
  return (
    !ts.isArrowFunction(method) ||
    holdsFunction(method, written.unit, written.drawing, new Set(), "objects")
  );
}

/** Whether a spread of `node` (`{...node}`, `<Child {...node} />`), which copies its fields, hands
 *  on a value that holds what `want` names (`holdsObject`): what the fields of an object literal
 *  hold, as it is written; for a value the census cannot read, anything it holds; and for the
 *  whole props, which hands on every object inside them but never the props object, any object. A
 *  literal's fields hold none. */
function spreadHolds(
  node: ts.Node,
  comp: Comp,
  drawing: Drawing | undefined,
  seen: Set<ts.Node>,
  want: Wanted
): boolean {
  const owner = known(node, comp, drawing, 0);
  if (owner === undefined) return holdsObject(node, comp, drawing, seen, want);
  if ("props" in owner) return want === "objects";
  return !("literal" in owner) && holdsObject(owner.object, owner.unit, owner.drawing, seen, want);
}

/** Whether `value`, read by `known`, is what `want` names: any object or props, or the props of
 *  that one component. */
function wanted(value: Known, want: Wanted): boolean {
  return (
    !("literal" in value) && (want === "objects" || ("props" in value && value.receiver === want))
  );
}

/** Whether `node`, an expression of `comp` while the element `drawing` draws it, may hold what
 *  `want` names (an object constant pruning reads, or one component's props object), which whoever
 *  is handed it could change: a value `known` reads as one; what an array or an object written
 *  there holds; either value of a choice or of `&&`, `||` and `??`; a function that reads such a
 *  value, which whoever is handed it may call to reach it, and a call of one of `comp`'s own; a
 *  field `known` cannot read, as its object holds it (`fieldHolds`), or of an object it cannot
 *  read or by a key computed from a value (`memberKey`), as that object; a local holding any of
 *  these as its initializer or as the values its for-of head iterates; a parameter of a function
 *  inside `comp` holding one as its default; and `this` in a class component, which reaches its
 *  props. A value of a module or a package, a literal and an element hold none. */
function holdsObject(
  node: ts.Node,
  comp: Comp,
  drawing: Drawing | undefined,
  seen: Set<ts.Node>,
  want: Wanted
): boolean {
  const inner = unwrap(node);
  const holds = (child: ts.Node) => holdsObject(child, comp, drawing, seen, want);
  if (ts.isObjectLiteralExpression(inner)) {
    return inner.properties.some((property) => {
      if (ts.isPropertyAssignment(property)) return holds(property.initializer);
      if (ts.isShorthandPropertyAssignment(property)) return holds(property.name);
      if (ts.isSpreadAssignment(property)) {
        return spreadHolds(property.expression, comp, drawing, seen, want);
      }
      return holdsFunction(property, comp, drawing, seen, want);
    });
  }
  if (ts.isArrayLiteralExpression(inner)) return inner.elements.some(holds);
  if (ts.isConditionalExpression(inner)) return holds(inner.whenTrue) || holds(inner.whenFalse);
  if (ts.isBinaryExpression(inner)) {
    const kind = inner.operatorToken.kind;
    if (kind === ts.SyntaxKind.CommaToken || isAssignment(inner)) return holds(inner.right);
    return (
      (kind === ts.SyntaxKind.AmpersandAmpersandToken ||
        kind === ts.SyntaxKind.BarBarToken ||
        kind === ts.SyntaxKind.QuestionQuestionToken) &&
      (holds(inner.left) || holds(inner.right))
    );
  }
  if (ts.isArrowFunction(inner) || ts.isFunctionExpression(inner)) {
    return holdsFunction(inner, comp, drawing, seen, want);
  }
  if (ts.isCallExpression(inner)) {
    return ts.isIdentifier(inner.expression) && holds(inner.expression);
  }
  if (inner.kind === ts.SyntaxKind.ThisKeyword) {
    return comp.cls !== undefined && (want === "objects" || want === comp);
  }
  if (
    !ts.isIdentifier(inner) &&
    !ts.isPropertyAccessExpression(inner) &&
    !ts.isElementAccessExpression(inner)
  ) {
    return false;
  }
  const value = known(inner, comp, drawing, 0);
  if (value !== undefined) return wanted(value, want);
  if (ts.isIdentifier(inner)) {
    const found = lookup(inner, comp);
    if (found.kind === "prop") {
      const props = propsOf(comp, drawing);
      return props !== undefined && fieldHolds(props, found.prop, seen, want);
    }
    if (found.kind === "function") return holdsFunction(found.node, comp, drawing, seen, want);
    if (found.kind === "param") {
      // A parameter holds its default, and a name its pattern binds that element's default.
      const param = found.fn.parameters[found.index];
      if (param === undefined || seen.has(param)) return false;
      seen.add(param);
      const element = bindingNamed(param.name, inner.text);
      return (
        (param.initializer !== undefined && holds(param.initializer)) ||
        (element !== undefined &&
          element !== true &&
          element.initializer !== undefined &&
          holds(element.initializer))
      );
    }
    if (found.kind !== "local" || seen.has(found.decl)) return false;
    seen.add(found.decl);
    // A local holds its initializer, or each value the for-of head declaring it iterates.
    const head = found.decl.parent.parent;
    const start =
      found.decl.initializer ??
      (ts.isForOfStatement(head) && head.initializer === found.decl.parent
        ? head.expression
        : undefined);
    return start !== undefined && holds(start);
  }
  const key = memberKey(inner);
  const owner = known(inner.expression, comp, drawing, 0);
  return owner === undefined || key === undefined
    ? holds(inner.expression)
    : fieldHolds(owner, key, seen, want);
}

/** The field a member read names: a property's name, or an element access's literal string or
 *  number. Undefined for a key computed from a value (`obj[key]`), which may name any field. */
function memberKey(
  member: ts.PropertyAccessExpression | ts.ElementAccessExpression
): string | undefined {
  if (ts.isPropertyAccessExpression(member)) return member.name.text;
  const key = member.argumentExpression;
  return ts.isStringLiteralLike(key) || ts.isNumericLiteral(key) ? key.text : undefined;
}

/** Whether a function written in `comp`, outside its own parameters, reads a value that holds
 *  what `want` names (`holdsObject`): each name it reads, with the fields read out of it, and in
 *  a class component each read through `this`. */
function holdsFunction(
  fn: ts.Node,
  comp: Comp,
  drawing: Drawing | undefined,
  seen: Set<ts.Node>,
  want: Wanted
): boolean {
  if (seen.has(fn)) return false;
  seen.add(fn);
  const reads: ts.Node[] = [...readIdentifiers(fn)];
  if (comp.cls !== undefined) {
    const visit = (node: ts.Node) => {
      if (node.kind === ts.SyntaxKind.ThisKeyword) reads.push(node);
      ts.forEachChild(node, visit);
    };
    visit(fn);
  }
  return reads.some((read) => {
    let top = read;
    while (
      (ts.isPropertyAccessExpression(top.parent) || ts.isElementAccessExpression(top.parent)) &&
      top.parent.expression === top
    ) {
      top = top.parent;
    }
    return holdsObject(top, comp, drawing, seen, want);
  });
}

/** Whether the field `key` of `owner`, a value `known` reads, may hold what `want` names: as
 *  `known` reads the field, or, where it cannot, as what is written there holds it
 *  (`writtenField`); a field a spread may hold, or one written no plain way, may. */
function fieldHolds(owner: Known, key: string, seen: Set<ts.Node>, want: Wanted): boolean {
  if ("literal" in owner) return false;
  const value = field(owner, key, 0);
  if (value !== undefined) return wanted(value, want);
  const written = writtenField(owner, key);
  return (
    written === undefined ||
    written.nodes.some((node) => holdsObject(node, written.unit, written.drawing, seen, want))
  );
}

/** What is written as the field `key` of `owner`, with the component it is written in and the
 *  element drawing that one: the value of the attribute passing that prop, each expression an
 *  element wraps for its children, nothing where no attribute passes it, or the value of the
 *  object literal's property. Undefined where a spread may pass or hold it instead, or it is
 *  written no plain way (a method, a computed name). */
function writtenField(
  owner: Exclude<Known, { readonly literal: Literal }>,
  key: string
):
  | {
      readonly nodes: readonly ts.Node[];
      readonly unit: Comp;
      readonly drawing: Drawing | undefined;
    }
  | undefined {
  if ("props" in owner) {
    const { element, unit, via } = owner.props;
    const passed = passing(owner.props, key, 0);
    if (passed === "spread") return undefined;
    if (passed !== undefined) {
      const value = attributeExpression(passed);
      return {
        drawing: via,
        nodes: value === undefined ? [] : [value],
        unit,
      };
    }
    const wrapped =
      key === "children" && ts.isJsxOpeningElement(element) ? element.parent.children : [];
    return {
      drawing: via,
      nodes: wrapped.flatMap((child) =>
        ts.isJsxExpression(child) && child.expression !== undefined ? [child.expression] : []
      ),
      unit,
    };
  }
  const { drawing, object, unit } = owner;
  for (let at = object.properties.length - 1; at >= 0; at--) {
    const property = object.properties[at];
    if (ts.isSpreadAssignment(property)) return undefined;
    const name = nameText(property.name);
    if (name === undefined) return undefined;
    if (name !== key) continue;
    if (ts.isPropertyAssignment(property)) {
      return { drawing, nodes: [property.initializer], unit };
    }
    if (ts.isShorthandPropertyAssignment(property)) {
      return { drawing, nodes: [property.name], unit };
    }
    return undefined;
  }
  return { drawing, nodes: [], unit };
}

/** `node` without what leaves its value as it is: parentheses, a cast, `!`, `await` and a spread. */
function unwrap(node: ts.Node): ts.Node {
  while (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node) ||
    ts.isTypeAssertionExpression(node) ||
    ts.isAwaitExpression(node) ||
    ts.isSpreadElement(node)
  ) {
    node = node.expression;
  }
  return node;
}

/** Whether the element `drawing` decides, with what it passes, the branch of `comp` whose
 *  condition reads `deps`: the condition reads a prop, and each of `decisive` (the condition, and
 *  a case's own value) holds a value the census reads (`known`). Such a branch never changes
 *  while that element draws `comp`, as an address prop computed from nothing of the host's own
 *  never moves the address (`passedLines` in `trees.ts`), so it is no item. */
function decidedBy(
  drawing: Drawing | undefined,
  deps: readonly Dep[],
  decisive: readonly (ts.Node | undefined)[],
  comp: Comp
): boolean {
  return (
    drawing !== undefined &&
    deps.some((dep) => dep.kind === "prop") &&
    decisive.every((node) => node !== undefined && known(node, comp, drawing, 0) !== undefined)
  );
}

/** The value `node`, an expression of `comp`, holds while the element `drawing` draws `comp`:
 *  a literal, an object literal, a `const` local holding one, a prop as the element passes it,
 *  a field of one, and a test of them (`!`, `&&`, `||`, `??`, `===`, `!==`, `==`, `!=`).
 *  Undefined where the census cannot read it: anything else, a value `steps` steps away past
 *  `MAX_KNOWN_STEPS`, a prop where no element is known to draw `comp`, and a prop or local object
 *  read where writes or what its code hands on make its current fields uncertain (`hasWrites`,
 *  `changesOf`). */
function known(
  node: ts.Node,
  comp: Comp,
  drawing: Drawing | undefined,
  steps: number
): Known | undefined {
  if (steps > MAX_KNOWN_STEPS) return undefined;
  const next = steps + 1;
  if (
    ts.isParenthesizedExpression(node) ||
    ts.isAsExpression(node) ||
    ts.isSatisfiesExpression(node) ||
    ts.isNonNullExpression(node)
  ) {
    return known(node.expression, comp, drawing, next);
  }
  if (ts.isJsxExpression(node)) {
    return node.expression === undefined ? undefined : known(node.expression, comp, drawing, next);
  }
  if (ts.isStringLiteralLike(node)) return { literal: node.text };
  if (ts.isNumericLiteral(node)) return { literal: Number(node.text) };
  if (node.kind === ts.SyntaxKind.TrueKeyword) return { literal: true };
  if (node.kind === ts.SyntaxKind.FalseKeyword) return { literal: false };
  if (node.kind === ts.SyntaxKind.NullKeyword) return { literal: null };
  if (ts.isVoidExpression(node)) return { literal: undefined };
  if (ts.isObjectLiteralExpression(node)) return { drawing, object: node, unit: comp };
  if (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.ExclamationToken) {
    const operand = known(node.operand, comp, drawing, next);
    return operand === undefined ? undefined : { literal: !truthy(operand) };
  }
  if (ts.isBinaryExpression(node)) return knownTest(node, comp, drawing, next);
  if (isThis(node, "props")) {
    return comp.cls === undefined ? undefined : propsOf(comp, drawing);
  }
  if (ts.isPropertyAccessExpression(node)) {
    const object = known(node.expression, comp, drawing, next);
    return object === undefined ? undefined : field(object, node.name.text, next);
  }
  if (ts.isIdentifier(node)) return knownName(node, comp, drawing, next);
  return undefined;
}

/** `comp`'s props as the element `drawing` passes them. Unread where no element is known to draw
 *  `comp`, where its writes or what its code hands on may have changed the props object
 *  (`hasWrites`, `changesOf`), and for a class with `defaultProps`, from which React fills a prop
 *  left undefined. */
function propsOf(comp: Comp, drawing: Drawing | undefined): Known | undefined {
  const defaults = comp.cls?.members.some(
    (member) => ts.isPropertyDeclaration(member) && member.name.getText() === "defaultProps"
  );
  return drawing === undefined ||
    defaults === true ||
    hasWrites(comp) ||
    changesOf(comp, drawing).props
    ? undefined
    : { props: drawing, receiver: comp };
}

/** Whether a value is truthy: a literal as JavaScript reads it, an object always. */
function truthy(value: Known): boolean {
  return "literal" in value ? Boolean(value.literal) : true;
}

/** Whether a literal is `null` or `undefined`. */
function nullish(value: Literal): value is null | undefined {
  return value === null || value === undefined;
}

/** The value of a test of two values (`known`): `&&`, `||` and `??` read the right only where
 *  the left does not decide, and an equality answers a literal where `sameValue` can say. */
function knownTest(
  node: ts.BinaryExpression,
  comp: Comp,
  drawing: Drawing | undefined,
  steps: number
): Known | undefined {
  const left = known(node.left, comp, drawing, steps);
  if (left === undefined) return undefined;
  const kind = node.operatorToken.kind;
  if (kind === ts.SyntaxKind.AmpersandAmpersandToken) {
    return truthy(left) ? known(node.right, comp, drawing, steps) : left;
  }
  if (kind === ts.SyntaxKind.BarBarToken) {
    return truthy(left) ? left : known(node.right, comp, drawing, steps);
  }
  if (kind === ts.SyntaxKind.QuestionQuestionToken) {
    return "literal" in left && nullish(left.literal)
      ? known(node.right, comp, drawing, steps)
      : left;
  }
  const loose =
    kind === ts.SyntaxKind.EqualsEqualsToken || kind === ts.SyntaxKind.ExclamationEqualsToken;
  const negated =
    kind === ts.SyntaxKind.ExclamationEqualsEqualsToken ||
    kind === ts.SyntaxKind.ExclamationEqualsToken;
  if (!loose && !negated && kind !== ts.SyntaxKind.EqualsEqualsEqualsToken) return undefined;
  const right = known(node.right, comp, drawing, steps);
  const same = right === undefined ? undefined : sameValue(left, right, loose);
  return same === undefined ? undefined : { literal: negated ? !same : same };
}

/** Whether two values are equal, strictly or loosely (`==`). Undefined where the census cannot
 *  say: two objects, whose identity it does not read, and a loose test that converts one value
 *  to the other's type. */
function sameValue(a: Known, b: Known, loose: boolean): boolean | undefined {
  const x = "literal" in a ? a : undefined;
  const y = "literal" in b ? b : undefined;
  if (x === undefined && y === undefined) return undefined;
  if (x === undefined || y === undefined) {
    // An object is never strictly a literal, and loosely never `null` or `undefined`.
    return !loose || nullish((x ?? y)?.literal) ? false : undefined;
  }
  if (!loose || typeof x.literal === typeof y.literal) return x.literal === y.literal;
  if (nullish(x.literal) || nullish(y.literal)) {
    return nullish(x.literal) && nullish(y.literal);
  }
  return undefined;
}

/** The value an identifier of `comp` names while `drawing` draws `comp` (`known`): `undefined`,
 *  the props, a prop as the element passes it, through the props' own destructuring with its
 *  defaults, or a `const` local's value, through its destructuring. */
function knownName(
  ident: ts.Identifier,
  comp: Comp,
  drawing: Drawing | undefined,
  steps: number
): Known | undefined {
  const found = lookup(ident, comp);
  if (found.kind === "global") {
    return ident.text === "undefined" ? { literal: undefined } : undefined;
  }
  if (found.kind === "props-object") return propsOf(comp, drawing);
  if (found.kind === "prop") {
    const binding = propBinding(comp, ident.text);
    const props = propsOf(comp, drawing);
    return binding === undefined || props === undefined
      ? undefined
      : bound(binding, props, comp, drawing, steps);
  }
  if (found.kind !== "local" || found.decl.initializer === undefined) return undefined;
  // A `let` may hold another value by the time the branch reads it.
  if ((ts.getCombinedNodeFlags(found.decl) & ts.NodeFlags.Const) === 0) return undefined;
  const value = known(found.decl.initializer, comp, drawing, steps);
  if (
    value !== undefined &&
    "object" in value &&
    (hasWrites(comp) || changesOf(comp, drawing).objects)
  ) {
    return undefined;
  }
  return value === undefined || found.element === undefined
    ? value
    : bound(found.element, value, comp, drawing, steps);
}

/** The value `target` binds, an element of a destructuring of `value`: read field by field from
 *  the pattern's root down, with an element's default where its field is `undefined`. Undefined
 *  where a step is an array's, a rest's or a computed name's. */
function bound(
  target: ts.BindingElement,
  value: Known,
  comp: Comp,
  drawing: Drawing | undefined,
  steps: number
): Known | undefined {
  const chain: ts.BindingElement[] = [];
  for (let node: ts.Node = target; ts.isBindingElement(node); node = node.parent.parent) {
    chain.unshift(node);
  }
  let current: Known | undefined = value;
  for (const element of chain) {
    if (element.dotDotDotToken !== undefined || !ts.isObjectBindingPattern(element.parent)) {
      return undefined;
    }
    const key = nameText(element.propertyName ?? element.name);
    current = current === undefined || key === undefined ? undefined : field(current, key, steps);
    if (current === undefined) return undefined;
    if (
      element.initializer !== undefined &&
      "literal" in current &&
      current.literal === undefined
    ) {
      current = known(element.initializer, comp, drawing, steps + 1);
    }
  }
  return current;
}

/** A property's or a binding's name as written: an identifier's, a string's or a number's text.
 *  Undefined for a computed name or a pattern. */
function nameText(name: ts.Node): string | undefined {
  return ts.isIdentifier(name) || ts.isStringLiteral(name) || ts.isNumericLiteral(name)
    ? name.text
    : undefined;
}

/** The field `name` of a value: what the element passes the receiver as that prop
 *  (`passedValue`), or what an object literal holds there, `undefined` where it holds nothing.
 *  Undefined (unread) for a literal's field, where a spread or a computed name after the field
 *  may hold it instead, and for an object or props a prop holds where the receiver's code may
 *  change an object inside its props (`changesOf`). */
function field(value: Known, name: string, steps: number): Known | undefined {
  if ("props" in value) {
    const passed = passedValue(value.props, name, steps);
    return passed === undefined ||
      "literal" in passed ||
      !changesOf(value.receiver, value.props).objects
      ? passed
      : undefined;
  }
  if ("literal" in value) return undefined;
  const { drawing, object, unit } = value;
  for (let at = object.properties.length - 1; at >= 0; at--) {
    const property = object.properties[at];
    if (ts.isSpreadAssignment(property)) {
      if (mayHold(known(property.expression, unit, drawing, steps), name, steps)) return undefined;
      continue;
    }
    const key = nameText(property.name);
    if (key === undefined) return undefined;
    if (key !== name) continue;
    if (ts.isPropertyAssignment(property)) {
      return known(property.initializer, unit, drawing, steps);
    }
    if (ts.isShorthandPropertyAssignment(property)) {
      return known(property.name, unit, drawing, steps);
    }
    return undefined;
  }
  return { literal: undefined };
}

/** The attribute of the element `drawing` that passes its component the prop `name`: the last
 *  one so named, `undefined` where none does, or `"spread"` where a spread after it, or with none,
 *  may pass the prop instead (`mayHold`). */
function passing(
  drawing: Drawing,
  name: string,
  steps: number
): ts.JsxAttribute | "spread" | undefined {
  const properties = attributesOf(drawing.element)?.properties ?? [];
  for (let at = properties.length - 1; at >= 0; at--) {
    const property = properties[at];
    if (ts.isJsxAttribute(property)) {
      if (property.name.getText() === name) return property;
    } else if (
      mayHold(known(property.expression, drawing.unit, drawing.via, steps + 1), name, steps + 1)
    ) {
      return "spread";
    }
  }
  return undefined;
}

/** What the element `drawing` passes its component as the prop `name` (`passing`): its
 *  attribute's value, `true` for an attribute with none, `undefined` where nothing passes it.
 *  Undefined (unread) where a spread may pass it, for the children an element wraps, and for
 *  `key` and `ref`, which are no props. */
function passedValue(drawing: Drawing, name: string, steps: number): Known | undefined {
  if (name === "key" || name === "ref") return undefined;
  const { element } = drawing;
  const whole = ts.isJsxOpeningElement(element) ? element.parent : element;
  if (
    name === "children" &&
    ts.isJsxElement(whole) &&
    whole.children.some((child) => !(ts.isJsxText(child) && child.containsOnlyTriviaWhiteSpaces))
  ) {
    return undefined;
  }
  const passed = passing(drawing, name, steps);
  if (passed === "spread") return undefined;
  if (passed === undefined) return { literal: undefined };
  if (passed.initializer === undefined) return { literal: true };
  return known(passed.initializer, drawing.unit, drawing.via, steps + 1);
}

/** Whether a value spread into an element's props or into an object may hold the field `name`:
 *  a value the census cannot read, a component's whole props, a string, which spreads its
 *  characters, and an object literal with that property, a computed name, or a spread that may.
 *  Any other literal holds none. */
function mayHold(value: Known | undefined, name: string, steps: number): boolean {
  if (value === undefined || "props" in value || steps > MAX_KNOWN_STEPS) return true;
  if ("literal" in value) return typeof value.literal === "string";
  return value.object.properties.some((property) => {
    if (ts.isSpreadAssignment(property)) {
      const spread = known(property.expression, value.unit, value.drawing, steps + 1);
      return mayHold(spread, name, steps + 1);
    }
    const key = nameText(property.name);
    return key === undefined || key === name;
  });
}

/** Whether `spread` may pass the prop `name` to its element at any element drawing the component
 *  the spread is drawn in (`mayHold`); where no element draws that component, its props are
 *  unread. */
function spreadMayPass(program: Program, spread: ts.JsxSpreadAttribute, name: string): boolean {
  const owners = drawnIn(program, spread);
  if (owners.length === 0) return true;
  return owners.some((owner) => {
    if (
      (program.usesById.get(owner.id) ?? []).some(
        (use) => drawnIn(program, use.element).length === 0
      )
    ) {
      return true;
    }
    const drawings: (Drawing | undefined)[] = drawingsOf(program, owner);
    if (drawings.length === 0) drawings.push(undefined);
    return drawings.some((drawing) =>
      mayHold(known(spread.expression, owner, drawing, 0), name, 0)
    );
  });
}
