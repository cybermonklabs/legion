import ts from "typescript";

import { bare, isWrapper, literal, literalText } from "./typescript";

/** How a style write hides what it sets: as text, under a name an expression gives, or in a
 *  value that is not an object literal. */
export type Hidden = "text" | "name" | "object";

/** Takes one style write: for a key or a name, `text` is that key or name and `sets` the CSS
 *  properties it may set, none for a key whose value is an object; else `sets` says how the
 *  write hides them. `value` is the expression a key or a name is set to, where the write gives
 *  one. */
type StyleWrite = (
  node: ts.Node,
  text: string,
  sets: readonly string[] | Hidden,
  value?: ts.Expression
) => void;

/**
 * The CSS property an object or assignment key sets: camelCase dashed, a dashed key as written.
 * A leading `webkit-` (or `ms-`, which sets nothing) is then read as its prefix, as Chromium does.
 */
function propertyOfKey(key: string): string {
  const dashed = key.includes("-")
    ? key
    : key.replace(/[A-Z]/g, (letter) => `-${letter.toLowerCase()}`);
  return dashed.replace(/^(webkit|ms)-/, "-$1-");
}

/** A name, of a variable or a key, that ends in style, styles, css or sx in any case: `style`,
 *  `rowStyle`, `ROW_STYLE`, `BOXSX` and `lifestyle` too. */
const STYLE_NAME = /(^|[a-z_])(style|styles|css|sx)$/i;

/** Whether a value written to a `style` member can hold a declaration: a string or template part
 *  in it holds a `:` that does not start `://`. An object literal and a type are no text; the
 *  expression of an instantiation expression or a class's `extends` clause is read. */
function declares(node: ts.Node): boolean {
  if (ts.isStringLiteralLike(node) || ts.isTemplateLiteralToken(node)) {
    return /:(?!\/\/)/.test(node.text);
  }
  if (ts.isObjectLiteralExpression(node)) return false;
  if (ts.isTypeNode(node) && !ts.isExpressionWithTypeArguments(node)) return false;
  return ts.forEachChild(node, declares) ?? false;
}

/** A member access through its wrappers, `a.b` or `a['b']`: the object and the member's name,
 *  which is undefined when an expression gives it. */
function member(
  node: ts.Expression | undefined
): { on: ts.Expression; name: string | undefined } | undefined {
  const inner = node === undefined ? undefined : bare(node);
  if (inner !== undefined && ts.isPropertyAccessExpression(inner)) {
    return { on: inner.expression, name: inner.name.text };
  }
  if (inner !== undefined && ts.isElementAccessExpression(inner)) {
    return { on: inner.expression, name: literalText(inner.argumentExpression) };
  }
  return undefined;
}

/** `el[name]` as `el.style` or `el['style']`, however it is wrapped, or text that ends in
 *  `.${name}` as written or past its wrappers, as `a || el.style` or `x as typeof el.style`;
 *  `name` is `style` or `attributeStyleMap`. */
const isStyle = (node: ts.Expression | undefined, name: string) =>
  node !== undefined &&
  (member(node)?.name === name || [node, bare(node)].some((n) => n.getText().endsWith(`.${name}`)));

/** The names a file binds to an element's style, as `const s = el.style` and
 *  `const { style } = el` do, so a write through `s` is read as one to `el.style`. */
export function styleAliases(source: ts.SourceFile): ReadonlySet<string> {
  const names = new Set<string>();
  const visit = (node: ts.Node) => {
    if (ts.isVariableDeclaration(node) && node.initializer !== undefined) {
      if (ts.isIdentifier(node.name) && isStyle(node.initializer, "style"))
        names.add(node.name.text);
      if (ts.isObjectBindingPattern(node.name)) {
        for (const element of node.name.elements) {
          const key = element.propertyName ?? element.name;
          if (ts.isIdentifier(key) && key.text === "style" && ts.isIdentifier(element.name)) {
            names.add(element.name.text);
          }
        }
      }
    }
    ts.forEachChild(node, visit);
  };
  visit(source);
  return names;
}

/**
 * Whether an object is a style: the `style` prop's, one whose type holds `CSSProperties` in its
 * text, one under a variable or a key named as a style, or a value of another style, as
 * `Record<string, CSSProperties>` holds.
 */
function isStyleObject(node: ts.ObjectLiteralExpression): boolean {
  // The node it stands in past its wrappers, and the types those and a declaration give it.
  const types: ts.TypeNode[] = [];
  let parent = node.parent;
  while (isWrapper(parent)) {
    if ("type" in parent) types.push(parent.type);
    parent = parent.parent;
  }
  if (ts.isVariableDeclaration(parent) && parent.type !== undefined) types.push(parent.type);
  if (types.some((type) => type.getText().includes("CSSProperties"))) return true;
  if (ts.isJsxExpression(parent) && ts.isJsxAttribute(parent.parent)) {
    return parent.parent.name.getText() === "style";
  }
  if (ts.isVariableDeclaration(parent)) return STYLE_NAME.test(parent.name.getText());
  return (
    ts.isPropertyAssignment(parent) &&
    (STYLE_NAME.test(parent.name.getText()) || isStyleObject(parent.parent))
  );
}

/** Gives `write` each style write `node` makes, if it makes any: a style prop or object, an
 *  assignment to `el.style`, a `setProperty`, a style-map write, `setAttribute('style')` or an
 *  `Object.assign` to `el.style`. */
export function styleWrites(
  node: ts.Node,
  write: StyleWrite,
  aliases: ReadonlySet<string> = new Set()
): void {
  // An element's style, as written or through a name the file binds to one.
  const styleOf = (on: ts.Expression | undefined) =>
    isStyle(on, "style") ||
    (on !== undefined &&
      ts.isIdentifier(bare(on)) &&
      aliases.has((bare(on) as ts.Identifier).text));
  // An object or assignment key: there `cssText` sets the whole style as text.
  const styleKey = (at: ts.Node, key: string, sets: readonly string[], value?: ts.Expression) =>
    write(at, key, key === "cssText" ? "text" : sets, value);

  const styleObject = (object: ts.ObjectLiteralExpression) => {
    for (const property of object.properties) {
      const name = property.name;
      if (ts.isSpreadAssignment(property)) write(property, property.getText(), "object");
      else if (name !== undefined) {
        const key = ts.isComputedPropertyName(name)
          ? literalText(name.expression)
          : (literal(name) ?? name.getText());
        // An object value, a style of its own, sets no property, as a record's key does not.
        const nested =
          ts.isPropertyAssignment(property) &&
          ts.isObjectLiteralExpression(bare(property.initializer));
        const value = ts.isPropertyAssignment(property)
          ? property.initializer
          : ts.isShorthandPropertyAssignment(property)
            ? property.name
            : undefined;
        if (key === undefined) write(property, property.getText(), "name", value);
        else styleKey(property, key, nested ? [] : [propertyOfKey(key)], value);
      }
    }
  };

  if (ts.isObjectLiteralExpression(node) && isStyleObject(node)) styleObject(node);
  if (ts.isJsxAttribute(node) && node.name.getText() === "style") {
    const value = node.initializer;
    const expression =
      value !== undefined && ts.isJsxExpression(value) ? value.expression : undefined;
    // A wrapped object is refused here; its keys are still read through `isStyleObject`.
    if (expression === undefined || !ts.isObjectLiteralExpression(expression)) {
      write(node, node.getText(), "object");
    }
  }
  if (
    ts.isBinaryExpression(node) &&
    node.operatorToken.kind >= ts.SyntaxKind.FirstAssignment &&
    node.operatorToken.kind <= ts.SyntaxKind.LastAssignment
  ) {
    const target = member(node.left);
    const written = bare(node.left).getText();
    // Only text with a declaration in it is an element's style; any other value, as
    // `opts.style = 'percent'` or `font.style = s`, is not read as one.
    if (target?.name === "style" && declares(node.right)) write(node, written, "text");
    if (target !== undefined && styleOf(target.on)) {
      if (target.name === undefined) write(node, written, "name", node.right);
      else styleKey(node, target.name, [propertyOfKey(target.name)], node.right);
    }
  }
  if (ts.isCallExpression(node)) {
    const callee = member(node.expression);
    const method = callee?.name;
    const on = callee === undefined ? undefined : bare(callee.on);
    const [first, ...rest] = node.arguments;
    const propertyWrite =
      (method === "setProperty" && styleOf(on)) ||
      ((method === "set" || method === "append") && isStyle(on, "attributeStyleMap"));
    if (propertyWrite) {
      const name = literalText(first);
      // A name is a CSS property's, lower-cased as CSSOM does: `cssText`, which is none, sets
      // nothing here, and a custom property, whose case CSSOM keeps, is refused in any case.
      if (name === undefined) write(node, node.getText(), "name", rest[0]);
      else write(node, name, [name.toLowerCase()], rest[0]);
    }
    const attribute =
      method === "setAttribute" ? first : method === "setAttributeNS" ? rest[0] : undefined;
    if (literalText(attribute)?.toLowerCase() === "style") write(node, node.getText(), "text");
    const assign =
      method === "assign" && on !== undefined && ts.isIdentifier(on) && on.text === "Object";
    if (assign && styleOf(first)) {
      for (const source of rest) {
        const inner = bare(source);
        if (ts.isObjectLiteralExpression(inner)) styleObject(inner);
        else write(source, source.getText(), "object");
      }
    }
  }
}
