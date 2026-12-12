/**
 * What a slot's receiver reads while one element draws it, for the walk in `walk.ts`.
 * The drawing model, its JSX readers and the write analysis live with the constant evaluator so
 * both readings share them without an import back into the walk.
 * Only the pieces the walk reads are exported; the value model and its caches stay here.
 */
import * as ts from "typescript";

import {
  attributesOf,
  bindingNamed,
  type Comp,
  type Dep,
  drawnIn,
  isModuleHelper,
  isThis,
  lookup,
  type Program,
  readIdentifiers,
  referencesOf,
} from "./program";

/** An element drawing a component, as a walk came into that component through it, a slot's
 *  receiver: the element, the component whose code holds it, whether the walk was inside a
 *  receiver there, and how the walk came into that component in turn (`via`), where it came in
 *  through an element. What the element passes decides the receiver's branches it fixes
 *  (`decidedBy`), and the function props the receiver calls are the ones it hands
 *  (`followCalled` in `walk.ts`). */
export interface Drawing {
  readonly element: ts.Node;
  readonly unit: Comp;
  readonly inside: boolean;
  readonly via: Drawing | undefined;
}

/** Whether two drawings are one: the same elements in the same components, all the way out. */
export function sameDrawing(a: Drawing | undefined, b: Drawing | undefined): boolean {
  if (a === undefined || b === undefined) return a === b;
  return a.element === b.element && a.unit === b.unit && sameDrawing(a.via, b.via);
}

/** Each element drawing `comp`, as a walk into `comp` through it reads it, where the walk knows
 *  nothing of how it came to the element: the component the element is drawn in is one the walk
 *  does not climb out of (`Item.inside` in `walk.ts`). */
export function drawingsOf(program: Program, comp: Comp): Drawing[] {
  return (program.usesById.get(comp.id) ?? []).flatMap(({ element }) =>
    drawnIn(program, element).map((unit) => ({ element, inside: true, unit, via: undefined }))
  );
}

/** The expression a JSX attribute passes, or undefined for a string, a boolean or no attribute. */
export function attributeExpression(
  passed: ts.JsxAttribute | undefined
): ts.Expression | undefined {
  const value = passed?.initializer;
  return value !== undefined && ts.isJsxExpression(value) ? value.expression : undefined;
}

/** A tag of the platform's own (`div`), which draws what it holds as it is. */
export function isPlainTag(tag: ts.JsxTagNameExpression): boolean {
  return ts.isJsxNamespacedName(tag) || (ts.isIdentifier(tag) && /^[a-z]/.test(tag.text));
}

/** The binding element of a component's props that `name` is read out of. */
export function propBinding(comp: Comp, name: string): ts.BindingElement | undefined {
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

const reassignedMemo = new WeakMap<Comp, Map<string, WeakMap<ts.Node, boolean>>>();

/** Whether an assignment writes the binding `decl` declares as `name` again (`assignedAt`): a
 *  local or a function of `comp`, where `comp` reads it (`referencesOf`), or a top-level one of its
 *  module, anywhere in that module. A `const` is never written again. */
export function reassigned(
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
export function assignedAt(ident: ts.Identifier): boolean {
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
export function decidedBy(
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
export function passing(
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
export function spreadMayPass(
  program: Program,
  spread: ts.JsxSpreadAttribute,
  name: string
): boolean {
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
