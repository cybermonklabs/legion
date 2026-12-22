import ts from "typescript";
import type { DesignRule } from "../rule";
import { attributeOf, bare, literalText } from "../typescript";

/** Each native control, with the package's control that draws it. */
const CONTROL: Readonly<Record<string, string>> = {
  button: "Button or IconButton",
  input: "Input, Checkbox, Radio or Switch",
  select: "Select",
  textarea: "Textarea",
};

/** The input types no control of the package draws. */
const KEPT_INPUT: Readonly<Record<string, true>> = { hidden: true, file: true };

/** The operators whose right side an element may stand on and still be what a function returns. */
const LOGICAL: ReadonlySet<ts.SyntaxKind> = new Set([
  ts.SyntaxKind.AmpersandAmpersandToken,
  ts.SyntaxKind.BarBarToken,
  ts.SyntaxKind.QuestionQuestionToken,
]);

/** The function a `return` returns from, when it is an arrow function or a function expression. */
function returnedFrom(
  statement: ts.ReturnStatement
): ts.ArrowFunction | ts.FunctionExpression | undefined {
  for (let at = statement.parent; !ts.isSourceFile(at); at = at.parent) {
    if (ts.isFunctionLike(at)) {
      return ts.isArrowFunction(at) || ts.isFunctionExpression(at) ? at : undefined;
    }
  }
  return undefined;
}

/** Whether `element` is what a `render` prop draws: the prop's value, or what a function there
 *  returns. On the way up to the prop the element may pass only through parentheses, a
 *  conditional's branch, the right side of `&&`, `||` or `??`, an arrow function's body, and a
 *  `return` of that function. An element held in a variable, passed to a call, or drawn inside
 *  another element is not what the prop draws. */
function drawnByRender(element: ts.JsxElement | ts.JsxSelfClosingElement): boolean {
  let child: ts.Node = element;
  for (let at: ts.Node = element.parent; !ts.isSourceFile(at); child = at, at = at.parent) {
    if (ts.isJsxAttribute(at)) return at.name.getText() === "render";
    if (ts.isJsxExpression(at) || ts.isParenthesizedExpression(at)) continue;
    if (ts.isConditionalExpression(at) && child !== at.condition) continue;
    if (ts.isBinaryExpression(at) && child === at.right && LOGICAL.has(at.operatorToken.kind)) {
      continue;
    }
    if (ts.isArrowFunction(at) && child === at.body) continue;
    if (!ts.isReturnStatement(at)) return false;
    const owner = returnedFrom(at);
    if (owner === undefined) return false;
    at = owner;
  }
  return false;
}

/** The native control `node` makes: a JSX element, or `createElement` of one. */
function nativeControl(node: ts.Node): string | undefined {
  if (ts.isJsxOpeningElement(node) || ts.isJsxSelfClosingElement(node)) {
    const tag = node.tagName.getText();
    if (CONTROL[tag] === undefined) return undefined;
    if (drawnByRender(ts.isJsxOpeningElement(node) ? node.parent : node)) return undefined;
    const type = attributeOf(node, "type")?.initializer;
    const kind =
      type === undefined
        ? undefined
        : ts.isJsxExpression(type)
          ? literalText(type.expression)
          : literalText(type);
    return tag === "input" && kind !== undefined && KEPT_INPUT[kind] ? undefined : tag;
  }
  if (!ts.isCallExpression(node)) return undefined;
  const callee = bare(node.expression);
  const name = ts.isPropertyAccessExpression(callee)
    ? callee.name.text
    : ts.isIdentifier(callee)
      ? callee.text
      : undefined;
  const [first, second] = node.arguments;
  const tag =
    name === "createElement"
      ? literalText(first)
      : name === "createElementNS"
        ? literalText(second)
        : undefined;
  const lower = tag?.toLowerCase();
  return lower !== undefined && CONTROL[lower] !== undefined ? lower : undefined;
}

const rule: DesignRule = {
  says: "a native control is drawn by the package's control (`@legion/design/ui`); a native element stays only as what a `render` prop draws, or as an input of type `hidden` or `file`",
  script: (node) => {
    const tag = nativeControl(node);
    return tag === undefined ? [] : [{ at: node, text: `<${tag}>: use ${CONTROL[tag]}` }];
  },
};

export default rule;
