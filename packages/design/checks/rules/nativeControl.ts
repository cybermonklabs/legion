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

/** Whether `element` is what a `render` prop draws: the prop's value, or what a function there
 *  returns, with no other element between them. */
function drawnByRender(element: ts.JsxElement | ts.JsxSelfClosingElement): boolean {
  for (let at = element.parent; !ts.isSourceFile(at); at = at.parent) {
    if (ts.isJsxAttribute(at)) return at.name.getText() === "render";
    if (ts.isJsxElement(at) || ts.isJsxSelfClosingElement(at) || ts.isJsxFragment(at)) return false;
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
  if (!ts.isPropertyAccessExpression(callee)) return undefined;
  const [first, second] = node.arguments;
  const tag =
    callee.name.text === "createElement"
      ? literalText(first)
      : callee.name.text === "createElementNS"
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
