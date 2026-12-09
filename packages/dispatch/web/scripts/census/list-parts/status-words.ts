/** Status-word carrying, displayed-content boundaries and the canonical mark's own subtree. */
import ts from "typescript";
import { type ModuleIdentity, named } from "./module-identity";
import type { FaultSink } from "./reporting";
import {
  fieldOf,
  intrinsic,
  normal,
  opening,
  primitive,
  reference,
  returned,
  unwrapped,
} from "./syntax";
import type { Part, Signal } from "./table";
import { thisObject, type ValueAnalysis } from "./value-analysis";

export interface StatusWordContext {
  parts: Part[];
  memberParts: Map<string, string[]>;
  owner: Map<string, string>;
  origin: ModuleIdentity["origin"];
  values: ValueAnalysis;
  add: FaultSink;
}
export interface StatusWordRules {
  forFile(file: string): (node: ts.Node) => void;
}
type FieldPath = Parameters<ValueAnalysis["selected"]>[1];
/** A place a node is drawn: the element, how a hit names it, the value judged there and the
 *  field path of that value the place displays. */
type Drawing = {
  element: ts.JsxElement | ts.JsxOpeningLikeElement;
  place: string;
  value: ts.Expression;
  path?: FieldPath;
};

/** Every place `node` is drawn: the climb passes through expressions, transparent fragments and
 *  functions, and on from a `return` to the function it returns from. It ends at the first
 *  element whose children hold it, except an <option>, whose native control draws its words,
 *  or at a component's prop other than `key`, `aria-*` or `data-*`. A component's prop after a
 *  function is a callback, not text. An intrinsic element draws its `children` prop unless it
 *  is an <option> or the climb passed a property inside that prop or a function. Of its other
 *  props it draws only `dangerouslySetInnerHTML.__html`, even through a function. Both props
 *  may be attributes or spreads written in place; a whole HTML payload selects only `__html`.
 *  A spread of any other value selects its `children` (except on <option>) and its
 *  `dangerouslySetInnerHTML.__html`, only while still selecting and before passing a function,
 *  and not a prop a later attribute sets, nor `children` where the element has JSX children
 *  (whitespace text holding a line break and an empty expression are none: JSX drops them).
 *  `value` captures field reads, not surrounding composites or fragments. A method keeps its
 *  receiver rather than its callable field; a call stops capture. A drawing path applies only
 *  to a whole payload still being captured, never to a receiver or argument inside a call.
 *  A tag, another intrinsic prop, a verdict, a discarded comma operand, an element-access index
 *  or another statement draws nothing. */
function drawnIn(node: ts.Expression): Drawing[] {
  let called = false;
  let value = node;
  let selecting = true;
  // The object-literal properties the climb passes, innermost first.
  const fields: (string | undefined)[] = [];
  for (
    let child: ts.Node = node, parent: ts.Node | undefined = node.parent;
    parent;
    child = parent, parent = parent.parent
  ) {
    if (ts.isReturnStatement(parent)) {
      const fn: ts.SignatureDeclaration | undefined = ts.findAncestor(
        parent.parent,
        ts.isFunctionLike
      );
      if (!fn) return [];
      called = true;
      parent = fn;
    } else if (
      (ts.isElementAccessExpression(parent) && parent.argumentExpression === child) ||
      (ts.isBinaryExpression(parent) &&
        parent.operatorToken.kind === ts.SyntaxKind.CommaToken &&
        parent.left === child)
    )
      return [];
    else if (ts.isJsxAttribute(parent) || ts.isJsxSpreadAttribute(parent)) {
      const element = parent.parent.parent;
      const tag = element.tagName.getText();
      if (intrinsic(tag)) {
        if (ts.isJsxSpreadAttribute(parent) && fields.length === 0) {
          if (called || !selecting) return [];
          const attributes = element.attributes.properties;
          // The props a later attribute sets replace what the spread sets.
          const later = new Set<string>();
          for (const attribute of attributes.slice(attributes.indexOf(parent) + 1))
            if (ts.isJsxAttribute(attribute)) later.add(attribute.name.getText());
          // JSX children replace its `children`; JSX drops whitespace text holding a line break
          // and an empty expression.
          const ownChildren =
            ts.isJsxOpeningElement(element) &&
            element.parent.children.some(
              (item) =>
                !(ts.isJsxText(item) && item.containsOnlyTriviaWhiteSpaces) &&
                !(ts.isJsxExpression(item) && item.expression === undefined)
            );
          const drawings: Drawing[] = [];
          if (tag !== "option" && !ownChildren && !later.has("children"))
            drawings.push({ element, place: `<${tag}>`, value, path: ["children"] });
          if (!later.has("dangerouslySetInnerHTML"))
            drawings.push({
              element,
              place: `<${tag} dangerouslySetInnerHTML>`,
              value,
              path: ["dangerouslySetInnerHTML", "__html"],
            });
          return drawings;
        }
        // A spread written in place sets the attribute its outermost property names.
        const name = ts.isJsxAttribute(parent) ? parent.name.getText() : fields[fields.length - 1];
        const inner = ts.isJsxAttribute(parent) ? fields : fields.slice(0, -1);
        if (name === "children")
          return inner.length === 0 && !called && tag !== "option"
            ? [{ element, place: `<${tag}>`, value }]
            : [];
        if (name !== "dangerouslySetInnerHTML") return [];
        const place = `<${tag} dangerouslySetInnerHTML>`;
        if (inner.length === 0)
          return [{ element, place, value, path: selecting ? ["__html"] : undefined }];
        return inner[inner.length - 1] === "__html" ? [{ element, place, value }] : [];
      }
      if (ts.isJsxSpreadAttribute(parent))
        return called ? [] : [{ element, place: `<${tag} {...}>`, value }];
      const name = parent.name.getText();
      return called || name === "key" || /^(?:aria|data)-/.test(name)
        ? []
        : [{ element, place: `<${tag} ${name}>`, value }];
    } else if (ts.isJsxElement(parent)) {
      const tag = parent.openingElement.tagName.getText();
      return tag === "option" ? [] : [{ element: parent, place: `<${tag}>`, value }];
    } else if (opening(parent) || verdict(parent)) return [];
    else if (ts.isFunctionLike(parent)) called = true;
    else if (ts.isPropertyAssignment(parent) || ts.isShorthandPropertyAssignment(parent))
      fields.push(fieldOf(parent.name));
    else if (
      !(
        ts.isExpression(parent) ||
        ts.isJsxExpression(parent) ||
        ts.isSpreadAssignment(parent) ||
        ts.isTemplateSpan(parent)
      )
    )
      return [];
    if (
      !called &&
      selecting &&
      (ts.isCallExpression(parent) ||
        ts.isPropertyAccessExpression(parent) ||
        ts.isElementAccessExpression(parent))
    ) {
      // A method reads its receiver, not the field holding the method. Its call is judged
      // separately, as are calls around an argument.
      let site: ts.Node = parent;
      while (ts.isExpression(site.parent) && unwrapped(site.parent) === parent) site = site.parent;
      if (
        ts.isCallExpression(parent) ||
        (ts.isCallExpression(site.parent) && site.parent.expression === site)
      )
        selecting = false;
      else if (parent.expression === child) {
        value = parent;
        // A projection consumes the literal properties below it.
        fields.length = 0;
      }
    }
  }
  return [];
}
/** What a value may carry of a part's words: true for the words, the call they may reach it
 *  through that the census does not read (an unread transfer), or undefined for neither. */
type Carried = true | ts.CallExpression | undefined;
/** Two findings as one: the words win, then the first unread transfer. */
function combined(one: Carried, other: Carried): Carried {
  return one === true || other === true ? true : (one ?? other);
}
const verdictOperators = new Set([
  ts.SyntaxKind.EqualsEqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsEqualsToken,
  ts.SyntaxKind.EqualsEqualsToken,
  ts.SyntaxKind.ExclamationEqualsToken,
  ts.SyntaxKind.LessThanToken,
  ts.SyntaxKind.GreaterThanToken,
  ts.SyntaxKind.LessThanEqualsToken,
  ts.SyntaxKind.GreaterThanEqualsToken,
  ts.SyntaxKind.InKeyword,
  ts.SyntaxKind.InstanceOfKeyword,
]);
/** Whether an expression cannot return the words it evaluates: a comparison, `in`, `instanceof`,
 *  `!`, `typeof`, `void` or `delete`. */
function verdict(node: ts.Node): boolean {
  return (
    (ts.isBinaryExpression(node) && verdictOperators.has(node.operatorToken.kind)) ||
    (ts.isPrefixUnaryExpression(node) && node.operator === ts.SyntaxKind.ExclamationToken) ||
    ts.isTypeOfExpression(node) ||
    ts.isVoidExpression(node) ||
    ts.isDeleteExpression(node)
  );
}

/** The operators whose result is one of their operands: `??`, `||` and `&&`. */
const choiceOperators = new Set([
  ts.SyntaxKind.QuestionQuestionToken,
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.AmpersandAmpersandToken,
]);

export function statusWordRules({
  parts,
  memberParts,
  owner,
  origin,
  values,
  add,
}: StatusWordContext): StatusWordRules {
  const { bound, callees, functionsOf, handed, reactName, resultCalls, selected } = values;
  /** What a drawn node carries of `words` (`Carried`). A value carries the words where it is a
   *  call whose callee evaluates to one of them (`wordFunction`), a call of a function this rule
   *  follows (`callees`), which carries what that function returns, or a local name bound to a
   *  value that carries them (`bound`), or a contributing subexpression carries them. A selected
   *  field keeps its path; a comma contributes only its last operand and an element-access
   *  index is not text. Object-literal getters carry their returns; methods and setters carry
   *  nothing until called; `this` of an object-literal method or accessor carries what its
   *  object does, read once per drawing as a name is. Blocks, JSX, other functions and verdicts
   *  carry nothing: JSX's words are judged where it draws them, a function is not called by
   *  React's `useCallback`, and a comparison, `in`, `instanceof`, `!`, `typeof`, `void` or
   *  `delete` cannot return its input words. What a function returns is read once per drawing
   *  context; one met again in the same context while it is being read returns nothing more
   *  there, and only the head of such a cycle keeps what it read. Where the words may reach the
   *  value through a call this rule does not read, the value carries that call as an unread
   *  transfer: a call, followed or not, handed one of the words' functions or a function whose
   *  returns carry the words, since no parameter is bound to its argument; for a local name, a
   *  call of a function that comes from the same call result as its value
   *  (`resultCalls`) whose arguments carry them; and, for the drawn local name itself where its
   *  values are not all primitive literals, a call its value is handed to (`handed`) whose other
   *  arguments carry them at an overlapping field path. Displayed fields and whole HTML payloads
   *  reuse `selected`: siblings stay separate, but a whole field or receiver includes writes
   *  inside it. `drawing` preserves the unread fallback for roots in a displayed expression or
   *  an inline projection or a called function's return, not for earlier expressions from which
   *  a bound value was copied. Drawing-only results never enter the ordinary return memo. */
  const carrier = (words: Signal[]): ((node: ts.Expression, path?: FieldPath) => Carried) => {
    const returnsMemo = new Map<ts.Node, Carried>();
    const drawnReturnsMemo = new Map<ts.Node, Carried>();
    // The functions whose returns are being read, outermost first, and the shallowest of them
    // met again since the innermost began.
    const reading: { fn: ts.FunctionLikeDeclaration; drawing: boolean }[] = [];
    let cut = Number.POSITIVE_INFINITY;
    const returns = (fn: ts.FunctionLikeDeclaration, drawing = false): Carried => {
      const memo = drawing ? drawnReturnsMemo : returnsMemo;
      if (memo.has(fn)) return memo.get(fn);
      const again = reading.findIndex((item) => item.fn === fn && item.drawing === drawing);
      if (again >= 0) {
        cut = Math.min(cut, again);
        return undefined;
      }
      const outer = cut;
      const depth = reading.push({ fn, drawing }) - 1;
      cut = Number.POSITIVE_INFINITY;
      let found: Carried;
      for (const value of returned(fn)) found = combined(found, carry(value, new Set(), drawing));
      reading.pop();
      // Only the head of a cycle has read every function of the cycle to its end.
      if (cut >= depth) {
        memo.set(fn, found);
        cut = outer;
      } else cut = Math.min(outer, cut);
      return found;
    };
    /** Whether an expression evaluates to one of the words' functions. The finite grammar follows
     *  lexical origins, wrappers, the last comma operand, conditional and logical choices,
     *  React's useCallback, local bound values and returns of same-file callees, so a call of a
     *  same-file function's result can speak the words. Field reads reuse `selected`, preserving
     *  literal selectors through local aliases, patterns and literal spreads. Array rest positions
     *  are conservative; later field keys remain selected. `seen` visits each node once per search. */
    const wordFunction = (expression: ts.Node, seen: Set<ts.Node>): boolean => {
      const inner = unwrapped(expression);
      if (seen.has(inner)) return false;
      seen.add(inner);
      const binding = origin(inner);
      let found: boolean;
      if (binding !== undefined && named(words, binding)) found = true;
      else if (
        ts.isBinaryExpression(inner) &&
        inner.operatorToken.kind === ts.SyntaxKind.CommaToken
      )
        found = wordFunction(inner.right, seen);
      else if (ts.isBinaryExpression(inner) && choiceOperators.has(inner.operatorToken.kind))
        found = wordFunction(inner.left, seen) || wordFunction(inner.right, seen);
      else if (ts.isConditionalExpression(inner))
        found = wordFunction(inner.whenTrue, seen) || wordFunction(inner.whenFalse, seen);
      else if (ts.isCallExpression(inner) && reactName(inner) === "useCallback")
        found = inner.arguments[0] !== undefined && wordFunction(inner.arguments[0], seen);
      else if (ts.isCallExpression(inner))
        found = callees(inner).some((fn) =>
          returned(fn).some((value) => wordFunction(value, seen))
        );
      else if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner))
        found = selected(inner.expression, [fieldOf(inner)]).some((value) =>
          wordFunction(value, seen)
        );
      else if (ts.isIdentifier(inner))
        found = bound(inner).some((value) => wordFunction(value, seen));
      else found = false;
      return found;
    };
    const spokenMemo = new Map<ts.CallExpression, boolean>();
    // Whether a call's callee evaluates to one of the words' functions, read once per call.
    const spoken = (call: ts.CallExpression): boolean => {
      const saved = spokenMemo.get(call);
      if (saved !== undefined) return saved;
      const found = wordFunction(call.expression, new Set());
      spokenMemo.set(call, found);
      return found;
    };
    // What an argument carries: even a followed call binds no parameter to its argument here.
    // A words-source function or a function whose returns carry the words may be run by the
    // call, an unread transfer through it.
    const argumentCarries = (
      argument: ts.Expression,
      call: ts.CallExpression,
      seen: Set<ts.Node>,
      drawing = false
    ): Carried => {
      if (ts.isSpreadElement(argument)) {
        let found: Carried;
        for (const value of selected(argument.expression, [undefined]))
          found = combined(found, argumentCarries(value, call, seen, drawing));
        return found;
      }
      return wordFunction(argument, new Set()) ||
        functionsOf(argument).some((fn) => returns(fn, drawing) !== undefined)
        ? call
        : carry(argument, seen, drawing);
    };
    // Whether a call hands the words in any argument but `except`.
    const handsWords = (
      call: ts.CallExpression,
      seen: Set<ts.Node>,
      except?: ts.Expression
    ): boolean =>
      call.arguments.some(
        (argument) => argument !== except && argumentCarries(argument, call, seen) !== undefined
      );
    /** A call whose callee evaluates to one of the words' functions (`spoken`) carries them, and
     *  React's useCallback carries nothing; both end the read there. Otherwise the receiver, the
     *  returns of the followed callees (React's useMemo runs its callback) and every argument are
     *  read: proven words from any of them win (`combined`), and otherwise the first unread call
     *  in the order receiver, returns, arguments. Every argument uses the unread-transfer rule,
     *  followed or not, because no parameter is bound to its argument. */
    const callCarries = (
      call: ts.CallExpression,
      seen: Set<ts.Node>,
      drawing: boolean
    ): Carried => {
      if (spoken(call)) return true;
      if (reactName(call) === "useCallback") return undefined;
      const fns = callees(call);
      const callee = unwrapped(call.expression);
      let found = carry(
        ts.isPropertyAccessExpression(callee) || ts.isElementAccessExpression(callee)
          ? callee.expression
          : call.expression,
        seen,
        drawing
      );
      for (const fn of fns) found = combined(found, returns(fn, drawing));
      for (const argument of call.arguments)
        found = combined(found, argumentCarries(argument, call, seen, drawing));
      return found;
    };
    const nameCarries = (
      name: ts.Identifier,
      seen: Set<ts.Node>,
      values?: ts.Expression[]
    ): Carried => {
      if (!reference(name) || seen.has(name)) return undefined;
      seen.add(name);
      let found: Carried;
      for (const value of values ?? bound(name)) {
        found = combined(found, carry(value, seen));
        if (found === true) return found;
      }
      return found ?? resultCalls(name).find((call) => handsWords(call, seen));
    };
    /** A mutable drawn root may receive words through an unread call even when its selected
     *  field is currently plain. A primitive root is copied, so handing it away cannot change it. */
    const unread = (name: ts.Identifier, path: FieldPath, seen: Set<ts.Node>): Carried => {
      if (!reference(name)) return undefined;
      const held = bound(name);
      if (held.length > 0 && held.every(primitive)) return undefined;
      return handed(name, path).find(({ call, argument }) => handsWords(call, seen, argument))
        ?.call;
    };
    /** Read the complete displayed path, including writes inside the selected value. Preserve
     *  its root for result-family calls and, at a drawing, overlapping unread mutations. */
    const project = (
      expression: ts.Expression,
      path: FieldPath,
      seen: Set<ts.Node>,
      drawing: boolean
    ): Carried => {
      const inner = unwrapped(expression);
      if (ts.isPropertyAccessExpression(inner) || ts.isElementAccessExpression(inner))
        return project(inner.expression, [fieldOf(inner), ...path], seen, drawing);
      if (thisObject(inner)) {
        if (seen.has(inner)) return undefined;
        seen.add(inner);
      }
      const picked = selected(expression, path, true);
      if (ts.isIdentifier(inner))
        return (
          nameCarries(inner, seen, picked) ?? (drawing ? unread(inner, path, seen) : undefined)
        );
      let found: Carried;
      for (const value of picked) found = combined(found, carry(value, seen, drawing));
      return found;
    };
    const carry = (value: ts.Node, seen: Set<ts.Node>, drawing = false): Carried => {
      const inner = unwrapped(value);
      if (inner !== value) return carry(inner, seen, drawing);
      if (ts.isGetAccessorDeclaration(value)) return returns(value, drawing);
      if (
        ts.isBlock(value) ||
        ts.isJsxElement(value) ||
        ts.isJsxSelfClosingElement(value) ||
        ts.isJsxFragment(value) ||
        ts.isArrowFunction(value) ||
        ts.isFunctionExpression(value) ||
        ts.isMethodDeclaration(value) ||
        ts.isSetAccessorDeclaration(value) ||
        verdict(value)
      )
        return undefined;
      const object = thisObject(value);
      if (object) {
        if (seen.has(value)) return undefined;
        seen.add(value);
        return carry(object, seen, drawing);
      }
      if (ts.isCallExpression(value)) return callCarries(value, seen, drawing);
      if (ts.isIdentifier(value))
        return nameCarries(value, seen) ?? (drawing ? unread(value, [], seen) : undefined);
      if (ts.isPropertyAccessExpression(value) || ts.isElementAccessExpression(value))
        return project(value, [], seen, drawing);
      if (ts.isBinaryExpression(value) && value.operatorToken.kind === ts.SyntaxKind.CommaToken)
        return carry(value.right, seen, drawing);
      let found: Carried;
      ts.forEachChild(value, (child) => {
        found = combined(found, carry(child, seen, drawing));
        return found === true || undefined;
      });
      return found;
    };
    return (node, tail = []) => {
      const seen = new Set<ts.Node>();
      return tail.length > 0 ? project(node, tail, seen, true) : carry(node, seen, true);
    };
  };
  const wordCarriers = parts
    .filter((part) => part.drawing?.includes("words"))
    .map((part) => ({ part, carries: carrier(part.words ?? []) }));
  const tagParts = new Map<ts.JsxTagNameExpression, string | undefined>();
  /** Whether a drawing is inside `part`'s own subtree: the element that draws it, or an element
   *  around it whose children hold it (through functions and statements, so a render callback
   *  of a mark is the mark's), is a component that resolves to one of the part's files. */
  const owned = (element: ts.JsxElement | ts.JsxOpeningLikeElement, part: string): boolean => {
    const canonical = (tag: ts.JsxTagNameExpression): boolean => {
      if (!tagParts.has(tag)) {
        const binding = origin(tag);
        tagParts.set(tag, binding && owner.get(binding.module));
      }
      return tagParts.get(tag) === part;
    };
    if (canonical(ts.isJsxElement(element) ? element.openingElement.tagName : element.tagName))
      return true;
    for (
      let child: ts.Node = element, parent: ts.Node | undefined = element.parent;
      parent;
      child = parent, parent = parent.parent
    )
      if (
        ts.isJsxElement(parent) &&
        child !== parent.openingElement &&
        canonical(parent.openingElement.tagName)
      )
        return true;
    return false;
  };
  return {
    forFile(file) {
      // The parts whose words this member may draw only through their marks, however it takes them.
      const wordParts = wordCarriers.filter(
        ({ part }) => !part.files.includes(file) && memberParts.get(file)?.includes(part.part)
      );
      return (node) => {
        if (
          wordParts.length > 0 &&
          (ts.isCallExpression(node) || (ts.isIdentifier(node) && reference(node)))
        ) {
          // One hit per node and part, however many places draw the node.
          const hit = new Set<string>();
          for (const drawn of drawnIn(node))
            for (const { part, carries } of wordParts) {
              if (hit.has(part.part) || owned(drawn.element, part.part)) continue;
              const carried = carries(drawn.value, drawn.path);
              if (carried === undefined) continue;
              hit.add(part.part);
              add({
                file,
                node,
                rule: "outside-the-set",
                part: part.part,
                detail:
                  carried === true
                    ? `${part.part} words drawn in ${drawn.place}`
                    : `${part.part} words may reach ${drawn.place} through an unread call of ${normal(carried.expression.getText())}`,
              });
            }
        }
      };
    },
  };
}
